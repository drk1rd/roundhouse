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

	"github.com/jackc/pgx/v5"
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
	// Groups, if set, names the teams and customers whose budgets a key's
	// spend also counts against.
	Groups func(key string) []string
}

// GroupKey is the counter name for a team or customer.
func GroupKey(name string) string { return "group\x00" + name }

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
	names := []string{r.VirtualKey}
	if t.Groups != nil {
		for _, g := range t.Groups(r.VirtualKey) {
			names = append(names, GroupKey(g))
		}
	}
	t.mu.Lock()
	for _, n := range names {
		s := t.current(n)
		s.dayUSD += r.CostUSD
		s.monthUSD += r.CostUSD
	}
	t.mu.Unlock()
	if t.Shared != nil {
		for _, n := range names {
			t.Shared.Add(n, r.CostUSD)
		}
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
	return t.CheckLimits(k.Name, k.Limits, "This API key's")
}

// CheckGroup decides whether a team or customer may make another request.
func (t *Tracker) CheckGroup(kind, name string, l auth.Limits) Verdict {
	return t.CheckLimits(GroupKey(name), l, "The "+kind+" "+name+"'s")
}

// CheckLimits decides whether the counter name is within the budgets in l.
// whose starts the message ("This API key's").
func (t *Tracker) CheckLimits(name string, l auth.Limits, whose string) Verdict {
	if l.DailyBudgetUSD <= 0 && l.MonthlyBudgetUSD <= 0 {
		return Verdict{OK: true}
	}
	day, month := t.Spent(name)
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
	return Verdict{Message: whose + " " + over + ". It resets at the start of the next UTC period.", RetryAfter: reset}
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
	if err := t.merge(rows, func(k string) string { return k }); err != nil {
		return err
	}
	rows.Close()
	return t.reconcileGroups(ctx, day, month)
}

// reconcileGroups totals spend per team and customer from their current
// applications (and, for a customer, its teams' applications).
func (t *Tracker) reconcileGroups(ctx context.Context, day, month time.Time) error {
	rows, err := t.db.Query(ctx, `WITH spend AS (
			SELECT vk.group_name AS g,
				coalesce(sum(u.cost_usd) FILTER (WHERE u.hour >= $1), 0)::float8 AS d,
				coalesce(sum(u.cost_usd), 0)::float8 AS m
			FROM usage_hourly u JOIN virtual_keys vk ON vk.name = u.virtual_key AND vk.revoked_at IS NULL
			WHERE u.hour >= $2 AND vk.group_name IS NOT NULL GROUP BY vk.group_name)
		SELECT g, sum(d), sum(m) FROM (
			SELECT g, d, m FROM spend
			UNION ALL
			SELECT gr.parent, s.d, s.m FROM spend s JOIN groups gr ON gr.name = s.g WHERE gr.parent IS NOT NULL
		) x GROUP BY g`, day, month)
	if err != nil {
		return err
	}
	defer rows.Close()
	return t.merge(rows, GroupKey)
}

// merge raises counters to the (name, day, month) rows read from the
// database: memory has records still queued, the database other nodes'.
func (t *Tracker) merge(rows pgx.Rows, name func(string) string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	for rows.Next() {
		var n string
		var d, m float64
		if err := rows.Scan(&n, &d, &m); err != nil {
			return err
		}
		s := t.current(name(n))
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
