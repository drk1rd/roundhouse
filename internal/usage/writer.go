package usage

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// WriterConfig tunes the Postgres writer.
type WriterConfig struct {
	QueueSize     int           // records buffered in memory
	BatchSize     int           // rows per COPY
	FlushInterval time.Duration // flush at least this often
	SpillDir      string        // where records go when the DB or queue can't take them
}

// Writer stores records in Postgres without ever blocking the request path.
//
// Records go into a bounded queue. One goroutine writes them in batches with
// COPY. If the queue is full, or a batch still fails after retries, the
// records are appended to a spill file on local disk and written later, so
// nothing is silently lost. Writes are idempotent (keyed by request id), so
// a batch that is replayed twice is only counted once.
type Writer struct {
	db  *pgxpool.Pool
	cfg WriterConfig
	log *slog.Logger

	ch      chan *Record
	stop    chan struct{}
	done    chan struct{}
	closed  atomic.Bool
	started atomic.Bool

	spillMu   sync.Mutex
	spillCur  *os.File
	spillName string // file spillCur writes to; never replayed while open
	spillSeq  int

	Written, Spilled, Replayed, FailedBatches, Lost atomic.Int64
}

// NewWriter prepares a writer. Call Start to begin writing.
func NewWriter(db *pgxpool.Pool, cfg WriterConfig, log *slog.Logger) (*Writer, error) {
	if err := os.MkdirAll(cfg.SpillDir, 0o700); err != nil {
		return nil, fmt.Errorf("usage: spill dir: %w", err)
	}
	return &Writer{
		db: db, cfg: cfg, log: log,
		ch:   make(chan *Record, cfg.QueueSize),
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}, nil
}

// QueueDepth is the number of records waiting to be written.
func (w *Writer) QueueDepth() int { return len(w.ch) }

// Record queues r. It never blocks: if the queue is full, r is spilled.
func (w *Writer) Record(r *Record) {
	if w.closed.Load() {
		w.spill([]*Record{r})
		return
	}
	select {
	case w.ch <- r:
	default:
		w.spill([]*Record{r})
	}
}

// Start runs the writer until Close. Until it is called, records wait in the
// queue (and spill once it is full).
func (w *Writer) Start() {
	if !w.started.Swap(true) {
		go w.run()
	}
}

// Close flushes what is queued, spilling anything that can't be written
// before ctx ends.
func (w *Writer) Close(ctx context.Context) {
	if w.closed.Swap(true) {
		return
	}
	close(w.stop)
	if w.started.Load() {
		select {
		case <-w.done:
		case <-ctx.Done():
			w.log.Warn("usage writer did not finish before shutdown; remaining records spill")
		}
	}
	// Anything still queued goes to disk.
	var rest []*Record
	for {
		select {
		case r := <-w.ch:
			rest = append(rest, r)
		default:
			w.spill(rest)
			w.closeSpill()
			return
		}
	}
}

func (w *Writer) run() {
	defer close(w.done)
	flush := time.NewTicker(w.cfg.FlushInterval)
	defer flush.Stop()
	replay := time.NewTicker(30 * time.Second)
	defer replay.Stop()
	ctx := context.Background()
	batch := make([]*Record, 0, w.cfg.BatchSize)
	write := func() {
		if len(batch) > 0 {
			w.writeOrSpill(ctx, batch)
			batch = batch[:0]
		}
	}

	w.replaySpill(ctx)
	for {
		select {
		case r := <-w.ch:
			batch = append(batch, r)
			if len(batch) >= w.cfg.BatchSize {
				write()
			}
		case <-flush.C:
			write()
		case <-replay.C:
			w.replaySpill(ctx)
		case <-w.stop:
			for {
				select {
				case r := <-w.ch:
					batch = append(batch, r)
					if len(batch) >= w.cfg.BatchSize {
						write()
					}
				default:
					write()
					return
				}
			}
		}
	}
}

