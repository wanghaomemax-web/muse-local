package account

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/CoolkHz/muse-protocol-go/muse"
)

type sessionState struct {
	Status  string `json:"status"`
	VMState string `json:"vm_state"`
}

func (m *Manager) sessionChanged(_ string, info *muse.SessionInfo) {
	if info == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// Never retain VM identifiers or session credentials in diagnostics.
	status, state := "unknown", "unknown"
	switch info.Status {
	case "assigned", "unassigned", "unauthenticated":
		status = info.Status
	}
	switch strings.ToUpper(info.VMState) {
	case "RUNNING", "STOPPED", "STARTING", "STOPPING", "UNKNOWN", "PENDING", "SUSPENDED":
		state = strings.ToUpper(info.VMState)
	}
	m.lastSession = &sessionState{Status: status, VMState: state}
}

func (m *Manager) handleDiagnose(w http.ResponseWriter, r *http.Request) {
	var request struct {
		AccountID string `json:"account_id"`
	}
	if !decodeRequest(w, r, &request, true) {
		return
	}
	opCtx, finish, err := m.begin(r.Context())
	if err != nil {
		reserveError(w, err)
		return
	}
	defer finish()
	ids, err := m.candidates()
	if err != nil {
		writeError(w, http.StatusConflict, "账号池暂无可诊断的账号")
		return
	}
	id := ids[0]
	if request.AccountID != "" {
		found := false
		for _, candidate := range ids {
			if candidate == request.AccountID {
				id = candidate
				found = true
				break
			}
		}
		if !found {
			writeError(w, http.StatusNotFound, "指定账号不可用")
			return
		}
	}
	engine, ok := m.engine.(interface {
		Diagnose(context.Context, *muse.Account) (map[string]any, error)
	})
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "此后端不支持连接诊断")
		return
	}
	m.mu.Lock()
	m.lastSession = nil
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(opCtx, 90*time.Second)
	defer cancel()
	start := time.Now()
	result, callErr := engine.Diagnose(ctx, m.snapshot(id))
	out := map[string]any{"elapsed_ms": time.Since(start).Milliseconds(), "chat_submitted": false}
	m.mu.Lock()
	if m.lastSession != nil {
		copy := *m.lastSession
		out["session"] = copy
	}
	m.mu.Unlock()
	if callErr != nil {
		out["error"] = "连接诊断未完成"
	}
	if message, ok := result["error"].(string); ok {
		out["error"] = safeConnectionError(message)
	}
	for _, key := range []string{"vm_assigned", "notary_token"} {
		if v, ok := result[key].(bool); ok {
			out[key] = v
		}
	}
	for _, key := range []string{"model", "sessions"} {
		if probe, ok := result[key].(map[string]any); ok {
			if status, ok := probe["status"].(int); ok {
				out[key] = map[string]int{"status": status}
			} else {
				out[key] = map[string]string{"error": "网关请求未完成"}
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func safeConnectionError(message string) string {
	switch message {
	case "VM 未能启动":
		return "Muse 云端运行环境未能启动"
	case "muse.ai 未分配 VM":
		return "Muse 尚未提供可用的云端运行环境"
	case "会话未登录":
		return "Muse 会话未登录"
	case "无法建立 hatch 加密连接":
		return "无法连接 Muse 会话网关"
	case "context deadline exceeded":
		return "Muse 连接诊断超时"
	case "context canceled":
		return "连接诊断已取消"
	default:
		return "Muse 连接建立失败"
	}
}
