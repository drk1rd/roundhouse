// Package config loads and validates the Roundhouse YAML configuration.
package config

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/drk1rd/roundhouse/internal/secret"
	"github.com/drk1rd/roundhouse/internal/secrets"
)

// Config is the whole configuration file.
type Config struct {
	Server      Server              `yaml:"server"`
	Log         Log                 `yaml:"log"`
	Providers   map[string]Provider `yaml:"providers"`
	Models      map[string]Model    `yaml:"models"`
	VirtualKeys []VirtualKey        `yaml:"virtual_keys"`
	Reliability Reliability         `yaml:"reliability"`
	Database    Database            `yaml:"database"`
	Usage       Usage               `yaml:"usage"`
	Pricing     Pricing             `yaml:"pricing"`
	Cache       Cache               `yaml:"cache"`
	Alerts      Alerts              `yaml:"alerts"`
	Tracing     Tracing             `yaml:"tracing"`
	Redis       Redis               `yaml:"redis"`
	Guardrails  []Guardrail         `yaml:"guardrails"`
	ClickHouse  ClickHouse          `yaml:"clickhouse"`
	Payloads    Payloads            `yaml:"payloads"`
	// MCPServers are upstream MCP servers offered through the gateway's
	// /mcp endpoint.
	MCPServers map[string]MCPServer `yaml:"mcp_servers"`
	// Batches routes the Files and Batch APIs to a provider account.
	Batches Batches `yaml:"batches"`
}

// Batches configures /v1/files and /v1/batches.
type Batches struct {
	// Provider receives uploads and batches unless the request names
	// another with X-Gateway-Provider (keys with allow_overrides only).
	Provider string `yaml:"provider"`
	// Discount is the price factor for batch requests. Default 0.5 (the
	// usual 50% batch discount).
	Discount *float64 `yaml:"discount"`
}

// MCPServer is an upstream MCP server reached over Streamable HTTP.
type MCPServer struct {
	URL string `yaml:"url"`
	// Headers are sent on every call to the server (credentials, for
	// example). Applications never see them.
	Headers map[string]secret.Secret `yaml:"headers"`
	// Tools limits which of the server's tools are offered (globs). Empty: all.
	Tools []string `yaml:"tools"`
}

// Payloads controls storing request and response bodies (prompts and
// completions) in the database, for review in the console. Off by default.
type Payloads struct {
	Enabled   bool      `yaml:"enabled"`
	MaxBytes  int64     `yaml:"max_bytes"` // per request and per response; default 256 KiB
	Retention *Duration `yaml:"retention"` // default 30d; 0 keeps them
	Models    []string  `yaml:"models"`    // model alias globs; empty = all
	Keys      []string  `yaml:"keys"`      // virtual key name globs; empty = all
}

// ClickHouse, if set, also sends every request record to ClickHouse for
// analytics. Postgres remains the system of record.
type ClickHouse struct {
	URL      string        `yaml:"url"` // http://clickhouse:8123
	Database string        `yaml:"database"`
	Table    string        `yaml:"table"`
	User     string        `yaml:"user"`
	Password secret.Secret `yaml:"password"`
}

// Guardrail checks request text before it reaches a provider.
type Guardrail struct {
	Name      string   `yaml:"name"`
	Type      string   `yaml:"type"`      // regex (default) | webhook | openai_moderation | presidio | llm_judge
	Action    string   `yaml:"action"`    // block | redact
	Detectors []string `yaml:"detectors"` // email, credit_card, us_ssn, aws_access_key, private_key, api_key, prompt_injection
	Patterns  []string `yaml:"patterns"`  // regular expressions (RE2 syntax)
	Models    []string `yaml:"models"`    // model alias globs; empty = all
	Keys      []string `yaml:"keys"`      // virtual key name globs; empty = all

	Stage   string   `yaml:"stage"`    // input (default) | output (non-streaming replies)
	Mode    string   `yaml:"mode"`     // blocking (default) | async: check in the background, report only
	OnError string   `yaml:"on_error"` // allow (default) | block, when a checker cannot answer
	Timeout Duration `yaml:"timeout"`  // default 3s

	URL        string                   `yaml:"url"`
	Headers    map[string]secret.Secret `yaml:"headers"`
	Model      string                   `yaml:"model"`      // openai_moderation model, or llm_judge model name on this gateway
	Categories []string                 `yaml:"categories"` // openai_moderation
	Threshold  float64                  `yaml:"threshold"`  // openai_moderation and presidio scores
	Entities   []string                 `yaml:"entities"`   // presidio
	Language   string                   `yaml:"language"`   // presidio, default en
	Policy     string                   `yaml:"policy"`     // llm_judge: what is not allowed
}

// Redis lets several Roundhouse instances share rate limits, budget spend,
// the response cache and key changes. Optional for a single instance.
type Redis struct {
	URL    secret.Secret `yaml:"url"`    // redis://[:password@]host:6379/0 or rediss://
	Prefix string        `yaml:"prefix"` // key prefix; default "rh:"
}

// Tracing exports OpenTelemetry spans over OTLP/HTTP.
type Tracing struct {
	// Endpoint, e.g. http://otel-collector:4318 (path /v1/traces is added
	// unless one is given). Empty turns tracing off.
	Endpoint    string                   `yaml:"endpoint"`
	Headers     map[string]secret.Secret `yaml:"headers"` // e.g. an auth header for a hosted backend
	SampleRatio float64                  `yaml:"sample_ratio"`
	ServiceName string                   `yaml:"service_name"`
}

