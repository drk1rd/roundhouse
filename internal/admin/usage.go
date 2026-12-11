// Package admin serves the read-only admin API over usage history.
//
//	GET /admin/api/usage           totals grouped by key, model, provider, hour or day
//	GET /admin/api/usage/tags      totals for one tag (e.g. team) by value
//	GET /admin/api/requests        the request log, newest first, filterable
//	GET /admin/api/requests/{id}   one request with its full attempt chain
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/drk1rd/roundhouse/internal/apierr"
)

// Handler serves the usage endpoints.
type Handler struct {
	DB              *pgxpool.Pool
	Log             *slog.Logger
	PayloadsEnabled bool // payload logging is on (bodies may be stored)
}

// Register adds the routes. Every route must already be behind admin auth.
func (h *Handler) Register(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	mux.Handle("GET /admin/api/usage", wrap(http.HandlerFunc(h.usage)))
	mux.Handle("GET /admin/api/usage/tags", wrap(http.HandlerFunc(h.usageTags)))
	mux.Handle("GET /admin/api/requests", wrap(http.HandlerFunc(h.requests)))
	mux.Handle("GET /admin/api/requests/{id}", wrap(http.HandlerFunc(h.request)))
	mux.Handle("GET /admin/api/requests/{id}/payload", wrap(http.HandlerFunc(h.payload)))
}

// groupColumns are the only identifiers ever placed in SQL from user input.
var groupColumns = map[string]string{
	"key":            "virtual_key",
	"model":          "requested_model",
	"provider":       "provider",
	"upstream_model": "upstream_model",
	"hour":           "hour",
	"day":            "date_trunc('day', hour)",
}

// UsageRow is one group of totals.
type UsageRow struct {
	Group            map[string]any `json:"group"`
	Requests         int64          `json:"requests"`
	Errors           int64          `json:"errors"`
	Fallbacks        int64          `json:"fallbacks"`
	PromptTokens     int64          `json:"prompt_tokens"`
	CompletionTokens int64          `json:"completion_tokens"`
	CachedTokens     int64          `json:"cached_tokens"`
	ReasoningTokens  int64          `json:"reasoning_tokens"`
	CostUSD          float64        `json:"cost_usd"`
	AvgLatencyMS     float64        `json:"avg_latency_ms"`
	AvgTTFTMS        float64        `json:"avg_ttft_ms,omitempty"`
	CacheHits        int64          `json:"cache_hits"`
}

