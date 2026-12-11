package admin

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/budget"
)

// Keys serves virtual key management:
//
//	GET    /admin/api/keys                 every key (config and database), with spend
//	POST   /admin/api/keys                 create; the secret is returned once
//	GET    /admin/api/keys/{name}
//	PATCH  /admin/api/keys/{name}          change limits, budgets, models, tags, expiry, disabled
//	POST   /admin/api/keys/{name}/rotate   new secret; {"grace_period":"24h"} keeps the old one working
//	DELETE /admin/api/keys/{name}          revoke
//
// Keys from the config file are listed but read-only.
type Keys struct {
	Store   *auth.Store
	DB      *auth.DBKeys // nil without a database: changes are refused
	Budgets *budget.Tracker
	Log     *slog.Logger
}

// Register adds the routes. Every route must already be behind admin auth.
func (k *Keys) Register(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	mux.Handle("GET /admin/api/keys", wrap(http.HandlerFunc(k.list)))
	mux.Handle("POST /admin/api/keys", wrap(http.HandlerFunc(k.create)))
	mux.Handle("GET /admin/api/keys/{name}", wrap(http.HandlerFunc(k.get)))
	mux.Handle("PATCH /admin/api/keys/{name}", wrap(http.HandlerFunc(k.update)))
	mux.Handle("POST /admin/api/keys/{name}/rotate", wrap(http.HandlerFunc(k.rotate)))
	mux.Handle("DELETE /admin/api/keys/{name}", wrap(http.HandlerFunc(k.revoke)))
	mux.Handle("POST /admin/api/keys/{name}/endpoint", wrap(http.HandlerFunc(k.endpoint)))
}

// keyView is a key as the API shows it, with its current spend.
type keyView struct {
	*auth.Key
	Spend struct {
		TodayUSD     float64 `json:"today_usd"`
		ThisMonthUSD float64 `json:"this_month_usd"`
	} `json:"spend"`
}

func (k *Keys) view(key *auth.Key) keyView {
	v := keyView{Key: key}
	v.Spend.TodayUSD, v.Spend.ThisMonthUSD = k.Budgets.Spent(key.Name)
	if v.Models == nil {
		v.Models = []string{}
	}
	return v
}

// secretView is returned only by create and rotate: the one time an admin
// sees a key's secret. It is never stored or logged.
type secretView struct {
	keyView
	Secret string `json:"key"`
	Note   string `json:"note"`
}

func (k *Keys) withSecret(key *auth.Key, secret string) secretView {
	return secretView{k.view(key), secret, "Store this key now: it is not shown again."}
}

// endpointView is returned when a private URL is made: the one time an
// admin sees its token.
type endpointView struct {
	keyView
	EndpointToken string `json:"endpoint_token,omitempty"`
	EndpointPath  string `json:"endpoint_path,omitempty"` // append to the gateway's address
	Note          string `json:"note,omitempty"`
}

// endpoint sets how the application's private URL may be used (or turns it
// off), making a new URL when asked or when there is none yet.
func (k *Keys) endpoint(w http.ResponseWriter, r *http.Request) {
	if !k.writable(w) {
		return
	}
	var body struct {
		Mode       string `json:"mode"`
		Regenerate bool   `json:"regenerate"`
	}
	if !decode(w, r, &body) {
		return
	}
	token, key, err := k.DB.SetEndpoint(r.Context(), r.PathValue("name"), body.Mode, body.Regenerate)
	if err != nil {
		k.fail(w, err)
		return
	}
	k.Log.Info("application endpoint changed", "name", key.Name, "mode", key.EndpointMode, "new_url", token != "")
	out := endpointView{keyView: k.view(key)}
	if token != "" {
		out.EndpointToken, out.EndpointPath = token, "/e/"+token+"/v1"
		out.Note = "Store this URL now: it is not shown again."
	}
	writeJSON(w, out)
}

func (k *Keys) list(w http.ResponseWriter, _ *http.Request) {
	keys := k.Store.List()
	out := make([]keyView, 0, len(keys))
	for _, key := range keys {
		out = append(out, k.view(key))
	}
	writeJSON(w, map[string]any{"data": out})
}

