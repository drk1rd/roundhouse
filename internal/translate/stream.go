package translate

import (
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/sse"
)

// EventStream yields SSE events (same shape as provider.EventStream).
type EventStream interface {
	Next() (*sse.Event, error)
}

// queue holds events produced ahead of being read; one input event can
// produce several output events.
type queue struct{ evs []*sse.Event }

func (q *queue) data(v any) {
	b, _ := json.Marshal(v)
	q.evs = append(q.evs, &sse.Event{Data: b, HasData: true})
}

func (q *queue) named(name string, v any) {
	b, _ := json.Marshal(v)
	q.evs = append(q.evs, &sse.Event{Event: name, Data: b, HasData: true})
}

func (q *queue) pop() *sse.Event {
	e := q.evs[0]
	q.evs = q.evs[1:]
	return e
}

// --- Anthropic stream -> OpenAI chunks ---------------------------------------

// MessagesStreamToChat turns an Anthropic Messages event stream into OpenAI
// chat.completion.chunk events, ending with a usage chunk and [DONE].
func MessagesStreamToChat(src EventStream) EventStream {
	return &msgToChat{src: src, created: time.Now().Unix(), tools: map[int64]int{}}
}

type msgToChat struct {
	src     EventStream
	q       queue
	done    bool
	id      string
	model   string
	created int64
	tools   map[int64]int // Anthropic block index -> OpenAI tool_calls index
	usage   gjson.Result  // from message_start
	outTok  int64
	finish  string
}

func (t *msgToChat) chunk(delta obj, finish any) obj {
	return obj{
		"id": t.id, "object": "chat.completion.chunk", "created": t.created, "model": t.model,
		"choices": []any{obj{"index": 0, "delta": delta, "finish_reason": finish}},
	}
}

func (t *msgToChat) Next() (*sse.Event, error) {
	for {
		if len(t.q.evs) > 0 {
			return t.q.pop(), nil
		}
		if t.done {
			return nil, io.EOF
		}
		ev, err := t.src.Next()
		if errors.Is(err, io.EOF) && t.finish != "" {
			t.end() // message_stop never came, but the reply was complete
			continue
		}
		if err != nil {
			return nil, err
		}
		if ev.IsComment() {
			return ev, nil
		}
		d := gjson.ParseBytes(ev.Data)
		typ := ev.Event
		if typ == "" {
			typ = d.Get("type").Str
		}
		switch typ {
		case "message_start":
			m := d.Get("message")
			t.id, t.model, t.usage = m.Get("id").Str, m.Get("model").Str, m.Get("usage")
			t.q.data(t.chunk(obj{"role": "assistant", "content": ""}, nil))
		case "content_block_start":
			if b := d.Get("content_block"); b.Get("type").Str == "tool_use" {
				i := len(t.tools)
				t.tools[d.Get("index").Int()] = i
				t.q.data(t.chunk(obj{"tool_calls": []any{obj{
					"index": i, "id": b.Get("id").Str, "type": "function",
					"function": obj{"name": b.Get("name").Str, "arguments": ""},
				}}}, nil))
			}
		case "content_block_delta":
			delta := d.Get("delta")
			switch delta.Get("type").Str {
			case "text_delta":
				t.q.data(t.chunk(obj{"content": delta.Get("text").Str}, nil))
			case "input_json_delta":
				if i, ok := t.tools[d.Get("index").Int()]; ok {
					t.q.data(t.chunk(obj{"tool_calls": []any{obj{
						"index": i, "function": obj{"arguments": delta.Get("partial_json").Str},
					}}}, nil))
				}
			}
		case "message_delta":
			t.outTok = d.Get("usage.output_tokens").Int()
			if in := d.Get("usage.input_tokens"); in.Exists() {
				// Newer API versions repeat the final input counts here.
				t.usage = d.Get("usage")
			}
			t.finish = stopToFinish[d.Get("delta.stop_reason").Str]
			if t.finish == "" {
				t.finish = "stop"
			}
			t.q.data(t.chunk(obj{}, t.finish))
		case "message_stop":
			t.end()
		case "ping":
			return &sse.Event{Comment: []byte("ping")}, nil
		case "error":
			// Already {"type":"error","error":{...}}: an error chunk as-is.
			t.q.evs = append(t.q.evs, &sse.Event{Data: ev.Data, HasData: true})
			t.done = true
		}
	}
}

func (t *msgToChat) end() {
	u := chatUsage(t.usage)
	u["completion_tokens"] = t.outTok
	u["total_tokens"] = u["prompt_tokens"].(int64) + t.outTok
	t.q.data(obj{"id": t.id, "object": "chat.completion.chunk", "created": t.created, "model": t.model,
		"choices": []any{}, "usage": u})
	t.q.evs = append(t.q.evs, &sse.Event{Data: []byte("[DONE]"), HasData: true})
	t.done = true
}