func (h *Handler) usage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, to, aerr := timeRange(q.Get("from"), q.Get("to"), 7*24*time.Hour)
	if aerr != nil {
		apierr.Write(w, aerr)
		return
	}
	var names, exprs []string
	if g := q.Get("group_by"); g != "" {
		for _, name := range strings.Split(g, ",") {
			name = strings.TrimSpace(name)
			expr, ok := groupColumns[name]
			if !ok {
				apierr.Write(w, apierr.BadRequest("group_by: unknown field "+strconv.Quote(name)+
					"; use key, model, provider, upstream_model, hour or day").WithParam("group_by"))
				return
			}
			names, exprs = append(names, name), append(exprs, expr)
		}
	}
	where, args := []string{"hour >= $1", "hour < $2"}, []any{from, to}
	for param, col := range map[string]string{"key": "virtual_key", "model": "requested_model", "provider": "provider"} {
		if v := q.Get(param); v != "" {
			args = append(args, v)
			where = append(where, fmt.Sprintf("%s = $%d", col, len(args)))
		}
	}
	sel := `sum(requests), sum(errors), sum(fallbacks), sum(prompt_tokens), sum(completion_tokens),
		sum(cached_tokens), sum(reasoning_tokens), sum(cost_usd)::float8,
		coalesce(sum(latency_ms_sum) / nullif(sum(requests), 0), 0),
		coalesce(sum(ttft_ms_sum) / nullif(sum(stream_requests), 0), 0), sum(cache_hits)`
	sql := "SELECT "
	if len(exprs) > 0 {
		sql += strings.Join(exprs, ", ") + ", "
	}
	sql += sel + " FROM usage_hourly WHERE " + strings.Join(where, " AND ")
	order := " ORDER BY sum(cost_usd) DESC, sum(requests) DESC"
	if len(exprs) > 0 {
		sql += " GROUP BY " + strings.Join(exprs, ", ")
		for i, n := range names {
			if n == "hour" || n == "day" {
				order = fmt.Sprintf(" ORDER BY %d", i+1)
			}
		}
	}
	sql += order + " LIMIT 10000"

	rows, err := h.DB.Query(r.Context(), sql, args...)
	if err != nil {
		h.dbError(w, err)
		return
	}
	defer rows.Close()
	out := []UsageRow{}
	for rows.Next() {
		groupVals := make([]any, len(names))
		var u UsageRow
		var reqs, errs, fb, pt, ct, cached, reasoning *int64
		var cost *float64
		var hits *int64
		dest := make([]any, 0, len(names)+10)
		for i := range groupVals {
			dest = append(dest, &groupVals[i])
		}
		dest = append(dest, &reqs, &errs, &fb, &pt, &ct, &cached, &reasoning, &cost, &u.AvgLatencyMS, &u.AvgTTFTMS, &hits)
		if err := rows.Scan(dest...); err != nil {
			h.dbError(w, err)
			return
		}
		if reqs == nil { // no rows matched an ungrouped query
			continue
		}
		u.Requests, u.Errors, u.Fallbacks = *reqs, *errs, *fb
		u.PromptTokens, u.CompletionTokens, u.CachedTokens, u.ReasoningTokens = *pt, *ct, *cached, *reasoning
		u.CostUSD = *cost
		u.CacheHits = *hits
		u.AvgLatencyMS, u.AvgTTFTMS = round1(u.AvgLatencyMS), round1(u.AvgTTFTMS)
		u.Group = map[string]any{}
		for i, n := range names {
			u.Group[n] = groupVals[i]
		}
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		h.dbError(w, err)
		return
	}
	writeJSON(w, map[string]any{"from": from, "to": to, "group_by": names, "data": out})
}

func (h *Handler) usageTags(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	tag := q.Get("tag")
	if tag == "" {
		apierr.Write(w, apierr.BadRequest("tag is required, e.g. ?tag=team").WithParam("tag"))
		return
	}
	from, to, aerr := timeRange(q.Get("from"), q.Get("to"), 7*24*time.Hour)
	if aerr != nil {
		apierr.Write(w, aerr)
		return
	}
	byKey := q.Get("group_by") == "key"
	cols := "tag_value"
	if byKey {
		cols = "tag_value, virtual_key"
	}
	rows, err := h.DB.Query(r.Context(), `SELECT `+cols+`, sum(requests), sum(errors), sum(prompt_tokens),
		sum(completion_tokens), sum(cost_usd)::float8
		FROM usage_hourly_tags WHERE tag_key = $1 AND hour >= $2 AND hour < $3
		GROUP BY `+cols+` ORDER BY sum(cost_usd) DESC, sum(requests) DESC LIMIT 10000`, tag, from, to)
	if err != nil {
		h.dbError(w, err)
		return
	}
	type row struct {
		Value            string  `json:"value"`
		Key              string  `json:"key,omitempty"`
		Requests         int64   `json:"requests"`
		Errors           int64   `json:"errors"`
		PromptTokens     int64   `json:"prompt_tokens"`
		CompletionTokens int64   `json:"completion_tokens"`
		CostUSD          float64 `json:"cost_usd"`
	}
	out, err := pgx.CollectRows(rows, func(rr pgx.CollectableRow) (row, error) {
		var x row
		if byKey {
			return x, rr.Scan(&x.Value, &x.Key, &x.Requests, &x.Errors, &x.PromptTokens, &x.CompletionTokens, &x.CostUSD)
		}
		return x, rr.Scan(&x.Value, &x.Requests, &x.Errors, &x.PromptTokens, &x.CompletionTokens, &x.CostUSD)
	})
	if err != nil {
		h.dbError(w, err)
		return
	}
	if out == nil {
		out = []row{}
	}
	writeJSON(w, map[string]any{"tag": tag, "from": from, "to": to, "data": out})
}

