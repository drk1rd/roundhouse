// Package cache stores complete model responses for exact-match reuse.
//
// Only successful, non-streaming responses are cached, and only for model
// aliases that turn caching on. Entries are keyed by a hash of the
// endpoint, the scope (by default the virtual key, so applications never
// see each other's answers) and the request body.
package cache

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"

	"github.com/tidwall/sjson"
)

// Entry is what is stored for a response.
type Entry struct {
	Body          json.RawMessage `json:"body"`
	Provider      string          `json:"provider"`
	UpstreamModel string          `json:"upstream_model"`
	CreatedAt     time.Time       `json:"created_at"`
}

// Store is a cache backend. Implementations must be safe for concurrent use
// and must not block for long: a slow cache only costs a miss.
type Store interface {
	Get(ctx context.Context, key string) (*Entry, bool)
	Set(ctx context.Context, key string, e *Entry, ttl time.Duration)
}

// Key hashes what makes two requests the same. Fields that don't change the
// answer (user ids, metadata, stream options) are removed first.
func Key(scope, endpoint string, body []byte) string {
	for _, f := range []string{"user", "metadata", "stream", "stream_options"} {
		if b, err := sjson.DeleteBytes(body, f); err == nil {
			body = b
		}
	}
	h := sha256.New()
	h.Write([]byte(scope))
	h.Write([]byte{0})
	h.Write([]byte(endpoint))
	h.Write([]byte{0})
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// Memory is an in-process LRU bounded by total bytes.
type Memory struct {
	mu       sync.Mutex
	max      int64
	used     int64
	ll       *list.List // front = most recently used
	m        map[string]*list.Element
	now      func() time.Time
	hits     int64
	misses   int64
	evicted  int64
	maxEntry int64
}

type item struct {
	key     string
	e       *Entry
	size    int64
	expires time.Time
}

// NewMemory returns a cache holding at most maxBytes, with entries no larger
// than maxEntry.
func NewMemory(maxBytes, maxEntry int64) *Memory {
	return &Memory{max: maxBytes, maxEntry: maxEntry, ll: list.New(), m: map[string]*list.Element{}, now: time.Now}
}

// Get returns a live entry.
func (c *Memory) Get(_ context.Context, key string) (*Entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.m[key]
	if !ok {
		c.misses++
		return nil, false
	}
	it := el.Value.(*item)
	if c.now().After(it.expires) {
		c.remove(el)
		c.misses++
		return nil, false
	}
	c.ll.MoveToFront(el)
	c.hits++
	return it.e, true
}

// Set stores an entry, evicting the least recently used ones to make room.
func (c *Memory) Set(_ context.Context, key string, e *Entry, ttl time.Duration) {
	size := int64(len(e.Body)) + int64(len(key)) + 128
	if size > c.maxEntry || size > c.max {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.m[key]; ok {
		c.remove(el)
	}
	for c.used+size > c.max && c.ll.Len() > 0 {
		c.remove(c.ll.Back())
		c.evicted++
	}
	c.m[key] = c.ll.PushFront(&item{key: key, e: e, size: size, expires: c.now().Add(ttl)})
	c.used += size
}

func (c *Memory) remove(el *list.Element) {
	it := el.Value.(*item)
	c.ll.Remove(el)
	delete(c.m, it.key)
	c.used -= it.size
}

// Stats is a snapshot for metrics.
type Stats struct {
	Entries               int
	Bytes                 int64
	Hits, Misses, Evicted int64
}

// Stats returns counters.
func (c *Memory) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Stats{Entries: c.ll.Len(), Bytes: c.used, Hits: c.hits, Misses: c.misses, Evicted: c.evicted}
}
