// Package proxy serves the client-facing model APIs: OpenAI chat
// completions, embeddings and Responses, and Anthropic Messages. Each
// endpoint is an op; authentication, limits, budgets, failover, streaming
// and usage recording are shared.
package proxy

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/budget"
	"github.com/drk1rd/roundhouse/internal/cache"
	"github.com/drk1rd/roundhouse/internal/guardrails"
	"github.com/drk1rd/roundhouse/internal/health"
	"github.com/drk1rd/roundhouse/internal/pricing"
	"github.com/drk1rd/roundhouse/internal/ratelimit"
	"github.com/drk1rd/roundhouse/internal/reqctx"
	"github.com/drk1rd/roundhouse/internal/router"
	"github.com/drk1rd/roundhouse/internal/tracing"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// Limits on what is read from an upstream.
const (
	maxErrorBody    = 1 << 20
	maxResponseBody = 64 << 20
)

// Handler serves the model endpoints.
type Handler struct {
	Router       *router.Router
	Health       *health.Registry
	Prices       *pricing.Catalog
	Sink         usage.Sink
	Limits       ratelimit.Limiter
	Budgets      *budget.Tracker
	Log          *slog.Logger
	MaxBodyBytes int64
	RetryBackoff time.Duration
	Cache        cache.Store     // nil: caching off everywhere
	Guard        *guardrails.Set // nil or empty: no guardrails
	OnGuardrail  func(rule, action string)
	Payloads     *PayloadPolicy // nil: request and response bodies are not stored
	Retries      *RetryBudget   // nil: no retry budget
}

// ChatCompletions handles POST /v1/chat/completions.
func (h *Handler) ChatCompletions(w http.ResponseWriter, r *http.Request) { h.serve(w, r, chatOp{}) }

// Embeddings handles POST /v1/embeddings.
func (h *Handler) Embeddings(w http.ResponseWriter, r *http.Request) { h.serve(w, r, embeddingsOp{}) }

// Messages handles POST /v1/messages (Anthropic format).
func (h *Handler) Messages(w http.ResponseWriter, r *http.Request) {
	reqctx.From(r.Context()).AnthropicBeta = r.Header.Get("Anthropic-Beta")
	h.serve(w, r, messagesOp{})
}

// Responses handles POST /v1/responses (OpenAI Responses API, passed through).
func (h *Handler) Responses(w http.ResponseWriter, r *http.Request) { h.serve(w, r, responsesOp{}) }

