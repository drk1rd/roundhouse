// Package translate converts between the OpenAI chat completions format and
// the Anthropic Messages format: requests, full responses and streams, in
// both directions.
//
// Roundhouse uses it to serve OpenAI clients from Anthropic-format upstreams
// and Anthropic clients (/v1/messages) from OpenAI-format upstreams.
// Features with no counterpart are dropped (see the README).
package translate

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// ErrUnsupported is wrapped by errors for input that can't be translated.
var ErrUnsupported = errors.New("cannot be translated")

func unsupported(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrUnsupported, fmt.Sprintf(format, a...))
}

type obj = map[string]any

// --- OpenAI chat request -> Anthropic Messages request -----------------------

// ChatToMessages translates an OpenAI chat request. defaultMaxTokens is used
// when the request sets no limit (Anthropic requires one).
func ChatToMessages(body []byte, defaultMaxTokens int) ([]byte, error) {
	in := gjson.ParseBytes(body)
	out := obj{"model": in.Get("model").Str}

	maxTok := in.Get("max_completion_tokens").Int()
	if maxTok == 0 {
		maxTok = in.Get("max_tokens").Int()
	}
	if maxTok == 0 {
		maxTok = int64(defaultMaxTokens)
	}
	out["max_tokens"] = maxTok

	var system []string
	var msgs []obj
	add := func(role string, blocks []any) {
		if len(blocks) == 0 {
			return
		}
		// Anthropic wants alternating roles: merge consecutive same-role turns.
		if n := len(msgs); n > 0 && msgs[n-1]["role"] == role {
			msgs[n-1]["content"] = append(msgs[n-1]["content"].([]any), blocks...)
			return
		}
		msgs = append(msgs, obj{"role": role, "content": blocks})
	}

	var err error
	in.Get("messages").ForEach(func(_, m gjson.Result) bool {
		switch role := m.Get("role").Str; role {
		case "system", "developer":
			system = append(system, textOf(m.Get("content")))
		case "user":
			var blocks []any
			blocks, err = userBlocks(m.Get("content"))
			add("user", blocks)
		case "assistant":
			var blocks []any
			if t := textOf(m.Get("content")); t != "" {
				blocks = append(blocks, obj{"type": "text", "text": t})
			}
			m.Get("tool_calls").ForEach(func(_, tc gjson.Result) bool {
				blocks = append(blocks, obj{
					"type": "tool_use", "id": tc.Get("id").Str, "name": tc.Get("function.name").Str,
					"input": jsonObject(tc.Get("function.arguments").Str),
				})
				return true
			})
			add("assistant", blocks)
		case "tool":
			add("user", []any{obj{
				"type": "tool_result", "tool_use_id": m.Get("tool_call_id").Str,
				"content": textOf(m.Get("content")),
			}})
		default:
			err = unsupported("message role %q", role)
		}
		return err == nil
	})
	if err != nil {
		return nil, err
	}
	if len(system) > 0 {
		out["system"] = strings.Join(system, "\n\n")
	}
	if msgs == nil {
		msgs = []obj{}
	}
	out["messages"] = msgs

	for _, k := range []string{"temperature", "top_p"} {
		if v := in.Get(k); v.Exists() && v.Type != gjson.Null {
			out[k] = v.Value()
		}
	}
	if s := in.Get("stop"); s.Type == gjson.String {
		out["stop_sequences"] = []string{s.Str}
	} else if s.IsArray() {
		var seqs []string
		s.ForEach(func(_, v gjson.Result) bool { seqs = append(seqs, v.Str); return true })
		out["stop_sequences"] = seqs
	}
	if in.Get("stream").Bool() {
		out["stream"] = true
	}
	if u := in.Get("user").Str; u != "" {
		out["metadata"] = obj{"user_id": u}
	}

	if tools := in.Get("tools"); tools.IsArray() {
		var list []any
		tools.ForEach(func(_, t gjson.Result) bool {
			if typ := t.Get("type").Str; typ != "" && typ != "function" {
				err = unsupported("tool type %q", typ)
				return false
			}
			f := t.Get("function")
			schema := any(obj{"type": "object"})
			if p := f.Get("parameters"); p.IsObject() {
				schema = json.RawMessage(p.Raw)
			}
			tool := obj{"name": f.Get("name").Str, "input_schema": schema}
			if d := f.Get("description").Str; d != "" {
				tool["description"] = d
			}
			list = append(list, tool)
			return true
		})
		if err != nil {
			return nil, err
		}
		out["tools"] = list
	}
	tc := in.Get("tool_choice")
	var choice obj
	switch {
	case tc.Str == "auto":
		choice = obj{"type": "auto"}
	case tc.Str == "none":
		choice = obj{"type": "none"}
	case tc.Str == "required":
		choice = obj{"type": "any"}
	case tc.IsObject():
		choice = obj{"type": "tool", "name": tc.Get("function.name").Str}
	}
	if p := in.Get("parallel_tool_calls"); p.Exists() && !p.Bool() {
		if choice == nil {
			choice = obj{"type": "auto"}
		}
		choice["disable_parallel_tool_use"] = true
	}
	if choice != nil {
		out["tool_choice"] = choice
	}
	return json.Marshal(out)
}

