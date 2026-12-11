package server

import (
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

func TestTracingSpans(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })

	e := setup(t)
	e.up.Script("model-a", fu.Step{Status: 500, Body: fu.ErrorBody(500, "boom")})
	e.up.Script("model-b", fu.Step{Body: fu.Completion("ok")})
	const parent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	readBody(t, e.post(t, chatBody, "Traceparent", parent, "X-Gateway-Tags", "feature=x"))
	e.sink.last(t)

	spans := rec.Ended()
	var req sdktrace.ReadOnlySpan
	var attempts []sdktrace.ReadOnlySpan
	for _, s := range spans {
		switch {
		case s.Name() == "roundhouse chat":
			req = s
		case s.SpanKind() == trace.SpanKindClient:
			attempts = append(attempts, s)
		}
	}
	if req == nil || len(attempts) != 3 {
		t.Fatalf("spans: request=%v attempts=%d of %d", req != nil, len(attempts), len(spans))
	}
	if req.SpanContext().TraceID().String() != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("trace not continued from traceparent: %s", req.SpanContext().TraceID())
	}
	attrs := map[string]string{}
	for _, a := range req.Attributes() {
		attrs[string(a.Key)] = a.Value.String()
	}
	for k, want := range map[string]string{
		"roundhouse.model": "smart", "roundhouse.provider": "backup", "roundhouse.status": "ok",
		"roundhouse.attempts": "3", "roundhouse.key": "svc", "roundhouse.tag.feature": "x", "gen_ai.usage.input_tokens": "10",
	} {
		if attrs[k] != want {
			t.Errorf("%s = %q, want %q", k, attrs[k], want)
		}
	}
	for _, a := range attempts {
		if a.Parent().SpanID() != req.SpanContext().SpanID() {
			t.Error("attempt span is not a child of the request span")
		}
	}
	if attempts[0].Status().Code.String() != "Error" {
		t.Errorf("failed attempt status = %v", attempts[0].Status())
	}
	for _, s := range spans {
		for _, a := range s.Attributes() {
			if v := a.Value.String(); v == "k1" || v == "k2" || v == "kb" {
				t.Fatalf("a provider key leaked into span attribute %s", a.Key)
			}
		}
	}
}
