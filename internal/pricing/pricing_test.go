package pricing

import (
	"context"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
)

const catalogue = `{"data":[
 {"id":"anthropic/claude-sonnet-4.5","context_length":200000,
  "pricing":{"prompt":"0.000003","completion":"0.000015","input_cache_read":"0.0000003"}},
 {"id":"openrouter/auto","context_length":2000000,"pricing":{"prompt":"-1","completion":"-1"}},
 {"id":"meta-llama/free","context_length":8192,"pricing":{"prompt":"0","completion":"0"}}
]}`

func near(a, b float64) bool { return math.Abs(a-b) < 1e-12 }

func TestSyncAndCost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("catalogue sync must not send a key")
		}
		_, _ = io.WriteString(w, catalogue)
	}))
	defer srv.Close()
	c := New(map[string]map[string]Price{"openai": {"gpt-5": {Input: 1.25e-6, Output: 10e-6}}},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	n, err := c.SyncOpenRouter(context.Background(), "openrouter", srv.URL, srv.Client())
	if err != nil || n != 3 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	// 1000 prompt (400 cached) + 100 completion.
	cost, ok := c.Cost("openrouter", "anthropic/claude-sonnet-4.5", 1000, 100, 400)
	if want := 600*3e-6 + 400*0.3e-6 + 100*15e-6; !ok || !near(cost, want) {
		t.Fatalf("cost = %v, want %v", cost, want)
	}
	if _, ok := c.Cost("openrouter", "openrouter/auto", 10, 10, 0); ok {
		t.Fatal("variable price must be unknown, not free")
	}
	if cost, ok := c.Cost("openrouter", "meta-llama/free", 10, 10, 0); !ok || cost != 0 {
		t.Fatal("free model should cost 0")
	}
	if cost, ok := c.Cost("openai", "gpt-5", 1000, 1000, 0); !ok || !near(cost, 0.01125) {
		t.Fatalf("static price: %v", cost)
	}
	if c.ContextWindow("openrouter", "anthropic/claude-sonnet-4.5") != 200000 {
		t.Fatal("context window not synced")
	}
	if _, ok := c.Price("openai", "unknown"); ok {
		t.Fatal("unknown model priced")
	}
}

func TestSyncFailureKeepsOldPrices(t *testing.T) {
	ok := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ok {
			w.WriteHeader(500)
			return
		}
		_, _ = io.WriteString(w, catalogue)
	}))
	defer srv.Close()
	c := New(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := c.SyncOpenRouter(context.Background(), "or", srv.URL, srv.Client()); err != nil {
		t.Fatal(err)
	}
	ok = false
	if _, err := c.SyncOpenRouter(context.Background(), "or", srv.URL, srv.Client()); err == nil {
		t.Fatal("want error")
	}
	if c.Len("or") != 3 {
		t.Fatal("failed sync wiped the catalogue")
	}
}
