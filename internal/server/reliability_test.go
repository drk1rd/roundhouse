package server

import (
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/usage"
	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

func (e *env) adminGet(t *testing.T, token string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, e.gw.URL+"/admin/api/providers", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, readBody(t, resp)
}

func skippedReasons(rec *usage.Record) []string {
	var out []string
	for _, a := range rec.Attempts {
		if a.Skipped != "" {
			out = append(out, a.Provider+"/"+a.Model+":"+a.Skipped)
		}
	}
	return out
}

// A key that got a 429 with Retry-After stays out of rotation for later
// requests, instead of being hit again on every request.
func TestRateLimitedKeyCoolsDownAcrossRequests(t *testing.T) {
	e := setup(t)
	e.up.ScriptKey("model-a", "k1", fu.Step{Status: 429, Headers: map[string]string{"Retry-After": "60"}, Body: fu.ErrorBody(429, "slow")})
	e.up.Script("model-a", fu.Step{Body: fu.Completion("ok")})
	for range 6 {
		resp := e.post(t, chatBody)
		if b := readBody(t, resp); resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, b)
		}
		e.sink.last(t)
	}
	k1 := 0
	for _, r := range e.up.Requests() {
		if r.Auth == "Bearer k1" {
			k1++
		}
	}
	if k1 != 1 {
		t.Fatalf("cooling key k1 was called %d times, want 1", k1)
	}
}

// When every key is resting, the client gets a 429 with Retry-After at once,
// without another upstream call.
func TestAllKeysCoolingReturns429WithoutCalling(t *testing.T) {
	e := setupWith(t, `
models:
  solo:
    targets: [ { provider: backup, model: model-b } ]
`, "")
	e.up.Script("model-b", fu.Step{Status: 429, Headers: map[string]string{"Retry-After": "30"}, Body: fu.ErrorBody(429, "slow")})
	wantAPIError(t, e.post(t, `{"model":"solo","messages":[]}`), 429, "rate_limit_error")
	e.sink.last(t)
	resp := e.post(t, `{"model":"solo","messages":[]}`)
	wantAPIError(t, resp, 429, "rate_limit_error")
	if ra := resp.Header.Get("Retry-After"); ra != "30" && ra != "29" {
		t.Errorf("Retry-After = %q, want ~30", ra)
	}
	if n := e.up.Count("model-b"); n != 1 {
		t.Errorf("upstream called %d times, want 1", n)
	}
	if rec := e.sink.last(t); len(skippedReasons(rec)) != 1 {
		t.Errorf("chain = %+v", rec.Attempts)
	}
}

// A rejected key is parked; the other key carries the traffic.
func TestDeadKeyIsParked(t *testing.T) {
	e := setup(t)
	e.up.ScriptKey("model-a", "k2", fu.Step{Status: 401, Body: fu.ErrorBody(401, "invalid api key")})
	e.up.Script("model-a", fu.Step{Body: fu.Completion("ok")})
	for range 5 {
		resp := e.post(t, chatBody)
		readBody(t, resp)
		if resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
	}
	k2 := 0
	for _, r := range e.up.Requests() {
		if r.Auth == "Bearer k2" {
			k2++
		}
	}
	if k2 != 1 {
		t.Fatalf("dead key called %d times", k2)
	}
	code, body := e.adminGet(t, adminToken)
	if code != 200 {
		t.Fatalf("admin %d %s", code, body)
	}
	if st := gjson.Get(body, `providers.#(name=="primary").keys.#(label=="p2").state`).String(); st != "dead" {
		t.Errorf("p2 state = %q in %s", st, body)
	}
	if strings.Contains(body, "k2") && !strings.Contains(body, `"p2"`) {
		t.Error("admin output must use labels, not keys")
	}
	if strings.Contains(body, `"k1"`) || strings.Contains(body, `"kb"`) {
		t.Errorf("secret in admin output: %s", body)
	}
}

