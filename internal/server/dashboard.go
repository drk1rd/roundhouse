package server

import (
	"io/fs"
	"net/http"
	"strings"

	"github.com/drk1rd/roundhouse/web"
)

// csp allows only this origin's own scripts and styles. Inline styles are
// allowed because Svelte sets element styles for chart geometry; inline
// scripts are not.
const csp = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
	"connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

// dashboard serves the single-page app at / and its hashed assets.
func (s *Server) dashboard(mux *http.ServeMux) {
	dist := web.Dist()
	index, err := fs.ReadFile(dist, "index.html")
	if err != nil {
		mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("Roundhouse is running. The dashboard was not built into this binary " +
				"(run `npm ci && npm run build` in web/ before `go build`). The API works as usual.\n"))
		})
		return
	}
	secure := func(h http.Header) {
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		secure(w.Header())
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(index)
	})
	files := http.FileServerFS(dist)
	mux.HandleFunc("GET /assets/", func(w http.ResponseWriter, r *http.Request) {
		secure(w.Header())
		// File names carry a content hash, so they can be cached for good.
		if !strings.HasSuffix(r.URL.Path, "/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		files.ServeHTTP(w, r)
	})
}
