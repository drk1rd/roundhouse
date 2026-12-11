package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/secret"
)

// ProviderSpec is a provider without its keys, as stored and as sent by
// the admin API.
type ProviderSpec struct {
	Type        string            `json:"type"`
	BaseURL     string            `json:"base_url,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Region      string            `json:"region,omitempty"`
	Project     string            `json:"project,omitempty"`   // vertex
	AuthMode    string            `json:"auth_mode,omitempty"` // bedrock: iam_role | env | profile | static
	AuthProfile string            `json:"auth_profile,omitempty"`
	APIVersion  string            `json:"api_version,omitempty"`
	MaxTokens   int               `json:"max_tokens,omitempty"`
	PricingSync string            `json:"pricing_sync,omitempty"`
	Prices      map[string]Price  `json:"prices,omitempty"`
}

// Price is USD per million tokens.
type Price struct {
	Input       float64 `json:"input"`
	Output      float64 `json:"output"`
	CachedInput float64 `json:"cached_input,omitempty"`
}

// KeyInfo describes a stored key without revealing it.
type KeyInfo struct {
	Label     string    `json:"label"`
	Hint      string    `json:"hint"`
	CreatedAt time.Time `json:"created_at,omitzero"`
}

// Provider is a stored provider.
type Provider struct {
	Name string `json:"name"`
	ProviderSpec
	Keys      []KeyInfo `json:"keys"`
	CreatedAt time.Time `json:"created_at,omitzero"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// NewKey is a key to store.
type NewKey struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// AWSCredentials are bedrock static credentials, stored as one sealed key.
type AWSCredentials struct {
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	SessionToken    string `json:"session_token,omitempty"`
}

// awsLabel is the key label holding bedrock static credentials.
const awsLabel = "aws"

// ModelSpec is a model alias as stored and as sent by the admin API.
type ModelSpec struct {
	Strategy    string       `json:"strategy,omitempty"`
	Targets     []TargetSpec `json:"targets"`
	MaxAttempts int          `json:"max_attempts,omitempty"`
	TTFT        string       `json:"ttft,omitempty"`
	Idle        string       `json:"idle,omitempty"`
	Total       string       `json:"total,omitempty"`
	CacheTTL    string       `json:"cache_ttl,omitempty"`
	CacheScope  string       `json:"cache_scope,omitempty"`
	HedgeAfter  string       `json:"hedge_after,omitempty"` // a duration or "auto"
	// Semantic cache: an embedding model on this gateway and a similarity
	// threshold. Needs CacheTTL.
	CacheEmbeddingModel string   `json:"cache_embedding_model,omitempty"`
	CacheThreshold      float64  `json:"cache_threshold,omitempty"`
	ShadowModel         string   `json:"shadow_model,omitempty"`
	ShadowPercent       float64  `json:"shadow_percent,omitempty"`
	FailOverOn          []string `json:"fail_over_on,omitempty"` // empty_reply, invalid_json
}

// TargetSpec is one target of a model alias.
type TargetSpec struct {
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	Weight        *int   `json:"weight,omitempty"`
	ContextWindow int    `json:"context_window,omitempty"`
}

// Model is a stored model alias.
type Model struct {
	Alias string `json:"alias"`
	ModelSpec
	CreatedAt time.Time `json:"created_at,omitzero"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// Errors the admin API maps to status codes.
var (
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")
	ErrNoSecret = errors.New("set server.secret_key to store provider keys in the database")
)

// Querier is a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Store reads and writes the catalog.
type Store struct {
	DB     *pgxpool.Pool
	Sealer *Sealer // nil: provider keys cannot be stored or read
}

// Tx runs f in a transaction.
func (s *Store) Tx(ctx context.Context, f func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.DB, f)
}

// Providers lists stored providers with key hints.
func (s *Store) Providers(ctx context.Context, q Querier) ([]Provider, error) {
	rows, err := q.Query(ctx, `SELECT p.name, p.spec, p.created_at, p.updated_at,
		coalesce(jsonb_agg(jsonb_build_object('label', k.label, 'hint', k.hint, 'created_at', k.created_at)
			ORDER BY k.label) FILTER (WHERE k.label IS NOT NULL), '[]')
		FROM providers p LEFT JOIN provider_keys k ON k.provider = p.name
		GROUP BY p.name ORDER BY p.name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Provider, error) {
		var p Provider
		var spec, keys []byte
		if err := r.Scan(&p.Name, &spec, &p.CreatedAt, &p.UpdatedAt, &keys); err != nil {
			return p, err
		}
		if err := json.Unmarshal(spec, &p.ProviderSpec); err != nil {
			return p, err
		}
		return p, json.Unmarshal(keys, &p.Keys)
	})
}

