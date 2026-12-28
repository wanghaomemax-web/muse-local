package account

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/CoolkHz/muse-protocol-go/muse"
)

func busyError() error {
	return &muse.Error{Kind: muse.KindRateLimit, Msg: "本机正在处理其他请求，请等待完成后再试", RetryAfter: time.Second}
}

// begin reserves the single upstream operation and binds it to manager shutdown.
func (m *Manager) begin(ctx context.Context) (context.Context, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, nil, &muse.Error{Kind: muse.KindTransient, Msg: "本机服务正在关闭"}
	}
	if m.busy {
		m.mu.Unlock()
		return nil, nil, busyError()
	}
	m.busy = true
	m.wg.Add(1)
	m.mu.Unlock()
	opCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(m.ctx, cancel)
	return opCtx, func() {
		stop()
		cancel()
		m.mu.Lock()
		m.busy = false
		m.activeID = ""
		m.mu.Unlock()
		m.wg.Done()
	}, nil
}

func (m *Manager) refreshLocked(a *storedAccount) {
	if !a.CooldownUntil.IsZero() && !m.now().Before(a.CooldownUntil) {
		a.CooldownUntil = time.Time{}
		if a.Status == "rate_limited" || a.Status == "quota_exhausted" {
			a.Status = "ready"
			a.LastError = ""
		}
	}
}

func (m *Manager) candidates() ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.accounts) == 0 {
		return nil, &muse.Error{Kind: muse.KindAuth, Msg: "请先在本机页面添加 Muse 账号"}
	}
	var ids []string
	var cooldown time.Duration
	var quota, rate, needsLogin bool
	for n := 0; n < len(m.accounts); n++ {
		a := m.accounts[(m.next+n)%len(m.accounts)]
		m.refreshLocked(a)
		if !a.Enabled {
			continue
		}
		if a.Status == "needs_login" {
			needsLogin = true
			continue
		}
		if !a.CooldownUntil.IsZero() {
			delay := a.CooldownUntil.Sub(m.now())
			if cooldown == 0 || delay < cooldown {
				cooldown = delay
			}
			quota = quota || a.Status == "quota_exhausted"
			rate = rate || a.Status == "rate_limited"
			continue
		}
		ids = append(ids, a.ID)
	}
	if len(ids) > 0 {
		return ids, nil
	}
	if rate || quota {
		kind := muse.KindQuota
		if rate {
			kind = muse.KindRateLimit
		}
		return nil, &muse.Error{Kind: kind, Msg: "账号池暂无可用账号，账号正在本地冷却", RetryAfter: cooldown}
	}
	if needsLogin {
		return nil, &muse.Error{Kind: muse.KindAuth, Msg: "账号池中的会话已失效，请重新登录"}
	}
	return nil, &muse.Error{Kind: muse.KindBadRequest, Msg: "账号池中的账号均已停用"}
}

func (m *Manager) snapshot(id string) *muse.Account {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, a := range m.accounts {
		if a.ID == id {
			m.activeID = id
			m.next = (i + 1) % len(m.accounts)
			return &muse.Account{ID: a.ID, Label: a.Email, Cookies: cloneMap(a.Cookies),
				CookieExpires: cloneMap(a.CookieExpires), Proxy: m.opts.Proxy}
		}
	}
	return nil
}

