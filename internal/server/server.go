// Package server wires the HTTP routes and middleware.
package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/drk1rd/roundhouse/internal/admin"
	"github.com/drk1rd/roundhouse/internal/alerts"
	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/audit"
	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/batches"
	"github.com/drk1rd/roundhouse/internal/budget"
	"github.com/drk1rd/roundhouse/internal/cache"
	"github.com/drk1rd/roundhouse/internal/catalog"
	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/export"
	"github.com/drk1rd/roundhouse/internal/forecast"
	"github.com/drk1rd/roundhouse/internal/guardrails"
	"github.com/drk1rd/roundhouse/internal/health"
	"github.com/drk1rd/roundhouse/internal/keys"
	"github.com/drk1rd/roundhouse/internal/mcp"
	"github.com/drk1rd/roundhouse/internal/metrics"
	"github.com/drk1rd/roundhouse/internal/orgs"
	"github.com/drk1rd/roundhouse/internal/pricing"
	"github.com/drk1rd/roundhouse/internal/prompts"
	"github.com/drk1rd/roundhouse/internal/proxy"
	"github.com/drk1rd/roundhouse/internal/ratelimit"
	"github.com/drk1rd/roundhouse/internal/reqctx"
	"github.com/drk1rd/roundhouse/internal/router"
	"github.com/drk1rd/roundhouse/internal/semcache"
	"github.com/drk1rd/roundhouse/internal/shared"
	"github.com/drk1rd/roundhouse/internal/sso"
	"github.com/drk1rd/roundhouse/internal/store"
	"github.com/drk1rd/roundhouse/internal/usage"
	"github.com/drk1rd/roundhouse/internal/version"
)

// Server is the Roundhouse HTTP server.
type Server struct {
	cfg             *config.Config
	log             *slog.Logger
	keys            *auth.Store
	api             *proxy.Handler
	topo            *atomic.Pointer[topology] // providers, key pools and routes in use
	router          *router.Router            // stable; its table is swapped
	catalog         *catalog.Store            // nil without a database
	catMu           sync.Mutex                // serialises catalog changes
	catLoaded       atomic.Bool               // the database's catalog has been loaded
	catLoadedLogged bool
	keyPolicy       keys.Policy
	onKeyEvent      func(provider, key string, parked bool, msg string)
	health          *health.Registry
	prices          *pricing.Catalog
	metrics         *metrics.Metrics
	db              *pgxpool.Pool
	dbKeys          *auth.DBKeys
	budgets         *budget.Tracker
	alerts          *alerts.Notifier
	shared          *shared.Client
	clickhouse      *export.ClickHouse
	writer          *usage.Writer
	draining        atomic.Bool
	mcp             *mcp.Gateway
	sso             *sso.Provider // nil: admin token only
	audit           *audit.Log
	orgs            *orgs.Store
	batches         *batches.Handler                           // nil without a database
	fileProviders   atomic.Pointer[map[string]config.Provider] // re-read secrets, if any
}

// Options are the parts built outside the server.
type Options struct {
	DB     *pgxpool.Pool  // nil: no usage history
	Writer *usage.Writer  // stores usage records; nil without a DB
	Shared *shared.Client // nil: single instance, state in memory
	Sink   usage.Sink     // an extra sink (tests)
}

