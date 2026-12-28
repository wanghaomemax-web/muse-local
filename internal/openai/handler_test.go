package openai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CoolkHz/muse-protocol-go/muse"
)

type fakeBackend struct {
	chat     func(context.Context, string, []muse.RefImage, func(string)) (*muse.ChatResult, error)
	generate func(context.Context, muse.GenRequest) ([]muse.Media, error)
	calls    atomic.Int32
}

func (f *fakeBackend) Chat(ctx context.Context, prompt string, refs []muse.RefImage, delta func(string)) (*muse.ChatResult, error) {
	f.calls.Add(1)
	if f.chat != nil {
		return f.chat(ctx, prompt, refs, delta)
	}
	if delta != nil {
		delta("你好")
	}
	return &muse.ChatResult{Text: "你好"}, nil
}

func (f *fakeBackend) Generate(ctx context.Context, request muse.GenRequest) ([]muse.Media, error) {
	f.calls.Add(1)
	if f.generate != nil {
		return f.generate(ctx, request)
	}
	return nil, errors.New("unimplemented fake generation")
}

func request(t *testing.T, handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	return response
}

func payload(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", response.Body.String(), err)
	}
	return out
}

func sseEvents(t *testing.T, response *httptest.ResponseRecorder) []map[string]any {
	t.Helper()
	var events []map[string]any
	var done int
	blocks := strings.Split(response.Body.String(), "\n\n")
	for _, block := range blocks {
		if strings.TrimSpace(block) == "" {
			continue
		}
		if !strings.HasPrefix(block, "data: ") {
			t.Fatalf("bad event %q", block)
		}
		value := strings.TrimPrefix(block, "data: ")
		if value == "[DONE]" {
			done++
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(value), &event); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	if done != 1 {
		t.Fatalf("wanted one done event, got %d in %s", done, response.Body.String())
	}
	return events
}

func eventContent(events []map[string]any) string {
	var text strings.Builder
	for _, event := range events {
		choices, _ := event["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		choice := choices[0].(map[string]any)
		delta := choice["delta"].(map[string]any)
		value, _ := delta["content"].(string)
		text.WriteString(value)
	}
	return text.String()
}

const simpleChat = `{"model":"muse","messages":[{"role":"user","content":"你好"}]}`

func TestModelsAndMethods(t *testing.T) {
	h := New(nil, t.TempDir())
	response := request(t, h, http.MethodGet, "/v1/models", "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"muse-image"`) || !strings.Contains(response.Body.String(), `"muse"`) {
		t.Fatal(response.Code, response.Body.String())
	}
	response = request(t, h, http.MethodPost, "/v1/models", `{}`)
	if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != "GET" {
		t.Fatal(response.Code, response.Header())
	}
	response = request(t, h, http.MethodGet, "/v1/unknown", "")
	if response.Code != http.StatusNotFound {
		t.Fatal(response.Code)
	}
}

func TestChatNonstreamAndContext(t *testing.T) {
	backend := &fakeBackend{chat: func(ctx context.Context, prompt string, refs []muse.RefImage, callback func(string)) (*muse.ChatResult, error) {
		for _, expected := range []string{"[SYSTEM]\nBe concise", "[USER]\nFirst", "[ASSISTANT]\nAnswer", "[USER]\nNext"} {
			if !strings.Contains(prompt, expected) {
				t.Errorf("missing %q in %q", expected, prompt)
			}
		}
		if callback != nil || len(refs) != 0 {
			t.Fatal("unexpected callback or refs")
		}
		return &muse.ChatResult{Text: "答复", Media: []muse.Media{{Filename: "image 1.png", Mime: "image/png"}}}, nil
	}}
	body := `{"model":"muse","messages":[{"role":"system","content":"Be concise"},{"role":"user","content":"First"},{"role":"assistant","content":"Answer"},{"role":"user","content":"Next"}]}`
	response := request(t, New(backend, t.TempDir()), http.MethodPost, "/v1/chat/completions", body)
	if response.Code != http.StatusOK {
		t.Fatal(response.Code, response.Body.String())
	}
	out := payload(t, response)
	if out["object"] != "chat.completion" || out["model"] != "muse" || out["usage"] != nil {
		t.Fatal(out)
	}
	choice := out["choices"].([]any)[0].(map[string]any)
	content := choice["message"].(map[string]any)["content"].(string)
	if content != "答复\n\n[生成图片](/media/image%201.png)" || choice["finish_reason"] != "stop" {
		t.Fatal(content, choice)
	}
}

func TestChatStream(t *testing.T) {
	backend := &fakeBackend{chat: func(ctx context.Context, prompt string, refs []muse.RefImage, delta func(string)) (*muse.ChatResult, error) {
		delta("你")
		delta("好")
		return &muse.ChatResult{Text: "你好，世界", Media: []muse.Media{{Filename: "clip.mp4", Mime: "video/mp4"}}}, nil
	}}
	body := `{"model":"muse","messages":[{"role":"user","content":"你好"}],"stream":true,"stream_options":{"include_usage":true}}`
	response := request(t, New(backend, t.TempDir()), http.MethodPost, "/v1/chat/completions", body)
	if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatal(response.Code, response.Body.String())
	}
	events := sseEvents(t, response)
	if text := eventContent(events); text != "你好，世界\n\n[生成视频](/media/clip.mp4)" {
		t.Fatal(text)
	}
	if choices := events[len(events)-1]["choices"].([]any); len(choices) != 0 || events[len(events)-1]["usage"] != nil {
		t.Fatal(events[len(events)-1])
	}
	for _, event := range events {
		if event["id"] != events[0]["id"] || event["model"] != "muse" {
			t.Fatal("inconsistent stream identity", events)
		}
	}
}

func TestChatStreamBufferedText(t *testing.T) {
	backend := &fakeBackend{chat: func(context.Context, string, []muse.RefImage, func(string)) (*muse.ChatResult, error) {
		return &muse.ChatResult{Text: "buffered answer"}, nil
	}}
	body := strings.TrimSuffix(simpleChat, "}") + `,"stream":true}`
	response := request(t, New(backend, t.TempDir()), http.MethodPost, "/v1/chat/completions", body)
	if got := eventContent(sseEvents(t, response)); got != "buffered answer" {
		t.Fatal(got)
	}
}

func TestStreamErrorBeforeAndAfterFirstDelta(t *testing.T) {
	for _, started := range []bool{false, true} {
		t.Run(fmt.Sprint(started), func(t *testing.T) {
			backend := &fakeBackend{chat: func(ctx context.Context, prompt string, refs []muse.RefImage, delta func(string)) (*muse.ChatResult, error) {
				if started {
					delta("partial")
				}
				return nil, &muse.NoRetry{Err: &muse.Error{Kind: muse.KindRateLimit, Msg: "SECRET_COOKIE"}}
			}}
			body := strings.TrimSuffix(simpleChat, "}") + `,"stream":true}`
			response := request(t, New(backend, t.TempDir()), http.MethodPost, "/v1/chat/completions", body)
			if backend.calls.Load() != 1 || strings.Contains(response.Body.String(), "SECRET") || !strings.Contains(response.Body.String(), "task_may_have_been_submitted") {
				t.Fatal(response.Code, response.Body.String())
			}
			if started {
				if response.Code != http.StatusOK {
					t.Fatal(response.Code)
				}
				events := sseEvents(t, response)
				if events[len(events)-1]["error"] == nil {
					t.Fatal(events)
				}
			} else if response.Code != http.StatusTooManyRequests {
				t.Fatal(response.Code, response.Body.String())
			}
		})
	}
}

func TestMalformedAndUnsupportedChat(t *testing.T) {
	backend := &fakeBackend{}
	h := New(backend, t.TempDir())
	cases := []string{
		``, `null`, `[]`, `42`, `{`, `{} {}`, `{} nonsense`,
		`{"messages":[]}`, `{"messages":[{"role":"user","content":""}]}`,
		`{"model":"gpt-4","messages":[{"role":"user","content":"test"}]}`,
		`{"messages":[{"role":"tool","content":"test"}]}`,
		`{"messages":[{"role":"assistant","content":"test"}]}`,
		`{"messages":[{"role":"user","content":null}]}`,
		`{"messages":[{"role":"user","content":{"text":"bad"}}]}`,
		`{"messages":[{"role":"user","content":[{"type":"input_audio"}]}]}`,
		strings.TrimSuffix(simpleChat, "}") + `,"tools":[]}`,
		strings.TrimSuffix(simpleChat, "}") + `,"tool_choice":"auto"}`,
		strings.TrimSuffix(simpleChat, "}") + `,"response_format":{"type":"json_object"}}`,
		strings.TrimSuffix(simpleChat, "}") + `,"max_tokens":100}`,
		strings.TrimSuffix(simpleChat, "}") + `,"temperature":0.7}`,
		strings.TrimSuffix(simpleChat, "}") + `,"n":2}`,
		strings.TrimSuffix(simpleChat, "}") + `,"stream":"yes"}`,
	}
	for _, body := range cases {
		response := request(t, h, http.MethodPost, "/v1/chat/completions", body)
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s produced %d %s", body, response.Code, response.Body.String())
		}
	}
	if backend.calls.Load() != 0 {
		t.Fatal("invalid requests reached backend")
	}
	long := `{"messages":[{"role":"user","content":"` + strings.Repeat("x", maxPromptBytes+1) + `"}]}`
	response := request(t, h, http.MethodPost, "/v1/chat/completions", long)
	if response.Code != http.StatusBadRequest {
		t.Fatal(response.Code)
	}
}

