package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/tidwall/gjson"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/provider"
	"github.com/drk1rd/roundhouse/internal/router"
	"github.com/drk1rd/roundhouse/internal/sse"
	"github.com/drk1rd/roundhouse/internal/tracing"
	"github.com/drk1rd/roundhouse/internal/usage"
)

var (
	errTTFT = errors.New("no first token before the TTFT timeout")
	errIdle = errors.New("stream idle longer than the idle timeout")
)

// exec is the state of one request's attempt loop.
type exec struct {
	h         *Handler
	op        op
	w         http.ResponseWriter
	r         *http.Request
	route     *router.Route
	body      []byte
	rec       *usage.Record
	start     time.Time
	wantUsage bool // chat: the client asked for stream usage itself
	ov        overrides

	attempts  int           // upstream calls made (skipped targets don't count)
	aStart    time.Time     // start of the current attempt
	firstByte time.Duration // current attempt: TTFT (stream) or full latency
	okBody    []byte        // the successful non-stream body, for the cache
}

// attempt makes one upstream call. done means a response (success, or a
// committed stream) went to the client and the loop must stop.
func (ex *exec) attempt(ctx context.Context, t router.Target, key int, body []byte) (done bool, perr *provider.Error) {
	ex.aStart = time.Now()
	ex.firstByte = 0
	att := usage.Attempt{Provider: t.Upstream.Name(), Model: t.Model, Key: t.Upstream.Keys().Label(key)}
	defer func() {
		att.LatencyMS = time.Since(ex.aStart).Milliseconds()
		if perr != nil {
			att.Class = string(perr.Class)
		}
		ex.rec.Attempts = append(ex.rec.Attempts, att)
	}()

	ctx, span := tracing.Tracer().Start(ctx, "upstream "+t.Upstream.Name(), trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("roundhouse.provider", t.Upstream.Name()),
			attribute.String("roundhouse.upstream_model", t.Model),
			attribute.String("roundhouse.provider_key", att.Key),
		))
	defer func() { endAttemptSpan(span, &att, perr) }()

	actx, acancel := context.WithCancelCause(ctx)
	defer acancel(nil)
	var ttft *time.Timer
	if ex.rec.Stream {
		ttft = time.AfterFunc(ex.route.Model.Timeouts.TTFT.D(), func() { acancel(errTTFT) })
		defer ttft.Stop()
	}

	resp, err := ex.op.call(actx, t.Upstream, body, ex.rec.Stream, key)
	if err != nil {
		var perr *provider.Error
		if errors.As(err, &perr) { // the adapter already classified it
			return false, perr
		}
		return false, ex.transportErr(actx, err)
	}
	defer resp.Body.Close()
	att.Status = resp.StatusCode

	if !resp.OK() {
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		if err != nil && actx.Err() != nil {
			return false, ex.transportErr(actx, err)
		}
		return false, provider.FromResponse(resp.StatusCode, resp.Header, b)
	}
	ex.setRoute(t, key)
	if !ex.rec.Stream {
		return ex.finishJSON(actx, resp)
	}
	return ex.finishStream(actx, acancel, ttft, resp)
}

func (ex *exec) setRoute(t router.Target, key int) {
	ex.rec.Provider = t.Upstream.Name()
	ex.rec.UpstreamModel = t.Model
	ex.rec.ProviderKey = t.Upstream.Keys().Label(key)
}

