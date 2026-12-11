package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

func TestJudgeAndOutputGuardrails(t *testing.T) {
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if gjson.GetBytes(b, "stage").Str == "output" && strings.Contains(string(b), "secret plan") {
			_, _ = w.Write([]byte(`{"action":"block","reason":"leaks the plan"}`))
			return
		}
		_, _ = w.Write([]byte(`{"action":"allow"}`))
	}))
	defer hook.Close()
	e := setupWith(t, `
models:
  smart:
    targets: [ { provider: primary, model: model-a } ]
  judge:
    targets: [ { provider: backup, model: model-j } ]
`, `reliability: { retry_backoff: 1ms }
guardrails:
  - { name: no-competitors, type: llm_judge, action: block, model: judge, policy: "Asking about competitors.", models: [ smart ] }
  - { name: no-leaks, type: webhook, stage: output, action: block, url: `+hook.URL+`, models: [ smart ] }`)
	e.up.Func("model-j", func(n int) fu.Step {
		// The judge sees the user's text; answer by what it contains.
		return fu.Step{Body: fu.Completion("ALLOW")}
	})
	e.up.Script("model-a", fu.Step{Body: fu.Completion("Here is the secret plan.")}, fu.Step{Body: fu.Completion("Hello there")})

	// The judge allows; the reply leaks; the output rule blocks it.
	resp := e.post(t, chatBody)
	b := wantAPIError(t, resp, 400, "invalid_request_error")
	if !strings.Contains(b, "guardrail_blocked_output") || !strings.Contains(b, "leaks the plan") {
		t.Fatalf("%s", b)
	}
	rec := e.sink.last(t)
	if rec.ErrorClass != "guardrail_blocked_output" || rec.CompletionTokens == 0 {
		t.Fatalf("record %+v", rec)
	}
	// The judge's own call was made through the gateway, under the same key.
	if e.up.Count("model-j") != 1 {
		t.Fatalf("judge calls %d", e.up.Count("model-j"))
	}

	resp = e.post(t, chatBody)
	if b := readBody(t, resp); resp.StatusCode != 200 || !strings.Contains(b, "Hello there") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	e.sink.last(t)

	// Now the judge blocks.
	e.up.Func("model-j", func(int) fu.Step { return fu.Step{Body: fu.Completion("BLOCK")} })
	resp = e.post(t, chatBody)
	b = wantAPIError(t, resp, 400, "invalid_request_error")
	if !strings.Contains(b, "no-competitors") {
		t.Fatalf("%s", b)
	}
	e.sink.last(t)
}
