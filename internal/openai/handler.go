// Package openai exposes the supported Muse operations using OpenAI-style HTTP
// requests. Authentication and local-origin enforcement belong to the caller.
package openai

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"muse-local/internal/bridge"

	"github.com/CoolkHz/muse-protocol-go/muse"
)

const (
	maxRequestBytes = 36 << 20
	maxPromptBytes  = 512 << 10
	maxOutputBytes  = 128 << 20
)

type handler struct {
	backend  bridge.Backend
	mediaDir string
}

// New returns an HTTP handler. All its routes, including /media/, must be
// protected by the application's local API-key middleware.
func New(backend bridge.Backend, mediaDir string) http.Handler {
	return &handler{backend: backend, mediaDir: mediaDir}
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/v1/models":
		if requireMethod(w, r, http.MethodGet) {
			writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": []any{
				map[string]any{"id": "muse", "object": "model", "created": 0, "owned_by": "muse"},
				map[string]any{"id": "muse-image", "object": "model", "created": 0, "owned_by": "muse"},
			}})
		}
	case "/v1/chat/completions":
		if requireMethod(w, r, http.MethodPost) {
			h.chat(w, r)
		}
	case "/v1/images/generations":
		if requireMethod(w, r, http.MethodPost) {
			h.images(w, r)
		}
	case "/api/videos/generations":
		if requireMethod(w, r, http.MethodPost) {
			h.videos(w, r)
		}
	case "/api/library":
		if requireMethod(w, r, http.MethodGet) {
			h.library(w, r)
		}
	default:
		if strings.HasPrefix(r.URL.Path, "/media/") {
			if requireMethod(w, r, http.MethodGet) {
				h.media(w, r)
			}
			return
		}
		writeError(w, apiError{http.StatusNotFound, "not_found", "unsupported_endpoint", "此接口暂不支持。"})
	}
}

func requireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	writeError(w, apiError{http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "请求方法不支持。"})
	return false
}

type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type chatRequest struct {
	Model         string    `json:"model"`
	Messages      []message `json:"messages"`
	Stream        bool      `json:"stream"`
	N             *int      `json:"n"`
	StreamOptions *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
}

type apiError struct {
	status  int
	typ     string
	code    string
	message string
}

func (e apiError) payload() any {
	return map[string]any{"error": map[string]any{"message": e.message, "type": e.typ, "param": nil, "code": e.code}}
}

func invalid(message string) apiError {
	return apiError{http.StatusBadRequest, "invalid_request_error", "unsupported_or_invalid_request", message}
}

func readObject(w http.ResponseWriter, r *http.Request) (map[string]json.RawMessage, *apiError) {
	if ct := r.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(strings.ToLower(ct), "application/json") {
		e := invalid("请使用 application/json 请求正文。")
		return nil, &e
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	defer r.Body.Close()
	decoder := json.NewDecoder(r.Body)
	var object map[string]json.RawMessage
	if err := decoder.Decode(&object); err != nil {
		return nil, decodeError(err)
	}
	if object == nil {
		e := invalid("请求正文必须是 JSON 对象。")
		return nil, &e
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err != nil {
			return nil, decodeError(err)
		}
		e := invalid("请求正文只能包含一个 JSON 对象。")
		return nil, &e
	}
	return object, nil
}

func decodeError(err error) *apiError {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return &apiError{http.StatusRequestEntityTooLarge, "invalid_request_error", "request_too_large", "请求正文不能超过 36 MiB。"}
	}
	e := invalid("请求正文不是有效的 JSON。")
	return &e
}

func unsupported(object map[string]json.RawMessage, fields ...string) bool {
	for _, name := range fields {
		if value, ok := object[name]; ok && string(value) != "null" {
			return true
		}
	}
	return false
}

