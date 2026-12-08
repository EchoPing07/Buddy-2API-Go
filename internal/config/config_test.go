package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestParseHHMM(t *testing.T) {
	cases := []struct {
		in     string
		want   int
		wantOK bool
	}{
		{"09:00", 540, true},
		{"23:59", 1439, true},
		{"0:00", 0, true},
		{" 09:30 ", 570, true},
		{"24:00", 0, false},
		{"09:60", 0, false},
		{"-1:00", 0, false},
		{"09:0", 540, true},
		{"0900", 0, false},
		{"", 0, false},
		{"aa:bb", 0, false},
	}
	for _, c := range cases {
		got, ok := ParseHHMM(c.in)
		if ok != c.wantOK || (ok && got != c.want) {
			t.Errorf("ParseHHMM(%q)=%v,%v 期望 %v,%v", c.in, got, ok, c.want, c.wantOK)
		}
	}
}

func TestValidateCheckinWindow(t *testing.T) {
	ok := []struct{ start, end string }{
		{"09:00", "18:00"},
		{"00:00", "23:30"}, // 上边界刚好允许
		{"09:00", "23:30"},
	}
	for _, c := range ok {
		if err := ValidateCheckinWindow(c.start, c.end); err != nil {
			t.Errorf("ValidateCheckinWindow(%q,%q) 不应报错，得到 %v", c.start, c.end, err)
		}
	}
	bad := []struct{ start, end string }{
		{"18:00", "09:00"}, // 结束早于开始
		{"09:00", "09:00"}, // 相等
		{"9:00", "25:00"},  // 格式非法
		{"09:00", "23:31"}, // 超过最晚 23:30
		{"", "18:00"},
		{"09:00", ""},
	}
	for _, c := range bad {
		if err := ValidateCheckinWindow(c.start, c.end); err == nil {
			t.Errorf("ValidateCheckinWindow(%q,%q) 应报错", c.start, c.end)
		}
	}
}

func TestNormalizeCheckin(t *testing.T) {
	// 空配置 → 全部补默认
	var c Config
	c.Normalize()
	if c.CheckinMode != "fixed" || c.CheckinRandomStart != "09:00" || c.CheckinRandomEnd != "18:00" {
		t.Errorf("空配置补默认失败: mode=%q window=%q~%q", c.CheckinMode, c.CheckinRandomStart, c.CheckinRandomEnd)
	}
	// 非法 mode / 非法窗口 → 回退默认，合法自定义保留
	c = Config{CheckinMode: "foo", CheckinRandomStart: "25:00", CheckinRandomEnd: "x"}
	c.Normalize()
	if c.CheckinMode != "fixed" || c.CheckinRandomStart != "09:00" || c.CheckinRandomEnd != "18:00" {
		t.Errorf("非法值未回退默认: mode=%q window=%q~%q", c.CheckinMode, c.CheckinRandomStart, c.CheckinRandomEnd)
	}
	c = Config{CheckinMode: "random", CheckinRandomStart: "08:30", CheckinRandomEnd: "12:00"}
	c.Normalize()
	if c.CheckinMode != "random" || c.CheckinRandomStart != "08:30" || c.CheckinRandomEnd != "12:00" {
		t.Errorf("合法自定义被误改: mode=%q window=%q~%q", c.CheckinMode, c.CheckinRandomStart, c.CheckinRandomEnd)
	}
}

func TestValidateChatTimeoutSeconds(t *testing.T) {
	for _, n := range []int{1, 60, MaxChatTimeoutSeconds} { // 上下边界均合法
		if err := ValidateChatTimeoutSeconds(n); err != nil {
			t.Errorf("ValidateChatTimeoutSeconds(%d) 不应报错，得到 %v", n, err)
		}
	}
	for _, n := range []int{0, -1, MaxChatTimeoutSeconds + 1, 9999999999} { // 9999999999 秒→纳秒换算溢出区
		if err := ValidateChatTimeoutSeconds(n); err == nil {
			t.Errorf("ValidateChatTimeoutSeconds(%d) 应报错", n)
		}
	}
}