// Request is one row of the request log.
type Request struct {
	ID               string          `json:"id"`
	CreatedAt        time.Time       `json:"created_at"`
	TraceID          string          `json:"trace_id,omitempty"`
	Key              string          `json:"key"`
	Tags             map[string]any  `json:"tags"`
	Model            string          `json:"model"`
	Route            string          `json:"route"`
	Endpoint         string          `json:"endpoint"`
	CacheHit         bool            `json:"cache_hit"`
	Provider         string          `json:"provider"`
	UpstreamModel    string          `json:"upstream_model"`
	ProviderKey      string          `json:"provider_key"`
	Attempts         int16           `json:"attempts"`
	Chain            json.RawMessage `json:"attempt_chain"`
	Status           string          `json:"status"`
	HTTPStatus       int16           `json:"http_status"`
	ErrorClass       string          `json:"error_class,omitempty"`
	ErrorMessage     string          `json:"error_message,omitempty"`
	Stream           bool            `json:"stream"`
	TTFTMS           *float32        `json:"ttft_ms,omitempty"`
	LatencyMS        float32         `json:"latency_ms"`
	PromptTokens     int32           `json:"prompt_tokens"`
	CompletionTokens int32           `json:"completion_tokens"`
	CachedTokens     int32           `json:"cached_tokens"`
	ReasoningTokens  int32           `json:"reasoning_tokens"`
	CostUSD          *float64        `json:"cost_usd"`
	CostSource       string          `json:"cost_source,omitempty"`
	ClientIP         string          `json:"client_ip,omitempty"`
	UserAgent        string          `json:"user_agent,omitempty"`
}

const requestCols = `id::text, created_at, trace_id, virtual_key, tags, requested_model, route, endpoint, cache_hit, provider,
	upstream_model, provider_key, attempts, fallback_chain, status, http_status, error_class,
	error_message, stream, ttft_ms, latency_ms, prompt_tokens, completion_tokens, cached_tokens,
	reasoning_tokens, cost_usd::float8, cost_source, client_ip, user_agent`

func scanRequest(row pgx.CollectableRow) (Request, error) {
	var x Request
	err := row.Scan(&x.ID, &x.CreatedAt, &x.TraceID, &x.Key, &x.Tags, &x.Model, &x.Route, &x.Endpoint, &x.CacheHit, &x.Provider,
		&x.UpstreamModel, &x.ProviderKey, &x.Attempts, &x.Chain, &x.Status, &x.HTTPStatus, &x.ErrorClass,
		&x.ErrorMessage, &x.Stream, &x.TTFTMS, &x.LatencyMS, &x.PromptTokens, &x.CompletionTokens,
		&x.CachedTokens, &x.ReasoningTokens, &x.CostUSD, &x.CostSource, &x.ClientIP, &x.UserAgent)
	return x, err
}

func (h *Handler) requests(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 50
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			apierr.Write(w, apierr.BadRequest("limit: must be 1-1000").WithParam("limit"))
			return
		}
		limit = n
	}
	var where []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	for param, col := range map[string]string{
		"key": "virtual_key", "model": "requested_model", "provider": "provider",
		"status": "status", "error_class": "error_class",
	} {
		if v := q.Get(param); v != "" {
			add(col+" = $%d", v)
		}
	}
	if q.Get("fallback") == "true" {
		where = append(where, "jsonb_array_length(fallback_chain) > 1")
	}
	if v := q.Get("tag"); v != "" {
		k, val, ok := strings.Cut(v, ":")
		if !ok {
			apierr.Write(w, apierr.BadRequest("tag: use key:value, e.g. team:search").WithParam("tag"))
			return
		}
		add("tags @> $%d", map[string]string{k: val})
	}
	for param, op := range map[string]string{"since": ">=", "before": "<"} {
		if v := q.Get(param); v != "" {
			t, err := parseTime(v)
			if err != nil {
				apierr.Write(w, apierr.BadRequest(param+": use RFC 3339 or YYYY-MM-DD").WithParam(param))
				return
			}
			add("created_at "+op+" $%d", t)
		}
	}
	sql := "SELECT " + requestCols + " FROM requests"
	if len(where) > 0 {
		sql += " WHERE " + strings.Join(where, " AND ")
	}
	args = append(args, limit)
	sql += fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", len(args))
	rows, err := h.DB.Query(r.Context(), sql, args...)
	if err != nil {
		h.dbError(w, err)
		return
	}
	out, err := pgx.CollectRows(rows, scanRequest)
	if err != nil {
		h.dbError(w, err)
		return
	}
	if out == nil {
		out = []Request{}
	}
	resp := map[string]any{"data": out}
	if len(out) == limit {
		// Pass as ?before= to get the next page.
		resp["next_before"] = out[len(out)-1].CreatedAt.Format(time.RFC3339Nano)
	}
	writeJSON(w, resp)
}

