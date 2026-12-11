package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

// With payload logging on, request and response bodies reach Postgres and
// come back from the admin API; redacted text is what gets stored; a
// blocked request's text is not stored; keys outside the scope are skipped.
func TestPayloadLogging(t *testing.T) {
	e := setupFull(t, defaultModels, `
reliability: { retry_backoff: 1ms }
database: { url: "postgres://unused" }
payloads: { enabled: true, max_bytes: 4096, keys: [ "svc" ] }
guardrails:
  - { name: pii, action: redact, detectors: [email] }
  - { name: secrets, action: block, detectors: [aws_access_key] }
`, true)
	e.up.Script("model-a", fu.Step{Body: fu.Completion("the stored answer")}, fu.Step{Events: fu.Stream("streamed", " words")})

	resp := e.post(t, `{"model":"smart","messages":[{"role":"user","content":"hello, write to jane@example.com"}]}`)
	readBody(t, resp)
	plain := resp.Header.Get("X-Request-Id")
	resp = e.post(t, `{"model":"smart","stream":true,"messages":[{"role":"user","content":"stream please"}]}`)
	events(t, resp)
	streamed := resp.Header.Get("X-Request-Id")
	resp = e.post(t, `{"model":"smart","messages":[{"role":"user","content":"AKIAABCDEFGHIJKLMNOP"}]}`)
	readBody(t, resp)
	blocked := resp.Header.Get("X-Request-Id")
	e.waitWritten(t, 3)

	code, body := e.get(t, "/admin/api/requests/"+plain+"/payload", adminToken)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	req := gjson.Get(body, "request").String()
	if !strings.Contains(req, "[REDACTED email]") || strings.Contains(req, "jane@example.com") {
		t.Errorf("stored request = %s", req)
	}
	if !strings.Contains(gjson.Get(body, "response").String(), "the stored answer") {
		t.Errorf("stored response = %s", body)
	}

	code, body = e.get(t, "/admin/api/requests/"+streamed+"/payload", adminToken)
	if code != 200 || !strings.Contains(gjson.Get(body, "response").String(), "data: ") || !strings.Contains(gjson.Get(body, "response").String(), "streamed") {
		t.Fatalf("stream payload: %d %s", code, body)
	}

	code, body = e.get(t, "/admin/api/requests/"+blocked+"/payload", adminToken)
	if code != 200 || gjson.Get(body, "request").Exists() && gjson.Get(body, "request").Type != gjson.Null {
		t.Fatalf("blocked request text must not be stored: %d %s", code, body)
	}

	// The admin API needs the admin token.
	if code, _ := e.get(t, "/admin/api/requests/"+plain+"/payload", "wrong"); code != http.StatusUnauthorized {
		t.Errorf("no auth: %d", code)
	}
}

func TestPayloadTruncation(t *testing.T) {
	e := setupFull(t, defaultModels, `
reliability: { retry_backoff: 1ms }
database: { url: "postgres://unused" }
payloads: { enabled: true, max_bytes: 64 }
`, true)
	e.up.Script("model-a", fu.Step{Body: fu.Completion(strings.Repeat("long answer ", 20))})
	resp := e.post(t, `{"model":"smart","messages":[{"role":"user","content":"`+strings.Repeat("x", 200)+`"}]}`)
	full := readBody(t, resp)
	e.waitWritten(t, 1)
	_, body := e.get(t, "/admin/api/requests/"+resp.Header.Get("X-Request-Id")+"/payload", adminToken)
	if !gjson.Get(body, "request_truncated").Bool() || !gjson.Get(body, "response_truncated").Bool() ||
		len(gjson.Get(body, "request").String()) != 64 || len(gjson.Get(body, "response").String()) != 64 {
		t.Fatalf("%s", body)
	}
	if !strings.Contains(full, strings.Repeat("long answer ", 20)) {
		t.Error("the client must still get the whole response")
	}
}

func TestPayloadLoggingOff(t *testing.T) {
	e := setupFull(t, defaultModels, "", true)
	e.up.Script("model-a", fu.Step{Body: fu.Completion("x")})
	resp := e.post(t, chatBody)
	readBody(t, resp)
	e.waitWritten(t, 1)
	code, body := e.get(t, "/admin/api/requests/"+resp.Header.Get("X-Request-Id")+"/payload", adminToken)
	if code != 404 || gjson.Get(body, "error.code").String() != "payload_logging_off" {
		t.Fatalf("%d %s", code, body)
	}
}
