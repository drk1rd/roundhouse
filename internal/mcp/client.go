// Package mcp is Roundhouse's MCP (Model Context Protocol) gateway. It
// speaks the Streamable HTTP transport to applications on one endpoint, and
// to any number of upstream MCP servers behind it: tools from every server
// are listed together, each application sees only the tools it is allowed,
// credentials for the upstream servers are added by the gateway, and every
// tool call is recorded like a model request.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/drk1rd/roundhouse/internal/secret"
)

// ClientProtocol is the protocol version Roundhouse asks upstream servers
// for. Servers answer with the version they will use.
const ClientProtocol = "2025-06-18"

// Tool is a tool as an MCP server describes it. Fields other than the name
// are passed through untouched.
type Tool struct {
	Name string
	Raw  json.RawMessage // the whole tool object
}

// RPCError is a JSON-RPC error object.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("mcp error %d: %s", e.Code, e.Message) }

// Upstream is one MCP server behind the gateway.
type Upstream struct {
	Name    string
	URL     string
	Headers map[string]secret.Secret // added to every call, e.g. Authorization
	Allowed []string                 // tool globs this server may expose; empty = all
	HTTP    *http.Client

	id atomic.Int64

	mu       sync.Mutex
	session  string
	protocol string
	ready    bool
	tools    []Tool
	toolsAt  time.Time
	lastErr  string
}