// --- OpenAI chunks -> Anthropic stream ---------------------------------------

// ChatStreamToMessages turns an OpenAI chunk stream (with include_usage)
// into Anthropic Messages events: message_start, content blocks,
// message_delta and message_stop.
func ChatStreamToMessages(src EventStream, model string) EventStream {
	return &chatToMsg{src: src, model: model, tools: map[int64]int{}, open: -1}
}

type chatToMsg struct {
	src     EventStream
	q       queue
	done    bool
	started bool
	model   string
	next    int           // next content block index
	open    int           // open block index, -1 if none
	openTxt bool          // the open block is text
	tools   map[int64]int // OpenAI tool index -> block index
	stop    string
	usage   gjson.Result
}

func (t *chatToMsg) start(id string) {
	t.started = true
	t.q.named("message_start", obj{"type": "message_start", "message": obj{
		"id": "msg_" + id, "type": "message", "role": "assistant", "model": t.model,
		"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
		"usage": obj{"input_tokens": 0, "output_tokens": 0},
	}})
}

func (t *chatToMsg) closeBlock() {
	if t.open >= 0 {
		t.q.named("content_block_stop", obj{"type": "content_block_stop", "index": t.open})
		t.open, t.openTxt = -1, false
	}
}

func (t *chatToMsg) Next() (*sse.Event, error) {
	for {
		if len(t.q.evs) > 0 {
			return t.q.pop(), nil
		}
		if t.done {
			return nil, io.EOF
		}
		ev, err := t.src.Next()
		if errors.Is(err, io.EOF) && t.stop != "" {
			t.end()
			continue
		}
		if err != nil {
			return nil, err
		}
		if ev.IsComment() {
			return ev, nil
		}
		if !ev.HasData {
			continue
		}
		if string(ev.Data) == "[DONE]" {
			t.end()
			continue
		}
		d := gjson.ParseBytes(ev.Data)
		if e := d.Get("error"); e.Exists() && e.Type != gjson.Null {
			msg := e.Get("message").Str
			if msg == "" {
				msg = e.String()
			}
			t.q.named("error", obj{"type": "error", "error": obj{"type": "api_error", "message": msg}})
			t.done = true
			continue
		}
		if !t.started {
			t.start(d.Get("id").Str)
		}
		if u := d.Get("usage"); u.IsObject() {
			t.usage = u
		}
		c := d.Get("choices.0")
		if txt := c.Get("delta.content"); txt.Type == gjson.String && txt.Str != "" {
			if !t.openTxt {
				t.closeBlock()
				t.open, t.openTxt = t.next, true
				t.next++
				t.q.named("content_block_start", obj{"type": "content_block_start", "index": t.open,
					"content_block": obj{"type": "text", "text": ""}})
			}
			t.q.named("content_block_delta", obj{"type": "content_block_delta", "index": t.open,
				"delta": obj{"type": "text_delta", "text": txt.Str}})
		}
		c.Get("delta.tool_calls").ForEach(func(_, tc gjson.Result) bool {
			oi := tc.Get("index").Int()
			bi, seen := t.tools[oi]
			if !seen {
				t.closeBlock()
				bi = t.next
				t.next++
				t.tools[oi] = bi
				t.open = bi
				t.q.named("content_block_start", obj{"type": "content_block_start", "index": bi,
					"content_block": obj{"type": "tool_use", "id": tc.Get("id").Str, "name": tc.Get("function.name").Str, "input": obj{}}})
			}
			if args := tc.Get("function.arguments").Str; args != "" {
				t.q.named("content_block_delta", obj{"type": "content_block_delta", "index": bi,
					"delta": obj{"type": "input_json_delta", "partial_json": args}})
			}
			return true
		})
		if f := c.Get("finish_reason"); f.Type == gjson.String && f.Str != "" {
			t.stop = finishToStop[f.Str]
			if t.stop == "" {
				t.stop = "end_turn"
			}
		}
	}
}

func (t *chatToMsg) end() {
	if !t.started {
		t.start("")
	}
	t.closeBlock()
	stop := t.stop
	if stop == "" {
		stop = "end_turn"
	}
	t.q.named("message_delta", obj{"type": "message_delta",
		"delta": obj{"stop_reason": stop, "stop_sequence": nil}, "usage": messagesUsage(t.usage)})
	t.q.named("message_stop", obj{"type": "message_stop"})
	t.done = true
}
