package router

import (
	"context"
	"net/http"
	"testing"

	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/provider"
)

type fakeUp struct{ name string }

func (f fakeUp) Name() string      { return f.name }
func (fakeUp) NumKeys() int        { return 1 }
func (fakeUp) KeyLabel(int) string { return "k" }
func (fakeUp) NextKey() int        { return 0 }
func (fakeUp) Do(context.Context, string, []byte, int) (*http.Response, error) {
	return nil, nil
}

func TestResolve(t *testing.T) {
	ups := map[string]provider.Upstream{"or": fakeUp{"or"}, "groq": fakeUp{"groq"}}
	r, err := New(map[string]config.Model{
		"smart":         {Targets: []config.Target{{Provider: "or", Model: "a/b"}, {Provider: "groq", Model: "c"}}},
		"openrouter/*":  {Targets: []config.Target{{Provider: "or", Model: "$1"}}},
		"openrouter/x*": {Targets: []config.Target{{Provider: "groq", Model: "x-$1"}}},
	}, ups)
	if err != nil {
		t.Fatal(err)
	}
	rt, ok := r.Resolve("smart")
	if !ok || len(rt.Targets) != 2 || rt.Targets[1].Upstream.Name() != "groq" {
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
