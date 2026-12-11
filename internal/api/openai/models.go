package openai

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/drk1rd/roundhouse/internal/reqctx"
)

var startedAt = time.Now().Unix()

type modelEntry struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

// Models handles GET /v1/models: the aliases this key may call. Wildcard
// aliases (e.g. "openrouter/*") accept any matching name and are not listed.
func (h *Handler) Models(w http.ResponseWriter, r *http.Request) {
	key := reqctx.From(r.Context()).Key
	data := []modelEntry{}
	for _, a := range h.Router.Aliases() {
		if key.AllowsModel(a) {
			data = append(data, modelEntry{ID: a, Object: "model", Created: startedAt, OwnedBy: "roundhouse"})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
}