// userBlocks turns OpenAI user content (a string or parts) into Anthropic
// content blocks.
func userBlocks(c gjson.Result) ([]any, error) {
	if c.Type == gjson.String {
		return []any{obj{"type": "text", "text": c.Str}}, nil
	}
	var blocks []any
	var err error
	c.ForEach(func(_, p gjson.Result) bool {
		switch typ := p.Get("type").Str; typ {
		case "text":
			blocks = append(blocks, obj{"type": "text", "text": p.Get("text").Str})
		case "image_url":
			blocks = append(blocks, obj{"type": "image", "source": mediaSource(p.Get("image_url.url").Str)})
		case "file":
			data := p.Get("file.file_data").Str
			if !strings.HasPrefix(data, "data:") {
				err = unsupported("file parts without inline file_data")
				return false
			}
			blocks = append(blocks, obj{"type": "document", "source": mediaSource(data)})
		default:
			err = unsupported("content part type %q", typ)
			return false
		}
		return true
	})
	return blocks, err
}

// mediaSource turns a data: URL into a base64 source, or a URL into a url
// source.
func mediaSource(u string) obj {
	if rest, ok := strings.CutPrefix(u, "data:"); ok {
		meta, data, _ := strings.Cut(rest, ",")
		mediaType, _, _ := strings.Cut(meta, ";")
		return obj{"type": "base64", "media_type": mediaType, "data": data}
	}
	return obj{"type": "url", "url": u}
}

// textOf flattens OpenAI content (a string or text parts) to a string.
func textOf(c gjson.Result) string {
	if c.Type == gjson.String {
		return c.Str
	}
	var parts []string
	c.ForEach(func(_, p gjson.Result) bool {
		if t := p.Get("text"); t.Exists() {
			parts = append(parts, t.Str)
		}
		return true
	})
	return strings.Join(parts, "\n")
}

// jsonObject parses tool arguments, falling back to an empty object for
// invalid JSON (Anthropic requires an object).
func jsonObject(s string) any {
	if r := gjson.Parse(s); s != "" && gjson.Valid(s) && r.IsObject() {
		return json.RawMessage(s)
	}
	return obj{}
}

// --- Anthropic Messages response -> OpenAI chat response ---------------------

var stopToFinish = map[string]string{
	"end_turn": "stop", "stop_sequence": "stop", "pause_turn": "stop",
	"max_tokens": "length", "tool_use": "tool_calls", "refusal": "content_filter",
}

// MessagesResponseToChat translates a full Anthropic response.
func MessagesResponseToChat(body []byte) ([]byte, error) {
	in := gjson.ParseBytes(body)
	var text strings.Builder
	var calls []any
	in.Get("content").ForEach(func(_, b gjson.Result) bool {
		switch b.Get("type").Str {
		case "text":
			text.WriteString(b.Get("text").Str)
		case "tool_use":
			calls = append(calls, obj{
				"id": b.Get("id").Str, "type": "function",
				"function": obj{"name": b.Get("name").Str, "arguments": rawOr(b.Get("input"), "{}")},
			})
		}
		return true
	})
	msg := obj{"role": "assistant", "content": text.String()}
	if len(calls) > 0 {
		msg["tool_calls"] = calls
		if text.Len() == 0 {
			msg["content"] = nil
		}
	}
	finish := stopToFinish[in.Get("stop_reason").Str]
	if finish == "" {
		finish = "stop"
	}
	return json.Marshal(obj{
		"id": in.Get("id").Str, "object": "chat.completion", "created": time.Now().Unix(),
		"model":   in.Get("model").Str,
		"choices": []any{obj{"index": 0, "message": msg, "finish_reason": finish}},
		"usage":   chatUsage(in.Get("usage")),
	})
}

