package keys

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/drk1rd/roundhouse/internal/provider"
)

func newPool(labels ...string) (*Pool, *time.Time) {
	now := time.Unix(1_000_000, 0)
	p := NewPool("p", labels, DefaultPolicy, slog.New(slog.NewTextHandler(io.Discard, nil)))
	p.now = func() time.Time { return now }
	return p, &now
}

func TestLeastInFlight(t *testing.T) {
	p, _ := newPool("a", "b", "c")
	seen := map[int]int{}
	var held []int
	for range 3 {
		i, ok, _ := p.Acquire(nil)
		if !ok {
			t.Fatal("no key")
		}
		seen[i]++
		held = append(held, i)
	}
	if len(seen) != 3 {
		t.Fatalf("3 concurrent requests should use 3 keys, got %v", seen)
	}
	for _, i := range held {
		p.Release(i)
	}
}

func TestRateLimitCooldownAndBackoff(t *testing.T) {
	p, now := newPool("a")
	i, _, _ := p.Acquire(nil)
	p.Release(i)
	p.Failure(i, provider.ClassRateLimited, 0, "429")
	if _, ok, soon := p.Acquire(nil); ok || !soon.Equal(now.Add(time.Second)) {
		t.Fatalf("want cooling until +1s, got ok=%v soonest=%v", ok, soon)
	}
	*now = now.Add(time.Second)
	i, ok, _ := p.Acquire(nil)
	if !ok {
		t.Fatal("key should be back after cooldown")
	}
	p.Release(i)
	p.Failure(i, provider.ClassRateLimited, 0, "429")
	if _, _, soon := p.Acquire(nil); !soon.Equal(now.Add(2 * time.Second)) {
		t.Fatalf("second strike should back off 2s, soonest=%v", soon)
	}
	// Retry-After wins over backoff.
	*now = now.Add(time.Hour)
	p.Failure(i, provider.ClassRateLimited, 7*time.Second, "429")
	if _, _, soon := p.Acquire(nil); !soon.Equal(now.Add(7 * time.Second)) {
		t.Fatalf("Retry-After ignored, soonest=%v", soon)
	}
	*now = now.Add(7 * time.Second)
	i, _, _ = p.Acquire(nil)
	p.Release(i)
	p.Success(i)
	if st := p.Status()[0]; st.State != StateHealthy {
		t.Fatalf("state = %v", st.State)
	}
}

func TestDeadKeyIsProbedOnce(t *testing.T) {
	p, now := newPool("a", "b")
	p.Failure(0, provider.ClassAuth, 0, "invalid key")
	for range 5 {
		i, ok, _ := p.Acquire(nil)
		if !ok || i != 1 {
			t.Fatalf("dead key used: %d", i)
		}
		p.Release(i)
	}
	if p.Status()[0].State != StateDead {
		t.Fatal("key 0 should be dead")
	}
	*now = now.Add(DefaultPolicy.AuthFailure)
	// Exactly one probe of key 0 even with key 1 busy.
	busy, _, _ := p.Acquire(func(i int) bool { return i == 0 })
	probe, ok, _ := p.Acquire(nil)
	if !ok || probe != 0 {
		t.Fatalf("expected probe of key 0, got %d", probe)
	}
	again, _, _ := p.Acquire(nil)
	if again != 1 {
		t.Fatalf("dead key probed twice, got %d", again)
	}
	p.Release(busy)
	p.Release(probe)
	p.Release(again)
	p.Success(0)
	if p.Status()[0].State != StateHealthy {
		t.Fatal("successful probe should revive the key")
	}
}

func TestOtherClassesDontTouchKeys(t *testing.T) {
	p, _ := newPool("a")
	p.Failure(0, provider.ClassUpstream5xx, 0, "boom")
	p.Failure(0, provider.ClassTimeout, 0, "slow")
	if _, ok, _ := p.Acquire(nil); !ok {
		t.Fatal("a 5xx should not cool the key")
	}
}
