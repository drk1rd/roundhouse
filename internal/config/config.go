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
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/drk1rd/roundhouse/internal/secret"
)

// Config is the whole configuration file.
type Config struct {
	Server      Server              `yaml:"server"`
	Log         Log                 `yaml:"log"`
	Providers   map[string]Provider `yaml:"providers"`
	Models      map[string]Model    `yaml:"models"`
	VirtualKeys []VirtualKey        `yaml:"virtual_keys"`
}

// Server holds listener settings.
type Server struct {
	Listen          string   `yaml:"listen"`
	MaxBodyBytes    int64    `yaml:"max_body_bytes"`
	ShutdownTimeout Duration `yaml:"shutdown_timeout"`
	// TrustRequestID lets clients' X-Request-Id be kept as trace_id in logs.
	TrustRequestID bool `yaml:"trust_request_id"`
}

// Log holds logging settings.
type Log struct {
	Level string `yaml:"level"` // debug | info | warn | error
}

// Provider is one upstream account (base URL + key pool).
type Provider struct {
	Type     string            `yaml:"type"` // openai_compat
	BaseURL  string            `yaml:"base_url"`
	Keys     []ProviderKey     `yaml:"keys"`
	Headers  map[string]string `yaml:"headers"`
	Timeouts ProviderTimeouts  `yaml:"timeouts"`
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
	Strategy string        `yaml:"strategy"` // fallback (others arrive in M1)
	Targets  []Target      `yaml:"targets"`
	Retry    Retry         `yaml:"retry"`
	Timeouts ModelTimeouts `yaml:"timeouts"`
}

// Target is one (provider, upstream model) pair.
type Target struct {
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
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
}

// Duration is a time.Duration written as "30s" in YAML.
type Duration time.Duration

// UnmarshalYAML parses Go duration strings.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: invalid duration %q", n.Line, n.Value)
	}
	*d = Duration(v)
	return nil
}

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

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
)

// Load reads, interpolates, decodes, defaults and validates a config file.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path) //nolint:gosec // the operator chooses the config path
	if err != nil {
		return nil, err
	}
	return Parse(b, os.LookupEnv)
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
	for name, p := range c.Providers {
		if p.Timeouts.Connect == 0 {
			p.Timeouts.Connect = Duration(DefaultConnectTimeout)
		}
		p.BaseURL = strings.TrimRight(p.BaseURL, "/")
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

	if len(c.Providers) == 0 {
		add("providers: at least one provider is required")
	}
	for _, name := range sortedKeys(c.Providers) {
		p := c.Providers[name]
		where := "providers." + name
		if p.Type != "openai_compat" {
			add("%s.type: %q is not supported yet (supported: openai_compat)", where, p.Type)
		}
		u, err := url.Parse(p.BaseURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			add("%s.base_url: must be an http(s) URL", where)
		} else if u.RawQuery != "" {
			add("%s.base_url: must not contain a query string (keys never go in URLs)", where)
		}
		if len(p.Keys) == 0 {
			add("%s.keys: at least one key is required", where)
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
		for h := range p.Headers {
			if strings.EqualFold(h, "Authorization") {
				add("%s.headers: set credentials in keys, not headers", where)
			}
		}
	}

	if len(c.Models) == 0 {
		add("models: at least one model alias is required")
	}
	for _, name := range sortedKeys(c.Models) {
		m := c.Models[name]
		where := fmt.Sprintf("models[%q]", name)
		if strings.Count(name, "*") > 1 || (strings.Contains(name, "*") && !strings.HasSuffix(name, "*")) {
			add("%s: a wildcard alias may only have one trailing '*'", where)
		}
		if m.Strategy != "fallback" {
			add("%s.strategy: %q is not supported yet (supported: fallback)", where, m.Strategy)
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
			if strings.Contains(t.Model, "$1") && !strings.HasSuffix(name, "*") {
				add("%s.targets[%d].model: $1 only works in a wildcard alias", where, i)
			}
		}
		if m.Retry.MaxAttempts < 1 || m.Retry.MaxAttempts > 20 {
			add("%s.retry.max_attempts: must be between 1 and 20", where)
		}
	}

	if len(c.VirtualKeys) == 0 {
		add("virtual_keys: at least one virtual key is required (create one with `roundhouse keygen`)")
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
	}

	return errors.Join(errs...)
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
