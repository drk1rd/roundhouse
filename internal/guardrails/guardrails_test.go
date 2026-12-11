package guardrails

import (
	"context"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func mustCompile(t *testing.T, specs ...Spec) *Set {
	t.Helper()
	s, err := Compile(specs)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRedactAndBlock(t *testing.T) {
	s := mustCompile(t,
		Spec{Name: "pii", Action: "redact", Detectors: []string{"email", "credit_card"}},
		Spec{Name: "secrets", Action: "block", Detectors: []string{"aws_access_key", "private_key"}, Patterns: []string{`(?i)project nightingale`}},
	)
	body := `{"model":"smart","messages":[{"role":"user","content":"Mail jane@example.com, card 4111 1111 1111 1111, order 1234 5678 9012 3456 <b>x</b>"}]}`
	res, err := s.Apply(context.Background(), "svc", "smart", []byte(body))
	if err != nil || res.Blocked != nil {
		t.Fatalf("err=%v blocked=%v", err, res.Blocked)
	}
	content := gjson.GetBytes(res.Body, "messages.0.content").Str
	if strings.Contains(content, "jane@example.com") || strings.Contains(content, "4111 1111") {
		t.Fatalf("not redacted: %s", content)
	}
	if !strings.Contains(content, "1234 5678 9012 3456") {
		t.Errorf("a number failing the Luhn check must be left alone: %s", content)
	}
	if !strings.Contains(content, "<b>x</b>") || gjson.GetBytes(res.Body, "model").Str != "smart" {
		t.Errorf("other content changed: %s", res.Body)
	}
	if Summary(res.Redactions) != "pii/credit_card=1, pii/email=1" {
		t.Errorf("summary = %q", Summary(res.Redactions))
	}

	for _, text := range []string{"key AKIAABCDEFGHIJKLMNOP here", "-----BEGIN RSA PRIVATE KEY-----", "about Project Nightingale"} {
		res, _ := s.Apply(context.Background(), "svc", "smart", []byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"`+text+`"}]}]}`))
		if res.Blocked == nil || res.Blocked.Name != "secrets" {
			t.Errorf("%q not blocked", text)
		}
	}
}

func TestScopeByModelAndKey(t *testing.T) {
	s := mustCompile(t, Spec{Name: "r", Action: "block", Detectors: []string{"email"}, Models: []string{"external-*"}, Keys: []string{"support-*"}})
	b := []byte(`{"messages":[{"role":"user","content":"a@b.co"}]}`)
	if res, _ := s.Apply(context.Background(), "support-bot", "external-gpt", b); res.Blocked == nil {
		t.Error("should apply")
	}
	if res, _ := s.Apply(context.Background(), "billing", "external-gpt", b); res.Blocked != nil {
		t.Error("wrong key should not apply")
	}
	if res, _ := s.Apply(context.Background(), "support-bot", "internal", b); res.Blocked != nil {
		t.Error("wrong model should not apply")
	}
}

func TestIdentifiersAreNotScanned(t *testing.T) {
	s := mustCompile(t, Spec{Name: "r", Action: "block", Patterns: []string{"smart"}})
	if res, _ := s.Apply(context.Background(), "k", "m", []byte(`{"model":"smart","messages":[]}`)); res.Blocked != nil {
		t.Error("the model field must not be scanned")
	}
}

func TestCompileErrors(t *testing.T) {
	if _, err := Compile([]Spec{{Name: "x", Detectors: []string{"nope"}}}); err == nil {
		t.Error("unknown detector accepted")
	}
	if _, err := Compile([]Spec{{Name: "x", Patterns: []string{"("}}}); err == nil {
		t.Error("bad regex accepted")
	}
}

func TestAPIKeyDetector(t *testing.T) {
	for _, k := range []string{"sk-proj-abcdefghijklmnopqrstuvwx", "sk-ant-api03-abcdefghijklmnopqrstuv", "ghp_abcdefghijklmnopqrstuvwxyzABCDEFGHIJ"} {
		if !Detectors["api_key"].MatchString("use " + k + " now") {
			t.Errorf("%s not detected", k)
		}
	}
}
