// Package budget tracks each key's spend for the current UTC day and month
// and decides whether a request is within its budget.
//
// Spend is counted in memory as requests finish, so checking a budget never
// waits on the database. With a database, the counters are seeded from the
// hourly rollups at startup and reconciled periodically, taking the larger
// of the two (so spend recorded by other nodes is picked up).
package budget

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/usage"
)

type spend struct {
	day, month       time.Time // start of the period the amounts belong to
	dayUSD, monthUSD float64
}

// Tracker is safe for concurrent use. It is a usage.Sink.
type Tracker struct {
	mu  sync.Mutex
	m   map[string]*spend
	now func() time.Time
	db  *pgxpool.Pool
	log *slog.Logger
	// Shared, if set, syncs spend across nodes (Redis).
	Shared Shared
}

// Shared is spend kept in common by several nodes.
type Shared interface {
	Add(key string, usd float64)
	Sync(ctx context.Context, keys []string) (map[string][2]float64, error)
}

// New returns a tracker. db may be nil (memory only: resets on restart).
func New(db *pgxpool.Pool, log *slog.Logger) *Tracker {
	return &Tracker{m: map[string]*spend{}, now: time.Now, db: db, log: log}
}

func periods(now time.Time) (day, month time.Time) {
	u := now.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC),
		time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// current returns the key's counters, reset if a period has rolled over.
// Call with mu held.
func (t *Tracker) current(key string) *spend {
	day, month := periods(t.now())
	s := t.m[key]
	if s == nil {
		s = &spend{day: day, month: month}
		t.m[key] = s
	}
	if !s.day.Equal(day) {
		s.day, s.dayUSD = day, 0
	}
	if !s.month.Equal(month) {
		s.month, s.monthUSD = month, 0
	}
	return s
}

// Record adds a finished request's cost.
func (t *Tracker) Record(r *usage.Record) {
	if r.CostUSD <= 0 || r.CostSource == "" {
		return
	}
	t.mu.Lock()
	s := t.current(r.VirtualKey)
	s.dayUSD += r.CostUSD
	s.monthUSD += r.CostUSD
	t.mu.Unlock()
	if t.Shared != nil {
		t.Shared.Add(r.VirtualKey, r.CostUSD)
	}
}

// RunShared pushes this node's spend and pulls everyone's every interval,
// until ctx ends. Each counter becomes the larger of local and shared.
func (t *Tracker) RunShared(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		t.mu.Lock()
		names := make([]string, 0, len(t.m))
		for k := range t.m {
			names = append(names, k)
		}
		t.mu.Unlock()
		totals, err := t.Shared.Sync(ctx, names)
		if err != nil {
			continue
		}
		t.mu.Lock()
		for k, v := range totals {
			s := t.current(k)
			s.dayUSD = math.Max(s.dayUSD, v[0])
			s.monthUSD = math.Max(s.monthUSD, v[1])
		}
		t.mu.Unlock()
	}
}

// Spent returns the key's spend today and this month (UTC).
func (t *Tracker) Spent(key string) (day, month float64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.current(key)
	return s.dayUSD, s.monthUSD
}

// Verdict is the result of Check.
type Verdict struct {
	OK         bool          // false: refuse (hard budget spent)
	Warning    string        // set when a soft budget is spent
	Message    string        // why it was refused
	RetryAfter time.Duration // until the period resets
}

// Check decides whether k may make another request.
func (t *Tracker) Check(k *auth.Key) Verdict {
	l := k.Limits
	if l.DailyBudgetUSD <= 0 && l.MonthlyBudgetUSD <= 0 {
		return Verdict{OK: true}
	}
	day, month := t.Spent(k.Name)
	now := t.now()
	dayStart, monthStart := periods(now)
	var over string
	var reset time.Duration
	switch {
	case l.MonthlyBudgetUSD > 0 && month >= l.MonthlyBudgetUSD:
		over = fmt.Sprintf("monthly budget of $%s is spent ($%s used)", usd(l.MonthlyBudgetUSD), usd(month))
		reset = monthStart.AddDate(0, 1, 0).Sub(now)
	case l.DailyBudgetUSD > 0 && day >= l.DailyBudgetUSD:
		over = fmt.Sprintf("daily budget of $%s is spent ($%s used)", usd(l.DailyBudgetUSD), usd(day))
		reset = dayStart.AddDate(0, 0, 1).Sub(now)
	default:
		return Verdict{OK: true}
	}
	if l.BudgetMode == auth.BudgetSoft {
		return Verdict{OK: true, Warning: over}
	}
	return Verdict{Message: "This API key's " + over + ". It resets at the start of the next UTC period.", RetryAfter: reset}
}

// usd formats dollars: cents normally, more digits for tiny amounts.
func usd(v float64) string {
	if v >= 0.01 {
		return fmt.Sprintf("%.2f", v)
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.6f", v), "0"), ".")
}

// Reconcile loads this period's spend from the rollups. Each counter becomes
// the larger of memory and the database: memory includes records still in
// the write queue; the database includes other nodes.
func (t *Tracker) Reconcile(ctx context.Context) error {
	if t.db == nil {
		return nil
	}
	day, month := periods(t.now())
	rows, err := t.db.Query(ctx, `SELECT virtual_key,
		coalesce(sum(cost_usd) FILTER (WHERE hour >= $1), 0)::float8,
		coalesce(sum(cost_usd), 0)::float8
		FROM usage_hourly WHERE hour >= $2 GROUP BY virtual_key`, day, month)
	if err != nil {
		return err
	}
	defer rows.Close()
	t.mu.Lock()
	defer t.mu.Unlock()
	for rows.Next() {
		var key string
		var d, m float64
		if err := rows.Scan(&key, &d, &m); err != nil {
			return err
		}
		s := t.current(key)
		s.dayUSD = math.Max(s.dayUSD, d)
		s.monthUSD = math.Max(s.monthUSD, m)
	}
	return rows.Err()
}

// Run reconciles now and every interval until ctx ends.
func (t *Tracker) Run(ctx context.Context, every time.Duration) {
	if t.db == nil {
		return
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if err := t.Reconcile(ctx); err != nil && ctx.Err() == nil {
			t.log.Warn("budget reconcile failed; using in-memory spend", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
