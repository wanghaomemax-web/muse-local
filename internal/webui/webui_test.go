package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAssets(t *testing.T) {
	for _, test := range []struct {
		path string
		want string
	}{{"/", "你的账号池"}, {"/app.js", "Authorization"}, {"/style.css", ".sidebar"}} {
		t.Run(test.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, test.path, nil))
			if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), test.want) {
				t.Fatalf("asset %s returned %d", test.path, recorder.Code)
			}
			if recorder.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("UI must not be cached")
			}
		})
	}
}

func TestUnknownPathsAndMethods(t *testing.T) {
	for _, test := range []struct {
		method string
		path   string
		status int
	}{{"GET", "/unknown", 404}, {"GET", "/assets/index.html", 404}, {"GET", "/../go.mod", 404}, {"POST", "/", 405}, {"HEAD", "/", 200}} {
		recorder := httptest.NewRecorder()
		Handler().ServeHTTP(recorder, httptest.NewRequest(test.method, test.path, nil))
		if recorder.Code != test.status {
			t.Errorf("%s %s returned %d, want %d", test.method, test.path, recorder.Code, test.status)
		}
		if test.method == http.MethodHead && recorder.Body.Len() != 0 {
			t.Error("HEAD should return no body")
		}
	}
}
