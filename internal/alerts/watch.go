package alerts

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// ErrorRate configures error-spike alerts per model alias.
type ErrorRate struct {
	Threshold   float64       // 0..1
	Window      time.Duration // rolling window
	MinRequests int           // ignore quieter models
}

// Watcher is a usage.Sink that raises budget-threshold and error-spike
// alerts. Put it after the budget tracker in the sink list so spend already
// includes the request.
type Watcher struct {
	N          *Notifier
	Keys       func(name string) (*auth.Key, bool)
	Spent      func(name string) (day, month float64)
	Thresholds []float64 // e.g. 0.8, 1.0
	Errors     ErrorRate
	now        func() time.Time

	mu     sync.Mutex
	fired  map[string]bool
	routes map[string]*errWindow
}

const buckets = 10

type errWindow struct {
	start         [buckets]int64
	total, failed [buckets]int
}

// clientClasses are failures caused by the caller, not the providers.
var clientClasses = map[string]bool{
	"bad_request": true, "content_filter": true, "context_length": true, "cancelled": true,
	"budget_exceeded": true, "rate_limited_rpm": true, "rate_limited_tpm": true, "guardrail_blocked": true,
}

// Record implements usage.Sink.
func (w *Watcher) Record(r *usage.Record) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.now == nil {
		w.now = time.Now
	}
	if w.fired == nil {
		w.fired, w.routes = map[string]bool{}, map[string]*errWindow{}
	}
	if r.CostUSD > 0 && len(w.Thresholds) > 0 {
		w.checkBudget(r.VirtualKey)
	}
	if w.Errors.Threshold > 0 && r.Route != "" && r.Status != usage.StatusCancelled {
		w.checkErrors(r)
	}
}

func (w *Watcher) checkBudget(name string) {
	k, ok := w.Keys(name)
	if !ok {
		return
	}
	day, month := w.Spent(name)
	now := w.now().UTC()
	check := func(period string, spent, limit float64, periodID string) {
		if limit <= 0 {
			return
		}
		// Only the highest threshold crossed is reported.
		var hit float64
		for _, t := range w.Thresholds {
			if spent >= t*limit && t > hit {
				hit = t
			}
		}
		if hit == 0 {
			return
		}
		id := fmt.Sprintf("%s|%s|%s|%g", name, period, periodID, hit)
		if w.fired[id] {
			return
		}
		w.fired[id] = true
		sev, verb := Warning, "has used"
		if hit >= 1 {
			sev, verb = Critical, "has spent"
		}
		action := "Requests still go through."
		if hit >= 1 && k.Limits.BudgetMode != auth.BudgetSoft {
			action = "Requests are being refused until the budget resets."
		}
		w.N.Notify(Event{
			Kind: BudgetThreshold, Severity: sev, Subject: id,
			Title: fmt.Sprintf("Key %q %s %.0f%% of its %s budget", name, verb, hit*100, period),
			Text:  fmt.Sprintf("$%.2f of $%.2f this %s (UTC). %s", spent, limit, map[string]string{"daily": "day", "monthly": "month"}[period], action),
			Fields: map[string]string{"key": name, "period": period, "spent_usd": fmt.Sprintf("%.4f", spent),
				"budget_usd": fmt.Sprintf("%.2f", limit), "mode": k.Limits.BudgetMode},
		})
	}
	check("daily", day, k.Limits.DailyBudgetUSD, now.Format("2006-01-02"))
	check("monthly", month, k.Limits.MonthlyBudgetUSD, now.Format("2006-01"))
}

func (w *Watcher) checkErrors(r *usage.Record) {
	win := w.routes[r.Route]
	if win == nil {
		win = &errWindow{}
		w.routes[r.Route] = win
	}
	width := int64(w.Errors.Window) / buckets
	ts := w.now().UnixNano()
	i := (ts / width) % buckets
	if aligned := ts - ts%width; win.start[i] != aligned {
		win.start[i], win.total[i], win.failed[i] = aligned, 0, 0
	}
	win.total[i]++
	if (r.Status == usage.StatusError || r.Status == usage.StatusPartial) && !clientClasses[r.ErrorClass] {
		win.failed[i]++
	}
	var total, failed int
	cutoff := ts - int64(w.Errors.Window)
	for j := range buckets {
		if win.start[j] > cutoff {
			total += win.total[j]
			failed += win.failed[j]
		}
	}
	if total < w.Errors.MinRequests {
		return
	}
	if rate := float64(failed) / float64(total); rate >= w.Errors.Threshold {
		w.N.Notify(Event{
			Kind: ErrorSpike, Severity: Critical, Subject: r.Route,
			Title: fmt.Sprintf("High error rate on model %q", r.Route),
			Text: fmt.Sprintf("%.0f%% of %d requests failed in the last %s, after all fallbacks. Last error: %s",
				rate*100, total, w.Errors.Window, r.ErrorMessage),
			Fields: map[string]string{"model": r.Route, "failed": fmt.Sprint(failed), "requests": fmt.Sprint(total)},
		})
	}
}

// WatchWriter raises alerts when usage records start spilling to disk
// (the database is unreachable) or are lost.
func (n *Notifier) WatchWriter(ctx context.Context, w *usage.Writer, every time.Duration) {
	var spilled, lost int64
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if s := w.Spilled.Load(); s > spilled {
			n.Notify(Event{Kind: UsageSpilling, Severity: Warning, Subject: "writer",
				Title: "Usage records are being written to disk",
				Text:  fmt.Sprintf("%d records could not reach Postgres and were saved to the spill directory. They are written once the database is back.", s-spilled)})
			spilled = s
		}
		if l := w.Lost.Load(); l > lost {
			n.Notify(Event{Kind: UsageLost, Severity: Critical, Subject: "writer",
				Title: "Usage records were lost",
				Text:  fmt.Sprintf("%d records could not be stored in Postgres or on disk. Check the spill directory's disk space and permissions.", l-lost)})
			lost = l
		}
	}
}
