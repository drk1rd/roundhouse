// Package reqctx carries per-request facts (id, caller) through the context.
package reqctx

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"time"

	"github.com/drk1rd/roundhouse/internal/auth"
)

// Info is set by the server middleware.
type Info struct {
	ID      string // our UUIDv7
	TraceID string // the client's X-Request-Id, if trusted
	Key     *auth.Key
	Tags    map[string]string
	// AnthropicBeta is the client's anthropic-beta header, forwarded to
	// Anthropic upstreams on /v1/messages.
	AnthropicBeta string
	// Internal marks a call the gateway makes for itself (an embedding for
	// the semantic cache): the application's model allow-list does not
	// apply.
	Internal bool
}

type ctxKey struct{}

// With stores info in ctx.
func With(ctx context.Context, info *Info) context.Context {
	return context.WithValue(ctx, ctxKey{}, info)
}

// From returns the Info in ctx. It never returns nil.
func From(ctx context.Context) *Info {
	if v, ok := ctx.Value(ctxKey{}).(*Info); ok {
		return v
	}
	return &Info{}
}

// NewID returns a UUIDv7: time-ordered, so ids sort by creation.
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	ms := uint64(time.Now().UnixMilli())
	var t [8]byte
	binary.BigEndian.PutUint64(t[:], ms)
	copy(b[0:6], t[2:8])
	b[6] = 0x70 | (b[6] & 0x0f) // version 7
	b[8] = 0x80 | (b[8] & 0x3f) // RFC 4122 variant
	var s [36]byte
	hex.Encode(s[0:8], b[0:4])
	s[8] = '-'
	hex.Encode(s[9:13], b[4:6])
	s[13] = '-'
	hex.Encode(s[14:18], b[6:8])
	s[18] = '-'
	hex.Encode(s[19:23], b[8:10])
	s[23] = '-'
	hex.Encode(s[24:36], b[10:16])
	return string(s[:])
}