var pngData = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13, 'I', 'H', 'D', 'R'}

func TestImageReference(t *testing.T) {
	uri := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngData)
	backend := &fakeBackend{chat: func(ctx context.Context, prompt string, refs []muse.RefImage, delta func(string)) (*muse.ChatResult, error) {
		if len(refs) != 1 || refs[0].Mime != "image/png" || !bytes.Equal(refs[0].Data, pngData) {
			t.Fatal(refs)
		}
		return &muse.ChatResult{Text: "ok"}, nil
	}}
	body := fmt.Sprintf(`{"messages":[{"role":"user","content":[{"type":"text","text":"describe"},{"type":"image_url","image_url":{"url":%q}}]}]}`, uri)
	response := request(t, New(backend, t.TempDir()), http.MethodPost, "/v1/chat/completions", body)
	if response.Code != http.StatusOK {
		t.Fatal(response.Code, response.Body.String())
	}
	for _, bad := range []string{"https://127.0.0.1/private.png", "file:///secret", "data:image/svg+xml;base64,PHN2Zz4=", "data:image/png;base64,AAAA", "data:image/png;base64,!!!"} {
		badBody := strings.Replace(body, uri, bad, 1)
		response := request(t, New(backend, t.TempDir()), http.MethodPost, "/v1/chat/completions", badBody)
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", bad, response.Code, response.Body.String())
		}
	}
}