func TestNormalizeChatTimeout(t *testing.T) {
	c := Config{ChatTimeoutSeconds: 0}
	c.Normalize()
	if c.ChatTimeoutSeconds != 60 {
		t.Errorf("0 应回退默认 60，得到 %d", c.ChatTimeoutSeconds)
	}
	c = Config{ChatTimeoutSeconds: 9999999999}
	c.Normalize()
	if c.ChatTimeoutSeconds != MaxChatTimeoutSeconds {
		t.Errorf("超界应钳到 %d，得到 %d", MaxChatTimeoutSeconds, c.ChatTimeoutSeconds)
	}
	c = Config{ChatTimeoutSeconds: 300}
	c.Normalize()
	if c.ChatTimeoutSeconds != 300 {
		t.Errorf("合法值不应被改，得到 %d", c.ChatTimeoutSeconds)
	}
}

// TestLoadEnvChatTimeoutClamp 复现 bug：Load 的 Normalize 在 env 覆盖之前执行，
// envInt 只挡 <=0，超界 env 值会绕过钳制直接进运行配置并被落盘。
func TestLoadEnvChatTimeoutClamp(t *testing.T) {
	t.Setenv("BUDDY2API_CHAT_TIMEOUT_SECONDS", "9999999999")
	dir := t.TempDir()
	m, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Get().ChatTimeoutSeconds; got != MaxChatTimeoutSeconds {
		t.Errorf("env 超界应钳到 %d，得到 %d", MaxChatTimeoutSeconds, got)
	}
	// 落盘的 config.json 也应是钳制后的值
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var persisted Config
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.ChatTimeoutSeconds != MaxChatTimeoutSeconds {
		t.Errorf("落盘值应已钳制，得到 %d", persisted.ChatTimeoutSeconds)
	}
}

// TestNormalizeGrowth 验证 growth 配置归一化：空回落默认、条数钳 1..10。
func TestNormalizeGrowth(t *testing.T) {
	// 空配置：开关/cron 回落默认；count 零值钳 1（缺省 5 来自 defaults()，
	// 仅 Load 路径应用；Normalize 只做钳制修复，与 ResourceCacheSeconds 语义不同）
	var c Config
	c.Normalize()
	if c.AutoGrowth {
		t.Error("auto_growth 默认应为 false")
	}
	if c.GrowthReportCron != "0 0 10 * * *" || c.GrowthTravelCron != "0 0 9,21 * * *" {
		t.Errorf("growth cron 默认值异常: %q / %q", c.GrowthReportCron, c.GrowthTravelCron)
	}
	if c.GrowthReportCount != 1 {
		t.Errorf("零值 count 应钳为 1，得到 %d", c.GrowthReportCount)
	}
	if d := defaults(); d.GrowthReportCount != 10 || d.GrowthReportJitter != 0 || d.AutoGrowth {
		t.Errorf("defaults 应为 count=10、jitter=0 且开关关，得到 %+v", d)
	}
	if d := defaults(); d.EmbeddingsEnabled {
		t.Error("嵌入端点实验开关默认必须关闭")
	}
	// 条数钳制：<=0 → 1；>10 → 10；合法值保留
	c = Config{GrowthReportCount: 0}
	c.Normalize()
	if c.GrowthReportCount != 1 {
		t.Errorf("0 应钳为 1，得到 %d", c.GrowthReportCount)
	}
	c = Config{GrowthReportCount: 99}
	c.Normalize()
	if c.GrowthReportCount != 10 {
		t.Errorf("99 应钳为 10，得到 %d", c.GrowthReportCount)
	}
	c = Config{GrowthReportCron: "0 0 15 * * *", GrowthReportCount: 3}
	c.Normalize()
	if c.GrowthReportCron != "0 0 15 * * *" || c.GrowthReportCount != 3 {
		t.Errorf("合法自定义不应被改: %q %d", c.GrowthReportCron, c.GrowthReportCount)
	}
	// cron 空白串回落默认（config 层不校验 cron 合法性，与 checkin_cron 同策略）
	c = Config{GrowthReportCron: "  ", GrowthTravelCron: ""}
	c.Normalize()
	if c.GrowthReportCron != "0 0 10 * * *" || c.GrowthTravelCron != "0 0 9,21 * * *" {
		t.Errorf("空白 cron 应回落默认，得到 %q / %q", c.GrowthReportCron, c.GrowthTravelCron)
	}
	// 波动数钳制：负值 → 0；超界 → GrowthReportJitterMax；合法值保留
	c = Config{GrowthReportJitter: -3}
	c.Normalize()
	if c.GrowthReportJitter != 0 {
		t.Errorf("负 jitter 应钳为 0，得到 %d", c.GrowthReportJitter)
	}
	c = Config{GrowthReportJitter: 99}
	c.Normalize()
	if c.GrowthReportJitter != GrowthReportJitterMax {
		t.Errorf("jitter=99 应钳为 %d，得到 %d", GrowthReportJitterMax, c.GrowthReportJitter)
	}
	c = Config{GrowthReportCount: 7, GrowthReportJitter: 2}
	c.Normalize()
	if c.GrowthReportCount != 7 || c.GrowthReportJitter != 2 {
		t.Errorf("合法 count/jitter 不应被改: %d / %d", c.GrowthReportCount, c.GrowthReportJitter)
	}
}

