package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/shared"
	"github.com/drk1rd/roundhouse/internal/store/storetest"
	"github.com/drk1rd/roundhouse/internal/usage"
	fu "github.com/drk1rd/roundhouse/test/fakeupstream"
)

type node struct {
	srv *Server
	gw  *httptest.Server
}

// twoNodes starts two gateways sharing one Postgres schema and one Redis.
func twoNodes(t *testing.T) (a, b node, up *fu.Server) {
	t.Helper()
	redisURL := os.Getenv("ROUNDHOUSE_TEST_REDIS_URL")
	if redisURL == "" {
		t.Skip("ROUNDHOUSE_TEST_REDIS_URL not set")
	}
	db := storetest.DB(t) // skips without Postgres
	up = fu.New()
	t.Cleanup(up.Close)
	var rb [4]byte
	_, _ = rand.Read(rb[:])
	prefix := "rhtest:" + hex.EncodeToString(rb[:]) + ":"
	cfg, err := config.Parse([]byte(`
server: { admin_token: `+adminToken+` }
database: { url: "postgres://ignored" }
providers:
  primary: { type: openai_compat, base_url: `+up.URL+`, keys: [ k1 ] }
models:
  smart:
    targets: [ { provider: primary, model: model-a } ]
    cache: { ttl: 1h }
`), func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	mk := func() node {
		sc, err := shared.New(redisURL, prefix, log)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { sc.Close() })
		w, _ := usage.NewWriter(db, usage.WriterConfig{QueueSize: 100, BatchSize: 10, FlushInterval: 10 * time.Millisecond, SpillDir: t.TempDir()}, log)
		w.Start()
		srv, err := New(cfg, log, Options{DB: db, Writer: w, Shared: sc})
		if err != nil {
			t.Fatal(err)
		}
		srv.Start(ctx)
		gw := httptest.NewServer(srv.Handler())
		t.Cleanup(gw.Close)
		return node{srv, gw}
	}
	return mk(), mk(), up
}

func call(t *testing.T, n node, method, path, auth, body string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, n.gw.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+auth)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestTwoNodesShareKeysLimitsCacheAndBudgets(t *testing.T) {
	a, b, up := twoNodes(t)
	up.Script("model-a", fu.Step{Body: fu.Completion("shared answer")}) // $0.00025 each

	// A key created on node A works on node B straight away (Redis notice,
	// not the 30-second reload).
	_, body := call(t, a, "POST", "/admin/api/keys", adminToken, `{"name":"app","rpm":4,"daily_budget_usd":0.0006}`)
	key := gjson.Get(body, "key").Str
	if key == "" {
		t.Fatalf("create: %s", body)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if r, _ := call(t, b, "GET", "/v1/models", key, ""); r.StatusCode == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("node B never saw the new key")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Cache: node A stores the answer, node B serves it without an upstream call.
	q := `{"model":"smart","messages":[{"role":"user","content":"hello"}]}`
	if r, _ := call(t, a, "POST", "/v1/chat/completions", key, q); r.Header.Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("A: %q", r.Header.Get("X-Gateway-Cache"))
	}
	if r, body := call(t, b, "POST", "/v1/chat/completions", key, q); r.Header.Get("X-Gateway-Cache") != "hit" || !strings.Contains(body, "shared answer") {
		t.Fatalf("B: %q %s", r.Header.Get("X-Gateway-Cache"), body)
	}
	if up.Count("model-a") != 1 {
		t.Fatalf("upstream calls = %d", up.Count("model-a"))
	}

	// Rate limit: 4/min across both nodes; 2 used above.
	codes := []int{}
	for i := range 3 {
		n := a
		if i%2 == 1 {
			n = b
		}
		r, _ := call(t, n, "POST", "/v1/chat/completions", key, `{"model":"smart","messages":[{"role":"user","content":"q`+string(rune('a'+i))+`"}]}`)
		codes = append(codes, r.StatusCode)
	}
	if codes[0] != 200 || codes[1] != 200 || codes[2] != 429 {
		t.Fatalf("status codes across nodes = %v, want 200 200 429", codes)
	}

	// Budget: A and B each spent $0.00025 (the cache hit was free), so
	// $0.0005 of $0.0006 is used. After one more paid request on A, B must
	// refuse once spend has synced (about a second).
	call(t, a, "PATCH", "/admin/api/keys/app", adminToken, `{"rpm":0}`)
	time.Sleep(200 * time.Millisecond)
	if r, _ := call(t, a, "POST", "/v1/chat/completions", key, `{"model":"smart","messages":[{"role":"user","content":"z"}]}`); r.StatusCode != 200 {
		t.Fatalf("paid request on A: %d", r.StatusCode)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		r, body := call(t, b, "POST", "/v1/chat/completions", key, `{"model":"smart","messages":[{"role":"user","content":"y"}]}`)
		if r.StatusCode == 429 && strings.Contains(body, "budget") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("node B never enforced the shared budget: %d %s", r.StatusCode, body)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
