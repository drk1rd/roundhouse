// Package storetest gives tests a fresh, migrated Postgres database.
package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/drk1rd/roundhouse/internal/store"
)

// URL returns a connection string scoped to a new, empty schema that is
// dropped when the test ends, or skips the test when
// ROUNDHOUSE_TEST_DATABASE_URL is unset. Tests can run in parallel.
func URL(t testing.TB) string {
	t.Helper()
	base := os.Getenv("ROUNDHOUSE_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("ROUNDHOUSE_TEST_DATABASE_URL not set")
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	schema := "rh_test_" + hex.EncodeToString(b[:])
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), base)
		if err == nil {
			_, _ = c.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
			_ = c.Close(context.Background())
		}
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

// DB returns a migrated database in its own schema (see URL).
func DB(t testing.TB) *pgxpool.Pool {
	t.Helper()
	u := URL(t)
	ctx := context.Background()
	db, err := store.Open(ctx, u, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := store.Migrate(ctx, db, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	return db
}