func TestReferenceLimits(t *testing.T) {
	uri := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngData)
	part := fmt.Sprintf(`{"type":"image_url","image_url":{"url":%q}}`, uri)
	body := `{"messages":[{"role":"user","content":[` + strings.TrimSuffix(strings.Repeat(part+",", 5), ",") + `]}]}`
	backend := &fakeBackend{}
	response := request(t, New(backend, t.TempDir()), http.MethodPost, "/v1/chat/completions", body)
	if response.Code != http.StatusBadRequest || backend.calls.Load() != 0 {
		t.Fatal(response.Code, response.Body.String())
	}
	_, err := imageDataURL("data:image/png;base64," + strings.Repeat("A", base64.StdEncoding.EncodedLen(muse.MaxRefImageBytes)+4))
	if err == nil {
		t.Fatal("oversize image accepted")
	}
	largeImage := append(append([]byte{}, pngData...), make([]byte, 9<<20)...)
	largeURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(largeImage)
	messageJSON := fmt.Sprintf(`{"role":"user","content":[{"type":"image_url","image_url":{"url":%q}},{"type":"image_url","image_url":{"url":%q}},{"type":"image_url","image_url":{"url":%q}}]}`, largeURL, largeURL, largeURL)
	var messages []message
	if err := json.Unmarshal([]byte("["+messageJSON+"]"), &messages); err != nil {
		t.Fatal(err)
	}
	if _, _, err := buildPrompt(messages); err == nil {
		t.Fatal("reference total limit not enforced")
	}
}

