package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/keys"
	"github.com/drk1rd/roundhouse/internal/pricing"
	"github.com/drk1rd/roundhouse/internal/provider/anthropic"
	"github.com/drk1rd/roundhouse/internal/provider/bedrock"
	"github.com/drk1rd/roundhouse/internal/provider/openaicompat"
	"github.com/drk1rd/roundhouse/internal/router"
)

// topology is everything that changes when providers or models change: the
// merged config, each provider's upstream and key pool, and the routes. It
// is built off to the side and swapped in whole.
type topology struct {
	cfg   *config.Config // the file's config plus the database's providers and models
	pools map[string]*keys.Pool
	ups   map[string]router.Upstream
	fps   map[string]string // provider fingerprints, to keep unchanged providers
	rt    *router.Router
}

// build validates the config file's providers and models together with the
// database's, and constructs a topology. Providers whose settings and keys
// did not change keep their upstream and key pool, so cooldowns, parked
// keys and in-flight counts carry over.
func (s *Server) build(ctx context.Context, providers map[string]config.Provider, models map[string]config.Model) (*topology, error) {
	base := s.cfg
	if fp := s.fileProviders.Load(); fp != nil {
		c := *s.cfg
		c.Providers = *fp
		base = &c
	}
	merged, err := base.WithCatalog(providers, models)
	if err != nil {
		return nil, err
	}
	prev := s.topo.Load()
	t := &topology{cfg: merged, pools: map[string]*keys.Pool{}, ups: map[string]router.Upstream{}, fps: map[string]string{}}
	for name, p := range merged.Providers {
		fp := fingerprint(p)
		t.fps[name] = fp
		if prev != nil && prev.fps[name] == fp {
			t.pools[name], t.ups[name] = prev.pools[name], prev.ups[name]
			continue
		}
		labels := make([]string, len(p.Keys))
		for i, k := range p.Keys {
			labels[i] = k.Label
		}
		if p.Type == "bedrock" {
			labels = []string{name + "-aws"} // one set of AWS credentials
		}
		if p.Type == "vertex" && len(p.Keys) == 0 {
			labels = []string{name + "-default-credentials"}
		}
		pool := keys.NewPool(name, labels, s.keyPolicy, s.log)
		pool.OnChange = s.onKeyEvent
		var up router.Upstream
		switch p.Type {
		case "anthropic":
			up = anthropic.New(name, p, pool)
		case "bedrock":
			bctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			b, err := bedrock.New(bctx, name, p, pool)
			cancel()
			if err != nil {
				return nil, fmt.Errorf("provider %s: %w", name, err)
			}
			up = b
		default: // openai_compat, azure_openai
			up = openaicompat.New(name, p, pool)
		}
		t.pools[name], t.ups[name] = pool, up
	}
	if t.rt, err = router.New(merged.Models, t.ups); err != nil {
		return nil, err
	}
	return t, nil
}

// install puts a built topology into service.
func (s *Server) install(t *topology) {
	prev := s.topo.Load()
	s.topo.Store(t)
	s.router.Replace(t.rt)
	static := map[string]map[string]pricing.Price{}
	for name, p := range t.cfg.Providers {
		for model, pr := range p.Prices {
			if static[name] == nil {
				static[name] = map[string]pricing.Price{}
			}
			static[name][model] = pricing.Price{Input: pr.Input / 1e6, Output: pr.Output / 1e6, CachedInput: pr.CachedInput / 1e6}
		}
	}
	s.prices.SetStatic(static)
	// A new provider with a synced catalogue gets its prices now rather
	// than at the next scheduled sync.
	if prev != nil {
		for _, src := range s.priceSources() {
			if _, had := prev.cfg.Providers[src.Provider]; !had {
				go func() {
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					if _, err := s.prices.SyncOpenRouter(ctx, src.Provider, src.URL, &http.Client{Timeout: 30 * time.Second}); err != nil {
						s.log.Warn("pricing sync for a new provider failed", "provider", src.Provider, "err", err)
					}
				}()
			}
		}
	}
}

// priceSources lists providers whose prices are synced.
func (s *Server) priceSources() []pricing.Source {
	var out []pricing.Source
	for name, p := range s.topo.Load().cfg.Providers {
		if p.PricingSync == "openrouter" {
			out = append(out, pricing.Source{Provider: name, URL: p.BaseURL + "/models"})
		}
	}
	return out
}

// reloadCatalog loads the database's providers and models and swaps them in.
func (s *Server) reloadCatalog(ctx context.Context) error {
	s.catMu.Lock()
	defer s.catMu.Unlock()
	providers, models, err := s.catalog.Load(ctx, s.db)
	if err != nil {
		return err
	}
	t, err := s.build(ctx, providers, models)
	if err != nil {
		return err
	}
	s.install(t)
	s.catLoaded.Store(true)
	return s.reloadMCP(ctx)
}

// errInvalid wraps a validation failure of a proposed catalog change.
type errInvalid struct{ err error }

func (e errInvalid) Error() string { return e.err.Error() }
func (e errInvalid) Unwrap() error { return e.err }

// changeCatalog applies f in a transaction, checks that the result is a
// valid configuration, commits, and swaps it in. If the result is invalid,
// nothing changes and the error says why.
func (s *Server) changeCatalog(ctx context.Context, f func(pgx.Tx) error) error {
	s.catMu.Lock()
	defer s.catMu.Unlock()
	var t *topology
	err := s.catalog.Tx(ctx, func(tx pgx.Tx) error {
		if err := f(tx); err != nil {
			return err
		}
		providers, models, err := s.catalog.Load(ctx, tx)
		if err != nil {
			return err
		}
		if t, err = s.build(ctx, providers, models); err != nil {
			return errInvalid{err}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.install(t)
	s.catLoaded.Store(true)
	if s.shared != nil {
		s.shared.PublishKeysChanged(context.Background()) // other instances reload keys and catalog
	}
	return nil
}

// runCatalog loads the database catalog as soon as the schema exists, then
// reloads it every interval to pick up changes made on other instances.
func (s *Server) runCatalog(ctx context.Context, every time.Duration) {
	wait := 2 * time.Second
	for ctx.Err() == nil {
		err := s.reloadCatalog(ctx)
		if err == nil && !s.catLoadedLogged {
			s.catLoadedLogged = true
			s.log.Info("providers and models loaded", "providers", len(s.topo.Load().cfg.Providers), "models", len(s.topo.Load().cfg.Models))
			wait = every
		} else if err != nil && ctx.Err() == nil {
			var pgErr interface{ SQLState() string }
			if s.catLoaded.Load() || !errors.As(err, &pgErr) {
				s.log.Error("loading providers and models from the database failed; keeping the current ones", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// fingerprint identifies a provider's settings and keys.
func fingerprint(p config.Provider) string {
	type key struct{ L, V string }
	v := struct {
		P    config.Provider
		Keys []key
		Auth []string
	}{P: p}
	v.P.Keys = nil
	for _, k := range p.Keys {
		v.Keys = append(v.Keys, key{k.Label, k.Value.Reveal()})
	}
	v.Auth = []string{p.Auth.AccessKeyID.Reveal(), p.Auth.SecretAccessKey.Reveal(), p.Auth.SessionToken.Reveal()}
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
