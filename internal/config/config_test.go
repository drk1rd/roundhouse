package config

import (
	"strings"
	"testing"
	"time"
)

const hash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

const base = `
server:
  max_body_bytes: ${MAX_BODY:-1048576}
providers:
  openrouter:
    type: openai_compat
    base_url: https://openrouter.ai/api/v1/
    keys:
      - ${OR_KEY_1}
      - { label: backup, value: "${OR_KEY_2}" }
    headers: { X-Title: "Roundhouse $${literal}" }
models:
  smart:
    targets:
      - { provider: openrouter, model: anthropic/claude-sonnet-4.5 }
  "openrouter/*":
    targets: [ { provider: openrouter, model: "$1" } ]
virtual_keys:
  - name: search
    key_sha256: ` + hash + `
    models: ["smart"]
`

func TestParseInterpolatesAndDefaults(t *testing.T) {
	c, err := Parse([]byte(base), env(map[string]string{
		"OR_KEY_1": "sk-or-1: with colon",
		"OR_KEY_2": `sk-"quoted"`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	p := c.Providers["openrouter"]
	if got := p.Keys[0].Value.Reveal(); got != "sk-or-1: with colon" {
		t.Errorf("key 1 = %q", got)
	}
	if p.Keys[0].Label != "openrouter#1" || p.Keys[1].Label != "backup" {
		t.Errorf("labels = %q, %q", p.Keys[0].Label, p.Keys[1].Label)
	}
	if got := p.Keys[1].Value.Reveal(); got != `sk-"quoted"` {
		t.Errorf("key 2 = %q", got)
	}
	if p.BaseURL != "https://openrouter.ai/api/v1" {
		t.Errorf("base_url not trimmed: %q", p.BaseURL)
	}
	if p.Headers["X-Title"] != "Roundhouse ${literal}" {
		t.Errorf("escape: %q", p.Headers["X-Title"])
	}
	if c.Server.MaxBodyBytes != 1048576 {
		t.Errorf("max_body_bytes = %d", c.Server.MaxBodyBytes)
	}
	m := c.Models["smart"]
	if m.Strategy != "fallback" || m.Retry.MaxAttempts != DefaultMaxAttempts || m.Timeouts.TTFT.D() != DefaultTTFT {
		t.Errorf("model defaults not applied: %+v", m)
	}
}

func TestParseMissingEnvFails(t *testing.T) {
	_, err := Parse([]byte(base), env(map[string]string{"OR_KEY_1": "x"}))
	if err == nil || !strings.Contains(err.Error(), "OR_KEY_2 is not set") {
		t.Fatalf("want missing env error, got %v", err)
	}
}

func TestParseEmptyEnvFails(t *testing.T) {
	_, err := Parse([]byte(base), env(map[string]string{"OR_KEY_1": "x", "OR_KEY_2": ""}))
	if err == nil || !strings.Contains(err.Error(), "OR_KEY_2 is not set") {
		t.Fatalf("want empty env error, got %v", err)
	}
}

func TestValidateRejectsBadConfig(t *testing.T) {
	bad := `
providers:
  p:
    type: carrier_pigeon
    base_url: https://x.example/v1?key=abc
    keys: []
    headers: { Authorization: "Bearer x" }
models:
  "a*b":
    strategy: cheapest
    targets: [ { provider: nope, model: "", weight: -1 } ]
virtual_keys:
  - name: a
    key_sha256: not-hex
  - name: a
    key_sha256: not-hex
`
	_, err := Parse([]byte(bad), env(nil))
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, want := range []string{
		"is not supported", "query string", "at least one key", "credentials in keys",
		"one trailing", "unknown provider", "model: required", "64 hex", "duplicate \"a\"",
		"is unknown", "weight: must be",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
}

func TestUnknownFieldFails(t *testing.T) {
	_, err := Parse([]byte(base+"\nservr: {}\n"), env(map[string]string{"OR_KEY_1": "a", "OR_KEY_2": "b"}))
	if err == nil || !strings.Contains(err.Error(), "servr") {
		t.Fatalf("want unknown field error, got %v", err)
	}
}

func TestRequiresVirtualKey(t *testing.T) {
	cfg := strings.Split(base, "virtual_keys:")[0]
	_, err := Parse([]byte(cfg), env(map[string]string{"OR_KEY_1": "a", "OR_KEY_2": "b"}))
	if err == nil || !strings.Contains(err.Error(), "at least one virtual key") {
		t.Fatalf("got %v", err)
	}
}

func TestAdminTokenValidation(t *testing.T) {
	e := env(map[string]string{"OR_KEY_1": "a", "OR_KEY_2": "b"})
	for tok, want := range map[string]string{
		"short":                               "at least 32",
		"changeme-changeme-changeme-changeme": "placeholder",
		"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08": "",
	} {
		cfg := strings.Replace(base, "server:\n", "server:\n  admin_token: \""+tok+"\"\n", 1)
		_, err := Parse([]byte(cfg), e)
		switch {
		case want == "" && err != nil:
			t.Errorf("%q rejected: %v", tok, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%q: want %q, got %v", tok, want, err)
		}
	}
}

func TestDaysDurationAndUsageDefaults(t *testing.T) {
	cfg := base + "\nusage: { retention: 90d }\n"
	c, err := Parse([]byte(cfg), env(map[string]string{"OR_KEY_1": "a", "OR_KEY_2": "b"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Usage.Retention.D() != 90*24*time.Hour || c.Usage.BatchSize != 1000 || !*c.Usage.LogRequests {
		t.Fatalf("usage = %+v", c.Usage)
	}
	if c.Providers["openrouter"].PricingSync != "openrouter" {
		t.Fatal("openrouter.ai should sync pricing by default")
	}
}

func TestKeysOnlyInDatabase(t *testing.T) {
	e := env(map[string]string{"OR_KEY_1": "a", "OR_KEY_2": "b"})
	noKeys := strings.Split(base, "virtual_keys:")[0]
	// A database alone isn't enough: someone must be able to create keys.
	_, err := Parse([]byte(noKeys+"database: { url: postgres://u:p@db/rh }\n"), e)
	if err == nil || !strings.Contains(err.Error(), "admin_token") {
		t.Fatalf("want admin_token error, got %v", err)
	}
	cfg := strings.Replace(noKeys, "server:\n", "server:\n  admin_token: 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08\n", 1)
	if _, err := Parse([]byte(cfg+"database: { url: postgres://u:p@db/rh }\n"), e); err != nil {
		t.Fatalf("keys managed via API should be allowed: %v", err)
	}
}

func TestBedrockProvider(t *testing.T) {
	e := env(map[string]string{"OR_KEY_1": "a", "OR_KEY_2": "b"})
	ok := strings.Replace(base, "providers:\n", "providers:\n  br:\n    type: bedrock\n    region: us-east-1\n", 1)
	if _, err := Parse([]byte(ok), e); err != nil {
		t.Fatalf("bedrock with the default credential chain: %v", err)
	}
	for cfg, want := range map[string]string{
		"  br:\n    type: bedrock\n":                                             "region: required",
		"  br:\n    type: bedrock\n    region: x\n    keys: [ k ]\n":             "AWS credentials",
		"  br:\n    type: bedrock\n    region: x\n    auth: { mode: static }\n":  "access_key_id and secret_access_key",
		"  br:\n    type: bedrock\n    region: x\n    auth: { mode: profile }\n": "auth.profile: required",
		"  br:\n    type: bedrock\n    region: x\n    auth: { mode: magic }\n":   "auth.mode",
	} {
		_, err := Parse([]byte(strings.Replace(base, "providers:\n", "providers:\n"+cfg, 1)), e)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: want %q, got %v", cfg, want, err)
		}
	}
}

func TestPayloadsConfig(t *testing.T) {
	vars := env(map[string]string{"OR_KEY_1": "a", "OR_KEY_2": "b"})
	if _, err := Parse([]byte(base+"payloads: { enabled: true }\n"), vars); err == nil || !strings.Contains(err.Error(), "needs database.url") {
		t.Fatalf("payloads without a database: %v", err)
	}
	c, err := Parse([]byte(base+"database: { url: \"postgres://x\" }\npayloads: { enabled: true }\n"), vars)
	if err != nil {
		t.Fatal(err)
	}
	if c.Payloads.MaxBytes != 256<<10 || c.Payloads.Retention.D() != 30*24*time.Hour {
		t.Errorf("defaults: %+v", c.Payloads)
	}
	c, err = Parse([]byte(base+"database: { url: \"postgres://x\" }\npayloads: { enabled: true, retention: 0s }\n"), vars)
	if err != nil || c.Payloads.Retention.D() != 0 {
		t.Errorf("explicit 0 must keep forever: %v %v", err, c.Payloads.Retention)
	}
}