// chatUsage maps Anthropic usage to OpenAI usage. OpenAI counts cached
// tokens inside prompt_tokens; Anthropic reports them separately.
func chatUsage(u gjson.Result) obj {
	cacheRead := u.Get("cache_read_input_tokens").Int()
	prompt := u.Get("input_tokens").Int() + cacheRead + u.Get("cache_creation_input_tokens").Int()
	out := u.Get("output_tokens").Int()
	return obj{
		"prompt_tokens": prompt, "completion_tokens": out, "total_tokens": prompt + out,
		"prompt_tokens_details": obj{"cached_tokens": cacheRead},
	}
}

func rawOr(r gjson.Result, def string) string {
	if r.Exists() && r.Raw != "" {
		return r.Raw
	}
	return def
}

// --- Anthropic Messages request -> OpenAI chat request -----------------------

// MessagesToChat translates an Anthropic request for an OpenAI-format
// upstream. Thinking blocks and cache_control are dropped; server tools
// (web search and the like) can't be translated.
func MessagesToChat(body []byte) ([]byte, error) {
	in := gjson.ParseBytes(body)
	var msgs []any
	if s := in.Get("system"); s.Exists() {
		if t := blocksText(s); t != "" {
			msgs = append(msgs, obj{"role": "system", "content": t})
		}
	}
	var err error
	in.Get("messages").ForEach(func(_, m gjson.Result) bool {
		role := m.Get("role").Str
		c := m.Get("content")
		if c.Type == gjson.String {
			msgs = append(msgs, obj{"role": role, "content": c.Str})
			return true
		}
		switch role {
		case "user":
			var parts []any
			c.ForEach(func(_, b gjson.Result) bool {
				switch typ := b.Get("type").Str; typ {
				case "text":
					parts = append(parts, obj{"type": "text", "text": b.Get("text").Str})
				case "image":
					parts = append(parts, obj{"type": "image_url", "image_url": obj{"url": sourceURL(b.Get("source"))}})
				case "document":
					if b.Get("source.type").Str != "base64" {
						err = unsupported("document sources other than base64")
						return false
					}
					parts = append(parts, obj{"type": "file", "file": obj{"filename": "document.pdf", "file_data": sourceURL(b.Get("source"))}})
				case "tool_result":
					// Tool results become separate "tool" messages, which
					// must directly follow the assistant's tool calls.
					content := blocksText(b.Get("content"))
					if b.Get("is_error").Bool() && !strings.HasPrefix(content, "Error") {
						content = "Error: " + content
					}
					msgs = append(msgs, obj{"role": "tool", "tool_call_id": b.Get("tool_use_id").Str, "content": content})
				default:
					err = unsupported("content block type %q", typ)
					return false
				}
				return true
			})
			if len(parts) > 0 {
				msgs = append(msgs, obj{"role": "user", "content": parts})
			}
		case "assistant":
			var text []string
			var calls []any
			c.ForEach(func(_, b gjson.Result) bool {
				switch b.Get("type").Str {
				case "text":
					text = append(text, b.Get("text").Str)
				case "tool_use":
					calls = append(calls, obj{"id": b.Get("id").Str, "type": "function",
						"function": obj{"name": b.Get("name").Str, "arguments": rawOr(b.Get("input"), "{}")}})
				}
				// thinking and redacted_thinking are dropped.
				return true
			})
			m := obj{"role": "assistant", "content": strings.Join(text, "")}
			if len(calls) > 0 {
				m["tool_calls"] = calls
				if len(text) == 0 {
					m["content"] = nil
				}
			}
			msgs = append(msgs, m)
		default:
			err = unsupported("message role %q", role)
		}
		return err == nil
	})
	if err != nil {
		return nil, err
	}
	if msgs == nil {
		msgs = []any{}
	}
	out := obj{"model": in.Get("model").Str, "messages": msgs}
	if v := in.Get("max_tokens"); v.Exists() {
		out["max_tokens"] = v.Int()
	}
	for _, k := range []string{"temperature", "top_p"} {
		if v := in.Get(k); v.Exists() && v.Type != gjson.Null {
			out[k] = v.Value()
		}
	}
	if s := in.Get("stop_sequences"); s.IsArray() && len(s.Array()) > 0 {
		var seqs []string
		s.ForEach(func(_, v gjson.Result) bool { seqs = append(seqs, v.Str); return true })
		out["stop"] = seqs
	}
	if in.Get("stream").Bool() {
		out["stream"] = true
		out["stream_options"] = obj{"include_usage": true}
	}
	if u := in.Get("metadata.user_id").Str; u != "" {
		out["user"] = u
	}
	if tools := in.Get("tools"); tools.IsArray() {
		var list []any
		tools.ForEach(func(_, t gjson.Result) bool {
			if typ := t.Get("type").Str; typ != "" && typ != "custom" {
				err = unsupported("server tool %q (only Anthropic upstreams support it)", typ)
				return false
			}
			f := obj{"name": t.Get("name").Str, "parameters": json.RawMessage(rawOr(t.Get("input_schema"), `{"type":"object"}`))}
			if d := t.Get("description").Str; d != "" {
				f["description"] = d
			}
			list = append(list, obj{"type": "function", "function": f})
			return true
		})
		if err != nil {
			return nil, err
		}
		out["tools"] = list
	}
	if tc := in.Get("tool_choice"); tc.IsObject() {
		switch tc.Get("type").Str {
		case "auto":
			out["tool_choice"] = "auto"
		case "any":
			out["tool_choice"] = "required"
		case "none":
			out["tool_choice"] = "none"
		case "tool":
			out["tool_choice"] = obj{"type": "function", "function": obj{"name": tc.Get("name").Str}}
		}
		if tc.Get("disable_parallel_tool_use").Bool() {
			out["parallel_tool_calls"] = false
		}
	}
	return json.Marshal(out)
}

