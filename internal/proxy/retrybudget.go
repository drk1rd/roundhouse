package proxy

import (
	"sync"
	"time"
)

// RetryBudget caps extra upstream calls (retries, failovers, hedges) per
// model name over a rolling ten-second window: at most Ratio times the
// requests seen, and always at least MinPerSecond a second. Without it, a
// provider outage turns every request into max_attempts upstream calls just
// when upstreams can least take them.
type RetryBudget struct {
	Ratio        float64 // 0 = no budget
	MinPerSecond int

	mu sync.Mutex
	m  map[string]*budgetWindow
}

const budgetSlots = 10 // one-second slots

type budgetWindow struct {
	sec              [budgetSlots]int64 // the second each slot holds
	requests, extras [budgetSlots]int
}

func (b *RetryBudget) window(alias string) *budgetWindow {
	if b.m == nil {
		b.m = map[string]*budgetWindow{}
	}
	w := b.m[alias]
	if w == nil {
		w = &budgetWindow{}
		b.m[alias] = w
	}
	return w
}

func (w *budgetWindow) slot(now int64) int {
	i := int(now % budgetSlots)
	if w.sec[i] != now {
		w.sec[i], w.requests[i], w.extras[i] = now, 0, 0
	}
	return i
}

func (w *budgetWindow) totals(now int64) (req, extra int) {
	for i := range budgetSlots {
		if now-w.sec[i] < budgetSlots {
			req += w.requests[i]
			extra += w.extras[i]
		}
	}
	return req, extra
}

// Request counts one client request for alias.
func (b *RetryBudget) Request(alias string, now time.Time) {
	if b == nil || b.Ratio <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.window(alias)
	w.requests[w.slot(now.Unix())]++
}

// Allow reports whether one more extra call may be made for alias, and
// counts it if so.
func (b *RetryBudget) Allow(alias string, now time.Time) bool {
	if b == nil || b.Ratio <= 0 {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.window(alias)
	sec := now.Unix()
	i := w.slot(sec)
	req, extra := w.totals(sec)
	limit := max(int(b.Ratio*float64(req)), b.MinPerSecond*budgetSlots)
	if extra >= limit {
		return false
	}
	w.extras[i]++
	return true
}
