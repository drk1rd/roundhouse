// Package shared keeps state in Redis so several Roundhouse instances act as
// one: rate limits, budget spend, the response cache and key-change
// notices.
//
// Redis is never allowed to take the gateway down: if it is unreachable,
// rate limits let requests through, the cache misses and budgets fall back
// to each node's own counts. Every such failure is logged (rate-limited).
package shared

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/drk1rd/roundhouse/internal/cache"
	"github.com/drk1rd/roundhouse/internal/ratelimit"
)

// Client wraps one Redis connection pool.
type Client struct {
	rdb      *redis.Client
	prefix   string
	log      *slog.Logger
	lastWarn atomic.Int64
}

// New connects (lazily) to url, e.g. redis://:password@redis:6379/0.
func New(url, prefix string, log *slog.Logger) (*Client, error) {
	opt, err := redis.ParseURL(url)
	if err != nil {
		return nil, errors.New("shared: invalid redis url") // the error could echo the password
	}
	opt.DialTimeout = 2 * time.Second
	opt.ReadTimeout = 500 * time.Millisecond
	opt.WriteTimeout = 500 * time.Millisecond
	opt.PoolTimeout = time.Second
	opt.MaxRetries = 0
	return &Client{rdb: redis.NewClient(opt), prefix: prefix, log: log}, nil
}

// Ping checks the connection.
func (c *Client) Ping(ctx context.Context) error { return c.rdb.Ping(ctx).Err() }

// Close closes the pool.
func (c *Client) Close() error { return c.rdb.Close() }

// warn logs a Redis failure at most every 30s.
func (c *Client) warn(what string, err error) {
	now := time.Now().UnixNano()
	if last := c.lastWarn.Load(); now-last < int64(30*time.Second) || !c.lastWarn.CompareAndSwap(last, now) {
		return
	}
	c.log.Warn("redis unavailable; continuing without shared state", "operation", what, "err", err)
}

// --- rate limits ---------------------------------------------------------------

// admitScript is the same token bucket as ratelimit.Memory, atomic in Redis
// and timed by Redis's clock so all nodes agree.
//
// KEYS[1] requests bucket, KEYS[2] tokens bucket.
// ARGV: rpm, tpm, estimated tokens. Returns {ok, reason, retry_ms, rem_req, rem_tok}.
var admitScript = redis.NewScript(`
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local rpm, tpm, est = tonumber(ARGV[1]), tonumber(ARGV[2]), tonumber(ARGV[3])
local function refill(key, limit)
  local v = redis.call('HMGET', key, 'level', 'ts', 'limit')
  local level, ts, lim = tonumber(v[1]), tonumber(v[2]), tonumber(v[3])
  if level == nil or lim ~= limit then
    if level == nil or level > limit then level = limit end
  else
    level = math.min(limit, level + (now - ts) * limit / 60000)
  end
  return level
end
local rl, tl = -1, -1
if rpm > 0 then
  rl = refill(KEYS[1], rpm)
  if rl < 1 then return {0, 'rpm', math.ceil((1 - rl) * 60000 / rpm), 0, 0} end
end
if tpm > 0 then
  tl = refill(KEYS[2], tpm)
  if tl <= 0 then return {0, 'tpm', math.ceil((1 - tl) * 60000 / tpm), 0, 0} end
  tl = tl - est
  redis.call('HSET', KEYS[2], 'level', tostring(tl), 'ts', now, 'limit', tpm)
  redis.call('PEXPIRE', KEYS[2], 120000)
end
if rpm > 0 then
  rl = rl - 1
  redis.call('HSET', KEYS[1], 'level', tostring(rl), 'ts', now, 'limit', rpm)
  redis.call('PEXPIRE', KEYS[1], 120000)
end
return {1, '', 0, math.floor(rl), math.floor(math.max(tl, 0))}
`)

// settleScript applies delta = actual - estimate to the tokens bucket.
var settleScript = redis.NewScript(`
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local tpm, delta = tonumber(ARGV[1]), tonumber(ARGV[2])
local v = redis.call('HMGET', KEYS[1], 'level', 'ts')
local level, ts = tonumber(v[1]), tonumber(v[2])
if level == nil then level, ts = tpm, now end
level = math.min(tpm, level + (now - ts) * tpm / 60000) - delta
level = math.min(tpm, level)
redis.call('HSET', KEYS[1], 'level', tostring(level), 'ts', now, 'limit', tpm)
redis.call('PEXPIRE', KEYS[1], 120000)
return 1
`)

// Limiter is a ratelimit.Limiter shared through Redis.
type Limiter struct{ c *Client }

// Limiter returns the shared rate limiter.
func (c *Client) Limiter() *Limiter { return &Limiter{c: c} }

func (l *Limiter) keys(key string) []string {
	return []string{l.c.prefix + "rl:req:" + key, l.c.prefix + "rl:tok:" + key}
}

