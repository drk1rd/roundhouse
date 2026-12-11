package openaicompat

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/secret"
)

// A service account's JSON is exchanged for an access token (once, then
// reused), and the token is what the upstream sees.
func TestVertexServiceAccount(t *testing.T) {
	var exchanges atomic.Int32
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || r.Form.Get("assertion") == "" {
			http.Error(w, "bad grant", 400)
			return
		}
		exchanges.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"ya29.test-token","token_type":"Bearer","expires_in":3600}`)
	}))
	defer tokenSrv.Close()
	var auth atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth.Store(r.Header.Get("Authorization") + " " + r.URL.Path)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"hi"}}]}`)
	}))
	defer up.Close()

	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	sa, _ := json.Marshal(map[string]string{
		"type": "service_account", "project_id": "p", "private_key_id": "k1",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": "gw@p.iam.gserviceaccount.com", "token_uri": tokenSrv.URL,
	})
	c := New("vertex", config.Provider{Type: "vertex", BaseURL: up.URL, Keys: []config.ProviderKey{{Label: "sa", Value: secret.Secret(sa)}}}, nil)
	for range 3 {
		resp, err := c.Do(context.Background(), "/chat/completions", []byte(`{"model":"google/gemini-2.5-flash"}`), 0)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if got := auth.Load().(string); !strings.HasPrefix(got, "Bearer ya29.test-token /chat/completions") {
		t.Fatalf("upstream saw %q", got)
	}
	if n := exchanges.Load(); n != 1 {
		t.Fatalf("token exchanged %d times, want 1 (reused)", n)
	}
}

func TestVertexBadCredentialsAreAnAuthError(t *testing.T) {
	c := New("vertex", config.Provider{Type: "vertex", BaseURL: "http://127.0.0.1:1", Keys: []config.ProviderKey{{Label: "sa", Value: "not json"}}}, nil)
	_, err := c.Do(context.Background(), "/chat/completions", []byte(`{}`), 0)
	if err == nil || !strings.Contains(err.Error(), "Google credentials") {
		t.Fatalf("err = %v", err)
	}
}

func TestVertexURL(t *testing.T) {
	if u := config.VertexURL("my-proj", "us-central1"); u != "https://us-central1-aiplatform.googleapis.com/v1/projects/my-proj/locations/us-central1/endpoints/openapi" {
		t.Fatal(u)
	}
	if u := config.VertexURL("p", "global"); !strings.HasPrefix(u, "https://aiplatform.googleapis.com/") {
		t.Fatal(u)
	}
}
