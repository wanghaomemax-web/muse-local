package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/CoolkHz/muse-protocol-go/login"
)

func TestLoginDiagnosticsKnownCodes(t *testing.T) {
	for _, test := range []struct {
		code string
		want string
	}{
		{"network_error", "连接 Muse 登录服务失败"},
		{"read_failed", "读取 Muse 登录响应失败"},
		{"invalid_proxy", "代理配置无效"},
		{"missing_csrf", "非预期格式"},
		{"response_too_large", "非预期格式"},
		{"password_unavailable", "尚未开放密码登录"},
		{"password_state_unrecognized", "未识别的账号状态"},
		{"password_encryption_unavailable", "未返回预期的密码登录参数"},
		{"password_encryption_failed", "密码确认请求尚未提交"},
		{"session_not_authenticated", "会话验证未通过"},
		{"missing_session_cookie", "未取得所需会话 Cookie"},
		{"otp_not_confirmed_sent", "未确认验证码已发送"},
		{"invalid_otp", "验证码格式无效"},
		{"otp_unavailable", "未能取得验证码"},
		{"identity_mismatch", "账号身份与输入邮箱不匹配"},
		{"invalid_target", "登录请求构造失败"},
		{"invalid_payload", "登录请求构造失败"},
		{"invalid_request", "登录请求构造失败"},
		{"random_source_failed", "无法创建安全的登录请求标识"},
		{"manual_intervention", "要求人工处理或拒绝此次访问"},
		{"upstream_error", "登录未完成"},
	} {
		t.Run(test.code, func(t *testing.T) {
			err := &login.Error{Stage: "confirming_password", Code: test.code, Err: errors.New("raw-secret-response")}
			diagnostic := loginDiagnostic(fmt.Errorf("wrapped secret URL https://private.example/?token=secret: %w", err))
			if diagnostic.code != test.code || diagnostic.stage != "confirming_password" || diagnostic.httpStatus != 0 {
				t.Fatalf("lost allowlisted diagnostic %#v", diagnostic)
			}
			message := loginMessage(err)
			if !strings.Contains(message, test.want) || !strings.Contains(message, "stage=confirming_password") || !strings.Contains(message, "code="+test.code) {
				t.Fatalf("unexpected safe diagnostic %s", message)
			}
			if strings.Contains(message, "raw-secret") || strings.Contains(message, "https://") {
				t.Fatal("diagnostic leaked raw data")
			}
		})
	}
}

func TestLoginDiagnosticsHTTPAndContext(t *testing.T) {
	for _, test := range []struct {
		status int
		want   string
	}{
		{400, "可能与凭据、验证要求或登录协议有关"},
		{401, "可能与凭据、验证要求或登录协议有关"},
		{403, "使用资格和验证要求"},
		{429, "暂时限流"},
		{500, "登录服务暂时异常"},
		{503, "登录服务暂时异常"},
	} {
		err := &login.Error{Stage: "confirming_password", Code: "upstream_error", HTTPStatus: test.status}
		message := loginMessage(err)
		if !strings.Contains(message, test.want) || !strings.Contains(message, fmt.Sprintf("HTTP %d", test.status)) {
			t.Fatalf("unexpected HTTP diagnostic %s", message)
		}
		if strings.Contains(message, "密码错误") || strings.Contains(message, "没有分配") {
			t.Fatal("diagnostic inferred a cause not exposed by the SDK")
		}
	}
	if !strings.Contains(loginMessage(context.Canceled), "已取消") || !strings.Contains(loginMessage(context.DeadlineExceeded), "已超时") {
		t.Fatal("context diagnostic lost")
	}
	if !strings.Contains(loginMessage(login.ErrManualIntervention), "人工处理") {
		t.Fatal("manual intervention sentinel lost")
	}
}

func TestLoginDiagnosticsOmitUntrustedFields(t *testing.T) {
	for _, err := range []error{
		errors.New("raw-secret-password https://private.example/?token=secret"),
		&login.Error{Stage: "raw-secret-stage", Code: "raw-secret-code", HTTPStatus: 1000000, Err: errors.New("raw-secret-response")},
		&login.Error{Stage: "raw-secret-stage", Code: "network_error", HTTPStatus: -401, Err: errors.New("raw-secret-response")},
		&login.Error{Stage: "verifying", Code: "raw-secret-code", HTTPStatus: 401, Err: errors.New("raw-secret-response")},
	} {
		diagnostic := loginDiagnostic(err)
		status := LoginStatus{ID: "job", Stage: "failed", Done: true, Error: loginMessage(err),
			ErrorStage: diagnostic.stage, ErrorCode: diagnostic.code, HTTPStatus: diagnostic.httpStatus}
		encoded, marshalErr := json.Marshal(status)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if strings.Contains(string(encoded), "raw-secret") || strings.Contains(string(encoded), "https://") || strings.Contains(string(encoded), "1000000") {
			t.Fatalf("untrusted diagnostic leaked %s", encoded)
		}
	}
	unknown := loginDiagnostic(&login.Error{Stage: "raw-secret-stage", Code: "raw-secret-code", HTTPStatus: -1})
	if unknown.stage != "" || unknown.code != "" || unknown.httpStatus != 0 {
		t.Fatal("unknown diagnostic was not omitted")
	}
}

