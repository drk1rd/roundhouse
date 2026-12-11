package server

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

func TestRoutingOverrides(t *testing.T) {
	allowed, item := keyItem("ops", ", allow_overrides: true")
	e := setupFull(t, defaultModels, "", false, item)
	e.up.Script("model-a", fu.Step{Status: 500, Body: fu.ErrorBody(500, "boom")})
	e.up.Script("model-b", fu.Step{Body: fu.Completion("from b")})

	// Keys without the permission are refused.
	b := wantAPIError(t, e.post(t, chatBody, "X-Gateway-Route", "backup/model-b"), 403, "permission_error")
	if gjson.Get(b, "error.code").Str != "overrides_not_allowed" {
		t.Fatalf("%s", b)
	}
	// Pin straight to the second target: the failing primary is never called.
	resp := e.postAs(t, allowed, chatBody+"")
	readBody(t, resp)
	e.sink.last(t)
	before := e.up.Count("model-a")
	req := e.postWith(t, allowed, chatBody, "X-Gateway-Route", "backup/model-b")
	if body := readBody(t, req); req.StatusCode != 200 || !strings.Contains(body, "from b") || e.up.Count("model-a") != before {
		t.Fatalf("pin: %d %s", req.StatusCode, body)
	}
	e.sink.last(t)
	// No fallback: the primary fails and the error comes back.
	if r := e.postWith(t, allowed, chatBody, "X-Gateway-No-Fallback", "true"); r.StatusCode != 502 {
		t.Fatalf("no-fallback status %d", r.StatusCode)
	}
	e.sink.last(t)
	// Unknown target.
	wantAPIError(t, e.postWith(t, allowed, chatBody, "X-Gateway-Route", "nope/x"), 400, "invalid_request_error")
}

func TestGuardrails(t *testing.T) {
	e := setupWith(t, defaultModels, `
reliability: { retry_backoff: 1ms }
guardrails:
  - { name: pii, action: redact, detectors: [email] }
  - { name: secrets, action: block, detectors: [aws_access_key], models: ["smart"] }
`)
	e.up.Script("model-a", fu.Step{Body: fu.Completion("ok")})
	resp := e.post(t, `{"model":"smart","messages":[{"role":"user","content":"write to jane@example.com"}]}`)
	readBody(t, resp)
	if resp.Header.Get("X-Gateway-Guardrails") != "redacted: pii/email=1" {
		t.Errorf("header = %q", resp.Header.Get("X-Gateway-Guardrails"))
	}
	sent := e.up.Requests()[0].Body
	if strings.Contains(string(sent), "jane@example.com") || !strings.Contains(string(sent), "[REDACTED email]") {
		t.Fatalf("upstream got %s", sent)
	}
	e.sink.last(t)
	b := wantAPIError(t, e.post(t, `{"model":"smart","messages":[{"role":"user","content":"key AKIAABCDEFGHIJKLMNOP"}]}`), 400, "invalid_request_error")
	if gjson.Get(b, "error.code").Str != "guardrail_blocked" || strings.Contains(b, "AKIA") {
		t.Fatalf("%s", b)
	}
	if rec := e.sink.last(t); rec.ErrorClass != "guardrail_blocked" {
		t.Errorf("record %+v", rec)
	}
	if n := len(e.up.Requests()); n != 1 {
		t.Errorf("blocked request reached the upstream (%d calls)", n)
	}
}
