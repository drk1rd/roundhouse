// Package forecast projects each application's, team's and customer's spend
// to the end of the month, says when a budget will run out at the current
// pace, and watches for sudden spend spikes.
package forecast

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/drk1rd/roundhouse/internal/alerts"
	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/orgs"
)

// Entry is one application's, team's or customer's month.
type Entry struct {
	Kind        string     `json:"kind"` // application | team | customer
	Name        string     `json:"name"`
	TodayUSD    float64    `json:"today_usd"`
	MonthUSD    float64    `json:"month_to_date_usd"`
	DailyRate   float64    `json:"daily_rate_usd"` // average of the last 7 days (fewer if newer)
	Projected   float64    `json:"projected_month_usd"`
	BudgetUSD   float64    `json:"monthly_budget_usd,omitempty"`
	RunsOutOn   *time.Time `json:"runs_out_on,omitempty"` // this month, at the current pace
	OverBudget  bool       `json:"over_budget"`           // projected above the budget
	ShareOfBudg float64    `json:"projected_share,omitempty"`
}

type spendRow struct {
	name                string
	today, month, last7 float64
	firstHour           time.Time
}

const windowDays = 7

func monthBounds(now time.Time) (start, end time.Time) {
	u := now.UTC()
	start = time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)
	return start, start.AddDate(0, 1, 0)
}

// Compute builds the forecast. limits gives each key's effective limits.
func Compute(ctx context.Context, db *pgxpool.Pool, now time.Time, keys []*auth.Key, limits func(*auth.Key) auth.Limits, groups []*orgs.Group) ([]Entry, error) {
	monthStart, monthEnd := monthBounds(now)
	dayStart := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	weekStart := now.Add(-windowDays * 24 * time.Hour)
	since := monthStart
	if weekStart.Before(since) {
		since = weekStart
	}
	rows, err := db.Query(ctx, `SELECT virtual_key,
			coalesce(sum(cost_usd) FILTER (WHERE hour >= $1), 0)::float8,
			coalesce(sum(cost_usd) FILTER (WHERE hour >= $2), 0)::float8,
			coalesce(sum(cost_usd) FILTER (WHERE hour >= $3), 0)::float8,
			min(hour)
		FROM usage_hourly WHERE hour >= $4 GROUP BY virtual_key`, dayStart, monthStart, weekStart, since)
	if err != nil {
		return nil, err
	}
	byKey, err := collect(rows)
	if err != nil {
		return nil, err
	}
	daysLeft := monthEnd.Sub(now).Hours() / 24
	mk := func(kind, name string, s spendRow, budget float64) Entry {
		days := now.Sub(s.firstHour).Hours() / 24
		if s.firstHour.IsZero() || days > windowDays {
			days = windowDays
		}
		days = math.Max(days, 1)
		e := Entry{Kind: kind, Name: name, TodayUSD: round(s.today), MonthUSD: round(s.month), DailyRate: round(s.last7 / days), BudgetUSD: budget}
		e.Projected = round(s.month + e.DailyRate*daysLeft)
		if budget > 0 {
			e.ShareOfBudg = math.Round(e.Projected/budget*1000) / 1000
			e.OverBudget = e.Projected > budget
			if e.DailyRate > 0 && s.month < budget {
				at := now.Add(time.Duration((budget - s.month) / e.DailyRate * 24 * float64(time.Hour)))
				if at.Before(monthEnd) {
					d := at.UTC().Truncate(24 * time.Hour)
					e.RunsOutOn = &d
				}
			} else if s.month >= budget {
				d := now.UTC().Truncate(24 * time.Hour)
				e.RunsOutOn = &d
			}
		}
		return e
	}
	var out []Entry
	group := map[string]*spendRow{}
	members := map[string]string{} // key -> group
	for _, k := range keys {
		members[k.Name] = k.Group
	}
	parents := map[string]string{}
	for _, g := range groups {
		parents[g.Name] = g.Parent
		group[g.Name] = &spendRow{}
	}
	addTo := func(g string, s spendRow) {
		r := group[g]
		if r == nil {
			return
		}
		r.today += s.today
		r.month += s.month
		r.last7 += s.last7
		if r.firstHour.IsZero() || (!s.firstHour.IsZero() && s.firstHour.Before(r.firstHour)) {
			r.firstHour = s.firstHour
		}
	}
	for _, k := range keys {
		s := byKey[k.Name]
		l := limits(k)
		out = append(out, mk("application", k.Name, s, l.MonthlyBudgetUSD))
		if g := members[k.Name]; g != "" {
			addTo(g, s)
			if p := parents[g]; p != "" {
				addTo(p, s)
			}
		}
	}
	for _, g := range groups {
		out = append(out, mk(g.Kind, g.Name, *group[g.Name], g.Limits.MonthlyBudgetUSD))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].OverBudget != out[j].OverBudget {
			return out[i].OverBudget
		}
		return out[i].Projected > out[j].Projected
	})
	return out, nil
}

