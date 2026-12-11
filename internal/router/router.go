// Package router turns a requested model name into an ordered list of
// (provider, upstream model) targets.
package router

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/health"
	"github.com/drk1rd/roundhouse/internal/keys"
	"github.com/drk1rd/roundhouse/internal/provider"
)

// Upstream is one configured provider account with a pool of keys. Every
// upstream speaks OpenAI chat completions; the optional interfaces below
// add other endpoints.
type Upstream interface {
	Name() string
	Keys() *keys.Pool
	// Chat sends an OpenAI-format chat request (model already set) with key
	// i and returns the reply in OpenAI format.
	Chat(ctx context.Context, body []byte, stream bool, key int) (*provider.Response, error)
}

// Embedder serves OpenAI-format /embeddings.
type Embedder interface {
	Embeddings(ctx context.Context, body []byte, key int) (*provider.Response, error)
}

// MessagesNative serves Anthropic-format /v1/messages as-is (no translation),
// so features such as prompt caching and extended thinking pass through.
type MessagesNative interface {
	Messages(ctx context.Context, body []byte, stream bool, key int) (*provider.Response, error)
}

// ResponsesNative serves the OpenAI Responses API as-is.
type ResponsesNative interface {
	Responses(ctx context.Context, body []byte, stream bool, key int) (*provider.Response, error)
}

// Passthrough sends a request to another path of the provider's API
// (images, audio, rerank) as it is.
type Passthrough interface {
	Pass(ctx context.Context, path, contentType string, body []byte, stream bool, key int) (*provider.Response, error)
}

// Target is a resolved (upstream, model) pair.
type Target struct {
	Upstream      Upstream
	Model         string
	Weight        int // weighted strategy; 0 = fallback only
	ContextWindow int // tokens; 0 = unknown
}

// Route is what a requested model resolves to.
type Route struct {
	Alias   string // the alias that matched, e.g. "smart" or "openrouter/*"
	Targets []Target
	Model   config.Model
}

type wildcard struct {
	prefix string
	route  *Route
}

// Router resolves model names. It is safe for concurrent use; Replace swaps
// its whole table at once, so a request sees either the old or the new
// models, never a mix.
type Router struct {
	t atomic.Pointer[table]
}

type table struct {
	exact     map[string]*Route
	wildcards []wildcard // longest prefix first
}

// Replace makes r route like other.
func (r *Router) Replace(other *Router) { r.t.Store(other.t.Load()) }

// New builds a Router from validated config and the constructed upstreams.
func New(models map[string]config.Model, upstreams map[string]Upstream) (*Router, error) {
	r := &table{exact: map[string]*Route{}}
	for alias, m := range models {
		route := &Route{Alias: alias, Model: m}
		for _, t := range m.Targets {
			up, ok := upstreams[t.Provider]
			if !ok {
				return nil, fmt.Errorf("router: unknown provider %q", t.Provider)
			}
			w := 1
			if t.Weight != nil {
				w = *t.Weight
			}
			route.Targets = append(route.Targets, Target{Upstream: up, Model: t.Model, Weight: w, ContextWindow: t.ContextWindow})
		}
		if prefix, ok := strings.CutSuffix(alias, "*"); ok {
			r.wildcards = append(r.wildcards, wildcard{prefix: prefix, route: route})
			continue
		}
		r.exact[alias] = route
	}
	sort.Slice(r.wildcards, func(i, j int) bool {
		return len(r.wildcards[i].prefix) > len(r.wildcards[j].prefix)
	})
	rt := &Router{}
	rt.t.Store(r)
	return rt, nil
}

// Resolve finds the route for a model name. Exact aliases win; then the
// longest matching wildcard, whose "*" part replaces "$1" in target models.
func (r *Router) Resolve(model string) (*Route, bool) {
	t := r.t.Load()
	if rt, ok := t.exact[model]; ok {
		return rt, true
	}
	for _, w := range t.wildcards {
		rest, ok := strings.CutPrefix(model, w.prefix)
		if !ok || rest == "" {
			continue
		}
		rt := &Route{Alias: w.route.Alias, Model: w.route.Model, Targets: make([]Target, len(w.route.Targets))}
		for i, t := range w.route.Targets {
			t.Model = strings.ReplaceAll(t.Model, "$1", rest)
			rt.Targets[i] = t
		}
		return rt, true
	}
	return nil, false
}

