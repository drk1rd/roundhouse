package admin

import (
	"errors"
	"net/http"
	"sort"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/budget"
	"github.com/drk1rd/roundhouse/internal/orgs"
)

// Groups serves teams, customers and tiers:
//
//	GET    /admin/api/groups          every team and customer, with members and spend
//	POST   /admin/api/groups          {"name","kind":"team|customer","parent",limits...}
//	PATCH  /admin/api/groups/{name}
//	DELETE /admin/api/groups/{name}   its applications and teams are left without one
//	GET    /admin/api/tiers
//	POST   /admin/api/tiers
//	PUT    /admin/api/tiers/{name}
//	DELETE /admin/api/tiers/{name}
type Groups struct {
	Store   *orgs.Store
	Keys    *auth.Store
	Budgets *budget.Tracker
}

// Register adds the routes behind wrap (admin auth).
func (g *Groups) Register(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	mux.Handle("GET /admin/api/groups", wrap(http.HandlerFunc(g.list)))
	mux.Handle("GET /admin/api/tiers", wrap(http.HandlerFunc(g.listTiers)))
	if g.Store.DB == nil {
		no := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			apierr.Write(w, apierr.New(http.StatusServiceUnavailable, apierr.TypeServer, "no_database", "Teams, customers and tiers need database.url in the config."))
		})
		for _, p := range []string{"POST /admin/api/groups", "PATCH /admin/api/groups/{name}", "DELETE /admin/api/groups/{name}",
			"POST /admin/api/tiers", "PUT /admin/api/tiers/{name}", "DELETE /admin/api/tiers/{name}"} {
			mux.Handle(p, wrap(no))
		}
		return
	}
	mux.Handle("POST /admin/api/groups", wrap(http.HandlerFunc(g.create)))
	mux.Handle("PATCH /admin/api/groups/{name}", wrap(http.HandlerFunc(g.update)))
	mux.Handle("DELETE /admin/api/groups/{name}", wrap(http.HandlerFunc(g.remove)))
	mux.Handle("POST /admin/api/tiers", wrap(g.putTier(true)))
	mux.Handle("PUT /admin/api/tiers/{name}", wrap(g.putTier(false)))
	mux.Handle("DELETE /admin/api/tiers/{name}", wrap(http.HandlerFunc(g.removeTier)))
}

type groupView struct {
	*orgs.Group
	Applications []string `json:"applications"`
	Teams        []string `json:"teams"`
	Spend        struct {
		TodayUSD     float64 `json:"today_usd"`
		ThisMonthUSD float64 `json:"this_month_usd"`
	} `json:"spend"`
}

func (g *Groups) view(gr *orgs.Group) groupView {
	v := groupView{Group: gr, Applications: []string{}, Teams: []string{}}
	for _, k := range g.Keys.List() {
		if k.Group == gr.Name {
			v.Applications = append(v.Applications, k.Name)
		}
	}
	for _, o := range g.Store.Groups() {
		if o.Parent == gr.Name {
			v.Teams = append(v.Teams, o.Name)
		}
	}
	sort.Strings(v.Applications)
	sort.Strings(v.Teams)
	v.Spend.TodayUSD, v.Spend.ThisMonthUSD = g.Budgets.Spent(budget.GroupKey(gr.Name))
	return v
}

func (g *Groups) list(w http.ResponseWriter, _ *http.Request) {
	all := g.Store.Groups()
	sort.Slice(all, func(i, j int) bool {
		if all[i].Kind != all[j].Kind {
			return all[i].Kind == orgs.Customer
		}
		return all[i].Name < all[j].Name
	})
	out := make([]groupView, 0, len(all))
	for _, gr := range all {
		out = append(out, g.view(gr))
	}
	writeJSON(w, map[string]any{"data": out, "can_edit": g.Store.DB != nil})
}

func (g *Groups) create(w http.ResponseWriter, r *http.Request) {
	var spec orgs.GroupSpec
	if !decode(w, r, &spec) {
		return
	}
	gr, err := g.Store.CreateGroup(r.Context(), spec)
	if err != nil {
		g.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, g.view(gr))
}

func (g *Groups) update(w http.ResponseWriter, r *http.Request) {
	var spec orgs.GroupSpec
	if !decode(w, r, &spec) {
		return
	}
	gr, err := g.Store.UpdateGroup(r.Context(), r.PathValue("name"), spec)
	if err != nil {
		g.fail(w, err)
		return
	}
	writeJSON(w, g.view(gr))
}

func (g *Groups) remove(w http.ResponseWriter, r *http.Request) {
	if err := g.Store.DeleteGroup(r.Context(), r.PathValue("name")); err != nil {
		g.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type tierView struct {
	*orgs.Tier
	Applications []string `json:"applications"`
}

func (g *Groups) listTiers(w http.ResponseWriter, _ *http.Request) {
	tiers := g.Store.Tiers()
	sort.Slice(tiers, func(i, j int) bool { return tiers[i].Name < tiers[j].Name })
	keys := g.Keys.List()
	out := make([]tierView, 0, len(tiers))
	for _, t := range tiers {
		v := tierView{Tier: t, Applications: []string{}}
		for _, k := range keys {
			if k.Tier == t.Name {
				v.Applications = append(v.Applications, k.Name)
			}
		}
		out = append(out, v)
	}
	writeJSON(w, map[string]any{"data": out, "can_edit": g.Store.DB != nil})
}

func (g *Groups) putTier(create bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var spec orgs.TierSpec
		if !decode(w, r, &spec) {
			return
		}
		if !create {
			name := r.PathValue("name")
			spec.Name = &name
		}
		t, err := g.Store.PutTier(r.Context(), spec, create)
		if err != nil {
			g.fail(w, err)
			return
		}
		if create {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
		}
		writeJSON(w, t)
	}
}

func (g *Groups) removeTier(w http.ResponseWriter, r *http.Request) {
	if err := g.Store.DeleteTier(r.Context(), r.PathValue("name")); err != nil {
		g.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (g *Groups) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, orgs.ErrNotFound):
		apierr.Write(w, apierr.New(http.StatusNotFound, apierr.TypeNotFound, "not_found", "No such team, customer or tier."))
	case errors.Is(err, orgs.ErrExists):
		apierr.Write(w, apierr.New(http.StatusConflict, apierr.TypeInvalidRequest, "name_taken", "That name is taken."))
	case errors.Is(err, orgs.ErrBadRequest):
		apierr.Write(w, apierr.BadRequest(err.Error()))
	default:
		apierr.Write(w, apierr.New(http.StatusServiceUnavailable, apierr.TypeServer, "database_error", "The database could not be reached."))
	}
}
