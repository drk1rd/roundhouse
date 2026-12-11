package proxy

import (
	"context"
	"net/http"

	"github.com/drk1rd/roundhouse/internal/apierr"
	"github.com/drk1rd/roundhouse/internal/provider"
	"github.com/drk1rd/roundhouse/internal/router"
	"github.com/drk1rd/roundhouse/internal/sse"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// op is one client-facing endpoint. Everything that depends on the wire
// format lives here; the attempt loop, commit point and timeouts in exec
// are shared.
type op interface {
	// name is the endpoint, recorded with usage (chat, embeddings, ...).
	name() string
	// streams reports whether the endpoint supports "stream": true.
	streams() bool
	// supported reports whether an upstream can serve this endpoint.
	// Targets that can't are skipped.
	supported(up router.Upstream) bool
	// prepare sets the upstream model (and anything else) in the body.
	prepare(body []byte, model string, stream bool) ([]byte, error)
	// call sends the request; a successful reply comes back in this
	// endpoint's client format.
	call(ctx context.Context, up router.Upstream, body []byte, stream bool, key int) (*provider.Response, error)
	// estimate guesses prompt tokens, for rate limits and routing.
	estimate(body []byte) int

	// bodyError finds an error reported inside a 2xx JSON body.
	bodyError(b []byte) *provider.Error
	// usage reads tokens and cost from a 2xx JSON body.
	usage(b []byte, rec *usage.Record)

	// firstError finds a failure in a stream's first event (still before
	// the commit point, so it can fail over).
	firstError(ev *sse.Event) *provider.Error
	// forward writes one stream event to the client; true ends the stream.
	forward(ex *exec, sw *sse.Writer, ev *sse.Event) bool
	// complete is called when the upstream stream ends without the
	// endpoint's end marker. It returns true (after writing any missing
	// terminator) if the reply was nevertheless complete.
	complete(ex *exec, sw *sse.Writer) bool
	// streamError writes a mid-stream failure event in the client format.
	streamError(sw *sse.Writer, e *apierr.Error) error
	// writeError writes an error response in the client format.
	writeError(w http.ResponseWriter, e *apierr.Error)
}
