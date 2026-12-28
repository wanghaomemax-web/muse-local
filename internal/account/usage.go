package account

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/CoolkHz/muse-protocol-go/muse"
)

type WeeklyUsage struct {
	State                   string     `json:"state"`
	UsedPercent             *float64   `json:"used_percent"`
	RemainingPercent        *float64   `json:"remaining_percent"`
	ResetsAt                *time.Time `json:"resets_at"`
	AbsoluteTokensAvailable bool       `json:"absolute_tokens_available"`
}

type ExtraUsage struct {
	RemainingTokens          *float64   `json:"remaining_tokens"`
	TokensAreRounded         bool       `json:"tokens_are_rounded"`
	UsedPercent              *float64   `json:"used_percent"`
	OfficialLabel            string     `json:"official_label"`
	SourceBreakdownAvailable bool       `json:"source_breakdown_available"`
	ExpiresAt                *time.Time `json:"expires_at"`
}

type AccountUsage struct {
	Plan      string      `json:"plan"`
	Weekly    WeeklyUsage `json:"weekly"`
	Extra     ExtraUsage  `json:"extra"`
	CheckedAt time.Time   `json:"checked_at"`
	UpdatedAt *time.Time  `json:"updated_at"`
	Error     string      `json:"error,omitempty"`
	Source    string      `json:"source"`
}

func copyUsage(in *AccountUsage) *AccountUsage {
	if in == nil {
		return nil
	}
	out := *in
	if in.Weekly.UsedPercent != nil {
		v := *in.Weekly.UsedPercent
		out.Weekly.UsedPercent = &v
	}
	if in.Weekly.RemainingPercent != nil {
		v := *in.Weekly.RemainingPercent
		out.Weekly.RemainingPercent = &v
	}
	if in.Weekly.ResetsAt != nil {
		v := *in.Weekly.ResetsAt
		out.Weekly.ResetsAt = &v
	}
	if in.Extra.RemainingTokens != nil {
		v := *in.Extra.RemainingTokens
		out.Extra.RemainingTokens = &v
	}
	if in.Extra.UsedPercent != nil {
		v := *in.Extra.UsedPercent
		out.Extra.UsedPercent = &v
	}
	if in.Extra.ExpiresAt != nil {
		v := *in.Extra.ExpiresAt
		out.Extra.ExpiresAt = &v
	}
	if in.UpdatedAt != nil {
		v := *in.UpdatedAt
		out.UpdatedAt = &v
	}
	return &out
}

var extraBalancePattern = regexp.MustCompile(`(?i)([0-9][0-9,.]*)\s*([KMBT]?)\s*tokens?\s+left`)
var extraUsedPattern = regexp.MustCompile(`(?i)([0-9]+(?:\.[0-9]+)?)%\s+used`)

func parseAccountUsage(data json.RawMessage, now time.Time) (*AccountUsage, error) {
	var upstream struct {
		SubscriptionType string `json:"subscriptionType"`
		Tier             struct {
			Name string `json:"name"`
		} `json:"tier"`
		Usage struct {
			State       string   `json:"state"`
			PercentUsed *float64 `json:"percentUsed"`
			ResetsAt    *int64   `json:"resetsAt"`
		} `json:"usage"`
		TopupRowValueLabel string `json:"topupRowValueLabel"`
	}
	if json.Unmarshal(data, &upstream) != nil || upstream.SubscriptionType == "" {
		return nil, errors.New("invalid subscription summary")
	}
	u := &AccountUsage{Plan: upstream.Tier.Name, CheckedAt: now, UpdatedAt: &now, Source: "muse_subscription"}
	if len(u.Plan) > 100 {
		u.Plan = "Muse"
	}
	switch upstream.Usage.State {
	case "METERED", "UNLIMITED", "UNAVAILABLE", "UNMETERED":
		u.Weekly.State = upstream.Usage.State
	default:
		u.Weekly.State = "UNKNOWN"
	}
	if used := upstream.Usage.PercentUsed; used != nil && !math.IsNaN(*used) && *used >= 0 && *used <= 100 {
		u.Weekly.UsedPercent = used
		remaining := 100 - *used
		u.Weekly.RemainingPercent = &remaining
	}
	if reset := upstream.Usage.ResetsAt; reset != nil && *reset > 0 && *reset < 253402300800 {
		t := time.Unix(*reset, 0).UTC()
		u.Weekly.ResetsAt = &t
	}
	label := upstream.TopupRowValueLabel
	if len(label) <= 250 {
		u.Extra.OfficialLabel = label
	}
	if match := extraBalancePattern.FindStringSubmatch(label); len(match) > 0 {
		amount, err := strconv.ParseFloat(strings.ReplaceAll(match[1], ",", ""), 64)
		multipliers := map[string]float64{"": 1, "K": 1e3, "M": 1e6, "B": 1e9, "T": 1e12}
		if err == nil && amount >= 0 && !math.IsInf(amount, 0) {
			v := amount * multipliers[strings.ToUpper(match[2])]
			u.Extra.RemainingTokens = &v
			u.Extra.TokensAreRounded = match[2] != ""
		}
	}
	if match := extraUsedPattern.FindStringSubmatch(label); len(match) > 0 {
		v, err := strconv.ParseFloat(match[1], 64)
		if err == nil && v >= 0 && v <= 100 {
			u.Extra.UsedPercent = &v
		}
	}
	// Muse's topupBalance uses service units. The official display label is the
	// only token-denominated value, so do not interpret the raw balance as tokens.
	return u, nil
}