// Alerts sends notices about keys, circuits, budgets, errors and storage.
type Alerts struct {
	Webhooks []AlertWebhook `yaml:"webhooks"`
	// Cooldown: each (kind, subject) alert is sent at most this often.
	Cooldown Duration `yaml:"cooldown"`
	// BudgetThresholds: shares of a key's budget that trigger an alert.
	BudgetThresholds []float64 `yaml:"budget_thresholds"`
	ErrorRate        struct {
		Threshold   float64  `yaml:"threshold"`
		Window      Duration `yaml:"window"`
		MinRequests int      `yaml:"min_requests"`
	} `yaml:"error_rate"`
	// SpendSpike alerts when an application's last hour cost Factor times
	// its usual hour (and at least MinUSD). Factor 0 turns it off.
	SpendSpike struct {
		Factor *float64 `yaml:"factor"`
		MinUSD *float64 `yaml:"min_usd"`
	} `yaml:"spend_spike"`
	// Forecast alerts once a day when a monthly budget is on track to be
	// exceeded. Default true.
	Forecast *bool `yaml:"forecast"`
}

// AlertWebhook is one destination.
type AlertWebhook struct {
	URL    secret.Secret `yaml:"url"`
	Format string        `yaml:"format"` // slack | json (default)
	Events []string      `yaml:"events"` // empty = all
}

// Cache bounds the response cache. Caching itself is turned on per model.
type Cache struct {
	MaxBytes      int64 `yaml:"max_bytes"`       // default 256 MiB
	MaxEntryBytes int64 `yaml:"max_entry_bytes"` // default 1 MiB
}

// ModelCache turns on exact-match caching of non-streaming responses.
type ModelCache struct {
	TTL Duration `yaml:"ttl"`
	// Scope: key (default) shares cached answers only within one virtual
	// key; global shares them across all keys.
	Scope string `yaml:"scope"`
	// Semantic also reuses answers for prompts that mean the same thing:
	// prompts are embedded with EmbeddingModel (a model name on this
	// gateway) and an answer is reused when the cosine similarity is at
	// least Threshold.
	Semantic *SemanticCache `yaml:"semantic"`
}

// SemanticCache configures the semantic cache of a model.
type SemanticCache struct {
	EmbeddingModel string  `yaml:"embedding_model"`
	Threshold      float64 `yaml:"threshold"` // default 0.95
}

// Database is the Postgres connection for usage history. Optional: without
// it, usage goes only to logs and metrics.
type Database struct {
	URL      secret.Secret `yaml:"url"`
	MaxConns int32         `yaml:"max_conns"`
}

// Usage tunes how request records are stored.
type Usage struct {
	// SpillDir holds records that couldn't be written to Postgres yet.
	// Defaults to $ROUNDHOUSE_DATA_DIR/spill, else ./data/spill.
	SpillDir      string   `yaml:"spill_dir"`
	QueueSize     int      `yaml:"queue_size"`
	BatchSize     int      `yaml:"batch_size"`
	FlushInterval Duration `yaml:"flush_interval"`
	// Retention keeps raw request rows this long (e.g. 90d); 0 = forever.
	// Hourly rollups are always kept.
	Retention Duration `yaml:"retention"`
	// LogRequests writes one log line per request. Default true.
	LogRequests *bool `yaml:"log_requests"`
}

// Pricing tunes the price catalogue.
type Pricing struct {
	SyncInterval Duration `yaml:"sync_interval"`
}

// ModelPrice is a price in USD per million tokens.
type ModelPrice struct {
	Input       float64 `yaml:"input"`
	Output      float64 `yaml:"output"`
	CachedInput float64 `yaml:"cached_input"`
}

// Reliability tunes failover behaviour shared by all models.
type Reliability struct {
	CircuitBreaker CircuitBreaker `yaml:"circuit_breaker"`
	KeyCooldown    KeyCooldown    `yaml:"key_cooldown"`
	// RetryBackoff is the base wait before retrying a target after a 5xx.
	// The actual wait is jittered between 0.5x and 1.5x.
	RetryBackoff Duration `yaml:"retry_backoff"`
	// RetryBudget caps extra upstream calls (retries, failovers and hedges)
	// per model, so an outage doesn't multiply traffic.
	RetryBudget RetryBudget `yaml:"retry_budget"`
}

// RetryBudget allows, per model name, extra calls up to Ratio times the
// requests of the last ten seconds, and always at least MinPerSecond a
// second. Ratio 0 turns the budget off.
type RetryBudget struct {
	Ratio        *float64 `yaml:"ratio"`
	MinPerSecond *int     `yaml:"min_per_second"`
}

// CircuitBreaker stops traffic to a (provider, model) that keeps failing.
type CircuitBreaker struct {
	Enabled     *bool    `yaml:"enabled"`
	Window      Duration `yaml:"window"`
	MinRequests int      `yaml:"min_requests"`
	FailureRate float64  `yaml:"failure_rate"`
	OpenFor     Duration `yaml:"open_for"`
	MaxOpenFor  Duration `yaml:"max_open_for"`
}

// KeyCooldown says how long a provider key rests after failures.
type KeyCooldown struct {
	RateLimitBase Duration `yaml:"rate_limit_base"`
	RateLimitMax  Duration `yaml:"rate_limit_max"`
	AuthFailure   Duration `yaml:"auth_failure"`
	Payment       Duration `yaml:"payment"`
}

