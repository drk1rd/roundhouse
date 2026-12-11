// Package keys manages each provider's pool of upstream keys: which keys are
// usable right now, which are cooling down after a rate limit, and which were
// rejected and are parked until they are worth probing again.
//
// The hot path (Acquire/Release) uses only atomics.
package keys

import (
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/drk1rd/roundhouse/internal/provider"
)

// Policy says how long a key rests after each kind of failure.
type Policy struct {
	RateLimitBase time.Duration // first 429 without Retry-After
	RateLimitMax  time.Duration // cap for repeated 429s and for Retry-After
	AuthFailure   time.Duration // 401/403: parked this long, then probed once
	Payment       time.Duration // 402: parked this long, then probed once
}

// DefaultPolicy is used when the config doesn't set one.
var DefaultPolicy = Policy{
	RateLimitBase: time.Second,
	RateLimitMax:  2 * time.Minute,
	AuthFailure:   10 * time.Minute,
	Payment:       10 * time.Minute,
}

// State is a key's health as shown to operators.
type State string

const (
	StateHealthy State = "healthy"
	StateCooling State = "cooling" // rate limited; back at AvailableAt
	StateDead    State = "dead"    // rejected; probed again at AvailableAt
)

type key struct {
	label       string
	inflight    atomic.Int64
	availableAt atomic.Int64 // unix nanos; usable when now >= availableAt
	dead        atomic.Bool
	park        atomic.Int64 // how long a dead key waits between probes
	strikes     atomic.Int32 // consecutive rate limits, for backoff
	lastError   atomic.Value // string
	ok, fail    atomic.Int64
}

// Pool is one provider's keys.
type Pool struct {
	provider string
	keys     []*key
	policy   Policy
	rr       atomic.Uint64
	now      func() time.Time
	log      *slog.Logger
	// OnChange, if set, is called when a key is parked (parked=true) or
	// recovers from being parked. It must not block.
	OnChange func(provider, key string, parked bool, msg string)
}

// NewPool builds a pool from key labels (index i is key i).
func NewPool(provider string, labels []string, p Policy, log *slog.Logger) *Pool {
	pool := &Pool{provider: provider, policy: p, now: time.Now, log: log}
	for _, l := range labels {
		pool.keys = append(pool.keys, &key{label: l})
	}
	return pool
}

// Len is the number of keys.
func (p *Pool) Len() int { return len(p.keys) }

// Label names key i.
func (p *Pool) Label(i int) string { return p.keys[i].label }

// Acquire picks the usable key with the fewest requests in flight, skipping
// keys for which skip(i) is true. Ties rotate so load spreads evenly. It
// returns ok=false when no key is usable, with the time the soonest one
// becomes usable (zero if every key was skipped by the caller).
func (p *Pool) Acquire(skip func(int) bool) (idx int, ok bool, soonest time.Time) {
	now := p.now().UnixNano()
	n := len(p.keys)
	start := int(p.rr.Add(1) % uint64(n)) //nolint:gosec // n > 0 and small
	best, bestLoad := -1, int64(0)
	var soon int64
	for j := range n {
		i := (start + j) % n
		if skip != nil && skip(i) {
			continue
		}
		k := p.keys[i]
		if at := k.availableAt.Load(); at > now {
			if soon == 0 || at < soon {
				soon = at
			}
			continue
		}
		if load := k.inflight.Load(); best < 0 || load < bestLoad {
			best, bestLoad = i, load
		}
	}
	if best < 0 {
		if soon > 0 {
			soonest = time.Unix(0, soon)
		}
		return -1, false, soonest
	}
	k := p.keys[best]
	k.inflight.Add(1)
	if k.dead.Load() {
		// A parked key gets exactly one probe; push it out again so
		// concurrent requests don't all pile onto it.
		k.availableAt.Store(now + k.park.Load())
	}
	return best, true, time.Time{}
}

// Release must be called once for every successful Acquire.
func (p *Pool) Release(i int) { p.keys[i].inflight.Add(-1) }

// Success records that key i worked, reviving it if it was cooling or dead.
func (p *Pool) Success(i int) {
	k := p.keys[i]
	k.ok.Add(1)
	k.strikes.Store(0)
	wasDead := k.dead.Swap(false)
	if k.availableAt.Swap(0) != 0 || wasDead {
		p.log.Info("provider key recovered", "provider", p.provider, "key", k.label)
		if wasDead && p.OnChange != nil {
			p.OnChange(p.provider, k.label, false, "")
		}
	}
}

// Failure records a failure of key i. Only key-level classes change state;
// anything else (5xx, timeouts) is the target's problem, not the key's.
func (p *Pool) Failure(i int, class provider.Class, retryAfter time.Duration, msg string) {
	k := p.keys[i]
	k.fail.Add(1)
	now := p.now()
	switch class {
	case provider.ClassRateLimited:
		s := k.strikes.Add(1)
		d := retryAfter
		if d <= 0 {
			d = p.policy.RateLimitBase << min(s-1, 16)
		}
		d = min(d, p.policy.RateLimitMax)
		k.availableAt.Store(now.Add(d).UnixNano())
		k.lastError.Store(msg)
		p.log.Warn("provider key rate limited", "provider", p.provider, "key", k.label,
			"cooldown", d.String(), "strikes", s)
	case provider.ClassAuth, provider.ClassPayment:
		d := p.policy.AuthFailure
		if class == provider.ClassPayment {
			d = p.policy.Payment
		}
		k.park.Store(int64(d))
		wasParked := k.dead.Swap(true)
		k.availableAt.Store(now.Add(d).UnixNano())
		k.lastError.Store(msg)
		p.log.Error("provider key rejected; parked until probe", "provider", p.provider, "key", k.label,
			"class", string(class), "probe_in", d.String(), "error", msg)
		if p.OnChange != nil && !wasParked { // a failed probe of a parked key isn't news
			p.OnChange(p.provider, k.label, true, msg)
		}
	}
}

// KeyStatus is a snapshot of one key, for admin views and metrics.
type KeyStatus struct {
	Label       string    `json:"label"`
	State       State     `json:"state"`
	AvailableAt time.Time `json:"available_at,omitzero"`
	InFlight    int64     `json:"in_flight"`
	Successes   int64     `json:"successes"`
	Failures    int64     `json:"failures"`
	LastError   string    `json:"last_error,omitempty"`
}

// Status returns a snapshot of every key.
func (p *Pool) Status() []KeyStatus {
	now := p.now().UnixNano()
	out := make([]KeyStatus, len(p.keys))
	for i, k := range p.keys {
		st := KeyStatus{Label: k.label, State: StateHealthy, InFlight: k.inflight.Load(),
			Successes: k.ok.Load(), Failures: k.fail.Load()}
		if e, ok := k.lastError.Load().(string); ok {
			st.LastError = e
		}
		at := k.availableAt.Load()
		switch {
		case k.dead.Load():
			st.State = StateDead
		case at > now:
			st.State = StateCooling
		}
		if at > now {
			st.AvailableAt = time.Unix(0, at)
		}
		out[i] = st
	}
	return out
}
