package bedrock

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
	"github.com/aws/smithy-go"
	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/keys"
	"github.com/drk1rd/roundhouse/internal/provider"
	"github.com/drk1rd/roundhouse/internal/secret"
	"github.com/drk1rd/roundhouse/internal/sse"
)

// fakeBedrock answers Converse (JSON) and ConverseStream (AWS event stream).
type fakeBedrock struct {
	mu       sync.Mutex
	lastPath string
	lastBody []byte
	lastAuth string
	status   int
	errBody  string
	frames   []frame
}

type frame struct {
	kind, name, payload string // kind: event | exception
}

func (f *fakeBedrock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.lastPath, f.lastBody, f.lastAuth = r.URL.Path, b, r.Header.Get("Authorization")
	f.mu.Unlock()
	if f.status != 0 {
		w.Header().Set("X-Amzn-Errortype", "ThrottlingException")
		w.WriteHeader(f.status)
		_, _ = io.WriteString(w, f.errBody)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/converse") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"output":{"message":{"role":"assistant","content":[{"text":"hola"},{"toolUse":{"toolUseId":"tu_1","name":"f","input":{"a":1}}}]}},
			"stopReason":"tool_use","usage":{"inputTokens":11,"outputTokens":5,"totalTokens":16,"cacheReadInputTokens":4},"metrics":{"latencyMs":3}}`)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
	enc := eventstream.NewEncoder()
	for _, fr := range f.frames {
		var h eventstream.Headers
		h.Set(":message-type", eventstream.StringValue(fr.kind))
		if fr.kind == "event" {
			h.Set(":event-type", eventstream.StringValue(fr.name))
		} else {
			h.Set(":exception-type", eventstream.StringValue(fr.name))
		}
		h.Set(":content-type", eventstream.StringValue("application/json"))
		_ = enc.Encode(w, eventstream.Message{Headers: h, Payload: []byte(fr.payload)})
		w.(http.Flusher).Flush()
	}
}

func newClient(t *testing.T, f *fakeBedrock) *Client {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	p := config.Provider{
		Type: "bedrock", Region: "us-east-1", BaseURL: srv.URL, MaxTokens: 777,
		Auth: config.BedrockAuth{Mode: "static", AccessKeyID: secret.Secret("AKIDTEST"), SecretAccessKey: secret.Secret("sekret")},
	}
	pool := keys.NewPool("br", []string{"br-aws"}, keys.DefaultPolicy, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c, err := New(context.Background(), "br", p, pool)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func readAll(t *testing.T, s provider.EventStream) []*sse.Event {
	t.Helper()
	var out []*sse.Event
	for {
		e, err := s.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		cp := *e
		cp.Data = append([]byte(nil), e.Data...)
		out = append(out, &cp)
	}
}

const chatReq = `{"model":"anthropic.claude-sonnet","messages":[{"role":"system","content":"sys"},{"role":"user","content":"hi"}],
  "tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object","properties":{"a":{"type":"integer"}}}}}],"tool_choice":"required"}`

func TestConverseFromOpenAI(t *testing.T) {
	f := &fakeBedrock{}
	c := newClient(t, f)
	resp, err := c.Chat(context.Background(), []byte(chatReq), false, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	out := gjson.ParseBytes(b)
	if out.Get("choices.0.message.content").Str != "hola" || out.Get("choices.0.finish_reason").Str != "tool_calls" ||
		out.Get("choices.0.message.tool_calls.0.function.arguments").Str != `{"a":1}` ||
		out.Get("usage.prompt_tokens").Int() != 15 || out.Get("usage.prompt_tokens_details.cached_tokens").Int() != 4 {
		t.Fatalf("got %s", b)
	}
	// The request was SigV4-signed and shaped for Converse.
	if f.lastPath != "/model/anthropic.claude-sonnet/converse" || !strings.HasPrefix(f.lastAuth, "AWS4-HMAC-SHA256 Credential=AKIDTEST/") {
		t.Fatalf("path %s auth %q", f.lastPath, f.lastAuth)
	}
	req := gjson.ParseBytes(f.lastBody)
	if req.Get("system.0.text").Str != "sys" || req.Get("messages.0.content.0.text").Str != "hi" ||
		req.Get("inferenceConfig.maxTokens").Int() != 777 || req.Get("toolConfig.tools.0.toolSpec.name").Str != "f" ||
		!req.Get("toolConfig.toolChoice.any").Exists() || req.Get("toolConfig.tools.0.toolSpec.inputSchema.json.properties.a.type").Str != "integer" {
		t.Fatalf("converse request: %s", f.lastBody)
	}
}

func streamFrames() []frame {
	return []frame{
		{"event", "messageStart", `{"role":"assistant"}`},
		{"event", "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hel"}}`},
		{"event", "contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"lo"}}`},
		{"event", "contentBlockStop", `{"contentBlockIndex":0}`},
		{"event", "contentBlockStart", `{"contentBlockIndex":1,"start":{"toolUse":{"toolUseId":"tu_9","name":"f"}}}`},
		{"event", "contentBlockDelta", `{"contentBlockIndex":1,"delta":{"toolUse":{"input":"{\"a\":2}"}}}`},
		{"event", "contentBlockStop", `{"contentBlockIndex":1}`},
		{"event", "messageStop", `{"stopReason":"tool_use"}`},
		{"event", "metadata", `{"usage":{"inputTokens":20,"outputTokens":6,"totalTokens":26},"metrics":{"latencyMs":5}}`},
	}
}