// Server holds listener settings.
type Server struct {
	Listen          string   `yaml:"listen"`
	MaxBodyBytes    int64    `yaml:"max_body_bytes"`
	ShutdownTimeout Duration `yaml:"shutdown_timeout"`
	// TrustRequestID lets clients' X-Request-Id be kept as trace_id in logs.
	TrustRequestID bool `yaml:"trust_request_id"`
	// AdminToken enables /admin/api. Leave unset to disable it.
	AdminToken secret.Secret `yaml:"admin_token"`
	// Dashboard serves the web dashboard at / (needs AdminToken to sign
	// in). Default true.
	Dashboard *bool `yaml:"dashboard"`
	// MetricsToken enables /metrics (Prometheus, bearer auth). Leave unset
	// to disable it.
	MetricsToken secret.Secret `yaml:"metrics_token"`
	// SecretKey encrypts provider keys added from the console or admin API
	// (stored in the database). Keep it outside the database; at least 32
	// random characters. Without it, providers can only be set in this file.
	SecretKey secret.Secret `yaml:"secret_key"`
	// SSO lets people sign in to the console with an OpenID Connect
	// provider instead of the admin token, each with a role.
	SSO *SSO `yaml:"sso"`
	// SecretsRefresh re-reads secret references (vault:, aws-sm:, gcp-sm:,
	// file:) this often and puts rotated provider keys and MCP credentials
	// into service without a restart. Default 5m; 0 turns it off.
	SecretsRefresh *Duration `yaml:"secrets_refresh"`
}

// SSO configures OpenID Connect sign-in to the console. Role lists hold
// email addresses or globs ("*@example.com") and groups ("group:platform",
// from the groups claim). The first list a person matches decides their
// role; anyone else gets DefaultRole, or is refused if it is "none".
type SSO struct {
	Issuer         string        `yaml:"issuer"`
	ClientID       string        `yaml:"client_id"`
	ClientSecret   secret.Secret `yaml:"client_secret"`
	RedirectURL    string        `yaml:"redirect_url"` // https://<host>/admin/sso/callback; default from the request
	Scopes         []string      `yaml:"scopes"`       // default openid, email, profile
	GroupsClaim    string        `yaml:"groups_claim"` // default groups
	AllowedDomains []string      `yaml:"allowed_domains"`
	Admins         []string      `yaml:"admins"`
	Operators      []string      `yaml:"operators"`
	Viewers        []string      `yaml:"viewers"`
	DefaultRole    string        `yaml:"default_role"` // viewer (default), operator, admin or none
	SessionTTL     Duration      `yaml:"session_ttl"`  // default 12h
	ButtonLabel    string        `yaml:"button_label"` // default "Sign in with SSO"
}

// Log holds logging settings.
type Log struct {
	Level string `yaml:"level"` // debug | info | warn | error
}

// Provider is one upstream account (base URL + key pool).
type Provider struct {
	Type     string            `yaml:"type"` // openai_compat | azure_openai | anthropic | bedrock
	BaseURL  string            `yaml:"base_url"`
	Keys     []ProviderKey     `yaml:"keys"`
	Headers  map[string]string `yaml:"headers"`
	Timeouts ProviderTimeouts  `yaml:"timeouts"`
	// Region and Auth are for bedrock; Region and Project for vertex.
	Region  string      `yaml:"region"`
	Project string      `yaml:"project"`
	Auth    BedrockAuth `yaml:"auth"`
	// APIVersion is Azure's api-version (default 2024-10-21) or the
	// anthropic-version header (default 2023-06-01).
	APIVersion string `yaml:"api_version"`
	// MaxTokens is sent to Anthropic-format upstreams when an OpenAI-format
	// request sets no limit (Anthropic requires one). Default 8192.
	MaxTokens int `yaml:"max_tokens"`
	// PricingSync loads prices and context windows from the provider:
	// "openrouter" or "none". Default: openrouter for openrouter.ai URLs.
	PricingSync string `yaml:"pricing_sync"`
	// Prices are fixed prices per million tokens, by upstream model name.
	// They override synced prices.
	Prices map[string]ModelPrice `yaml:"prices"`
}

// BedrockAuth says where AWS credentials come from.
type BedrockAuth struct {
	// Mode: iam_role (default) or env use the SDK's default chain
	// (environment, web identity, ECS task role, EC2 instance role);
	// profile uses a shared config profile; static uses the keys below.
	Mode            string        `yaml:"mode"`
	Profile         string        `yaml:"profile"`
	AccessKeyID     secret.Secret `yaml:"access_key_id"`
	SecretAccessKey secret.Secret `yaml:"secret_access_key"`
	SessionToken    secret.Secret `yaml:"session_token"`
}

// ProviderTimeouts are transport-level limits.
type ProviderTimeouts struct {
	Connect Duration `yaml:"connect"`
}

// ProviderKey is one upstream credential. In YAML it is either a plain string
// (label generated) or a mapping {label, value}.
type ProviderKey struct {
	Label string
	Value secret.Secret
}

// UnmarshalYAML accepts "value" or {label: x, value: y}.
func (k *ProviderKey) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		k.Value = secret.Secret(n.Value)
		return nil
	}
	var raw struct {
		Label string `yaml:"label"`
		Value string `yaml:"value"`
	}
	if err := n.Decode(&raw); err != nil {
		return err
	}
	k.Label, k.Value = raw.Label, secret.Secret(raw.Value)
	return nil
}

// Model is a client-facing alias and the targets that can serve it.
type Model struct {
	Strategy string        `yaml:"strategy"` // fallback | weighted | lowest_latency | lowest_cost | adaptive
	Targets  []Target      `yaml:"targets"`
	Retry    Retry         `yaml:"retry"`
	Timeouts ModelTimeouts `yaml:"timeouts"`
	Cache    *ModelCache   `yaml:"cache"`
	// Hedge sends the same request to the next target when the first is
	// slow, and keeps whichever answers first.
	Hedge *Hedge `yaml:"hedge"`
	// FailOverOn lists unusable 2xx replies that move on to the next
	// target: empty_reply, invalid_json. Non-streaming requests only.
	FailOverOn []string `yaml:"fail_over_on"`
	// Shadow sends a copy of a share of successful requests to another
	// model name in the background, to compare it before switching.
	Shadow *Shadow `yaml:"shadow"`
}

