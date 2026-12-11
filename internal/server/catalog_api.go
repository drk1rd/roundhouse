package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tidwall/gjson"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/catalog"
	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/secret"
)

// The settings API manages providers and models at runtime. Entries from
// the config file are listed read-only; entries created here live in the
// database and take effect immediately on every instance, without a
// restart.

var (
	nameRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	labelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
)

func (s *Server) registerSettings(mux *http.ServeMux) {
	h := func(pattern string, f http.HandlerFunc) { mux.Handle(pattern, s.admin(f)) }
	h("GET /admin/api/settings/providers", s.listProviders)
	h("GET /admin/api/settings/models", s.listModels)
	h("POST /admin/api/settings/test-provider", s.testNewProvider)
	h("POST /admin/api/settings/providers/{name}/test", s.testProvider)
	if s.catalog == nil {
		no := func(w http.ResponseWriter, _ *http.Request) {
			apierr.Write(w, apierr.New(http.StatusServiceUnavailable, apierr.TypeServer, "no_database",
				"Adding providers and models from the console needs database.url in the config."))
		}
		for _, p := range []string{"POST /admin/api/settings/providers", "PUT /admin/api/settings/providers/{name}",
			"DELETE /admin/api/settings/providers/{name}", "POST /admin/api/settings/providers/{name}/keys",
			"DELETE /admin/api/settings/providers/{name}/keys/{label}", "POST /admin/api/settings/models",
			"PUT /admin/api/settings/models/{alias...}", "DELETE /admin/api/settings/models/{alias...}"} {
			h(p, no)
		}
		return
	}
	h("POST /admin/api/settings/providers", s.createProvider)
	h("PUT /admin/api/settings/providers/{name}", s.updateProvider)
	h("DELETE /admin/api/settings/providers/{name}", s.deleteProvider)
	h("POST /admin/api/settings/providers/{name}/keys", s.addProviderKey)
	h("DELETE /admin/api/settings/providers/{name}/keys/{label}", s.deleteProviderKey)
	h("POST /admin/api/settings/models", s.createModel)
	h("PUT /admin/api/settings/models/{alias...}", s.updateModel)
	h("DELETE /admin/api/settings/models/{alias...}", s.deleteModel)
}

// providerView is a provider as listed: settings, key hints, where it is
// defined and which models use it.
type providerView struct {
	catalog.Provider
	Source string   `json:"source"` // config | db
	UsedBy []string `json:"used_by"`
}

