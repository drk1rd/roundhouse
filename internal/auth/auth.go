// Package auth checks virtual keys. Clients send "Authorization: Bearer
// rh-live_..."; only the SHA-256 of each key is ever stored.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/drk1rd/roundhouse/internal/config"
)

// Prefix starts every virtual key, so leaked keys are easy to scan for.
const Prefix = "rh-live_"

// Key is an authenticated virtual key.
type Key struct {
	Name      string
	Tags      map[string]string
	models    []string
	hash      [32]byte
	expiresAt *time.Time
	disabled  bool
}

// AllowsModel reports whether the key may call model. No globs means any.
func (k *Key) AllowsModel(model string) bool {
	if len(k.models) == 0 {
		return true
	}
	for _, g := range k.models {
		if Match(g, model) {
			return true
		}
	}
	return false
}

// Store holds the configured keys, indexed by hash.
type Store struct {
	byHash map[[32]byte]*Key
	now    func() time.Time
}

// NewStore builds a Store from validated config.
func NewStore(vks []config.VirtualKey) *Store {
	s := &Store{byHash: map[[32]byte]*Key{}, now: time.Now}
	for _, vk := range vks {
		var h [32]byte
		b, _ := hex.DecodeString(vk.KeySHA256) // validated by config
		copy(h[:], b)
		s.byHash[h] = &Key{
			Name: vk.Name, Tags: vk.Tags, models: vk.Models, hash: h,
			expiresAt: vk.ExpiresAt, disabled: vk.Disabled,
		}
	}
	return s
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
	k, ok := s.byHash[h]
	// The map lookup is keyed by a hash the caller can't steer, and the
	// compare below is constant-time, so there is no useful timing signal.
	if !ok || subtle.ConstantTimeCompare(h[:], k.hash[:]) != 1 {
		return nil, ErrInvalid
	}
	if k.disabled || (k.expiresAt != nil && s.now().After(*k.expiresAt)) {
		return nil, ErrInvalid
	}
	return k, ""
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