func sourceURL(s gjson.Result) string {
	if s.Get("type").Str == "url" {
		return s.Get("url").Str
	}
	return "data:" + s.Get("media_type").Str + ";base64," + s.Get("data").Str
}

// blocksText flattens a string or a list of text blocks.
func blocksText(r gjson.Result) string {
	if r.Type == gjson.String {
		return r.Str
	}
	var parts []string
	r.ForEach(func(_, b gjson.Result) bool {
		if t := b.Get("text"); t.Exists() {
			parts = append(parts, t.Str)
		}
		return true
	})
	return strings.Join(parts, "\n")
}

// --- OpenAI chat response -> Anthropic Messages response ---------------------

var finishToStop = map[string]string{
	"stop": "end_turn", "length": "max_tokens", "tool_calls": "tool_use",
	"function_call": "tool_use", "content_filter": "refusal",
}

// ChatResponseToMessages translates a full OpenAI response.
func ChatResponseToMessages(body []byte) ([]byte, error) {
	in := gjson.ParseBytes(body)
	choice := in.Get("choices.0")
	content := []any{}
	if t := textOf(choice.Get("message.content")); t != "" {
		content = append(content, obj{"type": "text", "text": t})
	}
	choice.Get("message.tool_calls").ForEach(func(_, tc gjson.Result) bool {
		content = append(content, obj{"type": "tool_use", "id": tc.Get("id").Str,
			"name": tc.Get("function.name").Str, "input": jsonObject(tc.Get("function.arguments").Str)})
		return true
	})
	stop := finishToStop[choice.Get("finish_reason").Str]
	if stop == "" {
		stop = "end_turn"
	}
	return json.Marshal(obj{
		"id": "msg_" + strings.TrimPrefix(in.Get("id").Str, "msg_"), "type": "message", "role": "assistant",
		"model": in.Get("model").Str, "content": content, "stop_reason": stop, "stop_sequence": nil,
		"usage": messagesUsage(in.Get("usage")),
	})
}

// messagesUsage maps OpenAI usage to Anthropic usage (cached tokens are
// reported apart from input tokens).
func messagesUsage(u gjson.Result) obj {
	cached := u.Get("prompt_tokens_details.cached_tokens").Int()
	return obj{
		"input_tokens": max(0, u.Get("prompt_tokens").Int()-cached), "output_tokens": u.Get("completion_tokens").Int(),
		"cache_read_input_tokens": cached, "cache_creation_input_tokens": 0,
	}
}