func (s *Server) listProviders(w http.ResponseWriter, r *http.Request) {
	t := s.topo.Load()
	used := map[string][]string{}
	for alias, m := range t.cfg.Models {
		seen := map[string]bool{}
		for _, tg := range m.Targets {
			if !seen[tg.Provider] {
				used[tg.Provider] = append(used[tg.Provider], alias)
				seen[tg.Provider] = true
			}
		}
	}
	var out []providerView
	for name, p := range s.cfg.Providers {
		v := providerView{Source: "config", Provider: catalog.Provider{Name: name, ProviderSpec: specOf(p)}}
		for _, k := range p.Keys {
			v.Keys = append(v.Keys, catalog.KeyInfo{Label: k.Label, Hint: catalog.Hint(k.Value.Reveal())})
		}
		out = append(out, v)
	}
	if s.catalog != nil {
		ps, err := s.catalog.Providers(r.Context(), s.db)
		if err != nil {
			s.dbFail(w, err)
			return
		}
		for _, p := range ps {
			out = append(out, providerView{Source: "db", Provider: p})
		}
	}
	for i := range out {
		u := used[out[i].Name]
		sort.Strings(u)
		out[i].UsedBy = append([]string{}, u...)
		if out[i].Keys == nil {
			out[i].Keys = []catalog.KeyInfo{}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, map[string]any{
		"data":           out,
		"can_edit":       s.catalog != nil,
		"can_store_keys": s.catalog != nil && s.catalog.Sealer != nil,
	})
}

type modelView struct {
	catalog.Model
	Source string `json:"source"`
}

func (s *Server) listModels(w http.ResponseWriter, r *http.Request) {
	var out []modelView
	for alias, m := range s.cfg.Models {
		out = append(out, modelView{Source: "config", Model: catalog.Model{Alias: alias, ModelSpec: modelSpecOf(m)}})
	}
	if s.catalog != nil {
		ms, err := s.catalog.Models(r.Context(), s.db)
		if err != nil {
			s.dbFail(w, err)
			return
		}
		for _, m := range ms {
			out = append(out, modelView{Source: "db", Model: m})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Alias < out[j].Alias })
	writeJSON(w, http.StatusOK, map[string]any{"data": out, "can_edit": s.catalog != nil})
}

// providerInput is the body to create or update a provider.
type providerInput struct {
	Name string `json:"name"`
	catalog.ProviderSpec
	Keys []catalog.NewKey        `json:"keys"`
	AWS  *catalog.AWSCredentials `json:"aws"`
}

func (in *providerInput) check(creating bool) *apierr.Error {
	if creating && !nameRe.MatchString(in.Name) {
		return apierr.BadRequest("name: use 1-63 lowercase letters, digits, '-' or '_', starting with a letter or digit.").WithParam("name")
	}
	seen := map[string]bool{}
	for i := range in.Keys {
		k := &in.Keys[i]
		k.Value = strings.TrimSpace(k.Value)
		if k.Label == "" {
			k.Label = fmt.Sprintf("%s-%d", in.Name, i+1)
		}
		if !labelRe.MatchString(k.Label) || seen[k.Label] {
			return apierr.BadRequest(fmt.Sprintf("keys[%d].label: must be unique, 1-63 letters, digits, '.', '-' or '_'", i)).WithParam("keys")
		}
		seen[k.Label] = true
		if k.Value == "" || len(k.Value) > 4096 {
			return apierr.BadRequest(fmt.Sprintf("keys[%d].value: required", i)).WithParam("keys")
		}
	}
	return nil
}

func (s *Server) createProvider(w http.ResponseWriter, r *http.Request) {
	var in providerInput
	if !decodeBody(w, r, &in) {
		return
	}
	if e := in.check(true); e != nil {
		apierr.Write(w, e)
		return
	}
	if _, ok := s.cfg.Providers[in.Name]; ok {
		apierr.Write(w, conflict("provider_exists", "A provider named "+in.Name+" is defined in the config file."))
		return
	}
	err := s.changeCatalog(r.Context(), func(tx pgx.Tx) error {
		return s.catalog.CreateProvider(r.Context(), tx, in.Name, in.ProviderSpec, in.Keys, in.AWS)
	})
	if !s.catalogResult(w, err, "provider") {
		return
	}
	s.log.Info("provider added", "provider", in.Name, "type", in.Type, "keys", len(in.Keys))
	s.writeProvider(w, r, in.Name, http.StatusCreated)
}

func (s *Server) updateProvider(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.readOnlyProvider(w, name) {
		return
	}
	var in providerInput
	if !decodeBody(w, r, &in) {
		return
	}
	in.Name = name
	if e := in.check(false); e != nil {
		apierr.Write(w, e)
		return
	}
	err := s.changeCatalog(r.Context(), func(tx pgx.Tx) error {
		if err := s.catalog.UpdateProvider(r.Context(), tx, name, in.ProviderSpec); err != nil {
			return err
		}
		if in.AWS != nil {
			return s.catalog.SetAWS(r.Context(), tx, name, *in.AWS)
		}
		return nil
	})
	if !s.catalogResult(w, err, "provider") {
		return
	}
	s.log.Info("provider updated", "provider", name)
	s.writeProvider(w, r, name, http.StatusOK)
}

func (s *Server) deleteProvider(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.readOnlyProvider(w, name) {
		return
	}
	var users []string
	for alias, m := range s.topo.Load().cfg.Models {
		for _, t := range m.Targets {
			if t.Provider == name {
				users = append(users, alias)
				break
			}
		}
	}
	if len(users) > 0 {
		sort.Strings(users)
		apierr.Write(w, conflict("provider_in_use", "Models use this provider: "+strings.Join(users, ", ")+". Remove it from them first."))
		return
	}
	err := s.changeCatalog(r.Context(), func(tx pgx.Tx) error { return s.catalog.DeleteProvider(r.Context(), tx, name) })
	if !s.catalogResult(w, err, "provider") {
		return
	}
	s.log.Info("provider removed", "provider", name)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) addProviderKey(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.readOnlyProvider(w, name) {
		return
	}
	var k catalog.NewKey
	if !decodeBody(w, r, &k) {
		return
	}
	in := providerInput{Name: name, Keys: []catalog.NewKey{k}}
	if e := in.check(false); e != nil {
		apierr.Write(w, e)
		return
	}
	err := s.changeCatalog(r.Context(), func(tx pgx.Tx) error { return s.catalog.AddKey(r.Context(), tx, name, in.Keys[0]) })
	if !s.catalogResult(w, err, "key") {
		return
	}
	s.log.Info("provider key added", "provider", name, "label", in.Keys[0].Label)
	s.writeProvider(w, r, name, http.StatusCreated)
}

func (s *Server) deleteProviderKey(w http.ResponseWriter, r *http.Request) {
	name, label := r.PathValue("name"), r.PathValue("label")
	if s.readOnlyProvider(w, name) {
		return
	}
	err := s.changeCatalog(r.Context(), func(tx pgx.Tx) error { return s.catalog.DeleteKey(r.Context(), tx, name, label) })
	if !s.catalogResult(w, err, "key") {
		return
	}
	s.log.Info("provider key removed", "provider", name, "label", label)
	s.writeProvider(w, r, name, http.StatusOK)
}

type modelInput struct {
	Alias string `json:"alias"`
	catalog.ModelSpec
}

func (s *Server) createModel(w http.ResponseWriter, r *http.Request) {
	var in modelInput
	if !decodeBody(w, r, &in) {
		return
	}
	in.Alias = strings.TrimSpace(in.Alias)
	if in.Alias == "" || len(in.Alias) > 200 || strings.ContainsAny(in.Alias, " \t\n") {
		apierr.Write(w, apierr.BadRequest("alias: required, up to 200 characters, no spaces.").WithParam("alias"))
		return
	}
	if _, ok := s.cfg.Models[in.Alias]; ok {
		apierr.Write(w, conflict("model_exists", "A model named "+in.Alias+" is defined in the config file."))
		return
	}
	s.putModel(w, r, in.Alias, in.ModelSpec, true)
}

func (s *Server) updateModel(w http.ResponseWriter, r *http.Request) {
	alias := r.PathValue("alias")
	if _, ok := s.cfg.Models[alias]; ok {
		apierr.Write(w, conflict("read_only", "This model is defined in the config file; change it there."))
		return
	}
	var in modelInput
	if !decodeBody(w, r, &in) {
		return
	}
	s.putModel(w, r, alias, in.ModelSpec, false)
}

func (s *Server) putModel(w http.ResponseWriter, r *http.Request, alias string, spec catalog.ModelSpec, create bool) {
	if _, err := catalog.ModelToConfig(spec); err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}
	err := s.changeCatalog(r.Context(), func(tx pgx.Tx) error { return s.catalog.PutModel(r.Context(), tx, alias, spec, create) })
	if !s.catalogResult(w, err, "model") {
		return
	}
	s.log.Info("model saved", "model", alias, "targets", len(spec.Targets))
	status := http.StatusOK
	if create {
		status = http.StatusCreated
	}
	writeJSON(w, status, modelView{Source: "db", Model: catalog.Model{Alias: alias, ModelSpec: spec}})
}