func TestImageGenerationFormatsAndParameters(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "generated.png"), pngData, 0600); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"b64_json", "url", ""} {
		backend := &fakeBackend{generate: func(ctx context.Context, gen muse.GenRequest) ([]muse.Media, error) {
			if gen.Kind != "image" || gen.N != 2 || !strings.Contains(gen.Prompt, "生成 2 张") || !strings.Contains(gen.Prompt, "1024×768") {
				t.Fatal(gen)
			}
			return []muse.Media{{Filename: "generated.png", Mime: "image/png", Width: 1024, Height: 768}}, nil
		}}
		body := fmt.Sprintf(`{"model":"muse-image","prompt":"a mountain","n":2,"size":"1024x768","response_format":%q}`, format)
		response := request(t, New(backend, dir), http.MethodPost, "/v1/images/generations", body)
		if response.Code != http.StatusOK {
			t.Fatal(response.Code, response.Body.String())
		}
		item := payload(t, response)["data"].([]any)[0].(map[string]any)
		if format == "url" {
			if item["url"] != "/media/generated.png" {
				t.Fatal(item)
			}
		} else if item["b64_json"] != base64.StdEncoding.EncodeToString(pngData) {
			t.Fatal(item)
		}
	}
}

func TestImageGenerationValidation(t *testing.T) {
	backend := &fakeBackend{}
	h := New(backend, t.TempDir())
	for _, body := range []string{
		`{}`, `{"prompt":" "}`, `{"prompt":"ok","model":"dall-e-3"}`,
		`{"prompt":"ok","n":0}`, `{"prompt":"ok","n":5}`,
		`{"prompt":"ok","size":"32x768"}`, `{"prompt":"ok","size":"x"}`,
		`{"prompt":"ok","response_format":"png"}`, `{"prompt":"ok","quality":"hd"}`,
	} {
		response := request(t, h, http.MethodPost, "/v1/images/generations", body)
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, response.Code, response.Body.String())
		}
	}
	if backend.calls.Load() != 0 {
		t.Fatal("invalid generation submitted")
	}
}

func TestImageGenerationReadFailureNotRetried(t *testing.T) {
	backend := &fakeBackend{generate: func(context.Context, muse.GenRequest) ([]muse.Media, error) {
		return []muse.Media{{Filename: "missing.png", Mime: "image/png"}}, nil
	}}
	response := request(t, New(backend, t.TempDir()), http.MethodPost, "/v1/images/generations", `{"prompt":"ok"}`)
	if response.Code != http.StatusBadGateway || backend.calls.Load() != 1 || !strings.Contains(response.Body.String(), "task_may_have_been_submitted") {
		t.Fatal(response.Code, response.Body.String())
	}
}