// writeOrSpill tries a batch a few times, then spills it.
func (w *Writer) writeOrSpill(ctx context.Context, batch []*Record) {
	var err error
	for i, wait := range []time.Duration{0, 200 * time.Millisecond, time.Second} {
		if i > 0 {
			time.Sleep(wait)
		}
		wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err = w.write(wctx, batch)
		cancel()
		if err == nil {
			w.Written.Add(int64(len(batch)))
			return
		}
	}
	w.FailedBatches.Add(1)
	w.log.Error("usage batch write failed; spilling to disk", "rows", len(batch), "err", err)
	w.spill(batch)
}

var columns = []string{
	"id", "created_at", "trace_id", "virtual_key", "tags", "requested_model", "route",
	"provider", "upstream_model", "provider_key", "attempts", "fallback_chain",
	"status", "http_status", "error_class", "error_message", "stream", "ttft_ms",
	"latency_ms", "prompt_tokens", "completion_tokens", "cached_tokens",
	"reasoning_tokens", "cost_usd", "cost_source", "client_ip", "user_agent", "endpoint", "cache_hit",
}

// insertAndRollUp moves the staged batch into requests, skipping ids that
// are already there, and adds exactly the inserted rows to the rollups.
const insertAndRollUp = `
WITH ins AS (
	INSERT INTO requests (` + "%[1]s" + `)
	SELECT ` + "%[1]s" + ` FROM rh_batch
	ON CONFLICT DO NOTHING
	RETURNING *
), hourly AS (
	INSERT INTO usage_hourly AS u (hour, virtual_key, requested_model, provider, upstream_model,
		requests, errors, fallbacks, stream_requests, prompt_tokens, completion_tokens,
		cached_tokens, reasoning_tokens, cost_usd, latency_ms_sum, ttft_ms_sum, cache_hits)
	SELECT date_trunc('hour', created_at), virtual_key, requested_model, provider, upstream_model,
		count(*),
		count(*) FILTER (WHERE status IN ('error', 'partial')),
		count(*) FILTER (WHERE jsonb_array_length(fallback_chain) > 1),
		count(*) FILTER (WHERE stream),
		sum(prompt_tokens), sum(completion_tokens), sum(cached_tokens), sum(reasoning_tokens),
		coalesce(sum(cost_usd), 0), sum(latency_ms), coalesce(sum(ttft_ms), 0),
		count(*) FILTER (WHERE cache_hit)
	FROM ins GROUP BY 1, 2, 3, 4, 5
	ON CONFLICT (hour, virtual_key, requested_model, provider, upstream_model) DO UPDATE SET
		requests = u.requests + EXCLUDED.requests,
		errors = u.errors + EXCLUDED.errors,
		fallbacks = u.fallbacks + EXCLUDED.fallbacks,
		stream_requests = u.stream_requests + EXCLUDED.stream_requests,
		prompt_tokens = u.prompt_tokens + EXCLUDED.prompt_tokens,
		completion_tokens = u.completion_tokens + EXCLUDED.completion_tokens,
		cached_tokens = u.cached_tokens + EXCLUDED.cached_tokens,
		reasoning_tokens = u.reasoning_tokens + EXCLUDED.reasoning_tokens,
		cost_usd = u.cost_usd + EXCLUDED.cost_usd,
		latency_ms_sum = u.latency_ms_sum + EXCLUDED.latency_ms_sum,
		ttft_ms_sum = u.ttft_ms_sum + EXCLUDED.ttft_ms_sum,
		cache_hits = u.cache_hits + EXCLUDED.cache_hits
)
INSERT INTO usage_hourly_tags AS t (hour, tag_key, tag_value, virtual_key,
	requests, errors, prompt_tokens, completion_tokens, cost_usd)
SELECT date_trunc('hour', ins.created_at), kv.key, kv.value, ins.virtual_key,
	count(*), count(*) FILTER (WHERE status IN ('error', 'partial')),
	sum(prompt_tokens), sum(completion_tokens), coalesce(sum(cost_usd), 0)
FROM ins, jsonb_each_text(ins.tags) AS kv
GROUP BY 1, 2, 3, 4
ON CONFLICT (hour, tag_key, tag_value, virtual_key) DO UPDATE SET
	requests = t.requests + EXCLUDED.requests,
	errors = t.errors + EXCLUDED.errors,
	prompt_tokens = t.prompt_tokens + EXCLUDED.prompt_tokens,
	completion_tokens = t.completion_tokens + EXCLUDED.completion_tokens,
	cost_usd = t.cost_usd + EXCLUDED.cost_usd`

