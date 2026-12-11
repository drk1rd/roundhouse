package auth

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/drk1rd/roundhouse/internal/config"
)

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		p, s string
		want bool
	}{
		{"smart", "smart", true},
		{"smart", "smarter", false},
		{"*", "anything/at/all", true},
		{"openrouter/*", "openrouter/anthropic/claude", true},
		{"openrouter/*", "groq/llama", false},
		{"*/claude-*", "anthropic/claude-sonnet", true},
		{"a*b*c", "aXXbYYc", true},
		{"a*b*c", "aXXbYY", false},
	} {
		if got := Match(c.p, c.s); got != c.want {
			t.Errorf("Match(%q, %q) = %v", c.p, c.s, got)
		}
	}
}

func TestAuthenticate(t *testing.T) {
	key, hash, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key, Prefix) || len(hash) != 64 {
		t.Fatalf("key %q hash %q", key, hash)
	}
	expKey, expHash, _ := Generate()
	past := time.Now().Add(-time.Hour)
	s := NewStore([]config.VirtualKey{
		{Name: "a", KeySHA256: hash, Models: []string{"smart"}},
		{Name: "old", KeySHA256: expHash, ExpiresAt: &past},
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	req := func(h, v string) *http.Request {
		r, _ := http.NewRequest("GET", "/", nil)
		if h != "" {
			r.Header.Set(h, v)
		}
		return r
	}
	if k, _ := s.Authenticate(req("Authorization", "Bearer "+key)); k == nil || k.Name != "a" {
		t.Fatal("valid bearer key rejected")
	}
	if k, _ := s.Authenticate(req("X-Api-Key", key)); k == nil {
		t.Fatal("valid x-api-key rejected")
	}
	if k, msg := s.Authenticate(req("", "")); k != nil || msg != ErrMissing {
		t.Fatal("missing key accepted")
	}
	if k, _ := s.Authenticate(req("Authorization", "Basic "+key)); k != nil {
		t.Fatal("non-bearer scheme accepted")
	}
	if k, _ := s.Authenticate(req("Authorization", "Bearer "+expKey)); k != nil {
		t.Fatal("expired key accepted")
	}
	k, _ := s.Authenticate(req("Authorization", "Bearer "+key))
	if !k.AllowsModel("smart") || k.AllowsModel("other") {
		t.Fatal("model allow-list not applied")
	}
}
