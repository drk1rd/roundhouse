// Package metrics exposes Prometheus metrics.
//
// Labels use the route alias (e.g. "smart", "openrouter/*") rather than the
// requested or upstream model name, so a wildcard route can't create
// unbounded label values.
package metrics

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/drk1rd/roundhouse/internal/cache"
	"github.com/drk1rd/roundhouse/internal/health"
	"github.com/drk1rd/roundhouse/internal/keys"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// Metrics is a usage.Sink that turns records into Prometheus series.
type Metrics struct {
	Registry *prometheus.Registry

	requests *prometheus.CounterVec
	tokens   *prometheus.CounterVec
	cost     *prometheus.CounterVec
	duration *prometheus.HistogramVec
	ttft     *prometheus.HistogramVec
	attempts *prometheus.CounterVec
	guard    *prometheus.CounterVec
}

// New registers every metric.
func New() *Metrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	f := func(c prometheus.Collector) prometheus.Collector { reg.MustRegister(c); return c }
	buckets := []float64{.05, .1, .25, .5, 1, 2, 4, 8, 15, 30, 60, 120, 300}
	return &Metrics{
		Registry: reg,
		requests: f(prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "roundhouse_requests_total", Help: "Finished requests.",
		}, []string{"key", "route", "provider", "status"})).(*prometheus.CounterVec),
		tokens: f(prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "roundhouse_tokens_total", Help: "Tokens used, by type (prompt, completion, cached, reasoning).",
		}, []string{"key", "route", "provider", "type"})).(*prometheus.CounterVec),
		cost: f(prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "roundhouse_cost_usd_total", Help: "Spend in USD (provider-reported or catalogue price).",
		}, []string{"key", "route", "provider"})).(*prometheus.CounterVec),
		duration: f(prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "roundhouse_request_duration_seconds", Help: "Total request time.", Buckets: buckets,
		}, []string{"route", "provider", "stream"})).(*prometheus.HistogramVec),
		ttft: f(prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "roundhouse_ttft_seconds", Help: "Time to first token for streams.", Buckets: buckets,
		}, []string{"route", "provider"})).(*prometheus.HistogramVec),
		attempts: f(prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "roundhouse_attempts_total",
			Help: "Upstream attempts and skipped targets. result is ok, an error class, or skipped:<reason>.",
		}, []string{"route", "provider", "result"})).(*prometheus.CounterVec),
		guard: f(prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "roundhouse_guardrail_actions_total", Help: "Requests blocked and values redacted by guardrails.",
		}, []string{"rule", "action"})).(*prometheus.CounterVec),
	}
}

// Guardrail counts one guardrail action.
func (m *Metrics) Guardrail(rule, action string) { m.guard.WithLabelValues(rule, action).Inc() }

// Record implements usage.Sink.
func (m *Metrics) Record(r *usage.Record) {
	prov := r.Provider
	if prov == "" {
		prov = "none"
	}
	m.requests.WithLabelValues(r.VirtualKey, r.Route, prov, string(r.Status)).Inc()
	for typ, n := range map[string]int64{
		"prompt": r.PromptTokens, "completion": r.CompletionTokens,
		"cached": r.CachedTokens, "reasoning": r.ReasoningTokens,
	} {
		if n > 0 {
			m.tokens.WithLabelValues(r.VirtualKey, r.Route, prov, typ).Add(float64(n))
		}
	}
	if r.CostSource != "" && r.CostUSD > 0 {
		m.cost.WithLabelValues(r.VirtualKey, r.Route, prov).Add(r.CostUSD)
	}
	stream := "false"
	if r.Stream {
		stream = "true"
		if r.TTFT > 0 {
			m.ttft.WithLabelValues(r.Route, prov).Observe(r.TTFT.Seconds())
		}
	}
	m.duration.WithLabelValues(r.Route, prov, stream).Observe(r.Latency.Seconds())
	for _, a := range r.Attempts {
		result := "ok"
		switch {
		case a.Skipped != "":
			result = "skipped:" + a.Skipped
		case a.Class != "":
			result = a.Class
		}
		m.attempts.WithLabelValues(r.Route, a.Provider, result).Inc()
	}
}

// WatchState exports key and circuit state as gauges, read at scrape time.
// pools is called on every scrape, so providers added at runtime appear.
func (m *Metrics) WatchState(pools func() map[string]*keys.Pool, reg *health.Registry) {
	m.Registry.MustRegister(&stateCollector{pools: pools, health: reg})
}

