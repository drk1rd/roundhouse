// Package semcache is the semantic response cache: an answer is reused for a
// later prompt whose embedding is close enough (cosine similarity at least
// the model's threshold). Vectors are searched in memory; entries are kept
// in Postgres so they survive restarts and are shared by every instance.
package semcache

import (
	"context"
	"encoding/binary"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Entry is a cached answer.
type Entry struct {
	ID            int64
	Vec           []float32 // unit length
	Body          []byte
	Provider      string
	UpstreamModel string
	CreatedAt     time.Time
	ExpiresAt     time.Time
}

// Index holds entries per scope (model and application, or model only).
type Index struct {
	DB  *pgxpool.Pool // nil: memory only
	Log *slog.Logger
	// MaxPerScope bounds memory; the oldest entries go first. Default 5000.
	MaxPerScope int

	mu     sync.RWMutex
	scopes map[string][]*Entry
	lastID int64
}

// Normalize scales v to unit length in place and returns it.
func Normalize(v []float32) []float32 {
	var s float64
	for _, x := range v {
		s += float64(x) * float64(x)
	}
	if s == 0 {
		return v
	}
	n := float32(1 / math.Sqrt(s))
	for i := range v {
		v[i] *= n
	}
	return v
}

func dot(a, b []float32) float64 {
	if len(a) != len(b) {
		return -1
	}
	var s float32
	for i := range a {
		s += a[i] * b[i]
	}
	return float64(s)
}

// Search returns the closest live entry in scope with similarity at least
// threshold. vec must be unit length.
func (x *Index) Search(scope string, vec []float32, threshold float64, now time.Time) (*Entry, float64) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var best *Entry
	bestSim := threshold
	for _, e := range x.scopes[scope] {
		if now.After(e.ExpiresAt) {
			continue
		}
		if s := dot(vec, e.Vec); s >= bestSim {
			best, bestSim = e, s
		}
	}
	if best == nil {
		return nil, 0
	}
	return best, bestSim
}

func (x *Index) add(scope string, e *Entry) {
	if x.scopes == nil {
		x.scopes = map[string][]*Entry{}
	}
	max := x.MaxPerScope
	if max <= 0 {
		max = 5000
	}
	list := append(x.scopes[scope], e)
	if len(list) > max {
		list = append([]*Entry(nil), list[len(list)-max:]...)
	}
	x.scopes[scope] = list
	if e.ID > x.lastID {
		x.lastID = e.ID
	}
}

// Add stores an answer for scope.
func (x *Index) Add(ctx context.Context, scope string, e *Entry) {
	if x.DB != nil {
		err := x.DB.QueryRow(ctx, `INSERT INTO semantic_cache (scope, embedding, body, provider, upstream_model, created_at, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`, scope, encode(e.Vec), e.Body, e.Provider, e.UpstreamModel, e.CreatedAt, e.ExpiresAt).Scan(&e.ID)
		if err != nil && x.Log != nil {
			x.Log.Warn("semantic cache: storing an entry failed; keeping it in memory", "err", err)
		}
	}
	x.mu.Lock()
	x.add(scope, e)
	x.mu.Unlock()
}

// Sync loads entries added since the last sync (by other instances, or
// before a restart) and drops expired ones.
func (x *Index) Sync(ctx context.Context, now time.Time) error {
	x.mu.Lock()
	for s, list := range x.scopes {
		kept := list[:0]
		for _, e := range list {
			if now.Before(e.ExpiresAt) {
				kept = append(kept, e)
			}
		}
		x.scopes[s] = kept
	}
	after := x.lastID
	x.mu.Unlock()
	if x.DB == nil {
		return nil
	}
	if _, err := x.DB.Exec(ctx, `DELETE FROM semantic_cache WHERE expires_at < $1`, now); err != nil {
		return err
	}
	rows, err := x.DB.Query(ctx, `SELECT id, scope, embedding, body, provider, upstream_model, created_at, expires_at
		FROM semantic_cache WHERE id > $1 AND expires_at > $2 ORDER BY id LIMIT 20000`, after, now)
	if err != nil {
		return err
	}
	type row struct {
		scope string
		e     *Entry
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		e := &Entry{}
		var scope string
		var emb []byte
		err := r.Scan(&e.ID, &scope, &emb, &e.Body, &e.Provider, &e.UpstreamModel, &e.CreatedAt, &e.ExpiresAt)
		e.Vec = decode(emb)
		return row{scope, e}, err
	})
	if err != nil {
		return err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, r := range list {
		if r.e.ID > x.lastID {
			x.add(r.scope, r.e)
		}
	}
	return nil
}

// Run syncs every interval until ctx ends.
func (x *Index) Run(ctx context.Context, every time.Duration) {
	for {
		if err := x.Sync(ctx, time.Now()); err != nil && ctx.Err() == nil && x.Log != nil {
			x.Log.Debug("semantic cache sync failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// Len counts entries in memory.
func (x *Index) Len() int {
	x.mu.RLock()
	defer x.mu.RUnlock()
	n := 0
	for _, l := range x.scopes {
		n += len(l)
	}
	return n
}

func encode(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	return b
}

func decode(b []byte) []float32 {
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v
}
