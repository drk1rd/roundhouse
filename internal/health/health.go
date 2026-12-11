// Package health tracks each (provider, upstream model) target: a circuit
// breaker that stops sending traffic to a target that keeps failing, and a
// latency average used by the lowest_latency strategy.
package health

import (
	"log/slog"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/drk1rd/roundhouse/internal/provider"
)

// BreakerConfig tunes the circuit breakers.
type BreakerConfig struct {
	Enabled     bool
	Window      time.Duration // failures are counted over this rolling window
	MinRequests int           // don't judge a target on fewer requests than this
	FailureRate float64       // open when failures/requests reaches this (0..1]
	OpenFor     time.Duration // first open period; doubles on each failed probe
	MaxOpenFor  time.Duration
}

// DefaultBreaker is used when the config doesn't set one.
var DefaultBreaker = BreakerConfig{
	Enabled: true, Window: time.Minute, MinRequests: 5, FailureRate: 0.5,
	OpenFor: 30 * time.Second, MaxOpenFor: 5 * time.Minute,
}

// CircuitState is the breaker state.
type CircuitState string

const (
	Closed   CircuitState = "closed"    // normal
	Open     CircuitState = "open"      // skipping this target
	HalfOpen CircuitState = "half_open" // one probe request allowed
)

const buckets = 10

type bucket struct {
	start     int64 // unix nanos, aligned to the bucket width
	ok, fails int
}

// Target is the health of one (provider, model).
type Target struct {
	Provider, Model string

	mu        sync.Mutex
	cfg       BreakerConfig
	log       *slog.Logger
	onChange  func(provider, model string, open bool, lastErr string)
	state     CircuitState
	b         [buckets]bucket
	openUntil time.Time
	opens     int // consecutive opens without a successful probe
	probing   bool
	lastErr   string

	latency [2]ewma // [0] non-stream total latency, [1] stream time to first token
	errRate ewma    // recent share of failed attempts, 0..1
}

type ewma struct {
	v float64 // milliseconds
	n int64
}

func (e *ewma) add(ms float64) { e.addAlpha(ms, 0.2) }

func (e *ewma) addAlpha(ms, alpha float64) {
	if e.n == 0 {
		e.v = ms
	} else {
		e.v = alpha*ms + (1-alpha)*e.v
	}
	e.n++
}

// Outcome is the result of one attempt, from the breaker's point of view.
type Outcome int

const (
	// Neutral outcomes say nothing about the target (client errors, bad
	// keys, cancellations).
	Neutral Outcome = iota
	Success
	Failure
)

// OutcomeOf maps an error class to an Outcome. nil means success.
func OutcomeOf(err *provider.Error) Outcome {
	if err == nil {
		return Success
	}
	switch err.Class {
	case provider.ClassUpstream5xx, provider.ClassTimeout, provider.ClassNetwork:
		return Failure
	default:
		return Neutral
	}
}

// Allow reports whether a request may go to the target now. probe is true
// when this request is the single trial request of a half-open breaker; the
// caller must then Record its outcome.
func (t *Target) Allow(now time.Time) (ok, probe bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.cfg.Enabled {
		return true, false
	}
	switch t.state {
	case Open:
		if now.Before(t.openUntil) {
			return false, false
		}
		t.state = HalfOpen
		fallthrough
	case HalfOpen:
		if t.probing {
			return false, false
		}
		t.probing = true
		return true, true
	default:
		return true, false
	}
}

// Record feeds one attempt's outcome. latency is the total time for a
// non-stream request, or the time to first token for a stream; pass 0 if
// unknown.
func (t *Target) Record(now time.Time, o Outcome, probe bool, stream bool, latency time.Duration, errMsg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if o == Success && latency > 0 {
		i := 0
		if stream {
			i = 1
		}
		t.latency[i].add(float64(latency.Microseconds()) / 1000)
	}
	switch o {
	case Success:
		t.errRate.addAlpha(0, 0.1)
	case Failure:
		t.errRate.addAlpha(1, 0.1)
	}
	if !t.cfg.Enabled {
		return
	}
	if o == Failure {
		t.lastErr = errMsg
	}
	if probe {
		t.probing = false
		switch o {
		case Success:
			t.state, t.opens = Closed, 0
			t.b = [buckets]bucket{}
			t.log.Info("circuit closed", "provider", t.Provider, "model", t.Model)
			if t.onChange != nil {
				t.onChange(t.Provider, t.Model, false, "")
			}
		case Failure:
			t.open(now)
		default:
			// Neutral probe: stay half-open and let the next request probe.
		}
		return
	}
	if t.state != Closed || o == Neutral {
		return
	}
	width := int64(t.cfg.Window) / buckets
	ts := now.UnixNano()
	slot := &t.b[(ts/width)%buckets]
	if aligned := ts - ts%width; slot.start != aligned {
		*slot = bucket{start: aligned}
	}
	if o == Success {
		slot.ok++
	} else {
		slot.fails++
	}
	var total, fails int
	cutoff := ts - int64(t.cfg.Window)
	for _, b := range t.b {
		if b.start > cutoff {
			total += b.ok + b.fails
			fails += b.fails
		}
	}
	if total >= t.cfg.MinRequests && float64(fails) >= t.cfg.FailureRate*float64(total) {
		t.open(now)
	}
}