// WatchWriter exports the usage writer's queue and counters.
func (m *Metrics) WatchWriter(w *usage.Writer) {
	g := func(name, help string, f func() float64) {
		m.Registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: name, Help: help}, f))
	}
	c := func(name, help string, f func() float64) {
		m.Registry.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{Name: name, Help: help}, f))
	}
	g("roundhouse_usage_queue_depth", "Usage records waiting to be written.", func() float64 { return float64(w.QueueDepth()) })
	c("roundhouse_usage_written_total", "Usage records written to Postgres.", func() float64 { return float64(w.Written.Load()) })
	c("roundhouse_usage_spilled_total", "Usage records spilled to disk.", func() float64 { return float64(w.Spilled.Load()) })
	c("roundhouse_usage_replayed_total", "Spilled usage records written later.", func() float64 { return float64(w.Replayed.Load()) })
	c("roundhouse_usage_failed_batches_total", "Batches that failed after retries.", func() float64 { return float64(w.FailedBatches.Load()) })
	c("roundhouse_usage_lost_total", "Usage records that could not be stored at all.", func() float64 { return float64(w.Lost.Load()) })
}

// WatchCache exports the response cache's counters.
func (m *Metrics) WatchCache(stats func() cache.Stats) {
	g := func(name, help string, f func(cache.Stats) float64, counter bool) {
		fn := func() float64 { return f(stats()) }
		if counter {
			m.Registry.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{Name: name, Help: help}, fn))
		} else {
			m.Registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: name, Help: help}, fn))
		}
	}
	g("roundhouse_cache_entries", "Responses in the cache.", func(s cache.Stats) float64 { return float64(s.Entries) }, false)
	g("roundhouse_cache_bytes", "Bytes used by the cache.", func(s cache.Stats) float64 { return float64(s.Bytes) }, false)
	g("roundhouse_cache_hits_total", "Cache hits.", func(s cache.Stats) float64 { return float64(s.Hits) }, true)
	g("roundhouse_cache_misses_total", "Cache misses.", func(s cache.Stats) float64 { return float64(s.Misses) }, true)
	g("roundhouse_cache_evictions_total", "Entries evicted to make room.", func(s cache.Stats) float64 { return float64(s.Evicted) }, true)
}

// WatchExport exports an external sink's written and dropped counters.
func (m *Metrics) WatchExport(name string, f func() (written, dropped int64)) {
	l := prometheus.Labels{"sink": name}
	m.Registry.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "roundhouse_export_written_total",
		Help: "Records written to an external sink.", ConstLabels: l}, func() float64 { w, _ := f(); return float64(w) }))
	m.Registry.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "roundhouse_export_dropped_total",
		Help: "Records an external sink could not take (they remain in Postgres).", ConstLabels: l}, func() float64 { _, d := f(); return float64(d) }))
}

// Handler serves /metrics.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{})
}

var (
	keyStateDesc = prometheus.NewDesc("roundhouse_provider_key_state",
		"1 for the key's current state (healthy, cooling, dead).", []string{"provider", "key", "state"}, nil)
	keyInflightDesc = prometheus.NewDesc("roundhouse_provider_key_in_flight",
		"Requests in flight per provider key.", []string{"provider", "key"}, nil)
	circuitDesc = prometheus.NewDesc("roundhouse_circuit_open",
		"1 while a (provider, model) circuit is open or half-open.", []string{"provider", "model"}, nil)
)

type stateCollector struct {
	pools  func() map[string]*keys.Pool
	health *health.Registry
}

func (s *stateCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- keyStateDesc
	ch <- keyInflightDesc
	ch <- circuitDesc
}

func (s *stateCollector) Collect(ch chan<- prometheus.Metric) {
	for name, p := range s.pools() {
		for _, k := range p.Status() {
			for _, st := range []keys.State{keys.StateHealthy, keys.StateCooling, keys.StateDead} {
				v := 0.0
				if k.State == st {
					v = 1
				}
				ch <- prometheus.MustNewConstMetric(keyStateDesc, prometheus.GaugeValue, v, name, k.Label, string(st))
			}
			ch <- prometheus.MustNewConstMetric(keyInflightDesc, prometheus.GaugeValue, float64(k.InFlight), name, k.Label)
		}
	}
	for _, t := range s.health.Status(time.Now()) {
		v := 0.0
		if t.State != health.Closed {
			v = 1
		}
		ch <- prometheus.MustNewConstMetric(circuitDesc, prometheus.GaugeValue, v, t.Provider, t.Model)
	}
}
