// Package openai serves the OpenAI-compatible API: /v1/chat/completions and
// /v1/models.
package openai

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/budget"
	"github.com/drk1rd/roundhouse/internal/health"
	"github.com/drk1rd/roundhouse/internal/pricing"
	"github.com/drk1rd/roundhouse/internal/provider"
	"github.com/drk1rd/roundhouse/internal/ratelimit"
	"github.com/drk1rd/roundhouse/internal/reqctx"
	"github.com/drk1rd/roundhouse/internal/router"
	"github.com/drk1rd/roundhouse/internal/sse"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// Limits on what is read from an upstream.
const (
	maxErrorBody    = 1 << 20
	maxResponseBody = 64 << 20
)

var (
	errTTFT = errors.New("no first token before the TTFT timeout")
	errIdle = errors.New("stream idle longer than the idle timeout")
)

// Handler serves the OpenAI-compatible endpoints.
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
}

// ChatCompletions handles POST /v1/chat/completions.
func (h *Handler) ChatCompletions(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	info := reqctx.From(r.Context())

	body, aerr := readBody(w, r, h.MaxBodyBytes)
	if aerr != nil {
		apierr.Write(w, aerr)
		return
	}
	model := gjson.GetBytes(body, "model")
	if model.Type != gjson.String || model.Str == "" {
		apierr.Write(w, apierr.BadRequest("`model` is required and must be a string.").WithParam("model"))
		return
	}
	if !info.Key.AllowsModel(model.Str) {
		apierr.Write(w, apierr.New(http.StatusForbidden, apierr.TypePermission, "model_not_allowed",
			"This API key is not allowed to use the model `"+model.Str+"`.").WithParam("model"))
		return
	}
	route, ok := h.Router.Resolve(model.Str)
	if !ok {
		apierr.Write(w, apierr.ModelNotFound(model.Str))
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
		Stream:         gjson.GetBytes(body, "stream").Bool(),
		ClientIP:       clientIP(r),
		UserAgent:      r.UserAgent(),
	}
	ex := &exec{
		h: h, w: w, r: r, route: route, body: body, rec: rec, start: start,
		wantUsage: gjson.GetBytes(body, "stream_options.include_usage").Bool(),
	}

	// Budget first, so a refused request doesn't use up rate limit.
	lim := info.Key.Limits
	if v := h.Budgets.Check(info.Key); !v.OK {
		e := apierr.New(http.StatusTooManyRequests, apierr.TypeInsufficientQuota, "budget_exceeded", v.Message)
		e.RetryAfter = ceilSeconds(v.RetryAfter)
		h.refuse(w, rec, e, "budget_exceeded")
		return
	} else if v.Warning != "" {
		w.Header().Set("X-Gateway-Budget-Warning", "This API key's "+v.Warning)
	}
	est := 0
	if lim.TPM > 0 {
		est = estimateTokens(body)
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
		h.refuse(w, rec, e, "rate_limited_"+d.Reason)
		return
	}

	ex.run()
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
	h.Sink.Record(rec)
}

