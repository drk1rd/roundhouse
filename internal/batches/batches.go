// Package batches serves the OpenAI Files and Batch APIs through the
// gateway. Files and batches live at one provider account, so each is
// pinned to the provider and key that created it; each application sees
// only its own; and when a batch completes, its output is read to record
// the tokens and cost (at the batch discount) against the application.
package batches

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/keys"
	"github.com/drk1rd/roundhouse/internal/reqctx"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// Upstream is a provider that can take raw API calls.
type Upstream interface {
	Name() string
	Keys() *keys.Pool
	Raw(ctx context.Context, method, path, contentType string, body io.Reader, model string, key int) (*http.Response, error)
}

// Pricer gives the cost of tokens on a provider's model.
type Pricer interface {
	Cost(provider, model string, prompt, completion, cached int64) (float64, bool)
}

// Handler serves /v1/files and /v1/batches.
type Handler struct {
	DB       *pgxpool.Pool
	Upstream func(name string) (Upstream, bool)
	Default  string  // provider for new uploads
	Discount float64 // batch price factor
	Prices   Pricer
	Sink     usage.Sink
	Log      *slog.Logger
	MaxBytes int64
}

// Register adds the routes behind auth (an application key).
func (h *Handler) Register(mux *http.ServeMux, auth func(http.Handler) http.Handler) {
	r := func(p string, f http.HandlerFunc) { mux.Handle(p, auth(f)) }
	r("POST /v1/files", h.upload)
	r("GET /v1/files", h.list("file"))
	r("GET /v1/files/{id}", h.get("file", ""))
	r("GET /v1/files/{id}/content", h.content)
	r("DELETE /v1/files/{id}", h.deleteFile)
	r("POST /v1/batches", h.createBatch)
	r("GET /v1/batches", h.list("batch"))
	r("GET /v1/batches/{id}", h.get("batch", ""))
	r("POST /v1/batches/{id}/cancel", h.get("batch", "/cancel"))
}

type object struct {
	ID, Kind, Provider, KeyLabel, Owner, Status string
	Object                                      json.RawMessage
	Recorded                                    bool
}

func (h *Handler) fail(w http.ResponseWriter, status int, code, msg string) {
	apierr.Write(w, apierr.New(status, apierr.TypeInvalidRequest, code, msg))
}

// pick finds the provider for a new upload: the default, or the one the
// request names if the key may override routing.
func (h *Handler) pick(w http.ResponseWriter, r *http.Request) (Upstream, bool) {
	name := h.Default
	if want := r.Header.Get("X-Gateway-Provider"); want != "" && want != name {
		if !reqctx.From(r.Context()).Key.AllowOverrides {
			h.fail(w, http.StatusForbidden, "override_not_allowed", "This API key may not choose a provider. Set allow_overrides on the key.")
			return nil, false
		}
		name = want
	}
	if name == "" {
		h.fail(w, http.StatusNotImplemented, "batches_not_configured", "The Files and Batch APIs need batches.provider in the gateway config.")
		return nil, false
	}
	up, ok := h.Upstream(name)
	if !ok {
		h.fail(w, http.StatusBadRequest, "unknown_provider", "No provider named "+name+" can take files and batches.")
		return nil, false
	}
	return up, true
}

func keyIndex(p *keys.Pool, label string) (int, bool) {
	for i := range p.Len() {
		if p.Label(i) == label {
			return i, true
		}
	}
	return 0, false
}

// owned loads an object the calling application owns.
func (h *Handler) owned(ctx context.Context, id, kind string) (*object, error) {
	owner := reqctx.From(ctx).Key.Name
	o := &object{}
	err := h.DB.QueryRow(ctx, `SELECT id, kind, provider, key_label, virtual_key, status, coalesce(object, 'null'::jsonb), recorded
		FROM provider_objects WHERE id = $1 AND kind = $2 AND virtual_key = $3 AND NOT deleted`, id, kind, owner).
		Scan(&o.ID, &o.Kind, &o.Provider, &o.KeyLabel, &o.Owner, &o.Status, &o.Object, &o.Recorded)
	return o, err
}

// call sends a request with the object's key, copying an upstream error
// back to the client as it is.
func (h *Handler) call(ctx context.Context, up Upstream, label, method, path, ct string, body io.Reader) (*http.Response, int, error) {
	i, ok := keyIndex(up.Keys(), label)
	if !ok {
		return nil, 0, fmt.Errorf("the key %s of %s is gone", label, up.Name())
	}
	resp, err := up.Raw(ctx, method, path, ct, body, "", i)
	if err != nil {
		return nil, 0, err
	}
	return resp, i, nil
}