// Shadow configures shadow traffic for a model.
type Shadow struct {
	Model   string  `yaml:"model"`   // a model name on this gateway
	Percent float64 `yaml:"percent"` // share of successful requests, 0-100
}

// Hedge configures hedged requests. After is a duration, or "auto" for
// 1.5 times the target's usual latency (time to first token for streams).
type Hedge struct {
	After string `yaml:"after"`
}

// HedgeDelay parses After. auto is reported with ok and a zero duration.
func (h *Hedge) HedgeDelay() (d time.Duration, auto bool, err error) {
	if h == nil || h.After == "" {
		return 0, false, nil
	}
	if h.After == "auto" {
		return 0, true, nil
	}
	d, err = ParseDuration(h.After)
	return d, false, err
}

// FailOverOnValues are the accepted fail_over_on entries.
var FailOverOnValues = []string{"empty_reply", "invalid_json"}

// Target is one (provider, upstream model) pair.
type Target struct {
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
	// Weight is used by the weighted strategy. Default 1; 0 means the
	// target is only used as a fallback.
	Weight *int `yaml:"weight"`
	// ContextWindow, in tokens, lets the router skip this target when the
	// prompt clearly won't fit. 0 = unknown.
	ContextWindow int `yaml:"context_window"`
}

// Retry bounds the attempt loop.
type Retry struct {
	MaxAttempts int `yaml:"max_attempts"`
}

// ModelTimeouts bound a single request.
type ModelTimeouts struct {
	TTFT  Duration `yaml:"ttft"`  // until the first SSE event (streams)
	Idle  Duration `yaml:"idle"`  // between SSE events after the first
	Total Duration `yaml:"total"` // whole request, all attempts
}

// VirtualKey is a client credential. Only the SHA-256 of the key is stored.
type VirtualKey struct {
	Name      string            `yaml:"name"`
	KeySHA256 string            `yaml:"key_sha256"`
	Models    []string          `yaml:"models"` // globs; empty = all
	Tags      map[string]string `yaml:"tags"`
	ExpiresAt *time.Time        `yaml:"expires_at"`
	Disabled  bool              `yaml:"disabled"`

	RPM              int     `yaml:"rpm"` // requests per minute; 0 = unlimited
	TPM              int     `yaml:"tpm"` // tokens per minute; 0 = unlimited
	DailyBudgetUSD   float64 `yaml:"daily_budget_usd"`
	MonthlyBudgetUSD float64 `yaml:"monthly_budget_usd"`
	BudgetMode       string  `yaml:"budget_mode"` // hard (default) | soft
	// AllowOverrides lets this key pick a target or turn off fallback per
	// request (X-Gateway-Route, X-Gateway-No-Fallback).
	AllowOverrides bool `yaml:"allow_overrides"`
	// MCPTools limits which MCP tools (globs on "server__tool") the key may
	// use through the MCP gateway. Empty: all.
	MCPTools []string `yaml:"mcp_tools"`
	// Group and Tier name a team or customer and a tier, created in the
	// console (they live in the database).
	Group string `yaml:"group"`
	Tier  string `yaml:"tier"`
}

// Duration is a time.Duration written as "30s" in YAML.
type Duration time.Duration

// UnmarshalYAML parses Go duration strings, plus whole days ("90d").
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	if days, ok := strings.CutSuffix(n.Value, "d"); ok {
		var v int
		if _, err := fmt.Sscanf(days, "%d", &v); err == nil && v >= 0 && fmt.Sprint(v) == days {
			*d = Duration(time.Duration(v) * 24 * time.Hour)
			return nil
		}
	}
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: invalid duration %q", n.Line, n.Value)
	}
	*d = Duration(v)
	return nil
}

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// ParseDuration parses a Go duration ("30s") or whole days ("90d").
func ParseDuration(s string) (time.Duration, error) {
	var d Duration
	if err := d.UnmarshalYAML(&yaml.Node{Kind: yaml.ScalarNode, Value: s}); err != nil {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	return d.D(), nil
}

// Defaults.
const (
	DefaultListen          = ":8080"
	DefaultMaxBodyBytes    = 32 << 20
	DefaultShutdownTimeout = 60 * time.Second
	DefaultConnectTimeout  = 5 * time.Second
	DefaultTTFT            = 60 * time.Second
	DefaultIdle            = 90 * time.Second
	DefaultTotal           = 10 * time.Minute
	DefaultMaxAttempts     = 4
	DefaultRetryBackoff    = 200 * time.Millisecond
	// DefaultRetryBudgetRatio allows as many extra calls as requests: an
	// outage at most doubles upstream traffic instead of multiplying it by
	// max_attempts.
	DefaultRetryBudgetRatio = 1.0
	DefaultRetryBudgetMin   = 10
)

// Load reads, interpolates, decodes, defaults and validates a config file.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path) //nolint:gosec // the operator chooses the config path
	if err != nil {
		return nil, err
	}
	res := &secrets.Resolver{}
	c, err := Parse(b, res.Lookup)
	if err != nil {
		if d := res.Errors(); d != "" {
			err = fmt.Errorf("%w (%s)", err, d)
		}
		return nil, err
	}
	return c, nil
}

// UsesSecretRefs reports whether the file refers to a secret manager or
// file, so its values may change while the gateway runs.
func UsesSecretRefs(path string) bool {
	b, err := os.ReadFile(path) //nolint:gosec // the operator's config path
	if err != nil {
		return false
	}
	for _, s := range secrets.Schemes {
		if bytes.Contains(b, []byte("${"+s)) {
			return true
		}
	}
	return false
}

