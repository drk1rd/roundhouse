package proxy

import (
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/drk1rd/roundhouse/internal/provider"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// endRequestSpan records the outcome of a request. Prompt and response
// content is never put on spans.
func endRequestSpan(span trace.Span, r *usage.Record) {
	if !span.IsRecording() {
		return
	}
	for _, a := range r.Attempts {
		if a.Skipped != "" {
			span.AddEvent("target skipped", trace.WithAttributes(
				attribute.String("roundhouse.provider", a.Provider),
				attribute.String("roundhouse.upstream_model", a.Model),
				attribute.String("roundhouse.reason", a.Skipped)))
		}
	}
	span.SetAttributes(
		attribute.String("roundhouse.request_id", r.ID),
		attribute.String("roundhouse.endpoint", r.Endpoint),
		attribute.String("roundhouse.key", r.VirtualKey),
		attribute.String("roundhouse.model", r.RequestedModel),
		attribute.String("roundhouse.route", r.Route),
		attribute.String("roundhouse.provider", r.Provider),
		attribute.String("roundhouse.upstream_model", r.UpstreamModel),
		attribute.String("roundhouse.status", string(r.Status)),
		attribute.Int("http.response.status_code", r.HTTPStatus),
		attribute.Bool("roundhouse.stream", r.Stream),
		attribute.Bool("roundhouse.cache_hit", r.CacheHit),
		attribute.Int("roundhouse.attempts", r.Calls),
		attribute.Int64("gen_ai.usage.input_tokens", r.PromptTokens),
		attribute.Int64("gen_ai.usage.output_tokens", r.CompletionTokens),
		attribute.Float64("roundhouse.cost_usd", r.CostUSD),
	)
	if r.Stream && r.TTFT > 0 {
		span.SetAttributes(attribute.Float64("roundhouse.ttft_ms", float64(r.TTFT.Microseconds())/1000))
	}
	for k, v := range r.Tags {
		span.SetAttributes(attribute.String("roundhouse.tag."+k, v))
	}
	if r.Status != usage.StatusOK && r.Status != usage.StatusCancelled {
		span.SetStatus(codes.Error, r.ErrorClass+": "+r.ErrorMessage)
	}
}

func endAttemptSpan(span trace.Span, a *usage.Attempt, perr *provider.Error) {
	if a.Status > 0 {
		span.SetAttributes(attribute.Int("http.response.status_code", a.Status))
	}
	if perr != nil {
		span.SetAttributes(attribute.String("roundhouse.error_class", string(perr.Class)))
		span.SetStatus(codes.Error, string(perr.Class)+": "+perr.Message)
	}
	span.End()
}