// Aliases lists the exact (non-wildcard) aliases, sorted.
func (r *Router) Aliases() []string {
	t := r.t.Load()
	out := make([]string, 0, len(t.exact))
	for a := range t.exact {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

// exploreRate is how often lowest_latency tries a random target first, so
// a target that was slow once gets measured again.
const exploreRate = 0.05

// Pricer estimates what a request would cost on a target.
type Pricer interface {
	Estimate(provider, model string, prompt, completion int) (float64, bool)
}

// OrderInput is what strategies may look at.
type OrderInput struct {
	Stream       bool
	Health       *health.Registry
	Prices       Pricer
	PromptTokens func() int // estimated lazily; only lowest_cost needs it
	OutputTokens int        // max_tokens, or a typical reply length
}

// Order returns the targets in the order to try them, per the strategy.
// Failover always continues through the rest of the list.
func (rt *Route) Order(in OrderInput) []Target {
	ts := append([]Target(nil), rt.Targets...)
	if len(ts) < 2 {
		return ts
	}
	switch rt.Model.Strategy {
	case "weighted":
		weightedShuffle(ts)
	case "lowest_latency":
		lowestLatency(ts, in.Stream, in.Health)
	case "lowest_cost":
		lowestCost(ts, in)
	case "adaptive":
		adaptive(ts, in.Stream, in.Health)
	}
	return ts
}

// lowestCost orders by estimated cost for this request. Targets with no
// known price go last, in config order.
func lowestCost(ts []Target, in OrderInput) {
	prompt := in.PromptTokens()
	key := make([]float64, len(ts))
	for i, t := range ts {
		if c, ok := in.Prices.Estimate(t.Upstream.Name(), t.Model, prompt, in.OutputTokens); ok {
			key[i] = -c // byKey sorts descending
		} else {
			key[i] = math.Inf(-1)
		}
	}
	sort.Stable(byKey{ts, key})
}

// weightedShuffle orders targets randomly in proportion to weight
// (Efraimidis-Spirakis). Weight-0 targets go last, in config order.
func weightedShuffle(ts []Target) {
	key := make([]float64, len(ts))
	for i, t := range ts {
		if t.Weight <= 0 {
			key[i] = -1 - float64(i)/float64(len(ts)) // keep config order
			continue
		}
		key[i] = math.Pow(rand.Float64(), 1/float64(t.Weight)) //nolint:gosec // load spreading, not security
	}
	sort.Sort(byKey{ts, key})
}

// lowestLatency puts never-measured targets first (to measure them), then
// the fastest. Now and then one target is tried first at random.
func lowestLatency(ts []Target, stream bool, reg *health.Registry) {
	key := make([]float64, len(ts))
	for i, t := range ts {
		ms, ok := reg.Get(t.Upstream.Name(), t.Model).Latency(stream)
		if !ok {
			ms = -1
		}
		key[i] = -ms // byKey sorts descending
	}
	sort.Stable(byKey{ts, key})
	if rand.Float64() < exploreRate { //nolint:gosec // load spreading, not security
		j := 1 + rand.IntN(len(ts)-1) //nolint:gosec
		ts[0], ts[j] = ts[j], ts[0]
	}
}

// adaptive ranks targets by expected latency, inflated by their recent
// error rate: a target failing 10% of attempts counts as three times
// slower. Unmeasured targets get the best measured score, so they are tried
// early enough to be measured; config order breaks ties. Now and then one
// target is tried first at random.
func adaptive(ts []Target, stream bool, reg *health.Registry) {
	const errWeight = 20
	key := make([]float64, len(ts))
	best, any := math.Inf(1), false
	for i, t := range ts {
		h := reg.Get(t.Upstream.Name(), t.Model)
		ms, ok := h.Latency(stream)
		if !ok {
			key[i] = math.NaN()
			continue
		}
		er, _ := h.ErrorRate()
		score := max(ms, 1) * (1 + errWeight*er)
		key[i] = -score
		best, any = min(best, score), true
	}
	for i := range key {
		if math.IsNaN(key[i]) {
			if any {
				key[i] = -best
			} else {
				key[i] = 0
			}
		}
	}
	sort.Stable(byKey{ts, key})
	if rand.Float64() < exploreRate { //nolint:gosec // load spreading, not security
		j := 1 + rand.IntN(len(ts)-1) //nolint:gosec
		ts[0], ts[j] = ts[j], ts[0]
	}
}

// byKey sorts targets by key, highest first.
type byKey struct {
	ts  []Target
	key []float64
}

func (b byKey) Len() int           { return len(b.ts) }
func (b byKey) Less(i, j int) bool { return b.key[i] > b.key[j] }
func (b byKey) Swap(i, j int) {
	b.ts[i], b.ts[j] = b.ts[j], b.ts[i]
	b.key[i], b.key[j] = b.key[j], b.key[i]
}
