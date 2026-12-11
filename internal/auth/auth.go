// Package auth checks virtual keys. Clients send "Authorization: Bearer
// rh-live_..."; only the SHA-256 of each key is ever stored.
//
// Keys come from the config file and, when a database is configured, from
// the virtual_keys table. Both live in one in-memory snapshot that is
// swapped atomically, so authenticating never touches the database.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/drk1rd/roundhouse/internal/config"
)

// Prefix starts every virtual key, so leaked keys are easy to scan for.
const Prefix = "rh-live_"

// Budget modes.
const (
	BudgetHard = "hard" // reject requests once the budget is spent
	BudgetSoft = "soft" // allow them, but warn
)

// Sources of keys.
const (
	SourceConfig = "config"
	SourceDB     = "db"
)

// Limits are a key's rate limits and budgets. Zero means unlimited.
type Limits struct {
	RPM              int     `json:"rpm"`
	TPM              int     `json:"tpm"`
	DailyBudgetUSD   float64 `json:"daily_budget_usd,omitempty"`
	MonthlyBudgetUSD float64 `json:"monthly_budget_usd,omitempty"`
	BudgetMode       string  `json:"budget_mode"`
}

// Key is a virtual key. Treat it as read-only: the store replaces keys
// rather than changing them.
type Key struct {
	ID        string            `json:"id,omitempty"`
	Name      string            `json:"name"`
	Source    string            `json:"source"`
	Prefix    string            `json:"prefix,omitempty"` // first characters, for recognising a key
	Models    []string          `json:"models"`
	Tags      map[string]string `json:"tags"`
	Limits    Limits            `json:"limits"`
	ExpiresAt *time.Time        `json:"expires_at,omitempty"`
	Disabled  bool              `json:"disabled"`
	// AllowOverrides permits X-Gateway-Route and X-Gateway-No-Fallback.
	AllowOverrides bool      `json:"allow_overrides"`
	CreatedAt      time.Time `json:"created_at,omitzero"`
	UpdatedAt      time.Time `json:"updated_at,omitzero"`
	// EndpointMode says how the application's private URL may be used:
	// off (none), url_and_key (the URL plus this key) or url_only (the URL
	// alone is the credential).
	EndpointMode string `json:"endpoint_mode"`
	EndpointHint string `json:"endpoint_hint,omitempty"` // the start and end of the URL token
	// MCPTools are globs on "server__tool" naming the MCP tools this
	// application may list and call. Empty means every tool.
	MCPTools []string `json:"mcp_tools"`
	// Group is the team or customer the application belongs to; Tier names
	// a limit template that fills the application's unset limits.
	Group string `json:"group"`
	Tier  string `json:"tier"`

	creds    []credential
	endpoint [32]byte // SHA-256 of the URL token, when EndpointMode is not off
}

// Endpoint modes.
const (
	EndpointOff       = "off"
	EndpointURLAndKey = "url_and_key"
	EndpointURLOnly   = "url_only"
)

// EndpointPrefix starts every private URL token.
const EndpointPrefix = "rhe_"

// credential is one accepted secret. until is set for a rotated-out secret
// that is still accepted during a grace period.
type credential struct {
	hash  [32]byte
	until *time.Time
}

// AllowsModel reports whether the key may call model. No globs means any.
func (k *Key) AllowsModel(model string) bool {
	if len(k.Models) == 0 {
		return true
	}
	for _, g := range k.Models {
		if Match(g, model) {
			return true
		}
	}
	return false
}

// AllowsTool reports whether the key may use an MCP tool (server__tool).
func (k *Key) AllowsTool(name string) bool {
	if len(k.MCPTools) == 0 {
		return true
	}
	for _, g := range k.MCPTools {
		if Match(g, name) {
			return true
		}
	}
	return false
}

type entry struct {
	key  *Key
	cred credential
}

type snapshot struct {
	byHash     map[[32]byte]entry
	byName     map[string]*Key
	byEndpoint map[[32]byte]*Key
}

// Store holds every key, indexed by hash.
type Store struct {
	config []*Key
	snap   atomic.Pointer[snapshot]
	now    func() time.Time
	log    *slog.Logger
}

// NewStore builds a Store holding the config file's keys.
func NewStore(vks []config.VirtualKey, log *slog.Logger) *Store {
	s := &Store{now: time.Now, log: log}
	for _, vk := range vks {
		var h [32]byte
		b, _ := hex.DecodeString(vk.KeySHA256) // validated by config
		copy(h[:], b)
		mode := vk.BudgetMode
		if mode == "" {
			mode = BudgetHard
		}
		s.config = append(s.config, &Key{
			Name: vk.Name, Source: SourceConfig, Tags: vk.Tags, Models: vk.Models,
			Limits: Limits{
				RPM: vk.RPM, TPM: vk.TPM, DailyBudgetUSD: vk.DailyBudgetUSD,
				MonthlyBudgetUSD: vk.MonthlyBudgetUSD, BudgetMode: mode,
			},
			ExpiresAt: vk.ExpiresAt, Disabled: vk.Disabled, AllowOverrides: vk.AllowOverrides, MCPTools: vk.MCPTools, Group: vk.Group, Tier: vk.Tier,
			EndpointMode: EndpointOff,
			creds:        []credential{{hash: h}},
		})
	}
	s.SetDBKeys(nil)
	return s
}