// New builds a Server from validated config.
func New(cfg *config.Config, log *slog.Logger, opts Options) (*Server, error) {
	rel := cfg.Reliability
	kc := rel.KeyCooldown
	policy := keys.Policy{
		RateLimitBase: kc.RateLimitBase.D(), RateLimitMax: kc.RateLimitMax.D(),
		AuthFailure: kc.AuthFailure.D(), Payment: kc.Payment.D(),
	}
	cb := rel.CircuitBreaker
	reg := health.NewRegistry(health.BreakerConfig{
		Enabled: *cb.Enabled, Window: cb.Window.D(), MinRequests: cb.MinRequests,
		FailureRate: cb.FailureRate, OpenFor: cb.OpenFor.D(), MaxOpenFor: cb.MaxOpenFor.D(),
	}, log)

	prices := pricing.New(nil, log)
	topo := new(atomic.Pointer[topology])

	m := metrics.New()
	m.WatchState(func() map[string]*keys.Pool {
		if t := topo.Load(); t != nil {
			return t.pools
		}
		return nil
	}, reg)
	var specs []guardrails.Spec
	for _, g := range cfg.Guardrails {
		specs = append(specs, guardrails.Spec{Name: g.Name, Type: g.Type, Action: g.Action, Detectors: g.Detectors,
			Patterns: g.Patterns, Models: g.Models, Keys: g.Keys, Stage: g.Stage, Mode: g.Mode, OnError: g.OnError,
			Timeout: g.Timeout.D(), URL: g.URL, Headers: g.Headers, Model: g.Model, Categories: g.Categories,
			Threshold: g.Threshold, Entities: g.Entities, Language: g.Language, Policy: g.Policy})
	}
	guard, err := guardrails.Compile(specs)
	if err != nil {
		return nil, err
	}
	var limiter ratelimit.Limiter = ratelimit.NewMemory()
	// Always present: models with caching can be added at runtime. An
	// unused memory cache costs nothing.
	var respCache cache.Store
	if opts.Shared != nil {
		respCache = opts.Shared.Cache(cfg.Cache.MaxEntryBytes)
	} else {
		mem := cache.NewMemory(cfg.Cache.MaxBytes, cfg.Cache.MaxEntryBytes)
		m.WatchCache(mem.Stats)
		respCache = mem
	}
	if opts.Shared != nil {
		limiter = opts.Shared.Limiter()
	}
	keyStore := auth.NewStore(cfg.VirtualKeys, log)
	budgets := budget.New(opts.DB, log)
	var dbKeys *auth.DBKeys
	if opts.DB != nil {
		dbKeys = &auth.DBKeys{DB: opts.DB, Store: keyStore}
	}
	if opts.Shared != nil {
		budgets.Shared = opts.Shared.Spend()
		if dbKeys != nil {
			dbKeys.Changed = func() { opts.Shared.PublishKeysChanged(context.Background()) }
		}
	}
	notifier := newNotifier(cfg, log)
	keyHook := func(provider, key string, parked bool, msg string) {
		if parked {
			notifier.Notify(alerts.Event{Kind: alerts.KeyParked, Severity: alerts.Critical, Subject: provider + "/" + key,
				Title:  fmt.Sprintf("Provider key %s/%s was rejected", provider, key),
				Text:   "Traffic moved to other keys and targets. It is tried again later. Provider said: " + msg,
				Fields: map[string]string{"provider": provider, "key": key}})
		} else {
			notifier.Notify(alerts.Event{Kind: alerts.KeyRecovered, Severity: alerts.Info, Subject: provider + "/" + key,
				Title: fmt.Sprintf("Provider key %s/%s works again", provider, key), Text: "It is back in rotation."})
		}
	}
	reg.OnChange = func(provider, model string, open bool, lastErr string) {
		if open {
			notifier.Notify(alerts.Event{Kind: alerts.CircuitOpen, Severity: alerts.Warning, Subject: provider + "/" + model,
				Title:  fmt.Sprintf("%s/%s keeps failing; traffic is skipping it", provider, model),
				Text:   "Requests fall back to other targets until a probe succeeds. Last error: " + lastErr,
				Fields: map[string]string{"provider": provider, "model": model}})
		} else {
			notifier.Notify(alerts.Event{Kind: alerts.CircuitClosed, Severity: alerts.Info, Subject: provider + "/" + model,
				Title: fmt.Sprintf("%s/%s recovered", provider, model), Text: "It receives traffic again."})
		}
	}
	ar := cfg.Alerts.ErrorRate
	sinks := usage.Multi{m, budgets, &alerts.Watcher{
		N: notifier, Keys: keyStore.Get, Spent: budgets.Spent, Thresholds: cfg.Alerts.BudgetThresholds,
		Errors: alerts.ErrorRate{Threshold: ar.Threshold, Window: ar.Window.D(), MinRequests: ar.MinRequests},
	}}
	if *cfg.Usage.LogRequests {
		sinks = append(sinks, usage.LogSink{Log: log})
	}
	if opts.Writer != nil {
		sinks = append(sinks, opts.Writer)
		m.WatchWriter(opts.Writer)
	}
	var ch *export.ClickHouse
	if cfg.ClickHouse.URL != "" {
		c := cfg.ClickHouse
		ch, err = export.NewClickHouse(export.ClickHouseConfig{URL: c.URL, Database: c.Database, Table: c.Table, User: c.User, Password: c.Password}, log)
		if err != nil {
			return nil, err
		}
		sinks = append(sinks, ch)
		m.WatchExport("clickhouse", func() (int64, int64) { return ch.Written.Load(), ch.Dropped.Load() })
	}
	if opts.Sink != nil {
		sinks = append(sinks, opts.Sink)
	}

	var cat *catalog.Store
	if opts.DB != nil {
		cat = &catalog.Store{DB: opts.DB}
		if !cfg.Server.SecretKey.Empty() {
			if cat.Sealer, err = catalog.NewSealer(cfg.Server.SecretKey.Reveal()); err != nil {
				return nil, err
			}
		}
	}
	s := &Server{
		cfg:        cfg,
		topo:       topo,
		router:     &router.Router{},
		catalog:    cat,
		keyPolicy:  policy,
		onKeyEvent: keyHook,
		log:        log,
		keys:       keyStore,
		dbKeys:     dbKeys,
		budgets:    budgets,
		alerts:     notifier,
		shared:     opts.Shared,
		clickhouse: ch,
		writer:     opts.Writer,
		health:     reg,
		prices:     prices,
		metrics:    m,
		db:         opts.DB,
		api: &proxy.Handler{
			Health: reg, Prices: prices, Sink: sinks, Log: log,
			Limits: limiter, Budgets: budgets, Cache: respCache, Guard: guard, OnGuardrail: m.Guardrail,
			Payloads:     payloadPolicy(cfg),
			MaxBodyBytes: cfg.Server.MaxBodyBytes, RetryBackoff: rel.RetryBackoff.D(),
			Retries: retryBudget(rel.RetryBudget),
		},
	}
	s.api.Router = s.router
	s.mcp = s.newMCPGateway()
	s.audit = &audit.Log{DB: opts.DB, Log: log}
	s.orgs = &orgs.Store{DB: opts.DB}
	if opts.Shared != nil {
		s.orgs.Changed = func() { opts.Shared.PublishKeysChanged(context.Background()) }
	}
	s.api.Orgs = s.orgs
	s.api.Semantic = &semcache.Index{DB: opts.DB, Log: log}
	s.api.Prompts = &prompts.Store{DB: opts.DB}
	if opts.Shared != nil {
		s.api.Prompts.Changed = func() { opts.Shared.PublishKeysChanged(context.Background()) }
	}
	if opts.DB != nil {
		discount := 0.5
		if d := cfg.Batches.Discount; d != nil {
			discount = *d
		}
		s.batches = &batches.Handler{DB: opts.DB, Default: cfg.Batches.Provider, Discount: discount, Prices: prices,
			Sink: sinks, Log: log, MaxBytes: 512 << 20, Upstream: s.batchUpstream}
	}
	guard.Judge = s.api.Judge
	guard.OnError = func(rule string, err error) { log.Warn("guardrail check failed", "guardrail", rule, "err", err) }
	guard.OnAsync = func(rule, key, model, reason string) {
		m.Guardrail(rule, "flag")
		log.Warn("guardrail flagged a request", "guardrail", rule, "key", key, "model", model, "reason", reason)
		notifier.Notify(alerts.Event{Kind: alerts.GuardrailFlag, Severity: alerts.Warning, Subject: rule + "/" + key,
			Title: "Guardrail " + rule + " flagged a request", Text: key + " (" + model + "): " + reason,
			Fields: map[string]string{"guardrail": rule, "application": key, "model": model}})
	}
	budgets.Groups = func(key string) []string {
		k, ok := s.keys.Get(key)
		if !ok {
			return nil
		}
		return s.orgs.ChainNames(k)
	}
	if c := cfg.Server.SSO; c != nil {
		signKey := cfg.Server.SecretKey.Reveal()
		if signKey == "" {
			signKey = cfg.Server.AdminToken.Reveal()
		}
		s.sso = sso.New(*c, signKey)
		s.sso.OnLogin = s.auditLogin
	}
	// Start with the config file's providers and models; the database's are
	// added once it is reachable (see Start).
	t, err := s.build(context.Background(), nil, nil)
	if err != nil {
		return nil, err
	}
	s.install(t)
	return s, nil
}

