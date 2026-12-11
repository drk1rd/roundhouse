package proxy

import (
	"bytes"
	"context"
	"math/rand/v2"
	"net/http"
	"time"

	"github.com/tidwall/sjson"

	"github.com/drk1rd/roundhouse/internal/reqctx"
	"github.com/drk1rd/roundhouse/internal/router"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// maybeShadow sends a copy of a successful request to the model's shadow
// model in the background. The copy is not streamed, its answer is
// discarded, and it is recorded under the same application with the tags
// shadow=<model> and shadow_of=<request id>, so the two can be compared in
// usage reports (cost, latency, errors) and by feedback.
func (h *Handler) maybeShadow(r *http.Request, o op, route *router.Route, rec *usage.Record, body []byte) {
	sh := route.Model.Shadow
	if sh == nil || rec.Status != usage.StatusOK || reqctx.From(r.Context()).Internal {
		return
	}
	if rand.Float64()*100 >= sh.Percent { //nolint:gosec // traffic sampling, not security
		return
	}
	copyBody, _ := sjson.SetBytes(body, "model", sh.Model)
	if o.streams() {
		copyBody, _ = sjson.DeleteBytes(copyBody, "stream")
		copyBody, _ = sjson.DeleteBytes(copyBody, "stream_options")
	}
	info := reqctx.From(r.Context())
	tags := make(map[string]string, len(rec.Tags)+2)
	for k, v := range rec.Tags {
		tags[k] = v
	}
	tags["shadow"], tags["shadow_of"] = sh.Model, rec.ID
	sub := &reqctx.Info{ID: reqctx.NewID(), TraceID: info.TraceID, Key: info.Key, Tags: tags, Internal: true}
	path := r.URL.Path // an in-process call to this gateway's own handler, never a network request
	remote := r.RemoteAddr
	base := reqctx.With(context.WithoutCancel(r.Context()), sub)
	go func() {
		ctx, cancel := context.WithTimeout(base, route.Model.Timeouts.Total.D())
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(copyBody)) //nolint:gosec // in-process: served by h.serve below, not sent anywhere
		if err != nil {
			return
		}
		req.RemoteAddr = remote
		req.Header = http.Header{"User-Agent": {"roundhouse-shadow"}}
		start := time.Now()
		h.serve(&bufferWriter{header: http.Header{}, status: http.StatusOK}, req, o)
		h.Log.Debug("shadow request done", "model", sh.Model, "of", rec.ID, "took", time.Since(start))
	}()
}
