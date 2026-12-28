package openai

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/CoolkHz/muse-protocol-go/muse"
)

type libraryItem struct {
	Filename  string    `json:"filename"`
	URL       string    `json:"url"`
	Kind      string    `json:"kind"`
	Mime      string    `json:"mime_type"`
	Bytes     int64     `json:"bytes"`
	CreatedAt time.Time `json:"created_at"`
}

func (h *handler) library(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	if kind != "image" && kind != "video" {
		writeError(w, invalid("kind 必须为 image 或 video"))
		return
	}
	entries, err := os.ReadDir(h.mediaDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		writeError(w, apiError{500, "server_error", "library_unavailable", "暂时无法读取本地媒体库。"})
		return
	}
	items := []libraryItem{}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		file, info, err := h.openMedia(entry.Name())
		if err != nil {
			continue
		}
		var head [512]byte
		n, readErr := file.Read(head[:])
		file.Close()
		if readErr != nil && readErr != io.EOF {
			continue
		}
		mime := http.DetectContentType(head[:n])
		if !strings.HasPrefix(mime, kind+"/") {
			continue
		}
		items = append(items, libraryItem{Filename: entry.Name(), URL: mediaURL(entry.Name()), Kind: kind, Mime: mime, Bytes: info.Size(), CreatedAt: info.ModTime().UTC()})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].Filename < items[j].Filename
		}
		return items[i].CreatedAt.After(items[j].CreatedAt)
	})
	total := len(items)
	if len(items) > 100 {
		items = items[:100]
	}
	writeJSON(w, 200, map[string]any{"data": items, "total": total, "kind": kind})
}

// Video generation is a Muse Local extension, not the OpenAI async Videos API.
func (h *handler) videos(w http.ResponseWriter, r *http.Request) {
	object, parseErr := readObject(w, r)
	if parseErr != nil {
		writeError(w, *parseErr)
		return
	}
	for key := range object {
		if key != "prompt" {
			writeError(w, invalid("视频生成当前仅支持 prompt 字段，请在描述中注明时长和比例。"))
			return
		}
	}
	var prompt string
	if value, ok := object["prompt"]; !ok || json.Unmarshal(value, &prompt) != nil || strings.TrimSpace(prompt) == "" || len(prompt) > maxPromptBytes {
		writeError(w, invalid("prompt 不能为空且不能超过 512 KiB。"))
		return
	}
	if h.backend == nil {
		writeError(w, apiError{503, "server_error", "backend_unavailable", "本地服务尚未就绪。"})
		return
	}
	files, err := h.backend.Generate(r.Context(), muse.GenRequest{Kind: "video", Prompt: prompt, N: 1})
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	data := []map[string]any{}
	for _, item := range files {
		if !strings.HasPrefix(item.Mime, "video/") || !safeFilename(item.Filename) {
			continue
		}
		file, _, openErr := h.openMedia(item.Filename)
		if openErr != nil {
			continue
		}
		var header [512]byte
		n, readErr := file.Read(header[:])
		file.Close()
		if (readErr != nil && readErr != io.EOF) || !strings.HasPrefix(http.DetectContentType(header[:n]), "video/") {
			continue
		}
		data = append(data, map[string]any{"url": mediaURL(item.Filename), "mime_type": item.Mime, "filename": item.Filename, "width": item.Width, "height": item.Height, "seconds": item.Seconds})
	}
	if len(data) == 0 {
		writeUpstreamError(w, &muse.NoRetry{Err: errors.New("no video output")})
		return
	}
	writeJSON(w, 200, map[string]any{"created": time.Now().Unix(), "data": data})
}