func (s *Server) deleteModel(w http.ResponseWriter, r *http.Request) {
	alias := r.PathValue("alias")
	if _, ok := s.cfg.Models[alias]; ok {
		apierr.Write(w, conflict("read_only", "This model is defined in the config file; change it there."))
		return
	}
	err := s.changeCatalog(r.Context(), func(tx pgx.Tx) error { return s.catalog.DeleteModel(r.Context(), tx, alias) })
	if !s.catalogResult(w, err, "model") {
		return
	}
	s.log.Info("model removed", "model", alias)
	w.WriteHeader(http.StatusNoContent)
}

// testNewProvider checks settings and keys before they are saved.
func (s *Server) testNewProvider(w http.ResponseWriter, r *http.Request) {
	var in providerInput
	if !decodeBody(w, r, &in) {
		return
	}
	if in.Name == "" {
		in.Name = "test"
	}
	if e := in.check(false); e != nil {
		apierr.Write(w, e)
		return
	}
	p := catalog.ToConfig(in.ProviderSpec)
	for _, k := range in.Keys {
		p.Keys = append(p.Keys, config.ProviderKey{Label: k.Label, Value: secretOf(k.Value)})
	}
	writeJSON(w, http.StatusOK, s.probe(r.Context(), p))
}

// testProvider checks a saved provider's keys.
func (s *Server) testProvider(w http.ResponseWriter, r *http.Request) {
	p, ok := s.topo.Load().cfg.Providers[r.PathValue("name")]
	if !ok {
		apierr.Write(w, apierr.New(http.StatusNotFound, apierr.TypeNotFound, "provider_not_found", "No such provider."))
		return
	}
	writeJSON(w, http.StatusOK, s.probe(r.Context(), p))
}

