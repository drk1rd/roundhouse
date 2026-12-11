// Package store owns the Postgres connection, schema migrations and
// partition maintenance.
package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/drk1rd/roundhouse/migrations"
)

// Connect builds a pool without contacting the server, so the gateway can
// start while the database is down.
func Connect(ctx context.Context, url string, maxConns int32) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		// pgx's error can echo the URL, password included.
		return nil, errors.New("store: invalid database url")
	}
	if maxConns > 0 {
		cfg.MaxConns = maxConns
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = "roundhouse"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("store: invalid database config")
	}
	return pool, nil
}

// Open connects and checks the connection.
func Open(ctx context.Context, url string, maxConns int32) (*pgxpool.Pool, error) {
	pool, err := Connect(ctx, url, maxConns)
	if err != nil {
		return nil, err
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: ping: %w", err)
	}
	return pool, nil
}

// migrationLock is an arbitrary advisory-lock id, so two gateways starting
// together don't both migrate.
const migrationLock = 7_247_701

// Migrate applies every embedded migration that hasn't run yet, each in its
// own transaction.
func Migrate(ctx context.Context, db *pgxpool.Pool, log *slog.Logger) error {
	conn, err := db.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrationLock); err != nil {
		return err
	}
	defer func() { _, _ = conn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", migrationLock) }()

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	applied := map[string]bool{}
	rows, err := conn.Query(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return err
	}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return err
		}
		applied[v] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}

	names, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, name := range names {
		version := strings.TrimSuffix(name, ".sql")
		if applied[version] {
			continue
		}
		sql, err := migrations.FS.ReadFile(name)
		if err != nil {
			return err
		}
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version) VALUES ($1)", version)
			return err
		})
		if err != nil {
			return fmt.Errorf("store: migration %s: %w", name, err)
		}
		log.Info("applied migration", "version", version)
	}
	return nil
}

// Maintain creates monthly partitions for this month and the next two,
// moving any rows that landed in the default partition, and drops raw
// request partitions older than retention (0 keeps everything). Rollups are
// never dropped.
func Maintain(ctx context.Context, db *pgxpool.Pool, now time.Time, retention time.Duration, log *slog.Logger) error {
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	for i := range 3 {
		lo := month.AddDate(0, i, 0)
		if err := ensurePartition(ctx, db, lo, log); err != nil {
			return err
		}
	}
	if retention <= 0 {
		return nil
	}
	cutoff := now.Add(-retention)
	parts, err := partitions(ctx, db)
	if err != nil {
		return err
	}
	for _, p := range parts {
		if hi := p.month.AddDate(0, 1, 0); !hi.After(cutoff) {
			if _, err := db.Exec(ctx, "DROP TABLE IF EXISTS "+pgx.Identifier{p.name}.Sanitize()); err != nil {
				return fmt.Errorf("store: drop %s: %w", p.name, err)
			}
			log.Info("dropped old request partition", "partition", p.name)
		}
	}
	_, err = db.Exec(ctx, "DELETE FROM requests_default WHERE created_at < $1", cutoff)
	return err
}

// PrunePayloads deletes stored request and response bodies older than
// retention (0 keeps them).
func PrunePayloads(ctx context.Context, db *pgxpool.Pool, now time.Time, retention time.Duration) (int64, error) {
	if retention <= 0 {
		return 0, nil
	}
	tag, err := db.Exec(ctx, "DELETE FROM request_payloads WHERE created_at < $1", now.Add(-retention))
	return tag.RowsAffected(), err
}

func partitionName(month time.Time) string {
	return fmt.Sprintf("requests_y%04dm%02d", month.Year(), int(month.Month()))
}

func ensurePartition(ctx context.Context, db *pgxpool.Pool, lo time.Time, log *slog.Logger) error {
	name := partitionName(lo)
	var exists bool
	if err := db.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", name).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	hi := lo.AddDate(0, 1, 0)
	ident := pgx.Identifier{name}.Sanitize()
	// Build the partition separately, move any rows that fell into the
	// default partition, then attach. Plain CREATE ... PARTITION OF would
	// fail if the default partition already held rows for this month.
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		stmts := []string{
			"CREATE TABLE " + ident + " (LIKE requests INCLUDING DEFAULTS INCLUDING CONSTRAINTS)",
			"INSERT INTO " + ident + " SELECT * FROM requests_default WHERE created_at >= $1 AND created_at < $2",
			"DELETE FROM requests_default WHERE created_at >= $1 AND created_at < $2",
		}
		for i, s := range stmts {
			var err error
			if i == 0 {
				_, err = tx.Exec(ctx, s)
			} else {
				_, err = tx.Exec(ctx, s, lo, hi)
			}
			if err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, fmt.Sprintf("ALTER TABLE requests ATTACH PARTITION %s FOR VALUES FROM ('%s') TO ('%s')",
			ident, lo.Format(time.RFC3339), hi.Format(time.RFC3339)))
		return err
	})
	if err != nil {
		return fmt.Errorf("store: create partition %s: %w", name, err)
	}
	log.Info("created request partition", "partition", name)
	return nil
}

type partition struct {
	name  string
	month time.Time
}

func partitions(ctx context.Context, db *pgxpool.Pool) ([]partition, error) {
	rows, err := db.Query(ctx, `SELECT c.relname FROM pg_inherits i
		JOIN pg_class c ON c.oid = i.inhrelid
		JOIN pg_class p ON p.oid = i.inhparent
		WHERE p.relname = 'requests'`)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var out []partition
	for _, n := range names {
		var y, m int
		if _, err := fmt.Sscanf(n, "requests_y%04dm%02d", &y, &m); err != nil {
			continue // the default partition, or something else
		}
		out = append(out, partition{name: n, month: time.Date(y, time.Month(m), 1, 0, 0, 0, 0, time.UTC)})
	}
	return out, nil
}