// Admit implements ratelimit.Limiter.
func (l *Limiter) Admit(key string, rpm, tpm, est int) ratelimit.Decision {
	ok := ratelimit.Decision{OK: true, RemainingRequests: -1, RemainingTokens: -1}
	if rpm <= 0 && tpm <= 0 {
		return ok
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res, err := admitScript.Run(ctx, l.c.rdb, l.keys(key), rpm, tpm, est).Slice()
	if err != nil || len(res) != 5 {
		l.c.warn("rate limit", err)
		return ok // fail open
	}
	d := ratelimit.Decision{
		OK: toInt(res[0]) == 1, Reason: toString(res[1]),
		RetryAfter:        time.Duration(toInt(res[2])) * time.Millisecond,
		RemainingRequests: toInt(res[3]), RemainingTokens: toInt(res[4]),
	}
	if rpm <= 0 {
		d.RemainingRequests = -1
	}
	if tpm <= 0 {
		d.RemainingTokens = -1
	}
	return d
}

// Settle implements ratelimit.Limiter.
func (l *Limiter) Settle(key string, tpm, delta int) {
	if tpm <= 0 || delta == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := settleScript.Run(ctx, l.c.rdb, l.keys(key)[1:], tpm, delta).Err(); err != nil {
		l.c.warn("rate limit settle", err)
	}
}

func toInt(v any) int {
	switch x := v.(type) {
	case int64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(x)
		return n
	}
	return 0
}

func toString(v any) string {
	s, _ := v.(string)
	return s
}

// --- response cache ------------------------------------------------------------

// Cache is a cache.Store in Redis.
type Cache struct {
	c        *Client
	maxEntry int64
}

// Cache returns the shared response cache.
func (c *Client) Cache(maxEntry int64) *Cache { return &Cache{c: c, maxEntry: maxEntry} }

// Get implements cache.Store.
func (s *Cache) Get(ctx context.Context, key string) (*cache.Entry, bool) {
	ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	b, err := s.c.rdb.Get(ctx, s.c.prefix+"cache:"+key).Bytes()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			s.c.warn("cache get", err)
		}
		return nil, false
	}
	var e cache.Entry
	if json.Unmarshal(b, &e) != nil {
		return nil, false
	}
	return &e, true
}

// Set implements cache.Store.
func (s *Cache) Set(ctx context.Context, key string, e *cache.Entry, ttl time.Duration) {
	b, err := json.Marshal(e)
	if err != nil || int64(len(b)) > s.maxEntry {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 300*time.Millisecond)
	defer cancel()
	if err := s.c.rdb.Set(ctx, s.c.prefix+"cache:"+key, b, ttl).Err(); err != nil {
		s.c.warn("cache set", err)
	}
}

// --- budgets -------------------------------------------------------------------

// Spend syncs each node's budget spend through Redis. Nodes add their own
// spend (batched every second) and read back the totals, so a key's budget
// holds across all nodes within about a second.
type Spend struct {
	c       *Client
	mu      sync.Mutex
	pending map[string]float64 // "key|period" -> USD not yet added
}

// Spend returns the shared budget counters.
func (c *Client) Spend() *Spend { return &Spend{c: c, pending: map[string]float64{}} }

func periodIDs(now time.Time) (day, month string) {
	u := now.UTC()
	return u.Format("2006-01-02"), u.Format("2006-01")
}

// Add queues spend for the next sync.
func (s *Spend) Add(key string, usd float64) {
	day, month := periodIDs(time.Now())
	s.mu.Lock()
	s.pending[key+"|d|"+day] += usd
	s.pending[key+"|m|"+month] += usd
	s.mu.Unlock()
}

// Sync pushes pending spend and returns current totals for the given keys
// (day, month).
func (s *Spend) Sync(ctx context.Context, keys []string) (map[string][2]float64, error) {
	s.mu.Lock()
	pending := s.pending
	s.pending = map[string]float64{}
	s.mu.Unlock()

	day, month := periodIDs(time.Now())
	pipe := s.c.rdb.Pipeline()
	for k, usd := range pending {
		rk := s.c.prefix + "spend:" + k
		pipe.IncrByFloat(ctx, rk, usd)
		pipe.Expire(ctx, rk, 40*24*time.Hour)
	}
	gets := make(map[string][2]*redis.StringCmd, len(keys))
	for _, k := range keys {
		gets[k] = [2]*redis.StringCmd{
			pipe.Get(ctx, s.c.prefix+"spend:"+k+"|d|"+day),
			pipe.Get(ctx, s.c.prefix+"spend:"+k+"|m|"+month),
		}
	}
	if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
		// Put the spend back so it isn't lost; it goes out next time.
		s.mu.Lock()
		for k, v := range pending {
			s.pending[k] += v
		}
		s.mu.Unlock()
		s.c.warn("budget sync", err)
		return nil, err
	}
	out := make(map[string][2]float64, len(keys))
	for k, g := range gets {
		d, _ := g[0].Float64()
		m, _ := g[1].Float64()
		out[k] = [2]float64{d, m}
	}
	return out, nil
}

// --- key change notices ----------------------------------------------------------

const keysChannel = "keys-changed"

// PublishKeysChanged tells other nodes to reload virtual keys now.
func (c *Client) PublishKeysChanged(ctx context.Context) {
	if err := c.rdb.Publish(ctx, c.prefix+keysChannel, "1").Err(); err != nil {
		c.warn("publish key change", err)
	}
}

// OnKeysChanged calls f whenever any node publishes a key change, until ctx
// ends. The subscription reconnects by itself.
func (c *Client) OnKeysChanged(ctx context.Context, f func()) {
	sub := c.rdb.Subscribe(ctx, c.prefix+keysChannel)
	defer sub.Close()
	ch := sub.Channel()
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ch:
			if !ok {
				return
			}
			f()
		}
	}
}