var insertSQL = fmt.Sprintf(insertAndRollUp, strings.Join(columns, ", "))

func (w *Writer) write(ctx context.Context, batch []*Record) error {
	return pgx.BeginFunc(ctx, w.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "CREATE TEMP TABLE rh_batch (LIKE requests INCLUDING DEFAULTS) ON COMMIT DROP"); err != nil {
			return err
		}
		rows := make([][]any, 0, len(batch))
		for _, r := range batch {
			row, err := toRow(r)
			if err != nil {
				w.log.Error("usage record skipped: bad id", "id", r.ID, "err", err)
				w.Lost.Add(1)
				continue
			}
			rows = append(rows, row)
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"rh_batch"}, columns, pgx.CopyFromRows(rows)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, insertSQL); err != nil {
			return err
		}
		return writePayloads(ctx, tx, batch)
	})
}

// writePayloads stores request and response bodies for the records that
// carry them. Replays are idempotent: an id already stored is skipped.
func writePayloads(ctx context.Context, tx pgx.Tx, batch []*Record) error {
	var b pgx.Batch
	for _, r := range batch {
		if r.Payload == nil {
			continue
		}
		id, err := parseUUID(r.ID)
		if err != nil {
			continue
		}
		b.Queue(`INSERT INTO request_payloads (request_id, created_at, request, response, request_truncated, response_truncated)
			VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING`,
			id, r.CreatedAt, pgText(r.Payload.Request), pgText(r.Payload.Response),
			r.Payload.RequestTruncated, r.Payload.ResponseTruncated)
	}
	if b.Len() == 0 {
		return nil
	}
	return tx.SendBatch(ctx, &b).Close()
}

// pgText makes bytes safe for a text column: Postgres text cannot hold NUL,
// and a body cut mid-character must still be valid UTF-8.
func pgText(b []byte) any {
	if b == nil {
		return nil
	}
	return strings.ToValidUTF8(strings.ReplaceAll(string(b), "\x00", ""), "")
}

func toRow(r *Record) ([]any, error) {
	id, err := parseUUID(r.ID)
	if err != nil {
		return nil, err
	}
	tags := r.Tags
	if tags == nil {
		tags = map[string]string{}
	}
	chain := r.Attempts
	if chain == nil {
		chain = []Attempt{}
	}
	var ttft, cost any
	if r.Stream && r.TTFT > 0 {
		ttft = float32(r.TTFT.Microseconds()) / 1000
	}
	if r.CostSource != "" {
		cost = r.CostUSD
	}
	return []any{
		id, r.CreatedAt, r.TraceID, r.VirtualKey, tags, r.RequestedModel, r.Route,
		r.Provider, r.UpstreamModel, r.ProviderKey, int16(min(r.Calls, 32767)), chain, //nolint:gosec // clamped
		string(r.Status), int16(r.HTTPStatus), r.ErrorClass, r.ErrorMessage, r.Stream, ttft, //nolint:gosec // HTTP status fits
		float32(r.Latency.Microseconds()) / 1000,
		int32(r.PromptTokens), int32(r.CompletionTokens), int32(r.CachedTokens), //nolint:gosec // token counts fit
		int32(r.ReasoningTokens), cost, r.CostSource, r.ClientIP, r.UserAgent, //nolint:gosec
		endpoint(r.Endpoint), r.CacheHit,
	}, nil
}

