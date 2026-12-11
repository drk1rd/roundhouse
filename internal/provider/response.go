package provider

import (
	"io"
	"net/http"

	"github.com/drk1rd/roundhouse/internal/sse"
)

// EventStream yields SSE events. *sse.Reader is one; translators wrap one
// to turn a provider's stream into the client's format.
type EventStream interface {
	Next() (*sse.Event, error)
}

// Response is an upstream reply, already in the client's wire format when it
// succeeded. For a non-2xx status, Body holds the provider's raw error body
// (classified with FromResponse). For a 2xx non-stream reply, Body holds the
// JSON. For a 2xx stream, Events yields the events; Body must still be
// closed.
type Response struct {
	StatusCode int
	Header     http.Header
	Body       io.ReadCloser
	Events     EventStream
}

// OK reports a 2xx status.
func (r *Response) OK() bool { return r.StatusCode >= 200 && r.StatusCode <= 299 }

// FromHTTP wraps a plain HTTP response. For a successful stream, events are
// read from the body as SSE.
func FromHTTP(resp *http.Response, stream bool) *Response {
	r := &Response{StatusCode: resp.StatusCode, Header: resp.Header, Body: resp.Body}
	if stream && r.OK() {
		r.Events = sse.NewReader(resp.Body)
	}
	return r
}