// Start runs background jobs (price sync, partition maintenance) until ctx
// ends.
func (s *Server) Start(ctx context.Context) {
	s.audit.Start(ctx)
	go s.orgs.Run(ctx, 30*time.Second)
	go s.api.Semantic.Run(ctx, 15*time.Second)
	go s.api.Prompts.Run(ctx, 30*time.Second)
	if s.batches != nil {
		go s.batches.Run(ctx, 2*time.Minute)
	}
	if s.db != nil {
		al := s.cfg.Alerts
		w := &forecast.Watcher{DB: s.db, Notifier: s.alerts, Log: s.log, SpikeFactor: 3, SpikeMinUSD: 1, Forecast: true,
			Keys: s.keys.List, Limits: s.orgs.Limits, Groups: s.orgs.Groups}
		if al.SpendSpike.Factor != nil {
			w.SpikeFactor = *al.SpendSpike.Factor
		}
		if al.SpendSpike.MinUSD != nil {
			w.SpikeMinUSD = *al.SpendSpike.MinUSD
		}
		if al.Forecast != nil {
			w.Forecast = *al.Forecast
		}
		go w.Run(ctx, 10*time.Minute)
	}
	go s.prices.Run(ctx, s.priceSources, s.cfg.Pricing.SyncInterval.D(), &http.Client{Timeout: 30 * time.Second})
	go s.alerts.Run(ctx)
	if s.clickhouse != nil {
		go s.clickhouse.Run(ctx)
	}
	if s.shared != nil {
		go s.budgets.RunShared(ctx, time.Second)
		if s.dbKeys != nil {
			go s.shared.OnKeysChanged(ctx, func() {
				if err := s.dbKeys.Load(ctx); err != nil {
					s.log.Warn("reloading virtual keys after a change notice failed", "err", err)
				}
				if err := s.reloadCatalog(ctx); err != nil {
					s.log.Warn("reloading providers and models after a change notice failed", "err", err)
				}
				_ = s.api.Prompts.Load(ctx)
				if err := s.orgs.Load(ctx); err != nil {
					s.log.Warn("reloading teams and tiers after a change notice failed", "err", err)
				}
			})
		}
	}
	if s.writer != nil {
		go s.alerts.WatchWriter(ctx, s.writer, 30*time.Second)
	}

	if s.catalog != nil {
		go s.runCatalog(ctx, 30*time.Second)
	}
	if s.dbKeys != nil {
		go func() {
			// Retry quickly until the first load works (the schema may still
			// be migrating), then reload every 30s to pick up other nodes.
			for ctx.Err() == nil {
				if err := s.dbKeys.Load(ctx); err == nil {
					s.log.Info("virtual keys loaded from the database", "keys", len(s.keys.List()))
					break
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(2 * time.Second):
				}
			}
			// The schema exists now, so budgets can be seeded from history.
			go s.budgets.Run(ctx, time.Minute)
			s.dbKeys.Run(ctx, 30*time.Second)
		}()
	}

	if s.db != nil {
		go func() {
			t := time.NewTicker(time.Hour)
			defer t.Stop()
			for { // the first run happens at startup, after migrations
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
				if err := store.Maintain(ctx, s.db, time.Now(), s.cfg.Usage.Retention.D(), s.log); err != nil && ctx.Err() == nil {
					s.log.Error("partition maintenance failed", "err", err)
				}
				if n, err := store.PrunePayloads(ctx, s.db, time.Now(), s.cfg.Payloads.Retention.D()); err != nil && ctx.Err() == nil {
					s.log.Error("payload pruning failed", "err", err)
				} else if n > 0 {
					s.log.Info("deleted old stored payloads", "rows", n)
				}
			}
		}()
	}
}

