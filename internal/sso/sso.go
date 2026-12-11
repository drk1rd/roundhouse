// Package sso signs people in to the console with OpenID Connect and keeps
// their session in a signed cookie. Each person gets a role: viewer,
// operator or admin.
package sso

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/config"
)

// Roles, from least to most.
const (
	RoleViewer   = "viewer"   // read dashboards; no stored prompts; no changes
	RoleOperator = "operator" // also stored prompts, and manage applications
	RoleAdmin    = "admin"    // everything: providers, models, MCP servers, audit log
)

// Rank orders roles; unknown roles rank 0.
func Rank(role string) int {
	switch role {
	case RoleViewer:
		return 1
	case RoleOperator:
		return 2
	case RoleAdmin:
		return 3
	}
	return 0
}

// Cookie names.
const (
	SessionCookie = "rh_session"
	stateCookie   = "rh_sso"
)

// Session is a signed-in person.
type Session struct {
	Email   string `json:"email"`
	Name    string `json:"name,omitempty"`
	Role    string `json:"role"`
	Expires int64  `json:"exp"`
}

// Provider runs the sign-in flow.
type Provider struct {
	cfg    config.SSO
	signer []byte

	mu       sync.Mutex
	verifier *oidc.IDTokenVerifier
	oauth    *oauth2.Config
	// OnLogin is called after each attempt (audit). ok false means refused.
	OnLogin func(r *http.Request, email, role string, ok bool, reason string)
}

// New builds a Provider. secret signs session cookies; it should be long
// and random (the gateway's secret_key).
func New(cfg config.SSO, secret string) *Provider {
	sum := sha256.Sum256([]byte("roundhouse console session v1\x00" + secret))
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{oidc.ScopeOpenID, "email", "profile"}
	}
	if cfg.GroupsClaim == "" {
		cfg.GroupsClaim = "groups"
	}
	if cfg.DefaultRole == "" {
		cfg.DefaultRole = RoleViewer
	}
	if cfg.SessionTTL == 0 {
		cfg.SessionTTL = config.Duration(12 * time.Hour)
	}
	if cfg.ButtonLabel == "" {
		cfg.ButtonLabel = "Sign in with SSO"
	}
	return &Provider{cfg: cfg, signer: sum[:]}
}

// Label is the sign-in button text.
func (p *Provider) Label() string { return p.cfg.ButtonLabel }

// discover fetches the issuer's metadata once. It is lazy so that the
// gateway starts even when the identity provider is down.
func (p *Provider) discover(ctx context.Context) (*oauth2.Config, *oidc.IDTokenVerifier, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.oauth != nil {
		return p.oauth, p.verifier, nil
	}
	prov, err := oidc.NewProvider(ctx, p.cfg.Issuer)
	if err != nil {
		return nil, nil, fmt.Errorf("sso: discovering %s: %w", p.cfg.Issuer, err)
	}
	p.oauth = &oauth2.Config{
		ClientID: p.cfg.ClientID, ClientSecret: p.cfg.ClientSecret.Reveal(),
		Endpoint: prov.Endpoint(), RedirectURL: p.cfg.RedirectURL, Scopes: p.cfg.Scopes,
	}
	p.verifier = prov.Verifier(&oidc.Config{ClientID: p.cfg.ClientID})
	return p.oauth, p.verifier, nil
}

type flow struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Expires  int64  `json:"exp"`
}

// Login redirects to the identity provider.
func (p *Provider) Login(w http.ResponseWriter, r *http.Request) {
	oc, _, err := p.discover(r.Context())
	if err != nil {
		http.Error(w, "Single sign-on is not available right now: the identity provider could not be reached.", http.StatusBadGateway)
		return
	}
	oc = p.forRequest(oc, r)
	f := flow{State: random(), Nonce: random(), Verifier: oauth2.GenerateVerifier(), Expires: time.Now().Add(10 * time.Minute).Unix()}
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Value: p.sign(f), Path: "/admin/sso/", HttpOnly: true, //nolint:gosec // Secure is set whenever the request came over HTTPS; plain HTTP is for local setups
		Secure: secure(r), SameSite: http.SameSiteLaxMode, MaxAge: 600})
	http.Redirect(w, r, oc.AuthCodeURL( //nolint:gosec // the identity provider's own authorize URL, from its discovery document
		f.State, oidc.Nonce(f.Nonce), oauth2.S256ChallengeOption(f.Verifier)), http.StatusFound)
}

