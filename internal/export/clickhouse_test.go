package export

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/secret"
	"github.com/drk1rd/roundhouse/internal/usage"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func rec(id string) *usage.Record {
	return &usage.Record{
		ID: id, CreatedAt: time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC), VirtualKey: "svc", RequestedModel: "smart",
		Route: "smart", Provider: "p", UpstreamModel: "m", Calls: 2, Status: usage.StatusOK, HTTPStatus: 200,
		Attempts: []usage.Attempt{{Provider: "a", Class: "upstream_5xx"}, {Provider: "p", Status: 200}},
		Latency:  1500 * time.Millisecond, PromptTokens: 10, CompletionTokens: 5, CostUSD: 0.002, CostSource: "provider",
		Tags: map[string]string{"team": "x"},
	}
}

func TestWritesBatchesToHTTPInterface(t *testing.T) {
	var mu sync.Mutex
	var queries, bodies []string
	var user string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		queries = append(queries, r.URL.Query().Get("query"))
		bodies = append(bodies, string(b))
		user = r.Header.Get("X-ClickHouse-User")
		mu.Unlock()
	}))
	defer srv.Close()
	c, err := NewClickHouse(ClickHouseConfig{URL: srv.URL, Database: "default", Table: "rh", User: "u", Password: secret.Secret("p")}, discard)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go c.Run(ctx)
	c.Record(rec("01a26457-0705-70d8-b1bc-a8ed6a78ab25"))
	c.Record(rec("01a26457-0705-70d8-b1bc-a8ed6a78ab26"))
	deadline := time.Now().Add(5 * time.Second)
	for c.Written.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	mu.Lock()
	defer mu.Unlock()
	if c.Written.Load() != 2 || !strings.HasPrefix(queries[0], "CREATE TABLE IF NOT EXISTS default.rh") || queries[1] != "INSERT INTO default.rh FORMAT JSONEachRow" || user != "u" {
		t.Fatalf("written=%d queries=%q user=%q", c.Written.Load(), queries, user)
	}
	first := strings.Split(strings.TrimSpace(bodies[1]), "\n")[0]
	if gjson.Get(first, "latency_ms").Float() != 1500 || gjson.Get(first, "tags.team").Str != "x" ||
		gjson.Get(first, "created_at").Str != "2026-12-11 10:00:00.000" || !strings.Contains(gjson.Get(first, "fallback_chain").Str, "upstream_5xx") {
		t.Fatalf("row = %s", first)
	}
}

func TestRejectsUnsafeIdentifiers(t *testing.T) {
	if _, err := NewClickHouse(ClickHouseConfig{URL: "http://x", Database: "default", Table: "rh; DROP TABLE x"}, discard); err == nil {
		t.Fatal("unsafe table name accepted")
	}
}

// Against a real ClickHouse when ROUNDHOUSE_TEST_CLICKHOUSE_URL is set.
func TestRealClickHouse(t *testing.T) {
	u := os.Getenv("ROUNDHOUSE_TEST_CLICKHOUSE_URL")
	if u == "" {
		t.Skip("ROUNDHOUSE_TEST_CLICKHOUSE_URL not set")
	}
	table := "rh_test_" + time.Now().Format("150405")
	c, err := NewClickHouse(ClickHouseConfig{URL: u, Database: "default", Table: table}, discard)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go c.Run(ctx)
	c.Record(rec("01a26457-0705-70d8-b1bc-a8ed6a78ab27"))
	deadline := time.Now().Add(10 * time.Second)
	for c.Written.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	if c.Written.Load() != 1 {
		t.Fatalf("not written (failed batches %d)", c.FailedBatches.Load())
	}
	resp, err := http.Get(u + "/?query=" + "SELECT%20virtual_key%2C%20cost_usd%2C%20tags%5B%27team%27%5D%20FROM%20default." + table + "%20FORMAT%20TSV")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.TrimSpace(string(b)) != "svc\t0.002\tx" {
		t.Fatalf("query result %q", b)
	}
	if r, err := http.Post(u+"/?query=DROP%20TABLE%20default."+table, "text/plain", nil); err == nil {
		r.Body.Close()
	}
}
