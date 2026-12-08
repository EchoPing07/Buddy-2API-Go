// ── /v1/user/balance & /user/balance（实验特性：账户余额查询） ──────────────────

package proxy

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"

	"buddy2api-go/internal/store"
)

// userBalanceInfo 类 DeepSeek /user/balance 的单币种余额明细（单位固定为 CREDITS）。
type userBalanceInfo struct {
	Currency        string `json:"currency"`
	TotalBalance    string `json:"total_balance"`
	GrantedBalance  string `json:"granted_balance"`
	ToppedUpBalance string `json:"topped_up_balance"`
}

// userBalanceResponse 余额查询响应体：兼容 DeepSeek 字段并提供数值型总积分与口径元信息。
type userBalanceResponse struct {
	IsAvailable       bool              `json:"is_available"`
	TotalCredits      float64           `json:"total_credits"`
	Currency          string            `json:"currency"`
	Region            string            `json:"region"`
	AccountCount      int               `json:"account_count"`
	KnownAccountCount int               `json:"known_account_count"`
	UpdatedAt         int64             `json:"updated_at"`
	BalanceInfos      []userBalanceInfo `json:"balance_infos"`
}

// UserBalance 处理 GET /v1/user/balance（兼别名 GET /user/balance）：
// 实验特性开关（默认关闭，管理后台「实验」页控制，关闭返回 403 balance_disabled）。
//
// 纯读本地缓存与号池探测快照（零上游调用），汇总当前区域内参与号池调度的可用账号
// （RegionMatch && Available，排除跨区、手动禁用与自动禁用账号）的总可用 Credits。
// 仅返回聚合后的总额与计数，不暴露池内具体账号标识。
func (h *Handler) UserBalance(w http.ResponseWriter, r *http.Request) {
	cfg := h.cfg.Get()
	if !cfg.BalanceEnabled {
		openaiError(w, http.StatusForbidden, "invalid_request_error", "balance_disabled",
			"余额查询端点未开启：请在管理后台「实验」页开启（默认关闭）")
		return
	}

	var (
		total        float64
		accountCount int
		knownCount   int
		updatedAt    int64
	)
	if h.pool != nil {
		view := h.pool.Snapshot(h.cachedCredits)
		for _, acc := range view.Accounts {
			if !acc.RegionMatch || !acc.Available {
				continue
			}
			accountCount++
			if acc.CreditsAt > 0 {
				knownCount++
				if acc.Credits > 0 {
					total += acc.Credits
				}
				if acc.CreditsAt > updatedAt {
					updatedAt = acc.CreditsAt
				}
			}
		}
	}

	total = math.Round(total*100) / 100
	formatted := fmt.Sprintf("%.2f", total)
	resp := userBalanceResponse{
		IsAvailable:       total > 0,
		TotalCredits:      total,
		Currency:          "CREDITS",
		Region:            cfg.Region,
		AccountCount:      accountCount,
		KnownAccountCount: knownCount,
		UpdatedAt:         updatedAt,
		BalanceInfos: []userBalanceInfo{
			{
				Currency:        "CREDITS",
				TotalBalance:    formatted,
				GrantedBalance:  formatted,
				ToppedUpBalance: "0.00",
			},
		},
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	out, _ := json.Marshal(resp)
	_, _ = w.Write(out)
}

// cachedCredits 从 per-uid 本地 resource_cache 读取某账号最近缓存的可用额度与更新时间。
// 与 admin.poolCredits 同口径，供 pool.Snapshot 与探测快照按时间戳取新。
func (h *Handler) cachedCredits(uid string) (float64, int64) {
	if h.st == nil || uid == "" {
		return 0, 0
	}
	payload, updatedAt, ok := h.st.GetCache("resource_cache", store.ResourceCacheKey(uid), 0)
	if !ok || payload == "" {
		return 0, 0
	}
	var cached struct {
		TotalDosage float64 `json:"total_dosage"`
	}
	if err := json.Unmarshal([]byte(payload), &cached); err != nil {
		return 0, 0
	}
	return cached.TotalDosage, updatedAt
}
