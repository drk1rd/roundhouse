package secrets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileAndEnv(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "key")
	if err := os.WriteFile(p, []byte("sk-from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	j := filepath.Join(dir, "json")
	_ = os.WriteFile(j, []byte(`{"api_key":"sk-json","other":1}`), 0o600)
	r := &Resolver{Env: func(n string) (string, bool) { return map[string]string{"A": "env-a"}[n], n == "A" }}
	for name, want := range map[string]string{"A": "env-a", "file:" + p: "sk-from-file", "file:" + j + "#api_key": "sk-json"} {
		if v, err := r.Resolve(context.Background(), name); err != nil || v != want {
			t.Errorf("%s = %q, %v", name, v, err)
		}
	}
	if _, ok := r.Lookup("file:/nope"); ok || !strings.Contains(r.Errors(), "/nope") {
		t.Fatalf("missing file: %q", r.Errors())
	}
}

func TestVault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != "root" || r.URL.Path != "/v1/secret/data/openai" {
			w.WriteHeader(403)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"data":{"api_key":"sk-vault","org":"o1"},"metadata":{"version":3}}}`))
	}))
	defer srv.Close()
	t.Setenv("VAULT_ADDR", srv.URL)
	t.Setenv("VAULT_TOKEN", "root")
	r := &Resolver{}
	if v, err := r.Resolve(context.Background(), "vault:secret/openai#api_key"); err != nil || v != "sk-vault" {
		t.Fatalf("%q %v", v, err)
	}
	if _, err := r.Resolve(context.Background(), "vault:secret/openai"); err == nil {
		t.Fatal("several fields need #field")
	}
	t.Setenv("VAULT_TOKEN", "wrong")
	if _, err := r.Resolve(context.Background(), "vault:secret/openai#api_key"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("bad token: %v", err)
	}
}