// TestRollReportCount 波动函数：jitter=0 固定；有 jitter 时落 [base-jitter, base+jitter]
// 且始终钳在 1..GrowthReportCountMax（防风控且至少发 1 条）。
func TestRollReportCount(t *testing.T) {
	if got := RollReportCount(7, 0, 12345); got != 7 {
		t.Errorf("jitter=0 应恒返回 base=7，得到 %d", got)
	}
	const base, jit = 8, 2
	seen := map[int]bool{}
	for i := 0; i < 500; i++ {
		got := RollReportCount(base, jit, i)
		if got < base-jit || got > base+jit {
			t.Fatalf("波动越界: %d 不在 [%d,%d]", got, base-jit, base+jit)
		}
		seen[got] = true
	}
	if len(seen) != 2*jit+1 {
		t.Errorf("应能取到区间内全部 %d 个值，实际 %d 个: %v", 2*jit+1, len(seen), seen)
	}
	// 下溢钳 1：base=1,jitter=3 → 不低于 1
	for i := 0; i < 200; i++ {
		if got := RollReportCount(1, 3, i); got < 1 || got > GrowthReportCountMax {
			t.Fatalf("下溢应钳为 1，得到 %d", got)
		}
	}
	// 上溢钳 Max：base=10,jitter=10 → 不超上限
	for i := 0; i < 200; i++ {
		if got := RollReportCount(10, 10, i); got > GrowthReportCountMax {
			t.Fatalf("上溢应钳 %d，得到 %d", GrowthReportCountMax, got)
		}
	}
	// base 非法值兜底
	if got := RollReportCount(0, 0, 0); got != 1 {
		t.Errorf("base=0 应兜底为 1，得到 %d", got)
	}
	if got := RollReportCount(99, 0, 0); got != GrowthReportCountMax {
		t.Errorf("base 超界应钳 %d，得到 %d", GrowthReportCountMax, got)
	}
}

// TestLoadEnvGrowth 验证 growth 字段 env 覆盖与超界钳制（envInt 只挡 <=0，
// >10 的 env 值需在 Load 内重钳，防止超界值进入运行配置并被落盘）。
func TestLoadEnvGrowth(t *testing.T) {
	t.Setenv("BUDDY2API_AUTO_GROWTH", "true")
	t.Setenv("BUDDY2API_GROWTH_REPORT_CRON", "0 0 11 * * *")
	t.Setenv("BUDDY2API_GROWTH_TRAVEL_CRON", "0 0 8,20 * * *")
	t.Setenv("BUDDY2API_GROWTH_REPORT_COUNT", "99")
	dir := t.TempDir()
	m, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := m.Get()
	if !got.AutoGrowth || got.GrowthReportCron != "0 0 11 * * *" || got.GrowthTravelCron != "0 0 8,20 * * *" {
		t.Errorf("env 覆盖失败: %+v", got)
	}
	if got.GrowthReportCount != 10 {
		t.Errorf("env 超界条数应钳为 10，得到 %d", got.GrowthReportCount)
	}
	// env 覆盖字段运行时不可被 PUT 改写（Update 试图改 false/3 应被 env 值 true/10 保持）
	if err := m.Update(func(c *Config) error { c.AutoGrowth = false; c.GrowthReportCount = 3; return nil }); err != nil {
		t.Fatal(err)
	}
	if !m.Get().AutoGrowth || m.Get().GrowthReportCount != 10 {
		t.Errorf("env 字段应不可被 Update 覆盖: %+v", m.Get())
	}
}

