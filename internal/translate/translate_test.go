package translate

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/sse"
)

func TestChatToMessages(t *testing.T) {
	in := `{
	  "model": "claude", "max_completion_tokens": 500, "temperature": 0.2, "stop": "END", "user": "u1",
	  "parallel_tool_calls": false,
	  "messages": [
	    {"role": "system", "content": "Be brief."},
	    {"role": "developer", "content": [{"type": "text", "text": "Use tools."}]},
	    {"role": "user", "content": [
	      {"type": "text", "text": "What is in this image?"},
	      {"type": "image_url", "image_url": {"url": "data:image/png;base64,AAAA"}},
	      {"type": "image_url", "image_url": {"url": "https://example.com/cat.jpg"}}
	    ]},
	    {"role": "assistant", "content": null, "tool_calls": [
	      {"id": "call_1", "type": "function", "function": {"name": "lookup", "arguments": "{\"q\":\"cat\"}"}},
	      {"id": "call_2", "type": "function", "function": {"name": "lookup", "arguments": "not json"}}
	    ]},
	    {"role": "tool", "tool_call_id": "call_1", "content": "a cat"},
	    {"role": "tool", "tool_call_id": "call_2", "content": "unknown"},
	    {"role": "user", "content": "thanks"}
	  ],
	  "tools": [{"type": "function", "function": {"name": "lookup", "description": "Look up", "parameters": {"type": "object", "properties": {"q": {"type": "string"}}}}}],
	  "tool_choice": "required"
	}`
	b, err := ChatToMessages([]byte(in), 4096)
	if err != nil {
		t.Fatal(err)
	}
	out := gjson.ParseBytes(b)
	checks := map[string]any{
		"max_tokens":                             int64(500),
		"system":                                 "Be brief.\n\nUse tools.",
		"temperature":                            0.2,
		"stop_sequences.0":                       "END",
		"metadata.user_id":                       "u1",
		"messages.#":                             int64(3), // user, assistant, user (tool results merged with "thanks")
		"messages.0.content.1.source.type":       "base64",
		"messages.0.content.1.source.media_type": "image/png",
		"messages.0.content.2.source.url":        "https://example.com/cat.jpg",
		"messages.1.content.0.type":              "tool_use",
		"messages.1.content.0.input.q":           "cat",
		"messages.1.content.1.input":             "{}",
		"messages.2.content.0.type":              "tool_result",
		"messages.2.content.1.tool_use_id":       "call_2",
		"messages.2.content.2.text":              "thanks",
		"tools.0.input_schema.properties.q.type": "string",
		"tool_choice.type":                       "any",
		"tool_choice.disable_parallel_tool_use":  true,
	}
	for path, want := range checks {
		got := out.Get(path)
		v := got.Value()
		if got.Type == gjson.Number {
			if _, isInt := want.(int64); isInt {
				v = got.Int()
			}
		}
		if path == "messages.1.content.1.input" {
			v = got.Raw
		}
		if v != want {
			t.Errorf("%s = %v (%T), want %v", path, v, v, want)
		}
	}
	// Default max_tokens when the request has none.
	b, _ = ChatToMessages([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`), 4096)
	if gjson.GetBytes(b, "max_tokens").Int() != 4096 {
		t.Error("default max_tokens not applied")
	}
	if _, err := ChatToMessages([]byte(`{"messages":[{"role":"user","content":[{"type":"input_audio"}]}]}`), 1); !errors.Is(err, ErrUnsupported) {
		t.Errorf("audio part: %v", err)
	}
}

func TestMessagesResponseToChat(t *testing.T) {
	in := `{"id":"msg_1","type":"message","model":"claude","stop_reason":"tool_use",
	  "content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"Let me check."},{"type":"tool_use","id":"tu_1","name":"lookup","input":{"q":"x"}}],
	  "usage":{"input_tokens":10,"cache_read_input_tokens":90,"cache_creation_input_tokens":5,"output_tokens":20}}`
	b, err := MessagesResponseToChat([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	out := gjson.ParseBytes(b)
	if out.Get("choices.0.message.content").Str != "Let me check." ||
		out.Get("choices.0.finish_reason").Str != "tool_calls" ||
		out.Get("choices.0.message.tool_calls.0.function.arguments").Str != `{"q":"x"}` ||
		out.Get("usage.prompt_tokens").Int() != 105 || out.Get("usage.prompt_tokens_details.cached_tokens").Int() != 90 ||
		out.Get("usage.total_tokens").Int() != 125 {
		t.Fatalf("got %s", b)
	}
}

func TestMessagesToChat(t *testing.T) {
	in := `{"model":"m","max_tokens":100,"stream":true,"system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral"}}],
	  "messages":[
	    {"role":"user","content":"hi"},
	    {"role":"assistant","content":[{"type":"thinking","thinking":"..."},{"type":"text","text":"calling"},{"type":"tool_use","id":"tu_1","name":"f","input":{"a":1}}]},
	    {"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":[{"type":"text","text":"42"}]},{"type":"text","text":"and?"},
	      {"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"BBBB"}}]}
	  ],
	  "tools":[{"name":"f","input_schema":{"type":"object"}}],
	  "tool_choice":{"type":"tool","name":"f","disable_parallel_tool_use":true},
	  "stop_sequences":["Z"]}`
	b, err := MessagesToChat([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	out := gjson.ParseBytes(b)
	want := map[string]string{
		"messages.0.role":                            "system",
		"messages.0.content":                         "sys",
		"messages.2.content":                         "calling",
		"messages.2.tool_calls.0.function.arguments": `{"a":1}`,
		"messages.3.role":                            "tool",
		"messages.3.content":                         "42",
		"messages.4.content.0.text":                  "and?",
		"messages.4.content.1.image_url.url":         "data:image/jpeg;base64,BBBB",
		"tools.0.function.name":                      "f",
		"tool_choice.function.name":                  "f",
		"stop.0":                                     "Z",
	}
	for path, w := range want {
		if g := out.Get(path).Str; g != w {
			t.Errorf("%s = %q, want %q", path, g, w)
		}
	}
	if !out.Get("stream_options.include_usage").Bool() || out.Get("parallel_tool_calls").Bool() || out.Get("max_tokens").Int() != 100 {
		t.Errorf("flags: %s", b)
	}
	if _, err := MessagesToChat([]byte(`{"messages":[],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`)); !errors.Is(err, ErrUnsupported) {
		t.Errorf("server tool: %v", err)
	}
}

func TestChatResponseToMessages(t *testing.T) {
	in := `{"id":"chatcmpl-1","model":"gpt","choices":[{"message":{"role":"assistant","content":"ok","tool_calls":[{"id":"c1","function":{"name":"f","arguments":"{\"x\":2}"}}]},"finish_reason":"tool_calls"}],
	  "usage":{"prompt_tokens":100,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":60}}}`
	b, _ := ChatResponseToMessages([]byte(in))
	out := gjson.ParseBytes(b)
	if out.Get("type").Str != "message" || out.Get("content.0.text").Str != "ok" || out.Get("content.1.input.x").Int() != 2 ||
		out.Get("stop_reason").Str != "tool_use" || out.Get("usage.input_tokens").Int() != 40 ||
		out.Get("usage.cache_read_input_tokens").Int() != 60 || out.Get("usage.output_tokens").Int() != 7 {
		t.Fatalf("got %s", b)
	}
}

// scripted is an EventStream over fixed events.
type scripted struct{ evs []*sse.Event }

func (s *scripted) Next() (*sse.Event, error) {
	if len(s.evs) == 0 {
		return nil, io.EOF
	}
	e := s.evs[0]
	s.evs = s.evs[1:]
	return e, nil
}

func named(name, data string) *sse.Event {
	return &sse.Event{Event: name, Data: []byte(data), HasData: true}
}

func drain(t *testing.T, s EventStream) []*sse.Event {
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

func TestMessagesStreamToChat(t *testing.T) {
	src := &scripted{evs: []*sse.Event{
		named("message_start", `{"type":"message_start","message":{"id":"msg_1","model":"claude","usage":{"input_tokens":12,"cache_read_input_tokens":3}}}`),
		named("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		named("ping", `{"type":"ping"}`),
		named("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`),
		named("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}`),
		named("content_block_stop", `{"type":"content_block_stop","index":0}`),
		named("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tu_1","name":"f","input":{}}}`),
		named("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"a\":"}}`),
		named("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"1}"}}`),
		named("content_block_stop", `{"type":"content_block_stop","index":1}`),
		named("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`),
		named("message_stop", `{"type":"message_stop"}`),
	}}
	evs := drain(t, MessagesStreamToChat(src))
	var text, args strings.Builder
	var finish string
	var usage gjson.Result
	for _, e := range evs {
		if e.IsComment() {
			continue
		}
		d := gjson.ParseBytes(e.Data)
		text.WriteString(d.Get("choices.0.delta.content").Str)
		args.WriteString(d.Get("choices.0.delta.tool_calls.0.function.arguments").Str)
		if f := d.Get("choices.0.finish_reason").Str; f != "" {
			finish = f
		}
		if d.Get("usage").Exists() {
			usage = d.Get("usage")
		}
	}
	last := string(evs[len(evs)-1].Data)
	if text.String() != "Hello" || args.String() != `{"a":1}` || finish != "tool_calls" || last != "[DONE]" {
		t.Fatalf("text=%q args=%q finish=%q last=%q", text.String(), args.String(), finish, last)
	}
	if usage.Get("prompt_tokens").Int() != 15 || usage.Get("completion_tokens").Int() != 9 || usage.Get("prompt_tokens_details.cached_tokens").Int() != 3 {
		t.Fatalf("usage = %s", usage.Raw)
	}
}

func TestMessagesStreamErrorPassesThrough(t *testing.T) {
	src := &scripted{evs: []*sse.Event{
		named("error", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`),
	}}
	evs := drain(t, MessagesStreamToChat(src))
	if len(evs) != 1 || gjson.GetBytes(evs[0].Data, "error.message").Str != "Overloaded" {
		t.Fatalf("got %+v", evs)
	}
}

func TestChatStreamToMessages(t *testing.T) {
	data := func(s string) *sse.Event { return &sse.Event{Data: []byte(s), HasData: true} }
	src := &scripted{evs: []*sse.Event{
		data(`{"id":"c1","choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`),
		data(`{"id":"c1","choices":[{"index":0,"delta":{"content":"Hi "}}]}`),
		data(`{"id":"c1","choices":[{"index":0,"delta":{"content":"there"}}]}`),
		data(`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"f","arguments":""}}]}}]}`),
		data(`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":"}}]}}]}`),
		data(`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}}]}`),
		data(`{"id":"c1","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`),
		data(`{"id":"c1","choices":[],"usage":{"prompt_tokens":30,"completion_tokens":8,"prompt_tokens_details":{"cached_tokens":10}}}`),
		data(`[DONE]`),
	}}
	evs := drain(t, ChatStreamToMessages(src, "gpt"))
	var names []string
	var text, args strings.Builder
	for _, e := range evs {
		names = append(names, e.Event)
		d := gjson.ParseBytes(e.Data)
		if d.Get("type").Str != e.Event {
			t.Errorf("event %q has type %q", e.Event, d.Get("type").Str)
		}
		text.WriteString(d.Get("delta.text").Str)
		args.WriteString(d.Get("delta.partial_json").Str)
	}
	want := "message_start content_block_start content_block_delta content_block_delta content_block_stop " +
		"content_block_start content_block_delta content_block_delta content_block_stop message_delta message_stop"
	if strings.Join(names, " ") != want {
		t.Fatalf("events:\n%s\nwant:\n%s", strings.Join(names, " "), want)
	}
	md := gjson.ParseBytes(evs[len(evs)-2].Data)
	if text.String() != "Hi there" || args.String() != `{"a":1}` || md.Get("delta.stop_reason").Str != "tool_use" ||
		md.Get("usage.input_tokens").Int() != 20 || md.Get("usage.cache_read_input_tokens").Int() != 10 || md.Get("usage.output_tokens").Int() != 8 {
		t.Fatalf("text=%q args=%q delta=%s", text.String(), args.String(), md.Raw)
	}
	if gjson.GetBytes(evs[5].Data, "content_block.id").Str != "call_1" || gjson.GetBytes(evs[5].Data, "index").Int() != 1 {
		t.Errorf("tool block start: %s", evs[5].Data)
	}
}

func TestChatStreamErrorBecomesErrorEvent(t *testing.T) {
	src := &scripted{evs: []*sse.Event{
		{Data: []byte(`{"id":"c","choices":[{"delta":{"content":"a"}}]}`), HasData: true},
		{Data: []byte(`{"error":{"message":"provider died","code":502}}`), HasData: true},
	}}
	evs := drain(t, ChatStreamToMessages(src, "m"))
	last := evs[len(evs)-1]
	if last.Event != "error" || gjson.GetBytes(last.Data, "error.message").Str != "provider died" {
		t.Fatalf("last = %s %s", last.Event, last.Data)
	}
}

// Round trip: an Anthropic stream translated to OpenAI and back keeps its
// text, tool calls, stop reason and token counts.
func TestStreamRoundTrip(t *testing.T) {
	src := &scripted{evs: []*sse.Event{
		named("message_start", `{"type":"message_start","message":{"id":"msg_9","model":"claude","usage":{"input_tokens":50}}}`),
		named("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		named("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"round trip"}}`),
		named("content_block_stop", `{"type":"content_block_stop","index":0}`),
		named("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`),
		named("message_stop", `{"type":"message_stop"}`),
	}}
	evs := drain(t, ChatStreamToMessages(MessagesStreamToChat(src), "claude"))
	var text strings.Builder
	var md gjson.Result
	for _, e := range evs {
		d := gjson.ParseBytes(e.Data)
		text.WriteString(d.Get("delta.text").Str)
		if e.Event == "message_delta" {
			md = d
		}
	}
	if text.String() != "round trip" || md.Get("delta.stop_reason").Str != "end_turn" ||
		md.Get("usage.input_tokens").Int() != 50 || md.Get("usage.output_tokens").Int() != 2 {
		t.Fatalf("text=%q delta=%s", text.String(), md.Raw)
	}
}