type keyProbe struct {
	Label   string `json:"label"`
	OK      bool   `json:"ok"`
	Status  int    `json:"status,omitempty"`
	Message string `json:"message"`
}

type probeResult struct {
	Supported bool       `json:"supported"`
	Keys      []keyProbe `json:"keys"`
	Models    []string   `json:"models"` // model ids the provider lists, for picking targets
}

// probe lists the provider's models with each key. It is a read-only call
// that costs nothing at the providers that offer it.
func (s *Server) probe(ctx context.Context, p config.Provider) probeResult {
	res := probeResult{Keys: []keyProbe{}, Models: []string{}}
	base := strings.TrimRight(p.BaseURL, "/")
	var url string
	switch p.Type {
	case "openai_compat":
		url = base + "/models"
	case "anthropic":
		if base == "" {
			base = "https://api.anthropic.com"
		}
		url = base + "/v1/models?limit=1000"
	case "azure_openai":
		v := p.APIVersion
		if v == "" {
			v = "2024-10-21"
		}
		url = base + "/openai/models?api-version=" + v
	default:
		return res // bedrock: credentials are checked on the first request
	}
	res.Supported = true
	client := &http.Client{Timeout: 15 * time.Second}
	for _, k := range p.Keys {
		kp := keyProbe{Label: k.Label}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			kp.Message = "Invalid base URL."
			res.Keys = append(res.Keys, kp)
			continue
		}
		switch p.Type {
		case "anthropic":
			req.Header.Set("X-Api-Key", k.Value.Reveal())
			req.Header.Set("Anthropic-Version", "2023-06-01")
		case "azure_openai":
			req.Header.Set("Api-Key", k.Value.Reveal())
		default:
			req.Header.Set("Authorization", "Bearer "+k.Value.Reveal())
		}
		for h, v := range p.Headers {
			req.Header.Set(h, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			kp.Message = "Could not reach the provider: " + errText(err)
			res.Keys = append(res.Keys, kp)
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		kp.Status = resp.StatusCode
		switch resp.StatusCode {
		case http.StatusOK:
			kp.OK, kp.Message = true, "Key accepted."
			if len(res.Models) == 0 {
				gjson.GetBytes(body, "data.#.id").ForEach(func(_, v gjson.Result) bool {
					res.Models = append(res.Models, v.String())
					return len(res.Models) < 2000
				})
				sort.Strings(res.Models)
			}
		case http.StatusUnauthorized, http.StatusForbidden:
			kp.Message = "The provider rejected this key."
		default:
			msg := gjson.GetBytes(body, "error.message").String()
			if msg == "" {
				msg = http.StatusText(resp.StatusCode)
			}
			kp.Message = "The provider answered " + fmt.Sprint(resp.StatusCode) + ": " + truncate(msg, 200)
		}
		res.Keys = append(res.Keys, kp)
	}
	return res
}

func (s *Server) writeProvider(w http.ResponseWriter, r *http.Request, name string, status int) {
	ps, err := s.catalog.Providers(r.Context(), s.db)
	if err != nil {
		s.dbFail(w, err)
		return
	}
	for _, p := range ps {
		if p.Name == name {
			if p.Keys == nil {
				p.Keys = []catalog.KeyInfo{}
			}
			writeJSON(w, status, providerView{Source: "db", Provider: p, UsedBy: []string{}})
			return
		}
	}
	apierr.Write(w, apierr.New(http.StatusNotFound, apierr.TypeNotFound, "provider_not_found", "No such provider."))
}

func (s *Server) readOnlyProvider(w http.ResponseWriter, name string) bool {
	if _, ok := s.cfg.Providers[name]; ok {
		apierr.Write(w, conflict("read_only", "This provider is defined in the config file; change it there."))
		return true
	}
	return false
}

// catalogResult writes the error for a failed change, if any.
func (s *Server) catalogResult(w http.ResponseWriter, err error, what string) bool {
	var inv errInvalid
	switch {
	case err == nil:
		return true
	case errors.As(err, &inv):
		apierr.Write(w, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest, "invalid_configuration",
			"This change would make the configuration invalid: "+inv.Error()))
	case errors.Is(err, catalog.ErrNotFound):
		apierr.Write(w, apierr.New(http.StatusNotFound, apierr.TypeNotFound, what+"_not_found", "No such "+what+"."))
	case errors.Is(err, catalog.ErrExists):
		apierr.Write(w, conflict(what+"_exists", "A "+what+" with that name already exists."))
	case errors.Is(err, catalog.ErrNoSecret):
		apierr.Write(w, apierr.New(http.StatusConflict, apierr.TypeInvalidRequest, "secret_key_missing",
			"Set server.secret_key in the config (at least 32 random characters) so provider keys can be stored encrypted."))
	default:
		s.dbFail(w, err)
	}
	return false
}

