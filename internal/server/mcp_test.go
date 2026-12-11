package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/auth"
)

// fakeMCP is a minimal Streamable HTTP MCP server. It answers tools/call
// over SSE (as many servers do) and everything else as JSON, and requires
// the credential the gateway is configured to add.
func fakeMCP(t *testing.T, wantAuth string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != wantAuth {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &m)
		if len(m.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if m.Method != "initialize" && r.Header.Get("Mcp-Session-Id") != "sess-1" {
			http.Error(w, "no session", http.StatusBadRequest)
			return
		}
		reply := func(result string) string {
			return fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, result)
		}
		switch m.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "sess-1")
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, reply(`{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"fake","version":"1"}}`))
		case "tools/list":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, reply(`{"tools":[{"name":"echo","description":"Echo","inputSchema":{"type":"object"}},{"name":"delete_repo","inputSchema":{"type":"object"}}]}`))
		case "tools/call":
			calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{}}\n\n")
			res := fmt.Sprintf(`{"content":[{"type":"text","text":%q}],"isError":false}`, m.Params.Name+":"+string(m.Params.Arguments))
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", reply(res))
		default:
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"nope"}}`, m.ID)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func (e *env) rpc(t *testing.T, path, key, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.gw.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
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

func TestMCPGateway(t *testing.T) {
	up, calls := fakeMCP(t, "Bearer upstream-secret")
	toolsKey, toolsHash, _ := auth.Generate()
	e := setupFull(t, defaultModels, `
reliability: { retry_backoff: 1ms }
mcp_servers:
  github:
    url: `+up.URL+`
    headers: { Authorization: "Bearer upstream-secret" }
`, false, `  - name: echo-only
    key_sha256: `+toolsHash+`
    mcp_tools: [ "github__echo" ]`)

	code, body := e.rpc(t, "/mcp", e.key, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	if code != 200 || gjson.Get(body, "result.protocolVersion").Str != "2025-06-18" {
		t.Fatalf("initialize: %d %s", code, body)
	}
	if code, _ := e.rpc(t, "/mcp", e.key, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); code != 202 {
		t.Fatalf("notification: %d", code)
	}

	// Every tool, renamed server__tool.
	_, body = e.rpc(t, "/mcp", e.key, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	names := gjson.Get(body, "result.tools.#.name").Array()
	if len(names) != 2 || names[0].Str != "github__echo" || gjson.Get(body, "result.tools.0.description").Str != "Echo" {
		t.Fatalf("tools/list: %s", body)
	}

	// A call goes through with the server's credential, over SSE.
	_, body = e.rpc(t, "/mcp", e.key, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"github__echo","arguments":{"x":1}}}`)
	if txt := gjson.Get(body, "result.content.0.text").Str; txt != `echo:{"x":1}` {
		t.Fatalf("tools/call: %s", body)
	}
	rec := e.sink.last(t)
	if rec.Endpoint != "mcp" || rec.RequestedModel != "github__echo" || rec.Provider != "github" || rec.VirtualKey != "svc" || rec.Status != "ok" {
		t.Fatalf("record: %+v", rec)
	}

	// The restricted application sees and may call only its tool.
	_, body = e.rpc(t, "/mcp", toolsKey, `{"jsonrpc":"2.0","id":4,"method":"tools/list"}`)
	if n := gjson.Get(body, "result.tools.#").Int(); n != 1 {
		t.Fatalf("restricted tools/list: %s", body)
	}
	before := calls.Load()
	_, body = e.rpc(t, "/mcp", toolsKey, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"github__delete_repo","arguments":{}}}`)
	if gjson.Get(body, "error.code").Int() != -32602 || calls.Load() != before {
		t.Fatalf("forbidden call: %s", body)
	}
	if rec := e.sink.last(t); rec.ErrorClass != "tool_not_allowed" {
		t.Fatalf("record: %+v", rec)
	}

	// No key, no access; GET is refused.
	if code, _ := e.rpc(t, "/mcp", "", `{"jsonrpc":"2.0","id":6,"method":"tools/list"}`); code != 401 {
		t.Fatalf("anonymous: %d", code)
	}
	resp, _ := http.Get(e.gw.URL + "/mcp")
	resp.Body.Close()
	if resp.StatusCode != 401 && resp.StatusCode != 405 {
		t.Fatalf("GET: %d", resp.StatusCode)
	}

	// Unknown methods get a JSON-RPC error.
	_, body = e.rpc(t, "/mcp", e.key, `{"jsonrpc":"2.0","id":7,"method":"sampling/createMessage"}`)
	if gjson.Get(body, "error.code").Int() != -32601 {
		t.Fatalf("unknown method: %s", body)
	}
}

// MCP servers can be added from the console without a restart.
func TestMCPServerFromSettings(t *testing.T) {
	up, _ := fakeMCP(t, "Bearer tok-123")
	e := setupFull(t, defaultModels, "", true)
	code, body := e.admin(t, http.MethodPost, "/admin/api/settings/test-mcp", `{"url":"`+up.URL+`","headers":{"Authorization":"Bearer tok-123"}}`)
	if code != 200 || !gjson.Get(body, "ok").Bool() || gjson.Get(body, "tools.#").Int() != 2 {
		t.Fatalf("test: %d %s", code, body)
	}
	code, body = e.admin(t, http.MethodPost, "/admin/api/settings/mcp", `{"name":"tracker","url":"`+up.URL+`","headers":{"Authorization":"Bearer tok-123"},"tools":["echo"]}`)
	if code != 201 {
		t.Fatalf("create: %d %s", code, body)
	}
	_, body = e.rpc(t, "/mcp", e.key, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if names := gjson.Get(body, "result.tools.#.name").String(); names != `["tracker__echo"]` {
		t.Fatalf("tools/list after adding: %s", body)
	}
	_, body = e.admin(t, http.MethodGet, "/admin/api/settings/mcp", "")
	if strings.Contains(body, "tok-123") || gjson.Get(body, `data.#(name=="tracker").source`).Str != "db" {
		t.Fatalf("list leaks or misses: %s", body)
	}
	if code, _ := e.admin(t, http.MethodDelete, "/admin/api/settings/mcp/tracker", ""); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	_, body = e.rpc(t, "/mcp", e.key, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if n := gjson.Get(body, "result.tools.#").Int(); n != 0 {
		t.Fatalf("after delete: %s", body)
	}
}
