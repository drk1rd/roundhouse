package health

import (
	"io"
	"log/slog"
	"testing"
	"time"
)

func newTarget() *Target {
	r := NewRegistry(DefaultBreaker, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return r.Get("p", "m")
}

func TestBreakerOpensAndRecovers(t *testing.T) {
	tg := newTarget()
	now := time.Unix(1_000_000, 0)
	// 4 failures are below MinRequests (5): still closed.
	for range 4 {
		tg.Record(now, Failure, false, false, 0, "boom")
	}
	if ok, _ := tg.Allow(now); !ok {
		t.Fatal("opened before MinRequests")
	}
	tg.Record(now, Failure, false, false, 0, "boom")
	if ok, _ := tg.Allow(now); ok {
		t.Fatal("should be open after 5/5 failures")
	}
	// After OpenFor, exactly one probe is allowed.
	later := now.Add(31 * time.Second)
	ok, probe := tg.Allow(later)
	if !ok || !probe {
		t.Fatal("expected a half-open probe")
	}
	if ok, _ := tg.Allow(later); ok {
		t.Fatal("second concurrent probe allowed")
	}
	// Failed probe: open again for twice as long.
	tg.Record(later, Failure, true, false, 0, "still down")
	if ok, _ := tg.Allow(later.Add(59 * time.Second)); ok {
		t.Fatal("should still be open (60s backoff)")
	}
	ok, probe = tg.Allow(later.Add(61 * time.Second))
	if !ok || !probe {
		t.Fatal("expected a second probe")
	}
	tg.Record(later.Add(61*time.Second), Success, true, false, 10*time.Millisecond, "")
	if ok, probe := tg.Allow(later.Add(62 * time.Second)); !ok || probe {
		t.Fatal("should be closed after a good probe")
	}
}

func TestBreakerIgnoresNeutralAndOldFailures(t *testing.T) {
	tg := newTarget()
	now := time.Unix(2_000_000, 0)
	for range 10 {
		tg.Record(now, Neutral, false, false, 0, "")
	}
	for range 4 {
		tg.Record(now, Failure, false, false, 0, "x")
	}
	// Two minutes later the old failures are out of the window.
	later := now.Add(2 * time.Minute)
	tg.Record(later, Failure, false, false, 0, "x")
	if ok, _ := tg.Allow(later); !ok {
		t.Fatal("old failures should have expired")
	}
	// Mostly successes keep it closed.
	for range 10 {
		tg.Record(later, Success, false, false, time.Millisecond, "")
	}
	for range 3 {
		tg.Record(later, Failure, false, false, 0, "x")
	}
	if ok, _ := tg.Allow(later); !ok {
		t.Fatal("4/14 failures should not open the breaker")
	}
}

func TestLatencyEWMA(t *testing.T) {
	tg := newTarget()
	now := time.Now()
	if _, ok := tg.Latency(true); ok {
		t.Fatal("no data yet")
	}
	tg.Record(now, Success, false, true, 100*time.Millisecond, "")
	tg.Record(now, Success, false, true, 200*time.Millisecond, "")
	v, ok := tg.Latency(true)
	if !ok || v < 119 || v > 121 {
		t.Fatalf("ttft ewma = %v", v)
	}
	if _, ok := tg.Latency(false); ok {
		t.Fatal("stream and non-stream latencies must be separate")
	}
}