// Parse is Load without the file read; lookup resolves ${VAR} references.
func Parse(b []byte, lookup func(string) (string, bool)) (*Config, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(b, &root); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if err := interpolate(&root, lookup); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	// Re-encode the interpolated tree so it can be decoded strictly: a typo in
	// a field name should fail loudly, not be ignored.
	out, err := yaml.Marshal(&root)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(out))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("config: %w", err)
	}
	c.applyDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) applyDefaults() {
	if c.Server.Listen == "" {
		c.Server.Listen = DefaultListen
	}
	if c.Server.MaxBodyBytes == 0 {
		c.Server.MaxBodyBytes = DefaultMaxBodyBytes
	}
	if c.Server.ShutdownTimeout == 0 {
		c.Server.ShutdownTimeout = Duration(DefaultShutdownTimeout)
	}
	if c.Log.Level == "" {
		c.Log.Level = "info"
	}
	if c.Server.Dashboard == nil {
		t := true
		c.Server.Dashboard = &t
	}
	u := &c.Usage
	if u.SpillDir == "" {
		dir := os.Getenv("ROUNDHOUSE_DATA_DIR")
		if dir == "" {
			dir = "data"
		}
		u.SpillDir = filepath.Join(dir, "spill")
	}
	if u.QueueSize == 0 {
		u.QueueSize = 10000
	}
	if u.BatchSize == 0 {
		u.BatchSize = 1000
	}
	setDur(&u.FlushInterval, 500*time.Millisecond)
	if u.LogRequests == nil {
		t := true
		u.LogRequests = &t
	}
	setDur(&c.Pricing.SyncInterval, 6*time.Hour)
	if c.Payloads.MaxBytes == 0 {
		c.Payloads.MaxBytes = 256 << 10
	}
	if c.Payloads.Retention == nil {
		d := Duration(30 * 24 * time.Hour)
		c.Payloads.Retention = &d
	}
	if c.ClickHouse.Database == "" {
		c.ClickHouse.Database = "default"
	}
	if c.ClickHouse.Table == "" {
		c.ClickHouse.Table = "roundhouse_requests"
	}
	if c.Redis.Prefix == "" {
		c.Redis.Prefix = "rh:"
	}
	if c.Tracing.ServiceName == "" {
		c.Tracing.ServiceName = "roundhouse"
	}
	if c.Tracing.SampleRatio == 0 {
		c.Tracing.SampleRatio = 1
	}
	a := &c.Alerts
	setDur(&a.Cooldown, 30*time.Minute)
	if a.BudgetThresholds == nil {
		a.BudgetThresholds = []float64{0.8, 1}
	}
	if a.ErrorRate.Threshold == 0 {
		a.ErrorRate.Threshold = 0.25
	}
	setDur(&a.ErrorRate.Window, 5*time.Minute)
	if a.ErrorRate.MinRequests == 0 {
		a.ErrorRate.MinRequests = 20
	}
	if c.Cache.MaxBytes == 0 {
		c.Cache.MaxBytes = 256 << 20
	}
	if c.Cache.MaxEntryBytes == 0 {
		c.Cache.MaxEntryBytes = 1 << 20
	}
	if c.Database.MaxConns == 0 {
		c.Database.MaxConns = 10
	}
	r := &c.Reliability
	if r.RetryBackoff == 0 {
		r.RetryBackoff = Duration(DefaultRetryBackoff)
	}
	if r.RetryBudget.Ratio == nil {
		v := DefaultRetryBudgetRatio
		r.RetryBudget.Ratio = &v
	}
	if r.RetryBudget.MinPerSecond == nil {
		v := DefaultRetryBudgetMin
		r.RetryBudget.MinPerSecond = &v
	}
	cb := &r.CircuitBreaker
	if cb.Enabled == nil {
		t := true
		cb.Enabled = &t
	}
	setDur(&cb.Window, time.Minute)
	setDur(&cb.OpenFor, 30*time.Second)
	setDur(&cb.MaxOpenFor, 5*time.Minute)
	if cb.MinRequests == 0 {
		cb.MinRequests = 5
	}
	if cb.FailureRate == 0 {
		cb.FailureRate = 0.5
	}
	kc := &r.KeyCooldown
	setDur(&kc.RateLimitBase, time.Second)
	setDur(&kc.RateLimitMax, 2*time.Minute)
	setDur(&kc.AuthFailure, 10*time.Minute)
	setDur(&kc.Payment, 10*time.Minute)
	for name, p := range c.Providers {
		if p.Timeouts.Connect == 0 {
			p.Timeouts.Connect = Duration(DefaultConnectTimeout)
		}
		switch p.Type {
		case "anthropic":
			if p.BaseURL == "" {
				p.BaseURL = "https://api.anthropic.com"
			}
			if p.APIVersion == "" {
				p.APIVersion = "2023-06-01"
			}
		case "azure_openai":
			if p.APIVersion == "" {
				p.APIVersion = "2024-10-21"
			}
		case "vertex":
			if p.BaseURL == "" && p.Project != "" && p.Region != "" {
				p.BaseURL = VertexURL(p.Project, p.Region)
			}
		}
		if p.MaxTokens == 0 {
			p.MaxTokens = 8192
		}
		p.BaseURL = strings.TrimRight(p.BaseURL, "/")
		if p.PricingSync == "" {
			p.PricingSync = "none"
			if u, err := url.Parse(p.BaseURL); err == nil && (u.Host == "openrouter.ai" || strings.HasSuffix(u.Host, ".openrouter.ai")) {
				p.PricingSync = "openrouter"
			}
		}
		for i := range p.Keys {
			if p.Keys[i].Label == "" {
				p.Keys[i].Label = fmt.Sprintf("%s#%d", name, i+1)
			}
		}
		c.Providers[name] = p
	}
	for name, m := range c.Models {
		if m.Strategy == "" {
			m.Strategy = "fallback"
		}
		if m.Retry.MaxAttempts == 0 {
			m.Retry.MaxAttempts = DefaultMaxAttempts
		}
		if m.Timeouts.TTFT == 0 {
			m.Timeouts.TTFT = Duration(DefaultTTFT)
		}
		if m.Timeouts.Idle == 0 {
			m.Timeouts.Idle = Duration(DefaultIdle)
		}
		if m.Timeouts.Total == 0 {
			m.Timeouts.Total = Duration(DefaultTotal)
		}
		c.Models[name] = m
	}
}

