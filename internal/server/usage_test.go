package server

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

func (e *env) get(t *testing.T, path, token string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, e.gw.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (e *env) waitWritten(t *testing.T, n int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for e.writer.Written.Load() < n {
		if time.Now().After(deadline) {
			t.Fatalf("written %d, want %d", e.writer.Written.Load(), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Requests flow through the gateway into Postgres and come back out of the
// admin usage API, split by key, model, provider and tag.
func TestUsageHistoryEndToEnd(t *testing.T) {
	e := setupFull(t, defaultModels, "", true)
	e.up.Script("model-a", fu.Step{Status: 500, Body: fu.ErrorBody(500, "boom")})
	e.up.Script("model-b", fu.Step{Body: fu.Completion("hello from backup"), Events: fu.Stream("hi")})

	readBody(t, e.post(t, chatBody, "X-Gateway-Tags", "feature=search"))
	events(t, e.post(t, streamBody, "X-Gateway-Tags", "feature=chat"))
	readBody(t, e.post(t, chatBody))
	e.waitWritten(t, 3)

	code, body := e.get(t, "/admin/api/usage?group_by=key,provider", adminToken)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	row := gjson.Get(body, `data.#(group.provider=="backup")`)
	if row.Get("requests").Int() != 3 || row.Get("group.key").String() != "svc" || row.Get("fallbacks").Int() != 3 {
		t.Fatalf("usage row = %s", row.Raw)
	}
	if row.Get("cost_usd").Float() <= 0 || row.Get("prompt_tokens").Int() == 0 {
		t.Errorf("cost/tokens missing: %s", row.Raw)
	}

	code, body = e.get(t, "/admin/api/usage/tags?tag=feature", adminToken)
	if code != 200 || gjson.Get(body, `data.#(value=="search").requests`).Int() != 1 {
		t.Fatalf("tags: %d %s", code, body)
	}

	code, body = e.get(t, "/admin/api/requests?fallback=true&limit=2", adminToken)
	if code != 200 || len(gjson.Get(body, "data").Array()) != 2 || gjson.Get(body, "next_before").String() == "" {
		t.Fatalf("requests: %d %s", code, body)
	}
	first := gjson.Get(body, "data.0")
	if first.Get("attempt_chain.0.class").String() != "upstream_5xx" || first.Get("provider").String() != "backup" {
		t.Fatalf("chain not stored: %s", first.Raw)
	}
	code, one := e.get(t, "/admin/api/requests/"+first.Get("id").String(), adminToken)
	if code != 200 || gjson.Get(one, "id").String() != first.Get("id").String() {
		t.Fatalf("by id: %d %s", code, one)
	}
	if code, _ := e.get(t, "/admin/api/usage?group_by=nope", adminToken); code != 400 {
		t.Errorf("bad group_by accepted: %d", code)
	}
	if code, _ := e.get(t, "/admin/api/usage", e.key); code != 401 {
		t.Errorf("virtual key accepted on admin API: %d", code)
	}
}

// Without a provider-reported cost, the catalogue prices the request.
func TestCatalogCost(t *testing.T) {
	e := setupWith(t, `
models:
  priced:
    targets: [ { provider: backup, model: model-b } ]
`, "")
	cat := fu.New()
	defer cat.Close()
	cat.Models = `{"data":[{"id":"model-b","context_length":100000,"pricing":{"prompt":"0.000002","completion":"0.00001"}}]}`
	if _, err := e.srv.Prices().SyncOpenRouter(context.Background(), "backup", cat.URL+"/models", cat.Client()); err != nil {
		t.Fatal(err)
	}
	e.up.Script("model-b", fu.Step{Body: `{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":1000,"completion_tokens":100}}`})
	readBody(t, e.post(t, `{"model":"priced","messages":[]}`))
	rec := e.sink.last(t)
	if rec.CostSource != "catalog" || rec.CostUSD < 0.00299 || rec.CostUSD > 0.00301 {
		t.Fatalf("cost = %v (%s), want 0.003 from the catalogue", rec.CostUSD, rec.CostSource)
	}
}

// lowest_cost uses synced prices; synced context windows also apply.
func TestLowestCostAndSyncedContextWindow(t *testing.T) {
	e := setupWith(t, `
models:
  cheap:
    strategy: lowest_cost
    targets:
      - { provider: primary, model: pricey }
      - { provider: backup, model: bargain }
`, "")
	cat := fu.New()
	defer cat.Close()
	cat.Models = `{"data":[
	  {"id":"pricey","context_length":100000,"pricing":{"prompt":"0.00001","completion":"0.00003"}},
	  {"id":"bargain","context_length":50,"pricing":{"prompt":"0.0000001","completion":"0.0000004"}}]}`
	for _, p := range []string{"primary", "backup"} {
		if _, err := e.srv.Prices().SyncOpenRouter(context.Background(), p, cat.URL+"/models", cat.Client()); err != nil {
			t.Fatal(err)
		}
	}
	e.up.Script("pricey", fu.Step{Body: fu.Completion("pricey")})
	e.up.Script("bargain", fu.Step{Body: fu.Completion("bargain")})
	if b := readBody(t, e.post(t, `{"model":"cheap","messages":[{"role":"user","content":"hi"}]}`)); !strings.Contains(b, "bargain") {
		t.Fatalf("short prompt should go to the cheapest: %s", b)
	}
	e.sink.last(t)
	long := strings.Repeat("word ", 400)
	if b := readBody(t, e.post(t, `{"model":"cheap","messages":[{"role":"user","content":"`+long+`"}]}`)); !strings.Contains(b, "pricey") {
		t.Fatalf("prompt too big for bargain's synced window should skip it: %s", b)
	}
	if r := skippedReasons(e.sink.last(t)); len(r) != 1 || r[0] != "backup/bargain:context_window" {
		t.Errorf("skipped = %v", r)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	e := setup(t)
	e.up.Script("model-a", fu.Step{Body: fu.Completion("ok")})
	readBody(t, e.post(t, chatBody))
	e.sink.last(t)
	if code, _ := e.get(t, "/metrics", adminToken); code != 401 {
		t.Errorf("admin token accepted for metrics: %d", code)
	}
	code, body := e.get(t, "/metrics", metricsToken)
	if code != 200 {
		t.Fatalf("%d", code)
	}
	for _, want := range []string{
		`roundhouse_requests_total{key="svc",provider="primary",route="smart",status="ok"} 1`,
		`roundhouse_tokens_total{key="svc",provider="primary",route="smart",type="prompt"} 10`,
		`roundhouse_attempts_total{provider="primary",result="ok",route="smart"} 1`,
		`roundhouse_provider_key_state{key="p1",provider="primary",state="healthy"} 1`,
		`roundhouse_cost_usd_total{key="svc",provider="primary",route="smart"} 0.00025`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(body, `"k1"`) || strings.Contains(body, "=\"k1\"") {
		t.Error("secret in metrics")
	}
}

func TestUsageAPIWithoutDatabase(t *testing.T) {
	e := setup(t)
	if code, body := e.get(t, "/admin/api/usage", adminToken); code != 503 || !strings.Contains(body, "database.url") {
		t.Fatalf("%d %s", code, body)
	}
}
