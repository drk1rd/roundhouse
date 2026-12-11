// Package usage describes the record kept for every request and where it goes.
//
// In M0 records go to the log. M2 adds the Postgres batch writer behind the
// same Sink interface; the request path never waits on storage.
package usage

import (
	"context"
	"log/slog"
	"time"
)

// Status is how a request ended.
type Status string

const (
	StatusOK        Status = "ok"
	StatusError     Status = "error"
	StatusPartial   Status = "partial"   // stream started, then failed
	StatusCancelled Status = "cancelled" // client went away
)

// Attempt is one try against one target.
type Attempt struct {
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	Key       string `json:"key,omitempty"` // key label, never the secret
	Status    int    `json:"status,omitempty"`
	Class     string `json:"class,omitempty"`
	LatencyMS int64  `json:"latency_ms"`
	// Skipped is set (and nothing was sent) when the router passed over
	// this target: circuit_open, context_window or no_key_available.
	Skipped string `json:"skipped,omitempty"`
}

// Record is one finished request.
type Record struct {
	ID             string
	TraceID        string
	CreatedAt      time.Time
	VirtualKey     string
	Tags           map[string]string
	RequestedModel string
	Route          string // the alias that matched, e.g. "smart" or "openrouter/*"
	Endpoint       string // chat | embeddings | messages | responses
	Provider       string
	UpstreamModel  string
	ProviderKey    string
	Attempts       []Attempt // every attempt and skipped target, in order
	Calls          int       // upstream calls actually made

	Status       Status
	HTTPStatus   int
	ErrorClass   string
	ErrorMessage string

	Stream     bool
	TTFT       time.Duration
	Latency    time.Duration
	FinishSeen bool

	PromptTokens     int64
	CompletionTokens int64
	CachedTokens     int64
	ReasoningTokens  int64
	CostUSD          float64
	CostSource       string // provider | catalog | estimate | ""

	ClientIP  string
	UserAgent string
	CacheHit  bool // served from the response cache, no upstream call

	// Payload holds the request and response bodies when payload logging
	// applies to this request; nil otherwise.
	Payload *Payload `json:",omitempty"`
}

// Payload is a stored request and response. Bodies are cut at the
// configured size; streams are stored as the SSE text sent to the client.
type Payload struct {
	Request           []byte
	Response          []byte
	RequestTruncated  bool
	ResponseTruncated bool
}

// FellBack reports whether the request needed anything other than its
// first choice: a skipped target, a second key or a retry.
func (r *Record) FellBack() bool { return len(r.Attempts) > 1 }

// Sink receives finished records. Record must not block.
type Sink interface {
	Record(*Record)
}

// Multi sends each record to several sinks.
type Multi []Sink

func (m Multi) Record(r *Record) {
	for _, s := range m {
		s.Record(r)
	}
}

// LogSink writes each record as one structured log line.
type LogSink struct{ Log *slog.Logger }

func (s LogSink) Record(r *Record) {
	attrs := []slog.Attr{
		slog.String("request_id", r.ID),
		slog.String("key", r.VirtualKey),
		slog.String("model", r.RequestedModel),
		slog.String("provider", r.Provider),
		slog.String("upstream_model", r.UpstreamModel),
		slog.String("provider_key", r.ProviderKey),
		slog.String("status", string(r.Status)),
		slog.Int("http_status", r.HTTPStatus),
		slog.Bool("stream", r.Stream),
		slog.Int("attempts", r.Calls),
		slog.Any("attempt_chain", r.Attempts),
		slog.Float64("latency_ms", ms(r.Latency)),
		slog.Int64("prompt_tokens", r.PromptTokens),
		slog.Int64("completion_tokens", r.CompletionTokens),
	}
	if r.Stream {
		attrs = append(attrs, slog.Float64("ttft_ms", ms(r.TTFT)))
	}
	if r.CachedTokens > 0 {
		attrs = append(attrs, slog.Int64("cached_tokens", r.CachedTokens))
	}
	if r.ReasoningTokens > 0 {
		attrs = append(attrs, slog.Int64("reasoning_tokens", r.ReasoningTokens))
	}
	if r.CostSource != "" {
		attrs = append(attrs, slog.Float64("cost_usd", r.CostUSD), slog.String("cost_source", r.CostSource))
	}
	if len(r.Tags) > 0 {
		attrs = append(attrs, slog.Any("tags", r.Tags))
	}
	if r.TraceID != "" {
		attrs = append(attrs, slog.String("trace_id", r.TraceID))
	}
	level := slog.LevelInfo
	if r.Status != StatusOK {
		attrs = append(attrs, slog.String("error_class", r.ErrorClass), slog.String("error", r.ErrorMessage))
		if r.Status != StatusCancelled {
			level = slog.LevelWarn
		}
	}
	s.Log.LogAttrs(context.Background(), level, "request", attrs...)
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
