package proxy

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/drk1rd/roundhouse/internal/cache"
	"github.com/drk1rd/roundhouse/internal/reqctx"
	"github.com/drk1rd/roundhouse/internal/router"
	"github.com/drk1rd/roundhouse/internal/usage"
)

type cacheMode int

const (
	cacheOff     cacheMode = iota // not cached: off for this model, a stream, or no-store
	cacheHit                      // answered from the cache
	cacheMiss                     // not found; store the answer
	cacheRefresh                  // client asked to skip the lookup but store the answer
)

// cacheable endpoints: their non-streaming answers depend only on the body.
// (The Responses API can refer to server-side state, so it is left out.)
var cacheable = map[string]bool{"chat": true, "embeddings": true, "messages": true}

// cacheLookup decides whether this request uses the cache and, if so, looks
// it up. Clients control it with X-Gateway-Cache: no-store (skip entirely)
// or refresh (don't read, but store the new answer).
func (h *Handler) cacheLookup(r *http.Request, o op, route *router.Route, rec *usage.Record, body []byte) (string, cacheMode, *cache.Entry) {
	mc := route.Model.Cache
	if h.Cache == nil || mc == nil || rec.Stream || !cacheable[o.name()] {
		return "", cacheOff, nil
	}
	directive := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Gateway-Cache")))
	if directive == "no-store" {
		return "", cacheOff, nil
	}
	scope := reqctx.From(r.Context()).Key.Name
	if mc.Scope == "global" {
		scope = "*"
	}
	key := cache.Key(scope, o.name(), body)
	if directive == "refresh" || directive == "no-cache" {
		return key, cacheRefresh, nil
	}
	if e, ok := h.Cache.Get(r.Context(), key); ok {
		return key, cacheHit, e
	}
	return key, cacheMiss, nil
}

// serveCached answers from a cache entry and records the request. A hit
// uses no tokens and costs nothing.
func (h *Handler) serveCached(w http.ResponseWriter, rec *usage.Record, e *cache.Entry, label string) {
	hd := w.Header()
	hd.Set("Content-Type", "application/json")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("X-Gateway-Cache", label)
	hd.Set("X-Gateway-Provider", e.Provider)
	hd.Set("X-Gateway-Upstream-Model", e.UpstreamModel)
	hd.Set("X-Gateway-Attempts", "0")
	hd.Set("Age", strconv.Itoa(int(time.Since(e.CreatedAt).Seconds())))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(e.Body) //nolint:gosec // a JSON API response (application/json, nosniff), as the upstream sent it
	rec.Status, rec.HTTPStatus, rec.CacheHit = usage.StatusOK, http.StatusOK, true
	rec.Provider, rec.UpstreamModel = "cache", e.UpstreamModel
	rec.Latency = time.Since(rec.CreatedAt)
	h.record(w, rec)
}

// cacheStore keeps a successful answer.
func (h *Handler) cacheStore(r *http.Request, route *router.Route, rec *usage.Record, body []byte, key string) {
	if body == nil || rec.Status != usage.StatusOK || rec.HTTPStatus != http.StatusOK {
		return
	}
	h.Cache.Set(r.Context(), key, &cache.Entry{
		Body: body, Provider: rec.Provider, UpstreamModel: rec.UpstreamModel, CreatedAt: time.Now(),
	}, route.Model.Cache.TTL.D())
}
