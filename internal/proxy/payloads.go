package proxy

import (
	"net/http"

	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// PayloadPolicy decides which requests have their bodies stored.
type PayloadPolicy struct {
	MaxBytes int
	Models   []string // alias globs; empty = all
	Keys     []string // key name globs; empty = all
}

func (p *PayloadPolicy) applies(key, alias string) bool {
	return p != nil && globMatch(p.Models, alias) && globMatch(p.Keys, key)
}

// Applies reports whether bodies are stored for this application and
// route, and the size cap.
func (p *PayloadPolicy) Applies(key, alias string) (bool, int) {
	if !p.applies(key, alias) {
		return false, 0
	}
	return true, p.MaxBytes
}

func globMatch(globs []string, s string) bool {
	if len(globs) == 0 {
		return true
	}
	for _, g := range globs {
		if auth.Match(g, s) {
			return true
		}
	}
	return false
}

// capped copies b, cut at max bytes.
func capped(b []byte, max int) ([]byte, bool) {
	if len(b) > max {
		return append([]byte(nil), b[:max]...), true
	}
	return append([]byte(nil), b...), false
}

// captureWriter passes everything to the client and keeps a copy of the
// first max bytes of the response body.
type captureWriter struct {
	http.ResponseWriter
	max       int
	buf       []byte
	truncated bool
}

func (c *captureWriter) Write(b []byte) (int, error) {
	room := c.max - len(c.buf)
	if len(b) > room {
		c.truncated = true
	}
	if room > 0 {
		c.buf = append(c.buf, b[:min(room, len(b))]...)
	}
	return c.ResponseWriter.Write(b)
}

// Flush and Unwrap keep streaming working through the wrapper.
func (c *captureWriter) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (c *captureWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// record attaches the captured response, if any, and hands rec to the sink.
func (h *Handler) record(w http.ResponseWriter, rec *usage.Record) {
	if c, ok := w.(*captureWriter); ok && rec.Payload != nil {
		rec.Payload.Response = c.buf
		rec.Payload.ResponseTruncated = c.truncated
	}
	h.Sink.Record(rec)
}
