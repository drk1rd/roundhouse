package server

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/config"
	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

// A provider key read from a secret file is replaced while the gateway runs.
func TestSecretRotationWithoutRestart(t *testing.T) {
	up := fu.New()
	defer up.Close()
	up.Script("m", fu.Step{Body: fu.Completion("ok")})
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "openai-key")
	if err := os.WriteFile(keyFile, []byte("sk-old"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, hash, _ := auth.Generate()
	cfgPath := filepath.Join(dir, "roundhouse.yaml")
	yaml := `
server: { admin_token: ` + adminToken + ` }
providers:
  p: { type: openai_compat, base_url: ` + up.URL + `, keys: [ { label: main, value: "${file:` + keyFile + `}" } ] }
models:
  m: { targets: [ { provider: p, model: m } ] }
virtual_keys: [ { name: app, key_sha256: ` + hash + ` } ]
`
	_ = os.WriteFile(cfgPath, []byte(yaml), 0o600)
	if !config.UsesSecretRefs(cfgPath) {
		t.Fatal("the file uses a secret reference")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Options{Sink: &captureSink{ch: make(chan struct{}, 100)}})
	if err != nil {
		t.Fatal(err)
	}
	gw := httptest.NewServer(srv.Handler())
	defer gw.Close()
	e := &env{gw: gw, key: key, up: up}
	call := func() string {
		resp := e.post(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
		readBody(t, resp)
		r := up.Requests()
		return r[len(r)-1].Auth
	}
	if a := call(); a != "Bearer sk-old" {
		t.Fatalf("first call used %q", a)
	}
	_ = os.WriteFile(keyFile, []byte("sk-new"), 0o600)
	fresh, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.RefreshSecrets(context.Background(), fresh); err != nil {
		t.Fatal(err)
	}
	if a := call(); a != "Bearer sk-new" {
		t.Fatalf("after rotation the call used %q", a)
	}
	// A reference that cannot be read says which one.
	_ = os.Remove(keyFile)
	if _, err := config.Load(cfgPath); err == nil || !strings.Contains(err.Error(), keyFile) {
		t.Fatalf("missing secret error: %v", err)
	}
}
