// Package export sends request records to external stores. ClickHouse is
// the first: an optional analytics copy next to Postgres, which stays the
// system of record (budgets and the console read Postgres).
package export

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/drk1rd/roundhouse/internal/secret"
	"github.com/drk1rd/roundhouse/internal/usage"
)

// ClickHouseConfig points at a ClickHouse HTTP endpoint.
type ClickHouseConfig struct {
	URL      string // e.g. http://clickhouse:8123
	Database string
	Table    string
	User     string
	Password secret.Secret
}

// ClickHouse is a usage.Sink that batches records into ClickHouse. It never
// blocks a request: when its queue is full, records are dropped and counted
// (Postgres still has them).
type ClickHouse struct {
	cfg    ClickHouseConfig
	client *http.Client
	log    *slog.Logger
	ch     chan *usage.Record

	Written, Dropped, FailedBatches atomic.Int64
}

var ident = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// NewClickHouse validates the config.
func NewClickHouse(cfg ClickHouseConfig, log *slog.Logger) (*ClickHouse, error) {
	if !ident.MatchString(cfg.Database) || !ident.MatchString(cfg.Table) {
		return nil, fmt.Errorf("clickhouse: database and table must be plain identifiers")
	}
	if _, err := url.Parse(cfg.URL); err != nil {
		return nil, fmt.Errorf("clickhouse: invalid url")
	}
	return &ClickHouse{cfg: cfg, client: &http.Client{Timeout: 30 * time.Second}, log: log, ch: make(chan *usage.Record, 10000)}, nil
}

// Record implements usage.Sink.
func (c *ClickHouse) Record(r *usage.Record) {
	select {
	case c.ch <- r:
	default:
		c.Dropped.Add(1)
	}
}

func (c *ClickHouse) table() string { return c.cfg.Database + "." + c.cfg.Table }

// DDL is the table Roundhouse creates if it doesn't exist.
func (c *ClickHouse) DDL() string {
	return `CREATE TABLE IF NOT EXISTS ` + c.table() + ` (
  id UUID,
  created_at DateTime64(3, 'UTC'),
  trace_id String,
  virtual_key LowCardinality(String),
  tags Map(String, String),
  requested_model LowCardinality(String),
  route LowCardinality(String),
  endpoint LowCardinality(String),
  provider LowCardinality(String),
  upstream_model LowCardinality(String),
  provider_key LowCardinality(String),
  attempts UInt16,
  fallback_chain String,
  status LowCardinality(String),
  http_status UInt16,
  error_class LowCardinality(String),
  error_message String,
  stream Bool,
  cache_hit Bool,
  ttft_ms Nullable(Float32),
  latency_ms Float32,
  prompt_tokens UInt32,
  completion_tokens UInt32,
  cached_tokens UInt32,
  reasoning_tokens UInt32,
  cost_usd Nullable(Float64),
  cost_source LowCardinality(String),
  client_ip String,
  user_agent String
) ENGINE = MergeTree
PARTITION BY toYYYYMM(created_at)
ORDER BY (virtual_key, created_at)`
}

// Run creates the table (retrying until ClickHouse answers), then writes
// batches every second or 1000 records until ctx ends.
func (c *ClickHouse) Run(ctx context.Context) {
	for attempt := 0; ; attempt++ {
		err := c.exec(ctx, c.DDL(), nil)
		if err == nil {
			break
		}
		c.log.Warn("clickhouse not ready; retrying", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(min(time.Duration(attempt+1)*5*time.Second, time.Minute)):
		}
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	batch := make([]*usage.Record, 0, 1000)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		if err := c.write(ctx, batch); err != nil {
			c.FailedBatches.Add(1)
			c.Dropped.Add(int64(len(batch)))
			c.log.Error("clickhouse batch failed; dropped (still in Postgres)", "rows", len(batch), "err", err)
		} else {
			c.Written.Add(int64(len(batch)))
		}
		batch = batch[:0]
	}
	for {
		select {
		case <-ctx.Done():
			flush()
			return
		case r := <-c.ch:
			batch = append(batch, r)
			if len(batch) >= 1000 {
				flush()
			}
		case <-tick.C:
			flush()
		}
	}
}