// Models lists stored model aliases.
func (s *Store) Models(ctx context.Context, q Querier) ([]Model, error) {
	rows, err := q.Query(ctx, `SELECT alias, spec, created_at, updated_at FROM models ORDER BY alias`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Model, error) {
		var m Model
		var spec []byte
		if err := r.Scan(&m.Alias, &spec, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return m, err
		}
		return m, json.Unmarshal(spec, &m.ModelSpec)
	})
}

// Load returns the stored providers (keys decrypted) and models in config
// form, ready for config.WithCatalog.
func (s *Store) Load(ctx context.Context, q Querier) (map[string]config.Provider, map[string]config.Model, error) {
	ps, err := s.Providers(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	providers := map[string]config.Provider{}
	if len(ps) > 0 && s.Sealer == nil {
		return nil, nil, fmt.Errorf("the database has providers but server.secret_key is not set")
	}
	for _, p := range ps {
		rows, err := q.Query(ctx, `SELECT label, secret FROM provider_keys WHERE provider = $1 ORDER BY created_at, label`, p.Name)
		if err != nil {
			return nil, nil, err
		}
		type sealed struct {
			label  string
			secret []byte
		}
		keys, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (sealed, error) {
			var k sealed
			return k, r.Scan(&k.label, &k.secret)
		})
		if err != nil {
			return nil, nil, err
		}
		cp := ToConfig(p.ProviderSpec)
		for _, k := range keys {
			plain, err := s.Sealer.Open(k.secret, p.Name+"/"+k.label)
			if err != nil {
				return nil, nil, fmt.Errorf("provider %s, key %s: %w", p.Name, k.label, err)
			}
			if p.Type == "bedrock" && k.label == awsLabel {
				var c AWSCredentials
				if err := json.Unmarshal(plain, &c); err != nil {
					return nil, nil, err
				}
				cp.Auth.AccessKeyID = secret.Secret(c.AccessKeyID)
				cp.Auth.SecretAccessKey = secret.Secret(c.SecretAccessKey)
				cp.Auth.SessionToken = secret.Secret(c.SessionToken)
				continue
			}
			cp.Keys = append(cp.Keys, config.ProviderKey{Label: k.label, Value: secret.Secret(plain)})
		}
		providers[p.Name] = cp
	}
	ms, err := s.Models(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	models := map[string]config.Model{}
	for _, m := range ms {
		cm, err := ModelToConfig(m.ModelSpec)
		if err != nil {
			return nil, nil, fmt.Errorf("model %s: %w", m.Alias, err)
		}
		models[m.Alias] = cm
	}
	return providers, models, nil
}

// ToConfig converts a provider spec (without keys).
func ToConfig(p ProviderSpec) config.Provider {
	cp := config.Provider{
		Type: p.Type, BaseURL: p.BaseURL, Headers: p.Headers, Region: p.Region, Project: p.Project,
		APIVersion: p.APIVersion, MaxTokens: p.MaxTokens, PricingSync: p.PricingSync,
		Auth: config.BedrockAuth{Mode: p.AuthMode, Profile: p.AuthProfile},
	}
	if p.Type == "bedrock" && cp.Auth.Mode == "" {
		cp.Auth.Mode = "iam_role"
	}
	if len(p.Prices) > 0 {
		cp.Prices = map[string]config.ModelPrice{}
		for m, pr := range p.Prices {
			cp.Prices[m] = config.ModelPrice{Input: pr.Input, Output: pr.Output, CachedInput: pr.CachedInput}
		}
	}
	return cp
}

// ModelToConfig converts a model spec.
func ModelToConfig(m ModelSpec) (config.Model, error) {
	cm := config.Model{Strategy: m.Strategy, Retry: config.Retry{MaxAttempts: m.MaxAttempts}}
	for _, t := range m.Targets {
		cm.Targets = append(cm.Targets, config.Target{Provider: t.Provider, Model: t.Model, Weight: t.Weight, ContextWindow: t.ContextWindow})
	}
	for _, d := range []struct {
		s   string
		dst *config.Duration
	}{{m.TTFT, &cm.Timeouts.TTFT}, {m.Idle, &cm.Timeouts.Idle}, {m.Total, &cm.Timeouts.Total}} {
		if d.s == "" {
			continue
		}
		v, err := config.ParseDuration(d.s)
		if err != nil {
			return cm, err
		}
		*d.dst = config.Duration(v)
	}
	if m.CacheTTL != "" {
		v, err := config.ParseDuration(m.CacheTTL)
		if err != nil {
			return cm, err
		}
		cm.Cache = &config.ModelCache{TTL: config.Duration(v), Scope: m.CacheScope}
		if m.CacheEmbeddingModel != "" {
			cm.Cache.Semantic = &config.SemanticCache{EmbeddingModel: m.CacheEmbeddingModel, Threshold: m.CacheThreshold}
		}
	}
	if m.HedgeAfter != "" {
		cm.Hedge = &config.Hedge{After: m.HedgeAfter}
	}
	cm.FailOverOn = m.FailOverOn
	if m.ShadowModel != "" {
		cm.Shadow = &config.Shadow{Model: m.ShadowModel, Percent: m.ShadowPercent}
	}
	return cm, nil
}

// CreateProvider stores a new provider with its keys.
func (s *Store) CreateProvider(ctx context.Context, tx pgx.Tx, name string, spec ProviderSpec, keys []NewKey, aws *AWSCredentials) error {
	if s.Sealer == nil && (len(keys) > 0 || aws != nil) {
		return ErrNoSecret
	}
	b, _ := json.Marshal(spec)
	if _, err := tx.Exec(ctx, `INSERT INTO providers (name, spec) VALUES ($1, $2)`, name, b); err != nil {
		return mapErr(err)
	}
	for _, k := range keys {
		if err := s.AddKey(ctx, tx, name, k); err != nil {
			return err
		}
	}
	if aws != nil {
		return s.SetAWS(ctx, tx, name, *aws)
	}
	return nil
}

// UpdateProvider replaces a provider's spec (keys are kept).
func (s *Store) UpdateProvider(ctx context.Context, tx pgx.Tx, name string, spec ProviderSpec) error {
	b, _ := json.Marshal(spec)
	tag, err := tx.Exec(ctx, `UPDATE providers SET spec = $2, updated_at = now() WHERE name = $1`, name, b)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteProvider removes a provider and its keys.
func (s *Store) DeleteProvider(ctx context.Context, tx pgx.Tx, name string) error {
	tag, err := tx.Exec(ctx, `DELETE FROM providers WHERE name = $1`, name)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// AddKey encrypts and stores a provider key.
func (s *Store) AddKey(ctx context.Context, tx pgx.Tx, provider string, k NewKey) error {
	if s.Sealer == nil {
		return ErrNoSecret
	}
	sealed, err := s.Sealer.Seal([]byte(k.Value), provider+"/"+k.Label)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO provider_keys (provider, label, secret, hint) VALUES ($1, $2, $3, $4)`,
		provider, k.Label, sealed, Hint(k.Value)); err != nil {
		return mapErr(err)
	}
	_, err = tx.Exec(ctx, `UPDATE providers SET updated_at = now() WHERE name = $1`, provider)
	return err
}

// SetAWS stores bedrock static credentials.
func (s *Store) SetAWS(ctx context.Context, tx pgx.Tx, provider string, c AWSCredentials) error {
	if s.Sealer == nil {
		return ErrNoSecret
	}
	b, _ := json.Marshal(c) //nolint:gosec // encrypted on the next line; never stored or sent in the clear
	sealed, err := s.Sealer.Seal(b, provider+"/"+awsLabel)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO provider_keys (provider, label, secret, hint) VALUES ($1, $2, $3, $4)
		ON CONFLICT (provider, label) DO UPDATE SET secret = EXCLUDED.secret, hint = EXCLUDED.hint, created_at = now()`,
		provider, awsLabel, sealed, Hint(c.AccessKeyID))
	return err
}

// DeleteKey removes a provider key.
func (s *Store) DeleteKey(ctx context.Context, tx pgx.Tx, provider, label string) error {
	tag, err := tx.Exec(ctx, `DELETE FROM provider_keys WHERE provider = $1 AND label = $2`, provider, label)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// PutModel creates or replaces a model alias. create reports whether it
// must not exist yet.
func (s *Store) PutModel(ctx context.Context, tx pgx.Tx, alias string, spec ModelSpec, create bool) error {
	b, _ := json.Marshal(spec)
	if create {
		_, err := tx.Exec(ctx, `INSERT INTO models (alias, spec) VALUES ($1, $2)`, alias, b)
		return mapErr(err)
	}
	tag, err := tx.Exec(ctx, `UPDATE models SET spec = $2, updated_at = now() WHERE alias = $1`, alias, b)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteModel removes a model alias.
func (s *Store) DeleteModel(ctx context.Context, tx pgx.Tx, alias string) error {
	tag, err := tx.Exec(ctx, `DELETE FROM models WHERE alias = $1`, alias)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func mapErr(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return ErrExists
	}
	return err
}
