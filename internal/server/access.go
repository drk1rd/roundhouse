package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/audit"
	"github.com/drk1rd/roundhouse/internal/sso"
)

// The admin API and console accept two kinds of caller: the admin token
// (always the admin role; for automation and as a way in when single
// sign-on is down) and people signed in through SSO, each with a role.
// Every change is written to the audit log.

type actor struct {
	Name  string `json:"actor"`
	Email string `json:"email,omitempty"`
	Via   string `json:"via"` // token | sso
	Role  string `json:"role"`
}

type actorKey struct{}

func actorOf(ctx context.Context) *actor {
	a, _ := ctx.Value(actorKey{}).(*actor)
	return a
}

// adminEnabled reports whether the admin API is served.
func (s *Server) adminEnabled() bool {
	return !s.cfg.Server.AdminToken.Empty() || s.sso != nil
}

// requiredRole is the least role that may make this request.
func requiredRole(r *http.Request) string {
	p := r.URL.Path
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch {
	case strings.HasPrefix(p, "/admin/api/audit"):
		return sso.RoleAdmin
	case read && strings.HasSuffix(p, "/payload"):
		return sso.RoleOperator // stored prompts and answers
	case read:
		return sso.RoleViewer
	case strings.HasPrefix(p, "/admin/api/keys"), strings.HasPrefix(p, "/admin/api/settings/test-"),
		strings.HasSuffix(p, "/test"), strings.HasSuffix(p, "/refresh"), p == "/admin/api/settings/probe":
		return sso.RoleOperator
	default:
		return sso.RoleAdmin
	}
}

// admin authenticates and authorises an admin API request, and audits it if
// it changes anything.
func (s *Server) admin(next http.Handler) http.Handler {
	token := s.cfg.Server.AdminToken.Reveal()
	want := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var a *actor
		if scheme, tok, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") && tok != "" {
			got := sha256.Sum256([]byte(tok))
			if token == "" || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
				apierr.Write(w, apierr.Unauthorized("Invalid admin token."))
				return
			}
			a = &actor{Name: "admin token", Via: "token", Role: sso.RoleAdmin}
		} else if s.sso != nil {
			sess, ok := s.sso.SessionOf(r)
			if !ok {
				apierr.Write(w, apierr.Unauthorized("Sign in to the console, or send the admin token."))
				return
			}
			if !sameOrigin(r) {
				apierr.Write(w, apierr.New(http.StatusForbidden, apierr.TypePermission, "cross_origin", "Changes must come from the console's own page."))
				return
			}
			a = &actor{Name: sess.Email, Email: sess.Email, Via: "sso", Role: sess.Role}
		} else {
			apierr.Write(w, apierr.Unauthorized("Invalid admin token."))
			return
		}
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		need := requiredRole(r)
		if sso.Rank(a.Role) < sso.Rank(need) {
			e := apierr.New(http.StatusForbidden, apierr.TypePermission, "role_required",
				"This needs the "+need+" role; you are signed in as "+a.Role+".")
			apierr.Write(w, e)
			if !read {
				s.audit.Record(audit.Entry{Actor: a.Name, Via: a.Via, Role: a.Role, Action: r.Method + " " + r.URL.Path, Status: e.Status, IP: clientAddr(r)})
			}
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), actorKey{}, a))
		if read {
			next.ServeHTTP(w, r)
			return
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 256<<10))
		r.Body = io.NopCloser(bytes.NewReader(body))
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		s.audit.Record(audit.Entry{Actor: a.Name, Via: a.Via, Role: a.Role, Action: r.Method + " " + r.URL.Path,
			Status: sw.status, IP: clientAddr(r), Detail: audit.Redact(body)})
	})
}

// sameOrigin rejects cookie-authenticated changes from other sites.
func sameOrigin(r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return false
	}
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		if err != nil || u.Host != r.Host {
			return false
		}
	}
	return true
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func clientAddr(r *http.Request) string {
	host := r.RemoteAddr
	if i := strings.LastIndexByte(host, ':'); i > 0 {
		host = host[:i]
	}
	return strings.Trim(host, "[]")
}

func (s *Server) auditLogin(r *http.Request, email, role string, ok bool, reason string) {
	status := http.StatusOK
	action := "sso.login"
	if !ok {
		status, action = http.StatusForbidden, "sso.login_refused"
	}
	var detail []byte
	if reason != "" {
		detail = []byte(`{"reason":` + strconv.Quote(reason) + `}`)
	}
	name := email
	if name == "" {
		name = "unknown"
	}
	s.audit.Record(audit.Entry{Actor: name, Via: "sso", Role: role, Action: action, Status: status, IP: clientAddr(r), Detail: detail})
}

// registerAccess serves sign-in, the caller's identity and the audit log.
func (s *Server) registerAccess(mux *http.ServeMux) {
	mux.HandleFunc("GET /admin/api/auth-config", func(w http.ResponseWriter, _ *http.Request) {
		out := map[string]any{"sso": s.sso != nil, "token": !s.cfg.Server.AdminToken.Empty()}
		if s.sso != nil {
			out["label"] = s.sso.Label()
		}
		writeJSON(w, http.StatusOK, out)
	})
	if s.sso != nil {
		mux.HandleFunc("GET /admin/sso/login", s.sso.Login)
		mux.HandleFunc("GET /admin/sso/callback", s.sso.Callback)
		mux.HandleFunc("POST /admin/sso/logout", func(w http.ResponseWriter, r *http.Request) {
			if sess, ok := s.sso.SessionOf(r); ok {
				s.audit.Record(audit.Entry{Actor: sess.Email, Via: "sso", Role: sess.Role, Action: "sso.logout", Status: http.StatusNoContent, IP: clientAddr(r)})
			}
			sso.Logout(w, r)
		})
	}
	mux.Handle("GET /admin/api/me", s.admin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, actorOf(r.Context()))
	})))
	mux.Handle("GET /admin/api/audit", s.admin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.db == nil {
			noDB(w, r)
			return
		}
		q := r.URL.Query()
		before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
		limit, _ := strconv.Atoi(q.Get("limit"))
		list, err := s.audit.List(r.Context(), audit.Query{Actor: q.Get("actor"), Action: q.Get("action"), Before: before, Limit: limit})
		if err != nil {
			s.dbFail(w, err)
			return
		}
		if list == nil {
			list = []audit.Entry{}
		}
		out := map[string]any{"data": list}
		if limit <= 0 || limit > 500 {
			limit = 100
		}
		if len(list) == limit {
			out["next"] = list[len(list)-1].ID
		}
		writeJSON(w, http.StatusOK, out)
	})))
}