// payloadPolicy returns nil unless payload logging is on.
func payloadPolicy(cfg *config.Config) *proxy.PayloadPolicy {
	p := cfg.Payloads
	if !p.Enabled {
		return nil
	}
	return &proxy.PayloadPolicy{MaxBytes: int(p.MaxBytes), Models: p.Models, Keys: p.Keys}
}

// Prices exposes the catalogue (for tests and the admin API).
func (s *Server) Prices() *pricing.Catalog { return s.prices }

// Handler returns the root handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.healthz)
	mux.HandleFunc("/readyz", s.readyz)
	mux.Handle("/v1/chat/completions", s.authed(method(http.MethodPost, s.api.ChatCompletions)))
	mux.Handle("/v1/models", s.authed(method(http.MethodGet, s.api.Models)))
	mux.Handle("/v1/embeddings", s.authed(method(http.MethodPost, s.api.Embeddings)))
	mux.Handle("/v1/responses", s.authed(method(http.MethodPost, s.api.Responses)))
	mux.Handle("/v1/messages", s.authed(method(http.MethodPost, s.api.Messages)))
	mux.Handle("/v1/messages/count_tokens", s.authed(method(http.MethodPost, s.api.CountTokens)))
	mux.Handle("/mcp", s.authed(s.mcp))
	mux.Handle("/v1/images/generations", s.authed(method(http.MethodPost, s.api.Images)))
	mux.Handle("/v1/images/edits", s.authed(method(http.MethodPost, s.api.ImageEdits)))
	mux.Handle("/v1/audio/speech", s.authed(method(http.MethodPost, s.api.Speech)))
	mux.Handle("/v1/audio/transcriptions", s.authed(method(http.MethodPost, s.api.Transcriptions)))
	mux.Handle("/v1/audio/translations", s.authed(method(http.MethodPost, s.api.Translations)))
	mux.Handle("/v1/rerank", s.authed(method(http.MethodPost, s.api.Rerank)))
	if s.batches != nil {
		s.batches.Register(mux, s.authed)
	}
	if s.db != nil {
		(&admin.Feedback{DB: s.db}).RegisterClient(mux, s.authed)
	}
	if s.adminEnabled() {
		s.registerAccess(mux)
		mux.Handle("/admin/api/providers", s.admin(method(http.MethodGet, s.providersStatus)))
		s.registerSettings(mux)
		s.registerMCPSettings(mux)
		(&admin.Keys{Store: s.keys, DB: s.dbKeys, Budgets: s.budgets, Log: s.log}).Register(mux, s.admin)
		(&admin.Groups{Store: s.orgs, Keys: s.keys, Budgets: s.budgets}).Register(mux, s.admin)
		mux.Handle("GET /admin/api/forecast", s.admin(http.HandlerFunc(s.forecast)))
		if s.db != nil {
			(&admin.Feedback{DB: s.db}).Register(mux, s.admin)
		}
		(&admin.Prompts{Store: s.api.Prompts, Actor: func(r *http.Request) string {
			if a := actorOf(r.Context()); a != nil {
				return a.Name
			}
			return ""
		}}).Register(mux, s.admin)
		if s.db != nil {
			(&admin.Handler{DB: s.db, Log: s.log, PayloadsEnabled: s.cfg.Payloads.Enabled}).Register(mux, s.admin)
		} else {
			mux.Handle("/admin/api/usage", s.admin(http.HandlerFunc(noDB)))
			mux.Handle("/admin/api/usage/", s.admin(http.HandlerFunc(noDB)))
			mux.Handle("/admin/api/requests", s.admin(http.HandlerFunc(noDB)))
			mux.Handle("/admin/api/requests/", s.admin(http.HandlerFunc(noDB)))
		}
	}
	if s.adminEnabled() && *s.cfg.Server.Dashboard {
		s.dashboard(mux)
	}
	if !s.cfg.Server.MetricsToken.Empty() {
		mux.Handle("/metrics", s.bearer(s.cfg.Server.MetricsToken.Reveal(), "metrics", s.metrics.Handler()))
	}
	mux.Handle("/e/", s.privateEndpoint(mux))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		apierr.Write(w, apierr.New(http.StatusNotFound, apierr.TypeNotFound, "unknown_url",
			"Unknown request URL: "+r.Method+" "+r.URL.Path+"."))
	})
	return s.recoverer(s.requestID(mux))
}