func (t *Target) open(now time.Time) {
	d := t.cfg.OpenFor << min(t.opens, 16)
	d = min(d, t.cfg.MaxOpenFor)
	t.opens++
	t.state = Open
	t.openUntil = now.Add(d)
	t.log.Warn("circuit opened", "provider", t.Provider, "model", t.Model,
		"open_for", d.String(), "last_error", t.lastErr)
	if t.onChange != nil && t.opens == 1 { // first opening, not each failed probe
		t.onChange(t.Provider, t.Model, true, t.lastErr)
	}
}

// IsOpen reports whether the breaker is open (or half-open) right now.
func (t *Target) IsOpen() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cfg.Enabled && t.state != Closed
}

// Latency returns the average latency in ms and whether there is data.
func (t *Target) Latency(stream bool) (float64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i := 0
	if stream {
		i = 1
	}
	return t.latency[i].v, t.latency[i].n > 0
}

// ErrorRate returns the recent share of failed attempts (0..1) and whether
// there is data. Failures weigh more the more recent they are.
func (t *Target) ErrorRate() (float64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.errRate.v, t.errRate.n > 0
}

// TargetStatus is a snapshot for admin views and metrics.
type TargetStatus struct {
	Provider      string       `json:"provider"`
	Model         string       `json:"model"`
	State         CircuitState `json:"state"`
	OpenUntil     time.Time    `json:"open_until,omitzero"`
	LatencyMS     float64      `json:"latency_ms,omitempty"`
	TTFTMS        float64      `json:"ttft_ms,omitempty"`
	RecentOK      int          `json:"recent_ok"`
	RecentFailure int          `json:"recent_failures"`
	LastError     string       `json:"last_error,omitempty"`
	ErrorRate     float64      `json:"error_rate"`
}

// Registry holds every target seen so far.
type Registry struct {
	cfg BreakerConfig
	log *slog.Logger
	// OnChange, if set before traffic starts, is called when a circuit opens
	// or closes. It must not block.
	OnChange func(provider, model string, open bool, lastErr string)
	mu       sync.RWMutex
	m        map[[2]string]*Target
}

// NewRegistry builds an empty registry.
func NewRegistry(cfg BreakerConfig, log *slog.Logger) *Registry {
	return &Registry{cfg: cfg, log: log, m: map[[2]string]*Target{}}
}

// Get returns the target, creating it on first use.
func (r *Registry) Get(providerName, model string) *Target {
	k := [2]string{providerName, model}
	r.mu.RLock()
	t := r.m[k]
	r.mu.RUnlock()
	if t != nil {
		return t
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if t = r.m[k]; t == nil {
		t = &Target{Provider: providerName, Model: model, cfg: r.cfg, log: r.log, state: Closed, onChange: r.OnChange}
		r.m[k] = t
	}
	return t
}

// Status returns a snapshot of every target, sorted.
func (r *Registry) Status(now time.Time) []TargetStatus {
	r.mu.RLock()
	ts := make([]*Target, 0, len(r.m))
	for _, t := range r.m {
		ts = append(ts, t)
	}
	r.mu.RUnlock()
	out := make([]TargetStatus, 0, len(ts))
	for _, t := range ts {
		t.mu.Lock()
		s := TargetStatus{Provider: t.Provider, Model: t.Model, State: t.state, LastError: t.lastErr,
			LatencyMS: round(t.latency[0].v), TTFTMS: round(t.latency[1].v), ErrorRate: math.Round(t.errRate.v*1000) / 1000}
		if t.state == Open && now.Before(t.openUntil) {
			s.OpenUntil = t.openUntil
		}
		cutoff := now.UnixNano() - int64(t.cfg.Window)
		for _, b := range t.b {
			if b.start > cutoff {
				s.RecentOK += b.ok
				s.RecentFailure += b.fails
			}
		}
		t.mu.Unlock()
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].Model < out[j].Model
	})
	return out
}

func round(v float64) float64 { return math.Round(v*10) / 10 }