func TestMediaAndPathSafety(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "picture.png"), pngData, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "payload.html"), []byte("<html><script>alert(1)</script></html>"), 0600); err != nil {
		t.Fatal(err)
	}
	h := New(nil, dir)
	response := request(t, h, http.MethodGet, "/media/picture.png", "")
	if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), pngData) || response.Header().Get("Content-Type") != "image/png" {
		t.Fatal(response.Code, response.Body.String(), response.Header())
	}
	response = request(t, h, http.MethodGet, "/media/payload.html", "")
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/octet-stream" || response.Header().Get("Content-Disposition") != "attachment" || response.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal(response.Code, response.Header())
	}
	for _, path := range []string{"/media/../picture.png", "/media/%2e%2e/picture.png", "/media/%2e%2e%5csecret", "/media/picture.png/child", "/media/C:%5csecret", "/media/", "/media/missing.png"} {
		response = request(t, h, http.MethodGet, path, "")
		if response.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, response.Code)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "picture.png"), filepath.Join(dir, "link.png")); err == nil {
		response = request(t, h, http.MethodGet, "/media/link.png", "")
		if response.Code != http.StatusNotFound {
			t.Fatal("symlink served")
		}
	}
}

func TestSafeErrorClassification(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{&muse.Error{Kind: muse.KindAuth, Msg: "SECRET"}, 401, "muse_authentication_required"},
		{&muse.Error{Kind: muse.KindQuota, Msg: "SECRET"}, 429, "insufficient_quota"},
		{&muse.Error{Kind: muse.KindRateLimit, Msg: "SECRET", RetryAfter: 1500 * time.Millisecond}, 429, "rate_limit_exceeded"},
		{&muse.Error{Kind: muse.KindBadRequest, Msg: "SECRET"}, 400, "unsupported_or_invalid_request"},
		{&muse.Error{Kind: muse.KindRefusal, Msg: "SECRET"}, 400, "generation_refused"},
		{context.DeadlineExceeded, 504, "upstream_timeout"},
		{context.Canceled, 408, "request_canceled"},
		{errors.New("SECRET"), 502, "upstream_error"},
	}
	for _, tc := range cases {
		backend := &fakeBackend{chat: func(context.Context, string, []muse.RefImage, func(string)) (*muse.ChatResult, error) {
			return nil, tc.err
		}}
		response := request(t, New(backend, t.TempDir()), http.MethodPost, "/v1/chat/completions", simpleChat)
		if response.Code != tc.status || strings.Contains(response.Body.String(), "SECRET") || !strings.Contains(response.Body.String(), tc.code) {
			t.Errorf("%v: %d %s", tc.err, response.Code, response.Body.String())
		}
		if muse.RetryAfterOf(tc.err) > 0 && response.Header().Get("Retry-After") != "2" {
			t.Fatal("missing Retry-After", response.Header())
		}
	}
}

func TestContextCancellationPropagates(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	backend := &fakeBackend{chat: func(ctx context.Context, prompt string, refs []muse.RefImage, delta func(string)) (*muse.ChatResult, error) {
		cancel()
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	body := strings.TrimSuffix(simpleChat, "}") + `,"stream":true}`
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)).WithContext(ctx)
	w := httptest.NewRecorder()
	New(backend, t.TempDir()).ServeHTTP(w, r)
	if backend.calls.Load() != 1 || w.Body.Len() != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
}

type repeatedReader struct{ remaining int64 }

func (r *repeatedReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	n := len(p)
	if int64(n) > r.remaining {
		n = int(r.remaining)
	}
	for i := 0; i < n; i++ {
		p[i] = 'a'
	}
	r.remaining -= int64(n)
	return n, nil
}

func TestBodySizeLimit(t *testing.T) {
	reader := io.MultiReader(strings.NewReader(`{"messages":[{"role":"user","content":"`), &repeatedReader{remaining: maxRequestBytes + 1}, strings.NewReader(`"}]}`))
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", reader)
	w := httptest.NewRecorder()
	backend := &fakeBackend{}
	New(backend, t.TempDir()).ServeHTTP(w, r)
	if w.Code != http.StatusRequestEntityTooLarge || backend.calls.Load() != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
}
