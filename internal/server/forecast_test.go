package server

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/forecast"
)

func seedHour(t *testing.T, e *env, hour time.Time, key string, usd float64) {
	t.Helper()
	_, err := e.db.Exec(context.Background(), `INSERT INTO usage_hourly (hour, virtual_key, requested_model, provider, upstream_model,
		requests, errors, fallbacks, stream_requests, prompt_tokens, completion_tokens, cost_usd, latency_ms_sum, ttft_ms_sum, cache_hits)
		VALUES ($1, $2, 'smart', 'primary', 'model-a', 10, 0, 0, 0, 100, 100, $3, 1000, 0, 0)
		ON CONFLICT DO NOTHING`, hour.UTC().Truncate(time.Hour), key, usd)
	if err != nil {
		t.Fatal(err)
	}
}

func TestForecastAndSpikes(t *testing.T) {
	e := setupFull(t, defaultModels, "", true)
	if code, b := e.admin(t, http.MethodPost, "/admin/api/keys", `{"name":"steady","monthly_budget_usd":10000}`); code != 201 {
		t.Fatalf("%d %s", code, b)
	}
	if code, b := e.admin(t, http.MethodPost, "/admin/api/keys", `{"name":"hungry","monthly_budget_usd":1}`); code != 201 {
		t.Fatalf("%d %s", code, b)
	}
	now := time.Now().UTC()
	// Seven days of $24 a day for steady ($1 an hour, every 6 hours x4 = $24).
	for d := 1; d <= 7; d++ {
		for h := 0; h < 24; h += 6 {
			seedHour(t, e, now.Add(-time.Duration(d)*24*time.Hour).Add(time.Duration(h)*time.Hour), "steady", 6)
		}
	}
	// hungry: $0.50 yesterday-ish and a $5 spike in the last hour.
	seedHour(t, e, now.Add(-30*time.Hour), "hungry", 0.5)
	seedHour(t, e, now.Add(-time.Hour), "hungry", 5)

	_, body := e.admin(t, http.MethodGet, "/admin/api/forecast", "")
	steady := gjson.Get(body, `data.#(name=="steady")`)
	if r := steady.Get("daily_rate_usd").Float(); r < 23 || r > 25 {
		t.Fatalf("steady rate %v: %s", r, steady)
	}
	if steady.Get("over_budget").Bool() || steady.Get("projected_month_usd").Float() < steady.Get("month_to_date_usd").Float() {
		t.Fatalf("steady: %s", steady)
	}
	hungry := gjson.Get(body, `data.#(name=="hungry")`)
	if !hungry.Get("over_budget").Bool() || !hungry.Get("runs_out_on").Exists() {
		t.Fatalf("hungry should be over budget with a run-out date: %s", hungry)
	}
	if first := gjson.Get(body, "data.0.name").Str; first != "hungry" {
		t.Fatalf("over-budget entries come first: %s", body)
	}

	w := &forecast.Watcher{DB: e.db, SpikeFactor: 3, SpikeMinUSD: 1}
	spikes, err := w.Spikes(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(spikes) != 1 || spikes[0].Key != "hungry" {
		t.Fatalf("spikes = %+v", spikes)
	}
}
