package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/provider"
	"github.com/drk1rd/roundhouse/internal/router"
	"github.com/drk1rd/roundhouse/internal/sse"
	"github.com/drk1rd/roundhouse/internal/translate"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// messagesOp is Anthropic /v1/messages. Anthropic-native upstreams get the
// request untouched; every other upstream gets it translated to OpenAI chat
// and the reply translated back.
type messagesOp struct{}

func (messagesOp) name() string                   { return "messages" }
func (messagesOp) streams() bool                  { return true }
func (messagesOp) supported(router.Upstream) bool { return true }

func (messagesOp) prepare(body []byte, model string, _ bool) ([]byte, error) {
	return sjson.SetBytes(body, "model", model)
}

func (messagesOp) call(ctx context.Context, up router.Upstream, body []byte, stream bool, key int) (*provider.Response, error) {
	if n, ok := up.(router.MessagesNative); ok {
		return n.Messages(ctx, body, stream, key)
	}
	oa, err := translate.MessagesToChat(body)
	if err != nil {
		return nil, &provider.Error{Class: provider.ClassBadRequest, Status: http.StatusBadRequest, Message: err.Error()}
	}
	resp, err := up.Chat(ctx, oa, stream, key)
	if err != nil || !resp.OK() {
		return resp, err
	}
	if stream {
		resp.Events = translate.ChatStreamToMessages(resp.Events, gjson.GetBytes(body, "model").Str)
		return resp, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if isErrorChunk(b) { // an error reported with a 2xx status
		return nil, provider.FromErrorBody(b)
	}
	out, err := translate.ChatResponseToMessages(b)
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(out))
	return resp, nil
}

// estimate counts system and message text (images at a flat rate).
func (messagesOp) estimate(body []byte) int {
	chars := len(blocksText(gjson.GetBytes(body, "system")))
	gjson.GetBytes(body, "messages").ForEach(func(_, m gjson.Result) bool {
		c := m.Get("content")
		if c.Type == gjson.String {
			chars += len(c.Str)
			return true
		}
		c.ForEach(func(_, b gjson.Result) bool {
			switch b.Get("type").Str {
			case "text":
				chars += len(b.Get("text").Str)
			case "image", "document":
				chars += 4000
			case "tool_use":
				chars += len(b.Get("input").Raw)
			case "tool_result":
				chars += len(blocksText(b.Get("content")))
			}
			return true
		})
		return true
	})
	chars += len(gjson.GetBytes(body, "tools").Raw)
	return chars/4 + int(gjson.GetBytes(body, "max_tokens").Int())
}

func blocksText(r gjson.Result) string {
	if r.Type == gjson.String {
		return r.Str
	}
	var b []byte
	r.ForEach(func(_, x gjson.Result) bool {
		b = append(b, x.Get("text").Str...)
		return true
	})
	return string(b)
}

func (messagesOp) bodyError(b []byte) *provider.Error {
	if gjson.GetBytes(b, "type").Str == "error" {
		return provider.FromErrorBody(b)
	}
	return nil
}

func (messagesOp) usage(b []byte, rec *usage.Record) {
	readMessagesUsage(gjson.GetBytes(b, "usage"), rec, true)
}

// readMessagesUsage reads Anthropic usage. Cached and cache-creation tokens
// are counted into PromptTokens, matching OpenAI's convention.
func readMessagesUsage(u gjson.Result, rec *usage.Record, withOutput bool) {
	if !u.IsObject() {
		return
	}
	if in := u.Get("input_tokens"); in.Exists() {
		cached := u.Get("cache_read_input_tokens").Int()
		rec.PromptTokens = in.Int() + cached + u.Get("cache_creation_input_tokens").Int()
		rec.CachedTokens = cached
	}
	if withOutput {
		rec.CompletionTokens = u.Get("output_tokens").Int()
	}
	readCost(u, rec)
}