func (ex *exec) finishJSON(ctx context.Context, resp *provider.Response) (bool, *provider.Error) {
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody+1))
	if err != nil {
		return false, ex.transportErr(ctx, err)
	}
	if len(b) > maxResponseBody {
		return false, &provider.Error{Class: provider.ClassUpstream5xx, Status: resp.StatusCode,
			Message: "upstream response larger than " + strconv.Itoa(maxResponseBody) + " bytes"}
	}
	if !gjson.ValidBytes(b) {
		return false, &provider.Error{Class: provider.ClassUpstream5xx, Status: resp.StatusCode,
			Message: "upstream returned a non-JSON body for a non-streaming request"}
	}
	// Some providers report failures as an error object with a 2xx status.
	if perr := ex.op.bodyError(b); perr != nil {
		return false, perr
	}
	ex.firstByte = time.Since(ex.aStart)
	ex.op.usage(b, ex.rec)

	h := ex.w.Header()
	h.Set("Content-Type", "application/json")
	ex.gatewayHeaders()
	if ex.rec.CostSource == "provider" {
		h.Set("X-Gateway-Cost-USD", strconv.FormatFloat(ex.rec.CostUSD, 'f', -1, 64))
	}
	ex.w.WriteHeader(http.StatusOK)
	_, _ = ex.w.Write(b)
	ex.okBody = b
	ex.rec.Status, ex.rec.HTTPStatus = usage.StatusOK, http.StatusOK
	return true, nil
}

// finishStream reads up to the first real event before writing anything, so
// a failure there can still fail over invisibly. That first event is the
// commit point; after it, failures end the stream with an error event.
func (ex *exec) finishStream(ctx context.Context, cancel context.CancelCauseFunc, ttft *time.Timer, resp *provider.Response) (bool, *provider.Error) {
	var first *sse.Event
	for first == nil {
		ev, err := resp.Events.Next()
		if errors.Is(err, io.EOF) {
			return false, &provider.Error{Class: provider.ClassUpstream5xx, Status: resp.StatusCode,
				Message: "upstream closed the stream before sending any event"}
		}
		if err != nil {
			var perr *provider.Error
			if errors.As(err, &perr) {
				return false, perr
			}
			return false, ex.transportErr(ctx, err)
		}
		if ev.HasData {
			first = ev
		}
		// Comments (keep-alives such as ": OPENROUTER PROCESSING") before the
		// commit point are dropped: we haven't chosen this upstream yet.
	}
	if perr := ex.op.firstError(first); perr != nil {
		return false, perr
	}

	// Commit.
	ttft.Stop()
	ex.rec.TTFT = time.Since(ex.start)
	ex.firstByte = time.Since(ex.aStart)
	idleD := ex.route.Model.Timeouts.Idle.D()
	idle := time.AfterFunc(idleD, func() { cancel(errIdle) })
	defer idle.Stop()

	h := ex.w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	ex.gatewayHeaders()
	ex.w.WriteHeader(http.StatusOK)
	ex.rec.HTTPStatus = http.StatusOK
	sw := sse.NewWriter(ex.w)

	ev := first
	for {
		if stop := ex.op.forward(ex, sw, ev); stop {
			return true, nil
		}
		var err error
		ev, err = resp.Events.Next()
		if err != nil {
			ex.endStream(ctx, sw, err)
			return true, nil
		}
		idle.Reset(idleD)
	}
}

// write reports true (stop) if the client is gone.
func (ex *exec) write(err error) bool {
	if err != nil {
		ex.cancelled()
		return true
	}
	return false
}

// endStream handles the upstream stream ending without its end marker.
func (ex *exec) endStream(ctx context.Context, sw *sse.Writer, err error) {
	if ex.r.Context().Err() != nil {
		ex.cancelled()
		return
	}
	if errors.Is(err, io.EOF) && ex.op.complete(ex, sw) {
		ex.rec.Status = usage.StatusOK
		return
	}
	msg := "upstream stream ended early"
	class := provider.ClassUpstream5xx
	if !errors.Is(err, io.EOF) {
		var perr *provider.Error
		if !errors.As(err, &perr) {
			perr = ex.transportErr(ctx, err)
		}
		msg, class = perr.Message, perr.Class
	}
	e := apierr.New(http.StatusBadGateway, apierr.TypeUpstream, "stream_interrupted",
		"The upstream stream failed after it started: "+msg)
	_ = ex.op.streamError(sw, e)
	ex.partial(class, msg)
}

