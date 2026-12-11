package server

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

// fakeIdP is a tiny OpenID Connect provider: discovery, JWKS, authorize
// (signs in whoever ?login= names, immediately) and token.
type fakeIdP struct {
	*httptest.Server
	key    *rsa.PrivateKey
	codes  map[string]map[string]any
	groups map[string][]string
}

func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	f := &fakeIdP{key: key, codes: map[string]map[string]any{}, groups: map[string][]string{}}
	mux := http.NewServeMux()
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": f.URL, "authorization_endpoint": f.URL + "/authorize", "token_endpoint": f.URL + "/token",
			"jwks_uri": f.URL + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"},
			"response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k1",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		email := q.Get("login")
		code := fmt.Sprint(len(f.codes) + 1)
		f.codes[code] = map[string]any{"nonce": q.Get("nonce"), "email": email, "client": q.Get("client_id"), "challenge": q.Get("code_challenge")}
		http.Redirect(w, r, q.Get("redirect_uri")+"?code="+code+"&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		c, ok := f.codes[r.Form.Get("code")]
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if !ok || b64(sum[:]) != c["challenge"] {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		claims := map[string]any{"iss": f.URL, "sub": c["email"], "aud": c["client"], "exp": time.Now().Add(time.Hour).Unix(),
			"iat": time.Now().Unix(), "nonce": c["nonce"], "email": c["email"], "email_verified": true, "name": "Test Person"}
		if g := f.groups[c["email"].(string)]; g != nil {
			claims["groups"] = g
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": f.sign(claims)})
	})
	return f
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (f *fakeIdP) sign(claims map[string]any) string {
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k1", "typ": "JWT"})
	c, _ := json.Marshal(claims)
	in := b64(h) + "." + b64(c)
	sum := sha256.Sum256([]byte(in))
	sig, _ := rsa.SignPKCS1v15(rand.Reader, f.key, 5, sum[:]) // crypto.SHA256 == 5
	return in + "." + b64(sig)
}

// signIn runs the browser flow and returns a client holding the session.
func signIn(t *testing.T, e *env, idp *fakeIdP, email string) (*http.Client, int) {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	// The fake IdP signs in whoever ?login= names; add it to the authorize URL.
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if strings.HasPrefix(req.URL.String(), idp.URL+"/authorize") {
			q := req.URL.Query()
			q.Set("login", email)
			req.URL.RawQuery = q.Encode()
		}
		return nil
	}
	resp, err := c.Get(e.gw.URL + "/admin/sso/login")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return c, resp.StatusCode
}

