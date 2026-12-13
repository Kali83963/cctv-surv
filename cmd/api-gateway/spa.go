package main

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// spaHandler serves the web app from dir (SPEC-018 REQ-018-11). Files are served as they are; a
// path that names no file and has no extension is a client-side route and gets index.html, so a
// deep link or a refresh reloads the same view. /v1/ and /auth/ are never shadowed: an unknown API
// path is a JSON 404. The classic UI is a directory of its own (/classic/).
func spaHandler(dir string) http.Handler {
	files := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := path.Clean("/" + r.URL.Path)
		if p == "/v1" || strings.HasPrefix(p, "/v1/") || p == "/auth" || strings.HasPrefix(p, "/auth/") {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		if st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(p))); err == nil {
			if !st.IsDir() && strings.HasPrefix(p, "/assets/") {
				// Vite names assets by content hash: they never change.
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			if p == "/" || p == "/index.html" {
				w.Header().Set("Cache-Control", "no-cache")
			}
			files.ServeHTTP(w, r)
			return
		}
		if path.Ext(p) != "" { // a missing file, not a route
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFile(w, r, filepath.Join(dir, "index.html"))
	})
}
