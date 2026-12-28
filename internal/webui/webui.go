// Package webui serves the local account manager and chat interface.
package webui

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
)

//go:embed assets/*
var assets embed.FS

// Handler serves only the embedded UI. API authentication belongs to the server.
func Handler() http.Handler {
	content, _ := fs.Sub(assets, "assets")
	files := http.FileServer(http.FS(content))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path != "/" && r.URL.Path != "/app.js" && r.URL.Path != "/style.css" {
			http.NotFound(w, r)
			return
		}
		if path.Ext(r.URL.Path) == ".js" {
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		}
		w.Header().Set("Cache-Control", "no-store")
		files.ServeHTTP(w, r)
	})
}
