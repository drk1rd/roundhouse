package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/usage"
	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

const m5Models = `
models:
  claude-chat:
    targets: [ { provider: claude, model: claude-sonnet } ]
  claude-then-backup:
    targets:
      - { provider: claude, model: claude-sonnet }
      - { provider: backup, model: model-b }
  gpt-via-messages:
    targets: [ { provider: backup, model: model-b } ]
  embed:
    targets:
      - { provider: claude, model: claude-sonnet }
      - { provider: primary, model: embed-model }
  resp:
    targets:
      - { provider: claude, model: claude-sonnet }
      - { provider: primary, model: resp-model }
  azure-chat:
    targets: [ { provider: azure, model: my-deployment } ]
`

func (e *env) postPath(t *testing.T, path, body string, hdr ...string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.gw.URL+path, strings.NewReader(body))
	req.Header.Set("X-Api-Key", e.key) // Anthropic-style auth works everywhere
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// sseEvents returns (event name, data) pairs.
func sseEvents(t *testing.T, r *http.Response) [][2]string {
	t.Helper()
	var out [][2]string
	name := ""
	for _, line := range strings.Split(readBody(t, r), "\n") {
		switch {
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			out = append(out, [2]string{name, strings.TrimPrefix(line, "data: ")})
			name = ""
		}
	}
	return out
}