// Callback finishes sign-in and sets the session cookie.
func (p *Provider) Callback(w http.ResponseWriter, r *http.Request) {
	deny := func(email, reason string) {
		if p.OnLogin != nil {
			p.OnLogin(r, email, "", false, reason)
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintf(w, "Sign-in refused: %s\n", reason) //nolint:gosec // plain text with nosniff, never rendered as HTML
	}
	c, err := r.Cookie(stateCookie)
	var f flow
	if err != nil || !p.verify(c.Value, &f) || f.Expires < time.Now().Unix() || r.URL.Query().Get("state") != f.State {
		deny("", "the sign-in attempt expired or did not start here. Try again.")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Path: "/admin/sso/", MaxAge: -1, HttpOnly: true, Secure: secure(r), SameSite: http.SameSiteLaxMode}) //nolint:gosec // see Login
	if e := r.URL.Query().Get("error"); e != "" {
		deny("", "the identity provider said: "+e)
		return
	}
	oc, verifier, err := p.discover(r.Context())
	if err != nil {
		deny("", "the identity provider could not be reached")
		return
	}
	oc = p.forRequest(oc, r)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	tok, err := oc.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(f.Verifier))
	if err != nil {
		deny("", "the sign-in code was not accepted")
		return
	}
	raw, _ := tok.Extra("id_token").(string)
	idt, err := verifier.Verify(ctx, raw)
	if err != nil || idt.Nonce != f.Nonce {
		deny("", "the identity token could not be verified")
		return
	}
	var claims map[string]any
	if err := idt.Claims(&claims); err != nil {
		deny("", "the identity token could not be read")
		return
	}
	email, _ := claims["email"].(string)
	if v, ok := claims["email_verified"].(bool); ok && !v {
		deny(email, "the email address is not verified")
		return
	}
	if email == "" {
		deny("", "the identity provider sent no email address (add the email scope)")
		return
	}
	email = strings.ToLower(email)
	if len(p.cfg.AllowedDomains) > 0 {
		_, domain, _ := strings.Cut(email, "@")
		if !slices.Contains(p.cfg.AllowedDomains, domain) {
			deny(email, "accounts from "+domain+" may not sign in")
			return
		}
	}
	role := p.RoleFor(email, groupsOf(claims[p.cfg.GroupsClaim]))
	if role == "" {
		deny(email, "this account has no role in this gateway")
		return
	}
	name, _ := claims["name"].(string)
	s := Session{Email: email, Name: name, Role: role, Expires: time.Now().Add(p.cfg.SessionTTL.D()).Unix()}
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: p.sign(s), Path: "/", HttpOnly: true, //nolint:gosec // see Login
		Secure: secure(r), SameSite: http.SameSiteLaxMode, MaxAge: int(p.cfg.SessionTTL.D().Seconds())})
	if p.OnLogin != nil {
		p.OnLogin(r, email, role, true, "")
	}
	http.Redirect(w, r, "/#/overview", http.StatusFound)
}

// forRequest sets the redirect URL from the request when the config gives
// none. The identity provider accepts only URLs registered with it, so a
// forged Host header cannot send codes elsewhere.
func (p *Provider) forRequest(oc *oauth2.Config, r *http.Request) *oauth2.Config {
	if oc.RedirectURL != "" {
		return oc
	}
	c := *oc
	scheme := "http"
	if secure(r) {
		scheme = "https"
	}
	host := r.Host
	if h := r.Header.Get("X-Forwarded-Host"); h != "" {
		host = h
	}
	c.RedirectURL = scheme + "://" + host + "/admin/sso/callback"
	return &c
}

// Logout clears the session cookie.
func Logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", HttpOnly: true, Secure: secure(r), SameSite: http.SameSiteLaxMode, MaxAge: -1}) //nolint:gosec // see Login
	w.WriteHeader(http.StatusNoContent)
}

// RoleFor picks the role for an email and its groups.
func (p *Provider) RoleFor(email string, groups []string) string {
	match := func(list []string) bool {
		for _, e := range list {
			if g, ok := strings.CutPrefix(e, "group:"); ok {
				if slices.Contains(groups, g) {
					return true
				}
				continue
			}
			if auth.Match(strings.ToLower(e), email) {
				return true
			}
		}
		return false
	}
	switch {
	case match(p.cfg.Admins):
		return RoleAdmin
	case match(p.cfg.Operators):
		return RoleOperator
	case match(p.cfg.Viewers):
		return RoleViewer
	case p.cfg.DefaultRole == "none":
		return ""
	default:
		return p.cfg.DefaultRole
	}
}

func groupsOf(v any) []string {
	var out []string
	switch g := v.(type) {
	case []any:
		for _, x := range g {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	case string:
		out = strings.Fields(strings.ReplaceAll(g, ",", " "))
	}
	return out
}

// SessionOf returns the valid session in the request, if any.
func (p *Provider) SessionOf(r *http.Request) (*Session, bool) {
	c, err := r.Cookie(SessionCookie)
	if err != nil || c.Value == "" {
		return nil, false
	}
	var s Session
	if !p.verify(c.Value, &s) || s.Expires < time.Now().Unix() || Rank(s.Role) == 0 {
		return nil, false
	}
	return &s, true
}

// sign encodes v as base64url(json).base64url(hmac).
func (p *Provider) sign(v any) string {
	b, _ := json.Marshal(v)
	body := base64.RawURLEncoding.EncodeToString(b)
	m := hmac.New(sha256.New, p.signer)
	m.Write([]byte(body))
	return body + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (p *Provider) verify(s string, v any) bool {
	body, sig, ok := strings.Cut(s, ".")
	if !ok {
		return false
	}
	want, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return false
	}
	m := hmac.New(sha256.New, p.signer)
	m.Write([]byte(body))
	if !hmac.Equal(m.Sum(nil), want) {
		return false
	}
	b, err := base64.RawURLEncoding.DecodeString(body)
	return err == nil && json.Unmarshal(b, v) == nil
}

func random() string {
	var b [24]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func secure(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}