func collect(rows pgx.Rows) (map[string]spendRow, error) {
	defer rows.Close()
	out := map[string]spendRow{}
	for rows.Next() {
		var s spendRow
		var first *time.Time
		if err := rows.Scan(&s.name, &s.today, &s.month, &s.last7, &first); err != nil {
			return nil, err
		}
		if first != nil {
			s.firstHour = *first
		}
		out[s.name] = s
	}
	return out, rows.Err()
}

func round(v float64) float64 { return math.Round(v*10000) / 10000 }

// Watcher alerts on spend spikes and on budgets forecast to be exceeded.
type Watcher struct {
	DB       *pgxpool.Pool
	Notifier *alerts.Notifier
	Log      *slog.Logger
	// SpikeFactor: alert when an application's last hour cost this many
	// times its usual hour (the average of the previous 7 days). 0: off.
	SpikeFactor float64
	// SpikeMinUSD: ignore spikes smaller than this.
	SpikeMinUSD float64
	Forecast    bool // alert when a monthly budget is forecast to be exceeded
	Keys        func() []*auth.Key
	Limits      func(*auth.Key) auth.Limits
	Groups      func() []*orgs.Group
}

// Run checks every interval until ctx ends.
func (w *Watcher) Run(ctx context.Context, every time.Duration) {
	if w.DB == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
		if w.SpikeFactor > 0 {
			if err := w.spikes(ctx, time.Now()); err != nil && ctx.Err() == nil {
				w.Log.Warn("spend spike check failed", "err", err)
			}
		}
		if w.Forecast {
			if err := w.forecast(ctx, time.Now()); err != nil && ctx.Err() == nil {
				w.Log.Warn("budget forecast check failed", "err", err)
			}
		}
	}
}

// Spike is an application spending far above its usual rate.
type Spike struct {
	Key       string
	LastHour  float64
	UsualHour float64
}

// Spikes finds applications whose last full hour cost far more than usual.
func (w *Watcher) Spikes(ctx context.Context, now time.Time) ([]Spike, error) {
	hour := now.UTC().Truncate(time.Hour)
	rows, err := w.DB.Query(ctx, `SELECT virtual_key,
			coalesce(sum(cost_usd) FILTER (WHERE hour >= $1), 0)::float8,
			coalesce(sum(cost_usd) FILTER (WHERE hour < $1), 0)::float8 / (7 * 24)
		FROM usage_hourly WHERE hour >= $2 GROUP BY virtual_key`, hour.Add(-time.Hour), hour.Add(-8*24*time.Hour))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Spike
	for rows.Next() {
		var s Spike
		if err := rows.Scan(&s.Key, &s.LastHour, &s.UsualHour); err != nil {
			return nil, err
		}
		if s.LastHour >= w.SpikeMinUSD && s.LastHour >= w.SpikeFactor*s.UsualHour && s.LastHour > 0 {
			out = append(out, s)
		}
	}
	return out, rows.Err()
}

func (w *Watcher) spikes(ctx context.Context, now time.Time) error {
	list, err := w.Spikes(ctx, now)
	if err != nil {
		return err
	}
	for _, s := range list {
		usual := "no spend before"
		times := ""
		if s.UsualHour > 0 {
			usual = fmt.Sprintf("$%.2f in a usual hour", s.UsualHour)
			times = fmt.Sprintf(" (%.0fx)", s.LastHour/s.UsualHour)
		}
		w.Notifier.Notify(alerts.Event{
			Kind: alerts.SpendSpike, Severity: alerts.Warning, Subject: s.Key + "@" + now.UTC().Format("2006-01-02T15"),
			Title:  "Spend spike: " + s.Key,
			Text:   fmt.Sprintf("%s spent $%.2f in the last hour%s, against %s.", s.Key, s.LastHour, times, usual),
			Fields: map[string]string{"application": s.Key, "last_hour_usd": fmt.Sprintf("%.4f", s.LastHour), "usual_hour_usd": fmt.Sprintf("%.4f", s.UsualHour)},
		})
	}
	return nil
}

func (w *Watcher) forecast(ctx context.Context, now time.Time) error {
	list, err := Compute(ctx, w.DB, now, w.Keys(), w.Limits, w.Groups())
	if err != nil {
		return err
	}
	for _, e := range list {
		if !e.OverBudget {
			continue
		}
		when := ""
		if e.RunsOutOn != nil {
			when = " It runs out around " + e.RunsOutOn.Format("2 January") + "."
		}
		w.Notifier.Notify(alerts.Event{
			Kind: alerts.BudgetForecast, Severity: alerts.Warning, Subject: e.Kind + ":" + e.Name + "@" + now.UTC().Format("2006-01-02"),
			Title: fmt.Sprintf("%s %s is on track to exceed its monthly budget", e.Kind, e.Name),
			Text: fmt.Sprintf("At $%.2f a day, %s %s will spend about $%.2f this month against a budget of $%.2f.%s",
				e.DailyRate, e.Kind, e.Name, e.Projected, e.BudgetUSD, when),
			Fields: map[string]string{"projected_usd": fmt.Sprintf("%.2f", e.Projected), "budget_usd": fmt.Sprintf("%.2f", e.BudgetUSD)},
		})
	}
	return nil
}
