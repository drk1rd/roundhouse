package server

import (
	"net/http"
	"strings"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/proxy"
	"github.com/drk1rd/roundhouse/internal/reqctx"
)

// privateEndpoint serves /e/{token}/v1/..., an application's private URL.
// The token identifies the application; depending on its endpoint mode the
// request must also carry the application's API key. The rest of the path
// is served exactly like the shared /v1 API.
func (s *Server) privateEndpoint(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/e/"), "/")
		rest = "/" + rest
		fail := func(e *apierr.Error) {
			if strings.HasPrefix(rest, "/v1/messages") {
				proxy.WriteAnthropicError(w, e)
			} else {
				apierr.Write(w, e)
			}
		}
		if !strings.HasPrefix(rest, "/v1/") && rest != "/mcp" {
			// Never echo the path: it contains the token.
			fail(apierr.New(http.StatusNotFound, apierr.TypeNotFound, "unknown_url", "Unknown request URL. Use <endpoint URL>/v1/..."))
			return
		}
		key, msg := s.keys.AuthenticateEndpoint(token, r)
		if key == nil {
			fail(apierr.Unauthorized(msg))
			return
		}
		reqctx.From(r.Context()).Key = key
		r2 := r.Clone(r.Context())
		r2.URL.Path, r2.URL.RawPath = rest, ""
		r2.RequestURI = rest
		if !isAPIPath(rest) {
			fail(apierr.New(http.StatusNotFound, apierr.TypeNotFound, "unknown_url", "Unknown request URL."))
			return
		}
		mux.ServeHTTP(w, r2)
	})
}

// isAPIPath reports whether p is one of the model endpoints (and not, say,
// the admin API or the console).
func isAPIPath(p string) bool {
	if strings.HasPrefix(p, "/v1/files/") || strings.HasPrefix(p, "/v1/batches/") {
		return true
	}
	switch p {
	case "/v1/chat/completions", "/v1/models", "/v1/embeddings", "/v1/responses", "/v1/messages", "/v1/messages/count_tokens", "/mcp",
		"/v1/images/generations", "/v1/images/edits", "/v1/audio/speech", "/v1/audio/transcriptions", "/v1/audio/translations", "/v1/rerank",
		"/v1/files", "/v1/batches", "/v1/feedback":
		return true
	}
	return false
}