// ToolTTL is how long a server's tool list is reused before asking again.
const ToolTTL = time.Minute

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      *int64 `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

var errSessionExpired = errors.New("mcp: session expired")

// call sends one JSON-RPC request and waits for its response. Notifications
// (no id) return nil.
func (u *Upstream) call(ctx context.Context, method string, params any, notify bool) (json.RawMessage, error) {
	req := rpcRequest{JSONRPC: "2.0", Method: method, Params: params}
	var id int64
	if !notify {
		id = u.id.Add(1)
		req.ID = &id
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, u.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range u.Headers {
		hreq.Header.Set(k, v.Reveal())
	}
	u.mu.Lock()
	session, protocol := u.session, u.protocol
	u.mu.Unlock()
	if session != "" {
		hreq.Header.Set("Mcp-Session-Id", session)
	}
	if protocol != "" && method != "initialize" {
		hreq.Header.Set("MCP-Protocol-Version", protocol)
	}
	resp, err := u.HTTP.Do(hreq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if s := resp.Header.Get("Mcp-Session-Id"); s != "" && method == "initialize" {
		u.mu.Lock()
		u.session = s
		u.mu.Unlock()
	}
	if resp.StatusCode == http.StatusNotFound && session != "" {
		return nil, errSessionExpired
	}
	if notify {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		if resp.StatusCode/100 != 2 {
			return nil, fmt.Errorf("mcp: %s answered HTTP %d", method, resp.StatusCode)
		}
		return nil, nil
	}
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("mcp: %s answered HTTP %d: %s", method, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	msg, err := readResponse(resp, id)
	if err != nil {
		return nil, err
	}
	if msg.Error != nil {
		return nil, msg.Error
	}
	return msg.Result, nil
}

// readResponse finds the response to id in a JSON body or an SSE stream.
func readResponse(resp *http.Response, id int64) (*rpcResponse, error) {
	const maxBody = 32 << 20
	want := fmt.Sprint(id)
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		sc := bufio.NewScanner(io.LimitReader(resp.Body, maxBody))
		sc.Buffer(make([]byte, 64<<10), maxBody)
		var data strings.Builder
		flush := func() (*rpcResponse, bool) {
			defer data.Reset()
			if data.Len() == 0 {
				return nil, false
			}
			var m rpcResponse
			if json.Unmarshal([]byte(data.String()), &m) != nil {
				return nil, false
			}
			if string(m.ID) == want && m.Method == "" {
				return &m, true
			}
			return nil, false // a notification or a request from the server
		}
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if m, ok := flush(); ok {
					return m, nil
				}
			case strings.HasPrefix(line, "data:"):
				if data.Len() > 0 {
					data.WriteByte('\n')
				}
				data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			}
		}
		if m, ok := flush(); ok {
			return m, nil
		}
		if err := sc.Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("mcp: the event stream ended without a response")
	}
	var m rpcResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&m); err != nil {
		return nil, fmt.Errorf("mcp: bad response: %w", err)
	}
	if string(m.ID) != want {
		return nil, errors.New("mcp: response id does not match the request")
	}
	return &m, nil
}

// init runs the initialize handshake once per session.
func (u *Upstream) init(ctx context.Context) error {
	u.mu.Lock()
	ready := u.ready
	u.mu.Unlock()
	if ready {
		return nil
	}
	res, err := u.call(ctx, "initialize", map[string]any{
		"protocolVersion": ClientProtocol,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "roundhouse", "version": "1"},
	}, false)
	if err != nil {
		return err
	}
	var ir struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(res, &ir)
	u.mu.Lock()
	u.protocol = ir.ProtocolVersion
	if u.protocol == "" {
		u.protocol = ClientProtocol
	}
	u.mu.Unlock()
	if _, err := u.call(ctx, "notifications/initialized", nil, true); err != nil {
		return err
	}
	u.mu.Lock()
	u.ready = true
	u.mu.Unlock()
	return nil
}

func (u *Upstream) reset() {
	u.mu.Lock()
	u.ready, u.session = false, ""
	u.mu.Unlock()
}

// do runs a method, starting (or restarting an expired) session first.
func (u *Upstream) do(ctx context.Context, method string, params any) (json.RawMessage, error) {
	for try := 0; ; try++ {
		if err := u.init(ctx); err != nil {
			u.setErr(err)
			return nil, err
		}
		res, err := u.call(ctx, method, params, false)
		if errors.Is(err, errSessionExpired) && try == 0 {
			u.reset()
			continue
		}
		var rpcErr *RPCError
		if err != nil && !errors.As(err, &rpcErr) {
			u.setErr(err)
		}
		return res, err
	}
}

func (u *Upstream) setErr(err error) {
	u.mu.Lock()
	u.lastErr = err.Error()
	u.mu.Unlock()
}

// Tools lists the server's tools (cached for ToolTTL), filtered by Allowed.
func (u *Upstream) Tools(ctx context.Context, refresh bool) ([]Tool, error) {
	u.mu.Lock()
	if !refresh && u.tools != nil && time.Since(u.toolsAt) < ToolTTL {
		t := u.tools
		u.mu.Unlock()
		return t, nil
	}
	u.mu.Unlock()
	var all []Tool
	cursor := ""
	for page := 0; page < 50; page++ {
		var params any
		if cursor != "" {
			params = map[string]string{"cursor": cursor}
		}
		res, err := u.do(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var lr struct {
			Tools      []json.RawMessage `json:"tools"`
			NextCursor string            `json:"nextCursor"`
		}
		if err := json.Unmarshal(res, &lr); err != nil {
			return nil, fmt.Errorf("mcp: bad tools/list result: %w", err)
		}
		for _, raw := range lr.Tools {
			var n struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(raw, &n) == nil && n.Name != "" && allowed(u.Allowed, n.Name) {
				all = append(all, Tool{Name: n.Name, Raw: raw})
			}
		}
		if lr.NextCursor == "" {
			break
		}
		cursor = lr.NextCursor
	}
	u.mu.Lock()
	u.tools, u.toolsAt, u.lastErr = all, time.Now(), ""
	u.mu.Unlock()
	return all, nil
}

// CallTool runs tools/call and returns the result object as the server sent it.
func (u *Upstream) CallTool(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	params := map[string]any{"name": name}
	if len(args) > 0 {
		params["arguments"] = args
	}
	return u.do(ctx, "tools/call", params)
}

// Status is a snapshot for the console.
type Status struct {
	Name      string   `json:"name"`
	URL       string   `json:"url"`
	Tools     []string `json:"tools"`
	Connected bool     `json:"connected"`
	LastError string   `json:"last_error,omitempty"`
	Protocol  string   `json:"protocol,omitempty"`
}

// Status reports what is known without calling the server.
func (u *Upstream) Status() Status {
	u.mu.Lock()
	defer u.mu.Unlock()
	s := Status{Name: u.Name, URL: u.URL, Connected: u.ready, LastError: u.lastErr, Protocol: u.protocol, Tools: []string{}}
	for _, t := range u.tools {
		s.Tools = append(s.Tools, t.Name)
	}
	return s
}
