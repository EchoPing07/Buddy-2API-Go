package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"buddy2api-go/internal/apikey"
	"buddy2api-go/internal/auth"
	"buddy2api-go/internal/config"
	"buddy2api-go/internal/pool"
	"buddy2api-go/internal/store"
	"buddy2api-go/internal/upstream"
)

func newBalanceTestHandler(t *testing.T, region string, enabled bool, tokens []*auth.Token) (*Handler, *pool.Manager, *store.Store, *config.Manager) {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *config.Config) error {
		c.Region = region
		c.BalanceEnabled = enabled
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	book := auth.NewAccountBook(dir)
	for _, tok := range tokens {
		if err := book.Save(tok); err != nil {
			t.Fatalf("保存测试账号 %s 失败: %v", tok.UID, err)
		}
	}
	toks, err := auth.NewTokenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	// client 传 nil：保证测试中绝无任何上游请求发生，同时验证余额查询纯读本地快照与缓存。
	poolMgr := pool.New(cfg, st, toks, nil)
	t.Cleanup(func() { poolMgr.Close() })

	h := New(nil, nil, apikey.New(st), st, cfg, poolMgr)
	return h, poolMgr, st, cfg
}

// TestUserBalanceDisabledDefault 实验开关默认关闭，返回 403 balance_disabled。
func TestUserBalanceDisabledDefault(t *testing.T) {
	h, poolMgr, _, _ := newBalanceTestHandler(t, "cn", false, []*auth.Token{
		{UID: "u-cn-1", AccessToken: "at-1", Domain: "www.codebuddy.cn", ExpiresAt: time.Now().Add(time.Hour).Unix()},
	})
	poolMgr.SetCredits("u-cn-1", 500, time.Now().Unix())

	rr := httptest.NewRecorder()
	h.UserBalance(rr, httptest.NewRequest(http.MethodGet, "/v1/user/balance", nil))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("关闭时应返回 403，得到 %d: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"balance_disabled"`) {
		t.Errorf("错误码应含 balance_disabled: %s", rr.Body.String())
	}
}

// TestUserBalanceAggregation 验证余额聚合口径：
//   - 仅汇总当前区域内参与号池调度的可用账号（RegionMatch && Available）
//   - 探测快照与本地 resource_cache 按时间戳取新
//   - 排除跨区、手动禁用、自动禁用（credential / quota）账号
//   - 响应兼容 DeepSeek /user/balance 字段且不暴露池内具体账号 UID
func TestUserBalanceAggregation(t *testing.T) {
	exp := time.Now().Add(time.Hour).Unix()
	h, poolMgr, st, _ := newBalanceTestHandler(t, "cn", true, []*auth.Token{
		{UID: "u-cn-cache-newer", Nickname: "secret-nick-1", AccessToken: "at-1", Domain: "www.codebuddy.cn", ExpiresAt: exp},
		{UID: "u-cn-probe-newer", Nickname: "secret-nick-2", AccessToken: "at-2", Domain: "www.codebuddy.cn", ExpiresAt: exp},
		{UID: "u-cn-unprobed", AccessToken: "at-3", Domain: "www.codebuddy.cn", ExpiresAt: exp},
		{UID: "u-cn-manual-off", AccessToken: "at-4", Domain: "www.codebuddy.cn", ExpiresAt: exp},
		{UID: "u-cn-cred-off", AccessToken: "at-5", Domain: "www.codebuddy.cn", ExpiresAt: exp},
		{UID: "u-cn-quota-off", AccessToken: "at-6", Domain: "www.codebuddy.cn", ExpiresAt: exp},
		{UID: "u-global-1", AccessToken: "at-7", Domain: "www.codebuddy.ai", ExpiresAt: exp},
	})

	now := time.Now().Unix()

	// 1) u-cn-cache-newer：探测值为较旧的 120.5，本地 resource_cache 更新为 150.25（SetCache 写当前秒）
	poolMgr.SetCredits("u-cn-cache-newer", 120.50, now-60)
	if err := st.SetCache("resource_cache", store.ResourceCacheKey("u-cn-cache-newer"), `{"total_dosage":150.25}`); err != nil {
		t.Fatal(err)
	}

	// 2) u-cn-probe-newer：缓存较旧（由 SetCache 写入当前秒），探测时间戳更晚（now+10）→ 应取探测值 80.10
	if err := st.SetCache("resource_cache", store.ResourceCacheKey("u-cn-probe-newer"), `{"total_dosage":10.00}`); err != nil {
		t.Fatal(err)
	}
	probeNewerAt := now + 10
	poolMgr.SetCredits("u-cn-probe-newer", 80.10, probeNewerAt)

	// 3) u-cn-unprobed：未探测且无缓存 → 计入 account_count，不计入 known_account_count，贡献 0

	// 4) u-cn-manual-off：手动禁用 → 即使有 500 额度也排除
	poolMgr.SetCredits("u-cn-manual-off", 500, now)
	if err := poolMgr.SetManualDisabled("u-cn-manual-off", true); err != nil {
		t.Fatal(err)
	}

	// 5) u-cn-cred-off：凭证失效自动禁用 → 即使有旧额度也排除
	poolMgr.SetCredits("u-cn-cred-off", 999, now)
	poolMgr.NoteError("u-cn-cred-off", "glm", upstream.ErrKindCredential, []byte(`{"error":"unauthorized"}`))

	// 6) u-cn-quota-off：连续 2 次 14018 额度耗尽自动禁用 → 即使有旧额度也排除
	poolMgr.SetCredits("u-cn-quota-off", 333, now)
	poolMgr.NoteError("u-cn-quota-off", "glm", upstream.ErrKindQuotaExhausted, []byte(errBody14018))
	poolMgr.NoteError("u-cn-quota-off", "glm", upstream.ErrKindQuotaExhausted, []byte(errBody14018))

	// 7) u-global-1：跨区账号 → 当前区域 cn 下排除
	poolMgr.SetCredits("u-global-1", 777, now)

	rr := httptest.NewRecorder()
	h.UserBalance(rr, httptest.NewRequest(http.MethodGet, "/v1/user/balance", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /v1/user/balance = %d: %s", rr.Code, rr.Body.String())
	}
	if cc := rr.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q，期望 no-store", cc)
	}

	raw := rr.Body.String()
	// 安全边界：不得暴露内部账号 UID 或昵称
	for _, secret := range []string{"u-cn-cache-newer", "u-cn-probe-newer", "secret-nick-1", "secret-nick-2"} {
		if strings.Contains(raw, secret) {
			t.Errorf("响应不应泄露内部账号标识 %q: %s", secret, raw)
		}
	}

	var resp userBalanceResponse
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("解析响应失败: %v (%s)", err, raw)
	}
	if !resp.IsAvailable {
		t.Errorf("is_available 应为 true: %+v", resp)
	}
	if resp.TotalCredits != 230.35 {
		t.Errorf("total_credits = %v，期望 230.35", resp.TotalCredits)
	}
	if resp.Currency != "CREDITS" {
		t.Errorf("currency = %q，期望 CREDITS", resp.Currency)
	}
	if resp.Region != "cn" {
		t.Errorf("region = %q，期望 cn", resp.Region)
	}
	if resp.AccountCount != 3 {
		t.Errorf("account_count = %d，期望 3（仅含当前区可用账号）", resp.AccountCount)
	}
	if resp.KnownAccountCount != 2 {
		t.Errorf("known_account_count = %d，期望 2", resp.KnownAccountCount)
	}
	if resp.UpdatedAt != probeNewerAt {
		t.Errorf("updated_at = %d，期望 %d", resp.UpdatedAt, probeNewerAt)
	}
	if len(resp.BalanceInfos) != 1 {
		t.Fatalf("balance_infos 长度 = %d，期望 1", len(resp.BalanceInfos))
	}
	info := resp.BalanceInfos[0]
	if info.Currency != "CREDITS" || info.TotalBalance != "230.35" || info.GrantedBalance != "230.35" || info.ToppedUpBalance != "0.00" {
		t.Errorf("balance_infos[0] 异常: %+v", info)
	}
}

