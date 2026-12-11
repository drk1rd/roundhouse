package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/reqctx"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// Sep joins a server's name and a tool's name in the tool names the gateway
// shows: "github__create_issue".
const Sep = "__"

// Protocol versions the gateway can speak to applications, newest last.
var serverProtocols = []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"}

// JSON-RPC error codes.
const (
	codeParse          = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternal       = -32603
)

// Gateway serves the MCP endpoint. Its set of servers can be replaced at
// any time (from the console); calls in flight finish on the old set.
type Gateway struct {
	Sink    usage.Sink
	Log     *slog.Logger
	Version string
	// Payloads reports whether tool arguments and results are stored for an
	// application, and the size cap. nil: never.
	Payloads func(key string) (bool, int)
	// CallTimeout bounds one tools/call. Default 5 minutes.
	CallTimeout time.Duration

	servers atomic.Pointer[map[string]*Upstream]
	mu      sync.Mutex
}

// Replace installs a new set of servers. A server whose name and settings
// did not change keeps its session and tool list.
func (g *Gateway) Replace(next map[string]*Upstream) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if prev := g.servers.Load(); prev != nil {
		for name, u := range next {
			if old, ok := (*prev)[name]; ok && same(old, u) {
				next[name] = old
			}
		}
	}
	g.servers.Store(&next)
}

func same(a, b *Upstream) bool {
	if a.URL != b.URL || len(a.Headers) != len(b.Headers) || strings.Join(a.Allowed, "\x00") != strings.Join(b.Allowed, "\x00") {
		return false
	}
	for k, v := range a.Headers {
		if b.Headers[k].Reveal() != v.Reveal() {
			return false
		}
	}
	return true
}

// Servers returns the current servers, sorted by name.
func (g *Gateway) Servers() []*Upstream {
	p := g.servers.Load()
	if p == nil {
		return nil
	}
	out := make([]*Upstream, 0, len(*p))
	for _, u := range *p {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (g *Gateway) server(name string) *Upstream {
	if p := g.servers.Load(); p != nil {
		return (*p)[name]
	}
	return nil
}

// Empty reports whether no MCP server is configured.
func (g *Gateway) Empty() bool {
	p := g.servers.Load()
	return p == nil || len(*p) == 0
}

type inMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// ServeHTTP handles the Streamable HTTP transport. The caller has already
// authenticated the application (reqctx carries its key). The gateway is
// stateless: it issues no session id and offers no server-sent stream, so
// GET is refused as the transport allows.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
	case http.MethodDelete:
		w.WriteHeader(http.StatusOK) // no session to end
		return
	default:
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "Roundhouse's MCP endpoint takes JSON-RPC over POST.", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
	if err != nil {
		writeRPC(w, nil, nil, &RPCError{Code: codeParse, Message: "could not read the request body"})
		return
	}
	var m inMsg
	if err := json.Unmarshal(body, &m); err != nil || m.JSONRPC != "2.0" || m.Method == "" {
		writeRPC(w, nil, nil, &RPCError{Code: codeInvalidRequest, Message: "expected one JSON-RPC 2.0 request"})
		return
	}
	if len(m.ID) == 0 { // a notification
		w.WriteHeader(http.StatusAccepted)
		return
	}
	key := reqctx.From(r.Context()).Key
	switch m.Method {
	case "initialize":
		writeRPC(w, m.ID, g.initialize(m.Params), nil)
	case "ping":
		writeRPC(w, m.ID, map[string]any{}, nil)
	case "tools/list":
		writeRPC(w, m.ID, g.listTools(r.Context(), key), nil)
	case "tools/call":
		res, rerr := g.callTool(r, key, m.Params)
		writeRPC(w, m.ID, res, rerr)
	case "resources/list", "resources/templates/list", "prompts/list":
		// Not proxied (yet): an empty list keeps clients that ask happy.
		field := map[string]string{"resources/list": "resources", "resources/templates/list": "resourceTemplates", "prompts/list": "prompts"}[m.Method]
		writeRPC(w, m.ID, map[string]any{field: []any{}}, nil)
	default:
		writeRPC(w, m.ID, nil, &RPCError{Code: codeMethodNotFound, Message: "method not supported by the Roundhouse MCP gateway: " + m.Method})
	}
}

func (g *Gateway) initialize(params json.RawMessage) map[string]any {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	version := serverProtocols[len(serverProtocols)-1]
	for _, v := range serverProtocols {
		if v == p.ProtocolVersion {
			version = v
		}
	}
	return map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
		"serverInfo":      map[string]any{"name": "roundhouse", "version": g.Version},
		"instructions":    "Tools from several MCP servers, named server" + Sep + "tool.",
	}
}

// listTools gathers every server's tools, renamed server__tool, and keeps
// the ones the application may use. A server that fails is left out.
func (g *Gateway) listTools(ctx context.Context, key *auth.Key) map[string]any {
	servers := g.Servers()
	lists := make([][]json.RawMessage, len(servers))
	var wg sync.WaitGroup
	for i, u := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			tools, err := u.Tools(cctx, false)
			if err != nil {
				g.Log.Warn("mcp server did not list its tools", "server", u.Name, "err", err)
				return
			}
			for _, t := range tools {
				full := u.Name + Sep + t.Name
				if key != nil && !key.AllowsTool(full) {
					continue
				}
				lists[i] = append(lists[i], rename(t.Raw, full))
			}
		}()
	}
	wg.Wait()
	out := []json.RawMessage{}
	for _, l := range lists {
		out = append(out, l...)
	}
	return map[string]any{"tools": out}
}