func (k *Keys) get(w http.ResponseWriter, r *http.Request) {
	key, ok := k.Store.Get(r.PathValue("name"))
	if !ok {
		apierr.Write(w, notFound())
		return
	}
	writeJSON(w, k.view(key))
}

func (k *Keys) create(w http.ResponseWriter, r *http.Request) {
	if !k.writable(w) {
		return
	}
	var spec auth.KeySpec
	if !decode(w, r, &spec) {
		return
	}
	secret, key, err := k.DB.Create(r.Context(), spec)
	if err != nil {
		k.fail(w, err)
		return
	}
	k.Log.Info("virtual key created", "name", key.Name, "prefix", key.Prefix)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(k.withSecret(key, secret)) //nolint:gosec // the secret is shown once, by design (see secretView)
}

func (k *Keys) update(w http.ResponseWriter, r *http.Request) {
	if !k.writable(w) {
		return
	}
	var spec auth.KeySpec
	if !decode(w, r, &spec) {
		return
	}
	key, err := k.DB.Update(r.Context(), r.PathValue("name"), spec)
	if err != nil {
		k.fail(w, err)
		return
	}
	k.Log.Info("virtual key updated", "name", key.Name)
	writeJSON(w, k.view(key))
}

func (k *Keys) rotate(w http.ResponseWriter, r *http.Request) {
	if !k.writable(w) {
		return
	}
	var body struct {
		GracePeriod string `json:"grace_period"`
	}
	if r.ContentLength != 0 && !decode(w, r, &body) {
		return
	}
	var grace time.Duration
	if body.GracePeriod != "" {
		var err error
		grace, err = time.ParseDuration(body.GracePeriod)
		if err != nil || grace < 0 || grace > 30*24*time.Hour {
			apierr.Write(w, apierr.BadRequest("grace_period: a duration up to 720h, e.g. \"24h\"").WithParam("grace_period"))
			return
		}
	}
	secret, key, err := k.DB.Rotate(r.Context(), r.PathValue("name"), grace)
	if err != nil {
		k.fail(w, err)
		return
	}
	k.Log.Info("virtual key rotated", "name", key.Name, "grace_period", grace.String())
	writeJSON(w, k.withSecret(key, secret)) //nolint:gosec // the secret is shown once, by design (see secretView)
}

func (k *Keys) revoke(w http.ResponseWriter, r *http.Request) {
	if !k.writable(w) {
		return
	}
	name := r.PathValue("name")
	if err := k.DB.Revoke(r.Context(), name); err != nil {
		k.fail(w, err)
		return
	}
	k.Log.Info("virtual key revoked", "name", name)
	w.WriteHeader(http.StatusNoContent)
}

func (k *Keys) writable(w http.ResponseWriter) bool {
	if k.DB == nil {
		apierr.Write(w, apierr.New(http.StatusServiceUnavailable, apierr.TypeServer, "no_database",
			"Managing keys through the API needs database.url in the config."))
		return false
	}
	return true
}

func (k *Keys) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, auth.ErrNotFound):
		apierr.Write(w, notFound())
	case errors.Is(err, auth.ErrNameTaken):
		apierr.Write(w, apierr.New(http.StatusConflict, apierr.TypeInvalidRequest, "name_taken", err.Error()).WithParam("name"))
	case errors.Is(err, auth.ErrConfigKey):
		apierr.Write(w, apierr.New(http.StatusConflict, apierr.TypeInvalidRequest, "config_key", err.Error()))
	case errors.Is(err, auth.ErrBadRequest):
		apierr.Write(w, apierr.BadRequest(err.Error()))
	default:
		k.Log.Error("key management failed", "err", err)
		apierr.Write(w, apierr.New(http.StatusServiceUnavailable, apierr.TypeServer, "database_error", "Key database operation failed."))
	}
}

func notFound() *apierr.Error {
	return apierr.New(http.StatusNotFound, apierr.TypeNotFound, "key_not_found", "No such key.")
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		apierr.Write(w, apierr.BadRequest("Invalid JSON body: "+err.Error()))
		return false
	}
	return true
}
