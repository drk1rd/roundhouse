package admin

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/reqctx"
)

// Feedback stores scores applications give their own requests, and
// summarises them by model, upstream model, prompt version or shadow
// model, next to cost and latency, to compare alternatives by outcome.
type Feedback struct {
	DB *pgxpool.Pool
}

// RegisterClient adds POST /v1/feedback behind application auth.
func (f *Feedback) RegisterClient(mux *http.ServeMux, auth func(http.Handler) http.Handler) {
	mux.Handle("POST /v1/feedback", auth(http.HandlerFunc(f.submit)))
}

// Register adds GET /admin/api/feedback behind admin auth.
func (f *Feedback) Register(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	mux.Handle("GET /admin/api/feedback", wrap(http.HandlerFunc(f.summary)))
}

func (f *Feedback) submit(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RequestID string  `json:"request_id"`
		Score     float64 `json:"score"`
		Comment   string  `json:"comment"`
	}
	b, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err := json.Unmarshal(b, &in); err != nil || len(in.RequestID) != 36 {
		apierr.Write(w, apierr.BadRequest(`Send {"request_id": "<the X-Request-Id of the request>", "score": 1, "comment": "..."}.`))
		return
	}
	if in.Score < -1000 || in.Score > 1000 || len(in.Comment) > 4000 {
		apierr.Write(w, apierr.BadRequest("score must be between -1000 and 1000, comment at most 4000 characters."))
		return
	}
	key := reqctx.From(r.Context()).Key.Name
	_, err := f.DB.Exec(r.Context(), `INSERT INTO request_feedback (request_id, virtual_key, score, comment) VALUES ($1, $2, $3, $4)
		ON CONFLICT (request_id) DO UPDATE SET score = excluded.score, comment = excluded.comment, created_at = now()
		WHERE request_feedback.virtual_key = excluded.virtual_key`, in.RequestID, key, in.Score, in.Comment)
	if err != nil {
		apierr.Write(w, apierr.BadRequest("Could not store the feedback (is request_id a request id?)."))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

var feedbackGroups = map[string]string{
	"model":          "r.requested_model",
	"upstream_model": "r.provider || '/' || r.upstream_model",
	"prompt_version": "coalesce(r.tags->>'prompt', '') || ' v' || coalesce(r.tags->>'prompt_version', '')",
	"application":    "r.virtual_key",
}

// summary groups scored requests (only an application's own requests
// count) with their average score, cost and latency.
func (f *Feedback) summary(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	expr, ok := feedbackGroups[q.Get("group_by")]
	if !ok {
		expr = feedbackGroups["model"]
	}
	from := time.Now().Add(-30 * 24 * time.Hour)
	if t, err := time.Parse(time.RFC3339, q.Get("from")); err == nil {
		from = t
	}
	sql := `SELECT ` + expr + ` AS grp, count(*), avg(f.score)::float8, min(f.score)::float8, max(f.score)::float8,
			coalesce(avg(r.cost_usd), 0)::float8, avg(r.latency_ms)::float8
		FROM request_feedback f JOIN requests r ON r.id = f.request_id AND r.virtual_key = f.virtual_key
		WHERE r.created_at >= $1 AND f.created_at >= $1`
	args := []any{from}
	if p := q.Get("prompt"); p != "" {
		args = append(args, p)
		sql += ` AND r.tags->>'prompt' = $2`
	}
	sql += ` GROUP BY grp ORDER BY count(*) DESC LIMIT 200`
	rows, err := f.DB.Query(r.Context(), sql, args...)
	if err != nil {
		apierr.Write(w, apierr.New(http.StatusServiceUnavailable, apierr.TypeServer, "database_error", "The database could not be reached."))
		return
	}
	type row struct {
		Group      string  `json:"group"`
		Count      int64   `json:"count"`
		AvgScore   float64 `json:"avg_score"`
		MinScore   float64 `json:"min_score"`
		MaxScore   float64 `json:"max_score"`
		AvgCost    float64 `json:"avg_cost_usd"`
		AvgLatency float64 `json:"avg_latency_ms"`
	}
	list, err := pgx.CollectRows(rows, func(cr pgx.CollectableRow) (row, error) {
		var x row
		err := cr.Scan(&x.Group, &x.Count, &x.AvgScore, &x.MinScore, &x.MaxScore, &x.AvgCost, &x.AvgLatency)
		x.Group = strings.TrimSpace(x.Group)
		return x, err
	})
	if err != nil {
		apierr.Write(w, apierr.New(http.StatusServiceUnavailable, apierr.TypeServer, "database_error", "The database could not be reached."))
		return
	}
	if list == nil {
		list = []row{}
	}
	writeJSON(w, map[string]any{"data": list})
}
