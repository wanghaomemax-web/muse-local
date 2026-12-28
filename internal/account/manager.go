// Package account manages locally stored Muse sessions and a small account pool.
package account

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/CoolkHz/muse-protocol-go/login"
	"github.com/CoolkHz/muse-protocol-go/muse"

	"muse-local/internal/secrets"
)

const maxAccounts = 50

type Options struct {
	DataDir         string
	Proxy           string
	Timezone        string
	ChatTimeout     time.Duration
	GenerateTimeout time.Duration
}

type protocolEngine interface {
	Chat(context.Context, *muse.Account, string, []muse.RefImage, func(string)) (*muse.ChatResult, error)
	Generate(context.Context, *muse.Account, muse.GenRequest) ([]muse.Media, error)
	SetHooks(func(string, map[string]string, map[string]int64), func(string, *muse.SessionInfo))
	Janitor(context.Context)
	Close()
}

type storedAccount struct {
	ID                string            `json:"id"`
	Email             string            `json:"email,omitempty"`
	EmailVerified     bool              `json:"email_verified,omitempty"`
	UpstreamAccountID string            `json:"upstream_account_id,omitempty"`
	Cookies           map[string]string `json:"cookies"`
	CookieExpires     map[string]int64  `json:"cookie_expires,omitempty"`
	Enabled           bool              `json:"enabled"`
	Status            string            `json:"status"`
	CooldownUntil     time.Time         `json:"cooldown_until,omitempty"`
	LastError         string            `json:"last_error,omitempty"`
	Usage             *AccountUsage     `json:"usage,omitempty"`
	usageDirty        bool
}

type storedPool struct {
	Version  int              `json:"version"`
	Accounts []*storedAccount `json:"accounts"`
}

type AccountStatus struct {
	ID            string        `json:"id"`
	Email         string        `json:"email"`
	Enabled       bool          `json:"enabled"`
	Status        string        `json:"status"`
	CooldownUntil *time.Time    `json:"cooldown_until,omitempty"`
	LastError     string        `json:"last_error,omitempty"`
	Usage         *AccountUsage `json:"usage,omitempty"`
}

type LoginStatus struct {
	ID         string `json:"id"`
	Method     string `json:"method,omitempty"`
	Stage      string `json:"stage"`
	Done       bool   `json:"done"`
	Error      string `json:"error,omitempty"`
	ErrorStage string `json:"error_stage,omitempty"`
	ErrorCode  string `json:"error_code,omitempty"`
	HTTPStatus int    `json:"http_status,omitempty"`
}

type Status struct {
	Connected      bool            `json:"connected"`
	Email          string          `json:"email,omitempty"`
	Busy           bool            `json:"busy"`
	Login          *LoginStatus    `json:"login,omitempty"`
	Accounts       []AccountStatus `json:"accounts"`
	StorageWarning string          `json:"storage_warning,omitempty"`
	Strategy       string          `json:"strategy"`
	SessionNote    string          `json:"session_note"`
}

type loginJob struct {
	status       LoginStatus
	cancel       context.CancelFunc
	otp          chan string
	done         chan struct{}
	otpSubmitted bool
}

// Manager allows one upstream operation at a time across its account pool.
type Manager struct {
	mu             sync.Mutex
	opts           Options
	path           string
	accounts       []*storedAccount
	next           int
	activeID       string
	busy           bool
	closed         bool
	storageWarning string
	lastSession    *sessionState
	job            *loginJob
	engine         protocolEngine
	engineCancel   context.CancelFunc
	engineFactory  func() protocolEngine
	ctx            context.Context
	cancel         context.CancelFunc
	wg             sync.WaitGroup
	loginFn        func(context.Context, login.Options) (*login.Result, error)
	renewFn        func(context.Context, string, map[string]string, string, bool) (*muse.SessionInfo, error)
	usageWake      chan struct{}
	usageStarted   bool
	now            func() time.Time
}

func New(opts Options) (*Manager, error) {
	if opts.DataDir == "" {
		opts.DataDir = "data"
	}
	if err := os.MkdirAll(opts.DataDir, 0700); err != nil {
		return nil, errors.New("无法创建本地数据目录")
	}
	cfg := muse.Config{DataDir: opts.DataDir, Proxy: opts.Proxy, Timezone: opts.Timezone,
		ChatTimeout: opts.ChatTimeout, GenerateTimeout: opts.GenerateTimeout, ApprovalPolicy: "deny"}
	if err := cfg.Validate(); err != nil {
		return nil, errors.New("Muse 客户端配置无效")
	}
	m := &Manager{opts: opts, path: filepath.Join(opts.DataDir, "session.dat"),
		loginFn: login.Login, renewFn: muse.RenewSession, now: time.Now, usageWake: make(chan struct{}, 1)}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	m.engineFactory = func() protocolEngine { return muse.NewClient(cfg) }
	if err := m.load(); err != nil {
		// Keep the existing file untouched so a recovery attempt remains possible.
		m.storageWarning = "无法读取保存的账号会话。原文件已保留，可在本机重新登录。"
	}
	m.resetEngine()
	return m, nil
}

func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.cancel()
	if m.job != nil && !m.job.status.Done {
		m.job.cancel()
	}
	m.mu.Unlock()
	m.wg.Wait()
	m.engine.Close()
}