func (s *Server) dbFail(w http.ResponseWriter, err error) {
	s.log.Error("settings: database error", "err", err)
	apierr.Write(w, apierr.New(http.StatusServiceUnavailable, apierr.TypeServer, "database_error", "The database could not be reached."))
}

func conflict(code, msg string) *apierr.Error {
	return apierr.New(http.StatusConflict, apierr.TypeInvalidRequest, code, msg)
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 256<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		apierr.Write(w, apierr.BadRequest("Invalid JSON body: "+err.Error()))
		return false
	}
	return true
}

// specOf describes a config-file provider (without secrets).
func specOf(p config.Provider) catalog.ProviderSpec {
	sp := catalog.ProviderSpec{
		Type: p.Type, BaseURL: p.BaseURL, Headers: p.Headers, Region: p.Region, Project: p.Project, AuthMode: p.Auth.Mode,
		AuthProfile: p.Auth.Profile, APIVersion: p.APIVersion, MaxTokens: p.MaxTokens, PricingSync: p.PricingSync,
	}
	if len(p.Prices) > 0 {
		sp.Prices = map[string]catalog.Price{}
		for m, pr := range p.Prices {
			sp.Prices[m] = catalog.Price{Input: pr.Input, Output: pr.Output, CachedInput: pr.CachedInput}
		}
	}
	return sp
}

func modelSpecOf(m config.Model) catalog.ModelSpec {
	ms := catalog.ModelSpec{Strategy: m.Strategy, MaxAttempts: m.Retry.MaxAttempts,
		TTFT: m.Timeouts.TTFT.D().String(), Idle: m.Timeouts.Idle.D().String(), Total: m.Timeouts.Total.D().String()}
	for _, t := range m.Targets {
		ms.Targets = append(ms.Targets, catalog.TargetSpec{Provider: t.Provider, Model: t.Model, Weight: t.Weight, ContextWindow: t.ContextWindow})
	}
	if m.Cache != nil {
		ms.CacheTTL, ms.CacheScope = m.Cache.TTL.D().String(), m.Cache.Scope
		if sc := m.Cache.Semantic; sc != nil {
			ms.CacheEmbeddingModel, ms.CacheThreshold = sc.EmbeddingModel, sc.Threshold
		}
	}
	if m.Hedge != nil {
		ms.HedgeAfter = m.Hedge.After
	}
	ms.FailOverOn = m.FailOverOn
	if m.Shadow != nil {
		ms.ShadowModel, ms.ShadowPercent = m.Shadow.Model, m.Shadow.Percent
	}
	return ms
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func errText(err error) string {
	msg := err.Error()
	if i := strings.LastIndex(msg, ": "); i >= 0 {
		msg = msg[i+2:]
	}
	return msg
}

func secretOf(v string) secret.Secret { return secret.Secret(v) }