func relay(w http.ResponseWriter, resp *http.Response) []byte {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(b) //nolint:gosec // the provider's JSON reply, relayed as it is
	return b
}

func (h *Handler) save(ctx context.Context, kind, provider, label, owner string, obj []byte) error {
	_, err := h.DB.Exec(ctx, `INSERT INTO provider_objects (id, kind, provider, key_label, virtual_key, status, object)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (provider, id) DO UPDATE SET status = excluded.status, object = excluded.object, updated_at = now()`,
		gjson.GetBytes(obj, "id").Str, kind, provider, label, owner, gjson.GetBytes(obj, "status").Str, obj)
	return err
}

func (h *Handler) upload(w http.ResponseWriter, r *http.Request) {
	up, ok := h.pick(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.MaxBytes))
	if err != nil {
		h.fail(w, http.StatusRequestEntityTooLarge, "request_too_large", "The upload is too large.")
		return
	}
	i, ok, _ := up.Keys().Acquire(nil)
	if !ok {
		h.fail(w, http.StatusServiceUnavailable, "no_key_available", "Every key of "+up.Name()+" is resting; try again shortly.")
		return
	}
	defer up.Keys().Release(i)
	resp, err := up.Raw(r.Context(), http.MethodPost, "/files", r.Header.Get("Content-Type"), bytes.NewReader(body), "", i)
	if err != nil {
		h.fail(w, http.StatusBadGateway, "upstream_unavailable", "The provider could not be reached: "+err.Error())
		return
	}
	defer resp.Body.Close()
	out := relay(w, resp)
	if resp.StatusCode/100 == 2 && gjson.GetBytes(out, "id").Str != "" {
		if err := h.save(r.Context(), "file", up.Name(), up.Keys().Label(i), reqctx.From(r.Context()).Key.Name, out); err != nil {
			h.Log.Error("files: recording an upload failed", "err", err)
		}
	}
}

func (h *Handler) list(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rows, err := h.DB.Query(r.Context(), `SELECT object FROM provider_objects
			WHERE virtual_key = $1 AND kind = $2 AND NOT deleted AND object IS NOT NULL ORDER BY created_at DESC LIMIT 1000`,
			reqctx.From(r.Context()).Key.Name, kind)
		if err != nil {
			h.fail(w, http.StatusServiceUnavailable, "database_error", "The database could not be reached.")
			return
		}
		list, err := pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
		if err != nil {
			h.fail(w, http.StatusServiceUnavailable, "database_error", "The database could not be reached.")
			return
		}
		if list == nil {
			list = []json.RawMessage{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": list, "has_more": false})
	}
}

// get relays GET /{kind}s/{id}{suffix} (or POST for /cancel) and keeps the
// stored copy current.
func (h *Handler) get(kind, suffix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		o, err := h.owned(r.Context(), r.PathValue("id"), kind)
		if errors.Is(err, pgx.ErrNoRows) {
			apierr.Write(w, apierr.New(http.StatusNotFound, apierr.TypeNotFound, "not_found", "No such "+kind+"."))
			return
		} else if err != nil {
			h.fail(w, http.StatusServiceUnavailable, "database_error", "The database could not be reached.")
			return
		}
		up, ok := h.Upstream(o.Provider)
		if !ok {
			h.fail(w, http.StatusBadGateway, "provider_gone", "The provider holding this "+kind+" is no longer configured.")
			return
		}
		method := http.MethodGet
		if suffix != "" {
			method = http.MethodPost
		}
		coll := "/files/"
		if kind == "batch" {
			coll = "/batches/"
		}
		resp, _, err := h.call(r.Context(), up, o.KeyLabel, method, coll+o.ID+suffix, "", nil)
		if err != nil {
			h.fail(w, http.StatusBadGateway, "upstream_unavailable", err.Error())
			return
		}
		defer resp.Body.Close()
		out := relay(w, resp)
		if resp.StatusCode/100 == 2 {
			_ = h.save(context.WithoutCancel(r.Context()), kind, o.Provider, o.KeyLabel, o.Owner, out)
			if kind == "batch" && gjson.GetBytes(out, "status").Str == "completed" && !o.Recorded {
				go h.account(context.WithoutCancel(r.Context()), o.Provider, o.KeyLabel, o.Owner, out)
			}
		}
	}
}

