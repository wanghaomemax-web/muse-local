package account

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CoolkHz/muse-protocol-go/login"
	"github.com/CoolkHz/muse-protocol-go/muse"
	"muse-local/internal/secrets"
)

type fakeEngine struct {
	mu       sync.Mutex
	ids      []string
	chat     func(context.Context, *muse.Account, func(string)) (*muse.ChatResult, error)
	generate func(context.Context, *muse.Account) ([]muse.Media, error)
	closed   int
}

func (f *fakeEngine) Chat(ctx context.Context, acc *muse.Account, _ string, _ []muse.RefImage, onDelta func(string)) (*muse.ChatResult, error) {
	f.mu.Lock()
	f.ids = append(f.ids, acc.ID)
	f.mu.Unlock()
	if f.chat != nil {
		return f.chat(ctx, acc, onDelta)
	}
	return &muse.ChatResult{Text: "hello"}, nil
}
func (f *fakeEngine) Generate(ctx context.Context, acc *muse.Account, _ muse.GenRequest) ([]muse.Media, error) {
	f.mu.Lock()
	f.ids = append(f.ids, acc.ID)
	f.mu.Unlock()
	if f.generate != nil {
		return f.generate(ctx, acc)
	}
	return []muse.Media{{Filename: "image.png"}}, nil
}
func (f *fakeEngine) SetHooks(func(string, map[string]string, map[string]int64), func(string, *muse.SessionInfo)) {
}
func (f *fakeEngine) Janitor(ctx context.Context) { <-ctx.Done() }
func (f *fakeEngine) Close()                      { f.mu.Lock(); defer f.mu.Unlock(); f.closed++ }

func testManager(t *testing.T) (*Manager, *fakeEngine) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	e := &fakeEngine{}
	m := &Manager{opts: Options{DataDir: t.TempDir(), Proxy: "direct"}, ctx: ctx, cancel: cancel,
		now: time.Now, engine: e, engineCancel: func() {}, loginFn: login.Login, renewFn: muse.RenewSession}
	m.path = filepath.Join(m.opts.DataDir, "session.dat")
	m.engineFactory = func() protocolEngine { return &fakeEngine{} }
	t.Cleanup(m.Close)
	return m, e
}

func addAccount(t *testing.T, m *Manager, email, id string) string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.addLocked(email, id, map[string]string{"hatch_sess": "secret-" + email}, map[string]int64{"hatch_sess": 9999999999}, true); err != nil {
		t.Fatal(err)
	}
	for _, a := range m.accounts {
		if a.Email == email {
			return a.ID
		}
	}
	t.Fatal("account was not stored")
	return ""
}

func httpCall(t *testing.T, m *Manager, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	m.Handler().ServeHTTP(w, r)
	return w
}

