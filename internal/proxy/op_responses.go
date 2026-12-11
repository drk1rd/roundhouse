package proxy

import (
	"context"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/provider"
	"github.com/drk1rd/roundhouse/internal/router"
	"github.com/drk1rd/roundhouse/internal/sse"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// responsesOp is the OpenAI Responses API, passed through to providers that
// implement it. Stream events are named ("response.output_text.delta",
// ...); the stream ends with response.completed, response.incomplete or
// response.failed.
type responsesOp struct{}

func (responsesOp) name() string  { return "responses" }
func (responsesOp) streams() bool { return true }

func (responsesOp) supported(up router.Upstream) bool {
	_, ok := up.(router.ResponsesNative)
	return ok
}

func (responsesOp) prepare(body []byte, model string, _ bool) ([]byte, error) {
	return sjson.SetBytes(body, "model", model)
}

func (responsesOp) call(ctx context.Context, up router.Upstream, body []byte, stream bool, key int) (*provider.Response, error) {
	return up.(router.ResponsesNative).Responses(ctx, body, stream, key)
}

// estimate counts instructions plus input text (a string or a list of
// items with text content).
func (responsesOp) estimate(body []byte) int {
	chars := len(gjson.GetBytes(body, "instructions").Str)
	in := gjson.GetBytes(body, "input")
	if in.Type == gjson.String {
		chars += len(in.Str)
	} else {
		in.ForEach(func(_, item gjson.Result) bool {
			c := item.Get("content")
			if c.Type == gjson.String {
				chars += len(c.Str)
			} else {
				c.ForEach(func(_, part gjson.Result) bool {
					if t := part.Get("text"); t.Exists() {
						chars += len(t.Str)
					} else {
						chars += 4000 // image or file
					}
					return true
				})
			}
			chars += len(item.Get("output").Str) + len(item.Get("arguments").Str)
			return true
		})
	}
	return chars/4 + int(gjson.GetBytes(body, "max_output_tokens").Int())
}

func (responsesOp) bodyError(b []byte) *provider.Error {
	if isErrorChunk(b) || gjson.GetBytes(b, "status").Str == "failed" {
		return responsesFailure(gjson.ParseBytes(b))
	}
	return nil
}

func (responsesOp) usage(b []byte, rec *usage.Record) {
	readResponsesUsage(gjson.GetBytes(b, "usage"), rec)
}

func (responsesOp) firstError(ev *sse.Event) *provider.Error {
	if ev.Event == "error" || gjson.GetBytes(ev.Data, "type").Str == "error" {
		return provider.FromErrorBody(wrapError(ev.Data))
	}
	return nil
}

func (responsesOp) forward(ex *exec, sw *sse.Writer, ev *sse.Event) bool {
	if ev.IsComment() {
		return ex.write(sw.Comment(ev.Comment))
	}
	if !ev.HasData {
		return false
	}
	typ := ev.Event
	if typ == "" {
		typ = gjson.GetBytes(ev.Data, "type").Str
	}
	if ex.write(sw.Event(ev)) {
		return true
	}
	switch typ {
	case "response.completed", "response.incomplete":
		readResponsesUsage(gjson.GetBytes(ev.Data, "response.usage"), ex.rec)
		ex.rec.FinishSeen = true
		ex.rec.Status = usage.StatusOK
		return true
	case "response.failed":
		readResponsesUsage(gjson.GetBytes(ev.Data, "response.usage"), ex.rec)
		perr := responsesFailure(gjson.GetBytes(ev.Data, "response"))
		ex.partial(perr.Class, perr.Message)
		return true
	case "error":
		perr := provider.FromErrorBody(wrapError(ev.Data))
		ex.partial(perr.Class, perr.Message)
		return true
	}
	return false
}

func (responsesOp) complete(ex *exec, _ *sse.Writer) bool { return ex.rec.FinishSeen }

func (responsesOp) streamError(sw *sse.Writer, e *apierr.Error) error {
	b, _ := sjson.SetBytes([]byte(`{"type":"error"}`), "code", derefCode(e))
	b, _ = sjson.SetBytes(b, "message", e.Message)
	return sw.Event(&sse.Event{Event: "error", Data: b, HasData: true})
}

func (responsesOp) writeError(w http.ResponseWriter, e *apierr.Error) { apierr.Write(w, e) }

func readResponsesUsage(u gjson.Result, rec *usage.Record) {
	if !u.IsObject() {
		return
	}
	rec.PromptTokens = u.Get("input_tokens").Int()
	rec.CompletionTokens = u.Get("output_tokens").Int()
	rec.CachedTokens = u.Get("input_tokens_details.cached_tokens").Int()
	rec.ReasoningTokens = u.Get("output_tokens_details.reasoning_tokens").Int()
	readCost(u, rec)
}

// responsesFailure classifies a failed response object.
func responsesFailure(r gjson.Result) *provider.Error {
	msg := r.Get("error.message").Str
	code := r.Get("error.code").Str
	if msg == "" {
		msg = "the response failed"
	}
	status := http.StatusBadGateway
	switch {
	case strings.Contains(code, "rate_limit"):
		status = http.StatusTooManyRequests
	case code == "invalid_prompt" || strings.Contains(code, "invalid"):
		status = http.StatusBadRequest
	}
	return &provider.Error{Class: provider.Classify(status, code, msg), Status: status, Code: code, Message: msg}
}

// wrapError turns a Responses "error" event ({"type":"error","code":..,
// "message":..}) into an {"error":{...}} body for classification.
func wrapError(data []byte) []byte {
	if gjson.GetBytes(data, "error").Exists() {
		return data
	}
	b, _ := sjson.SetRawBytes([]byte(`{}`), "error", data)
	return b
}

func derefCode(e *apierr.Error) string {
	if e.Code == nil {
		return ""
	}
	return *e.Code
}
