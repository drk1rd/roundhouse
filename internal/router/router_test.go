package router

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/health"
	"github.com/drk1rd/roundhouse/internal/keys"
	"github.com/drk1rd/roundhouse/internal/provider"
)

type fakeUp struct{ name string }

func (f fakeUp) Name() string   { return f.name }
func (fakeUp) Keys() *keys.Pool { return nil }
func (fakeUp) Chat(context.Context, []byte, bool, int) (*provider.Response, error) {
	return nil, nil
}

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func ups() map[string]Upstream {
	return map[string]Upstream{"a": fakeUp{"a"}, "b": fakeUp{"b"}, "c": fakeUp{"c"}}
}

func intp(i int) *int { return &i }

func TestResolve(t *testing.T) {
	r, err := New(map[string]config.Model{
		"smart":         {Targets: []config.Target{{Provider: "a", Model: "a/b"}, {Provider: "b", Model: "c"}}},
		"openrouter/*":  {Targets: []config.Target{{Provider: "a", Model: "$1"}}},
		"openrouter/x*": {Targets: []config.Target{{Provider: "b", Model: "x-$1"}}},
	}, ups())
	if err != nil {
		t.Fatal(err)
	}
	rt, ok := r.Resolve("smart")
	if !ok || len(rt.Targets) != 2 || rt.Targets[1].Upstream.Name() != "b" || rt.Targets[0].Weight != 1 {
		t.Fatalf("smart: %+v", rt)
	}
	rt, ok = r.Resolve("openrouter/anthropic/claude")
	if !ok || rt.Targets[0].Model != "anthropic/claude" {
		t.Fatalf("wildcard: %+v", rt)
	}
	rt, ok = r.Resolve("openrouter/xyz")
	if !ok || rt.Targets[0].Model != "x-yz" || rt.Alias != "openrouter/x*" {
		t.Fatalf("longest prefix should win: %+v", rt)
	}
	if rt2, _ := r.Resolve("openrouter/x1"); rt2.Targets[0].Model != "x-1" || rt.Targets[0].Model != "x-yz" {
		t.Fatal("wildcard routes must not share target slices")
	}
	if _, ok := r.Resolve("openrouter/"); ok {
		t.Fatal("empty wildcard part should not match")
	}
	if _, ok := r.Resolve("nope"); ok {
		t.Fatal("unknown model resolved")
	}
	if a := r.Aliases(); len(a) != 1 || a[0] != "smart" {
		t.Fatalf("aliases = %v", a)
	}
}

func TestWeightedOrder(t *testing.T) {
	r, _ := New(map[string]config.Model{"w": {Strategy: "weighted", Targets: []config.Target{
		{Provider: "a", Model: "a", Weight: intp(3)},
		{Provider: "b", Model: "b", Weight: intp(1)},
		{Provider: "c", Model: "c", Weight: intp(0)},
	}}}, ups())
	rt, _ := r.Resolve("w")
	first := map[string]int{}
	for range 4000 {
		o := rt.Order(OrderInput{})
		first[o[0].Model]++
		if o[2].Model != "c" {
			t.Fatal("weight 0 must always be last")
		}
	}
	// Expect ~3000 vs ~1000.
	if first["a"] < 2700 || first["a"] > 3300 || first["c"] != 0 {
		t.Fatalf("first picks = %v", first)
	}
}

func TestLowestLatencyOrder(t *testing.T) {
	reg := health.NewRegistry(health.DefaultBreaker, discard)
	r, _ := New(map[string]config.Model{"l": {Strategy: "lowest_latency", Targets: []config.Target{
		{Provider: "a", Model: "a"}, {Provider: "b", Model: "b"}, {Provider: "c", Model: "c"},
	}}}, ups())
	rt, _ := r.Resolve("l")
	now := time.Now()
	reg.Get("a", "a").Record(now, health.Success, false, true, 300*time.Millisecond, "")
	reg.Get("b", "b").Record(now, health.Success, false, true, 100*time.Millisecond, "")
	// c is unmeasured, so it goes first to get measured.
	counts := map[string]int{}
	for range 1000 {
		o := rt.Order(OrderInput{Stream: true, Health: reg})
		counts[o[0].Model+o[1].Model+o[2].Model]++
	}
	if counts["cba"] < 900 {
		t.Fatalf("orders = %v, want mostly c,b,a", counts)
	}
	reg.Get("c", "c").Record(now, health.Success, false, true, 200*time.Millisecond, "")
	counts = map[string]int{}
	for range 1000 {
		o := rt.Order(OrderInput{Stream: true, Health: reg})
		counts[o[0].Model]++
	}
	if counts["b"] < 900 {
		t.Fatalf("fastest should lead: %v", counts)
	}
}

type prices map[string]float64

func (p prices) Estimate(provider, model string, prompt, completion int) (float64, bool) {
	v, ok := p[model]
	return v * float64(prompt+completion), ok
}

func TestLowestCostOrder(t *testing.T) {
	r, _ := New(map[string]config.Model{"c": {Strategy: "lowest_cost", Targets: []config.Target{
		{Provider: "a", Model: "pricey"}, {Provider: "b", Model: "unknown"}, {Provider: "c", Model: "cheap"},
	}}}, ups())
	rt, _ := r.Resolve("c")
	o := rt.Order(OrderInput{Prices: prices{"pricey": 3, "cheap": 1}, PromptTokens: func() int { return 100 }, OutputTokens: 10})
	if got := o[0].Model + "," + o[1].Model + "," + o[2].Model; got != "cheap,pricey,unknown" {
		t.Fatalf("order = %s", got)
	}
}

// adaptive prefers a slower target that works over a faster one that fails.
func TestAdaptiveOrder(t *testing.T) {
	reg := health.NewRegistry(health.BreakerConfig{}, discard) // breaker off: only scores matter
	r, _ := New(map[string]config.Model{"x": {Strategy: "adaptive", Targets: []config.Target{
		{Provider: "a", Model: "a"}, {Provider: "b", Model: "b"}, {Provider: "c", Model: "c"},
	}}}, ups())
	rt, _ := r.Resolve("x")
	now := time.Now()
	for range 10 {
		reg.Get("a", "a").Record(now, health.Success, false, false, 100*time.Millisecond, "")
		reg.Get("a", "a").Record(now, health.Failure, false, false, 0, "boom")
		reg.Get("b", "b").Record(now, health.Success, false, false, 400*time.Millisecond, "")
	}
	reg.Get("c", "c").Record(now, health.Success, false, false, 900*time.Millisecond, "")
	counts := map[string]int{}
	for range 1000 {
		counts[rt.Order(OrderInput{Health: reg})[0].Model]++
	}
	if counts["b"] < 900 {
		t.Fatalf("the reliable target should lead: %v", counts)
	}
	if er, _ := reg.Get("a", "a").ErrorRate(); er < 0.3 {
		t.Fatalf("error rate of a = %v", er)
	}
}