func (h *Handler) content(w http.ResponseWriter, r *http.Request) {
	o, err := h.owned(r.Context(), r.PathValue("id"), "file")
	if err != nil {
		// Output files of the application's own batches are readable too.
		o, err = h.batchOutput(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Write(w, apierr.New(http.StatusNotFound, apierr.TypeNotFound, "not_found", "No such file."))
			return
		}
	}
	up, ok := h.Upstream(o.Provider)
	if !ok {
		h.fail(w, http.StatusBadGateway, "provider_gone", "The provider holding this file is no longer configured.")
		return
	}
	resp, _, err := h.call(r.Context(), up, o.KeyLabel, http.MethodGet, "/files/"+o.ID+"/content", "", nil)
	if err != nil {
		h.fail(w, http.StatusBadGateway, "upstream_unavailable", err.Error())
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// batchOutput finds a batch of this application whose output or error file
// has this id, and returns a file object for it.
func (h *Handler) batchOutput(ctx context.Context, fileID string) (*object, error) {
	owner := reqctx.From(ctx).Key.Name
	o := &object{ID: fileID, Kind: "file", Owner: owner}
	err := h.DB.QueryRow(ctx, `SELECT provider, key_label FROM provider_objects
		WHERE kind = 'batch' AND virtual_key = $1 AND (object->>'output_file_id' = $2 OR object->>'error_file_id' = $2) LIMIT 1`,
		owner, fileID).Scan(&o.Provider, &o.KeyLabel)
	return o, err
}

func (h *Handler) deleteFile(w http.ResponseWriter, r *http.Request) {
	o, err := h.owned(r.Context(), r.PathValue("id"), "file")
	if err != nil {
		apierr.Write(w, apierr.New(http.StatusNotFound, apierr.TypeNotFound, "not_found", "No such file."))
		return
	}
	up, ok := h.Upstream(o.Provider)
	if !ok {
		h.fail(w, http.StatusBadGateway, "provider_gone", "The provider holding this file is no longer configured.")
		return
	}
	resp, _, err := h.call(r.Context(), up, o.KeyLabel, http.MethodDelete, "/files/"+o.ID, "", nil)
	if err != nil {
		h.fail(w, http.StatusBadGateway, "upstream_unavailable", err.Error())
		return
	}
	defer resp.Body.Close()
	relay(w, resp)
	if resp.StatusCode/100 == 2 || resp.StatusCode == http.StatusNotFound {
		_, _ = h.DB.Exec(context.WithoutCancel(r.Context()), `UPDATE provider_objects SET deleted = true, updated_at = now() WHERE provider = $1 AND id = $2`, o.Provider, o.ID)
	}
}

func (h *Handler) createBatch(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil || !gjson.ValidBytes(body) {
		apierr.Write(w, apierr.BadRequest("Request body must be a JSON object."))
		return
	}
	in := gjson.GetBytes(body, "input_file_id").Str
	f, err := h.owned(r.Context(), in, "file")
	if err != nil {
		apierr.Write(w, apierr.BadRequest("input_file_id must be a file this application uploaded through the gateway.").WithParam("input_file_id"))
		return
	}
	up, ok := h.Upstream(f.Provider)
	if !ok {
		h.fail(w, http.StatusBadGateway, "provider_gone", "The provider holding the input file is no longer configured.")
		return
	}
	resp, _, err := h.call(r.Context(), up, f.KeyLabel, http.MethodPost, "/batches", "application/json", bytes.NewReader(body))
	if err != nil {
		h.fail(w, http.StatusBadGateway, "upstream_unavailable", err.Error())
		return
	}
	defer resp.Body.Close()
	out := relay(w, resp)
	if resp.StatusCode/100 == 2 && gjson.GetBytes(out, "id").Str != "" {
		if err := h.save(r.Context(), "batch", f.Provider, f.KeyLabel, f.Owner, out); err != nil {
			h.Log.Error("batches: recording a batch failed", "err", err)
		}
	}
}

// Run checks unfinished batches every interval until ctx ends, and records
// the cost of each one that has completed.
func (h *Handler) Run(ctx context.Context, every time.Duration) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
		if err := h.poll(ctx); err != nil && ctx.Err() == nil {
			h.Log.Warn("batches: checking batches failed", "err", err)
		}
	}
}