func (h *Handler) serve(w http.ResponseWriter, r *http.Request, o op) {
	start := time.Now()
	info := reqctx.From(r.Context())

	// A request span, continuing the client's trace if it sent traceparent.
	ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
	ctx, span := tracing.Tracer().Start(ctx, "roundhouse "+o.name(), trace.WithSpanKind(trace.SpanKindServer))
	defer span.End()
	r = r.WithContext(ctx)

	body, aerr := readBody(w, r, h.MaxBodyBytes)
	if aerr != nil {
		o.writeError(w, aerr)
		return
	}
	model := gjson.GetBytes(body, "model")
	if model.Type != gjson.String || model.Str == "" {
		o.writeError(w, apierr.BadRequest("`model` is required and must be a string.").WithParam("model"))
		return
	}
	if !info.Key.AllowsModel(model.Str) {
		o.writeError(w, apierr.New(http.StatusForbidden, apierr.TypePermission, "model_not_allowed",
			"This API key is not allowed to use the model `"+model.Str+"`.").WithParam("model"))
		return
	}
	route, ok := h.Router.Resolve(model.Str)
	if !ok {
		o.writeError(w, apierr.ModelNotFound(model.Str))
		return
	}
	ov, aerr := routingOverrides(r, info.Key, route)
	if aerr != nil {
		o.writeError(w, aerr)
		return
	}

	rec := &usage.Record{
		ID:             info.ID,
		TraceID:        info.TraceID,
		CreatedAt:      start,
		VirtualKey:     info.Key.Name,
		Tags:           info.Tags,
		RequestedModel: model.Str,
		Route:          route.Alias,
		Endpoint:       o.name(),
		Stream:         o.streams() && gjson.GetBytes(body, "stream").Bool(),
		ClientIP:       clientIP(r),
		UserAgent:      r.UserAgent(),
	}
	defer func() { endRequestSpan(span, rec) }() // every path below, refusals and cache hits included

	// Payload logging: keep a copy of what the client receives. The request
	// body is attached after guardrails, so redacted text is what is stored
	// and a blocked request's text is not stored at all.
	storePayload := h.Payloads.applies(info.Key.Name, route.Alias)
	if storePayload {
		w = &captureWriter{ResponseWriter: w, max: h.Payloads.MaxBytes}
		rec.Payload = &usage.Payload{}
	}

	// Guardrails run before limits and budgets: a blocked request costs nothing.
	if !h.Guard.Empty() {
		res, err := h.Guard.Apply(info.Key.Name, route.Alias, body)
		if err == nil && res.Blocked != nil {
			h.guardrailHit(res.Blocked.Name, "block", 1)
			h.refuse(w, o, rec, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest, "guardrail_blocked",
				"This request was blocked by the guardrail "+strconv.Quote(res.Blocked.Name)+"."), "guardrail_blocked")
			return
		}
		if err == nil && len(res.Redactions) > 0 {
			body = res.Body
			w.Header().Set("X-Gateway-Guardrails", "redacted: "+guardrails.Summary(res.Redactions))
			for k, n := range res.Redactions {
				h.guardrailHit(strings.SplitN(k, "/", 2)[0], "redact", n)
			}
		}
	}
	if storePayload {
		rec.Payload.Request, rec.Payload.RequestTruncated = capped(body, h.Payloads.MaxBytes)
	}
	ex := &exec{
		h: h, op: o, w: w, r: r, route: route, body: body, rec: rec, start: start, ov: ov,
		wantUsage: gjson.GetBytes(body, "stream_options.include_usage").Bool(),
	}

	// Budget first, so a refused request doesn't use up rate limit.
	lim := info.Key.Limits
	if v := h.Budgets.Check(info.Key); !v.OK {
		e := apierr.New(http.StatusTooManyRequests, apierr.TypeInsufficientQuota, "budget_exceeded", v.Message)
		e.RetryAfter = ceilSeconds(v.RetryAfter)
		h.refuse(w, o, rec, e, "budget_exceeded")
		return
	} else if v.Warning != "" {
		w.Header().Set("X-Gateway-Budget-Warning", "This API key's "+v.Warning)
	}
	est := 0
	if lim.TPM > 0 {
		est = o.estimate(body)
	}
	d := h.Limits.Admit(info.Key.Name, lim.RPM, lim.TPM, est)
	setRateHeaders(w.Header(), lim, d)
	if !d.OK {
		what := fmt.Sprintf("%d requests per minute", lim.RPM)
		if d.Reason == "tpm" {
			what = fmt.Sprintf("%d tokens per minute", lim.TPM)
		}
		e := apierr.New(http.StatusTooManyRequests, apierr.TypeRateLimit, "rate_limit_exceeded",
			"Rate limit reached for this API key: "+what+". Try again later.")
		e.RetryAfter = ceilSeconds(d.RetryAfter)
		h.refuse(w, o, rec, e, "rate_limited_"+d.Reason)
		return
	}

	ckey, cmode, hit := h.cacheLookup(r, o, route, rec, body)
	switch cmode {
	case cacheHit:
		if lim.TPM > 0 {
			h.Limits.Settle(info.Key.Name, lim.TPM, -est) // no tokens used
		}
		h.serveCached(w, rec, hit)
		return
	case cacheMiss:
		w.Header().Set("X-Gateway-Cache", "miss")
	case cacheRefresh:
		w.Header().Set("X-Gateway-Cache", "refresh")
	}

	ex.run()
	if cmode == cacheMiss || cmode == cacheRefresh {
		h.cacheStore(r, route, rec, ex.okBody, ckey)
	}
	if lim.TPM > 0 {
		h.Limits.Settle(info.Key.Name, lim.TPM, int(rec.PromptTokens+rec.CompletionTokens)-est)
	}
	rec.Calls = ex.attempts
	rec.Latency = time.Since(start)
	if rec.CostSource == "" && rec.Provider != "" && rec.PromptTokens+rec.CompletionTokens > 0 {
		if c, ok := h.Prices.Cost(rec.Provider, rec.UpstreamModel, rec.PromptTokens, rec.CompletionTokens, rec.CachedTokens); ok {
			rec.CostUSD, rec.CostSource = c, "catalog"
		}
	}
	h.record(w, rec)
}

func (h *Handler) guardrailHit(rule, action string, n int) {
	if h.OnGuardrail != nil {
		for range n {
			h.OnGuardrail(rule, action)
		}
	}
}

// refuse answers with e before any upstream call, and records the refusal
// so operators can see which applications hit their limits.
func (h *Handler) refuse(w http.ResponseWriter, o op, rec *usage.Record, e *apierr.Error, class string) {
	o.writeError(w, e)
	rec.Status, rec.HTTPStatus = usage.StatusError, e.Status
	rec.ErrorClass, rec.ErrorMessage = class, e.Message
	rec.Latency = time.Since(rec.CreatedAt)
	h.record(w, rec)
}

// setRateHeaders sets OpenAI-style x-ratelimit-* headers for limits in use.
func setRateHeaders(h http.Header, l auth.Limits, d ratelimit.Decision) {
	if l.RPM > 0 {
		h.Set("X-Ratelimit-Limit-Requests", strconv.Itoa(l.RPM))
		h.Set("X-Ratelimit-Remaining-Requests", strconv.Itoa(max(d.RemainingRequests, 0)))
	}
	if l.TPM > 0 {
		h.Set("X-Ratelimit-Limit-Tokens", strconv.Itoa(l.TPM))
		h.Set("X-Ratelimit-Remaining-Tokens", strconv.Itoa(max(d.RemainingTokens, 0)))
	}
}

func ceilSeconds(d time.Duration) int { return int(math.Ceil(d.Seconds())) }

func readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, *apierr.Error) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, apierr.New(http.StatusRequestEntityTooLarge, apierr.TypeInvalidRequest, "request_too_large",
				"Request body is larger than "+strconv.FormatInt(limit, 10)+" bytes.")
		}
		return nil, apierr.BadRequest("Could not read the request body.")
	}
	if !gjson.ValidBytes(b) || !gjson.ParseBytes(b).IsObject() {
		return nil, apierr.BadRequest("Request body must be a JSON object.")
	}
	return b, nil
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
