package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

func (e *env) call(t *testing.T, path, key, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.gw.URL+path, strings.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, readBody(t, resp)
}

// The three ways to connect: shared URL with a key, private URL with the
// application's key, and private URL alone.
func TestPrivateEndpoints(t *testing.T) {
	e := setupFull(t, defaultModels, "", true)
	e.up.Script("model-a", fu.Step{Body: fu.Completion("ok")})

	code, out := e.admin(t, "POST", "/admin/api/keys", `{"name":"tenant-a","tags":{"team":"a"}}`)
	if code != 201 {
		t.Fatalf("%d %s", code, out)
	}
	keyA := gjson.Get(out, "key").String()
	_, out = e.admin(t, "POST", "/admin/api/keys", `{"name":"tenant-b"}`)
	keyB := gjson.Get(out, "key").String()

	// 1. Shared URL with the key.
	if code, out := e.call(t, "/v1/chat/completions", keyA, chatBody); code != 200 {
		t.Fatalf("shared: %d %s", code, out)
	}

	// 2. Private URL plus key.
	code, out = e.admin(t, "POST", "/admin/api/keys/tenant-a/endpoint", `{"mode":"url_and_key"}`)
	path := gjson.Get(out, "endpoint_path").String()
	if code != 200 || !strings.HasPrefix(path, "/e/rhe_") || gjson.Get(out, "endpoint_mode").String() != "url_and_key" {
		t.Fatalf("make url: %d %s", code, out)
	}
	if code, out := e.call(t, path+"/chat/completions", keyA, chatBody); code != 200 {
		t.Fatalf("url+key: %d %s", code, out)
	}
	if code, out := e.call(t, path+"/chat/completions", "", chatBody); code != 401 || !strings.Contains(out, "needs its application") {
		t.Fatalf("url without key: %d %s", code, out)
	}
	if code, out := e.call(t, path+"/chat/completions", keyB, chatBody); code != 401 || !strings.Contains(out, "different application") {
		t.Fatalf("url with another app's key: %d %s", code, out)
	}

	// 3. Private URL alone (same URL, mode switched).
	code, out = e.admin(t, "POST", "/admin/api/keys/tenant-a/endpoint", `{"mode":"url_only"}`)
	if code != 200 || gjson.Get(out, "endpoint_token").Exists() {
		t.Fatalf("switch mode must keep the URL: %d %s", code, out)
	}
	if code, out := e.call(t, path+"/chat/completions", "", chatBody); code != 200 {
		t.Fatalf("url only: %d %s", code, out)
	}
	// Anthropic clients use the same URL as their base.
	if code, _ := e.call(t, strings.TrimSuffix(path, "/v1")+"/v1/messages", "", `{"model":"smart","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`); code != 200 {
		t.Fatalf("messages via url: %d", code)
	}
	// Only model endpoints are reachable through it.
	if code, out := e.call(t, path+"/../admin/api/keys", "", ""); code == 200 {
		t.Fatalf("admin through endpoint: %d %s", code, out)
	}
	if code, out := e.call(t, path+"/admin/api/keys", "", ""); code != 404 || strings.Contains(out, "rhe_") {
		t.Fatalf("unknown path: %d %s", code, out)
	}

	// Usage is attributed to the application.
	e.waitWritten(t, 4)
	_, out = e.get(t, "/admin/api/usage?group_by=key", adminToken)
	if n := gjson.Get(out, `data.#(group.key=="tenant-a").requests`).Int(); n != 4 {
		t.Fatalf("tenant-a requests = %d: %s", n, out)
	}

	// Regenerating replaces the URL; turning it off removes it.
	_, out = e.admin(t, "POST", "/admin/api/keys/tenant-a/endpoint", `{"mode":"url_only","regenerate":true}`)
	newPath := gjson.Get(out, "endpoint_path").String()
	if newPath == "" || newPath == path {
		t.Fatalf("regenerate: %s", out)
	}
	if code, _ := e.call(t, path+"/chat/completions", "", chatBody); code != 401 {
		t.Fatalf("old url still works: %d", code)
	}
	if code, _ := e.call(t, newPath+"/chat/completions", "", chatBody); code != 200 {
		t.Fatalf("new url: %d", code)
	}
	e.admin(t, "POST", "/admin/api/keys/tenant-a/endpoint", `{"mode":"off"}`)
	if code, _ := e.call(t, newPath+"/chat/completions", "", chatBody); code != 401 {
		t.Fatalf("url after off: %d", code)
	}
	// Revoking the application stops everything.
	e.admin(t, "POST", "/admin/api/keys/tenant-b/endpoint", `{"mode":"url_only"}`)
	_, out = e.admin(t, "GET", "/admin/api/keys/tenant-b", "")
	if gjson.Get(out, "endpoint_hint").String() == "" || strings.Contains(out, "endpoint_token") {
		t.Fatalf("listing must show only a hint: %s", out)
	}
	if code, _ := e.admin(t, "POST", "/admin/api/keys/tenant-b/endpoint", `{"mode":"bogus"}`); code != 400 {
		t.Fatalf("bad mode: %d", code)
	}
}
