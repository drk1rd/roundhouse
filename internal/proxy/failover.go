package proxy

import (
	"context"
	"math/rand/v2"
	"net/http"
	"sort"
	"time"

	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/health"
	"github.com/drk1rd/roundhouse/internal/provider"
	"github.com/drk1rd/roundhouse/internal/router"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// Reasons a target is skipped without calling it. They appear in the attempt
// chain so operators can see why a fallback was used.
const (
	skipCircuitOpen   = "circuit_open"
	skipContextWindow = "context_window"
	skipNoKey         = "no_key_available"
	skipUnsupported   = "unsupported_endpoint"
)

// loop is the failover state of one request.
type loop struct {
	last      *provider.Error
	soonest   time.Time       // when the first cooling key comes back
	tooSmall  int             // largest context window that already overflowed
	estimate  int             // prompt tokens, estimated lazily; -1 = not yet
	skipped   []router.Target // skipped for circuit or context, for the last resort
	budgetOut bool            // the model's retry budget is spent
	called5xx bool            // the hedge's first call got a 5xx: its target was tried once already
}

type result int

const (
	next result = iota // try the next target
	done               // a response went to the client
	stop               // the request is over (error sent, or client gone)
)

// skipRetryBudget is recorded when the retry budget stops further calls.
const skipRetryBudget = "retry_budget"

// run tries targets in strategy order until one succeeds or the attempt
// budget, the deadline or the targets run out.
//
//   - 429, 401/403, 402: that key rests (see keys.Pool); try another key
//   - 5xx: retry the target once after a short jittered wait, then move on
//   - timeouts, network errors, context-length errors, bad replies: next target
//   - other 4xx and content-filter refusals: straight back to the client
//
// Targets whose circuit is open, whose keys are all resting, or whose
// context window is clearly too small are skipped. If that leaves nothing
// tried at all, one skipped target is tried anyway: a guess about health or
// size should not fail a request that might have worked.
//
// With hedging on, a slow first target gets company: the next target is
// called too, and whichever answers first is used. Every call after the
// first counts against the model's retry budget.
func (ex *exec) run() {
	m := ex.route.Model
	ctx, cancel := context.WithTimeout(ex.r.Context(), m.Timeouts.Total.D())
	defer cancel()
	ex.h.Retries.Request(ex.route.Alias, time.Now())
	st := &loop{estimate: -1}
	order := ex.route.Order(router.OrderInput{
		Stream:       ex.rec.Stream,
		Health:       ex.h.Health,
		Prices:       ex.h.Prices,
		PromptTokens: st.promptTokens(ex),
		OutputTokens: outputTokens(ex.body),
	})

	order = ex.ov.apply(order)
	hedge := m.Hedge != nil && m.Hedge.After != "" && !ex.ov.set()
	for i := 0; i < len(order); i++ {
		if ex.attempts >= m.Retry.MaxAttempts || ctx.Err() != nil || st.budgetOut {
			break
		}
		if hedge && ex.attempts == 0 && i+1 < len(order) {
			r, started, usedNext := ex.hedge(ctx, order[i], order[i+1], st)
			if r != next {
				return
			}
			if started {
				hedge = false
				if usedNext {
					i++
				}
				continue
			}
		}
		if r := ex.tryTarget(ctx, order[i], st, false); r != next {
			return
		}
	}
	if ex.attempts == 0 && len(st.skipped) > 0 && ctx.Err() == nil && !ex.ov.set() {
		// Prefer the target with the biggest window if size was the issue.
		sort.SliceStable(st.skipped, func(i, j int) bool {
			return st.skipped[i].ContextWindow > st.skipped[j].ContextWindow
		})
		if r := ex.tryTarget(ctx, st.skipped[0], st, true); r != next {
			return
		}
	}
	ex.finalError(ctx, st)
}

// prepared is a target that passed the checks before a call.
type prepared struct {
	t     router.Target
	th    *health.Target
	probe bool // this call is a half-open circuit's probe
	body  []byte
}

// prepare runs the checks before calling t: endpoint support, context
// window and circuit. ok false means t is skipped (and recorded), or, with
// r == stop, that the request failed.
func (ex *exec) prepare(t router.Target, st *loop, force bool) (p *prepared, ok bool, r result) {
	name := t.Upstream.Name()
	if !ex.op.supported(t.Upstream) {
		ex.skip(t, skipUnsupported)
		return nil, false, next
	}
	if t.ContextWindow == 0 {
		t.ContextWindow = ex.h.Prices.ContextWindow(name, t.Model) // synced, if known
	}
	if !force && t.ContextWindow > 0 {
		est := st.promptTokens(ex)()
		if est > t.ContextWindow || (st.tooSmall > 0 && t.ContextWindow <= st.tooSmall) {
			ex.skip(t, skipContextWindow)
			st.skipped = append(st.skipped, t)
			return nil, false, next
		}
	}
	p = &prepared{t: t, th: ex.h.Health.Get(name, t.Model)}
	if !force {
		allowed, probe := p.th.Allow(time.Now())
		if !allowed {
			ex.skip(t, skipCircuitOpen)
			st.skipped = append(st.skipped, t)
			return nil, false, next
		}
		p.probe = probe
	}
	body, err := ex.op.prepare(ex.body, t.Model, ex.rec.Stream)
	if err != nil {
		p.release()
		ex.fail(apierr.BadRequest("Could not rewrite the request body: "+err.Error()), "bad_request")
		return nil, false, stop
	}
	p.body = body
	return p, true, next
}

// release frees a probe slot that was never used.
func (p *prepared) release() {
	if p.probe {
		p.th.Record(time.Now(), health.Neutral, true, false, 0, "")
		p.probe = false
	}
}

// settle feeds one call's outcome to the key pool and the circuit.
func (ex *exec) settle(p *prepared, key int, perr *provider.Error, firstByte time.Duration) {
	pool := p.t.Upstream.Keys()
	pool.Release(key)
	msg := ""
	switch {
	case perr == nil:
		pool.Success(key)
	case perr.Class == provider.ClassHedgeLost:
		// Says nothing about the key or the target.
	default:
		msg = perr.Message
		pool.Failure(key, perr.Class, perr.RetryAfter, perr.Message)
	}
	outcome := health.OutcomeOf(perr)
	p.th.Record(time.Now(), outcome, p.probe, ex.rec.Stream, firstByte, msg)
	p.probe = false
}

// extraAllowed reports whether a call beyond the first may be made under
// the model's retry budget, recording a skip of t if not.
func (ex *exec) extraAllowed(t router.Target, st *loop) bool {
	if ex.attempts == 0 || ex.h.Retries.Allow(ex.route.Alias, time.Now()) {
		return true
	}
	ex.skip(t, skipRetryBudget)
	st.budgetOut = true
	return false
}

// tryTarget runs the key loop for one target.
func (ex *exec) tryTarget(ctx context.Context, t router.Target, st *loop, force bool) result {
	p, ok, r := ex.prepare(t, st, force)
	if !ok {
		return r
	}
	defer p.release()

	pool := t.Upstream.Keys()
	tried := make([]bool, pool.Len())
	triedAny, retried := false, st.called5xx
	st.called5xx = false
	for ex.attempts < ex.route.Model.Retry.MaxAttempts && ctx.Err() == nil {
		i, ok, soon := pool.Acquire(func(i int) bool { return tried[i] })
		if !ok {
			if !soon.IsZero() && (st.soonest.IsZero() || soon.Before(st.soonest)) {
				st.soonest = soon
			}
			if !triedAny {
				ex.skip(t, skipNoKey)
			}
			return next
		}
		if !ex.extraAllowed(t, st) {
			pool.Release(i)
			return next
		}
		triedAny = true
		ex.attempts++
		wasProbe := p.probe
		finished, perr := ex.attempt(ctx, t, i, p.body)
		ex.settle(p, i, perr, ex.firstByte)
		if finished {
			return done
		}

		st.last = perr
		switch {
		case perr.Class == provider.ClassCancelled:
			ex.cancelled()
			return stop
		case perr.Class.KeyLevel():
			tried[i] = true
		case perr.Class == provider.ClassUpstream5xx && !retried && !wasProbe && !p.th.IsOpen():
			retried = true
			if !sleepCtx(ctx, jitter(ex.h.RetryBackoff)) {
				return next
			}
		case perr.Class == provider.ClassBadRequest || perr.Class == provider.ClassContentFilter:
			ex.failUpstream(perr)
			return stop
		case perr.Class == provider.ClassContextLength:
			st.tooSmall = max(st.tooSmall, t.ContextWindow)
			return next
		default:
			return next
		}
	}
	return next
}

func (ex *exec) skip(t router.Target, reason string) {
	ex.rec.Attempts = append(ex.rec.Attempts, usage.Attempt{
		Provider: t.Upstream.Name(), Model: t.Model, Skipped: reason,
	})
}

// finalError picks the client's error once every option is used up.
func (ex *exec) finalError(ctx context.Context, st *loop) {
	if ex.r.Context().Err() != nil {
		ex.cancelled()
		return
	}
	last := st.last
	switch {
	case ctx.Err() != nil && (last == nil || last.Class != provider.ClassTimeout):
		last = &provider.Error{Class: provider.ClassTimeout, Message: "request exceeded its total timeout"}
	case last == nil && !st.soonest.IsZero():
		last = &provider.Error{Class: provider.ClassRateLimited, Message: "every upstream key for this model is cooling down"}
	case last == nil:
		e := apierr.New(http.StatusServiceUnavailable, apierr.TypeUpstream, "no_upstream_available",
			"No upstream is available for this model right now.")
		ex.fail(e, "unavailable")
		return
	}
	if last.Class == provider.ClassRateLimited && !st.soonest.IsZero() {
		if d := time.Until(st.soonest); d > last.RetryAfter {
			last.RetryAfter = d
		}
	}
	ex.failUpstream(last)
}

// promptTokens returns a lazy, cached prompt-size estimate.
func (st *loop) promptTokens(ex *exec) func() int {
	return func() int {
		if st.estimate < 0 {
			st.estimate = ex.op.estimate(ex.body)
		}
		return st.estimate
	}
}

// outputTokens is the requested completion limit, or a typical reply size.
func outputTokens(body []byte) int {
	n := gjson.GetBytes(body, "max_completion_tokens").Int()
	if n == 0 {
		n = gjson.GetBytes(body, "max_tokens").Int()
	}
	if n <= 0 || n > 1<<20 {
		return 500
	}
	return int(n)
}

// estimateTokens guesses the prompt size: about 4 characters per token of
// text, a flat amount per image, plus the requested completion length. It
// only has to be good enough to skip targets that clearly can't fit.
func estimateTokens(body []byte) int {
	const imageChars = 4 * 1000
	chars := 0
	gjson.GetBytes(body, "messages").ForEach(func(_, m gjson.Result) bool {
		chars += 16
		c := m.Get("content")
		switch {
		case c.Type == gjson.String:
			chars += len(c.Str)
		case c.IsArray():
			c.ForEach(func(_, p gjson.Result) bool {
				if txt := p.Get("text"); txt.Exists() {
					chars += len(txt.Str)
				} else {
					chars += imageChars
				}
				return true
			})
		}
		chars += len(m.Get("tool_calls").Raw)
		return true
	})
	chars += len(gjson.GetBytes(body, "tools").Raw)
	out := gjson.GetBytes(body, "max_completion_tokens").Int()
	if out == 0 {
		out = gjson.GetBytes(body, "max_tokens").Int()
	}
	return chars/4 + int(out)
}

// jitter returns a wait between 0.5x and 1.5x of base.
func jitter(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	return base/2 + rand.N(base) //nolint:gosec // timing jitter, not security
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
