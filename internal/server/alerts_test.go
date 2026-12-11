package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

type inbox struct {
	mu   sync.Mutex
	msgs []string
	srv  *httptest.Server
}

func newInbox(t *testing.T) *inbox {
	in := &inbox{}
	in.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		in.mu.Lock()
		in.msgs = append(in.msgs, r.URL.Path+" "+string(b))
		in.mu.Unlock()
	}))
	t.Cleanup(in.srv.Close)
	return in
}

// wait returns the messages once one contains want.
func (in *inbox) wait(t *testing.T, want string) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		in.mu.Lock()
		msgs := append([]string(nil), in.msgs...)
		in.mu.Unlock()
		for _, m := range msgs {
			if strings.Contains(m, want) {
				return msgs
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	t.Fatalf("no alert containing %q; got %q", want, in.msgs)
	return nil
}

func (in *inbox) count(sub string) int {
	in.mu.Lock()
	defer in.mu.Unlock()
	n := 0
	for _, m := range in.msgs {
		if strings.Contains(m, sub) {
			n++
		}
	}
	return n
}

func alertsSetup(t *testing.T, in *inbox, moreKeys ...string) *env {
	extra := `
reliability:
  retry_backoff: 1ms
  circuit_breaker: { min_requests: 2, failure_rate: 0.5, open_for: 1m }
alerts:
  cooldown: 1h
  budget_thresholds: [0.8, 1]
  error_rate: { threshold: 0.5, window: 1m, min_requests: 3 }
  webhooks:
    - { url: "` + in.srv.URL + `/json" }
    - { url: "` + in.srv.URL + `/slack", format: slack, events: [key_parked] }
`
	e := setupFull(t, defaultModels, extra, false, moreKeys...)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go e.srv.alerts.Run(ctx)
	return e
}

func TestAlertKeyParkedOnceAndSlackFormat(t *testing.T) {
	in := newInbox(t)
	e := alertsSetup(t, in)
	e.up.ScriptKey("model-a", "k2", fu.Step{Status: 401, Body: fu.ErrorBody(401, "invalid key k2")})
	e.up.Script("model-a", fu.Step{Body: fu.Completion("ok")})
	for range 6 {
		readBody(t, e.post(t, chatBody))
		e.sink.last(t)
	}
	msgs := in.wait(t, "key_parked")
	var js string
	for _, m := range msgs {
		if strings.HasPrefix(m, "/json ") && strings.Contains(m, "key_parked") {
			js = strings.TrimPrefix(m, "/json ")
		}
	}
	if gjson.Get(js, "subject").Str != "primary/p2" || gjson.Get(js, "severity").Str != "critical" || gjson.Get(js, "source").Str != "roundhouse" {
		t.Fatalf("json alert = %s", js)
	}
	slack := in.wait(t, "/slack ")
	for _, m := range slack {
		if strings.HasPrefix(m, "/slack ") {
			var p map[string]string
			_ = json.Unmarshal([]byte(strings.TrimPrefix(m, "/slack ")), &p)
			if !strings.Contains(p["text"], "*Provider key primary/p2 was rejected*") {
				t.Errorf("slack text = %q", p["text"])
			}
		}
	}
	if n := in.count("/json") + in.count("/slack"); n != 2 {
		t.Errorf("key_parked delivered %d times, want once per webhook", n)
	}
}

func TestAlertCircuitOpenAndErrorSpike(t *testing.T) {
	in := newInbox(t)
	e := alertsSetup(t, in)
	down := fu.Step{Status: 503, Body: fu.ErrorBody(503, "down")}
	e.up.Script("model-a", down)
	e.up.Script("model-b", down)
	for range 3 {
		readBody(t, e.post(t, chatBody))
		e.sink.last(t)
	}
	in.wait(t, `"kind":"circuit_open"`)
	msgs := in.wait(t, `"kind":"error_spike"`)
	for _, m := range msgs {
		if strings.Contains(m, "error_spike") && !strings.Contains(m, `"model":"smart"`) {
			t.Errorf("error spike alert: %s", m)
		}
	}
	// Only the JSON webhook gets these; the Slack one is filtered to key_parked.
	if in.count("/slack") != 0 {
		t.Error("event filter ignored")
	}
}

func TestAlertBudgetThresholds(t *testing.T) {
	in := newInbox(t)
	key, item := keyItem("spender", ", daily_budget_usd: 0.0003")
	e := alertsSetup(t, in, item)
	e.up.Script("model-a", fu.Step{Body: fu.Completion("ok")}) // $0.00025 each
	readBody(t, e.postAs(t, key, chatBody))
	e.sink.last(t)
	in.wait(t, `has used 80% of its daily budget`)
	readBody(t, e.postAs(t, key, chatBody))
	e.sink.last(t)
	msgs := in.wait(t, `has spent 100% of its daily budget`)
	for _, m := range msgs {
		if strings.Contains(m, "100%") && !strings.Contains(m, "refused") {
			t.Errorf("hard budget alert should say requests are refused: %s", m)
		}
	}
}