// TestNormalizeTaskSchedule 任务侧新排程字段：cron 回落默认、清扫间隔钳制与默认值。
func TestNormalizeTaskSchedule(t *testing.T) {
	d := defaults()
	if d.GrowthQueueCron != DefaultGrowthQueueCron || d.BlackcatCron != DefaultBlackcatCron {
		t.Errorf("默认 cron 异常: %q / %q", d.GrowthQueueCron, d.BlackcatCron)
	}
	if !d.TaskSweepEnabled {
		t.Error("补领清扫默认应开启（否则「已达标未领」永远没人领）")
	}
	if d.TaskSweepMinutes != DefaultTaskSweepMinutes {
		t.Errorf("清扫间隔默认应为 %d，得到 %d", DefaultTaskSweepMinutes, d.TaskSweepMinutes)
	}

	// 零值 / 空白 → 回落默认
	var c Config
	c.Normalize()
	if c.GrowthQueueCron != DefaultGrowthQueueCron {
		t.Errorf("空 growth_queue_cron 应回落默认，得到 %q", c.GrowthQueueCron)
	}
	if c.BlackcatCron != DefaultBlackcatCron {
		t.Errorf("空 blackcat_cron 应回落默认，得到 %q", c.BlackcatCron)
	}
	if c.TaskSweepMinutes != DefaultTaskSweepMinutes {
		t.Errorf("间隔零值应回落 %d，得到 %d", DefaultTaskSweepMinutes, c.TaskSweepMinutes)
	}

	// 合法自定义保留
	c = Config{GrowthQueueCron: "0 30 2 * * *", BlackcatCron: "0 15 23 * * *",
		TaskSweepEnabled: true, TaskSweepMinutes: 5}
	c.Normalize()
	if c.GrowthQueueCron != "0 30 2 * * *" || c.BlackcatCron != "0 15 23 * * *" || c.TaskSweepMinutes != 5 {
		t.Errorf("合法自定义不应被改: %q / %q / %d", c.GrowthQueueCron, c.BlackcatCron, c.TaskSweepMinutes)
	}

	// 超界钳制
	c = Config{TaskSweepMinutes: TaskSweepMinutesMax + 1000}
	c.Normalize()
	if c.TaskSweepMinutes != TaskSweepMinutesMax {
		t.Errorf("超界间隔应钳为 %d，得到 %d", TaskSweepMinutesMax, c.TaskSweepMinutes)
	}
	c = Config{TaskSweepMinutes: -5}
	c.Normalize()
	if c.TaskSweepMinutes != DefaultTaskSweepMinutes {
		t.Errorf("负间隔应回落 %d，得到 %d", DefaultTaskSweepMinutes, c.TaskSweepMinutes)
	}
}