func TestSafeStagePreservesPasswordFlow(t *testing.T) {
	for _, stage := range []string{"checking_account", "encrypting_password", "confirming_password"} {
		if safeStage(stage) != stage || loginDiagnostic(&login.Error{Stage: stage}).stage != stage {
			t.Fatalf("password flow stage was lost %s", stage)
		}
	}
	if safeStage("https://secret.example/") != "initializing" {
		t.Fatal("untrusted progress stage was exposed")
	}
}

func TestLoginFailureStatusContainsOnlySafeDiagnostic(t *testing.T) {
	m, _ := testManager(t)
	m.loginFn = func(_ context.Context, options login.Options) (*login.Result, error) {
		options.OnStage("checking_account")
		options.OnStage("encrypting_password")
		options.OnStage("confirming_password")
		return nil, &login.Error{Stage: "confirming_password", Code: "upstream_error", HTTPStatus: 401,
			Err: errors.New("raw-secret-password https://private.example/?token=secret raw-response-body")}
	}
	w := httpCall(t, m, http.MethodPost, "/api/login", `{"email":"person@example.com","password":"raw-secret-password"}`)
	if w.Code != http.StatusAccepted {
		t.Fatal(w.Body.String())
	}
	job := waitLogin(t, m, "failed", true)
	if job.ErrorStage != "confirming_password" || job.ErrorCode != "upstream_error" || job.HTTPStatus != 401 {
		t.Fatalf("failure diagnostic not stored %#v", job)
	}
	w = httpCall(t, m, http.MethodGet, "/api/status", "")
	if strings.Contains(w.Body.String(), "raw-secret") || strings.Contains(w.Body.String(), "private.example") || strings.Contains(w.Body.String(), "raw-response-body") {
		t.Fatal("status exposed raw credential data")
	}
	for _, field := range []string{`"error_stage":"confirming_password"`, `"error_code":"upstream_error"`, `"http_status":401`} {
		if !strings.Contains(w.Body.String(), field) {
			t.Fatalf("missing structured diagnostic %s", field)
		}
	}
}

func TestLoginTimeoutKeepsLastStage(t *testing.T) {
	for _, stage := range []string{"initializing", "checking_account", "confirming_password", "waiting_otp", "verifying"} {
		t.Run(stage, func(t *testing.T) {
			status := LoginStatus{ID: "test-job", Method: "password", Stage: stage}
			setLoginFailure(&status, context.DeadlineExceeded)
			if status.Stage != "failed" || status.ErrorStage != stage || status.ErrorCode != "login_timeout" || status.Method != "password" {
				t.Fatalf("timeout lost its login stage %#v", status)
			}
			if !strings.Contains(status.Error, "stage="+stage) || !strings.Contains(status.Error, "已超时") {
				t.Fatal("timeout message omitted its stage")
			}
		})
	}
	status := LoginStatus{Stage: "raw-secret-stage"}
	setLoginFailure(&status, errors.New("raw-secret-error"))
	if strings.Contains(status.Error, "raw-secret") || status.ErrorStage != "" {
		t.Fatal("unknown failure stage leaked")
	}
}

func TestExplicitPasswordMethodDoesNotFallBackToOTP(t *testing.T) {
	m, _ := testManager(t)
	for _, body := range []string{
		`{"email":"person@example.com","method":"password","password":""}`,
		`{"email":"person@example.com","method":"otp","password":"test-password"}`,
		`{"email":"person@example.com","method":"unknown"}`,
	} {
		response := httpCall(t, m, http.MethodPost, "/api/login", body)
		if response.Code != http.StatusBadRequest || m.Status().Busy {
			t.Fatal("invalid login method started an upstream request")
		}
	}
	m.loginFn = func(_ context.Context, options login.Options) (*login.Result, error) {
		if options.GetOTP != nil || options.Password == "" {
			t.Error("password login unexpectedly entered OTP mode")
		}
		options.OnStage("confirming_password")
		return nil, context.DeadlineExceeded
	}
	response := httpCall(t, m, http.MethodPost, "/api/login", `{"email":"person@example.com","method":"password","password":"test-password"}`)
	if response.Code != http.StatusAccepted {
		t.Fatal(response.Body.String())
	}
	job := waitLogin(t, m, "failed", true)
	if job.Method != "password" || job.ErrorStage != "confirming_password" || job.ErrorCode != "login_timeout" {
		t.Fatalf("login mode or timeout phase was lost %#v", job)
	}
}