// Drain marks the server not ready, so load balancers stop sending traffic
// before shutdown.
func (s *Server) Drain() { s.draining.Store(true) }

// NewHTTPServer returns an http.Server with safe timeouts. There is no write
// timeout because streams may run for many minutes; each request is bounded
// by its model's total timeout instead.
func NewHTTPServer(addr string, h http.Handler, log *slog.Logger) *http.Server {
	var p http.Protocols
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true) // h2c, for proxies that speak it
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		Protocols:         &p,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": version.Version})
}

// readyz reports ready unless draining. The database state is shown but
// doesn't make the gateway unready: requests still work while it is down,
// and usage spills to disk until it is back.
func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	if s.draining.Load() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "draining"})
		return
	}
	if s.catalog != nil && !s.catLoaded.Load() {
		// Models defined in the database are not known yet.
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "loading"})
		return
	}
	out := map[string]string{"status": "ready", "database": "not_configured", "redis": "not_configured"}
	if s.shared != nil {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		out["redis"] = "ok"
		if err := s.shared.Ping(ctx); err != nil {
			out["redis"] = "unreachable"
		}
		cancel()
	}
	if s.db != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		out["database"] = "ok"
		if err := s.db.Ping(ctx); err != nil {
			out["database"] = "unreachable"
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// requestID gives every request a fresh UUIDv7. A client's own X-Request-Id
// is kept as the trace id when trust_request_id is on.
func (s *Server) requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info := &reqctx.Info{ID: reqctx.NewID()}
		if s.cfg.Server.TrustRequestID {
			if v := r.Header.Get("X-Request-Id"); v != "" && len(v) <= 128 && printable(v) {
				info.TraceID = v
			}
		}
		w.Header().Set("X-Request-Id", info.ID)
		next.ServeHTTP(w, r.WithContext(reqctx.With(r.Context(), info)))
	})
}