// TestTaskScheduleEnvOverride env 覆盖新字段且 PUT 无法覆盖（envSets 保护）。
func TestTaskScheduleEnvOverride(t *testing.T) {
	t.Setenv("BUDDY2API_TASK_SWEEP_MINUTES", "3")
	t.Setenv("BUDDY2API_TASK_SWEEP_ENABLED", "false")
	t.Setenv("BUDDY2API_BLACKCAT_CRON", "0 0 22 * * *")

	dir := t.TempDir()
	m, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := m.Get()
	if cfg.TaskSweepMinutes != 3 {
		t.Errorf("env 覆盖 sweep_minutes 失败: %d", cfg.TaskSweepMinutes)
	}
	if cfg.TaskSweepEnabled {
		t.Error("env 关闭 sweep 失败")
	}
	if cfg.BlackcatCron != "0 0 22 * * *" {
		t.Errorf("env 覆盖 blackcat_cron 失败: %q", cfg.BlackcatCron)
	}
	// env 字段运行时不可被 Update 覆盖
	if err := m.Update(func(c *Config) error {
		c.TaskSweepMinutes = 99
		c.BlackcatCron = "0 0 5 * * *"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg = m.Get()
	if cfg.TaskSweepMinutes != 3 || cfg.BlackcatCron != "0 0 22 * * *" {
		t.Errorf("env 字段不应被 PUT 覆盖，得到 %d / %q", cfg.TaskSweepMinutes, cfg.BlackcatCron)
	}
}

// TestPoolDefaults 号池默认值：实验特性必须默认关闭且参数给可用默认。
func TestPoolDefaults(t *testing.T) {
	dir := t.TempDir()
	m, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := m.Get()
	if c.PoolEnabled {
		t.Error("号池实验特性应默认关闭")
	}
	if c.PoolSessionTTL != 180 {
		t.Errorf("pool_session_ttl = %d，期望 180（3h）", c.PoolSessionTTL)
	}
	if c.PoolMaxRetry != 2 {
		t.Errorf("pool_max_retry = %d，期望 2", c.PoolMaxRetry)
	}
	if c.PoolCoolMaxMin != 360 {
		t.Errorf("pool_cool_max_min = %d，期望 360（6h）", c.PoolCoolMaxMin)
	}
	if c.PoolProbeCron != DefaultPoolProbeCron {
		t.Errorf("pool_probe_cron = %q，期望 %q", c.PoolProbeCron, DefaultPoolProbeCron)
	}
}

// TestPoolNormalizeClamp 参数超界被钳制（envInt 只挡 <=0）。
func TestPoolNormalizeClamp(t *testing.T) {
	c := Config{
		PoolSessionTTL: 99999,
		PoolMaxRetry:   999,
		PoolCoolMaxMin: 99999,
	}
	c.Normalize()
	if c.PoolSessionTTL != PoolSessionTTLMax {
		t.Errorf("ttl 应钳到 %d，得到 %d", PoolSessionTTLMax, c.PoolSessionTTL)
	}
	if c.PoolMaxRetry != PoolMaxRetryMax {
		t.Errorf("max_retry 应钳到 %d，得到 %d", PoolMaxRetryMax, c.PoolMaxRetry)
	}
	if c.PoolCoolMaxMin != PoolCoolMaxMinMax {
		t.Errorf("cool_max_min 应钳到 %d，得到 %d", PoolCoolMaxMinMax, c.PoolCoolMaxMin)
	}

	// <=0 回落到默认
	c = Config{PoolSessionTTL: 0, PoolMaxRetry: -1, PoolCoolMaxMin: 0}
	c.Normalize()
	if c.PoolSessionTTL != 180 {
		t.Errorf("ttl<=0 应回落 180，得到 %d", c.PoolSessionTTL)
	}
	if c.PoolMaxRetry != 0 {
		t.Errorf("max_retry<0 应回落 0，得到 %d", c.PoolMaxRetry)
	}
	if c.PoolCoolMaxMin != 360 {
		t.Errorf("cool_max_min<=0 应回落 360，得到 %d", c.PoolCoolMaxMin)
	}
}

// TestPoolEnvOverride env 可强制开关与参数。
func TestPoolEnvOverride(t *testing.T) {
	t.Setenv("BUDDY2API_POOL_ENABLED", "true")
	t.Setenv("BUDDY2API_POOL_SESSION_TTL", "60")
	t.Setenv("BUDDY2API_POOL_MAX_RETRY", "1")
	m, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := m.Get()
	if !c.PoolEnabled {
		t.Error("env 应能开启号池")
	}
	if c.PoolSessionTTL != 60 || c.PoolMaxRetry != 1 {
		t.Errorf("env 参数未生效：ttl=%d retry=%d", c.PoolSessionTTL, c.PoolMaxRetry)
	}
	// env 锁定的字段不能被 Update 覆盖
	if err := m.Update(func(cc *Config) error { cc.PoolEnabled = false; cc.PoolSessionTTL = 999; return nil }); err != nil {
		t.Fatal(err)
	}
	c = m.Get()
	if !c.PoolEnabled || c.PoolSessionTTL != 60 {
		t.Errorf("env 锁定字段不应被 Update 改动：enabled=%v ttl=%d", c.PoolEnabled, c.PoolSessionTTL)
	}
}

// TestPoolEnvClampedAfterOverride env 给超界值也要钳制（envInt 只挡 <=0）。
func TestPoolEnvClampedAfterOverride(t *testing.T) {
	t.Setenv("BUDDY2API_POOL_SESSION_TTL", "99999")
	m, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Get().PoolSessionTTL; got > PoolSessionTTLMax {
		t.Errorf("env 超界未钳制：%d", got)
	}
}

// TestPoolStrategyValidationAndNormalize 校验 PoolStrategy 合法值、默认值与非法回退。
func TestPoolStrategyValidationAndNormalize(t *testing.T) {
	for _, s := range []string{PoolStrategyExpireFirst, PoolStrategyBalanced, PoolStrategyCreditsFirst} {
		if !ValidPoolStrategy(s) {
			t.Errorf("ValidPoolStrategy(%q) 应为 true", s)
		}
	}
	for _, s := range []string{"", "unknown", "EXPIRE_FIRST", " balanced "} {
		if ValidPoolStrategy(s) {
			t.Errorf("ValidPoolStrategy(%q) 应为 false", s)
		}
	}

	// defaults 与空 Config 归一化 → expire_first
	if d := defaults(); d.PoolStrategy != PoolStrategyExpireFirst {
		t.Errorf("defaults().PoolStrategy = %q，期望 %q", d.PoolStrategy, PoolStrategyExpireFirst)
	}
	var c Config
	c.Normalize()
	if c.PoolStrategy != PoolStrategyExpireFirst {
		t.Errorf("空 PoolStrategy 应归一化为 %q，得到 %q", PoolStrategyExpireFirst, c.PoolStrategy)
	}
	// 非法值归一化 → expire_first
	c = Config{PoolStrategy: "bogus"}
	c.Normalize()
	if c.PoolStrategy != PoolStrategyExpireFirst {
		t.Errorf("非法 PoolStrategy 应归一化为 %q，得到 %q", PoolStrategyExpireFirst, c.PoolStrategy)
	}
	// 合法自定义保留
	for _, s := range []string{PoolStrategyExpireFirst, PoolStrategyBalanced, PoolStrategyCreditsFirst} {
		c = Config{PoolStrategy: s}
		c.Normalize()
		if c.PoolStrategy != s {
			t.Errorf("合法策略 %q 不应被改写，得到 %q", s, c.PoolStrategy)
		}
	}
}

func TestImagesEnabledEnvOverride(t *testing.T) {
	t.Setenv("BUDDY2API_IMAGES_ENABLED", "true")
	m, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !m.Get().ImagesEnabled {
		t.Fatal("env 应开启生图实验")
	}
	if err := m.Update(func(c *Config) error { c.ImagesEnabled = false; return nil }); err != nil {
		t.Fatal(err)
	}
	if !m.Get().ImagesEnabled {
		t.Error("env 锁定字段不得被 Update 覆盖")
	}
}

func TestBalanceEnabledEnvOverride(t *testing.T) {
	t.Setenv("BUDDY2API_BALANCE_ENABLED", "true")
	m, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !m.Get().BalanceEnabled {
		t.Fatal("env 应开启余额实验")
	}
	if err := m.Update(func(c *Config) error { c.BalanceEnabled = false; return nil }); err != nil {
		t.Fatal(err)
	}
	if !m.Get().BalanceEnabled {
		t.Error("env 锁定字段不得被 Update 覆盖")
	}
}

// TestPoolStrategyEnvOverride 验证 BUDDY2API_POOL_STRATEGY 覆盖与 Update 保护，及非法 env 回退。
func TestPoolStrategyEnvOverride(t *testing.T) {
	t.Run("valid env locked against Update", func(t *testing.T) {
		t.Setenv("BUDDY2API_POOL_STRATEGY", "balanced")
		m, err := Load(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if got := m.Get().PoolStrategy; got != PoolStrategyBalanced {
			t.Fatalf("env 覆盖失败: got %q, want %q", got, PoolStrategyBalanced)
		}
		if err := m.Update(func(c *Config) error { c.PoolStrategy = PoolStrategyCreditsFirst; return nil }); err != nil {
			t.Fatal(err)
		}
		if got := m.Get().PoolStrategy; got != PoolStrategyBalanced {
			t.Errorf("env 锁定的 pool_strategy 不应被 Update 覆盖: got %q", got)
		}
	})

	t.Run("invalid env re-normalized and persisted", func(t *testing.T) {
		t.Setenv("BUDDY2API_POOL_STRATEGY", "not_a_strategy")
		dir := t.TempDir()
		m, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := m.Get().PoolStrategy; got != PoolStrategyExpireFirst {
			t.Errorf("非法 env 应回退 %q，得到 %q", PoolStrategyExpireFirst, got)
		}
		raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
		if err != nil {
			t.Fatal(err)
		}
		var persisted Config
		if err := json.Unmarshal(raw, &persisted); err != nil {
			t.Fatal(err)
		}
		if persisted.PoolStrategy != PoolStrategyExpireFirst {
			t.Errorf("落盘值应已归一化为 %q，得到 %q", PoolStrategyExpireFirst, persisted.PoolStrategy)
		}
	})
}