func messagesEventType(ev *sse.Event) string {
	if ev.Event != "" {
		return ev.Event
	}
	return gjson.GetBytes(ev.Data, "type").Str
}

func (messagesOp) firstError(ev *sse.Event) *provider.Error {
	if messagesEventType(ev) == "error" {
		return provider.FromErrorBody(ev.Data)
	}
	return nil
}

func (messagesOp) forward(ex *exec, sw *sse.Writer, ev *sse.Event) bool {
	if ev.IsComment() {
		return ex.write(sw.Comment(ev.Comment))
	}
	if !ev.HasData {
		return false
	}
	typ := messagesEventType(ev)
	if ev.Event == "" { // Anthropic names every event; keep it that way
		ev = &sse.Event{Event: typ, Data: ev.Data, HasData: true}
	}
	if ex.write(sw.Event(ev)) {
		return true
	}
	switch typ {
	case "message_start":
		readMessagesUsage(gjson.GetBytes(ev.Data, "message.usage"), ex.rec, false)
	case "message_delta":
		u := gjson.GetBytes(ev.Data, "usage")
		readMessagesUsage(u, ex.rec, false)
		ex.rec.CompletionTokens = u.Get("output_tokens").Int()
		if gjson.GetBytes(ev.Data, "delta.stop_reason").Str != "" {
			ex.rec.FinishSeen = true
		}
	case "message_stop":
		ex.rec.Status = usage.StatusOK
		return true
	case "error":
		perr := provider.FromErrorBody(ev.Data)
		ex.partial(perr.Class, perr.Message)
		return true
	}
	return false
}

// complete: the stop reason arrived but message_stop didn't; send it.
func (messagesOp) complete(ex *exec, sw *sse.Writer) bool {
	if !ex.rec.FinishSeen {
		return false
	}
	_ = sw.Event(&sse.Event{Event: "message_stop", Data: []byte(`{"type":"message_stop"}`), HasData: true})
	return true
}

func (messagesOp) streamError(sw *sse.Writer, e *apierr.Error) error {
	return sw.Event(&sse.Event{Event: "error", Data: anthropicErrorJSON(e), HasData: true})
}

func (messagesOp) writeError(w http.ResponseWriter, e *apierr.Error) { WriteAnthropicError(w, e) }

// WriteAnthropicError writes e in Anthropic's error format:
//
//	{"type":"error","error":{"type":"invalid_request_error","message":"..."}}
func WriteAnthropicError(w http.ResponseWriter, e *apierr.Error) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	if e.RetryAfter > 0 {
		h.Set("Retry-After", strconv.Itoa(e.RetryAfter))
	}
	w.WriteHeader(e.Status)
	_, _ = w.Write(anthropicErrorJSON(e))
}

func anthropicErrorJSON(e *apierr.Error) []byte {
	typ := map[string]string{
		apierr.TypeInvalidRequest:    "invalid_request_error",
		apierr.TypeAuthentication:    "authentication_error",
		apierr.TypePermission:        "permission_error",
		apierr.TypeNotFound:          "not_found_error",
		apierr.TypeRateLimit:         "rate_limit_error",
		apierr.TypeInsufficientQuota: "billing_error",
		apierr.TypeTimeout:           "timeout_error",
	}[e.Type]
	if typ == "" {
		typ = "api_error"
	}
	b, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]string{"type": typ, "message": e.Message}})
	return b
}

// CountTokens handles POST /v1/messages/count_tokens with a local estimate
// (no upstream call). Clients use it for context-size hints.
func (h *Handler) CountTokens(w http.ResponseWriter, r *http.Request) {
	body, aerr := readBody(w, r, h.MaxBodyBytes)
	if aerr != nil {
		WriteAnthropicError(w, aerr)
		return
	}
	n := messagesOp{}.estimate(body) - int(gjson.GetBytes(body, "max_tokens").Int())
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]int{"input_tokens": max(n, 1)})
}
