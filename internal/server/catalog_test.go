package server

import (
	"context"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

const secretKey = "0123456789abcdef0123456789abcdef-test-only"

// Providers and models added through the settings API serve traffic at
// once, without a restart; keys are stored encrypted.
func TestRuntimeProvidersAndModels(t *testing.T) {
	e := setupFull(t, defaultModels, `
reliability: { retry_backoff: 1ms }
database: { url: "postgres://unused" }
`, true)
	e.up.Models = `{"data":[{"id":"runtime-model"},{"id":"other-model"}]}`
	e.up.Script("runtime-model", fu.Step{Body: fu.Completion("served by the runtime provider")})

	body := `{"model":"runtime","messages":[{"role":"user","content":"hi"}]}`
	if r := e.post(t, body); r.StatusCode != 404 {
		t.Fatalf("before: %d", r.StatusCode)
	}

	// Test the key before saving: the probe lists the provider's models.
	code, out := e.admin(t, "POST", "/admin/api/settings/test-provider",
		`{"type":"openai_compat","base_url":"`+e.up.URL+`","keys":[{"label":"k","value":"sk-runtime-123456789"}]}`)
	if code != 200 || !gjson.Get(out, "keys.0.ok").Bool() || gjson.Get(out, "models.#").Int() != 2 {
		t.Fatalf("probe: %d %s", code, out)
	}

	code, out = e.admin(t, "POST", "/admin/api/settings/providers",
		`{"name":"runtime-prov","type":"openai_compat","base_url":"`+e.up.URL+`","keys":[{"label":"main","value":"sk-runtime-123456789"}]}`)
	if code != 201 || gjson.Get(out, "keys.0.hint").String() != "sk-...6789" {
		t.Fatalf("create provider: %d %s", code, out)
	}
	code, out = e.admin(t, "POST", "/admin/api/settings/models",
		`{"alias":"runtime","targets":[{"provider":"runtime-prov","model":"runtime-model"}]}`)
	if code != 201 {
		t.Fatalf("create model: %d %s", code, out)
	}

	r := e.post(t, body)
	if got := readBody(t, r); r.StatusCode != 200 || !strings.Contains(got, "served by the runtime provider") {
		t.Fatalf("after: %d %s", r.StatusCode, got)
	}
	if r.Header.Get("X-Gateway-Provider") != "runtime-prov" {
		t.Errorf("provider header %q", r.Header.Get("X-Gateway-Provider"))
	}
	reqs := e.up.Requests()
	if last := reqs[len(reqs)-1]; last.Auth != "Bearer sk-runtime-123456789" {
		t.Errorf("upstream auth %q", last.Auth)
	}

	// The key is encrypted at rest.
	var raw []byte
	if err := e.db.QueryRow(context.Background(), `SELECT secret FROM provider_keys WHERE provider = 'runtime-prov'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "sk-runtime") {
		t.Fatal("provider key stored in plain text")
	}

	// A change that would break the configuration is refused and nothing changes.
	code, out = e.admin(t, "POST", "/admin/api/settings/models", `{"alias":"broken","targets":[{"provider":"nope","model":"x"}]}`)
	if code != 400 || gjson.Get(out, "error.code").String() != "invalid_configuration" {
		t.Fatalf("invalid model: %d %s", code, out)
	}
	code, out = e.admin(t, "DELETE", "/admin/api/settings/providers/runtime-prov", "")
	if code != 409 || !strings.Contains(out, "runtime") {
		t.Fatalf("delete in use: %d %s", code, out)
	}
	// Config-file entries are read-only.
	if code, _ := e.admin(t, "DELETE", "/admin/api/settings/providers/primary", ""); code != 409 {
		t.Errorf("config provider delete: %d", code)
	}
	if code, _ := e.admin(t, "DELETE", "/admin/api/settings/models/smart", ""); code != 409 {
		t.Errorf("config model delete: %d", code)
	}

	// A second key is used without a restart, and removing the first moves all traffic to it.
	if code, out := e.admin(t, "POST", "/admin/api/settings/providers/runtime-prov/keys", `{"label":"second","value":"sk-second-key-0000"}`); code != 201 {
		t.Fatalf("add key: %d %s", code, out)
	}
	if code, out := e.admin(t, "DELETE", "/admin/api/settings/providers/runtime-prov/keys/main", ""); code != 200 {
		t.Fatalf("delete key: %d %s", code, out)
	}
	readBody(t, e.post(t, body))
	reqs = e.up.Requests()
	if last := reqs[len(reqs)-1]; last.Auth != "Bearer sk-second-key-0000" {
		t.Errorf("after key swap, upstream auth %q", last.Auth)
	}
	// Removing the last key would leave the provider unusable.
	if code, _ := e.admin(t, "DELETE", "/admin/api/settings/providers/runtime-prov/keys/second", ""); code != 400 {
		t.Errorf("deleting the last key: %d", code)
	}

	// Listing shows both sources; keys are only hinted.
	code, out = e.admin(t, "GET", "/admin/api/settings/providers", "")
	if code != 200 || gjson.Get(out, `data.#(name=="runtime-prov").source`).String() != "db" ||
		gjson.Get(out, `data.#(name=="primary").source`).String() != "config" || strings.Contains(out, "sk-second-key-0000") {
		t.Fatalf("list: %s", out)
	}
	if gjson.Get(out, `data.#(name=="runtime-prov").used_by.0`).String() != "runtime" {
		t.Errorf("used_by: %s", out)
	}

	// Remove the model, then the provider.
	if code, _ := e.admin(t, "DELETE", "/admin/api/settings/models/runtime", ""); code != 204 {
		t.Fatalf("delete model: %d", code)
	}
	if code, _ := e.admin(t, "DELETE", "/admin/api/settings/providers/runtime-prov", ""); code != 204 {
		t.Fatalf("delete provider: %d", code)
	}
	if r := e.post(t, body); r.StatusCode != 404 {
		t.Fatalf("after delete: %d", r.StatusCode)
	}
}

// Another instance (or a restart) loads the same catalog from the database.
func TestCatalogReload(t *testing.T) {
	extra := `
reliability: { retry_backoff: 1ms }
database: { url: "postgres://unused" }
`
	e := setupFull(t, defaultModels, extra, true)
	e.up.Script("m", fu.Step{Body: fu.Completion("ok")})
	if code, out := e.admin(t, "POST", "/admin/api/settings/providers",
		`{"name":"p2","type":"openai_compat","base_url":"`+e.up.URL+`","keys":[{"value":"sk-reload-key-1"}]}`); code != 201 {
		t.Fatalf("%d %s", code, out)
	}
	if code, out := e.admin(t, "POST", "/admin/api/settings/models", `{"alias":"m2","targets":[{"provider":"p2","model":"m"}]}`); code != 201 {
		t.Fatalf("%d %s", code, out)
	}
	// A fresh server on the same database (its own config has neither).
	if _, ok := e.srv.router.Resolve("m2"); !ok {
		t.Fatal("not installed")
	}
	other := e.srv
	other.topo.Store(nil)
	tp, err := other.build(context.Background(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	other.install(tp)
	if _, ok := other.router.Resolve("m2"); ok {
		t.Fatal("config-only topology should not have m2")
	}
	if err := other.reloadCatalog(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := other.router.Resolve("m2"); !ok {
		t.Fatal("reload did not bring m2 back")
	}
}
