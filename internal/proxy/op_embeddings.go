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

// embeddingsOp is OpenAI /v1/embeddings. It never streams.
type embeddingsOp struct{}

func (embeddingsOp) name() string  { return "embeddings" }
func (embeddingsOp) streams() bool { return false }

func (embeddingsOp) supported(up router.Upstream) bool {
	_, ok := up.(router.Embedder)
	return ok
}

func (embeddingsOp) prepare(body []byte, model string, _ bool) ([]byte, error) {
	return sjson.SetBytes(body, "model", model)
}

func (embeddingsOp) call(ctx context.Context, up router.Upstream, body []byte, _ bool, key int) (*provider.Response, error) {
	return up.(router.Embedder).Embeddings(ctx, body, key)
}

// estimate counts the input text: a string, a list of strings, or token
// arrays.
func (embeddingsOp) estimate(body []byte) int {
	in := gjson.GetBytes(body, "input")
	if in.Type == gjson.String {
		return len(in.Str)/4 + 1
	}
	n := 0
	in.ForEach(func(_, v gjson.Result) bool {
		switch {
		case v.Type == gjson.String:
			n += len(v.Str)/4 + 1
		case v.IsArray():
			n += len(v.Array())
		default:
			n++ // a token id
		}
		return true
	})
	return n
}

func (embeddingsOp) bodyError(b []byte) *provider.Error {
	if isErrorChunk(b) {
		return provider.FromErrorBody(b)
	}
	return nil
}

func (embeddingsOp) usage(b []byte, rec *usage.Record) {
	u := gjson.GetBytes(b, "usage")
	rec.PromptTokens = u.Get("prompt_tokens").Int()
	if rec.PromptTokens == 0 {
		rec.PromptTokens = u.Get("total_tokens").Int()
	}
	readCost(u, rec)
}

func (embeddingsOp) firstError(*sse.Event) *provider.Error             { return nil }
func (embeddingsOp) forward(*exec, *sse.Writer, *sse.Event) bool       { return true }
func (embeddingsOp) complete(*exec, *sse.Writer) bool                  { return true }
func (embeddingsOp) streamError(*sse.Writer, *apierr.Error) error      { return nil }
func (embeddingsOp) writeError(w http.ResponseWriter, e *apierr.Error) { apierr.Write(w, e) }
