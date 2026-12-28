package account

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/CoolkHz/muse-protocol-go/login"
)

type loginErrorDiagnostic struct {
	stage      string
	code       string
	httpStatus int
}

func knownLoginStage(stage string) string {
	switch stage {
	case "initializing", "checking_account", "encrypting_password", "confirming_password",
		"sending_otp", "waiting_otp", "confirming", "verifying", "completed", "manual_intervention":
		return stage
	default:
		return ""
	}
}

func safeStage(stage string) string {
	if known := knownLoginStage(stage); known != "" {
		return known
	}
	return "initializing"
}

// The SDK currently constructs only these codes. Unknown values are omitted
// because external errors may contain credentials, response bodies, or URLs.
func knownLoginCode(code string) string {
	switch code {
	case "identity_mismatch", "invalid_otp", "invalid_payload", "invalid_proxy",
		"invalid_request", "invalid_target", "manual_intervention", "missing_csrf",
		"missing_session_cookie", "network_error", "otp_not_confirmed_sent", "otp_unavailable",
		"password_encryption_failed", "password_encryption_unavailable", "password_state_unrecognized",
		"password_unavailable", "random_source_failed", "read_failed", "response_too_large",
		"session_not_authenticated", "upstream_error":
		return code
	default:
		return ""
	}
}

func loginDiagnostic(err error) loginErrorDiagnostic {
	var diagnostic loginErrorDiagnostic
	var e *login.Error
	if errors.As(err, &e) && e != nil {
		diagnostic.stage = knownLoginStage(e.Stage)
		diagnostic.code = knownLoginCode(e.Code)
		if e.HTTPStatus >= 100 && e.HTTPStatus <= 599 {
			diagnostic.httpStatus = e.HTTPStatus
		}
	}
	return diagnostic
}

func loginMessage(err error) string {
	diagnostic := loginDiagnostic(err)
	return loginMessageWithDiagnostic(err, diagnostic)
}

func setLoginFailure(status *LoginStatus, err error) {
	diagnostic := loginDiagnostic(err)
	if diagnostic.stage == "" {
		diagnostic.stage = knownLoginStage(status.Stage)
	}
	if diagnostic.code == "" {
		if errors.Is(err, context.DeadlineExceeded) {
			diagnostic.code = "login_timeout"
		} else if errors.Is(err, context.Canceled) {
			diagnostic.code = "login_canceled"
		}
	}
	status.Stage = "failed"
	status.Error = loginMessageWithDiagnostic(err, diagnostic)
	status.ErrorStage = diagnostic.stage
	status.ErrorCode = diagnostic.code
	status.HTTPStatus = diagnostic.httpStatus
}

func loginMessageWithDiagnostic(err error, diagnostic loginErrorDiagnostic) string {
	message := loginFailureMessage(err, diagnostic)
	var parts []string
	if diagnostic.stage != "" {
		parts = append(parts, "stage="+diagnostic.stage)
	}
	if diagnostic.code != "" {
		parts = append(parts, "code="+diagnostic.code)
	}
	if diagnostic.httpStatus != 0 {
		parts = append(parts, "HTTP "+strconv.Itoa(diagnostic.httpStatus))
	}
	if len(parts) > 0 {
		message += "（" + strings.Join(parts, "，") + "）"
	}
	return message
}

func loginFailureMessage(err error, diagnostic loginErrorDiagnostic) string {
	if errors.Is(err, context.DeadlineExceeded) {
		switch diagnostic.stage {
		case "waiting_otp":
			return "等待邮箱验证码已超时，本次邮箱验证码登录未完成"
		case "initializing":
			return "Muse 登录初始化已超时，尚未进入密码确认阶段"
		case "checking_account":
			return "查询 Muse 账号登录方式已超时，尚未提交密码确认"
		case "confirming_password":
			return "等待 Muse 密码确认响应已超时，尚未取得密码校验结果"
		case "verifying":
			return "Muse 登录会话验证已超时，请检查官网登录状态及网络"
		}
		return "登录等待已超时，请检查本机网络及代理后再发起登录"
	}
	if errors.Is(err, context.Canceled) {
		return "登录任务已取消"
	}
	if errors.Is(err, login.ErrManualIntervention) || diagnostic.code == "manual_intervention" {
		return "Muse 要求人工处理或拒绝此次访问，请在官网查看账号状态、验证要求和设置"
	}
	if diagnostic.httpStatus == 429 {
		return "上游登录暂时限流，请停止重复提交并等待后再试"
	}
	if diagnostic.httpStatus >= 500 {
		return "Muse 登录服务暂时异常，请稍后再试"
	}
	switch diagnostic.code {
	case "network_error":
		return "连接 Muse 登录服务失败，请检查本机网络及代理。现有诊断无法区分 DNS、TLS 或代理连接问题"
	case "read_failed":
		return "读取 Muse 登录响应失败，请检查本机网络及代理稳定性"
	case "invalid_proxy":
		return "本机网络代理配置无效，请检查代理地址、协议和端口"
	case "missing_csrf", "response_too_large":
		return "Muse 登录初始化返回了非预期格式，可能存在协议变化或访问限制，请在官网确认可正常登录"
	case "password_unavailable":
		return "该账号尚未开放密码登录，请使用邮箱验证码"
	case "password_state_unrecognized":
		return "登录服务返回了未识别的账号状态，未提交密码，请在官网查看验证要求"
	case "password_encryption_unavailable":
		return "Muse 未返回预期的密码登录参数，可能存在登录协议兼容性问题"
	case "password_encryption_failed":
		return "本机未能完成密码登录数据封装，密码确认请求尚未提交"
	case "session_not_authenticated":
		return "Muse 登录后的会话验证未通过，尚无法确认账号已具备可用会话，请在官网检查登录状态和使用资格"
	case "missing_session_cookie":
		return "Muse 登录后未取得所需会话 Cookie，请在官网确认登录流程和账号设置已完成"
	case "otp_not_confirmed_sent":
		return "Muse 未确认验证码已发送，请在官网检查账号状态和验证要求"
	case "invalid_otp":
		return "验证码格式无效，需要 4 至 16 位数字"
	case "otp_unavailable":
		return "本机未能取得验证码，请重新发起登录并在等待验证码时输入"
	case "identity_mismatch":
		return "Muse 返回的账号身份与输入邮箱不匹配，已停止登录，请在官网确认所用账号"
	case "invalid_target", "invalid_payload", "invalid_request":
		return "本机登录请求构造失败，可能存在登录协议兼容性问题"
	case "random_source_failed":
		return "本机无法创建安全的登录请求标识，请检查操作系统运行状态"
	}
	if diagnostic.httpStatus == 400 || diagnostic.httpStatus == 401 {
		return "Muse 拒绝了此次登录请求，可能与凭据、验证要求或登录协议有关，请在官网确认账号状态"
	}
	if diagnostic.httpStatus >= 400 {
		return "Muse 拒绝了此次登录请求，请在官网检查账号状态、使用资格和验证要求"
	}
	return "登录未完成，请检查账号、验证码及网络。不要反复提交登录请求。"
}
