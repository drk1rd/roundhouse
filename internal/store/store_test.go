package store_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/drk1rd/roundhouse/internal/store"
	"github.com/drk1rd/roundhouse/internal/store/storetest"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestMigrateIsIdempotent(t *testing.T) {
	db := storetest.DB(t)
	if err := store.Migrate(context.Background(), db, discard); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = db.QueryRow(context.Background(), "SELECT count(*) FROM schema_migrations").Scan(&n)
	if n < 1 {
		t.Fatal("no migrations recorded")
	}
}

func TestPartitionsMoveDefaultRowsAndExpire(t *testing.T) {
	db := storetest.DB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	ins := func(at time.Time) {
		_, err := db.Exec(ctx, `INSERT INTO requests (id, created_at, virtual_key, requested_model, status)
			VALUES (gen_random_uuid(), $1, 'k', 'm', 'ok')`, at)
		if err != nil {
			t.Fatal(err)
		}
	}
	// A row arrives before its partition exists: it goes to the default.
	ins(now)
	if err := store.Maintain(ctx, db, now, 0, discard); err != nil {
		t.Fatal(err)
	}
	var where string
	_ = db.QueryRow(ctx, "SELECT tableoid::regclass::text FROM requests").Scan(&where)
	if where != "requests_y2026m12" {
		t.Fatalf("row is in %s, want the December partition", where)
	}
	for _, p := range []string{"requests_y2027m01", "requests_y2027m02"} {
		var ok bool
		_ = db.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", p).Scan(&ok)
		if !ok {
			t.Errorf("%s not created ahead of time", p)
		}
	}
	// Retention: four months later, December is dropped with 60 days kept.
	later := now.AddDate(0, 4, 0)
	if err := store.Maintain(ctx, db, later, 60*24*time.Hour, discard); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = db.QueryRow(ctx, "SELECT count(*) FROM requests").Scan(&n)
	if n != 0 {
		t.Fatalf("old rows kept: %d", n)
	}
}