func TestConverseStreamAsAnthropic(t *testing.T) {
	f := &fakeBedrock{frames: streamFrames()}
	c := newClient(t, f)
	resp, err := c.Messages(context.Background(), []byte(`{"model":"m","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`), true, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	evs := readAll(t, resp.Events)
	var names []string
	var text bytes.Buffer
	for _, e := range evs {
		names = append(names, e.Event)
		text.WriteString(gjson.GetBytes(e.Data, "delta.text").Str)
	}
	want := "message_start content_block_start content_block_delta content_block_delta content_block_stop " +
		"content_block_start content_block_delta content_block_stop message_delta message_stop"
	if strings.Join(names, " ") != want || text.String() != "Hello" {
		t.Fatalf("events: %s / text %q", strings.Join(names, " "), text.String())
	}
	md := gjson.ParseBytes(evs[len(evs)-2].Data)
	if md.Get("delta.stop_reason").Str != "tool_use" || md.Get("usage.input_tokens").Int() != 20 || md.Get("usage.output_tokens").Int() != 6 {
		t.Fatalf("message_delta = %s", md.Raw)
	}
	if f.lastPath != "/model/m/converse-stream" {
		t.Errorf("path = %s", f.lastPath)
	}
}

func TestConverseStreamAsOpenAI(t *testing.T) {
	f := &fakeBedrock{frames: streamFrames()}
	c := newClient(t, f)
	resp, err := c.Chat(context.Background(), []byte(chatReq), true, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	evs := readAll(t, resp.Events)
	var text, args bytes.Buffer
	var usage gjson.Result
	for _, e := range evs {
		d := gjson.ParseBytes(e.Data)
		text.WriteString(d.Get("choices.0.delta.content").Str)
		args.WriteString(d.Get("choices.0.delta.tool_calls.0.function.arguments").Str)
		if d.Get("usage").Exists() {
			usage = d.Get("usage")
		}
	}
	if text.String() != "Hello" || args.String() != `{"a":2}` || usage.Get("prompt_tokens").Int() != 20 ||
		usage.Get("completion_tokens").Int() != 6 || string(evs[len(evs)-1].Data) != "[DONE]" {
		t.Fatalf("text=%q args=%q usage=%s last=%s", text.String(), args.String(), usage.Raw, evs[len(evs)-1].Data)
	}
}

func TestConverseErrorsAreClassified(t *testing.T) {
	f := &fakeBedrock{status: 429, errBody: `{"message":"Too many requests, please wait before trying again."}`}
	c := newClient(t, f)
	_, err := c.Chat(context.Background(), []byte(chatReq), false, 0)
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.Class != provider.ClassRateLimited || perr.Status != 429 {
		t.Fatalf("err = %#v", err)
	}
	// An exception inside the stream, after it started.
	f2 := &fakeBedrock{frames: []frame{
		{"event", "messageStart", `{"role":"assistant"}`},
		{"exception", "throttlingException", `{"message":"slow down"}`},
	}}
	c2 := newClient(t, f2)
	resp, err := c2.Messages(context.Background(), []byte(`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"x"}]}`), true, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := resp.Events.Next(); err != nil {
		t.Fatal(err)
	}
	_, err = resp.Events.Next()
	if !errors.As(err, &perr) || perr.Class != provider.ClassRateLimited {
		t.Fatalf("stream err = %#v", err)
	}
}

func TestAccessDeniedToModelFailsOverNotParksCredentials(t *testing.T) {
	err := classify(context.Background(), &fakeAPIError{code: "AccessDeniedException", msg: "You don't have access to the model with the specified model ID."})
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.Class != provider.ClassUpstream5xx {
		t.Fatalf("model access denied: %#v", err)
	}
	err = classify(context.Background(), &fakeAPIError{code: "AccessDeniedException", msg: "The security token included in the request is invalid."})
	if !errors.As(err, &perr) || perr.Class != provider.ClassAuth {
		t.Fatalf("bad credentials: %#v", err)
	}
}

func TestUnsupportedInputIsBadRequest(t *testing.T) {
	c := newClient(t, &fakeBedrock{})
	_, err := c.Chat(context.Background(), []byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x/y.png"}}]}]}`), false, 0)
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.Class != provider.ClassBadRequest || !strings.Contains(perr.Message, "inline") {
		t.Fatalf("err = %#v", err)
	}
}

type fakeAPIError struct{ code, msg string }

func (e *fakeAPIError) Error() string                 { return e.code + ": " + e.msg }
func (e *fakeAPIError) ErrorCode() string             { return e.code }
func (e *fakeAPIError) ErrorMessage() string          { return e.msg }
func (e *fakeAPIError) ErrorFault() smithy.ErrorFault { return smithy.FaultUnknown }