// TestUserBalanceZeroAndRegionSwitch 校验零余额（is_available=false）、空号池与切换 global 区域口径。
func TestUserBalanceZeroAndRegionSwitch(t *testing.T) {
	exp := time.Now().Add(time.Hour).Unix()
	h, poolMgr, _, cfg := newBalanceTestHandler(t, "cn", true, []*auth.Token{
		{UID: "u-global-1", AccessToken: "at-g1", Domain: "www.codebuddy.ai", ExpiresAt: exp},
	})
	now := time.Now().Unix()
	poolMgr.SetCredits("u-global-1", 42.5, now)

	// cn 区域无匹配账号 → 0 / is_available=false
	rr := httptest.NewRecorder()
	h.UserBalance(rr, httptest.NewRequest(http.MethodGet, "/user/balance", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /user/balance = %d: %s", rr.Code, rr.Body.String())
	}
	var cnResp userBalanceResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &cnResp); err != nil {
		t.Fatal(err)
	}
	if cnResp.IsAvailable || cnResp.TotalCredits != 0 || cnResp.AccountCount != 0 || cnResp.BalanceInfos[0].TotalBalance != "0.00" {
		t.Errorf("cn 空区结果异常: %+v", cnResp)
	}

	// 切换 global → 计入 u-global-1
	if err := cfg.Update(func(c *config.Config) error { c.Region = "global"; return nil }); err != nil {
		t.Fatal(err)
	}
	rr2 := httptest.NewRecorder()
	h.UserBalance(rr2, httptest.NewRequest(http.MethodGet, "/v1/user/balance", nil))
	var globalResp userBalanceResponse
	if err := json.Unmarshal(rr2.Body.Bytes(), &globalResp); err != nil {
		t.Fatal(err)
	}
	if !globalResp.IsAvailable || globalResp.Region != "global" || globalResp.TotalCredits != 42.5 || globalResp.BalanceInfos[0].TotalBalance != "42.50" {
		t.Errorf("global 区域结果异常: %+v", globalResp)
	}
}

// TestUserBalanceNilPool 无号池场景（隔离构造）不 panic，安全返回 0 余额。
func TestUserBalanceNilPool(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Update(func(c *config.Config) error { c.BalanceEnabled = true; return nil }); err != nil {
		t.Fatal(err)
	}
	h := New(nil, nil, nil, nil, cfg, nil)
	rr := httptest.NewRecorder()
	h.UserBalance(rr, httptest.NewRequest(http.MethodGet, "/v1/user/balance", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("nil pool = %d: %s", rr.Code, rr.Body.String())
	}
	var resp userBalanceResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.IsAvailable || resp.TotalCredits != 0 || resp.AccountCount != 0 {
		t.Errorf("nil pool 响应异常: %+v", resp)
	}
}
