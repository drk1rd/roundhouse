// Package pricing knows what each (provider, model) costs and how big its
// context window is.
//
// Prices come from two places: the operator's config (always wins), and a
// periodic sync from providers that publish a catalogue (OpenRouter's
// /models). Provider-reported cost on a response (OpenRouter's usage.cost)
// beats both; this catalogue fills the gaps and powers lowest_cost routing.
package pricing

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Price is USD per token.
type Price struct {
	Input       float64
	Output      float64
	CachedInput float64 // 0 = same as Input
}

type info struct {
	price    Price
	hasPrice bool
	context  int
}

// Catalog is safe for concurrent use.
type Catalog struct {
	mu     sync.RWMutex
	synced map[string]map[string]info // provider -> model
	static map[string]map[string]Price
	log    *slog.Logger
}

// New builds a catalogue with the operator's fixed prices.
func New(static map[string]map[string]Price, log *slog.Logger) *Catalog {
	if static == nil {
		static = map[string]map[string]Price{}
	}
	return &Catalog{synced: map[string]map[string]info{}, static: static, log: log}
}

// SetStatic replaces the operator's fixed prices (when providers change).
func (c *Catalog) SetStatic(static map[string]map[string]Price) {
	if static == nil {
		static = map[string]map[string]Price{}
	}
	c.mu.Lock()
	c.static = static
	c.mu.Unlock()
}

// Price returns the price of a model, config first.
func (c *Catalog) Price(provider, model string) (Price, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if p, ok := c.static[provider][model]; ok {
		return p, true
	}
	i, ok := c.synced[provider][model]
	return i.price, ok && i.hasPrice
}

// ContextWindow returns the synced context length, or 0 if unknown.
func (c *Catalog) ContextWindow(provider, model string) int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.synced[provider][model].context
}

// Cost prices a finished request. cached is the part of prompt that was a
// cache hit. Reasoning tokens are already included in completion, as all
// OpenAI-compatible APIs report them.
func (c *Catalog) Cost(provider, model string, prompt, completion, cached int64) (float64, bool) {
	p, ok := c.Price(provider, model)
	if !ok {
		return 0, false
	}
	cachedPrice := p.CachedInput
	if cachedPrice == 0 {
		cachedPrice = p.Input
	}
	cached = min(cached, prompt)
	return float64(prompt-cached)*p.Input + float64(cached)*cachedPrice + float64(completion)*p.Output, true
}

// Estimate prices a request before it runs, for lowest_cost routing.
func (c *Catalog) Estimate(provider, model string, prompt, completion int) (float64, bool) {
	p, ok := c.Price(provider, model)
	if !ok {
		return 0, false
	}
	return float64(prompt)*p.Input + float64(completion)*p.Output, true
}

// Len is the number of synced models for a provider.
func (c *Catalog) Len(provider string) int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.synced[provider])
}

// Source is a provider whose catalogue is synced.
type Source struct {
	Provider string
	URL      string // e.g. https://openrouter.ai/api/v1/models
}

// Run syncs every source now and then every interval, until ctx ends.
// sources is called each time, so providers added later are synced too.
func (c *Catalog) Run(ctx context.Context, sources func() []Source, interval time.Duration, client *http.Client) {
	sync := func() {
		for _, s := range sources() {
			sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			n, err := c.SyncOpenRouter(sctx, s.Provider, s.URL, client)
			cancel()
			if err != nil {
				c.log.Warn("pricing sync failed; keeping previous prices", "provider", s.Provider, "err", err)
				continue
			}
			c.log.Info("pricing synced", "provider", s.Provider, "models", n)
		}
	}
	sync()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sync()
		}
	}
}

// openRouterModels is the part of GET /api/v1/models we use. Prices are
// USD-per-token strings; "-1" means variable (e.g. openrouter/auto).
type openRouterModels struct {
	Data []struct {
		ID            string `json:"id"`
		ContextLength int    `json:"context_length"`
		Pricing       struct {
			Prompt         string `json:"prompt"`
			Completion     string `json:"completion"`
			InputCacheRead string `json:"input_cache_read"`
		} `json:"pricing"`
	} `json:"data"`
}

// SyncOpenRouter loads an OpenRouter-format catalogue. The endpoint is
// public, so no key is sent.
func (c *Catalog) SyncOpenRouter(ctx context.Context, provider, url string, client *http.Client) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("status %d", resp.StatusCode)
	}
	var body openRouterModels
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&body); err != nil {
		return 0, fmt.Errorf("decode: %w", err)
	}
	if len(body.Data) == 0 {
		return 0, fmt.Errorf("empty catalogue")
	}
	m := make(map[string]info, len(body.Data))
	for _, d := range body.Data {
		in, okIn := perToken(d.Pricing.Prompt)
		out, okOut := perToken(d.Pricing.Completion)
		cached, _ := perToken(d.Pricing.InputCacheRead)
		m[d.ID] = info{
			price:    Price{Input: in, Output: out, CachedInput: cached},
			hasPrice: okIn && okOut,
			context:  d.ContextLength,
		}
	}
	c.mu.Lock()
	c.synced[provider] = m
	c.mu.Unlock()
	return len(m), nil
}

func perToken(s string) (float64, bool) {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}
