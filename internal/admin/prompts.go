package admin

import (
	"errors"
	"net/http"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/prompts"
)

// Prompts serves prompt templates:
//
//	GET    /admin/api/prompts
//	POST   /admin/api/prompts                    {"name","description","template"}
//	POST   /admin/api/prompts/{name}/versions    {"template","note"}
//	PUT    /admin/api/prompts/{name}/release     {"live_version","canary_version","canary_percent"}
//	DELETE /admin/api/prompts/{name}
type Prompts struct {
	Store *prompts.Store
	// Actor names who made a change (for created_by).
	Actor func(*http.Request) string
}

// Register adds the routes behind wrap.
func (p *Prompts) Register(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	mux.Handle("GET /admin/api/prompts", wrap(http.HandlerFunc(p.list)))
	if p.Store.DB == nil {
		return
	}
	mux.Handle("POST /admin/api/prompts", wrap(http.HandlerFunc(p.create)))
	mux.Handle("POST /admin/api/prompts/{name}/versions", wrap(http.HandlerFunc(p.addVersion)))
	mux.Handle("PUT /admin/api/prompts/{name}/release", wrap(http.HandlerFunc(p.release)))
	mux.Handle("DELETE /admin/api/prompts/{name}", wrap(http.HandlerFunc(p.remove)))
}

type promptView struct {
	*prompts.Prompt
	Variables []string `json:"variables"`
}

func view(pr *prompts.Prompt) promptView {
	v := promptView{Prompt: pr, Variables: []string{}}
	for _, x := range pr.Versions {
		if x.Version == pr.LiveVersion {
			v.Variables = append(v.Variables, prompts.Variables(x.Template)...)
		}
	}
	if v.Versions == nil {
		v.Versions = []prompts.Version{}
	}
	return v
}

func (p *Prompts) list(w http.ResponseWriter, _ *http.Request) {
	out := []promptView{}
	for _, pr := range p.Store.List() {
		out = append(out, view(pr))
	}
	writeJSON(w, map[string]any{"data": out, "can_edit": p.Store.DB != nil})
}

func (p *Prompts) create(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name        string           `json:"name"`
		Description string           `json:"description"`
		Template    prompts.Template `json:"template"`
	}
	if !decode(w, r, &in) {
		return
	}
	pr, err := p.Store.Create(r.Context(), in.Name, in.Description, in.Template, p.Actor(r))
	if err != nil {
		p.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, view(pr))
}

func (p *Prompts) addVersion(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Template prompts.Template `json:"template"`
		Note     string           `json:"note"`
	}
	if !decode(w, r, &in) {
		return
	}
	pr, err := p.Store.AddVersion(r.Context(), r.PathValue("name"), in.Template, in.Note, p.Actor(r))
	if err != nil {
		p.fail(w, err)
		return
	}
	writeJSON(w, view(pr))
}

func (p *Prompts) release(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Live    int `json:"live_version"`
		Canary  int `json:"canary_version"`
		Percent int `json:"canary_percent"`
	}
	if !decode(w, r, &in) {
		return
	}
	pr, err := p.Store.Release(r.Context(), r.PathValue("name"), in.Live, in.Canary, in.Percent)
	if err != nil {
		p.fail(w, err)
		return
	}
	writeJSON(w, view(pr))
}

func (p *Prompts) remove(w http.ResponseWriter, r *http.Request) {
	if err := p.Store.Delete(r.Context(), r.PathValue("name")); err != nil {
		p.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (p *Prompts) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, prompts.ErrNotFound):
		apierr.Write(w, apierr.New(http.StatusNotFound, apierr.TypeNotFound, "not_found", "No such prompt."))
	case errors.Is(err, prompts.ErrBadRequest):
		apierr.Write(w, apierr.BadRequest(err.Error()))
	default:
		apierr.Write(w, apierr.New(http.StatusServiceUnavailable, apierr.TypeServer, "database_error", "The database could not be reached."))
	}
}
