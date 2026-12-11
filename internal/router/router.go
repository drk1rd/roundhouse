// Package router turns a requested model name into an ordered list of
// (provider, upstream model) targets.
package router

import (
	"fmt"
	"sort"
	"strings"

	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/provider"
)

// Target is a resolved (upstream, model) pair.
type Target struct {
	Upstream provider.Upstream
	Model    string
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
	tmpl   []config.Target
}

// Router resolves model names. It is read-only after New and safe for
// concurrent use.
type Router struct {
	exact     map[string]*Route
	wildcards []wildcard // longest prefix first
	upstreams map[string]provider.Upstream
}

// New builds a Router from validated config and the constructed upstreams.
func New(models map[string]config.Model, upstreams map[string]provider.Upstream) (*Router, error) {
	r := &Router{exact: map[string]*Route{}, upstreams: upstreams}
	for alias, m := range models {
		if prefix, ok := strings.CutSuffix(alias, "*"); ok {
			r.wildcards = append(r.wildcards, wildcard{
				prefix: prefix,
				route:  &Route{Alias: alias, Model: m},
				tmpl:   m.Targets,
			})
			continue
		}
		route := &Route{Alias: alias, Model: m}
		for _, t := range m.Targets {
			up, ok := upstreams[t.Provider]
			if !ok {
				return nil, fmt.Errorf("router: unknown provider %q", t.Provider)
			}
			route.Targets = append(route.Targets, Target{Upstream: up, Model: t.Model})
		}
		r.exact[alias] = route
	}
	for _, w := range r.wildcards {
		for _, t := range w.tmpl {
			if _, ok := upstreams[t.Provider]; !ok {
				return nil, fmt.Errorf("router: unknown provider %q", t.Provider)
			}
		}
	}
	sort.Slice(r.wildcards, func(i, j int) bool {
		return len(r.wildcards[i].prefix) > len(r.wildcards[j].prefix)
	})
	return r, nil
}

// Resolve finds the route for a model name. Exact aliases win; then the
// longest matching wildcard, whose "*" part replaces "$1" in target models.
func (r *Router) Resolve(model string) (*Route, bool) {
	if rt, ok := r.exact[model]; ok {
		return rt, true
	}
	for _, w := range r.wildcards {
		rest, ok := strings.CutPrefix(model, w.prefix)
		if !ok || rest == "" {
			continue
		}
		rt := &Route{Alias: w.route.Alias, Model: w.route.Model}
		for _, t := range w.tmpl {
			rt.Targets = append(rt.Targets, Target{
				Upstream: r.upstreams[t.Provider],
				Model:    strings.ReplaceAll(t.Model, "$1", rest),
			})
		}
		return rt, true
	}
	return nil, false
}

// Aliases lists the exact (non-wildcard) aliases, sorted.
func (r *Router) Aliases() []string {
	out := make([]string, 0, len(r.exact))
	for a := range r.exact {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}
