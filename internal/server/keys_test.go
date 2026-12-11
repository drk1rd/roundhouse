package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/auth"
	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

// keyItem returns a new secret and a virtual_keys YAML entry for it.
func keyItem(name, settings string) (secret, yaml string) {
	secret, hash, _ := auth.Generate()
	return secret, "  - { name: " + name + ", key_sha256: " + hash + settings + " }"
}

func (e *env) postAs(t *testing.T, key, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.gw.URL+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func (e *env) postWith(t *testing.T, key, body string, hdr ...string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.gw.URL+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func (e *env) admin(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, e.gw.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, readBody(t, resp)
}

func TestRPMLimit(t *testing.T) {
	key, item := keyItem("rpm2", ", rpm: 2")
	e := setupFull(t, defaultModels, "", false, item)
	e.up.Script("model-a", fu.Step{Body: fu.Completion("ok")})
	for i := range 2 {
		resp := e.postAs(t, key, chatBody)
		readBody(t, resp)
		if resp.StatusCode != 200 || resp.Header.Get("X-Ratelimit-Remaining-Requests") != []string{"1", "0"}[i] {
			t.Fatalf("request %d: %d remaining=%s", i, resp.StatusCode, resp.Header.Get("X-Ratelimit-Remaining-Requests"))
		}
		e.sink.last(t)
	}
	resp := e.postAs(t, key, chatBody)
	b := wantAPIError(t, resp, 429, "rate_limit_error")
	if gjson.Get(b, "error.code").String() != "rate_limit_exceeded" || resp.Header.Get("Retry-After") == "" {
		t.Errorf("refusal: %s retry-after=%q", b, resp.Header.Get("Retry-After"))
	}
	if e.up.Count("model-a") != 2 {
		t.Error("refused request reached the upstream")
	}
	if rec := e.sink.last(t); rec.ErrorClass != "rate_limited_rpm" || rec.HTTPStatus != 429 || rec.VirtualKey != "rpm2" {
		t.Errorf("refusal not recorded: %+v", rec)
	}
	// Other keys are unaffected.
	if resp := e.post(t, chatBody); resp.StatusCode != 200 {
		t.Fatal("limit leaked to another key")
	}
}

func TestTPMLimit(t *testing.T) {
	key, item := keyItem("tpm", ", tpm: 100")
	e := setupFull(t, defaultModels, "", false, item)
	big := `{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":20,"completion_tokens":200}}`
	e.up.Script("model-a", fu.Step{Body: big})
	if resp := e.postAs(t, key, chatBody); resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	e.sink.last(t)
	// 220 tokens used against 100/min: the key is in debt and refused.
	b := wantAPIError(t, e.postAs(t, key, chatBody), 429, "rate_limit_error")
	if !strings.Contains(b, "tokens per minute") {
		t.Errorf("message: %s", b)
	}
}

func TestBudgets(t *testing.T) {
	// Each completion costs 0.00025 (provider-reported).
	hardKey, hard := keyItem("hard", ", daily_budget_usd: 0.0004")
	softKey, soft := keyItem("soft", ", monthly_budget_usd: 0.0001, budget_mode: soft")
	e := setupFull(t, defaultModels, "", false, hard, soft)
	e.up.Script("model-a", fu.Step{Body: fu.Completion("ok")})
	for range 2 {
		if resp := e.postAs(t, hardKey, chatBody); resp.StatusCode != 200 {
			t.Fatal(resp.StatusCode)
		}
		e.sink.last(t)
	}
	resp := e.postAs(t, hardKey, chatBody)
	b := wantAPIError(t, resp, 429, "insufficient_quota")
	if gjson.Get(b, "error.code").String() != "budget_exceeded" || resp.Header.Get("Retry-After") == "" {
		t.Errorf("refusal: %s", b)
	}
	if rec := e.sink.last(t); rec.ErrorClass != "budget_exceeded" {
		t.Errorf("record: %+v", rec)
	}
	// Soft: allowed, with a warning header once spent.
	for i := range 2 {
		resp := e.postAs(t, softKey, chatBody)
		readBody(t, resp)
		e.sink.last(t)
		warn := resp.Header.Get("X-Gateway-Budget-Warning")
		if resp.StatusCode != 200 || (i == 1) != (warn != "") {
			t.Fatalf("soft request %d: %d warning=%q", i, resp.StatusCode, warn)
		}
	}
}

// Keys created through the admin API work straight away and can be
// limited, rotated and revoked.
func TestAdminKeyLifecycle(t *testing.T) {
	e := setupFull(t, defaultModels, "", true)
	e.up.Script("model-a", fu.Step{Body: fu.Completion("ok")})

	code, body := e.admin(t, "POST", "/admin/api/keys",
		`{"name":"reports","models":["smart"],"tags":{"team":"bi"},"rpm":100,"daily_budget_usd":0.00040001,"monthly_budget_usd":12.5}`)
	if code != 201 {
		t.Fatalf("create: %d %s", code, body)
	}
	secret := gjson.Get(body, "key").String()
	if !strings.HasPrefix(secret, auth.Prefix) || gjson.Get(body, "limits.rpm").Int() != 100 ||
		gjson.Get(body, "limits.daily_budget_usd").Float() != 0.00040001 || gjson.Get(body, "limits.monthly_budget_usd").Float() != 12.5 {
		t.Fatalf("create: %s", body)
	}
	if resp := e.postAs(t, secret, chatBody); resp.StatusCode != 200 {
		t.Fatalf("new key rejected: %d", resp.StatusCode)
	}
	if rec := e.sink.last(t); rec.VirtualKey != "reports" || rec.Tags["team"] != "bi" {
		t.Errorf("record: %+v", rec)
	}
	wantAPIError(t, e.postAs(t, secret, `{"model":"openrouter/x","messages":[]}`), 403, "permission_error")

	code, body = e.admin(t, "GET", "/admin/api/keys", "")
	if code != 200 || strings.Contains(body, secret) {
		t.Fatalf("list leaks the secret or failed: %d", code)
	}
	if gjson.Get(body, `data.#(name=="svc").source`).String() != "config" ||
		gjson.Get(body, `data.#(name=="reports").spend.today_usd`).Float() <= 0 {
		t.Fatalf("list: %s", body)
	}

	if code, _ := e.admin(t, "PATCH", "/admin/api/keys/svc", `{"rpm":1}`); code != 409 {
		t.Errorf("config key changed through the API: %d", code)
	}
	if code, _ := e.admin(t, "POST", "/admin/api/keys", `{"name":"svc"}`); code != 409 {
		t.Errorf("duplicate of a config key name: %d", code)
	}
	if code, _ := e.admin(t, "POST", "/admin/api/keys", `{"name":"x","bogus":1}`); code != 400 {
		t.Errorf("unknown field accepted: %d", code)
	}

	// The fractional daily budget (0.0004; each request costs 0.00025) is
	// enforced on an API-created key.
	e.postAs(t, secret, chatBody)
	e.sink.last(t)
	wantAPIError(t, e.postAs(t, secret, chatBody), 429, "insufficient_quota")
	e.sink.last(t)
	if code, body := e.admin(t, "PATCH", "/admin/api/keys/reports", `{"daily_budget_usd":0}`); code != 200 ||
		gjson.Get(body, "limits.daily_budget_usd").Exists() {
		t.Fatalf("clearing the budget: %d %s", code, body)
	}

	// Lower the limit to 1/min: the next request is refused.
	if code, body := e.admin(t, "PATCH", "/admin/api/keys/reports", `{"rpm":1}`); code != 200 {
		t.Fatalf("patch: %d %s", code, body)
	}
	e.postAs(t, secret, chatBody)
	e.sink.last(t)
	wantAPIError(t, e.postAs(t, secret, chatBody), 429, "rate_limit_error")
	e.sink.last(t)
	e.admin(t, "PATCH", "/admin/api/keys/reports", `{"rpm":0}`)

	// Rotate with a grace period: old and new both work.
	code, body = e.admin(t, "POST", "/admin/api/keys/reports/rotate", `{"grace_period":"1h"}`)
	newSecret := gjson.Get(body, "key").String()
	if code != 200 || newSecret == "" || newSecret == secret {
		t.Fatalf("rotate: %d %s", code, body)
	}
	for _, s := range []string{secret, newSecret} {
		if resp := e.postAs(t, s, chatBody); resp.StatusCode != 200 {
			t.Fatalf("secret rejected during grace: %d", resp.StatusCode)
		}
		e.sink.last(t)
	}

	// Revoke: both stop working.
	if code, _ := e.admin(t, "DELETE", "/admin/api/keys/reports", ""); code != 204 {
		t.Fatalf("revoke: %d", code)
	}
	for _, s := range []string{secret, newSecret} {
		wantAPIError(t, e.postAs(t, s, chatBody), 401, "authentication_error")
	}
	if code, _ := e.admin(t, "GET", "/admin/api/keys/reports", ""); code != 404 {
		t.Errorf("revoked key still listed: %d", code)
	}
}

func TestKeyChangesNeedDatabase(t *testing.T) {
	e := setup(t)
	if code, body := e.admin(t, "POST", "/admin/api/keys", `{"name":"x"}`); code != 503 {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := e.admin(t, "GET", "/admin/api/keys", ""); code != 200 || gjson.Get(body, "data.#").Int() != 2 {
		t.Fatalf("listing config keys without a DB: %d %s", code, body)
	}
}
