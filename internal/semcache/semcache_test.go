package semcache

import (
	"context"
	"testing"
	"time"

	"github.com/drk1rd/roundhouse/internal/store/storetest"
)

func TestSearchThresholdAndExpiry(t *testing.T) {
	x := &Index{}
	now := time.Now()
	x.Add(context.Background(), "s", &Entry{Vec: Normalize([]float32{1, 0}), Body: []byte("a"), ExpiresAt: now.Add(time.Hour)})
	x.Add(context.Background(), "s", &Entry{Vec: Normalize([]float32{0, 1}), Body: []byte("b"), ExpiresAt: now.Add(-time.Second)})
	if e, sim := x.Search("s", Normalize([]float32{1, 0.1}), 0.9, now); e == nil || string(e.Body) != "a" || sim < 0.99 {
		t.Fatalf("close: %v %v", e, sim)
	}
	if e, _ := x.Search("s", Normalize([]float32{0, 1}), 0.9, now); e != nil {
		t.Fatal("an expired entry was returned")
	}
	if e, _ := x.Search("other", Normalize([]float32{1, 0}), 0.5, now); e != nil {
		t.Fatal("scopes must not mix")
	}
}

// Entries stored by one instance are found by another after a sync.
func TestSharedThroughPostgres(t *testing.T) {
	db := storetest.DB(t)
	ctx := context.Background()
	a, b := &Index{DB: db}, &Index{DB: db}
	now := time.Now()
	a.Add(ctx, "s", &Entry{Vec: Normalize([]float32{3, 4}), Body: []byte(`{"x":1}`), Provider: "p", CreatedAt: now, ExpiresAt: now.Add(time.Hour)})
	if err := b.Sync(ctx, now); err != nil {
		t.Fatal(err)
	}
	e, sim := b.Search("s", Normalize([]float32{3, 4}), 0.99, now)
	if e == nil || string(e.Body) != `{"x":1}` || e.Provider != "p" || sim < 0.999 {
		t.Fatalf("got %+v %v", e, sim)
	}
	if err := b.Sync(ctx, now); err != nil || b.Len() != 1 {
		t.Fatalf("a second sync duplicated entries: %d %v", b.Len(), err)
	}
}
