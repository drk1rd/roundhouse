package proxy

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/reqctx"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// blockedReply checks a non-streaming reply against output guardrails. A
// blocked reply is not sent; the client gets an error instead (the tokens
// were still used, so the usage is kept).
func (ex *exec) blockedReply(body []byte) bool {
	g := ex.h.Guard
	info := reqctx.From(ex.r.Context())
	if g.Empty() || info.Internal {
		return false
	}
	res, err := g.CheckOutput(ex.r.Context(), info.Key.Name, ex.route.Alias, body)
	if err != nil || res.Blocked == nil {
		return false
	}
	ex.op.usage(body, ex.rec)
	ex.h.guardrailHit(res.Blocked.Name, "block_output", 1)
	msg := "The reply was blocked by the guardrail " + strconv.Quote(res.Blocked.Name)
	if res.Reason != "" {
		msg += ": " + res.Reason
	}
	ex.gatewayHeaders()
	e := apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest, "guardrail_blocked_output", msg+".")
	ex.op.writeError(ex.w, e)
	ex.rec.Status, ex.rec.HTTPStatus = usage.StatusError, e.Status
	ex.rec.ErrorClass, ex.rec.ErrorMessage = "guardrail_blocked_output", e.Message
	return true
}

// Judge asks a chat model on this gateway, for llm_judge guardrails. The
// call goes through the gateway under the same application (failover and
// cost accounting) but skips guardrails, limits and the model allow-list.
func (h *Handler) Judge(ctx context.Context, model, system, text string) (string, error) {
	body := []byte(`{"temperature":0,"max_tokens":5}`)
	body, _ = sjson.SetBytes(body, "model", model)
	body, _ = sjson.SetBytes(body, "messages.0.role", "system")
	body, _ = sjson.SetBytes(body, "messages.0.content", system)
	body, _ = sjson.SetBytes(body, "messages.1.role", "user")
	body, _ = sjson.SetBytes(body, "messages.1.content", text)
	info := reqctx.From(ctx)
	sub := &reqctx.Info{ID: reqctx.NewID(), TraceID: info.TraceID, Key: info.Key, Tags: info.Tags, Internal: true}
	ctx, cancel := context.WithTimeout(reqctx.With(ctx, sub), 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header = http.Header{"User-Agent": {"roundhouse-guardrail"}}
	req.RemoteAddr = "127.0.0.1:0"
	bw := &bufferWriter{header: http.Header{}, status: http.StatusOK}
	h.serve(bw, req, chatOp{})
	if bw.status != http.StatusOK {
		return "", errors.New("the judge model answered " + strconv.Itoa(bw.status) + ": " + gjson.GetBytes(bw.buf.Bytes(), "error.message").Str)
	}
	return strings.TrimSpace(gjson.GetBytes(bw.buf.Bytes(), "choices.0.message.content").Str), nil
}