func rename(raw json.RawMessage, name string) json.RawMessage {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return raw
	}
	n, _ := json.Marshal(name)
	obj["name"] = n
	b, _ := json.Marshal(obj)
	return b
}

func (g *Gateway) callTool(r *http.Request, key *auth.Key, params json.RawMessage) (json.RawMessage, *RPCError) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.Name == "" {
		return nil, &RPCError{Code: codeInvalidParams, Message: "tools/call needs a tool name"}
	}
	start := time.Now()
	info := reqctx.From(r.Context())
	server, tool, ok := strings.Cut(p.Name, Sep)
	rec := &usage.Record{
		ID: info.ID, TraceID: info.TraceID, CreatedAt: start, Tags: info.Tags,
		RequestedModel: p.Name, Route: "mcp", Endpoint: "mcp", Provider: server, UpstreamModel: tool,
		ClientIP: clientIP(r), UserAgent: r.UserAgent(),
	}
	if key != nil {
		rec.VirtualKey = key.Name
	}
	var payloadMax int
	if g.Payloads != nil && key != nil {
		if on, max := g.Payloads(key.Name); on {
			payloadMax = max
			rec.Payload = &usage.Payload{}
			rec.Payload.Request, rec.Payload.RequestTruncated = capBytes(params, max)
		}
	}
	finish := func(res json.RawMessage, rerr *RPCError, class string) (json.RawMessage, *RPCError) {
		rec.Latency = time.Since(start)
		att := usage.Attempt{Provider: server, Model: tool, LatencyMS: rec.Latency.Milliseconds()}
		switch {
		case rerr != nil:
			rec.Status, rec.HTTPStatus, rec.ErrorClass, rec.ErrorMessage = usage.StatusError, http.StatusBadGateway, class, rerr.Message
			att.Class = class
		case isToolError(res):
			// The tool ran and reported a failure: the call itself worked.
			rec.Status, rec.HTTPStatus, rec.ErrorClass = usage.StatusOK, http.StatusOK, "tool_error"
			att.Status = http.StatusOK
		default:
			rec.Status, rec.HTTPStatus = usage.StatusOK, http.StatusOK
			att.Status = http.StatusOK
		}
		if server != "" && class != "tool_not_allowed" && class != "unknown_tool" {
			rec.Attempts = []usage.Attempt{att}
			rec.Calls = 1
		}
		if rec.Payload != nil {
			out := res
			if rerr != nil {
				out, _ = json.Marshal(map[string]any{"error": rerr})
			}
			rec.Payload.Response, rec.Payload.ResponseTruncated = capBytes(out, payloadMax)
		}
		if g.Sink != nil {
			g.Sink.Record(rec)
		}
		return res, rerr
	}
	if !ok || tool == "" {
		return finish(nil, &RPCError{Code: codeInvalidParams, Message: "unknown tool " + p.Name + " (tools are named server" + Sep + "tool)"}, "unknown_tool")
	}
	if key != nil && !key.AllowsTool(p.Name) {
		return finish(nil, &RPCError{Code: codeInvalidParams, Message: "this application may not use the tool " + p.Name}, "tool_not_allowed")
	}
	u := g.server(server)
	if u == nil || !allowed(u.Allowed, tool) {
		return finish(nil, &RPCError{Code: codeInvalidParams, Message: "unknown tool " + p.Name}, "unknown_tool")
	}
	timeout := g.CallTimeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	res, err := u.CallTool(ctx, tool, p.Arguments)
	if err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) {
			return finish(nil, rpcErr, "tool_rpc_error")
		}
		if r.Context().Err() != nil {
			rec.Status = usage.StatusCancelled
		}
		return finish(nil, &RPCError{Code: codeInternal, Message: "the MCP server " + server + " failed: " + err.Error()}, "upstream_error")
	}
	return finish(res, nil, "")
}

func isToolError(res json.RawMessage) bool {
	var r struct {
		IsError bool `json:"isError"`
	}
	return json.Unmarshal(res, &r) == nil && r.IsError
}

func writeRPC(w http.ResponseWriter, id json.RawMessage, result any, rerr *RPCError) {
	out := map[string]any{"jsonrpc": "2.0"}
	if len(id) > 0 {
		out["id"] = id
	} else {
		out["id"] = nil
	}
	if rerr != nil {
		out["error"] = rerr
	} else {
		out["result"] = result
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func allowed(globs []string, name string) bool {
	if len(globs) == 0 {
		return true
	}
	for _, g := range globs {
		if auth.Match(g, name) {
			return true
		}
	}
	return false
}

func capBytes(b []byte, max int) ([]byte, bool) {
	if max > 0 && len(b) > max {
		return append([]byte(nil), b[:max]...), true
	}
	return append([]byte(nil), b...), false
}

func clientIP(r *http.Request) string {
	host := r.RemoteAddr
	if i := strings.LastIndexByte(host, ':'); i > 0 {
		host = host[:i]
	}
	return strings.Trim(host, "[]")
}