func (h *Handler) poll(ctx context.Context) error {
	rows, err := h.DB.Query(ctx, `SELECT id, provider, key_label, virtual_key FROM provider_objects
		WHERE kind = 'batch' AND NOT recorded AND status NOT IN ('failed', 'expired', 'cancelled') LIMIT 200`)
	if err != nil {
		return err
	}
	type open struct{ id, provider, label, owner string }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (open, error) {
		var o open
		return o, r.Scan(&o.id, &o.provider, &o.label, &o.owner)
	})
	if err != nil {
		return err
	}
	for _, o := range list {
		up, ok := h.Upstream(o.provider)
		if !ok {
			continue
		}
		resp, _, err := h.call(ctx, up, o.label, http.MethodGet, "/batches/"+o.id, "", nil)
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			continue
		}
		_ = h.save(ctx, "batch", o.provider, o.label, o.owner, b)
		if gjson.GetBytes(b, "status").Str == "completed" {
			h.account(ctx, o.provider, o.label, o.owner, b)
		}
	}
	return nil
}

// account reads a completed batch's output and records its tokens and cost.
func (h *Handler) account(ctx context.Context, provider, label, owner string, batch []byte) {
	id := gjson.GetBytes(batch, "id").Str
	var claimed bool
	if err := h.DB.QueryRow(ctx, `UPDATE provider_objects SET recorded = true WHERE provider = $1 AND id = $2 AND NOT recorded RETURNING true`,
		provider, id).Scan(&claimed); err != nil || !claimed {
		return // another instance (or request) took it
	}
	up, ok := h.Upstream(provider)
	out := gjson.GetBytes(batch, "output_file_id").Str
	if !ok || out == "" {
		return
	}
	resp, _, err := h.call(ctx, up, label, http.MethodGet, "/files/"+out+"/content", "", nil)
	if err != nil {
		h.unclaim(ctx, provider, id, err)
		return
	}
	defer resp.Body.Close()
	type sum struct{ in, out, cached, n int64 }
	per := map[string]*sum{}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		b := gjson.GetBytes(line, "response.body")
		model := b.Get("model").Str
		u := b.Get("usage")
		if model == "" || !u.Exists() {
			continue
		}
		s := per[model]
		if s == nil {
			s = &sum{}
			per[model] = s
		}
		s.in += u.Get("prompt_tokens").Int() + u.Get("input_tokens").Int()
		s.out += u.Get("completion_tokens").Int() + u.Get("output_tokens").Int()
		s.cached += u.Get("prompt_tokens_details.cached_tokens").Int()
		s.n++
	}
	if err := sc.Err(); err != nil {
		h.unclaim(ctx, provider, id, err)
		return
	}
	var totalIn, totalOut int64
	var totalCost float64
	for model, s := range per {
		rec := &usage.Record{
			ID: reqctx.NewID(), CreatedAt: time.Now(), VirtualKey: owner, RequestedModel: model, Route: "batch",
			Endpoint: "batch", Provider: provider, UpstreamModel: model, ProviderKey: label, Calls: int(s.n),
			Status: usage.StatusOK, HTTPStatus: http.StatusOK, PromptTokens: s.in, CompletionTokens: s.out, CachedTokens: s.cached,
		}
		if c, ok := h.Prices.Cost(provider, model, s.in, s.out, s.cached); ok {
			rec.CostUSD, rec.CostSource = c*h.Discount, "catalog"
		}
		totalIn, totalOut, totalCost = totalIn+s.in, totalOut+s.out, totalCost+rec.CostUSD
		h.Sink.Record(rec)
	}
	_, _ = h.DB.Exec(ctx, `UPDATE provider_objects SET input_tokens = $3, output_tokens = $4, cost_usd = $5, updated_at = now()
		WHERE provider = $1 AND id = $2`, provider, id, totalIn, totalOut, totalCost)
	h.Log.Info("batch recorded", "batch", id, "application", owner, "input_tokens", totalIn, "output_tokens", totalOut, "cost_usd", totalCost)
}

func (h *Handler) unclaim(ctx context.Context, provider, id string, err error) {
	h.Log.Warn("batches: reading a batch's output failed; will retry", "batch", id, "err", err)
	_, _ = h.DB.Exec(ctx, `UPDATE provider_objects SET recorded = false WHERE provider = $1 AND id = $2`, provider, id)
}