func endpoint(e string) string {
	if e == "" {
		return "chat"
	}
	return e
}

func parseUUID(s string) ([16]byte, error) {
	var u [16]byte
	h := strings.ReplaceAll(s, "-", "")
	if len(h) != 32 {
		return u, errors.New("not a uuid")
	}
	_, err := hex.Decode(u[:], []byte(h))
	return u, err
}

// --- spill files ------------------------------------------------------------

// spill appends records to the current spill file as JSON lines.
func (w *Writer) spill(recs []*Record) {
	if len(recs) == 0 {
		return
	}
	w.spillMu.Lock()
	defer w.spillMu.Unlock()
	if w.spillCur == nil {
		w.spillSeq++
		name := filepath.Join(w.cfg.SpillDir, fmt.Sprintf("spill-%d-%d-%d.jsonl", time.Now().UnixNano(), os.Getpid(), w.spillSeq))
		f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // our own spill dir
		if err != nil {
			w.Lost.Add(int64(len(recs)))
			w.log.Error("usage records lost: cannot open spill file", "rows", len(recs), "err", err)
			return
		}
		w.spillCur, w.spillName = f, name
	}
	bw := bufio.NewWriter(w.spillCur)
	enc := json.NewEncoder(bw)
	for _, r := range recs {
		if err := enc.Encode(r); err != nil {
			w.Lost.Add(1)
			continue
		}
	}
	if err := bw.Flush(); err != nil {
		w.Lost.Add(int64(len(recs)))
		w.log.Error("usage records lost: spill write failed", "rows", len(recs), "err", err)
		return
	}
	_ = w.spillCur.Sync()
	w.Spilled.Add(int64(len(recs)))
}

func (w *Writer) closeSpill() {
	w.spillMu.Lock()
	defer w.spillMu.Unlock()
	if w.spillCur != nil {
		_ = w.spillCur.Close()
		w.spillCur, w.spillName = nil, ""
	}
}

// replaySpill writes spill files back to Postgres, oldest first, deleting
// each one once all of it is stored. It stops at the first failure.
func (w *Writer) replaySpill(ctx context.Context) {
	w.closeSpill() // new spills go to a new file while we replay
	files, err := filepath.Glob(filepath.Join(w.cfg.SpillDir, "spill-*.jsonl"))
	if err != nil || len(files) == 0 {
		return
	}
	sort.Strings(files)
	for _, f := range files {
		w.spillMu.Lock()
		open := f == w.spillName
		w.spillMu.Unlock()
		if open { // opened by a spill after we started; next round
			continue
		}
		n, err := w.replayFile(ctx, f)
		if err != nil {
			w.log.Warn("spill replay paused", "file", filepath.Base(f), "err", err)
			return
		}
		_ = os.Remove(f)
		w.Replayed.Add(int64(n))
		w.log.Info("replayed spilled usage records", "file", filepath.Base(f), "rows", n)
	}
}

func (w *Writer) replayFile(ctx context.Context, path string) (int, error) {
	f, err := os.Open(path) //nolint:gosec // our own spill dir
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	var batch []*Record
	total := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := w.write(wctx, batch); err != nil {
			return err
		}
		total += len(batch)
		batch = batch[:0]
		return nil
	}
	for sc.Scan() {
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			w.Lost.Add(1)
			w.log.Error("corrupt spill line skipped", "file", filepath.Base(path), "err", err)
			continue
		}
		batch = append(batch, &r)
		if len(batch) >= w.cfg.BatchSize {
			if err := flush(); err != nil {
				return total, err
			}
		}
	}
	if err := sc.Err(); err != nil {
		return total, err
	}
	return total, flush()
}