func (h *Handler) request(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if len(id) != 36 {
		apierr.Write(w, apierr.New(http.StatusNotFound, apierr.TypeNotFound, "not_found", "No such request."))
		return
	}
	rows, err := h.DB.Query(r.Context(), "SELECT "+requestCols+" FROM requests WHERE id = $1::uuid LIMIT 1", id)
	if err != nil {
		h.dbError(w, err)
		return
	}
	x, err := pgx.CollectExactlyOneRow(rows, scanRequest)
	if errors.Is(err, pgx.ErrNoRows) {
		apierr.Write(w, apierr.New(http.StatusNotFound, apierr.TypeNotFound, "not_found",
			"No such request (it may still be in the write queue for a moment)."))
		return
	}
	if err != nil {
		h.dbError(w, err)
		return
	}
	writeJSON(w, x)
}

// timeRange parses from/to (RFC 3339 or YYYY-MM-DD); defaults to the last d.
func timeRange(fromS, toS string, d time.Duration) (time.Time, time.Time, *apierr.Error) {
	to := time.Now().UTC()
	from := to.Add(-d)
	var err error
	if toS != "" {
		if to, err = parseTime(toS); err != nil {
			return from, to, apierr.BadRequest("to: use RFC 3339 or YYYY-MM-DD").WithParam("to")
		}
	}
	if fromS != "" {
		if from, err = parseTime(fromS); err != nil {
			return from, to, apierr.BadRequest("from: use RFC 3339 or YYYY-MM-DD").WithParam("from")
		}
	}
	if !from.Before(to) {
		return from, to, apierr.BadRequest("from must be before to").WithParam("from")
	}
	return from, to, nil
}

func parseTime(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	return time.Parse("2006-01-02", s)
}

func (h *Handler) dbError(w http.ResponseWriter, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	h.Log.Error("admin usage query failed", "err", err)
	apierr.Write(w, apierr.New(http.StatusServiceUnavailable, apierr.TypeServer, "database_error",
		"Usage database query failed."))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func round1(v float64) float64 { return float64(int64(v*10+0.5)) / 10 }

// Payload is a stored request and response body.
type Payload struct {
	RequestID         string    `json:"request_id"`
	CreatedAt         time.Time `json:"created_at"`
	Request           *string   `json:"request"`
	Response          *string   `json:"response"`
	RequestTruncated  bool      `json:"request_truncated"`
	ResponseTruncated bool      `json:"response_truncated"`
}

// payload serves GET /admin/api/requests/{id}/payload.
func (h *Handler) payload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if len(id) != 36 {
		apierr.Write(w, apierr.New(http.StatusNotFound, apierr.TypeNotFound, "not_found", "No such request."))
		return
	}
	var p Payload
	err := h.DB.QueryRow(r.Context(), `SELECT request_id::text, created_at, request, response, request_truncated, response_truncated
		FROM request_payloads WHERE request_id = $1::uuid`, id).
		Scan(&p.RequestID, &p.CreatedAt, &p.Request, &p.Response, &p.RequestTruncated, &p.ResponseTruncated)
	if errors.Is(err, pgx.ErrNoRows) {
		code, msg := "payload_not_stored", "No request or response body was stored for this request."
		if !h.PayloadsEnabled {
			code, msg = "payload_logging_off", "Payload logging is off. Set payloads.enabled to store request and response bodies."
		}
		apierr.Write(w, apierr.New(http.StatusNotFound, apierr.TypeNotFound, code, msg))
		return
	}
	if err != nil {
		h.dbError(w, err)
		return
	}
	writeJSON(w, p)
}
