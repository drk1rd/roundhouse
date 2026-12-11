package cache

import (
	"context"
	"strings"
	"testing"
	"time"
)

func entry(body string) *Entry { return &Entry{Body: []byte(body), Provider: "p"} }

func TestKeyIgnoresIrrelevantFields(t *testing.T) {
	a := Key("svc", "chat", []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"user":"u1","stream":false}`))
	b := Key("svc", "chat", []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"user":"u2"}`))
	if a != b {
		t.Fatal("user/stream should not change the key")
	}
	if a == Key("other-app", "chat", []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)) {
		t.Fatal("scope must change the key")
	}
	if a == Key("svc", "chat", []byte(`{"model":"m","messages":[{"role":"user","content":"hi!"}]}`)) {
		t.Fatal("content must change the key")
	}
	if a == Key("svc", "embeddings", []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)) {
		t.Fatal("endpoint must change the key")
	}
}

func TestTTLAndLRU(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_000_000, 0)
	c := NewMemory(1000, 1000)
	c.now = func() time.Time { return now }
	c.Set(ctx, "a", entry(strings.Repeat("x", 300)), time.Minute)
	c.Set(ctx, "b", entry(strings.Repeat("y", 300)), time.Minute)
	if _, ok := c.Get(ctx, "a"); !ok { // a is now most recent
		t.Fatal("a missing")
	}
	c.Set(ctx, "c", entry(strings.Repeat("z", 300)), time.Minute) // evicts b (least recent)
	if _, ok := c.Get(ctx, "b"); ok {
		t.Fatal("b should have been evicted")
	}
	if _, ok := c.Get(ctx, "a"); !ok {
		t.Fatal("a should have survived")
	}
	now = now.Add(2 * time.Minute)
	if _, ok := c.Get(ctx, "a"); ok {
		t.Fatal("expired entry returned")
	}
	c.Set(ctx, "huge", entry(strings.Repeat("h", 2000)), time.Minute)
	if _, ok := c.Get(ctx, "huge"); ok {
		t.Fatal("entry larger than the cache was stored")
	}
	if s := c.Stats(); s.Evicted != 1 || s.Bytes < 0 {
		t.Fatalf("stats = %+v", s)
	}
}
