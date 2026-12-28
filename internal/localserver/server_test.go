package localserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testHandler() http.Handler {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	return New(Options{APIKey: strings.Repeat("k", 40), BaseURL: "http://127.0.0.1:8317", Accounts: h, API: h, UI: h})
}

func TestAuthenticatedShutdown(t *testing.T) {
	called := make(chan struct{}, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	server := New(Options{APIKey: strings.Repeat("k", 40), Accounts: h, API: h, UI: h, Shutdown: func() { called <- struct{}{} }})
	for _, auth := range []bool{false, true} {
		r := httptest.NewRequest("POST", "http://127.0.0.1:8317/api/shutdown", nil)
		if auth {
			r.Header.Set("Authorization", "Bearer "+strings.Repeat("k", 40))
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		if !auth {
			if w.Code != http.StatusUnauthorized {
				t.Fatal("shutdown allowed without authentication")
			}
			continue
		}
		if w.Code != http.StatusOK {
			t.Fatal("authenticated shutdown failed")
		}
		select {
		case <-called:
		case <-time.After(time.Second):
			t.Fatal("shutdown callback not called")
		}
	}
}

func TestLocalAccessBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, path, host, origin, key string
		want                          int
	}{
		{"health", "/healthz", "127.0.0.1:8317", "", "", 200},
		{"ui", "/", "localhost:8317", "", "", 204},
		{"missing key", "/api/status", "127.0.0.1:8317", "", "", 401},
		{"bad key", "/v1/models", "127.0.0.1:8317", "", "Bearer bad", 401},
		{"good key", "/v1/models", "127.0.0.1:8317", "", "Bearer " + strings.Repeat("k", 40), 204},
		{"same origin", "/api/status", "127.0.0.1:8317", "http://127.0.0.1:8317", "Bearer " + strings.Repeat("k", 40), 204},
		{"foreign origin", "/api/status", "127.0.0.1:8317", "https://example.com", "Bearer " + strings.Repeat("k", 40), 403},
		{"null origin", "/api/status", "127.0.0.1:8317", "null", "Bearer " + strings.Repeat("k", 40), 403},
		{"malformed origin", "/api/status", "127.0.0.1:8317", "http://127.0.0.1:8317?", "Bearer " + strings.Repeat("k", 40), 403},
		{"rebind", "/api/status", "evil.example:8317", "", "Bearer " + strings.Repeat("k", 40), 403},
		{"IPv6", "/v1/models", "[::1]:8317", "", "Bearer " + strings.Repeat("k", 40), 204},
		{"protected media", "/media/file.png", "127.0.0.1:8317", "", "", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "http://"+tc.host+tc.path, nil)
			r.Header.Set("Authorization", tc.key)
			r.Header.Set("Origin", tc.origin)
			w := httptest.NewRecorder()
			testHandler().ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status %d expected %d", w.Code, tc.want)
			}
			if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Frame-Options") != "DENY" {
				t.Fatal("missing privacy headers")
			}
		})
	}
}

func TestConfigRequiresKeyAndReturnsSettings(t *testing.T) {
	r := httptest.NewRequest("GET", "http://127.0.0.1:8317/api/config", nil)
	r.Header.Set("Authorization", "Bearer "+strings.Repeat("k", 40))
	w := httptest.NewRecorder()
	testHandler().ServeHTTP(w, r)
	var v map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || v["base_url"] != "http://127.0.0.1:8317/v1" {
		t.Fatal("unexpected config response")
	}
}
