// Package server wires the HTTP routes and middleware.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	"github.com/drk1rd/roundhouse/internal/api/openai"
	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/provider"
	"github.com/drk1rd/roundhouse/internal/provider/openaicompat"
	"github.com/drk1rd/roundhouse/internal/reqctx"
	"github.com/drk1rd/roundhouse/internal/router"
	"github.com/drk1rd/roundhouse/internal/usage"
	"github.com/drk1rd/roundhouse/internal/version"
)

// Server is the Roundhouse HTTP server.
type Server struct {
	cfg      *config.Config
	log      *slog.Logger
	keys     *auth.Store
	api      *openai.Handler
	draining atomic.Bool
}

// New builds a Server from validated config.
func New(cfg *config.Config, log *slog.Logger, sink usage.Sink) (*Server, error) {
	ups := map[string]provider.Upstream{}
	for name, p := range cfg.Providers {
		ups[name] = openaicompat.New(name, p)
	}
	rt, err := router.New(cfg.Models, ups)
	if err != nil {
		return nil, err
	}
	return &Server{
		cfg:  cfg,
		log:  log,
		keys: auth.NewStore(cfg.VirtualKeys),
		api:  &openai.Handler{Router: rt, Sink: sink, Log: log, MaxBodyBytes: cfg.Server.MaxBodyBytes},
	}, nil
}

// Handler returns the root handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.healthz)
	mux.HandleFunc("/readyz", s.readyz)
	mux.Handle("/v1/chat/completions", s.authed(method(http.MethodPost, s.api.ChatCompletions)))
	mux.Handle("/v1/models", s.authed(method(http.MethodGet, s.api.Models)))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		apierr.Write(w, apierr.New(http.StatusNotFound, apierr.TypeNotFound, "unknown_url",
			"Unknown request URL: "+r.Method+" "+r.URL.Path+"."))
	})
	return s.recoverer(s.requestID(mux))
}

// Drain marks the server not ready, so load balancers stop sending traffic
// before shutdown.
func (s *Server) Drain() { s.draining.Store(true) }

// NewHTTPServer returns an http.Server with safe timeouts. There is no write
// timeout because streams may run for many minutes; each request is bounded
// by its model's total timeout instead.
func NewHTTPServer(addr string, h http.Handler, log *slog.Logger) *http.Server {
	var p http.Protocols
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true) // h2c, for proxies that speak it
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		Protocols:         &p,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": version.Version})
}

func (s *Server) readyz(w http.ResponseWriter, _ *http.Request) {
	if s.draining.Load() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "draining"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

// requestID gives every request a fresh UUIDv7. A client's own X-Request-Id
// is kept as the trace id when trust_request_id is on.
func (s *Server) requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info := &reqctx.Info{ID: reqctx.NewID()}
		if s.cfg.Server.TrustRequestID {
			if v := r.Header.Get("X-Request-Id"); v != "" && len(v) <= 128 && printable(v) {
				info.TraceID = v
			}
		}
		w.Header().Set("X-Request-Id", info.ID)
		next.ServeHTTP(w, r.WithContext(reqctx.With(r.Context(), info)))
	})
}

// authed requires a valid virtual key and merges the request's tags.
func (s *Server) authed(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, msg := s.keys.Authenticate(r)
		if key == nil {
			apierr.Write(w, apierr.Unauthorized(msg))
			return
		}
		info := reqctx.From(r.Context())
		info.Key = key
		info.Tags = mergeTags(key.Tags, r.Header.Get("X-Gateway-Tags"))
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(v)
				}
				s.log.LogAttrs(context.Background(), slog.LevelError, "panic",
					slog.Any("panic", v), slog.String("request_id", reqctx.From(r.Context()).ID),
					slog.String("stack", string(debug.Stack())))
				apierr.Write(w, apierr.Internal())
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func method(m string, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != m {
			w.Header().Set("Allow", m)
			apierr.Write(w, apierr.New(http.StatusMethodNotAllowed, apierr.TypeInvalidRequest, "method_not_allowed",
				"Method "+r.Method+" is not allowed; use "+m+"."))
			return
		}
		h(w, r)
	})
}

// mergeTags parses "k=v,k2=v2". Tags set on the key win over request tags,
// so a client can't relabel its own usage.
func mergeTags(keyTags map[string]string, header string) map[string]string {
	if header == "" {
		return keyTags
	}
	out := map[string]string{}
	for i, part := range strings.Split(header, ",") {
		if i >= 20 {
			break
		}
		k, v, _ := strings.Cut(part, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if k == "" || len(k) > 64 || len(v) > 256 || !printable(k) || !printable(v) {
			continue
		}
		out[k] = v
	}
	for k, v := range keyTags {
		out[k] = v
	}
	return out
}

func printable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