// authed requires a valid virtual key and merges the request's tags.
func (s *Server) authed(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info := reqctx.From(r.Context())
		if info.Key != nil { // already authenticated by a private endpoint URL
			info.Tags = s.groupTags(info.Key, mergeTags(info.Key.Tags, r.Header.Get("X-Gateway-Tags")))
			next.ServeHTTP(w, r)
			return
		}
		key, msg := s.keys.Authenticate(r)
		if key == nil {
			e := apierr.Unauthorized(msg)
			if strings.HasPrefix(r.URL.Path, "/v1/messages") {
				proxy.WriteAnthropicError(w, e) // Anthropic SDKs expect their own shape
			} else {
				apierr.Write(w, e)
			}
			return
		}
		info.Key = key
		info.Tags = s.groupTags(key, mergeTags(key.Tags, r.Header.Get("X-Gateway-Tags")))
		next.ServeHTTP(w, r)
	})
}

// bearer requires a fixed token, compared in constant time.
func (s *Server) bearer(token, what string, next http.Handler) http.Handler {
	want := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, tok, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		got := sha256.Sum256([]byte(tok))
		if !strings.EqualFold(scheme, "Bearer") || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			apierr.Write(w, apierr.Unauthorized("Invalid "+what+" token."))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func noDB(w http.ResponseWriter, _ *http.Request) {
	apierr.Write(w, apierr.New(http.StatusServiceUnavailable, apierr.TypeServer, "no_database",
		"Usage history needs database.url in the config."))
}

// providersStatus shows every provider key's state and every target's
// circuit, so operators can see why traffic is going where it is.
func (s *Server) providersStatus(w http.ResponseWriter, _ *http.Request) {
	type prov struct {
		Name string           `json:"name"`
		Keys []keys.KeyStatus `json:"keys"`
	}
	out := struct {
		Providers []prov                `json:"providers"`
		Targets   []health.TargetStatus `json:"targets"`
	}{Targets: s.health.Status(time.Now())}
	pools := s.topo.Load().pools
	names := make([]string, 0, len(pools))
	for n := range pools {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		out.Providers = append(out.Providers, prov{Name: n, Keys: pools[n].Status()})
	}
	live := out.Targets[:0] // drop circuits of removed providers
	for _, t := range out.Targets {
		if pools[t.Provider] != nil {
			live = append(live, t)
		}
	}
	out.Targets = live
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(v)
				}
				s.log.LogAttrs(context.Background(), slog.LevelError, "panic",
					slog.Any("panic", v), slog.String("request_id", reqctx.From(r.Context()).ID),
					slog.String("stack", string(debug.Stack())))
				apierr.Write(w, apierr.Internal())
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func method(m string, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != m {
			w.Header().Set("Allow", m)
			apierr.Write(w, apierr.New(http.StatusMethodNotAllowed, apierr.TypeInvalidRequest, "method_not_allowed",
				"Method "+r.Method+" is not allowed; use "+m+"."))
			return
		}
		h(w, r)
	})
}