func waitLogin(t *testing.T, m *Manager, stage string, done bool) LoginStatus {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s := m.Status()
		if s.Login != nil && s.Login.Done == done && (stage == "" || s.Login.Stage == stage) {
			return *s.Login
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("login did not reach %s done=%v, status %#v", stage, done, m.Status())
	return LoginStatus{}
}

func TestPoolRoundRobinAndStatusRedaction(t *testing.T) {
	m, e := testManager(t)
	a := addAccount(t, m, "a@example.com", "upstream-a")
	b := addAccount(t, m, "b@example.com", "upstream-b")
	for i := 0; i < 4; i++ {
		if _, err := m.Chat(context.Background(), "hello", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(e.ids, ","); got != strings.Join([]string{a, b, a, b}, ",") {
		t.Fatalf("unexpected round robin %s", got)
	}
	w := httpCall(t, m, "GET", "/api/status", "")
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "secret-") || strings.Contains(w.Body.String(), "cookies") {
		t.Fatalf("status contains credentials or failed %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"strategy":"round_robin"`) {
		t.Fatal("missing strategy")
	}
}

func TestSafeFailoverAndCooldown(t *testing.T) {
	m, e := testManager(t)
	a := addAccount(t, m, "a@example.com", "upstream-a")
	b := addAccount(t, m, "b@example.com", "upstream-b")
	fixed := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return fixed }
	e.chat = func(_ context.Context, acc *muse.Account, _ func(string)) (*muse.ChatResult, error) {
		if acc.ID == a {
			return nil, &muse.Error{Kind: muse.KindRateLimit, Msg: "secret-upstream-body", RetryAfter: 5 * time.Minute}
		}
		return &muse.ChatResult{Text: "ok"}, nil
	}
	result, err := m.Chat(context.Background(), "hello", nil, nil)
	if err != nil || result.Text != "ok" || strings.Join(e.ids, ",") != a+","+b {
		t.Fatalf("safe failover failed %#v %v %v", result, err, e.ids)
	}
	s := m.Status()
	if s.Accounts[0].Status != "rate_limited" || !s.Accounts[0].CooldownUntil.Equal(fixed.Add(5*time.Minute)) {
		t.Fatalf("rate cooldown missing %#v", s.Accounts[0])
	}
	if strings.Contains(s.Accounts[0].LastError, "secret-upstream-body") {
		t.Fatal("upstream error leaked")
	}
	_, _ = m.Chat(context.Background(), "hello", nil, nil)
	if e.ids[len(e.ids)-1] != b {
		t.Fatal("cooling account was reused")
	}
	fixed = fixed.Add(6 * time.Minute)
	if m.Status().Accounts[0].Status != "ready" {
		t.Fatal("expired cooldown did not recover")
	}
}

func TestFailoverNeverReplaysPossibleOutput(t *testing.T) {
	for _, test := range []struct {
		name                   string
		kind                   muse.Kind
		noRetry, delta, result bool
	}{
		{name: "transient", kind: muse.KindTransient},
		{name: "unknown", kind: muse.KindTransient},
		{name: "no retry", kind: muse.KindQuota, noRetry: true},
		{name: "delta", kind: muse.KindAuth, delta: true},
		{name: "partial result", kind: muse.KindRateLimit, result: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			m, e := testManager(t)
			addAccount(t, m, "a@example.com", "a")
			addAccount(t, m, "b@example.com", "b")
			e.chat = func(_ context.Context, _ *muse.Account, onDelta func(string)) (*muse.ChatResult, error) {
				var err error = &muse.Error{Kind: test.kind, Msg: "secret-error"}
				if test.name == "unknown" {
					err = errors.New("secret-error")
				}
				if test.noRetry {
					err = &muse.NoRetry{Err: err}
				}
				if test.delta {
					onDelta("partial")
				}
				if test.result {
					return &muse.ChatResult{Media: []muse.Media{{Filename: "a.png"}}}, err
				}
				return nil, err
			}
			_, err := m.Chat(context.Background(), "hello", nil, nil)
			if err == nil || len(e.ids) != 1 || strings.Contains(err.Error(), "secret-error") {
				t.Fatalf("unsafe replay or leak, calls %v error %v", e.ids, err)
			}
			if test.noRetry {
				var n *muse.NoRetry
				if !errors.As(err, &n) {
					t.Fatal("NoRetry marker lost")
				}
			}
		})
	}
}

func TestQuotaCooldownRespectsUpstreamSuggestion(t *testing.T) {
	for _, delay := range []time.Duration{0, 10 * time.Minute, 3 * time.Hour} {
		m, _ := testManager(t)
		id := addAccount(t, m, "a@example.com", "a")
		fixed := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
		m.now = func() time.Time { return fixed }
		m.noteResult(id, &muse.Error{Kind: muse.KindQuota, Msg: "quota", RetryAfter: delay})
		want := delay
		if want <= 0 {
			want = time.Hour
		}
		a := m.Status().Accounts[0]
		if a.CooldownUntil == nil || !a.CooldownUntil.Equal(fixed.Add(want)) {
			t.Fatalf("unexpected quota cooldown for %s, %#v", delay, a)
		}
		if delay > 0 && !strings.Contains(a.LastError, "上游建议") {
			t.Fatal("upstream cooldown was described as a fixed local delay")
		}
	}
}

func TestGenerateFailoverAndNoPartialReplay(t *testing.T) {
	for _, partial := range []bool{false, true} {
		m, e := testManager(t)
		a := addAccount(t, m, "a@example.com", "a")
		addAccount(t, m, "b@example.com", "b")
		e.generate = func(_ context.Context, acc *muse.Account) ([]muse.Media, error) {
			if acc.ID == a {
				var files []muse.Media
				if partial {
					files = []muse.Media{{Filename: "exists.png"}}
				}
				return files, &muse.Error{Kind: muse.KindQuota, Msg: "quota"}
			}
			return []muse.Media{{Filename: "ok.png"}}, nil
		}
		_, err := m.Generate(context.Background(), muse.GenRequest{Prompt: "a cat", Kind: "image"})
		if partial && (err == nil || len(e.ids) != 1) {
			t.Fatal("partially completed generation was replayed")
		}
		if !partial && (err != nil || len(e.ids) != 2) {
			t.Fatal("safe generation failover failed")
		}
	}
}

func TestPoolExhaustionAndNeedsLogin(t *testing.T) {
	m, e := testManager(t)
	addAccount(t, m, "a@example.com", "a")
	addAccount(t, m, "b@example.com", "b")
	e.chat = func(context.Context, *muse.Account, func(string)) (*muse.ChatResult, error) {
		return nil, &muse.Error{Kind: muse.KindAuth, Msg: "bad session"}
	}
	_, err := m.Chat(context.Background(), "hello", nil, nil)
	if muse.KindOf(err) != muse.KindAuth || len(e.ids) != 2 {
		t.Fatalf("unexpected pool exhaustion %v %v", err, e.ids)
	}
	_, _ = m.Chat(context.Background(), "hello", nil, nil)
	if len(e.ids) != 2 || m.Status().Connected {
		t.Fatal("invalid sessions reused")
	}
}

func TestBusyAndCloseCancelOperations(t *testing.T) {
	m, e := testManager(t)
	addAccount(t, m, "a@example.com", "a")
	started := make(chan struct{})
	e.chat = func(ctx context.Context, _ *muse.Account, _ func(string)) (*muse.ChatResult, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	done := make(chan struct{})
	go func() { defer close(done); _, _ = m.Chat(context.Background(), "hello", nil, nil) }()
	<-started
	if _, err := m.Chat(context.Background(), "second", nil, nil); muse.KindOf(err) != muse.KindRateLimit {
		t.Fatal("parallel operation was accepted")
	}
	if w := httpCall(t, m, "POST", "/api/accounts/remove", `{"account_id":"anything"}`); w.Code != http.StatusConflict {
		t.Fatal("account removed while operation active")
	}
	m.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("shutdown did not cancel operation")
	}
}

func TestPersistenceRotationAndVerifiedReplacement(t *testing.T) {
	m, _ := testManager(t)
	id := addAccount(t, m, "person@example.com", "upstream")
	m.mu.Lock()
	err := m.addLocked("PERSON@example.com", "upstream", map[string]string{"hatch_sess": "new-cookie"}, nil, true)
	m.mu.Unlock()
	if err != nil || len(m.accounts) != 1 || m.accounts[0].ID != id {
		t.Fatal("verified re-login duplicated account")
	}
	m.rotated(id, map[string]string{"hatch_sess": "rotated-cookie"}, map[string]int64{"hatch_sess": 123})
	n, _ := testManager(t)
	n.path = m.path
	if err := n.load(); err != nil {
		t.Fatal(err)
	}
	if len(n.accounts) != 1 || n.accounts[0].Cookies["hatch_sess"] != "rotated-cookie" || n.accounts[0].ID != id {
		t.Fatal("rotation was not persisted")
	}
	decoded, err := secrets.ReadFile(m.path)
	if err != nil || !bytes.Contains(decoded, []byte("rotated-cookie")) {
		t.Fatal("explicit cookie persistence failed")
	}
	if bytes.Contains(decoded, []byte("password")) || bytes.Contains(decoded, []byte("otp")) {
		t.Fatal("unexpected persistent login credentials")
	}
}

func TestLoginOTPAndLogoutCancellation(t *testing.T) {
	m, _ := testManager(t)
	m.loginFn = func(ctx context.Context, options login.Options) (*login.Result, error) {
		if options.Password != "" {
			return nil, errors.New("unexpected password")
		}
		options.OnStage("sending_otp")
		code, err := options.GetOTP(ctx, time.Now())
		if err != nil {
			return nil, err
		}
		if code != "123456" {
			return nil, errors.New("unexpected OTP")
		}
		return &login.Result{Email: options.Email, AccountID: "upstream", IdentityVerified: true,
			Cookies: map[string]string{"hatch_sess": "otp-session"}}, nil
	}
	w := httpCall(t, m, "POST", "/api/login", `{"email":"person@example.com","password":""}`)
	if w.Code != http.StatusAccepted {
		t.Fatal(w.Body.String())
	}
	job := waitLogin(t, m, "waiting_otp", false)
	w = httpCall(t, m, "POST", "/api/login/otp", `{"job_id":"`+job.ID+`","code":"123456"}`)
	if w.Code != http.StatusAccepted {
		t.Fatal(w.Body.String())
	}
	waitLogin(t, m, "completed", true)
	if len(m.Status().Accounts) != 1 {
		t.Fatal("OTP login not added")
	}
	w = httpCall(t, m, "POST", "/api/login/otp", `{"job_id":"`+job.ID+`","code":"123456"}`)
	if w.Code != http.StatusConflict {
		t.Fatal("OTP accepted twice")
	}
	deadline := time.Now().Add(time.Second)
	for m.Status().Busy && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	_ = httpCall(t, m, "POST", "/api/login", `{"email":"next@example.com"}`)
	waitLogin(t, m, "waiting_otp", false)
	w = httpCall(t, m, "POST", "/api/logout", "{}")
	if w.Code != http.StatusOK || len(m.Status().Accounts) != 0 {
		t.Fatalf("logout failed %s", w.Body.String())
	}
	if _, err := os.Stat(m.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("logout retained credential file")
	}
}

func TestCookieValidationPreservesAccounts(t *testing.T) {
	m, _ := testManager(t)
	addAccount(t, m, "existing@example.com", "existing")
	called := 0
	m.renewFn = func(context.Context, string, map[string]string, string, bool) (*muse.SessionInfo, error) {
		called++
		return nil, errors.New("secret transport error")
	}
	w := httpCall(t, m, "POST", "/api/login/cookie", `{"cookie":"other=abc"}`)
	if w.Code != http.StatusBadRequest || called != 0 {
		t.Fatal("invalid cookie reached upstream")
	}
	w = httpCall(t, m, "POST", "/api/login/cookie", `{"cookie":"hatch_sess=invalid"}`)
	if w.Code != http.StatusBadRequest || called != 1 || len(m.accounts) != 1 || strings.Contains(w.Body.String(), "secret transport error") {
		t.Fatal("failed import changed pool or leaked upstream error")
	}
	m.renewFn = func(_ context.Context, _ string, c map[string]string, _ string, _ bool) (*muse.SessionInfo, error) {
		return &muse.SessionInfo{OK: true, VMID: "vm", Cookies: c}, nil
	}
	w = httpCall(t, m, "POST", "/api/login/cookie", `{"cookie":"hatch_sess=valid","email":"existing@example.com"}`)
	if w.Code != http.StatusOK || len(m.accounts) != 2 {
		t.Fatal("unverified email label replaced verified account")
	}
}

func TestCancelPendingLoginPreservesPool(t *testing.T) {
	m, _ := testManager(t)
	id := addAccount(t, m, "existing@example.com", "existing")
	before, err := secrets.ReadFile(m.path)
	if err != nil {
		t.Fatal(err)
	}
	m.loginFn = func(ctx context.Context, options login.Options) (*login.Result, error) {
		_, err := options.GetOTP(ctx, time.Now())
		return nil, err
	}
	w := httpCall(t, m, "POST", "/api/login", `{"email":"next@example.com"}`)
	if w.Code != http.StatusAccepted {
		t.Fatal(w.Body.String())
	}
	job := waitLogin(t, m, "waiting_otp", false)
	w = httpCall(t, m, "POST", "/api/login/cancel", `{"job_id":"different"}`)
	if w.Code != http.StatusNotFound || !m.Status().Busy {
		t.Fatal("mismatched task canceled the active login")
	}
	w = httpCall(t, m, "POST", "/api/login/cancel", `{"job_id":"`+job.ID+`"}`)
	if w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	s := m.Status()
	if s.Busy || len(s.Accounts) != 1 || s.Accounts[0].ID != id || s.Login == nil || !s.Login.Done {
		t.Fatalf("cancel changed accounts or retained busy state %#v", s)
	}
	after, err := secrets.ReadFile(m.path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("cancel changed the persisted pool")
	}
	if _, err := m.Chat(context.Background(), "hello", nil, nil); err != nil {
		t.Fatalf("existing account unusable after cancellation %v", err)
	}
	w = httpCall(t, m, "POST", "/api/login/cancel", "{}")
	if w.Code != http.StatusConflict {
		t.Fatal("completed task should return conflict")
	}
}

func TestCancelLoginWithoutCurrentTask(t *testing.T) {
	m, _ := testManager(t)
	w := httpCall(t, m, "POST", "/api/login/cancel", "{}")
	if w.Code != http.StatusNotFound {
		t.Fatal("missing task should return not found")
	}
}

func TestHTTPEnableRemoveAndMalformed(t *testing.T) {
	m, _ := testManager(t)
	id := addAccount(t, m, "a@example.com", "a")
	for _, body := range []string{"", `null`, `{`, `{} {}`, `{"unexpected":true}`, `{"account_id":"` + id + `"}`} {
		w := httpCall(t, m, "POST", "/api/accounts/update", body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("accepted invalid request %q status=%d", body, w.Code)
		}
	}
	w := httpCall(t, m, "POST", "/api/accounts/update", `{"account_id":"`+id+`","enabled":false}`)
	if w.Code != http.StatusOK || m.Status().Accounts[0].Enabled {
		t.Fatal("disable failed")
	}
	if _, err := m.Chat(context.Background(), "hello", nil, nil); muse.KindOf(err) != muse.KindBadRequest {
		t.Fatal("disabled account used")
	}
	w = httpCall(t, m, "POST", "/api/accounts/remove", `{"account_id":"`+id+`"}`)
	if w.Code != http.StatusOK || len(m.Status().Accounts) != 0 {
		t.Fatal("remove failed")
	}
}

func TestPasswordNotPersistedAndErrorsRedacted(t *testing.T) {
	m, _ := testManager(t)
	m.loginFn = func(_ context.Context, options login.Options) (*login.Result, error) {
		if options.Password != "password-value" {
			t.Error("password was not supplied")
		}
		return nil, errors.New("password-value private-response")
	}
	w := httpCall(t, m, "POST", "/api/login", `{"email":"a@example.com","password":"password-value"}`)
	if w.Code != http.StatusAccepted {
		t.Fatal(w.Body.String())
	}
	job := waitLogin(t, m, "failed", true)
	if strings.Contains(job.Error, "password-value") || strings.Contains(job.Error, "private-response") {
		t.Fatal("login error leaked secrets")
	}
	w = httpCall(t, m, "GET", "/api/status", "")
	if strings.Contains(w.Body.String(), "password-value") {
		t.Fatal("status leaked password")
	}
	if _, err := os.Stat(m.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed login persisted credentials")
	}
}

func TestLoadRejectsCorruptPoolWithoutDeleting(t *testing.T) {
	m, _ := testManager(t)
	if err := secrets.WriteFile(m.path, []byte(`{"version":99,"accounts":[]}`)); err != nil {
		t.Fatal(err)
	}
	if err := m.load(); err == nil {
		t.Fatal("corrupt version accepted")
	}
	if _, err := os.Stat(m.path); err != nil {
		t.Fatal("corrupt file was deleted")
	}
}

func TestStatusIsIndependentSnapshot(t *testing.T) {
	m, _ := testManager(t)
	addAccount(t, m, "a@example.com", "a")
	m.mu.Lock()
	m.job = &loginJob{status: LoginStatus{ID: "job", Stage: "completed", Done: true}}
	m.mu.Unlock()
	s := m.Status()
	s.Login.Stage = "tampered"
	s.Accounts[0].Email = "tampered"
	if m.Status().Login.Stage == "tampered" || m.Status().Accounts[0].Email == "tampered" {
		t.Fatal("status exposed mutable state")
	}
	b, _ := json.Marshal(m.Status())
	if bytes.Contains(b, []byte("secret-")) {
		t.Fatal("snapshot contains credentials")
	}
}