func TestChatToAnthropicProvider(t *testing.T) {
	e := setupWith(t, m5Models, "")
	e.up.Script("claude-sonnet", fu.Step{Body: fu.AnthropicMessage("bonjour", 30, 4)})
	resp := e.post(t, `{"model":"claude-chat","messages":[{"role":"system","content":"Be nice."},{"role":"user","content":"hi"}]}`)
	b := readBody(t, resp)
	if resp.StatusCode != 200 || gjson.Get(b, "choices.0.message.content").Str != "bonjour" ||
		gjson.Get(b, "object").Str != "chat.completion" || gjson.Get(b, "usage.total_tokens").Int() != 34 {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	req := e.up.Requests()[0]
	if req.Path != "/v1/messages" || req.Header.Get("Anthropic-Version") != "2023-06-01" || req.Auth != "ka" ||
		gjson.GetBytes(req.Body, "system").Str != "Be nice." || gjson.GetBytes(req.Body, "max_tokens").Int() != 1234 {
		t.Fatalf("upstream got %s %v %s", req.Path, req.Header, req.Body)
	}
	if req.Header.Get("Authorization") != "" {
		t.Error("Anthropic upstream must not get an Authorization header")
	}
	if rec := e.sink.last(t); rec.PromptTokens != 30 || rec.CompletionTokens != 4 || rec.Endpoint != "chat" {
		t.Errorf("record = %+v", rec)
	}
}

func TestChatStreamFromAnthropicProvider(t *testing.T) {
	e := setupWith(t, m5Models, "")
	e.up.Script("claude-sonnet", fu.Step{Events: fu.AnthropicStream("Hel", "lo"), Named: true})
	ev := events(t, e.post(t, `{"model":"claude-chat","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	var text strings.Builder
	for _, d := range ev {
		text.WriteString(gjson.Get(d, "choices.0.delta.content").Str)
		if strings.Contains(d, `"usage"`) {
			t.Errorf("usage leaked to a client that didn't ask: %s", d)
		}
	}
	if text.String() != "Hello" || ev[len(ev)-1] != "[DONE]" {
		t.Fatalf("text=%q events=%q", text.String(), ev)
	}
	if rec := e.sink.last(t); rec.Status != usage.StatusOK || rec.PromptTokens != 12 || rec.CompletionTokens != 2 {
		t.Errorf("record = %+v", rec)
	}
}

func TestMessagesNativePassthrough(t *testing.T) {
	e := setupWith(t, m5Models, "")
	e.up.Script("claude-sonnet", fu.Step{Body: fu.AnthropicMessage("native", 100, 7)})
	in := `{"model":"claude-chat","max_tokens":50,"system":[{"type":"text","text":"S","cache_control":{"type":"ephemeral"}}],"thinking":{"type":"enabled","budget_tokens":1024},"messages":[{"role":"user","content":"hi"}]}`
	resp := e.postPath(t, "/v1/messages", in, "Anthropic-Beta", "interleaved-thinking-2025-05-14")
	b := readBody(t, resp)
	if resp.StatusCode != 200 || gjson.Get(b, "content.0.text").Str != "native" {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	req := e.up.Requests()[0]
	// Untouched apart from the model: cache_control and thinking survive.
	if gjson.GetBytes(req.Body, "system.0.cache_control.type").Str != "ephemeral" || !gjson.GetBytes(req.Body, "thinking").Exists() ||
		gjson.GetBytes(req.Body, "model").Str != "claude-sonnet" || req.Header.Get("Anthropic-Beta") != "interleaved-thinking-2025-05-14" {
		t.Fatalf("upstream got %s / beta %q", req.Body, req.Header.Get("Anthropic-Beta"))
	}
	if rec := e.sink.last(t); rec.Endpoint != "messages" || rec.PromptTokens != 100 || rec.CompletionTokens != 7 {
		t.Errorf("record = %+v", rec)
	}
}

func TestMessagesNativeStream(t *testing.T) {
	e := setupWith(t, m5Models, "")
	e.up.Script("claude-sonnet", fu.Step{Events: fu.AnthropicStream("a", "b", "c"), Named: true})
	evs := sseEvents(t, e.postPath(t, "/v1/messages", `{"model":"claude-chat","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if len(evs) != 9 || evs[0][0] != "message_start" || evs[len(evs)-1][0] != "message_stop" {
		t.Fatalf("events = %v", evs)
	}
	if rec := e.sink.last(t); rec.Status != usage.StatusOK || rec.PromptTokens != 12 || rec.CompletionTokens != 3 {
		t.Errorf("record = %+v", rec)
	}
}

// /v1/messages served by an OpenAI-format upstream: translated both ways.
func TestMessagesToOpenAIUpstream(t *testing.T) {
	e := setupWith(t, m5Models, "")
	e.up.Script("model-b", fu.Step{Body: fu.Completion("from gpt"), Events: fu.Stream("from", " gpt")})
	resp := e.postPath(t, "/v1/messages", `{"model":"gpt-via-messages","max_tokens":20,"messages":[{"role":"user","content":"hi"}]}`)
	b := readBody(t, resp)
	if resp.StatusCode != 200 || gjson.Get(b, "type").Str != "message" || gjson.Get(b, "content.0.text").Str != "from gpt" ||
		gjson.Get(b, "usage.input_tokens").Int() != 10 {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if got := e.up.Requests()[0]; got.Path != "/chat/completions" || gjson.GetBytes(got.Body, "messages.0.content").Str != "hi" {
		t.Fatalf("upstream got %s %s", got.Path, got.Body)
	}
	e.sink.last(t)

	evs := sseEvents(t, e.postPath(t, "/v1/messages", `{"model":"gpt-via-messages","max_tokens":20,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	var text strings.Builder
	var names []string
	for _, ev := range evs {
		names = append(names, ev[0])
		text.WriteString(gjson.Get(ev[1], "delta.text").Str)
	}
	if text.String() != "from gpt" || names[0] != "message_start" || names[len(names)-1] != "message_stop" {
		t.Fatalf("text=%q names=%v", text.String(), names)
	}
	if rec := e.sink.last(t); rec.Status != usage.StatusOK || rec.CompletionTokens != 2 || rec.Endpoint != "messages" {
		t.Errorf("record = %+v", rec)
	}
}

// Cross-format failover: Anthropic is overloaded, so the request falls back
// to an OpenAI-format model and the client still gets Anthropic format.
func TestMessagesFailoverAcrossFormats(t *testing.T) {
	e := setupWith(t, m5Models, "")
	e.up.Script("claude-sonnet", fu.Step{Status: 529, Body: fu.AnthropicError("overloaded_error", "Overloaded")})
	e.up.Script("model-b", fu.Step{Body: fu.Completion("fallback answer")})
	resp := e.postPath(t, "/v1/messages", `{"model":"claude-then-backup","max_tokens":20,"messages":[{"role":"user","content":"hi"}]}`)
	b := readBody(t, resp)
	if resp.StatusCode != 200 || gjson.Get(b, "content.0.text").Str != "fallback answer" || resp.Header.Get("X-Gateway-Provider") != "backup" {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if rec := e.sink.last(t); rec.Attempts[0].Class != "upstream_5xx" {
		t.Errorf("chain = %+v", rec.Attempts)
	}
}

func TestMessagesErrorsInAnthropicFormat(t *testing.T) {
	e := setupWith(t, m5Models, "")
	req, _ := http.NewRequest(http.MethodPost, e.gw.URL+"/v1/messages", strings.NewReader(`{}`))
	req.Header.Set("X-Api-Key", "rh-live_wrong")
	resp, _ := http.DefaultClient.Do(req)
	b := readBody(t, resp)
	resp.Body.Close()
	if resp.StatusCode != 401 || gjson.Get(b, "type").Str != "error" || gjson.Get(b, "error.type").Str != "authentication_error" {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	e.up.Script("claude-sonnet", fu.Step{Status: 400, Body: fu.AnthropicError("invalid_request_error", "messages: field required")})
	resp = e.postPath(t, "/v1/messages", `{"model":"claude-chat","max_tokens":5}`)
	b = readBody(t, resp)
	if resp.StatusCode != 400 || gjson.Get(b, "error.type").Str != "invalid_request_error" || gjson.Get(b, "error.message").Str != "messages: field required" {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
}

func TestCountTokens(t *testing.T) {
	e := setupWith(t, m5Models, "")
	resp := e.postPath(t, "/v1/messages/count_tokens", `{"model":"claude-chat","messages":[{"role":"user","content":"`+strings.Repeat("abcd", 100)+`"}]}`)
	b := readBody(t, resp)
	if n := gjson.Get(b, "input_tokens").Int(); resp.StatusCode != 200 || n < 90 || n > 110 {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
}

func TestEmbeddingsSkipUnsupportedTargets(t *testing.T) {
	e := setupWith(t, m5Models, "")
	e.up.Script("embed-model", fu.Step{Body: `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":5,"total_tokens":5}}`})
	resp := e.postPath(t, "/v1/embeddings", `{"model":"embed","input":["hello world"]}`)
	b := readBody(t, resp)
	if resp.StatusCode != 200 || gjson.Get(b, "data.0.embedding.1").Float() != 0.2 {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if p := e.up.Requests()[0].Path; p != "/embeddings" {
		t.Errorf("path = %s", p)
	}
	rec := e.sink.last(t)
	if rec.Endpoint != "embeddings" || rec.PromptTokens != 5 || rec.Attempts[0].Skipped != "unsupported_endpoint" {
		t.Errorf("record = %+v", rec)
	}
}

func TestResponsesPassthrough(t *testing.T) {
	e := setupWith(t, m5Models, "")
	e.up.Script("resp-model",
		fu.Step{Body: `{"id":"resp_1","object":"response","status":"completed","output":[],"usage":{"input_tokens":9,"output_tokens":3,"output_tokens_details":{"reasoning_tokens":1}}}`},
		fu.Step{Named: true, Events: []string{
			`{"type":"response.created","response":{"id":"resp_2"}}`,
			`{"type":"response.output_text.delta","delta":"Hi"}`,
			`{"type":"response.completed","response":{"id":"resp_2","usage":{"input_tokens":4,"output_tokens":1}}}`,
		}})
	resp := e.postPath(t, "/v1/responses", `{"model":"resp","input":"hello"}`)
	if b := readBody(t, resp); resp.StatusCode != 200 || gjson.Get(b, "id").Str != "resp_1" {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	rec := e.sink.last(t)
	if rec.Endpoint != "responses" || rec.PromptTokens != 9 || rec.ReasoningTokens != 1 || rec.Attempts[0].Skipped != "unsupported_endpoint" {
		t.Errorf("record = %+v", rec)
	}
	evs := sseEvents(t, e.postPath(t, "/v1/responses", `{"model":"resp","input":"hello","stream":true}`))
	if len(evs) != 3 || evs[2][0] != "response.completed" {
		t.Fatalf("events = %v", evs)
	}
	if rec := e.sink.last(t); rec.Status != usage.StatusOK || rec.PromptTokens != 4 {
		t.Errorf("record = %+v", rec)
	}
}

func TestAzureOpenAI(t *testing.T) {
	e := setupWith(t, m5Models, "")
	e.up.Script("my-deployment", fu.Step{Body: fu.Completion("azure says hi")})
	resp := e.post(t, `{"model":"azure-chat","messages":[{"role":"user","content":"hi"}]}`)
	if b := readBody(t, resp); resp.StatusCode != 200 || !strings.Contains(b, "azure says hi") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	req := e.up.Requests()[0]
	if req.Path != "/openai/deployments/my-deployment/chat/completions?api-version=2024-10-21" || req.Header.Get("Api-Key") != "kz" {
		t.Fatalf("upstream got %s api-key=%q", req.Path, req.Header.Get("Api-Key"))
	}
	if strings.Contains(req.Path, "kz") || req.Header.Get("Authorization") != "" {
		t.Error("Azure key must only be in the api-key header")
	}
}