// After enough failures the circuit opens and the target is skipped
// without being called, until the open period ends and a probe succeeds.
func TestCircuitBreakerSkipsFailingTarget(t *testing.T) {
	e := setupWith(t, defaultModels, `
reliability:
  retry_backoff: 1ms
  circuit_breaker: { min_requests: 2, failure_rate: 0.5, open_for: 300ms, window: 10s }
`)
	e.up.Script("model-a", fu.Step{Status: 503, Body: fu.ErrorBody(503, "down")})
	e.up.Script("model-b", fu.Step{Body: fu.Completion("backup")})

	// First request: model-a fails twice (retry), circuit opens, backup serves.
	resp := e.post(t, chatBody)
	readBody(t, resp)
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	e.sink.last(t)
	callsA := e.up.Count("model-a")

	// Next requests skip model-a entirely.
	for range 3 {
		resp := e.post(t, chatBody)
		readBody(t, resp)
		if resp.Header.Get("X-Gateway-Attempts") != "1" {
			t.Errorf("attempts = %s, want 1 (skip open circuit)", resp.Header.Get("X-Gateway-Attempts"))
		}
		rec := e.sink.last(t)
		if r := skippedReasons(rec); len(r) != 1 || r[0] != "primary/model-a:circuit_open" {
			t.Errorf("skipped = %v", r)
		}
	}
	if n := e.up.Count("model-a"); n != callsA {
		t.Fatalf("open circuit still called: %d -> %d", callsA, n)
	}
	_, body := e.adminGet(t, adminToken)
	if st := gjson.Get(body, `targets.#(model=="model-a").state`).String(); st != "open" {
		t.Errorf("model-a circuit = %q", st)
	}

	// Recovery: after open_for, one probe goes through and closes it.
	e.up.Script("model-a", fu.Step{Body: fu.Completion("primary back")})
	time.Sleep(350 * time.Millisecond)
	resp = e.post(t, chatBody)
	if b := readBody(t, resp); !strings.Contains(b, "primary back") {
		t.Fatalf("probe did not go to model-a: %s", b)
	}
	_, body = e.adminGet(t, adminToken)
	if st := gjson.Get(body, `targets.#(model=="model-a").state`).String(); st != "closed" {
		t.Errorf("model-a circuit after probe = %q", st)
	}
}

// If every target's circuit is open, one is still tried rather than
// failing a request that might work.
func TestAllCircuitsOpenStillTriesOnce(t *testing.T) {
	e := setupWith(t, `
models:
  solo:
    targets: [ { provider: backup, model: model-b } ]
`, `
reliability:
  retry_backoff: 1ms
  circuit_breaker: { min_requests: 1, open_for: 1m }
`)
	// One failing request opens the circuit (min_requests: 1).
	e.up.Script("model-b", fu.Step{Status: 500, Body: fu.ErrorBody(500, "x")})
	wantAPIError(t, e.post(t, `{"model":"solo","messages":[]}`), 502, "upstream_error")
	e.sink.last(t)
	if n := e.up.Count("model-b"); n != 1 {
		t.Fatalf("retried a target whose circuit just opened (%d calls)", n)
	}
	before := e.up.Count("model-b")
	e.up.Script("model-b", fu.Step{Body: fu.Completion("alive again")})
	resp := e.post(t, `{"model":"solo","messages":[]}`)
	if b := readBody(t, resp); resp.StatusCode != 200 || !strings.Contains(b, "alive again") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if e.up.Count("model-b") != before+1 {
		t.Error("expected exactly one last-resort call")
	}
	rec := e.sink.last(t)
	if r := skippedReasons(rec); len(r) != 1 || !strings.HasSuffix(r[0], "circuit_open") {
		t.Errorf("chain = %+v", rec.Attempts)
	}
}

func TestContextWindowRouting(t *testing.T) {
	e := setupWith(t, `
models:
  sized:
    targets:
      - { provider: primary, model: small, context_window: 50 }
      - { provider: primary, model: medium, context_window: 2000 }
      - { provider: backup, model: large, context_window: 200000 }
`, "")
	e.up.Script("small", fu.Step{Body: fu.Completion("small")})
	e.up.Script("medium", fu.Step{Status: 400, Body: fu.ErrorBody(400, "This model's maximum context length is 2000 tokens")})
	e.up.Script("large", fu.Step{Body: fu.Completion("large")})

	// Short prompt: the small model serves it.
	resp := e.post(t, `{"model":"sized","messages":[{"role":"user","content":"hi"}]}`)
	if b := readBody(t, resp); !strings.Contains(b, "small") {
		t.Fatalf("short prompt: %s", b)
	}
	e.sink.last(t)

	// ~1000-token prompt: small is skipped without a call; medium overflows
	// anyway; large serves it.
	long := strings.Repeat("word ", 800)
	resp = e.post(t, `{"model":"sized","messages":[{"role":"user","content":"`+long+`"}]}`)
	if b := readBody(t, resp); resp.StatusCode != 200 || !strings.Contains(b, "large") {
		t.Fatalf("long prompt: %d %s", resp.StatusCode, b)
	}
	rec := e.sink.last(t)
	if r := skippedReasons(rec); len(r) != 1 || r[0] != "primary/small:context_window" {
		t.Errorf("skipped = %v", r)
	}
	if e.up.Count("small") != 1 {
		t.Error("small model was called for a prompt that can't fit")
	}
}