func (ex *exec) partial(class provider.Class, msg string) {
	ex.rec.Status = usage.StatusPartial
	ex.rec.ErrorClass = string(class)
	ex.rec.ErrorMessage = msg
}

func (ex *exec) cancelled() {
	ex.rec.Status = usage.StatusCancelled
	ex.rec.ErrorClass = string(provider.ClassCancelled)
	ex.rec.ErrorMessage = "client closed the connection"
	if ex.rec.HTTPStatus == 0 {
		ex.rec.HTTPStatus = 499
	}
}

// transportErr classifies an error from sending or reading an upstream call.
func (ex *exec) transportErr(ctx context.Context, err error) *provider.Error {
	if ex.r.Context().Err() != nil {
		return &provider.Error{Class: provider.ClassCancelled, Message: "client closed the connection"}
	}
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, errTTFT), errors.Is(cause, errIdle):
		return &provider.Error{Class: provider.ClassTimeout, Message: cause.Error()}
	case errors.Is(cause, context.DeadlineExceeded):
		return &provider.Error{Class: provider.ClassTimeout, Message: "request exceeded its total timeout"}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &provider.Error{Class: provider.ClassTimeout, Message: err.Error()}
	}
	if errors.Is(err, sse.ErrLineTooLong) {
		return &provider.Error{Class: provider.ClassUpstream5xx, Message: err.Error()}
	}
	return &provider.Error{Class: provider.ClassNetwork, Message: err.Error()}
}

// failUpstream turns the last upstream failure into the client's error.
func (ex *exec) failUpstream(p *provider.Error) {
	n := ex.attempts
	suffix := fmt.Sprintf(" (%d attempt%s)", n, plural(n))
	var e *apierr.Error
	switch p.Class {
	case provider.ClassBadRequest, provider.ClassContentFilter:
		status := p.Status
		if status < 400 || status > 499 {
			status = http.StatusBadRequest
		}
		code := p.Code
		if _, err := strconv.Atoi(code); err == nil {
			code = ""
		}
		if p.Class == provider.ClassContentFilter {
			code = "content_filter"
		}
		e = apierr.New(status, apierr.TypeInvalidRequest, code, p.Message)
	case provider.ClassContextLength:
		e = apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest, "context_length_exceeded", p.Message).WithParam("messages")
	case provider.ClassRateLimited:
		e = apierr.New(http.StatusTooManyRequests, apierr.TypeRateLimit, "upstream_rate_limited",
			"Every upstream key for this model is rate limited."+suffix)
		e.RetryAfter = int(math.Ceil(p.RetryAfter.Seconds()))
	case provider.ClassAuth, provider.ClassPayment:
		e = apierr.New(http.StatusBadGateway, apierr.TypeUpstream, "upstream_credentials_failed",
			"The upstream provider rejected every configured key for this model."+suffix)
	case provider.ClassTimeout:
		e = apierr.New(http.StatusGatewayTimeout, apierr.TypeTimeout, "upstream_timeout", "Upstream timed out: "+p.Message+suffix)
	default:
		e = apierr.New(http.StatusBadGateway, apierr.TypeUpstream, "upstream_unavailable", "Upstream failed: "+p.Message+suffix)
	}
	ex.fail(e, string(p.Class))
	ex.rec.ErrorMessage = p.Message
}

func (ex *exec) fail(e *apierr.Error, class string) {
	ex.gatewayHeaders()
	ex.op.writeError(ex.w, e)
	ex.rec.Status = usage.StatusError
	ex.rec.HTTPStatus = e.Status
	ex.rec.ErrorClass = class
	ex.rec.ErrorMessage = e.Message
}

func (ex *exec) gatewayHeaders() {
	h := ex.w.Header()
	if ex.rec.Provider != "" {
		h.Set("X-Gateway-Provider", ex.rec.Provider)
		h.Set("X-Gateway-Upstream-Model", ex.rec.UpstreamModel)
	}
	h.Set("X-Gateway-Attempts", strconv.Itoa(ex.attempts))
}
