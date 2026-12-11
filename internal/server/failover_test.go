package server

import (
	"strings"
	"testing"
	"time"

	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

func attemptClasses(e *env, t *testing.T) []string {
	t.Helper()
	var out []string
	for _, a := range e.sink.last(t).Attempts {
		c := a.Provider + ":" + a.Class
		if a.Skipped != "" {
			c = a.Provider + ":skip:" + a.Skipped
		}
		out = append(out, c)
	}
	return out
}

const hedgedModels = `
models:
  smart:
    targets:
      - { provider: primary, model: model-a }
      - { provider: backup, model: model-b }
    hedge: { after: 50ms }
    timeouts: { ttft: 3s, idle: 3s, total: 5s }
`

// A slow first target gets a hedge; the faster answer wins and the slow call
// is cancelled and recorded as such.
func TestHedgeUsesTheFasterTarget(t *testing.T) {
	e := setupWith(t, hedgedModels, "")
	e.up.Script("model-a", fu.Step{Delay: 2 * time.Second, Body: fu.Completion("slow")})
	e.up.Script("model-b", fu.Step{Body: fu.Completion("fast")})
	start := time.Now()
	resp := e.post(t, chatBody)
	body := readBody(t, resp)
	if resp.StatusCode != 200 || !strings.Contains(body, "fast") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("took %v: the hedge did not win", d)
	}
	if p := resp.Header.Get("X-Gateway-Provider"); p != "backup" {
		t.Fatalf("provider %q", p)
	}
	got := strings.Join(attemptClasses(e, t), ",")
	if !strings.Contains(got, "primary:hedge_lost") || !strings.Contains(got, "backup:") {
		t.Fatalf("attempts = %s", got)
	}
}

// A fast first target never triggers the hedge.
func TestHedgeNotSentWhenFirstIsFast(t *testing.T) {
	e := setupWith(t, hedgedModels, "")
	e.up.Script("model-a", fu.Step{Body: fu.Completion("quick")})
	e.up.Script("model-b", fu.Step{Body: fu.Completion("unused")})
	resp := e.post(t, chatBody)
	if b := readBody(t, resp); resp.StatusCode != 200 || !strings.Contains(b, "quick") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	e.sink.last(t)
	if n := e.up.Count("model-b"); n != 0 {
		t.Fatalf("backup called %d times", n)
	}
}

// Streams race up to the first event.
func TestHedgeStream(t *testing.T) {
	e := setupWith(t, hedgedModels, "")
	e.up.Script("model-a", fu.Step{FirstDelay: 2 * time.Second, Events: fu.Stream("slow")})
	e.up.Script("model-b", fu.Step{Events: fu.Stream("fast", "!")})
	start := time.Now()
	resp := e.post(t, `{"model":"smart","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	evs := strings.Join(events(t, resp), "\n")
	if !strings.Contains(evs, "fast") || strings.Contains(evs, "slow") {
		t.Fatalf("events: %s", evs)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("took %v", d)
	}
	e.sink.last(t)
}

// If the first target fails before the hedge is due, the request carries on
// through the normal loop: a 5xx is retried on another key, then the next
// target answers.
func TestHedgeFastFailureFallsBack(t *testing.T) {
	e := setupWith(t, hedgedModels, "")
	e.up.Script("model-a", fu.Step{Status: 503, Body: fu.ErrorBody(503, "overloaded")})
	e.up.Script("model-b", fu.Step{Body: fu.Completion("ok")})
	resp := e.post(t, chatBody)
	if b := readBody(t, resp); resp.StatusCode != 200 || !strings.Contains(b, "ok") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	e.sink.last(t)
	if a, b := e.up.Count("model-a"), e.up.Count("model-b"); a != 2 || b != 1 {
		t.Fatalf("calls a=%d b=%d, want 2 and 1", a, b)
	}
}

// fail_over_on: an empty reply moves on to the next target.
func TestFailOverOnEmptyReply(t *testing.T) {
	e := setupWith(t, `
models:
  smart:
    targets:
      - { provider: primary, model: model-a }
      - { provider: backup, model: model-b }
    fail_over_on: [ empty_reply, invalid_json ]
`, "")
	e.up.Script("model-a", fu.Step{Body: fu.Completion("")})
	e.up.Script("model-b", fu.Step{Body: fu.Completion("hello")})
	resp := e.post(t, chatBody)
	if b := readBody(t, resp); resp.StatusCode != 200 || !strings.Contains(b, "hello") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if got := strings.Join(attemptClasses(e, t), ","); !strings.Contains(got, "primary:bad_reply") {
		t.Fatalf("attempts = %s", got)
	}

	// JSON was asked for and the first reply isn't JSON.
	e.up.Script("model-a", fu.Step{Body: fu.Completion("Sure! Here you go.")})
	e.up.Script("model-b", fu.Step{Body: fu.Completion("```json\n{\"ok\":true}\n```")})
	resp = e.post(t, `{"model":"smart","response_format":{"type":"json_object"},"messages":[{"role":"user","content":"hi"}]}`)
	if b := readBody(t, resp); resp.StatusCode != 200 || !strings.Contains(b, "ok") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if got := strings.Join(attemptClasses(e, t), ","); !strings.Contains(got, "primary:bad_reply") || !strings.Contains(got, "backup:") {
		t.Fatalf("attempts = %s", got)
	}

	// Without the check, an empty reply is returned as it is.
	e2 := setup(t)
	e2.up.Script("model-a", fu.Step{Body: fu.Completion("")})
	resp = e2.post(t, chatBody)
	readBody(t, resp)
	if resp.StatusCode != 200 || e2.up.Count("model-b") != 0 {
		t.Fatalf("status %d, backup calls %d", resp.StatusCode, e2.up.Count("model-b"))
	}
	e2.sink.last(t)
}

// The retry budget stops an outage from multiplying upstream calls.
func TestRetryBudgetCapsExtraCalls(t *testing.T) {
	e := setupWith(t, defaultModels, "reliability: { retry_backoff: 1ms, retry_budget: { ratio: 0.5, min_per_second: 0 } }")
	e.up.Script("model-a", fu.Step{Status: 500, Body: fu.ErrorBody(500, "down")})
	e.up.Script("model-b", fu.Step{Status: 500, Body: fu.ErrorBody(500, "down")})
	const n = 20
	budgetSkips := 0
	for range n {
		readBody(t, e.post(t, chatBody))
		for _, c := range attemptClasses(e, t) {
			if strings.HasSuffix(c, ":skip:retry_budget") {
				budgetSkips++
			}
		}
	}
	calls := e.up.Count("model-a") + e.up.Count("model-b")
	// Without a budget each request makes 3 calls (60). With ratio 0.5 the
	// extras stay near half the requests.
	if calls > n+n/2+2 {
		t.Fatalf("%d upstream calls for %d requests", calls, n)
	}
	if budgetSkips == 0 {
		t.Fatal("no request recorded a retry_budget skip")
	}
}