type row struct {
	ID               string            `json:"id"`
	CreatedAt        string            `json:"created_at"`
	TraceID          string            `json:"trace_id"`
	VirtualKey       string            `json:"virtual_key"`
	Tags             map[string]string `json:"tags"`
	RequestedModel   string            `json:"requested_model"`
	Route            string            `json:"route"`
	Endpoint         string            `json:"endpoint"`
	Provider         string            `json:"provider"`
	UpstreamModel    string            `json:"upstream_model"`
	ProviderKey      string            `json:"provider_key"`
	Attempts         int               `json:"attempts"`
	FallbackChain    string            `json:"fallback_chain"`
	Status           string            `json:"status"`
	HTTPStatus       int               `json:"http_status"`
	ErrorClass       string            `json:"error_class"`
	ErrorMessage     string            `json:"error_message"`
	Stream           bool              `json:"stream"`
	CacheHit         bool              `json:"cache_hit"`
	TTFTMS           *float64          `json:"ttft_ms"`
	LatencyMS        float64           `json:"latency_ms"`
	PromptTokens     int64             `json:"prompt_tokens"`
	CompletionTokens int64             `json:"completion_tokens"`
	CachedTokens     int64             `json:"cached_tokens"`
	ReasoningTokens  int64             `json:"reasoning_tokens"`
	CostUSD          *float64          `json:"cost_usd"`
	CostSource       string            `json:"cost_source"`
	ClientIP         string            `json:"client_ip"`
	UserAgent        string            `json:"user_agent"`
}

func toRow(r *usage.Record) row {
	chain, _ := json.Marshal(r.Attempts)
	tags := r.Tags
	if tags == nil {
		tags = map[string]string{}
	}
	out := row{
		ID: r.ID, CreatedAt: r.CreatedAt.UTC().Format("2006-01-02 15:04:05.000"), TraceID: r.TraceID,
		VirtualKey: r.VirtualKey, Tags: tags, RequestedModel: r.RequestedModel, Route: r.Route,
		Endpoint: r.Endpoint, Provider: r.Provider, UpstreamModel: r.UpstreamModel, ProviderKey: r.ProviderKey,
		Attempts: r.Calls, FallbackChain: string(chain), Status: string(r.Status), HTTPStatus: r.HTTPStatus,
		ErrorClass: r.ErrorClass, ErrorMessage: r.ErrorMessage, Stream: r.Stream, CacheHit: r.CacheHit,
		LatencyMS: float64(r.Latency.Microseconds()) / 1000, PromptTokens: r.PromptTokens,
		CompletionTokens: r.CompletionTokens, CachedTokens: r.CachedTokens, ReasoningTokens: r.ReasoningTokens,
		CostSource: r.CostSource, ClientIP: r.ClientIP, UserAgent: r.UserAgent,
	}
	if out.Endpoint == "" {
		out.Endpoint = "chat"
	}
	if r.Stream && r.TTFT > 0 {
		v := float64(r.TTFT.Microseconds()) / 1000
		out.TTFTMS = &v
	}
	if r.CostSource != "" {
		v := r.CostUSD
		out.CostUSD = &v
	}
	return out
}

func (c *ClickHouse) write(ctx context.Context, batch []*usage.Record) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, r := range batch {
		if err := enc.Encode(toRow(r)); err != nil {
			return err
		}
	}
	var err error
	for i, wait := range []time.Duration{0, time.Second, 3 * time.Second} {
		if i > 0 {
			time.Sleep(wait)
		}
		if err = c.exec(ctx, "INSERT INTO "+c.table()+" FORMAT JSONEachRow", buf.Bytes()); err == nil {
			return nil
		}
	}
	return err
}

// exec runs one statement; data, if any, is sent as the request body.
func (c *ClickHouse) exec(ctx context.Context, query string, data []byte) error {
	u := strings.TrimRight(c.cfg.URL, "/") + "/?query=" + url.QueryEscape(query)
	var body io.Reader = strings.NewReader("")
	if data != nil {
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, body)
	if err != nil {
		return err
	}
	if c.cfg.User != "" {
		req.Header.Set("X-ClickHouse-User", c.cfg.User)
		req.Header.Set("X-ClickHouse-Key", c.cfg.Password.Reveal())
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("clickhouse: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}
