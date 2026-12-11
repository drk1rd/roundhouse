package proxy

import (
	"context"
	"net/http"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/provider"
	"github.com/drk1rd/roundhouse/internal/router"
	"github.com/drk1rd/roundhouse/internal/sse"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// chatOp is OpenAI /v1/chat/completions.
type chatOp struct{}

func (chatOp) name() string                   { return "chat" }
func (chatOp) streams() bool                  { return true }
func (chatOp) supported(router.Upstream) bool { return true }

// prepare sets the model and, for streams, asks for usage in the last chunk.
func (chatOp) prepare(body []byte, model string, stream bool) ([]byte, error) {
	b, err := sjson.SetBytes(body, "model", model)
	if err != nil {
		return nil, err
	}
	if stream {
		b, err = sjson.SetBytes(b, "stream_options.include_usage", true)
	}
	return b, err
}

func (chatOp) call(ctx context.Context, up router.Upstream, body []byte, stream bool, key int) (*provider.Response, error) {
	return up.Chat(ctx, body, stream, key)
}

func (chatOp) estimate(body []byte) int { return estimateTokens(body) }

func (chatOp) bodyError(b []byte) *provider.Error {
	if isErrorChunk(b) {
		return provider.FromErrorBody(b)
	}
	return nil
}

func (chatOp) usage(b []byte, rec *usage.Record) { readChatUsage(gjson.GetBytes(b, "usage"), rec) }

func (chatOp) firstError(ev *sse.Event) *provider.Error {
	if !isDone(ev.Data) && isErrorChunk(ev.Data) {
		return provider.FromErrorBody(ev.Data)
	}
	return nil
}

// forward writes one chunk, tracking usage and the finish reason.
func (chatOp) forward(ex *exec, sw *sse.Writer, ev *sse.Event) bool {
	if ev.IsComment() {
		return ex.write(sw.Comment(ev.Comment))
	}
	if !ev.HasData {
		return false
	}
	data := ev.Data
	if isDone(data) {
		ex.write(sw.Data(data))
		ex.rec.Status = usage.StatusOK
		return true
	}
	if isErrorChunk(data) {
		perr := provider.FromErrorBody(data)
		ex.write(sw.Data(data))
		ex.partial(perr.Class, perr.Message)
		return true
	}
	if u := gjson.GetBytes(data, "usage"); u.IsObject() {
		readChatUsage(u, ex.rec)
		if !ex.wantUsage {
			// We added include_usage; hide the result from a client that
			// didn't ask for it.
			if ch := gjson.GetBytes(data, "choices"); !ch.IsArray() || len(ch.Array()) == 0 {
				return false
			}
			if b, err := sjson.DeleteBytes(data, "usage"); err == nil {
				data = b
			}
		}
	}
	gjson.GetBytes(data, "choices.#.finish_reason").ForEach(func(_, v gjson.Result) bool {
		if v.Type == gjson.String && v.Str != "" {
			ex.rec.FinishSeen = true
		}
		return true
	})
	if ev.Event != "" || ev.ID != "" {
		return ex.write(sw.Event(&sse.Event{Event: ev.Event, ID: ev.ID, Data: data, HasData: true}))
	}
	return ex.write(sw.Data(data))
}

// complete: some upstreams omit [DONE]; if a finish reason arrived, the
// reply was whole, so finish it for them.
func (chatOp) complete(ex *exec, sw *sse.Writer) bool {
	if !ex.rec.FinishSeen {
		return false
	}
	_ = sw.Data([]byte("[DONE]"))
	return true
}

func (chatOp) streamError(sw *sse.Writer, e *apierr.Error) error { return sw.Data(e.JSON()) }

func (chatOp) writeError(w http.ResponseWriter, e *apierr.Error) { apierr.Write(w, e) }

// readChatUsage reads an OpenAI chat usage object.
func readChatUsage(u gjson.Result, rec *usage.Record) {
	if !u.IsObject() {
		return
	}
	rec.PromptTokens = u.Get("prompt_tokens").Int()
	rec.CompletionTokens = u.Get("completion_tokens").Int()
	rec.CachedTokens = u.Get("prompt_tokens_details.cached_tokens").Int()
	rec.ReasoningTokens = u.Get("completion_tokens_details.reasoning_tokens").Int()
	readCost(u, rec)
}

func readCost(u gjson.Result, rec *usage.Record) {
	if c := u.Get("cost"); c.Type == gjson.Number {
		rec.CostUSD = c.Float()
		rec.CostSource = "provider"
	}
}

func isDone(data []byte) bool { return string(data) == "[DONE]" }

// isErrorChunk reports an error object in a chunk or body. OpenRouter's
// mid-stream errors also carry choices with finish_reason "error", so the
// presence of choices doesn't rule it out.
func isErrorChunk(data []byte) bool {
	e := gjson.GetBytes(data, "error")
	return e.Exists() && e.Type != gjson.Null
}