// mergeTags parses "k=v,k2=v2". Tags set on the key win over request tags,
// so a client can't relabel its own usage.
func mergeTags(keyTags map[string]string, header string) map[string]string {
	if header == "" {
		return keyTags
	}
	out := map[string]string{}
	for i, part := range strings.Split(header, ",") {
		if i >= 20 {
			break
		}
		k, v, _ := strings.Cut(part, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if k == "" || len(k) > 64 || len(v) > 256 || !printable(k) || !printable(v) {
			continue
		}
		out[k] = v
	}
	for k, v := range keyTags {
		out[k] = v
	}
	return out
}

func printable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// newNotifier builds the alert notifier; without webhooks alerts are only
// logged.
func newNotifier(cfg *config.Config, log *slog.Logger) *alerts.Notifier {
	var hooks []alerts.Webhook
	for _, h := range cfg.Alerts.Webhooks {
		w := alerts.Webhook{URL: h.URL, Format: h.Format, Kinds: map[alerts.Kind]bool{}}
		for _, e := range h.Events {
			w.Kinds[alerts.Kind(e)] = true
		}
		hooks = append(hooks, w)
	}
	return alerts.New(hooks, cfg.Alerts.Cooldown.D(), log)
}

// retryBudget builds the proxy's retry budget from config (defaults applied
// by config.Load; a nil field means the default).
func retryBudget(c config.RetryBudget) *proxy.RetryBudget {
	b := &proxy.RetryBudget{Ratio: config.DefaultRetryBudgetRatio, MinPerSecond: config.DefaultRetryBudgetMin}
	if c.Ratio != nil {
		b.Ratio = *c.Ratio
	}
	if c.MinPerSecond != nil {
		b.MinPerSecond = *c.MinPerSecond
	}
	return b
}

// groupTags adds team and customer tags (and theirs) to a request's tags,
// without overriding tags the key or the request set.
func (s *Server) groupTags(k *auth.Key, tags map[string]string) map[string]string {
	extra := s.orgs.Tags(k)
	if len(extra) == 0 {
		return tags
	}
	out := make(map[string]string, len(tags)+len(extra)) // tags may be the key's own map
	for a, b := range tags {
		out[a] = b
	}
	tags = out
	for a, b := range extra {
		if _, ok := tags[a]; !ok {
			tags[a] = b
		}
	}
	return tags
}

// forecast projects spend to the end of the month for every application,
// team and customer.
func (s *Server) forecast(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		noDB(w, r)
		return
	}
	list, err := forecast.Compute(r.Context(), s.db, time.Now(), s.keys.List(), s.orgs.Limits, s.orgs.Groups())
	if err != nil {
		s.dbFail(w, err)
		return
	}
	if list == nil {
		list = []forecast.Entry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

// batchUpstream is a provider that can hold files and batches.
func (s *Server) batchUpstream(name string) (batches.Upstream, bool) {
	up, ok := s.topo.Load().ups[name]
	if !ok {
		return nil, false
	}
	b, ok := up.(batches.Upstream)
	return b, ok
}

// RefreshSecrets puts a re-read config file's provider keys and MCP
// credentials into service (for secrets rotated in a secret manager).
// Other changes to the file still need a restart.
func (s *Server) RefreshSecrets(ctx context.Context, fresh *config.Config) error {
	s.catMu.Lock()
	defer s.catMu.Unlock()
	providers := fresh.Providers
	s.fileProviders.Store(&providers)
	var dbProviders map[string]config.Provider
	var dbModels map[string]config.Model
	if s.catalog != nil && s.catLoaded.Load() {
		var err error
		if dbProviders, dbModels, err = s.catalog.Load(ctx, s.db); err != nil {
			return err
		}
	}
	t, err := s.build(ctx, dbProviders, dbModels)
	if err != nil {
		return err
	}
	s.install(t)
	var db map[string]config.MCPServer
	if s.catalog != nil {
		db, _ = s.catalog.LoadMCP(ctx, s.db)
	}
	s.mcp.Replace(mcpUpstreams(fresh.MCPServers, db))
	return nil
}