func (m *Manager) load() error {
	b, err := secrets.ReadFile(m.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(b) > 4<<20 {
		return errors.New("stored account file is too large")
	}
	var pool storedPool
	if json.Unmarshal(b, &pool) != nil || pool.Version != 1 || len(pool.Accounts) > maxAccounts {
		return errors.New("invalid stored pool")
	}
	seen := map[string]bool{}
	for _, a := range pool.Accounts {
		if a == nil || a.ID == "" || seen[a.ID] || len(a.ID) > 100 || !validCookies(a.Cookies) {
			return errors.New("invalid stored account")
		}
		seen[a.ID] = true
		switch a.Status {
		case "ready", "needs_login", "quota_exhausted", "rate_limited":
		default:
			a.Status = "ready"
		}
	}
	m.accounts = pool.Accounts
	return nil
}

// saveLocked requires m.mu. The credentials are encrypted by secrets on Windows.
func (m *Manager) saveLocked() {
	var err error
	if len(m.accounts) == 0 {
		err = secrets.RemoveFile(m.path)
	} else {
		var b []byte
		b, err = json.Marshal(storedPool{Version: 1, Accounts: m.accounts})
		if err == nil {
			err = secrets.WriteFile(m.path, b)
		}
	}
	if err != nil {
		m.storageWarning = "账号会话未能保存到磁盘。当前进程内仍可使用，重启后可能需要重新登录。"
	} else {
		m.storageWarning = ""
	}
}

func (m *Manager) rotated(id string, cookies map[string]string, expires map[string]int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.accounts {
		if a.ID == id {
			a.Cookies = cloneMap(cookies)
			a.CookieExpires = cloneMap(expires)
			m.saveLocked()
			return
		}
	}
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := Status{Busy: m.busy, Accounts: []AccountStatus{}, StorageWarning: m.storageWarning,
		Strategy: "round_robin", SessionNote: "已保存会话不代表已通过在线验证，首次请求会检查有效性。"}
	for _, a := range m.accounts {
		m.refreshLocked(a)
		status := a.Status
		if !a.Enabled {
			status = "disabled"
		} else if a.ID == m.activeID {
			status = "busy"
		}
		v := AccountStatus{ID: a.ID, Email: a.Email, Enabled: a.Enabled, Status: status, LastError: a.LastError}
		v.Usage = copyUsage(a.Usage)
		if !a.CooldownUntil.IsZero() {
			until := a.CooldownUntil
			v.CooldownUntil = &until
		}
		s.Accounts = append(s.Accounts, v)
		if a.Enabled && a.Status != "needs_login" {
			s.Connected = true
			if s.Email == "" {
				s.Email = a.Email
			}
		}
	}
	if m.job != nil {
		v := m.job.status
		s.Login = &v
	}
	return s
}

func cloneMap[K comparable, V any](in map[K]V) map[K]V {
	out := make(map[K]V, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func validCookies(cookies map[string]string) bool {
	if len(cookies) > 100 || cookies["hatch_sess"] == "" {
		return false
	}
	total := 0
	for name, value := range cookies {
		total += len(name) + len(value)
		if total > 128<<10 || (&http.Cookie{Name: name, Value: value}).Valid() != nil {
			return false
		}
	}
	return true
}

func randomID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", errors.New("无法创建本地任务标识")
	}
	return hex.EncodeToString(b[:]), nil
}

func (m *Manager) addLocked(email, upstreamID string, cookies map[string]string, expires map[string]int64, verified bool) error {
	if !validCookies(cookies) {
		return errors.New("登录未返回有效的 Muse 会话")
	}
	var target *storedAccount
	for _, a := range m.accounts {
		if (upstreamID != "" && a.UpstreamAccountID == upstreamID) ||
			(verified && a.EmailVerified && email != "" && strings.EqualFold(a.Email, email)) ||
			(cookies["hatch_sess"] == a.Cookies["hatch_sess"]) {
			target = a
			break
		}
	}
	if target == nil {
		if len(m.accounts) >= maxAccounts {
			return errors.New("本机账号池最多保存 50 个账号")
		}
		id, err := randomID()
		if err != nil {
			return err
		}
		target = &storedAccount{ID: id}
		m.accounts = append(m.accounts, target)
	}
	if email != "" {
		target.Email = email
		target.EmailVerified = verified
	}
	if upstreamID != "" {
		target.UpstreamAccountID = upstreamID
	}
	target.Cookies, target.CookieExpires = cloneMap(cookies), cloneMap(expires)
	target.Enabled, target.Status, target.LastError = true, "ready", ""
	target.CooldownUntil = time.Time{}
	target.Usage = nil
	m.saveLocked()
	m.queueUsage()
	return nil
}

// resetEngine is called with the operation reserved, or during initialization.
func (m *Manager) resetEngine() {
	if m.engine != nil {
		m.engineCancel()
		m.engine.Close()
	}
	engine := m.engineFactory()
	engine.SetHooks(m.rotated, m.sessionChanged)
	ctx, cancel := context.WithCancel(m.ctx)
	m.engine, m.engineCancel = engine, cancel
	m.wg.Add(1)
	go func() { defer m.wg.Done(); engine.Janitor(ctx) }()
}
