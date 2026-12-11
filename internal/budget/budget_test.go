package budget

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/store/storetest"
	"github.com/drk1rd/roundhouse/internal/usage"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func cost(key string, usd float64) *usage.Record {
	return &usage.Record{VirtualKey: key, CostUSD: usd, CostSource: "provider"}
}

func TestHardAndSoftBudgets(t *testing.T) {
	now := time.Date(2026, 12, 11, 23, 0, 0, 0, time.UTC)
	tr := New(nil, discard)
	tr.now = func() time.Time { return now }
	hard := &auth.Key{Name: "h", Limits: auth.Limits{DailyBudgetUSD: 1, BudgetMode: auth.BudgetHard}}
	soft := &auth.Key{Name: "s", Limits: auth.Limits{MonthlyBudgetUSD: 1, BudgetMode: auth.BudgetSoft}}

	tr.Record(cost("h", 0.6))
	if v := tr.Check(hard); !v.OK {
		t.Fatal("under budget refused")
	}
	tr.Record(cost("h", 0.4))
	v := tr.Check(hard)
	if v.OK || v.RetryAfter != time.Hour {
		t.Fatalf("hard budget not enforced: %+v", v)
	}
	tr.Record(cost("s", 2))
	if v := tr.Check(soft); !v.OK || v.Warning == "" {
		t.Fatalf("soft budget should warn: %+v", v)
	}
	// A new UTC day resets the daily counter but not the monthly one.
	now = now.Add(2 * time.Hour)
	if v := tr.Check(hard); !v.OK {
		t.Fatal("daily budget did not reset")
	}
	if d, m := tr.Spent("h"); d != 0 || m != 1 {
		t.Fatalf("spent = %v/%v", d, m)
	}
	if !tr.Check(&auth.Key{Name: "none"}).OK {
		t.Fatal("no budget means no limit")
	}
}

func TestReconcileFromRollups(t *testing.T) {
	db := storetest.DB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	hour := now.Truncate(time.Hour)
	_, err := db.Exec(ctx, `INSERT INTO usage_hourly (hour, virtual_key, requested_model, provider, upstream_model, requests, cost_usd)
		VALUES ($1, 'svc', 'm', 'p', 'u', 1, 3.5)`, hour)
	if err != nil {
		t.Fatal(err)
	}
	tr := New(db, discard)
	tr.Record(cost("svc", 1)) // memory alone is lower than the DB
	if err := tr.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if d, m := tr.Spent("svc"); d != 3.5 || m != 3.5 {
		t.Fatalf("spent = %v/%v, want 3.5/3.5", d, m)
	}
}

func TestUSDFormat(t *testing.T) {
	for v, want := range map[float64]string{12.5: "12.50", 0.01: "0.01", 0.00004: "0.00004", 7.000000000000001e-05: "0.00007", 0: "0"} {
		if got := usd(v); got != want {
			t.Errorf("usd(%v) = %q, want %q", v, got, want)
		}
	}
}
