package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

func (e *env) postKey(t *testing.T, key, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.gw.URL+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, readBody(t, resp)
}

// A customer's budget covers its teams' applications; a team's rate limit
// covers its applications together; tiers fill in application limits;
// requests carry team and customer tags.
func TestTeamsCustomersAndTiers(t *testing.T) {
	e := setupFull(t, defaultModels, "", true)
	e.up.Script("model-a", fu.Step{Body: fu.Completion("ok")}) // $0.00025 a request
	mustAdmin := func(method, path, body string, want int) string {
		t.Helper()
		code, b := e.admin(t, method, path, body)
		if code != want {
			t.Fatalf("%s %s: %d %s", method, path, code, b)
		}
		return b
	}
	mustAdmin(http.MethodPost, "/admin/api/groups", `{"name":"acme","kind":"customer","daily_budget_usd":0.0006}`, 201)
	mustAdmin(http.MethodPost, "/admin/api/groups", `{"name":"support","kind":"team","parent":"acme","rpm":100}`, 201)
	mustAdmin(http.MethodPost, "/admin/api/groups", `{"name":"sales","kind":"team","parent":"acme"}`, 201)
	mustAdmin(http.MethodPost, "/admin/api/tiers", `{"name":"starter","rpm":2,"description":"Two a minute"}`, 201)
	// Bad shapes are refused.
	mustAdmin(http.MethodPost, "/admin/api/groups", `{"name":"x","kind":"customer","parent":"acme"}`, 400)
	mustAdmin(http.MethodPost, "/admin/api/groups", `{"name":"y","kind":"team","parent":"support"}`, 400)

	a := gjson.Get(mustAdmin(http.MethodPost, "/admin/api/keys", `{"name":"bot-a","group":"support","tier":"starter"}`, 201), "key").Str
	b := gjson.Get(mustAdmin(http.MethodPost, "/admin/api/keys", `{"name":"bot-b","group":"sales"}`, 201), "key").Str
	mustAdmin(http.MethodPost, "/admin/api/keys", `{"name":"bot-c","group":"nope"}`, 400)

	// The tier limits bot-a to 2 requests a minute.
	for i := range 3 {
		code, body := e.postKey(t, a, chatBody)
		if i < 2 && code != 200 || i == 2 && (code != 429 || !strings.Contains(body, "this API key")) {
			t.Fatalf("request %d from bot-a: %d %s", i, code, body)
		}
		rec := e.sink.last(t)
		if i == 0 && (rec.Tags["team"] != "support" || rec.Tags["customer"] != "acme") {
			t.Fatalf("tags: %v", rec.Tags)
		}
	}

	// Spend: bot-a spent $0.0005; bot-b's first request takes acme to
	// $0.00075, over its $0.0006 day, so the next request from either team
	// is refused with the customer's budget.
	if code, body := e.postKey(t, b, chatBody); code != 200 {
		t.Fatalf("bot-b first: %d %s", code, body)
	}
	e.sink.last(t)
	code, body := e.postKey(t, b, chatBody)
	if code != 429 || !strings.Contains(body, "customer acme") {
		t.Fatalf("bot-b over the customer budget: %d %s", code, body)
	}
	e.sink.last(t)

	list := mustAdmin(http.MethodGet, "/admin/api/groups", "", 200)
	if got := gjson.Get(list, `data.#(name=="acme").teams`).String(); got != `["sales","support"]` {
		t.Fatalf("acme teams: %s", list)
	}
	if spent := gjson.Get(list, `data.#(name=="acme").spend.today_usd`).Float(); spent < 0.0007 {
		t.Fatalf("acme spend %v: %s", spent, list)
	}
	if apps := gjson.Get(list, `data.#(name=="support").applications`).String(); apps != `["bot-a"]` {
		t.Fatalf("support apps: %s", list)
	}

	// Raising the budget lets requests through again; deleting the team
	// leaves its application without one.
	mustAdmin(http.MethodPatch, "/admin/api/groups/acme", `{"daily_budget_usd":10}`, 200)
	if code, body := e.postKey(t, b, chatBody); code != 200 {
		t.Fatalf("after raising: %d %s", code, body)
	}
	e.sink.last(t)
	mustAdmin(http.MethodDelete, "/admin/api/groups/support", "", 204)
	if err := e.srv.dbKeys.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if k, _ := e.srv.keys.Get("bot-a"); k.Group != "" {
		t.Fatalf("bot-a still in %q", k.Group)
	}
}