// WithCatalog returns a copy of the config with providers and models from
// the database added, defaulted and validated. A name already in the file
// is an error: the file's entries cannot be changed at runtime.
func (c *Config) WithCatalog(providers map[string]Provider, models map[string]Model) (*Config, error) {
	cp := *c
	cp.Providers = make(map[string]Provider, len(c.Providers)+len(providers))
	cp.Models = make(map[string]Model, len(c.Models)+len(models))
	for k, v := range c.Providers {
		cp.Providers[k] = v
	}
	for k, v := range c.Models {
		cp.Models[k] = v
	}
	for k, v := range providers {
		if _, dup := cp.Providers[k]; dup {
			return nil, fmt.Errorf("provider %q is defined in the config file", k)
		}
		cp.Providers[k] = v
	}
	for k, v := range models {
		if _, dup := cp.Models[k]; dup {
			return nil, fmt.Errorf("model %q is defined in the config file", k)
		}
		cp.Models[k] = v
	}
	cp.applyDefaults()
	if err := cp.Validate(); err != nil {
		return nil, err
	}
	return &cp, nil
}

// Validate checks the config and refuses unsafe values. All problems are
// reported together.
func (c *Config) Validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	switch c.Log.Level {
	case "debug", "info", "warn", "error":
	default:
		add("log.level: must be debug, info, warn or error")
	}
	if c.Server.MaxBodyBytes < 0 {
		add("server.max_body_bytes: must be positive")
	}
	checkToken := func(field string, s secret.Secret) {
		t := s.Reveal()
		if t == "" {
			return
		}
		if len(t) < 32 {
			add("%s: must be at least 32 characters (try: openssl rand -hex 32)", field)
		}
		for _, weak := range []string{"changeme", "change-me", "admin", "secret", "password", "internal-secret"} {
			if strings.Contains(strings.ToLower(t), weak) {
				add("%s: looks like a placeholder; generate a random one", field)
				break
			}
		}
	}
	validKinds := map[string]bool{}
	for _, k := range []string{"key_parked", "key_recovered", "circuit_open", "circuit_closed",
		"budget_threshold", "error_spike", "usage_spilling", "usage_lost"} {
		validKinds[k] = true
	}
	for i, h := range c.Alerts.Webhooks {
		where := fmt.Sprintf("alerts.webhooks[%d]", i)
		if u, err := url.Parse(h.URL.Reveal()); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			add("%s.url: must be an http(s) URL", where)
		}
		if h.Format != "" && h.Format != "slack" && h.Format != "json" {
			add("%s.format: must be slack or json", where)
		}
		for _, e := range h.Events {
			if !validKinds[e] {
				add("%s.events: unknown event %q", where, e)
			}
		}
	}
	for _, t := range c.Alerts.BudgetThresholds {
		if t <= 0 || t > 10 {
			add("alerts.budget_thresholds: each must be a share like 0.8 or 1")
		}
	}
	if r := c.Alerts.ErrorRate.Threshold; r < 0 || r > 1 {
		add("alerts.error_rate.threshold: must be between 0 and 1")
	}
	if u := c.Redis.URL.Reveal(); u != "" && !strings.HasPrefix(u, "redis://") && !strings.HasPrefix(u, "rediss://") {
		add("redis.url: must start with redis:// or rediss://")
	}
	if e := c.Tracing.Endpoint; e != "" {
		if u, err := url.Parse(e); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			add("tracing.endpoint: must be an http(s) URL")
		}
	}
	if r := c.Tracing.SampleRatio; r < 0 || r > 1 {
		add("tracing.sample_ratio: must be between 0 and 1")
	}
	if c.Payloads.Enabled && c.Database.URL.Reveal() == "" {
		add("payloads.enabled: needs database.url (bodies are stored in Postgres)")
	}
	if c.Payloads.MaxBytes < 0 {
		add("payloads.max_bytes: must be positive")
	}
	gnames := map[string]bool{}
	for i, g := range c.Guardrails {
		where := fmt.Sprintf("guardrails[%d]", i)
		if g.Name == "" || gnames[g.Name] {
			add("%s.name: required and unique", where)
		}
		gnames[g.Name] = true
		if g.Action != "block" && g.Action != "redact" {
			add("%s.action: must be block or redact", where)
		}
		if (g.Type == "" || g.Type == "regex") && len(g.Detectors) == 0 && len(g.Patterns) == 0 {
			add("%s: give detectors, patterns or both", where)
		}
		if g.Mode != "" && g.Mode != "blocking" && g.Mode != "async" {
			add("%s.mode: must be blocking or async", where)
		}
		if g.OnError != "" && g.OnError != "allow" && g.OnError != "block" {
			add("%s.on_error: must be allow or block", where)
		}
	}
	checkToken("server.admin_token", c.Server.AdminToken)
	checkToken("server.secret_key", c.Server.SecretKey)
	checkToken("server.metrics_token", c.Server.MetricsToken)
	if !c.Server.AdminToken.Empty() && c.Server.AdminToken == c.Server.MetricsToken {
		add("server.metrics_token: must differ from admin_token")
	}
	if u := c.Database.URL.Reveal(); u != "" && !strings.HasPrefix(u, "postgres://") && !strings.HasPrefix(u, "postgresql://") {
		add("database.url: must start with postgres:// or postgresql://")
	}
	if c.Usage.QueueSize < 1 || c.Usage.BatchSize < 1 {
		add("usage.queue_size and usage.batch_size: must be positive")
	}
	if c.Pricing.SyncInterval.D() < time.Minute {
		add("pricing.sync_interval: must be at least 1m")
	}
	cb := c.Reliability.CircuitBreaker
	if cb.FailureRate <= 0 || cb.FailureRate > 1 {
		add("reliability.circuit_breaker.failure_rate: must be in (0, 1]")
	}
	if rb := c.Reliability.RetryBudget; rb.Ratio != nil && (*rb.Ratio < 0 || *rb.Ratio > 100) {
		add("reliability.retry_budget.ratio: must be between 0 (off) and 100")
	}
	if rb := c.Reliability.RetryBudget; rb.MinPerSecond != nil && *rb.MinPerSecond < 0 {
		add("reliability.retry_budget.min_per_second: must not be negative")
	}
	if cb.MinRequests < 1 {
		add("reliability.circuit_breaker.min_requests: must be at least 1")
	}
	if cb.Window.D() < 10*time.Millisecond {
		add("reliability.circuit_breaker.window: too short")
	}

	// Without providers and models in the file, they are managed from the
	// console, which needs the database and the admin token.
	managed := !c.Database.URL.Empty() && !c.Server.AdminToken.Empty()
	if len(c.Providers) == 0 && !managed {
		add("providers: at least one provider is required (or set database.url and server.admin_token to add them from the console)")
	}
	for _, name := range sortedKeys(c.Providers) {
		p := c.Providers[name]
		where := "providers." + name
		switch p.Type {
		case "openai_compat", "azure_openai", "anthropic":
		case "vertex":
			if p.Project == "" || p.Region == "" {
				add("%s: vertex needs project and region (for example us-central1, or global)", where)
			}
		case "bedrock":
			if p.Region == "" {
				add("%s.region: required for bedrock", where)
			}
			switch p.Auth.Mode {
			case "", "iam_role", "env":
			case "profile":
				if p.Auth.Profile == "" {
					add("%s.auth.profile: required with mode profile", where)
				}
			case "static":
				if p.Auth.AccessKeyID.Empty() || p.Auth.SecretAccessKey.Empty() {
					add("%s.auth: access_key_id and secret_access_key are required with mode static", where)
				}
			default:
				add("%s.auth.mode: must be iam_role, env, profile or static", where)
			}
		default:
			add("%s.type: %q is not supported (use openai_compat, azure_openai, anthropic, bedrock or vertex)", where, p.Type)
		}
		u, err := url.Parse(p.BaseURL)
		if p.Type == "bedrock" && p.BaseURL == "" {
			// The SDK picks the regional endpoint.
		} else if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			add("%s.base_url: must be an http(s) URL", where)
		} else if u.RawQuery != "" {
			add("%s.base_url: must not contain a query string (keys never go in URLs)", where)
		}
		if len(p.Keys) == 0 && p.Type != "bedrock" && p.Type != "vertex" {
			add("%s.keys: at least one key is required", where)
		}
		if len(p.Keys) > 0 && p.Type == "bedrock" {
			add("%s.keys: bedrock uses AWS credentials (auth), not keys", where)
		}
		labels := map[string]bool{}
		for i, k := range p.Keys {
			if k.Value.Empty() {
				add("%s.keys[%d]: empty key", where, i)
			}
			if labels[k.Label] {
				add("%s.keys[%d]: duplicate label %q", where, i, k.Label)
			}
			labels[k.Label] = true
		}
		if p.PricingSync != "openrouter" && p.PricingSync != "none" {
			add("%s.pricing_sync: must be openrouter or none", where)
		}
		for m, pr := range p.Prices {
			if pr.Input < 0 || pr.Output < 0 || pr.CachedInput < 0 {
				add("%s.prices[%q]: prices must not be negative", where, m)
			}
		}
		for h := range p.Headers {
			if strings.EqualFold(h, "Authorization") {
				add("%s.headers: set credentials in keys, not headers", where)
			}
		}
	}

	if len(c.Models) == 0 && !managed {
		add("models: at least one model alias is required (or set database.url and server.admin_token to add them from the console)")
	}
	for _, name := range sortedKeys(c.Models) {
		m := c.Models[name]
		where := fmt.Sprintf("models[%q]", name)
		if strings.Count(name, "*") > 1 || (strings.Contains(name, "*") && !strings.HasSuffix(name, "*")) {
			add("%s: a wildcard alias may only have one trailing '*'", where)
		}
		switch m.Strategy {
		case "fallback", "weighted", "lowest_latency", "lowest_cost", "adaptive":
		default:
			add("%s.strategy: %q is unknown (use fallback, weighted, lowest_latency, lowest_cost or adaptive)", where, m.Strategy)
		}
		if d, _, err := m.Hedge.HedgeDelay(); err != nil || d < 0 {
			add("%s.hedge.after: use a duration such as 2s, or auto", where)
		}
		if sh := m.Shadow; sh != nil {
			if sh.Model == "" || sh.Model == name {
				add("%s.shadow.model: another model name on this gateway is required", where)
			} else if _, ok := c.Models[sh.Model]; !ok {
				add("%s.shadow.model: no model named %q", where, sh.Model)
			}
			if sh.Percent <= 0 || sh.Percent > 100 {
				add("%s.shadow.percent: must be between 0 and 100", where)
			}
		}
		for _, v := range m.FailOverOn {
			if !slices.Contains(FailOverOnValues, v) {
				add("%s.fail_over_on: %q is unknown (use %s)", where, v, strings.Join(FailOverOnValues, " or "))
			}
		}
		if len(m.Targets) == 0 {
			add("%s.targets: at least one target is required", where)
		}
		for i, t := range m.Targets {
			if _, ok := c.Providers[t.Provider]; !ok {
				add("%s.targets[%d].provider: unknown provider %q", where, i, t.Provider)
			}
			if t.Model == "" {
				add("%s.targets[%d].model: required", where, i)
			}
			if t.Weight != nil && (*t.Weight < 0 || *t.Weight > 1000) {
				add("%s.targets[%d].weight: must be between 0 and 1000", where, i)
			}
			if t.ContextWindow < 0 {
				add("%s.targets[%d].context_window: must not be negative", where, i)
			}
			if strings.Contains(t.Model, "$1") && !strings.HasSuffix(name, "*") {
				add("%s.targets[%d].model: $1 only works in a wildcard alias", where, i)
			}
		}
		if mc := m.Cache; mc != nil {
			if mc.TTL.D() <= 0 {
				add("%s.cache.ttl: required, e.g. 1h", where)
			}
			if mc.Scope != "" && mc.Scope != "key" && mc.Scope != "global" {
				add("%s.cache.scope: must be key or global", where)
			}
			if sc := mc.Semantic; sc != nil {
				if sc.EmbeddingModel == "" {
					add("%s.cache.semantic.embedding_model: required (a model name on this gateway that serves embeddings)", where)
				}
				if sc.Threshold < 0 || sc.Threshold > 1 {
					add("%s.cache.semantic.threshold: must be between 0 and 1", where)
				}
			}
		}
		if m.Retry.MaxAttempts < 1 || m.Retry.MaxAttempts > 20 {
			add("%s.retry.max_attempts: must be between 1 and 20", where)
		}
	}

	if sso := c.Server.SSO; sso != nil {
		if u, err := url.Parse(sso.Issuer); err != nil || u.Scheme == "" || u.Host == "" {
			add("server.sso.issuer: must be the provider's issuer URL")
		}
		if sso.ClientID == "" {
			add("server.sso.client_id: required")
		}
		if sso.RedirectURL != "" {
			if u, err := url.Parse(sso.RedirectURL); err != nil || u.Host == "" || !strings.HasSuffix(u.Path, "/admin/sso/callback") {
				add("server.sso.redirect_url: must be https://<this gateway>/admin/sso/callback")
			}
		}
		switch sso.DefaultRole {
		case "", "viewer", "operator", "admin", "none":
		default:
			add("server.sso.default_role: must be viewer, operator, admin or none")
		}
		if c.Server.SecretKey.Empty() && c.Server.AdminToken.Empty() {
			add("server.sso: needs server.secret_key (or admin_token) to sign sessions")
		}
	}
	for _, name := range sortedKeys(c.MCPServers) {
		m := c.MCPServers[name]
		where := fmt.Sprintf("mcp_servers[%q]", name)
		if !validName(name) || strings.Contains(name, "__") {
			add("%s: names use lowercase letters, digits, - and _ (no double underscore)", where)
		}
		if u, err := url.Parse(m.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			add("%s.url: must be an http or https URL", where)
		}
	}
	if len(c.VirtualKeys) == 0 && c.Database.URL.Empty() {
		add("virtual_keys: at least one virtual key is required (create one with `roundhouse keygen`), " +
			"or set database.url and admin_token to manage keys through the admin API")
	}
	if len(c.VirtualKeys) == 0 && !c.Database.URL.Empty() && c.Server.AdminToken.Empty() {
		add("server.admin_token: needed to create keys through the admin API when virtual_keys is empty")
	}
	names, hashes := map[string]bool{}, map[string]bool{}
	for i, vk := range c.VirtualKeys {
		where := fmt.Sprintf("virtual_keys[%d]", i)
		if vk.Name == "" {
			add("%s.name: required", where)
		} else if names[vk.Name] {
			add("%s.name: duplicate %q", where, vk.Name)
		}
		names[vk.Name] = true
		h := strings.ToLower(strings.TrimPrefix(vk.KeySHA256, "sha256:"))
		if b, err := hex.DecodeString(h); err != nil || len(b) != 32 {
			add("%s.key_sha256: must be 64 hex characters (the SHA-256 of the key, from `roundhouse keygen`)", where)
		} else if hashes[h] {
			add("%s.key_sha256: duplicate hash", where)
		}
		hashes[h] = true
		c.VirtualKeys[i].KeySHA256 = h
		if vk.RPM < 0 || vk.TPM < 0 || vk.DailyBudgetUSD < 0 || vk.MonthlyBudgetUSD < 0 {
			add("%s: rpm, tpm and budgets must not be negative", where)
		}
		if vk.BudgetMode != "" && vk.BudgetMode != "hard" && vk.BudgetMode != "soft" {
			add("%s.budget_mode: must be hard or soft", where)
		}
	}

	return errors.Join(errs...)
}

func setDur(d *Duration, def time.Duration) {
	if *d == 0 {
		*d = Duration(def)
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// validName reports whether a provider or server name is lowercase letters,
// digits, - and _, starting with a letter or digit.
func validName(s string) bool {
	if s == "" || len(s) > 63 {
		return false
	}
	for i, r := range s {
		ok := r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || (i > 0 && (r == '-' || r == '_'))
		if !ok {
			return false
		}
	}
	return true
}

// VertexURL is Vertex AI's OpenAI-compatible endpoint for a project and
// region ("global" uses the global endpoint).
func VertexURL(project, region string) string {
	host := region + "-aiplatform.googleapis.com"
	if region == "global" {
		host = "aiplatform.googleapis.com"
	}
	return "https://" + host + "/v1/projects/" + url.PathEscape(project) + "/locations/" + url.PathEscape(region) + "/endpoints/openapi"
}
