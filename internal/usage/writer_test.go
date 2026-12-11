package usage_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/drk1rd/roundhouse/internal/reqctx"
	"github.com/drk1rd/roundhouse/internal/store"
	"github.com/drk1rd/roundhouse/internal/store/storetest"
	"github.com/drk1rd/roundhouse/internal/usage"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func rec(key, model string, cost float64, tags map[string]string) *usage.Record {
	return &usage.Record{
		ID: reqctx.NewID(), CreatedAt: time.Now(), VirtualKey: key, RequestedModel: model, Route: model,
		Provider: "or", UpstreamModel: "up/" + model, ProviderKey: "or#1", Calls: 1,
		Attempts: []usage.Attempt{{Provider: "or", Model: "up/" + model, Key: "or#1", Status: 200}},
		Status:   usage.StatusOK, HTTPStatus: 200, Latency: 120 * time.Millisecond,
		PromptTokens: 10, CompletionTokens: 5, CostUSD: cost, CostSource: "provider", Tags: tags,
	}
}

func cfg(t *testing.T) usage.WriterConfig {
	return usage.WriterConfig{QueueSize: 100, BatchSize: 3, FlushInterval: 20 * time.Millisecond, SpillDir: t.TempDir()}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWriterStoresRowsAndRollups(t *testing.T) {
	db := storetest.DB(t)
	ctx := context.Background()
	w, err := usage.NewWriter(db, cfg(t), discard)
	if err != nil {
		t.Fatal(err)
	}
	w.Start()
	failed := rec("svc", "smart", 0.5, map[string]string{"team": "a"})
	failed.Status, failed.Attempts = usage.StatusError, append(failed.Attempts, usage.Attempt{Provider: "b", Model: "x", Skipped: "circuit_open"})
	for _, r := range []*usage.Record{
		rec("svc", "smart", 0.25, map[string]string{"team": "a"}),
		rec("svc", "smart", 0.25, map[string]string{"team": "a", "feature": "chat"}),
		failed,
		rec("other", "fast", 0, nil),
	} {
		w.Record(r)
	}
	waitFor(t, func() bool { return w.Written.Load() == 4 })
	w.Close(ctx)

	var n int
	_ = db.QueryRow(ctx, "SELECT count(*) FROM requests").Scan(&n)
	if n != 4 {
		t.Fatalf("requests = %d", n)
	}
	var reqs, errs, fallbacks, prompt int64
	var cost float64
	err = db.QueryRow(ctx, `SELECT sum(requests), sum(errors), sum(fallbacks), sum(prompt_tokens), sum(cost_usd)::float8
		FROM usage_hourly WHERE virtual_key = 'svc'`).Scan(&reqs, &errs, &fallbacks, &prompt, &cost)
	if err != nil {
		t.Fatal(err)
	}
	if reqs != 3 || errs != 1 || fallbacks != 1 || prompt != 30 || cost != 1.0 {
		t.Fatalf("rollup: reqs=%d errs=%d fallbacks=%d prompt=%d cost=%v", reqs, errs, fallbacks, prompt, cost)
	}
	var teamA int64
	_ = db.QueryRow(ctx, `SELECT requests FROM usage_hourly_tags WHERE tag_key='team' AND tag_value='a'`).Scan(&teamA)
	if teamA != 3 {
		t.Fatalf("tag rollup team=a: %d", teamA)
	}
}

// With the database down, records spill to disk; a later writer replays
// them, and replaying the same file again doesn't double count.
func TestWriterSpillsAndReplays(t *testing.T) {
	good := storetest.DB(t)
	ctx := context.Background()
	c := cfg(t)

	broken, err := store.Open(ctx, storetest.URL(t), 1)
	if err != nil {
		t.Fatal(err)
	}
	broken.Close() // every write now fails
	w, _ := usage.NewWriter(broken, c, discard)
	w.Start()
	for range 5 {
		w.Record(rec("svc", "smart", 0.1, nil))
	}
	waitFor(t, func() bool { return w.Spilled.Load() == 5 })
	w.Close(ctx)

	files, _ := filepath.Glob(filepath.Join(c.SpillDir, "*.jsonl"))
	if len(files) == 0 {
		t.Fatal("no spill file")
	}
	keep, _ := os.ReadFile(files[0])

	w2, _ := usage.NewWriter(good, c, discard)
	w2.Start() // replays on start
	waitFor(t, func() bool { return w2.Replayed.Load() == 5 })
	w2.Close(ctx)
	if left, _ := filepath.Glob(filepath.Join(c.SpillDir, "*.jsonl")); len(left) != 0 {
		t.Fatalf("spill files left: %v", left)
	}

	// Simulate a crash after commit but before the file was deleted.
	_ = os.WriteFile(files[0], keep, 0o600)
	w3, _ := usage.NewWriter(good, c, discard)
	w3.Start()
	waitFor(t, func() bool { left, _ := filepath.Glob(filepath.Join(c.SpillDir, "*.jsonl")); return len(left) == 0 })
	w3.Close(ctx)
	var n, reqs int64
	_ = good.QueryRow(ctx, "SELECT count(*) FROM requests").Scan(&n)
	_ = good.QueryRow(ctx, "SELECT sum(requests) FROM usage_hourly").Scan(&reqs)
	if n != 5 || reqs != 5 {
		t.Fatalf("after double replay: rows=%d rollup=%d, want 5/5", n, reqs)
	}
}

// A full queue spills instead of blocking the caller.
func TestRecordNeverBlocks(t *testing.T) {
	db := storetest.DB(t)
	c := cfg(t)
	c.QueueSize = 1
	w, _ := usage.NewWriter(db, c, discard) // not started: nothing drains the queue
	start := time.Now()
	for range 50 {
		w.Record(rec("svc", "m", 0, nil))
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Record blocked for %v", d)
	}
	if w.Spilled.Load() != 49 {
		t.Fatalf("spilled %d, want 49", w.Spilled.Load())
	}
}