func (h *handler) chat(w http.ResponseWriter, r *http.Request) {
	object, parseErr := readObject(w, r)
	if parseErr != nil {
		writeError(w, *parseErr)
		return
	}
	if unsupported(object, "tools", "tool_choice", "functions", "function_call", "response_format", "audio", "modalities", "prediction", "reasoning_effort", "stop", "logprobs", "top_logprobs", "logit_bias", "seed", "temperature", "top_p", "presence_penalty", "frequency_penalty", "max_tokens", "max_completion_tokens") {
		writeError(w, invalid("Muse 使用上游默认参数，暂不支持工具调用、结构化输出、采样参数或输出长度限制，请移除这些字段。"))
		return
	}
	encoded, _ := json.Marshal(object)
	var request chatRequest
	if err := json.Unmarshal(encoded, &request); err != nil {
		writeError(w, invalid("聊天请求字段的格式不正确。"))
		return
	}
	if request.Model != "" && request.Model != "muse" {
		writeError(w, invalid("聊天模型请使用 muse，它代表 Muse 上游默认模型。"))
		return
	}
	if request.N != nil && *request.N != 1 {
		writeError(w, invalid("每次聊天请求只支持一个回复，n 必须为 1。"))
		return
	}
	prompt, refs, err := buildPrompt(request.Messages)
	if err != nil {
		writeError(w, invalid(err.Error()))
		return
	}
	if h.backend == nil {
		writeError(w, apiError{http.StatusServiceUnavailable, "server_error", "backend_unavailable", "本地服务尚未就绪。"})
		return
	}
	id := "chatcmpl-" + newID()
	created := time.Now().Unix()
	if request.Stream {
		h.streamChat(w, r, id, created, prompt, refs, request.StreamOptions != nil && request.StreamOptions.IncludeUsage)
		return
	}
	result, err := h.backend.Chat(r.Context(), prompt, refs, nil)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	if result == nil {
		writeUpstreamError(w, errors.New("empty backend result"))
		return
	}
	content := result.Text + mediaMarkdown(result.Media)
	writeJSON(w, http.StatusOK, map[string]any{
		"id": id, "object": "chat.completion", "created": created, "model": "muse",
		"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": content}, "finish_reason": "stop"}},
		// The upstream SDK supplies no token counts. Null avoids inventing usage.
		"usage": nil,
	})
}

func buildPrompt(messages []message) (string, []muse.RefImage, error) {
	if len(messages) == 0 || len(messages) > 128 {
		return "", nil, errors.New("messages 必须包含 1 至 128 条消息。")
	}
	if messages[len(messages)-1].Role != "user" {
		return "", nil, errors.New("最后一条消息必须来自 user。")
	}
	var prompt strings.Builder
	var refs []muse.RefImage
	totalRefBytes := 0
	for _, msg := range messages {
		switch msg.Role {
		case "system", "developer", "user", "assistant":
		default:
			return "", nil, errors.New("仅支持 system、developer、user 和 assistant 消息角色。")
		}
		text, images, err := messageContent(msg.Content)
		if err != nil {
			return "", nil, err
		}
		if len(images) > 0 && msg.Role != "user" {
			return "", nil, errors.New("只有 user 消息可以附带参考图片。")
		}
		for _, ref := range images {
			totalRefBytes += len(ref.Data)
			if len(refs) >= muse.MaxRefImages || totalRefBytes > muse.MaxRefTotalBytes {
				return "", nil, errors.New("每次请求最多 4 张参考图片，图片原始数据合计不能超过 24 MiB。")
			}
			refs = append(refs, ref)
		}
		prompt.WriteString("[" + strings.ToUpper(msg.Role) + "]\n")
		prompt.WriteString(text)
		if len(images) > 0 {
			prompt.WriteString("\n[此消息附有参考图片]")
		}
		prompt.WriteString("\n\n")
		if prompt.Len() > maxPromptBytes {
			return "", nil, errors.New("聊天文本和上下文合计不能超过 512 KiB，请缩短历史消息。")
		}
	}
	lastText, lastImages, _ := messageContent(messages[len(messages)-1].Content)
	if strings.TrimSpace(lastText) == "" && len(lastImages) == 0 {
		return "", nil, errors.New("最后一条用户消息不能为空。")
	}
	prompt.WriteString("[ASSISTANT]\n")
	return prompt.String(), refs, nil
}

func messageContent(raw json.RawMessage) (string, []muse.RefImage, error) {
	var text string
	if err := json.Unmarshal(raw, &text); err == nil && string(raw) != "null" {
		return text, nil, nil
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, &parts) != nil || parts == nil {
		return "", nil, errors.New("消息 content 必须是文本或包含 text、image_url 的数组。")
	}
	if len(parts) > 132 {
		return "", nil, errors.New("消息内容分段过多。")
	}
	var texts []string
	var refs []muse.RefImage
	for _, part := range parts {
		switch part.Type {
		case "text":
			texts = append(texts, part.Text)
		case "image_url":
			if len(refs) >= muse.MaxRefImages {
				return "", nil, errors.New("每次请求最多 4 张参考图片。")
			}
			ref, err := imageDataURL(part.ImageURL.URL)
			if err != nil {
				return "", nil, err
			}
			refs = append(refs, ref)
		default:
			return "", nil, errors.New("消息内容仅支持 text 和 image_url，不支持音频或文件输入。")
		}
	}
	return strings.Join(texts, "\n"), refs, nil
}