func TestSSORolesAndAudit(t *testing.T) {
	idp := newFakeIdP(t)
	idp.groups["pat@acme.test"] = []string{"platform"}
	e := setupFull(t, defaultModels, `  sso:
    issuer: `+idp.URL+`
    client_id: roundhouse
    client_secret: s3cret
    allowed_domains: [ acme.test ]
    admins: [ "group:platform" ]
    operators: [ "ops@acme.test" ]
    default_role: viewer
reliability: { retry_backoff: 1ms }`, true)
	e.srv.Start(t.Context())

	cfg := getJSON(t, http.DefaultClient, e.gw.URL+"/admin/api/auth-config")
	if !gjson.Get(cfg, "sso").Bool() {
		t.Fatalf("auth-config: %s", cfg)
	}

	// A viewer reads, but may not change anything or read stored prompts.
	viewer, code := signIn(t, e, idp, "vic@acme.test")
	if code != 200 {
		t.Fatalf("viewer sign-in ended with %d", code)
	}
	if me := getJSON(t, viewer, e.gw.URL+"/admin/api/me"); gjson.Get(me, "role").Str != "viewer" || gjson.Get(me, "email").Str != "vic@acme.test" {
		t.Fatalf("me: %s", me)
	}
	if c, _ := do(t, viewer, http.MethodGet, e.gw.URL+"/admin/api/keys", ""); c != 200 {
		t.Fatalf("viewer list keys: %d", c)
	}
	if c, b := do(t, viewer, http.MethodPost, e.gw.URL+"/admin/api/keys", `{"name":"x"}`); c != 403 || !strings.Contains(b, "operator") {
		t.Fatalf("viewer create key: %d %s", c, b)
	}

	// An operator manages applications but not providers.
	ops, _ := signIn(t, e, idp, "ops@acme.test")
	if c, b := do(t, ops, http.MethodPost, e.gw.URL+"/admin/api/keys", `{"name":"made-by-ops"}`); c != 201 {
		t.Fatalf("operator create key: %d %s", c, b)
	}
	if c, _ := do(t, ops, http.MethodPost, e.gw.URL+"/admin/api/settings/models", `{"alias":"m","targets":[{"provider":"primary","model":"x"}]}`); c != 403 {
		t.Fatalf("operator create model: %d", c)
	}

	// A group grants admin; admins read the audit log.
	adm, _ := signIn(t, e, idp, "pat@acme.test")
	if me := getJSON(t, adm, e.gw.URL+"/admin/api/me"); gjson.Get(me, "role").Str != "admin" {
		t.Fatalf("group admin: %s", me)
	}

	// Other domains are refused.
	_, code = signIn(t, e, idp, "eve@evil.test")
	if code != 403 {
		t.Fatalf("other domain: %d", code)
	}

	// A forged cookie is rejected.
	jar, _ := cookiejar.New(nil)
	u, _ := url.Parse(e.gw.URL)
	jar.SetCookies(u, []*http.Cookie{{Name: "rh_session", Value: "eyJlbWFpbCI6ImFAYiIsInJvbGUiOiJhZG1pbiIsImV4cCI6OTk5OTk5OTk5OX0.AAAA"}})
	if c, _ := do(t, &http.Client{Jar: jar}, http.MethodGet, e.gw.URL+"/admin/api/me", ""); c != 401 {
		t.Fatalf("forged cookie: %d", c)
	}

	// Cross-site changes with a valid cookie are refused.
	req, _ := http.NewRequest(http.MethodPost, e.gw.URL+"/admin/api/keys", strings.NewReader(`{"name":"csrf"}`))
	req.Header.Set("Origin", "https://evil.test")
	if resp, err := ops.Do(req); err != nil || resp.StatusCode != 403 {
		t.Fatalf("cross-origin change: %v %v", err, resp)
	}

	// The audit log has the sign-ins, the change, and the refusals.
	var log string
	for range 50 {
		_, log = do(t, adm, http.MethodGet, e.gw.URL+"/admin/api/audit", "")
		if strings.Contains(log, "sso.login_refused") && strings.Contains(log, "made-by-ops") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, want := range []string{`"actor":"ops@acme.test"`, `"action":"POST /admin/api/keys"`, `made-by-ops`, `sso.login_refused`, `"status":403`} {
		if !strings.Contains(log, want) {
			t.Fatalf("audit log lacks %s: %s", want, log)
		}
	}
	if c, _ := do(t, ops, http.MethodGet, e.gw.URL+"/admin/api/audit", ""); c != 403 {
		t.Fatalf("operator reading audit: %d", c)
	}

	// The admin token still works, and its changes are audited too; secrets
	// in bodies are not kept.
	if c, b := e.admin(t, http.MethodPost, "/admin/api/settings/providers", `{"name":"extra","type":"openai_compat","base_url":"https://x.test/v1","keys":[{"label":"k","value":"sk-very-secret"}]}`); c != 201 {
		t.Fatalf("token create provider: %d %s", c, b)
	}
	for range 50 {
		_, log = do(t, adm, http.MethodGet, e.gw.URL+"/admin/api/audit?actor=admin%20token", "")
		if strings.Contains(log, "settings/providers") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(log, `"via":"token"`) || strings.Contains(log, "sk-very-secret") {
		t.Fatalf("token audit: %s", log)
	}
}

func do(t *testing.T, c *http.Client, method, u, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, u, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, readBody(t, resp)
}

func getJSON(t *testing.T, c *http.Client, u string) string {
	t.Helper()
	code, b := do(t, c, http.MethodGet, u, "")
	if code != 200 {
		t.Fatalf("GET %s: %d %s", u, code, b)
	}
	return b
}
