package localserver

import (
	"crypto/subtle"
	"encoding/json"
	"net"
	"net/http"
	"strings"
)

type Options struct {
	APIKey   string
	BaseURL  string
	Proxy    string
	DataDir  string
	Version  string
	Accounts http.Handler
	API      http.Handler
	UI       http.Handler
	Shutdown func()
}

func New(opts Options) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/api/", opts.Accounts)
	mux.Handle("/v1/", opts.API)
	mux.Handle("/media/", opts.API)
	mux.Handle("/api/library", opts.API)
	mux.Handle("/api/videos/generations", opts.API)
	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"base_url": opts.BaseURL + "/v1", "api_key": opts.APIKey,
			"models": []string{"muse", "muse-image"}, "proxy": opts.Proxy,
			"data_dir": opts.DataDir, "version": opts.Version,
		})
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "application": "muse-local", "version": opts.Version})
	})
	mux.HandleFunc("POST /api/shutdown", func(w http.ResponseWriter, r *http.Request) {
		if opts.Shutdown == nil {
			apiError(w, http.StatusServiceUnavailable, "Shutdown is unavailable")
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		go opts.Shutdown()
	})
	mux.Handle("/", opts.UI)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; connect-src 'self'; font-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		// Reject foreign Host values so a rebinding hostname cannot read local data.
		if !loopbackHost(r.Host) {
			apiError(w, http.StatusForbidden, "Only localhost requests are accepted")
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			if origin != "http://"+r.Host {
				apiError(w, http.StatusForbidden, "Cross-origin requests are disabled")
				return
			}
		}
		protected := strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/v1/") || strings.HasPrefix(r.URL.Path, "/media/")
		if protected {
			parts := strings.Fields(r.Header.Get("Authorization"))
			if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(opts.APIKey) < 32 || subtle.ConstantTimeCompare([]byte(parts[1]), []byte(opts.APIKey)) != 1 {
				w.Header().Set("WWW-Authenticate", "Bearer")
				apiError(w, http.StatusUnauthorized, "A valid local API key is required")
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func loopbackHost(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func apiError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"message": message, "type": "local_access_error"}})
}