func imageDataURL(value string) (muse.RefImage, error) {
	meta, encoded, ok := strings.Cut(value, ",")
	if !ok || !strings.HasPrefix(meta, "data:") || !strings.HasSuffix(meta, ";base64") {
		return muse.RefImage{}, errors.New("参考图片必须使用 base64 data URL，不会下载远程图片地址。")
	}
	mime := strings.TrimSuffix(strings.TrimPrefix(meta, "data:"), ";base64")
	switch mime {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
	default:
		return muse.RefImage{}, errors.New("参考图片仅支持 PNG、JPEG、WebP 或 GIF。")
	}
	if len(encoded) > base64.StdEncoding.EncodedLen(muse.MaxRefImageBytes) {
		return muse.RefImage{}, errors.New("单张参考图片原始数据不能超过 10 MiB。")
	}
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(data) == 0 || len(data) > muse.MaxRefImageBytes {
		return muse.RefImage{}, errors.New("参考图片的 base64 数据无效或超过 10 MiB。")
	}
	if http.DetectContentType(data) != mime {
		return muse.RefImage{}, errors.New("参考图片数据与声明的图片格式不一致。")
	}
	return muse.RefImage{Data: data, Mime: mime}, nil
}

func (h *handler) streamChat(w http.ResponseWriter, r *http.Request, id string, created int64, prompt string, refs []muse.RefImage, includeUsage bool) {
	if _, ok := w.(http.Flusher); !ok {
		writeError(w, apiError{http.StatusInternalServerError, "server_error", "streaming_unavailable", "本地 HTTP 服务不支持流式响应。"})
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	var mu sync.Mutex
	started := false
	writeFailed := false
	var emitted strings.Builder
	writeEvent := func(payload any) bool {
		if writeFailed || ctx.Err() != nil {
			return false
		}
		data, err := json.Marshal(payload)
		if err == nil {
			_, err = fmt.Fprintf(w, "data: %s\n\n", data)
		}
		if err != nil {
			writeFailed = true
			cancel()
			return false
		}
		w.(http.Flusher).Flush()
		return true
	}
	chunk := func(delta any, finish any) any {
		return map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": "muse",
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
	}
	start := func() {
		if started {
			return
		}
		started = true
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		writeEvent(chunk(map[string]string{"role": "assistant", "content": ""}, nil))
	}
	result, err := h.backend.Chat(ctx, prompt, refs, func(delta string) {
		if delta == "" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if emitted.Len()+len(delta) > maxOutputBytes {
			cancel()
			return
		}
		start()
		if writeEvent(chunk(map[string]string{"content": delta}, nil)) {
			emitted.WriteString(delta)
		}
	})
	mu.Lock()
	defer mu.Unlock()
	if ctx.Err() != nil {
		if !started && r.Context().Err() == nil {
			writeUpstreamError(w, ctx.Err())
		}
		return
	}
	if err != nil {
		if !started {
			writeUpstreamError(w, err)
			return
		}
		writeEvent(classifyError(err).payload())
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		w.(http.Flusher).Flush()
		return
	}
	if result == nil {
		if !started {
			writeUpstreamError(w, errors.New("empty backend result"))
			return
		}
		writeEvent(classifyError(errors.New("empty backend result")).payload())
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		w.(http.Flusher).Flush()
		return
	}
	start()
	// A backend may buffer its final text. Emit only the suffix not already sent.
	if emitted.Len() == 0 {
		if result.Text != "" {
			writeEvent(chunk(map[string]string{"content": result.Text}, nil))
		}
	} else if strings.HasPrefix(result.Text, emitted.String()) && len(result.Text) > emitted.Len() {
		writeEvent(chunk(map[string]string{"content": result.Text[emitted.Len():]}, nil))
	}
	if media := mediaMarkdown(result.Media); media != "" {
		writeEvent(chunk(map[string]string{"content": media}, nil))
	}
	writeEvent(chunk(map[string]string{}, "stop"))
	if includeUsage {
		writeEvent(map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": "muse", "choices": []any{}, "usage": nil})
	}
	if !writeFailed && ctx.Err() == nil {
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		w.(http.Flusher).Flush()
	}
}

type imageRequest struct {
	Model          string `json:"model"`
	Prompt         string `json:"prompt"`
	N              *int   `json:"n"`
	ResponseFormat string `json:"response_format"`
	Size           string `json:"size"`
}

func (h *handler) images(w http.ResponseWriter, r *http.Request) {
	object, parseErr := readObject(w, r)
	if parseErr != nil {
		writeError(w, *parseErr)
		return
	}
	if unsupported(object, "quality", "style", "background", "output_format", "output_compression", "moderation", "partial_images", "stream") {
		writeError(w, invalid("图片生成暂不支持质量、风格、背景、输出格式或流式参数，请在 prompt 中描述需求。"))
		return
	}
	encoded, _ := json.Marshal(object)
	var request imageRequest
	if err := json.Unmarshal(encoded, &request); err != nil {
		writeError(w, invalid("图片请求字段的格式不正确。"))
		return
	}
	if request.Model != "" && request.Model != "muse-image" && request.Model != "muse" {
		writeError(w, invalid("图片生成模型请使用 muse-image。"))
		return
	}
	if strings.TrimSpace(request.Prompt) == "" || len(request.Prompt) > maxPromptBytes {
		writeError(w, invalid("prompt 不能为空且不能超过 512 KiB。"))
		return
	}
	n := 1
	if request.N != nil {
		n = *request.N
	}
	if n < 1 || n > 4 {
		writeError(w, invalid("图片数量 n 必须在 1 至 4 之间，实际张数由上游结果决定。"))
		return
	}
	if request.ResponseFormat == "" {
		request.ResponseFormat = "b64_json"
	}
	if request.ResponseFormat != "b64_json" && request.ResponseFormat != "url" {
		writeError(w, invalid("response_format 仅支持 b64_json 或 url。"))
		return
	}
	prompt := request.Prompt
	if n > 1 {
		prompt += fmt.Sprintf("\n请生成 %d 张图片。", n)
	}
	if request.Size != "" && request.Size != "auto" {
		width, height, ok := strings.Cut(request.Size, "x")
		widthNum, e1 := strconv.Atoi(width)
		heightNum, e2 := strconv.Atoi(height)
		if !ok || e1 != nil || e2 != nil || widthNum < 64 || heightNum < 64 || widthNum > 8192 || heightNum > 8192 {
			writeError(w, invalid("size 请使用 auto 或 64 至 8192 范围的宽x高。"))
			return
		}
		// Size is a natural-language request. The upstream chooses actual dimensions.
		prompt += fmt.Sprintf("\n期望图片尺寸为 %d×%d 像素。", widthNum, heightNum)
	}
	if h.backend == nil {
		writeError(w, apiError{http.StatusServiceUnavailable, "server_error", "backend_unavailable", "本地服务尚未就绪。"})
		return
	}
	files, err := h.backend.Generate(r.Context(), muse.GenRequest{Prompt: prompt, Kind: "image", N: n})
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	if len(files) == 0 {
		writeUpstreamError(w, &muse.NoRetry{Err: errors.New("no images returned")})
		return
	}
	if len(files) > n {
		files = files[:n]
	}
	data := make([]any, 0, len(files))
	for _, file := range files {
		if file.Mime != "image/png" && file.Mime != "image/jpeg" && file.Mime != "image/webp" && file.Mime != "image/gif" {
			writeUpstreamError(w, &muse.NoRetry{Err: errors.New("unsupported image result")})
			return
		}
		item := map[string]any{"revised_prompt": request.Prompt, "mime_type": file.Mime, "width": file.Width, "height": file.Height}
		if request.ResponseFormat == "url" {
			if !safeFilename(file.Filename) {
				writeUpstreamError(w, &muse.NoRetry{Err: errors.New("invalid media result")})
				return
			}
			item["url"] = mediaURL(file.Filename)
		} else {
			contents, err := h.readMedia(file.Filename)
			if err != nil {
				writeUpstreamError(w, &muse.NoRetry{Err: err})
				return
			}
			if http.DetectContentType(contents) != file.Mime {
				writeUpstreamError(w, &muse.NoRetry{Err: errors.New("invalid media result")})
				return
			}
			item["b64_json"] = base64.StdEncoding.EncodeToString(contents)
		}
		data = append(data, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"created": time.Now().Unix(), "data": data})
}

func safeFilename(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\:\x00\r\n") && filepath.Base(name) == name
}

func mediaURL(name string) string { return "/media/" + url.PathEscape(name) }

func mediaMarkdown(files []muse.Media) string {
	var out strings.Builder
	for _, file := range files {
		if !safeFilename(file.Filename) {
			continue
		}
		label := "生成文件"
		if strings.HasPrefix(file.Mime, "image/") {
			label = "生成图片"
		} else if strings.HasPrefix(file.Mime, "video/") {
			label = "生成视频"
		}
		fmt.Fprintf(&out, "\n\n[%s](%s)", label, mediaURL(file.Filename))
	}
	return out.String()
}

// openMedia rejects path components and symlinks. The media directory is trusted
// application storage, and callers never choose a different root directory.
func (h *handler) openMedia(name string) (*os.File, os.FileInfo, error) {
	if !safeFilename(name) {
		return nil, nil, os.ErrNotExist
	}
	path := filepath.Join(h.mediaDir, name)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil, os.ErrNotExist
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) || !actual.Mode().IsRegular() {
		file.Close()
		return nil, nil, os.ErrNotExist
	}
	return file, actual, nil
}

func (h *handler) readMedia(name string) ([]byte, error) {
	file, info, err := h.openMedia(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if info.Size() <= 0 || info.Size() > maxOutputBytes {
		return nil, errors.New("media file exceeds response limit")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxOutputBytes+1))
	if len(data) > maxOutputBytes {
		return nil, errors.New("media file exceeds response limit")
	}
	return data, err
}

func (h *handler) media(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/media/")
	file, info, err := h.openMedia(name)
	if err != nil {
		writeError(w, apiError{http.StatusNotFound, "not_found", "media_not_found", "生成文件不存在。"})
		return
	}
	defer file.Close()
	var sniff [512]byte
	n, err := file.Read(sniff[:])
	if err != nil && err != io.EOF {
		writeError(w, apiError{http.StatusInternalServerError, "server_error", "media_unreadable", "暂时无法读取生成文件。"})
		return
	}
	mime := http.DetectContentType(sniff[:n])
	if !strings.HasPrefix(mime, "image/") && !strings.HasPrefix(mime, "video/") && !strings.HasPrefix(mime, "audio/") {
		mime = "application/octet-stream"
		w.Header().Set("Content-Disposition", "attachment")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		writeError(w, apiError{http.StatusInternalServerError, "server_error", "media_unreadable", "暂时无法读取生成文件。"})
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, info.Name(), info.ModTime(), file)
}

func classifyError(err error) apiError {
	var result apiError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		result = apiError{http.StatusGatewayTimeout, "server_error", "upstream_timeout", "等待 Muse 超时。上游任务和计费可能仍在继续，请检查结果后再重试。"}
	case errors.Is(err, context.Canceled):
		result = apiError{http.StatusRequestTimeout, "server_error", "request_canceled", "已停止本地等待，上游任务和计费可能仍在继续。"}
	default:
		switch muse.KindOf(err) {
		case muse.KindAuth:
			result = apiError{http.StatusUnauthorized, "authentication_error", "muse_authentication_required", "Muse 会话不可用，请在账号管理中重新登录或完成官网验证。"}
		case muse.KindQuota:
			result = apiError{http.StatusTooManyRequests, "insufficient_quota", "insufficient_quota", "Muse 账号额度不足，请检查用量。"}
		case muse.KindRateLimit:
			result = apiError{http.StatusTooManyRequests, "rate_limit_error", "rate_limit_exceeded", "Muse 请求受限或账号暂时不可用，请稍后再试。"}
		case muse.KindBadRequest:
			result = invalid("Muse 无法接受此请求，请检查输入内容。")
		case muse.KindRefusal:
			result = apiError{http.StatusBadRequest, "invalid_request_error", "generation_refused", "Muse 未返回请求的生成内容，请检查提示词与内容限制。"}
		default:
			result = apiError{http.StatusBadGateway, "server_error", "upstream_error", "Muse 请求未完成，请检查服务状态与本地文件后再决定是否重试。"}
		}
	}
	var noRetry *muse.NoRetry
	if errors.As(err, &noRetry) {
		result.code = "task_may_have_been_submitted"
		result.message += " 任务可能已提交或已生成，请勿自动重复发送。"
	}
	return result
}

func writeUpstreamError(w http.ResponseWriter, err error) {
	if delay := muse.RetryAfterOf(err); delay > 0 {
		seconds := math.Ceil(delay.Seconds())
		if seconds > 86400 {
			seconds = 86400
		}
		w.Header().Set("Retry-After", strconv.Itoa(int(seconds)))
	}
	writeError(w, classifyError(err))
}

func writeError(w http.ResponseWriter, err apiError) { writeJSON(w, err.status, err.payload()) }

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func newID() string {
	var value [12]byte
	if _, err := rand.Read(value[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(value[:])
}