// refuse answers with e before any upstream call, and records the refusal
// so operators can see which applications hit their limits.
func (h *Handler) refuse(w http.ResponseWriter, rec *usage.Record, e *apierr.Error, class string) {
	apierr.Write(w, e)
	rec.Status, rec.HTTPStatus = usage.StatusError, e.Status
	rec.ErrorClass, rec.ErrorMessage = class, e.Message
	rec.Latency = time.Since(rec.CreatedAt)
	h.Sink.Record(rec)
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

// exec is the state of one request's attempt loop.
type exec struct {
	h         *Handler
	w         http.ResponseWriter
	r         *http.Request
	route     *router.Route
	body      []byte
	rec       *usage.Record
	start     time.Time
	wantUsage bool

	attempts  int           // upstream calls made (skipped targets don't count)
	aStart    time.Time     // start of the current attempt
	firstByte time.Duration // current attempt: TTFT (stream) or full latency
}

// bodyFor rewrites the model field and, for streams, asks for usage.
func (ex *exec) bodyFor(model string) ([]byte, error) {
	b, err := sjson.SetBytes(ex.body, "model", model)
	if err != nil {
		return nil, err
	}
	if ex.rec.Stream {
		b, err = sjson.SetBytes(b, "stream_options.include_usage", true)
	}
	return b, err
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

	actx, acancel := context.WithCancelCause(ctx)
	defer acancel(nil)
	var ttft *time.Timer
	if ex.rec.Stream {
		ttft = time.AfterFunc(ex.route.Model.Timeouts.TTFT.D(), func() { acancel(errTTFT) })
		defer ttft.Stop()
	}

	resp, err := t.Upstream.Do(actx, "/chat/completions", body, key)
	if err != nil {
		return false, ex.transportErr(actx, err)
	}
	defer resp.Body.Close()
	att.Status = resp.StatusCode

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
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

func (ex *exec) finishJSON(ctx context.Context, resp *http.Response) (bool, *provider.Error) {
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
	// Some providers report failures as an error object with a 200 status.
	if isErrorChunk(b) {
		return false, provider.FromErrorBody(b)
	}
	ex.firstByte = time.Since(ex.aStart)
	ex.readUsage(gjson.GetBytes(b, "usage"))

	h := ex.w.Header()
	h.Set("Content-Type", "application/json")
	ex.gatewayHeaders()
	if ex.rec.CostSource == "provider" {
		h.Set("X-Gateway-Cost-USD", strconv.FormatFloat(ex.rec.CostUSD, 'f', -1, 64))
	}
	ex.w.WriteHeader(http.StatusOK)
	_, _ = ex.w.Write(b)
	ex.rec.Status, ex.rec.HTTPStatus = usage.StatusOK, http.StatusOK
	return true, nil
}

// finishStream reads up to the first real event before writing anything, so
// a failure there can still fail over invisibly. That first event is the
// commit point; after it, failures end the stream with an error event.
func (ex *exec) finishStream(ctx context.Context, cancel context.CancelCauseFunc, ttft *time.Timer, resp *http.Response) (bool, *provider.Error) {
	sr := sse.NewReader(resp.Body)
	var first *sse.Event
	for first == nil {
		ev, err := sr.Next()
		if errors.Is(err, io.EOF) {
			return false, &provider.Error{Class: provider.ClassUpstream5xx, Status: resp.StatusCode,
				Message: "upstream closed the stream before sending any event"}
		}
		if err != nil {
			return false, ex.transportErr(ctx, err)
		}
		if ev.HasData {
			first = ev
		}
		// Comments (keep-alives such as ": OPENROUTER PROCESSING") before the
		// commit point are dropped: we haven't chosen this upstream yet.
	}
	if !isDone(first.Data) && isErrorChunk(first.Data) {
		return false, provider.FromErrorBody(first.Data)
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
		if stop := ex.forward(sw, ev); stop {
			return true, nil
		}
		var err error
		ev, err = sr.Next()
		if err != nil {
			ex.endStream(ctx, sw, err)
			return true, nil
		}
		idle.Reset(idleD)
	}
}

// forward writes one event to the client, tracking usage and the finish
// reason. It returns true when the stream is over.
func (ex *exec) forward(sw *sse.Writer, ev *sse.Event) bool {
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
		ex.readUsage(u)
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

// write reports true (stop) if the client is gone.
func (ex *exec) write(err error) bool {
	if err != nil {
		ex.cancelled()
		return true
	}
	return false
}

// endStream handles the upstream stream ending without [DONE].
func (ex *exec) endStream(ctx context.Context, sw *sse.Writer, err error) {
	if ex.r.Context().Err() != nil {
		ex.cancelled()
		return
	}
	if errors.Is(err, io.EOF) && ex.rec.FinishSeen {
		// Some upstreams omit [DONE]; the reply was complete, so finish it.
		_ = sw.Data([]byte("[DONE]"))
		ex.rec.Status = usage.StatusOK
		return
	}
	msg := "upstream stream ended early"
	class := provider.ClassUpstream5xx
	if !errors.Is(err, io.EOF) {
		perr := ex.transportErr(ctx, err)
		msg, class = perr.Message, perr.Class
	}
	e := apierr.New(http.StatusBadGateway, apierr.TypeUpstream, "stream_interrupted",
		"The upstream stream failed after it started: "+msg)
	_ = sw.Data(e.JSON())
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
	apierr.Write(ex.w, e)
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

func (ex *exec) readUsage(u gjson.Result) {
	if !u.IsObject() {
		return
	}
	ex.rec.PromptTokens = u.Get("prompt_tokens").Int()
	ex.rec.CompletionTokens = u.Get("completion_tokens").Int()
	ex.rec.CachedTokens = u.Get("prompt_tokens_details.cached_tokens").Int()
	ex.rec.ReasoningTokens = u.Get("completion_tokens_details.reasoning_tokens").Int()
	if c := u.Get("cost"); c.Type == gjson.Number {
		ex.rec.CostUSD = c.Float()
		ex.rec.CostSource = "provider"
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
