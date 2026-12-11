package server

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/store/storetest"
	"github.com/drk1rd/roundhouse/internal/usage"
	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

type captureSink struct {
	mu   sync.Mutex
	recs []*usage.Record
	ch   chan struct{}
}

func (c *captureSink) Record(r *usage.Record) {
	c.mu.Lock()
	c.recs = append(c.recs, r)
	c.mu.Unlock()
	c.ch <- struct{}{}
}

// last waits for the next record.
func (c *captureSink) last(t *testing.T) *usage.Record {
	t.Helper()
	select {
	case <-c.ch:
	case <-time.After(5 * time.Second):
		t.Fatal("no usage record")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.recs[len(c.recs)-1]
}

type env struct {
	srv     *Server
	writer  *usage.Writer
	db      *pgxpool.Pool
	up      *fu.Server
	gw      *httptest.Server
	sink    *captureSink
	key     string
	limited string
}

const defaultModels = `
models:
  smart:
    targets:
      - { provider: primary, model: model-a }
      - { provider: backup, model: model-b }
    timeouts: { ttft: 300ms, idle: 300ms, total: 5s }
  "openrouter/*":
    targets: [ { provider: primary, model: "$1" } ]
`

func setup(t *testing.T) *env { return setupWith(t, defaultModels, "") }

// setupWith starts a gateway in front of a fake upstream. models and extra
// are YAML appended to the base config (providers and virtual keys).
func setupWith(t *testing.T, models, extra string) *env {
	t.Helper()
	return setupFull(t, models, extra, false)
}

// setupFull optionally adds a Postgres usage store (skipped without
// ROUNDHOUSE_TEST_DATABASE_URL).
func setupFull(t *testing.T, models, extra string, withDB bool, moreKeys ...string) *env {
	t.Helper()
	if extra == "" {
		extra = "reliability: { retry_backoff: 1ms }"
	}
	up := fu.New()
	t.Cleanup(up.Close)
	key, hash, _ := auth.Generate()
	limited, lhash, _ := auth.Generate()
	yaml := `
server:
  admin_token: ` + adminToken + `
  metrics_token: ` + metricsToken + `
  secret_key: ` + secretKey + `
` + extra + `
providers:
  primary:
    type: openai_compat
    base_url: ` + up.URL + `
    keys: [ { label: p1, value: k1 }, { label: p2, value: k2 } ]
  backup:
    type: openai_compat
    base_url: ` + up.URL + `
    keys: [ { label: b1, value: kb } ]
  claude:
    type: anthropic
    base_url: ` + up.URL + `
    keys: [ { label: a1, value: ka } ]
    max_tokens: 1234
  azure:
    type: azure_openai
    base_url: ` + up.URL + `
    keys: [ { label: z1, value: kz } ]
` + models + `
virtual_keys:
  - name: svc
    key_sha256: ` + hash + `
    tags: { team: core }
  - name: limited
    key_sha256: ` + lhash + `
    models: [ "openrouter/*" ]
` + strings.Join(moreKeys, "\n") + `
`
	cfg, err := config.Parse([]byte(yaml), func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	sink := &captureSink{ch: make(chan struct{}, 100)}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	opts := Options{Sink: sink}
	if withDB {
		opts.DB = storetest.DB(t)
		w, err := usage.NewWriter(opts.DB, usage.WriterConfig{
			QueueSize: 1000, BatchSize: 100, FlushInterval: 10 * time.Millisecond, SpillDir: t.TempDir(),
		}, log)
		if err != nil {
			t.Fatal(err)
		}
		w.Start()
		t.Cleanup(func() { w.Close(context.Background()) })
		opts.Writer = w
	}
	srv, err := New(cfg, log, opts)
	if err != nil {
		t.Fatal(err)
	}
	if srv.dbKeys != nil {
		if err := srv.dbKeys.Load(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	gw := httptest.NewServer(srv.Handler())
	t.Cleanup(gw.Close)
	return &env{srv: srv, writer: opts.Writer, db: opts.DB, up: up, gw: gw, sink: sink, key: key, limited: limited}
}

func (e *env) post(t *testing.T, body string, hdr ...string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.gw.URL+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+e.key)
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

func readBody(t *testing.T, r *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// events reads the data payloads of an SSE response.
func events(t *testing.T, r *http.Response) []string {
	t.Helper()
	var out []string
	sc := bufio.NewScanner(r.Body)
	for sc.Scan() {
		if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			out = append(out, d)
		}
	}
	return out
}

func wantAPIError(t *testing.T, r *http.Response, status int, typ string) string {
	t.Helper()
	b := readBody(t, r)
	if r.StatusCode != status {
		t.Fatalf("status %d, want %d: %s", r.StatusCode, status, b)
	}
	if got := gjson.Get(b, "error.type").String(); got != typ {
		t.Fatalf("error.type %q, want %q: %s", got, typ, b)
	}
	if !gjson.Get(b, "error.message").Exists() || !gjson.Get(b, "error").IsObject() {
		t.Fatalf("not an OpenAI error: %s", b)
	}
	return b
}

const metricsToken = "c0ffee5d5c3712955042212316173ccf37be800a1d4b8b1b0d7d8c6d8ad1e8f8"

const adminToken = "3b5d5c3712955042212316173ccf37be800a1d4b8b1b0d7d8c6d8ad1e8f8a0c1"

const chatBody = `{"model":"smart","messages":[{"role":"user","content":"hi"}],"temperature":0.3,"unknown_field":{"kept":true}}`
const streamBody = `{"model":"smart","stream":true,"messages":[{"role":"user","content":"hi"}]}`

func TestNonStreamPassthrough(t *testing.T) {
	e := setup(t)
	e.up.Script("model-a", fu.Step{Body: fu.Completion("hello there")})
	resp := e.post(t, chatBody, "X-Gateway-Tags", "feature=summarize,team=spoofed")
	b := readBody(t, resp)
	if resp.StatusCode != 200 || gjson.Get(b, "choices.0.message.content").String() != "hello there" {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	for h, want := range map[string]string{
		"X-Gateway-Provider": "primary", "X-Gateway-Upstream-Model": "model-a",
		"X-Gateway-Attempts": "1", "X-Gateway-Cost-USD": "0.00025",
	} {
		if got := resp.Header.Get(h); got != want {
			t.Errorf("%s = %q, want %q", h, got, want)
		}
	}
	if resp.Header.Get("X-Request-Id") == "" {
		t.Error("no X-Request-Id")
	}
	reqs := e.up.Requests()
	if len(reqs) != 1 || reqs[0].Model != "model-a" {
		t.Fatalf("upstream got %+v", reqs)
	}
	if !gjson.GetBytes(reqs[0].Body, "unknown_field.kept").Bool() || gjson.GetBytes(reqs[0].Body, "temperature").Float() != 0.3 {
		t.Errorf("fields not passed through: %s", reqs[0].Body)
	}
	if a := reqs[0].Auth; a != "Bearer k1" && a != "Bearer k2" {
		t.Errorf("upstream auth = %q", a)
	}
	rec := e.sink.last(t)
	if rec.Status != usage.StatusOK || rec.PromptTokens != 10 || rec.CompletionTokens != 2 ||
		rec.CostUSD != 0.00025 || rec.CostSource != "provider" || rec.VirtualKey != "svc" {
		t.Errorf("record = %+v", rec)
	}
	if rec.Tags["team"] != "core" || rec.Tags["feature"] != "summarize" {
		t.Errorf("tags = %v (key tags must win)", rec.Tags)
	}
}

func TestAuthAndValidationErrors(t *testing.T) {
	e := setup(t)
	do := func(method, path, key, body string) *http.Response {
		req, _ := http.NewRequest(method, e.gw.URL+path, strings.NewReader(body))
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	wantAPIError(t, do("POST", "/v1/chat/completions", "", chatBody), 401, "authentication_error")
	wantAPIError(t, do("POST", "/v1/chat/completions", "rh-live_wrong", chatBody), 401, "authentication_error")
	wantAPIError(t, do("GET", "/v1/chat/completions", e.key, ""), 405, "invalid_request_error")
	wantAPIError(t, do("POST", "/v1/chat/completions", e.key, "not json"), 400, "invalid_request_error")
	wantAPIError(t, do("POST", "/v1/chat/completions", e.key, `{"messages":[]}`), 400, "invalid_request_error")
	wantAPIError(t, do("POST", "/v1/chat/completions", e.key, `{"model":"nope"}`), 404, "not_found_error")
	wantAPIError(t, do("POST", "/v1/chat/completions", e.limited, chatBody), 403, "permission_error")
	wantAPIError(t, do("GET", "/v1/whatever", e.key, ""), 404, "not_found_error")
	if n := len(e.up.Requests()); n != 0 {
		t.Errorf("upstream called %d times", n)
	}
}

func TestModelsList(t *testing.T) {
	e := setup(t)
	for key, want := range map[string]string{e.key: "smart", e.limited: ""} {
		req, _ := http.NewRequest("GET", e.gw.URL+"/v1/models", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b := readBody(t, resp)
		resp.Body.Close()
		if got := gjson.Get(b, "data.#.id").String(); got != `[`+quoteIf(want)+`]` {
			t.Errorf("models = %s, want %q", got, want)
		}
	}
}

func quoteIf(s string) string {
	if s == "" {
		return ""
	}
	return `"` + s + `"`
}

func TestRateLimitedKeyMovesToNextKey(t *testing.T) {
	e := setup(t)
	e.up.Script("model-a",
		fu.Step{Status: 429, Body: fu.ErrorBody(429, "slow down")},
		fu.Step{Body: fu.Completion("ok")})
	resp := e.post(t, chatBody)
	readBody(t, resp)
	if resp.StatusCode != 200 || resp.Header.Get("X-Gateway-Attempts") != "2" {
		t.Fatalf("status %d attempts %s", resp.StatusCode, resp.Header.Get("X-Gateway-Attempts"))
	}
	reqs := e.up.Requests()
	if reqs[0].Auth == reqs[1].Auth {
		t.Errorf("same key used twice: %s", reqs[0].Auth)
	}
	rec := e.sink.last(t)
	if rec.Attempts[0].Class != "rate_limited" || rec.Provider != "primary" {
		t.Errorf("record = %+v", rec)
	}
}

func TestServerErrorRetriesOnceThenFallsBack(t *testing.T) {
	e := setup(t)
	e.up.Script("model-a", fu.Step{Status: 500, Body: fu.ErrorBody(500, "boom")})
	e.up.Script("model-b", fu.Step{Body: fu.Completion("from backup")})
	resp := e.post(t, chatBody)
	b := readBody(t, resp)
	if resp.StatusCode != 200 || !strings.Contains(b, "from backup") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if got := resp.Header.Get("X-Gateway-Attempts"); got != "3" {
		t.Errorf("attempts = %s, want 3 (retry once, then fall back)", got)
	}
	if resp.Header.Get("X-Gateway-Provider") != "backup" {
		t.Errorf("provider = %s", resp.Header.Get("X-Gateway-Provider"))
	}
}

func TestBadRequestIsReturnedNotRetried(t *testing.T) {
	e := setup(t)
	e.up.Script("model-a", fu.Step{Status: 400, Body: `{"error":{"message":"temperature must be <= 2","type":"invalid_request_error","code":"invalid_value"}}`})
	b := wantAPIError(t, e.post(t, chatBody), 400, "invalid_request_error")
	if gjson.Get(b, "error.message").String() != "temperature must be <= 2" || gjson.Get(b, "error.code").String() != "invalid_value" {
		t.Errorf("body = %s", b)
	}
	if n := len(e.up.Requests()); n != 1 {
		t.Errorf("upstream called %d times", n)
	}
}

func TestContextLengthFallsBack(t *testing.T) {
	e := setup(t)
	e.up.Script("model-a", fu.Step{Status: 400, Body: fu.ErrorBody(400, "This model's maximum context length is 8192 tokens")})
	e.up.Script("model-b", fu.Step{Body: fu.Completion("bigger window")})
	resp := e.post(t, chatBody)
	if b := readBody(t, resp); resp.StatusCode != 200 || !strings.Contains(b, "bigger window") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
}

func TestAllRateLimitedReturns429(t *testing.T) {
	e := setup(t)
	limited := fu.Step{Status: 429, Headers: map[string]string{"Retry-After": "7"}, Body: fu.ErrorBody(429, "limited")}
	e.up.Script("model-a", limited)
	e.up.Script("model-b", limited)
	resp := e.post(t, chatBody)
	wantAPIError(t, resp, 429, "rate_limit_error")
	if resp.Header.Get("Retry-After") != "7" {
		t.Errorf("Retry-After = %q", resp.Header.Get("Retry-After"))
	}
	if n := len(e.up.Requests()); n != 3 {
		t.Errorf("attempts = %d, want 3 (2 primary keys + 1 backup)", n)
	}
	if rec := e.sink.last(t); rec.Status != usage.StatusError || rec.HTTPStatus != 429 {
		t.Errorf("record = %+v", rec)
	}
}

func TestDeadKeysReturn502WithoutLeakingKeys(t *testing.T) {
	e := setup(t)
	dead := fu.Step{Status: 401, Body: fu.ErrorBody(401, "invalid key k1")}
	e.up.Script("model-a", dead)
	e.up.Script("model-b", dead)
	b := wantAPIError(t, e.post(t, chatBody), 502, "upstream_error")
	if strings.Contains(b, "k1") {
		t.Errorf("upstream error text leaked to client: %s", b)
	}
}

func TestStreamHidesInjectedUsage(t *testing.T) {
	e := setup(t)
	e.up.Script("model-a", fu.Step{Events: fu.Stream("Hello", " world"), Comments: 2})
	resp := e.post(t, streamBody)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d ct %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	ev := events(t, resp)
	if len(ev) != 4 || ev[3] != "[DONE]" {
		t.Fatalf("events = %q", ev)
	}
	for _, x := range ev {
		if strings.Contains(x, `"usage"`) {
			t.Errorf("usage chunk leaked to a client that didn't ask: %s", x)
		}
	}
	if !gjson.GetBytes(e.up.Requests()[0].Body, "stream_options.include_usage").Bool() {
		t.Error("include_usage not injected")
	}
	rec := e.sink.last(t)
	if rec.Status != usage.StatusOK || rec.CompletionTokens != 2 || rec.CostSource != "provider" || rec.TTFT <= 0 {
		t.Errorf("record = %+v", rec)
	}
}

func TestStreamKeepsUsageWhenAsked(t *testing.T) {
	e := setup(t)
	e.up.Script("model-a", fu.Step{Events: fu.Stream("Hi")})
	resp := e.post(t, `{"model":"smart","stream":true,"stream_options":{"include_usage":true},"messages":[]}`)
	ev := events(t, resp)
	if len(ev) != 4 || !strings.Contains(ev[2], `"usage"`) {
		t.Fatalf("events = %q", ev)
	}
}

func TestStreamFailsOverBeforeCommit(t *testing.T) {
	cases := map[string]fu.Step{
		"500":         {Status: 500, Body: fu.ErrorBody(500, "boom")},
		"error event": {Events: []string{fu.ErrorBody(502, "provider returned error"), "[DONE]"}},
		"ttft":        {Events: fu.Stream("late"), Comments: 1, FirstDelay: time.Second},
		"empty":       {Events: []string{}},
	}
	for name, step := range cases {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			e.up.Script("model-a", step)
			e.up.Script("model-b", fu.Step{Events: fu.Stream("backup")})
			resp := e.post(t, streamBody)
			ev := events(t, resp)
			if resp.StatusCode != 200 || len(ev) != 3 || !strings.Contains(ev[0], "backup") {
				t.Fatalf("status %d events %q", resp.StatusCode, ev)
			}
			if rec := e.sink.last(t); rec.Provider != "backup" || rec.Status != usage.StatusOK {
				t.Errorf("record = %+v", rec)
			}
		})
	}
}

func TestStreamDropAfterCommitIsPartial(t *testing.T) {
	e := setup(t)
	e.up.Script("model-a", fu.Step{Events: fu.Stream("one", "two", "three"), DropAfter: 2})
	resp := e.post(t, streamBody)
	ev := events(t, resp)
	if len(ev) != 3 || !strings.Contains(ev[1], "two") {
		t.Fatalf("events = %q", ev)
	}
	if gjson.Get(ev[2], "error.code").String() != "stream_interrupted" {
		t.Errorf("last event = %s, want a stream_interrupted error", ev[2])
	}
	if rec := e.sink.last(t); rec.Status != usage.StatusPartial || len(rec.Attempts) != 1 {
		t.Errorf("record = %+v", rec)
	}
}

func TestStreamIdleTimeoutAfterCommit(t *testing.T) {
	e := setup(t)
	// The first event arrives, then the upstream goes silent past the 300ms idle timeout.
	e.up.Script("model-a", fu.Step{Events: fu.Stream("a", "b"), HangAfter: 1})
	start := time.Now()
	ev := events(t, e.post(t, streamBody))
	if len(ev) != 2 || gjson.Get(ev[1], "error.code").String() != "stream_interrupted" {
		t.Fatalf("events = %q", ev)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("idle timeout took %v", d)
	}
	rec := e.sink.last(t)
	if rec.Status != usage.StatusPartial || rec.ErrorClass != "timeout" {
		t.Errorf("record = %+v", rec)
	}
}

func TestWildcardPassthrough(t *testing.T) {
	e := setup(t)
	e.up.Script("anthropic/claude-sonnet-4.5", fu.Step{Body: fu.Completion("wild")})
	resp := e.post(t, `{"model":"openrouter/anthropic/claude-sonnet-4.5","messages":[]}`)
	if b := readBody(t, resp); resp.StatusCode != 200 || !strings.Contains(b, "wild") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if got := resp.Header.Get("X-Gateway-Upstream-Model"); got != "anthropic/claude-sonnet-4.5" {
		t.Errorf("upstream model = %s", got)
	}
}

func TestClientCancelIsRecorded(t *testing.T) {
	e := setup(t)
	e.up.Script("model-a", fu.Step{Hang: true})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.gw.URL+"/v1/chat/completions", strings.NewReader(chatBody))
	req.Header.Set("Authorization", "Bearer "+e.key)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("expected the client to give up")
	}
	if rec := e.sink.last(t); rec.Status != usage.StatusCancelled {
		t.Errorf("record = %+v", rec)
	}
}

func TestHealth(t *testing.T) {
	e := setup(t)
	get := func(p string) int {
		resp, err := http.Get(e.gw.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if get("/healthz") != 200 || get("/readyz") != 200 {
		t.Fatal("not healthy")
	}
}
