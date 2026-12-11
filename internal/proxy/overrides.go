package proxy

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/router"
)

// overrides are per-request routing choices, allowed only for keys with
// allow_overrides.
type overrides struct {
	pin        *router.Target // X-Gateway-Route: use exactly this target
	noFallback bool           // X-Gateway-No-Fallback: first target only
}

func (o overrides) set() bool { return o.pin != nil || o.noFallback }

// apply narrows the ordered targets.
func (o overrides) apply(order []router.Target) []router.Target {
	if o.pin != nil {
		return []router.Target{*o.pin}
	}
	if o.noFallback && len(order) > 1 {
		return order[:1]
	}
	return order
}

// routingOverrides reads X-Gateway-Route ("provider/model", one of the
// model's configured targets) and X-Gateway-No-Fallback ("true").
func routingOverrides(r *http.Request, key *auth.Key, route *router.Route) (overrides, *apierr.Error) {
	var o overrides
	pin := strings.TrimSpace(r.Header.Get("X-Gateway-Route"))
	nf := strings.TrimSpace(r.Header.Get("X-Gateway-No-Fallback"))
	if pin == "" && nf == "" {
		return o, nil
	}
	if !key.AllowOverrides {
		return o, apierr.New(http.StatusForbidden, apierr.TypePermission, "overrides_not_allowed",
			"This API key may not override routing. Set allow_overrides on the key to use X-Gateway-Route or X-Gateway-No-Fallback.")
	}
	if nf != "" {
		b, err := strconv.ParseBool(nf)
		if err != nil {
			return o, apierr.BadRequest("X-Gateway-No-Fallback must be true or false.")
		}
		o.noFallback = b
	}
	if pin != "" {
		var options []string
		for _, t := range route.Targets {
			id := t.Upstream.Name() + "/" + t.Model
			options = append(options, id)
			if id == pin {
				t := t
				o.pin = &t
			}
		}
		if o.pin == nil {
			return o, apierr.BadRequest("X-Gateway-Route " + strconv.Quote(pin) + " is not a target of this model. Targets: " + strings.Join(options, ", ") + ".")
		}
	}
	return o, nil
}