// Images count as a fixed amount, not their base64 size.
func TestEstimateIgnoresImageBytes(t *testing.T) {
	e := setupWith(t, `
models:
  vision:
    targets: [ { provider: primary, model: v, context_window: 8000 } ]
`, "")
	e.up.Script("v", fu.Step{Body: fu.Completion("seen")})
	img := strings.Repeat("A", 200_000)
	body := `{"model":"vision","messages":[{"role":"user","content":[{"type":"text","text":"what is this"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + img + `"}}]}]}`
	resp := e.post(t, body)
	if b := readBody(t, resp); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if r := skippedReasons(e.sink.last(t)); len(r) != 0 {
		t.Errorf("image wrongly skipped the target: %v", r)
	}
}

func TestAdminRequiresToken(t *testing.T) {
	e := setup(t)
	if code, _ := e.adminGet(t, ""); code != 401 {
		t.Errorf("no token: %d", code)
	}
	if code, _ := e.adminGet(t, "wrong"); code != 401 {
		t.Errorf("wrong token: %d", code)
	}
	if code, _ := e.adminGet(t, e.key); code != 401 {
		t.Errorf("virtual key accepted as admin token")
	}
}

// Chaos: many concurrent requests while the primary randomly rate-limits,
// errors, stalls or drops streams. Every request must either succeed or end
// cleanly, keys' in-flight counters must return to zero, and the race
// detector must stay quiet.
func TestChaosConcurrentFailover(t *testing.T) {
	e := setupWith(t, defaultModels, `
reliability:
  retry_backoff: 1ms
  key_cooldown: { rate_limit_base: 20ms, rate_limit_max: 50ms }
  circuit_breaker: { min_requests: 10, failure_rate: 0.9, open_for: 50ms }
`)
	var mu sync.Mutex
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec
	e.up.Func("model-a", func(int) fu.Step {
		mu.Lock()
		defer mu.Unlock()
		switch rng.IntN(6) {
		case 0:
			return fu.Step{Status: 429, Body: fu.ErrorBody(429, "slow")}
		case 1:
			return fu.Step{Status: 502, Body: fu.ErrorBody(502, "bad gateway")}
		case 2:
			return fu.Step{Events: fu.Stream("late"), FirstDelay: 400 * time.Millisecond}
		case 3:
			return fu.Step{Events: []string{fu.ErrorBody(503, "overloaded")}}
		default:
			return fu.Step{Body: fu.Completion("primary"), Events: fu.Stream("primary")}
		}
	})
	e.up.Script("model-b", fu.Step{Body: fu.Completion("backup"), Events: fu.Stream("backup")})

	const n = 60
	var wg sync.WaitGroup
	errs := make(chan string, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body := chatBody
			if i%2 == 0 {
				body = streamBody
			}
			req, _ := http.NewRequest(http.MethodPost, e.gw.URL+"/v1/chat/completions", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+e.key)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				errs <- err.Error()
				return
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(resp.Body)
			out := string(raw)
			if resp.StatusCode != 200 || strings.Contains(out, `"error"`) || (i%2 == 0 && !strings.Contains(out, "[DONE]")) {
				errs <- fmt.Sprintf("req %d: %d %s", i, resp.StatusCode, out)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	for range n {
		e.sink.last(t)
	}
	_, body := e.adminGet(t, adminToken)
	gjson.Get(body, "providers.#.keys.#.in_flight").ForEach(func(_, v gjson.Result) bool {
		v.ForEach(func(_, x gjson.Result) bool {
			if x.Int() != 0 {
				t.Errorf("key in-flight counter leaked: %s", body)
			}
			return true
		})
		return true
	})
}

// A 2xx that isn't JSON (here: SSE sent to a non-streaming request) is an
// upstream failure and fails over, never a 200 to the client.
func TestNonJSONSuccessFailsOver(t *testing.T) {
	e := setup(t)
	e.up.Script("model-a", fu.Step{Events: fu.Stream("wrong shape")})
	e.up.Script("model-b", fu.Step{Body: fu.Completion("backup")})
	resp := e.post(t, chatBody)
	if b := readBody(t, resp); resp.StatusCode != 200 || !strings.Contains(b, "backup") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
}