func (m *Manager) queueUsage() {
	select {
	case m.usageWake <- struct{}{}:
	default:
	}
}

// StartUsageRefresh enables periodic reads for the desktop service. Keeping
// this explicit lets SDK consumers and tests create a manager without I/O.
func (m *Manager) StartUsageRefresh() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.usageStarted {
		return
	}
	m.usageStarted = true
	m.wg.Add(1)
	go m.usageLoop()
}

func (m *Manager) invalidateUsage(id string) {
	m.mu.Lock()
	for _, a := range m.accounts {
		if a.ID == id {
			a.usageDirty = true
			break
		}
	}
	m.mu.Unlock()
	m.queueUsage()
}

func (m *Manager) usageLoop() {
	defer m.wg.Done()
	first := time.NewTimer(3 * time.Second)
	defer first.Stop()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-first.C:
		case <-ticker.C:
		case <-m.usageWake:
		}
		m.mu.Lock()
		ids := []string{}
		for _, a := range m.accounts {
			if a.Status != "needs_login" && (a.Usage == nil || a.usageDirty || m.now().Sub(a.Usage.CheckedAt) > 5*time.Minute) {
				ids = append(ids, a.ID)
			}
		}
		m.mu.Unlock()
		for _, id := range ids {
			if err := m.refreshUsage(m.ctx, id); err != nil {
				break
			}
		}
	}
}

func (m *Manager) refreshUsage(ctx context.Context, id string) error {
	opCtx, finish, err := m.begin(ctx)
	if err != nil {
		return err
	}
	defer finish()
	reader, ok := m.engine.(interface {
		ReadSubscription(context.Context, *muse.Account) (json.RawMessage, error)
	})
	if !ok {
		return errors.New("subscription reader unavailable")
	}
	m.mu.Lock()
	var snapshot *muse.Account
	for _, a := range m.accounts {
		if a.ID == id {
			snapshot = &muse.Account{ID: a.ID, Cookies: cloneMap(a.Cookies), CookieExpires: cloneMap(a.CookieExpires), Proxy: m.opts.Proxy}
			break
		}
	}
	m.mu.Unlock()
	if snapshot == nil {
		return errors.New("account not found")
	}
	queryCtx, cancel := context.WithTimeout(opCtx, 35*time.Second)
	defer cancel()
	raw, callErr := reader.ReadSubscription(queryCtx, snapshot)
	now := m.now()
	var result *AccountUsage
	if callErr == nil {
		result, callErr = parseAccountUsage(raw, now)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.accounts {
		if a.ID != id {
			continue
		}
		if callErr != nil {
			result = copyUsage(a.Usage)
			if result == nil {
				result = &AccountUsage{Source: "muse_subscription"}
			}
			result.CheckedAt = now
			switch {
			case errors.Is(callErr, context.DeadlineExceeded):
				result.Error = "读取额度超时，暂时保留上次结果"
			case muse.KindOf(callErr) == muse.KindAuth:
				result.Error = "会话无法读取额度，请检查登录状态"
			default:
				result.Error = "未能读取官方额度，暂时保留上次结果"
			}
		}
		a.Usage = result
		a.usageDirty = false
		m.saveLocked()
		break
	}
	return nil
}

func (m *Manager) handleUsageRefresh(w http.ResponseWriter, r *http.Request) {
	var request struct {
		AccountID string `json:"account_id"`
	}
	if !decodeRequest(w, r, &request, true) {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		writeError(w, 503, "本机服务正在关闭")
		return
	}
	found := request.AccountID == ""
	for _, a := range m.accounts {
		if request.AccountID == "" || a.ID == request.AccountID {
			a.usageDirty = true
			found = true
		}
	}
	m.mu.Unlock()
	if !found {
		writeError(w, 404, "未找到该账号")
		return
	}
	m.queueUsage()
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true, "queued": true})
}
