package account

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/CoolkHz/muse-protocol-go/login"
	"github.com/CoolkHz/muse-protocol-go/muse"
)

// Handler returns account management endpoints. Its caller must enforce local
// access, bearer-token authentication, and same-origin browser requests.
func (m *Manager) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, m.Status())
	})
	mux.HandleFunc("POST /api/login", m.handleLogin)
	mux.HandleFunc("POST /api/login/otp", m.handleOTP)
	mux.HandleFunc("POST /api/login/cancel", m.handleCancelLogin)
	mux.HandleFunc("POST /api/login/cookie", m.handleCookie)
	mux.HandleFunc("POST /api/logout", m.handleLogout)
	mux.HandleFunc("POST /api/accounts/update", m.handleUpdate)
	mux.HandleFunc("POST /api/accounts/remove", m.handleRemove)
	mux.HandleFunc("POST /api/accounts/diagnose", m.handleDiagnose)
	mux.HandleFunc("POST /api/accounts/usage/refresh", m.handleUsageRefresh)
	return mux
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"message": message}})
}

func decodeRequest(w http.ResponseWriter, r *http.Request, dst any, allowEmpty bool) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	err := decoder.Decode(dst)
	if allowEmpty && errors.Is(err, io.EOF) {
		return true
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "请求格式无效，请使用大小不超过 1 MiB 的 JSON 对象")
		return false
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		writeError(w, http.StatusBadRequest, "请求只能包含一个 JSON 对象")
		return false
	}
	return true
}

func reserveError(w http.ResponseWriter, err error) {
	if muse.KindOf(err) == muse.KindRateLimit {
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusConflict, "本机正在处理其他请求，请等待完成后再操作")
		return
	}
	writeError(w, http.StatusServiceUnavailable, "本机服务正在关闭或请求已取消")
}