func (m *Manager) noteResult(id string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.accounts {
		if a.ID != id {
			continue
		}
		if err == nil {
			a.Status, a.LastError = "ready", ""
			a.CooldownUntil = time.Time{}
		} else if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		} else {
			switch muse.KindOf(err) {
			case muse.KindAuth:
				a.Status, a.LastError = "needs_login", "会话已失效，需要重新登录"
				a.CooldownUntil = time.Time{}
			case muse.KindQuota:
				a.Status = "quota_exhausted"
				delay := muse.RetryAfterOf(err)
				if delay > 0 {
					a.LastError = "额度不足，已按上游建议时间暂停该账号。冷却结束不保证额度恢复。"
				} else {
					delay = time.Hour
					a.LastError = "额度不足，已暂停该账号 1 小时。这是本地冷却，并非官方重置时间。"
				}
				a.CooldownUntil = m.now().Add(delay)
			case muse.KindRateLimit:
				delay := muse.RetryAfterOf(err)
				if delay <= 0 {
					delay = time.Minute
				}
				a.Status, a.LastError = "rate_limited", "上游限流，正在按建议时间冷却"
				a.CooldownUntil = m.now().Add(delay)
			default:
				a.LastError = "上游请求未完成，未自动重试"
			}
		}
		m.saveLocked()
		return
	}
}

func safeToSwitch(err error) bool {
	var submitted *muse.NoRetry
	if err == nil || errors.As(err, &submitted) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	switch muse.KindOf(err) {
	case muse.KindAuth, muse.KindQuota, muse.KindRateLimit:
		return true
	default:
		return false
	}
}

func publicError(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	msg := "Muse 请求未完成，请查看账号状态后再试。请求可能已消耗额度。"
	switch muse.KindOf(err) {
	case muse.KindAuth:
		msg = "Muse 会话不可用，请在本机页面重新登录"
	case muse.KindQuota:
		msg = "Muse 账号额度不足，账号池暂无可继续处理此请求的账号"
	case muse.KindRateLimit:
		msg = "Muse 暂时限流，请等待冷却后重试"
	case muse.KindRefusal:
		msg = "Muse 未返回所请求的媒体，请检查提示词及账号权限"
	case muse.KindBadRequest:
		msg = "Muse 请求参数无效"
	}
	result := error(&muse.Error{Kind: muse.KindOf(err), Msg: msg, RetryAfter: muse.RetryAfterOf(err)})
	var submitted *muse.NoRetry
	if errors.As(err, &submitted) {
		result = &muse.NoRetry{Err: result}
	}
	return result
}

func (m *Manager) Chat(ctx context.Context, prompt string, refs []muse.RefImage, onDelta func(string)) (*muse.ChatResult, error) {
	timeout := m.opts.ChatTimeout
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	opCtx, finish, err := m.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	ids, err := m.candidates()
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if err := opCtx.Err(); err != nil {
			return nil, err
		}
		acc := m.snapshot(id)
		if acc == nil {
			continue
		}
		var emitted atomic.Bool
		result, callErr := m.engine.Chat(opCtx, acc, prompt, refs, func(delta string) {
			if delta != "" {
				emitted.Store(true)
			}
			if onDelta != nil {
				onDelta(delta)
			}
		})
		if callErr == nil && result == nil {
			callErr = &muse.NoRetry{Err: &muse.Error{Kind: muse.KindTransient, Msg: "Muse 未返回可读取的结果"}}
		}
		m.noteResult(id, callErr)
		m.invalidateUsage(id)
		if callErr == nil {
			return result, nil
		}
		err = callErr
		if emitted.Load() || (result != nil && (result.Text != "" || len(result.Media) > 0)) || !safeToSwitch(callErr) {
			return result, publicError(callErr)
		}
	}
	return nil, publicError(err)
}

func (m *Manager) Generate(ctx context.Context, request muse.GenRequest) ([]muse.Media, error) {
	timeout := m.opts.GenerateTimeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	opCtx, finish, err := m.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	ids, err := m.candidates()
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if err := opCtx.Err(); err != nil {
			return nil, err
		}
		acc := m.snapshot(id)
		if acc == nil {
			continue
		}
		result, callErr := m.engine.Generate(opCtx, acc, request)
		m.noteResult(id, callErr)
		m.invalidateUsage(id)
		if callErr == nil {
			return result, nil
		}
		err = callErr
		if len(result) > 0 || !safeToSwitch(callErr) {
			return result, publicError(callErr)
		}
	}
	return nil, publicError(err)
}
