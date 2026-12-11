// Package ratelimit enforces per-key requests-per-minute and
// tokens-per-minute limits with token buckets.
//
// Tokens are only known after a request finishes, so admission charges an
// estimate and Settle corrects it with the real count. A key may go into
// debt (a burst of big replies); it is then refused until the bucket refills.
//
// This implementation is in memory, for a single node. A Redis-backed one
// can implement the same Limiter interface for several nodes.
package ratelimit

import (
	"math"
	"sync"
	"time"
)

// Limiter is what the request path uses.
type Limiter interface {
	Admit(key string, rpm, tpm, estTokens int) Decision
	Settle(key string, tpm, delta int)
}

// Decision is the result of Admit.
type Decision struct {
	OK         bool
	Reason     string        // "rpm" or "tpm" when refused
	RetryAfter time.Duration // when refused
	// For x-ratelimit-* response headers; -1 when that limit is off.
	RemainingRequests int
	RemainingTokens   int
}

type bucket struct {
	level float64
	last  time.Time
	limit int // per minute; the bucket holds at most this much
}

// refill tops the bucket up for elapsed time, adapting to a changed limit.
func (b *bucket) refill(now time.Time, limit int) {
	if b.limit != limit || b.last.IsZero() {
		if b.last.IsZero() || b.level > float64(limit) {
			b.level = float64(limit)
		}
		b.limit = limit
		b.last = now
		return
	}
	rate := float64(limit) / 60 // per second
	b.level = math.Min(float64(limit), b.level+now.Sub(b.last).Seconds()*rate)
	b.last = now
}

// wait is how long until the bucket holds need.
func (b *bucket) wait(need float64) time.Duration {
	missing := need - b.level
	if missing <= 0 {
		return 0
	}
	return time.Duration(missing / (float64(b.limit) / 60) * float64(time.Second))
}

type state struct {
	mu   sync.Mutex
	reqs bucket
	toks bucket
}

// Memory is an in-memory Limiter.
type Memory struct {
	keys sync.Map // name -> *state
	now  func() time.Time
}

// NewMemory returns an empty in-memory limiter.
func NewMemory() *Memory { return &Memory{now: time.Now} }

func (m *Memory) state(key string) *state {
	if v, ok := m.keys.Load(key); ok {
		return v.(*state)
	}
	v, _ := m.keys.LoadOrStore(key, &state{})
	return v.(*state)
}

// Admit checks and charges one request and estTokens tokens. Limits of 0
// are off.
func (m *Memory) Admit(key string, rpm, tpm, estTokens int) Decision {
	d := Decision{OK: true, RemainingRequests: -1, RemainingTokens: -1}
	if rpm <= 0 && tpm <= 0 {
		return d
	}
	s := m.state(key)
	now := m.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if rpm > 0 {
		s.reqs.refill(now, rpm)
		if s.reqs.level < 1 {
			return Decision{Reason: "rpm", RetryAfter: s.reqs.wait(1)}
		}
	}
	if tpm > 0 {
		s.toks.refill(now, tpm)
		// Admit while any budget is left; the estimate may push into debt.
		if s.toks.level <= 0 {
			return Decision{Reason: "tpm", RetryAfter: s.toks.wait(1)}
		}
		s.toks.level -= float64(estTokens)
		d.RemainingTokens = max(0, int(s.toks.level))
	}
	if rpm > 0 {
		s.reqs.level--
		d.RemainingRequests = int(s.reqs.level)
	}
	return d
}

// Settle corrects the token charge once the real count is known (delta =
// actual - estimate; negative refunds).
func (m *Memory) Settle(key string, tpm, delta int) {
	if tpm <= 0 || delta == 0 {
		return
	}
	s := m.state(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.toks.refill(m.now(), tpm)
	s.toks.level = math.Min(float64(tpm), s.toks.level-float64(delta))
}
