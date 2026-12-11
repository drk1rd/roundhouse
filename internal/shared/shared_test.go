package shared

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/drk1rd/roundhouse/internal/cache"
)

// client returns a client with a unique prefix, or skips without Redis.
func client(t *testing.T) *Client {
	t.Helper()
	url := os.Getenv("ROUNDHOUSE_TEST_REDIS_URL")
	if url == "" {
		t.Skip("ROUNDHOUSE_TEST_REDIS_URL not set")
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	c, err := New(url, "rhtest:"+hex.EncodeToString(b[:])+":", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c
}

// Two "nodes" (separate clients, same prefix) share one budget of requests.
func TestLimiterIsSharedAcrossNodes(t *testing.T) {
	a := client(t)
	b, _ := New(os.Getenv("ROUNDHOUSE_TEST_REDIS_URL"), a.prefix, a.log)
	defer b.Close()
	la, lb := a.Limiter(), b.Limiter()
	var mu sync.Mutex
	admitted, failOpen := 0, 0
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l := la
			if i%2 == 1 {
				l = lb
			}
			d := l.Admit("svc", 10, 0, 0)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case d.RemainingRequests < 0: // Redis did not answer in time: let through by design
				failOpen++
			case d.OK:
				admitted++
			}
		}()
	}
	wg.Wait()
	// Redis must never admit more than the limit. Under heavy load a few
	// calls can time out and fail open; then fewer than 10 are counted here.
	if admitted > 10 || (failOpen == 0 && admitted != 10) {
		t.Fatalf("admitted %d (and %d failed open) across two nodes with rpm 10", admitted, failOpen)
	}
	d := la.Admit("svc", 10, 0, 0)
	if d.OK || d.Reason != "rpm" || d.RetryAfter <= 0 || d.RetryAfter > 7*time.Second {
		t.Fatalf("11th: %+v", d)
	}
}

func TestTokenDebt(t *testing.T) {
	l := client(t).Limiter()
	if d := l.Admit("k", 0, 1000, 100); !d.OK || d.RemainingTokens != 900 || d.RemainingRequests != -1 {
		t.Fatalf("first: %+v", d)
	}
	l.Settle("k", 1000, 1400) // used 1500 in total
	if d := l.Admit("k", 0, 1000, 100); d.OK || d.Reason != "tpm" {
		t.Fatalf("should be refused while in debt: %+v", d)
	}
}

func TestCacheRoundTrip(t *testing.T) {
	c := client(t).Cache(1 << 20)
	ctx := context.Background()
	c.Set(ctx, "k1", &cache.Entry{Body: []byte(`{"a":1}`), Provider: "p", CreatedAt: time.Now()}, 200*time.Millisecond)
	e, ok := c.Get(ctx, "k1")
	if !ok || string(e.Body) != `{"a":1}` || e.Provider != "p" {
		t.Fatalf("get: %v %+v", ok, e)
	}
	time.Sleep(300 * time.Millisecond)
	if _, ok := c.Get(ctx, "k1"); ok {
		t.Fatal("TTL ignored")
	}
}

func TestSpendSummedAcrossNodes(t *testing.T) {
	a := client(t)
	b, _ := New(os.Getenv("ROUNDHOUSE_TEST_REDIS_URL"), a.prefix, a.log)
	defer b.Close()
	sa, sb := a.Spend(), b.Spend()
	sa.Add("svc", 1.25)
	sb.Add("svc", 0.75)
	ctx := context.Background()
	if _, err := sa.Sync(ctx, nil); err != nil {
		t.Fatal(err)
	}
	got, err := sb.Sync(ctx, []string{"svc"})
	if err != nil {
		t.Fatal(err)
	}
	if got["svc"] != [2]float64{2, 2} {
		t.Fatalf("totals = %v, want 2 for day and month", got["svc"])
	}
}

func TestKeyChangeNotice(t *testing.T) {
	c := client(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan struct{}, 1)
	go c.OnKeysChanged(ctx, func() { got <- struct{}{} })
	deadline := time.After(3 * time.Second)
	for {
		c.PublishKeysChanged(ctx) // repeat until the subscription is live
		select {
		case <-got:
			return
		case <-deadline:
			t.Fatal("no notice received")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// With Redis down, requests are never blocked and the cache just misses.
func TestFailsOpen(t *testing.T) {
	c, err := New("redis://127.0.0.1:1/0", "x:", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := time.Now()
	if d := c.Limiter().Admit("k", 1, 1, 1); !d.OK {
		t.Fatal("limiter must fail open")
	}
	if _, ok := c.Cache(1<<20).Get(context.Background(), "k"); ok {
		t.Fatal("cache must miss")
	}
	s := c.Spend()
	s.Add("k", 1)
	if _, err := s.Sync(context.Background(), []string{"k"}); err == nil {
		t.Fatal("sync should report the failure")
	}
	if s.pending["k|d|"+time.Now().UTC().Format("2006-01-02")] != 1 {
		t.Fatal("unsynced spend must be kept for the next try")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("failing open took %v", d)
	}
}