func (m *Manager) handleLogin(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Email    string `json:"email"`
		Password string `json:"password"`
		Method   string `json:"method"`
	}
	if !decodeRequest(w, r, &request, false) {
		return
	}
	if request.Method == "" {
		request.Method = "otp"
		if request.Password != "" {
			request.Method = "password"
		}
	}
	if request.Method != "otp" && request.Method != "password" {
		writeError(w, http.StatusBadRequest, "登录方式仅支持 password 或 otp")
		return
	}
	if request.Method == "password" && request.Password == "" {
		writeError(w, http.StatusBadRequest, "密码登录需要填写密码，未发起验证码登录")
		return
	}
	if request.Method == "otp" && request.Password != "" {
		writeError(w, http.StatusBadRequest, "邮箱验证码登录不能同时提交密码")
		return
	}
	email, err := login.NormalizeEmail(request.Email)
	if err != nil {
		writeError(w, http.StatusBadRequest, "请输入有效的邮箱地址")
		return
	}
	opts := login.Options{Email: email, Password: request.Password, Proxy: m.opts.Proxy, Timeout: 4 * time.Minute}
	if request.Password == "" {
		opts.GetOTP = func(context.Context, time.Time) (string, error) { return "", nil }
	}
	if login.ValidateOptions(opts) != nil {
		writeError(w, http.StatusBadRequest, "邮箱、密码或网络代理配置无效")
		return
	}
	id, err := randomID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "无法创建登录任务，请稍后再试")
		return
	}
	opCtx, finish, err := m.begin(context.Background())
	if err != nil {
		reserveError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(opCtx, 4*time.Minute)
	job := &loginJob{status: LoginStatus{ID: id, Method: request.Method, Stage: "initializing"}, cancel: cancel,
		otp: make(chan string, 1), done: make(chan struct{})}
	m.mu.Lock()
	m.job = job
	m.mu.Unlock()
	opts.OnStage = func(stage string) {
		m.mu.Lock()
		if m.job == job && !job.status.Done {
			job.status.Stage = safeStage(stage)
		}
		m.mu.Unlock()
	}
	if request.Password == "" {
		opts.GetOTP = func(ctx context.Context, _ time.Time) (string, error) {
			opts.OnStage("waiting_otp")
			select {
			case code := <-job.otp:
				return code, nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
	}
	// request and opts are held only for this attempt. They are never persisted.
	go func(options login.Options) {
		defer func() { cancel(); finish(); close(job.done) }()
		result, callErr := m.loginFn(ctx, options)
		options.Password = ""
		m.mu.Lock()
		defer m.mu.Unlock()
		if callErr == nil && ctx.Err() != nil {
			callErr = ctx.Err()
		}
		if callErr == nil && result != nil {
			callErr = m.addLocked(result.Email, result.AccountID, result.Cookies, result.CookieExpires, result.IdentityVerified)
		} else if callErr == nil {
			callErr = errors.New("empty login result")
		}
		job.status.Done = true
		if callErr == nil {
			job.status.Stage = "completed"
		} else {
			setLoginFailure(&job.status, callErr)
		}
	}(opts)
	writeJSON(w, http.StatusAccepted, LoginStatus{ID: id, Method: request.Method, Stage: "initializing"})
}

var otpPattern = regexp.MustCompile(`^[0-9]{4,16}$`)

func (m *Manager) handleCancelLogin(w http.ResponseWriter, r *http.Request) {
	var request struct {
		JobID string `json:"job_id"`
	}
	if !decodeRequest(w, r, &request, true) {
		return
	}
	m.mu.Lock()
	job := m.job
	if job == nil || (request.JobID != "" && request.JobID != job.status.ID) {
		m.mu.Unlock()
		writeError(w, http.StatusNotFound, "未找到该登录任务")
		return
	}
	if job.status.Done {
		m.mu.Unlock()
		writeError(w, http.StatusConflict, "登录任务已经结束")
		return
	}
	job.cancel()
	m.mu.Unlock()
	select {
	case <-job.done:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case <-r.Context().Done():
		writeError(w, http.StatusRequestTimeout, "已请求取消登录，正在等待任务结束")
	}
}

func (m *Manager) handleOTP(w http.ResponseWriter, r *http.Request) {
	var request struct {
		JobID string `json:"job_id"`
		Code  string `json:"code"`
	}
	if !decodeRequest(w, r, &request, false) {
		return
	}
	request.Code = strings.TrimSpace(request.Code)
	if !otpPattern.MatchString(request.Code) {
		writeError(w, http.StatusBadRequest, "验证码必须是 4 至 16 位数字")
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	job := m.job
	if job == nil || job.status.ID != request.JobID || job.status.Done || job.status.Stage != "waiting_otp" || job.otpSubmitted {
		writeError(w, http.StatusConflict, "登录任务不在等待验证码，或验证码已提交")
		return
	}
	job.otpSubmitted = true
	job.status.Stage = "confirming"
	job.otp <- request.Code
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (m *Manager) handleCookie(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Cookie string `json:"cookie"`
		Email  string `json:"email"`
	}
	if !decodeRequest(w, r, &request, false) {
		return
	}
	if request.Email != "" {
		var err error
		request.Email, err = login.NormalizeEmail(request.Email)
		if err != nil {
			writeError(w, http.StatusBadRequest, "邮箱备注无效")
			return
		}
	}
	cookies := muse.ParseCookies(request.Cookie)
	request.Cookie = ""
	if !validCookies(cookies) {
		writeError(w, http.StatusBadRequest, "Cookie 无效，必须包含 hatch_sess。请仅导入您自己的 Muse 会话。")
		return
	}
	opCtx, finish, err := m.begin(r.Context())
	if err != nil {
		reserveError(w, err)
		return
	}
	defer finish()
	ctx, cancel := context.WithTimeout(opCtx, 45*time.Second)
	defer cancel()
	info, err := m.renewFn(ctx, "https://muse.ai", cookies, m.opts.Proxy, false)
	if err != nil || info == nil || !info.OK || info.VMID == "" {
		writeError(w, http.StatusBadRequest, "未能验证 Muse 会话，请检查 Cookie、账号资格及网络。原有账号未变更。")
		return
	}
	if err := ctx.Err(); err != nil {
		writeError(w, http.StatusRequestTimeout, "会话验证已取消或超时")
		return
	}
	m.mu.Lock()
	// A supplied email is only a label. Cookie import cannot verify identity,
	// so it never replaces another account merely because the labels match.
	err = m.addLocked(request.Email, "", info.Cookies, info.Expires, false)
	m.mu.Unlock()
	if err != nil {
		writeError(w, http.StatusBadRequest, "未能保存会话，请检查账号池是否已满")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (m *Manager) handleUpdate(w http.ResponseWriter, r *http.Request) {
	var request struct {
		AccountID string `json:"account_id"`
		Enabled   *bool  `json:"enabled"`
	}
	if !decodeRequest(w, r, &request, false) {
		return
	}
	if request.AccountID == "" || request.Enabled == nil {
		writeError(w, http.StatusBadRequest, "请指定账号和 enabled 状态")
		return
	}
	_, finish, err := m.begin(r.Context())
	if err != nil {
		reserveError(w, err)
		return
	}
	defer finish()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.accounts {
		if a.ID == request.AccountID {
			a.Enabled = *request.Enabled
			m.saveLocked()
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
			return
		}
	}
	writeError(w, http.StatusNotFound, "未找到该账号")
}

func (m *Manager) handleRemove(w http.ResponseWriter, r *http.Request) {
	var request struct {
		AccountID string `json:"account_id"`
	}
	if !decodeRequest(w, r, &request, false) {
		return
	}
	if request.AccountID == "" {
		writeError(w, http.StatusBadRequest, "请指定要移除的账号")
		return
	}
	m.remove(w, r, request.AccountID, false)
}

func (m *Manager) handleLogout(w http.ResponseWriter, r *http.Request) {
	var request struct {
		AccountID string `json:"account_id"`
	}
	if !decodeRequest(w, r, &request, true) {
		return
	}
	// Logout also offers an escape from an OTP wait. Cancellation completes
	// before removal so a late login cannot silently add the account again.
	m.mu.Lock()
	job := m.job
	pending := job != nil && !job.status.Done
	if pending {
		job.cancel()
	}
	m.mu.Unlock()
	if pending {
		select {
		case <-job.done:
		case <-r.Context().Done():
			writeError(w, http.StatusRequestTimeout, "取消登录尚未完成")
			return
		}
	}
	m.remove(w, r, request.AccountID, request.AccountID == "")
}

func (m *Manager) remove(w http.ResponseWriter, r *http.Request, id string, all bool) {
	_, finish, err := m.begin(r.Context())
	if err != nil {
		reserveError(w, err)
		return
	}
	defer finish()
	m.mu.Lock()
	found := all
	if all {
		m.accounts = nil
	} else {
		for i, a := range m.accounts {
			if a.ID == id {
				m.accounts = append(m.accounts[:i], m.accounts[i+1:]...)
				found = true
				break
			}
		}
	}
	if !found {
		m.mu.Unlock()
		writeError(w, http.StatusNotFound, "未找到该账号")
		return
	}
	m.next = 0
	m.saveLocked()
	warning := m.storageWarning
	m.mu.Unlock()
	// Close cached connections so removed sessions are no longer retained by
	// the SDK. Other saved accounts reconnect on their next request.
	m.resetEngine()
	if warning != "" {
		writeError(w, http.StatusInternalServerError, "账号已从内存移除，但磁盘更新失败。请检查本机数据目录权限。")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
