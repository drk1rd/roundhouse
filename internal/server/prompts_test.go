package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

func TestPromptTemplates(t *testing.T) {
	e := setupFull(t, defaultModels, "", true)
	e.up.Script("model-a", fu.Step{Body: fu.Completion("ok")})
	must := func(method, path, body string, want int) string {
		t.Helper()
		code, b := e.admin(t, method, path, body)
		if code != want {
			t.Fatalf("%s %s: %d %s", method, path, code, b)
		}
		return b
	}
	b := must(http.MethodPost, "/admin/api/prompts", `{"name":"support-reply","description":"Replies to tickets","template":{
		"model":"smart","params":{"temperature":0.2},
		"messages":[{"role":"system","content":"You help customers of {{company}}."},{"role":"user","content":"Customer: {{name}}"}]}}`, 201)
	if vars := gjson.Get(b, "variables").String(); vars != `["company","name"]` {
		t.Fatalf("variables %s", vars)
	}

	send := func(body string) (int, string) {
		resp := e.post(t, body)
		return resp.StatusCode, readBody(t, resp)
	}
	code, out := send(`{"prompt":{"id":"support-reply","variables":{"company":"Northwind","name":"Ana"}},"messages":[{"role":"user","content":"My order is late."}]}`)
	if code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	sent := e.up.Requests()[len(e.up.Requests())-1].Body
	if got := gjson.GetBytes(sent, "messages.#.content").String(); got != `["You help customers of Northwind.","Customer: Ana","My order is late."]` {
		t.Fatalf("upstream messages %s", got)
	}
	if gjson.GetBytes(sent, "temperature").Float() != 0.2 || gjson.GetBytes(sent, "prompt").Exists() {
		t.Fatalf("upstream body %s", sent)
	}
	rec := e.sink.last(t)
	if rec.Tags["prompt"] != "support-reply" || rec.Tags["prompt_version"] != "1" || rec.RequestedModel != "smart" {
		t.Fatalf("record %+v", rec)
	}

	// A missing variable is the client's error.
	code, out = send(`{"prompt":{"id":"support-reply","variables":{"company":"N"}}}`)
	if code != 400 || !strings.Contains(out, "name") {
		t.Fatalf("missing var: %d %s", code, out)
	}

	// Version 2 as a 100% canary takes all traffic; version 1 stays live.
	must(http.MethodPost, "/admin/api/prompts/support-reply/versions", `{"note":"shorter","template":{"model":"smart","messages":[{"role":"system","content":"Be brief, {{company}}."}]}}`, 200)
	b = must(http.MethodPut, "/admin/api/prompts/support-reply/release", `{"live_version":1,"canary_version":2,"canary_percent":100}`, 200)
	if gjson.Get(b, "canary_version").Int() != 2 || gjson.Get(b, "versions.#").Int() != 2 {
		t.Fatalf("release %s", b)
	}
	if code, out := send(`{"prompt":{"id":"support-reply","variables":{"company":"N"}},"messages":[{"role":"user","content":"hi"}]}`); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	if rec := e.sink.last(t); rec.Tags["prompt_version"] != "2" {
		t.Fatalf("canary not used: %v", rec.Tags)
	}
	// Asking for a version pins it.
	send(`{"prompt":{"id":"support-reply","version":1,"variables":{"company":"N","name":"B"}}}`)
	if rec := e.sink.last(t); rec.Tags["prompt_version"] != "1" {
		t.Fatalf("pinned version: %v", rec.Tags)
	}
	if code, _ := send(`{"prompt":{"id":"nope"}}`); code != 400 {
		t.Fatalf("unknown prompt: %d", code)
	}
}
