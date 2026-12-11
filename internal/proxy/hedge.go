package proxy

import (
	"context"
	"time"

	"github.com/drk1rd/roundhouse/internal/provider"
	"github.com/drk1rd/roundhouse/internal/router"
)

// Bounds for hedge: auto.
const (
	hedgeAutoFactor  = 1.5
	hedgeAutoMin     = 200 * time.Millisecond
	hedgeAutoMax     = 10 * time.Second
	hedgeAutoUnknown = 2 * time.Second // no latency measured yet
)

// hedgeDelay is how long to wait for t before also calling the next target.
func (ex *exec) hedgeDelay(t router.Target) time.Duration {
	d, auto, err := ex.route.Model.Hedge.HedgeDelay()
	if err != nil {
		return 0
	}
	if !auto {
		return d
	}
	ms, ok := ex.h.Health.Get(t.Upstream.Name(), t.Model).Latency(ex.rec.Stream)
	if !ok {
		return hedgeAutoUnknown
	}
	d = time.Duration(ms * hedgeAutoFactor * float64(time.Millisecond))
	return min(max(d, hedgeAutoMin), hedgeAutoMax)
}

// leg is one of the racing calls of a hedged request.
type leg struct {
	p      *prepared
	key    int
	cancel context.CancelCauseFunc
}

type legResult struct {
	l    *leg
	f    *fetched
	perr *provider.Error
}

// hedge calls a, and if a has not answered (fully, or up to the first
// stream event) after the hedge delay, calls b as well. The first good
// answer is sent to the client and the other call is cancelled. Only one
// call per target is made; anything else is left to the normal loop.
//
// started is false if a could not be called at all (the loop should carry
// on as usual); usedNext is true if b was called or skipped here.
func (ex *exec) hedge(ctx context.Context, a, b router.Target, st *loop) (r result, started, usedNext bool) {
	pa, ok, r := ex.prepare(a, st, false)
	if !ok {
		return r, false, false
	}
	ka, ok, soon := a.Upstream.Keys().Acquire(nil)
	if !ok {
		pa.release()
		if !soon.IsZero() && (st.soonest.IsZero() || soon.Before(st.soonest)) {
			st.soonest = soon
		}
		ex.skip(a, skipNoKey)
		return next, true, false
	}

	results := make(chan legResult, 2)
	var legs []*leg
	launch := func(p *prepared, key int) {
		lctx, cancel := context.WithCancelCause(ctx)
		l := &leg{p: p, key: key, cancel: cancel}
		legs = append(legs, l)
		ex.attempts++
		go func() {
			f, perr := ex.fetch(lctx, p.t, key, p.body)
			results <- legResult{l: l, f: f, perr: perr}
		}()
	}
	// cancelRest stops every leg but keep and settles them as they return.
	cancelRest := func(keep *leg, pending int) {
		for _, l := range legs {
			if l != keep {
				l.cancel(errHedgeLost)
			}
		}
		for ; pending > 0; pending-- {
			o := <-results
			perr := o.perr
			if o.f != nil { // it answered too, just later: drop it
				o.f.close()
				perr = &provider.Error{Class: provider.ClassHedgeLost, Message: errHedgeLost.Error()}
				ex.finishAttempt(o.f, perr)
			} else if perr.Class != provider.ClassHedgeLost && ctx.Err() == nil && keep != nil {
				perr = &provider.Error{Class: provider.ClassHedgeLost, Message: errHedgeLost.Error()}
			}
			ex.settle(o.l.p, o.l.key, perr, 0)
		}
		for _, l := range legs {
			l.cancel(nil)
		}
	}

	launch(pa, ka)
	pending := 1
	timer := time.NewTimer(ex.hedgeDelay(a))
	defer timer.Stop()
	timerC := timer.C
	for pending > 0 {
		select {
		case <-timerC:
			timerC = nil
			if ex.attempts >= ex.route.Model.Retry.MaxAttempts {
				continue
			}
			usedNext = true
			pb, ok, _ := ex.prepare(b, st, false)
			if !ok {
				continue
			}
			kb, ok, _ := b.Upstream.Keys().Acquire(nil)
			if !ok {
				pb.release()
				ex.skip(b, skipNoKey)
				continue
			}
			if !ex.extraAllowed(b, st) {
				b.Upstream.Keys().Release(kb)
				pb.release()
				continue
			}
			launch(pb, kb)
			pending++
		case o := <-results:
			pending--
			if o.perr == nil {
				cancelRest(o.l, pending)
				ex.commit(o.f)
				ex.settle(o.l.p, o.l.key, nil, ex.firstByte)
				return done, true, usedNext
			}
			ex.settle(o.l.p, o.l.key, o.perr, 0)
			st.last = o.perr
			switch o.perr.Class {
			case provider.ClassCancelled:
				cancelRest(nil, pending)
				ex.cancelled()
				return stop, true, usedNext
			case provider.ClassBadRequest, provider.ClassContentFilter:
				cancelRest(nil, pending)
				ex.failUpstream(o.perr)
				return stop, true, usedNext
			case provider.ClassContextLength:
				st.tooSmall = max(st.tooSmall, o.l.p.t.ContextWindow)
			}
			if pending == 0 && timerC != nil {
				// a failed before the hedge was due: no race. A failure the
				// normal loop would retry on a goes back to it.
				if o.perr.Class.KeyLevel() || o.perr.Class == provider.ClassUpstream5xx {
					st.called5xx = o.perr.Class == provider.ClassUpstream5xx
					return next, false, false
				}
				return next, true, false
			}
		case <-ctx.Done():
			cancelRest(nil, pending)
			return next, true, usedNext
		}
	}
	for _, l := range legs {
		l.cancel(nil)
	}
	return next, true, usedNext
}