// SetDBKeys replaces the database keys. A database key whose name clashes
// with a config key is ignored: the config file wins.
func (s *Store) SetDBKeys(db []*Key) {
	snap := &snapshot{byHash: map[[32]byte]entry{}, byName: map[string]*Key{}, byEndpoint: map[[32]byte]*Key{}}
	add := func(k *Key) {
		if _, dup := snap.byName[k.Name]; dup {
			s.log.Warn("virtual key name is also in the config file; the config key wins", "name", k.Name)
			return
		}
		snap.byName[k.Name] = k
		for _, c := range k.creds {
			snap.byHash[c.hash] = entry{key: k, cred: c}
		}
		if k.EndpointMode == EndpointURLAndKey || k.EndpointMode == EndpointURLOnly {
			snap.byEndpoint[k.endpoint] = k
		}
	}
	for _, k := range s.config {
		add(k)
	}
	for _, k := range db {
		add(k)
	}
	s.snap.Store(snap)
}

// Get returns a key by name.
func (s *Store) Get(name string) (*Key, bool) {
	k, ok := s.snap.Load().byName[name]
	return k, ok
}

// List returns every key, sorted by name.
func (s *Store) List() []*Key {
	m := s.snap.Load().byName
	out := make([]*Key, 0, len(m))
	for _, k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// IsConfigKey reports whether name belongs to a config-file key.
func (s *Store) IsConfigKey(name string) bool {
	for _, k := range s.config {
		if k.Name == name {
			return true
		}
	}
	return false
}

// Reasons Authenticate can fail. They are kept vague on purpose.
const (
	ErrMissing = "Missing API key. Send it as `Authorization: Bearer <key>`."
	ErrInvalid = "Invalid API key."
)

// Authenticate finds the key in the request. On failure it returns a message
// safe to show the client.
func (s *Store) Authenticate(r *http.Request) (*Key, string) {
	raw := bearer(r)
	if raw == "" {
		return nil, ErrMissing
	}
	h := sha256.Sum256([]byte(raw))
	e, ok := s.snap.Load().byHash[h]
	// The map lookup is keyed by a hash the caller can't steer, and the
	// compare below is constant-time, so there is no useful timing signal.
	if !ok || subtle.ConstantTimeCompare(h[:], e.cred.hash[:]) != 1 {
		return nil, ErrInvalid
	}
	now := s.now()
	k := e.key
	if k.Disabled || (k.ExpiresAt != nil && now.After(*k.ExpiresAt)) ||
		(e.cred.until != nil && now.After(*e.cred.until)) {
		return nil, ErrInvalid
	}
	return k, ""
}

// Errors from AuthenticateEndpoint.
const (
	ErrEndpoint      = "Unknown or disabled endpoint URL."
	ErrEndpointKey   = "This endpoint URL needs its application's API key. Send it as `Authorization: Bearer <key>`."
	ErrEndpointOther = "This API key belongs to a different application than this endpoint URL."
)

// AuthenticateEndpoint finds the application for a private URL token. In
// url_and_key mode the request must also carry that application's key; in
// url_only mode the token alone is enough.
func (s *Store) AuthenticateEndpoint(token string, r *http.Request) (*Key, string) {
	if !strings.HasPrefix(token, EndpointPrefix) || len(token) > 128 {
		return nil, ErrEndpoint
	}
	h := sha256.Sum256([]byte(token))
	k, ok := s.snap.Load().byEndpoint[h]
	if !ok || subtle.ConstantTimeCompare(h[:], k.endpoint[:]) != 1 {
		return nil, ErrEndpoint
	}
	if k.Disabled || (k.ExpiresAt != nil && s.now().After(*k.ExpiresAt)) {
		return nil, ErrEndpoint
	}
	if k.EndpointMode == EndpointURLOnly {
		return k, ""
	}
	if bearer(r) == "" {
		return nil, ErrEndpointKey
	}
	byKey, msg := s.Authenticate(r)
	if byKey == nil {
		return nil, msg
	}
	if byKey != k {
		return nil, ErrEndpointOther
	}
	return k, ""
}

// GenerateEndpoint makes a new private URL token and its SHA-256.
func GenerateEndpoint() (token string, hash [32]byte, err error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", hash, err
	}
	token = EndpointPrefix + base64.RawURLEncoding.EncodeToString(b[:])
	return token, sha256.Sum256([]byte(token)), nil
}

// EndpointHintOf is the part of a token shown in listings.
func EndpointHintOf(token string) string {
	if len(token) < 16 {
		return token
	}
	return token[:len(EndpointPrefix)+4] + "..." + token[len(token)-4:]
}

func bearer(r *http.Request) string {
	if v := r.Header.Get("Authorization"); v != "" {
		if scheme, tok, ok := strings.Cut(v, " "); ok && strings.EqualFold(scheme, "Bearer") {
			return strings.TrimSpace(tok)
		}
		return ""
	}
	// Anthropic-style clients send x-api-key.
	return strings.TrimSpace(r.Header.Get("X-Api-Key"))
}

// Generate makes a new random virtual key and its SHA-256 hex.
func Generate() (key, hash string, err error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", err
	}
	key = Prefix + base64.RawURLEncoding.EncodeToString(b[:])
	sum := sha256.Sum256([]byte(key))
	return key, hex.EncodeToString(sum[:]), nil
}

// DisplayPrefix is the part of a key shown in listings.
func DisplayPrefix(key string) string {
	const n = len(Prefix) + 6
	if len(key) <= n {
		return key
	}
	return key[:n] + "..."
}

// Match is a glob where '*' matches any run of characters, including '/'.
func Match(pattern, s string) bool {
	head, rest, star := strings.Cut(pattern, "*")
	if !star {
		return pattern == s
	}
	if !strings.HasPrefix(s, head) {
		return false
	}
	s = s[len(head):]
	if rest == "" {
		return true
	}
	for i := 0; i <= len(s); i++ {
		if Match(rest, s[i:]) {
			return true
		}
	}
	return false
}
