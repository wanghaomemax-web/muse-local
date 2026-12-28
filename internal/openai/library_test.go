package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CoolkHz/muse-protocol-go/muse"
)

func TestLibrarySeparatesMediaByActualMIME(t *testing.T) {
	dir := t.TempDir()
	png := []byte{137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 0}
	video := append([]byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'm', 'p', '4', '2', 0, 0, 0, 0}, []byte("mp42isom")...)
	for name, data := range map[string][]byte{"picture.png": png, "movie.mp4": video, "disguised.mp4": []byte("<html>not a video</html>"), "metadata.json": []byte(`{}`)} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	h := New(nil, dir)
	for _, kind := range []string{"image", "video"} {
		response := request(t, h, "GET", "/api/library?kind="+kind, "")
		if response.Code != 200 {
			t.Fatal(response.Body.String())
		}
		var body struct {
			Data  []libraryItem `json:"data"`
			Total int           `json:"total"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Data) != 1 || body.Total != 1 || body.Data[0].Kind != kind || !strings.HasPrefix(body.Data[0].Mime, kind+"/") {
			t.Fatalf("incorrect gallery kind %s %s", kind, response.Body.String())
		}
	}
	if response := request(t, h, "GET", "/api/library?kind=../", ""); response.Code != 400 {
		t.Fatal("invalid kind accepted")
	}
	if response := request(t, New(nil, filepath.Join(dir, "absent")), "GET", "/api/library?kind=image", ""); response.Code != 200 {
		t.Fatal("empty media directory failed")
	}
}

func TestVideoGenerationUsesVideoBackendAndRejectsWrongMedia(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "test.mp4"), append([]byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'm', 'p', '4', '2', 0, 0, 0, 0}, []byte("mp42isom")...), 0600)
	backend := &fakeBackend{generate: func(_ context.Context, r muse.GenRequest) ([]muse.Media, error) {
		if r.Kind != "video" || r.N != 1 || r.Prompt != "original silent animation" {
			t.Error("incorrect generation request")
		}
		return []muse.Media{{Filename: "test.mp4", Mime: "video/mp4", Seconds: 5}}, nil
	}}
	h := New(backend, dir)
	response := request(t, h, http.MethodPost, "/api/videos/generations", `{"prompt":"original silent animation"}`)
	if response.Code != 200 || !strings.Contains(response.Body.String(), "test.mp4") {
		t.Fatal(response.Body.String())
	}
	for _, body := range []string{`{"prompt":""}`, `{"prompt":12}`, `{"prompt":"test","seconds":5}`} {
		if r := request(t, h, "POST", "/api/videos/generations", body); r.Code != 400 {
			t.Fatal("invalid video request accepted")
		}
	}
	backend.generate = func(context.Context, muse.GenRequest) ([]muse.Media, error) {
		return []muse.Media{{Filename: "test.mp4", Mime: "image/png"}}, nil
	}
	if r := request(t, h, "POST", "/api/videos/generations", `{"prompt":"test"}`); r.Code == 200 {
		t.Fatal("image accepted as a video result")
	}
}
