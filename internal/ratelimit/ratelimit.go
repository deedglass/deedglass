// Package ratelimit implements distributed RateLimiter and FailLimiter backends across replicas
// via PostgreSQL (default HA) or Redis (S13). Raw client identifiers and emails are always salted
// and SHA-256 hashed via BucketKey before reaching shared storage.
package ratelimit

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/deedglass/deedglass/internal/httpx"
	"github.com/deedglass/deedglass/internal/store"
)

// Listener abstracts KeyAuth's LISTEN/NOTIFY connection for zero-overhead block broadcasts.
type Listener interface {
	Listen(channel string, onMsg func(payload string), onReset func())
	Healthy() bool
}

// Store abstracts PostgreSQL rate-limit RPC calls on *store.DB.
type Store interface {
	RateLimitTake(ctx context.Context, bucketKey string, burst int, window time.Duration, consume bool, now time.Time) (bool, time.Duration, error)
	RateLimitFailCheck(ctx context.Context, bucketKey string, now time.Time) (bool, time.Duration, error)
	RateLimitFailRecord(ctx context.Context, bucketKey string, limit int, window, cleanReset, maxPenalty time.Duration, now time.Time) (bool, time.Duration, error)
}

// BucketKey computes a keyed HMAC-SHA256 digest of bucket+rawKey under pepper so raw IPs, emails,
// and lookup prefixes never touch shared storage.
func BucketKey(pepper []byte, bucket, raw string) string {
	mac := hmac.New(sha256.New, pepper)
	mac.Write([]byte("deedglass/ratelimit/v1\n"))
	mac.Write([]byte(bucket))
	mac.Write([]byte{0})
	mac.Write([]byte(raw))
	return "v1:" + hex.EncodeToString(mac.Sum(nil))
}

// PostgresBackend backs distributed rate limits on PostgreSQL (deedglass.rate_limits) and uses an
// optional LISTEN/NOTIFY negative cache so allowed hot paths add zero DB queries.
type PostgresBackend struct {
	db     Store
	pepper []byte
	log    *slog.Logger

	mu       sync.RWMutex
	listener Listener
	blocked  map[string]time.Time
}

// NewPostgresBackend returns a Postgres-backed LimiterBackend.
func NewPostgresBackend(db Store, pepper []byte, log *slog.Logger) *PostgresBackend {
	if log == nil {
		log = slog.Default()
	}
	return &PostgresBackend{db: db, pepper: pepper, log: log, blocked: map[string]time.Time{}}
}

// BindListener attaches the active LISTEN connection for instant cross-replica block invalidation.
func (b *PostgresBackend) BindListener(l Listener) {
	if b == nil || l == nil {
		return
	}
	b.mu.Lock()
	b.listener = l
	b.mu.Unlock()
	l.Listen(store.RateLimitChannel, b.onNotify, b.onReset)
}

func (b *PostgresBackend) onNotify(payload string) {
	key, msStr, ok := strings.Cut(payload, "|")
	if !ok {
		return
	}
	ms, err := strconv.ParseInt(msStr, 10, 64)
	if err != nil || ms <= 0 {
		return
	}
	until := time.UnixMilli(ms).UTC()
	b.setBlocked(key, until)
}

func (b *PostgresBackend) onReset() {
	b.mu.Lock()
	clear(b.blocked)
	b.mu.Unlock()
}

func (b *PostgresBackend) setBlocked(bk string, until time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if cur, ok := b.blocked[bk]; !ok || until.After(cur) {
		b.blocked[bk] = until
	}
	if len(b.blocked) > 10000 {
		now := time.Now().UTC()
		for k, u := range b.blocked {
			if !now.Before(u) {
				delete(b.blocked, k)
			}
		}
	}
}

func (b *PostgresBackend) localBlocked(bk string, now time.Time) (bool, time.Duration) {
	b.mu.RLock()
	until, ok := b.blocked[bk]
	b.mu.RUnlock()
	if !ok || !now.Before(until) {
		return false, 0
	}
	return true, until.Sub(now)
}

func (b *PostgresBackend) listenerMode() (attached, healthy bool) {
	b.mu.RLock()
	l := b.listener
	b.mu.RUnlock()
	if l == nil {
		return false, false
	}
	return true, l.Healthy()
}

// TokenBucket creates a distributed token-bucket RateLimiter backed by PostgreSQL.
func (b *PostgresBackend) TokenBucket(name string, burst int, window time.Duration, now func() time.Time) httpx.RateLimiter {
	if now == nil {
		now = time.Now
	}
	return &pgTokenBucket{b: b, name: name, burst: burst, window: window, now: now}
}

// Backoff creates a distributed escalating FailLimiter backed by PostgreSQL.
func (b *PostgresBackend) Backoff(name string, limit int, window, cleanReset, maxPenalty time.Duration, now func() time.Time) httpx.FailLimiter {
	if now == nil {
		now = time.Now
	}
	return &pgBackoff{b: b, name: name, limit: limit, window: window, cleanReset: cleanReset, maxPenalty: maxPenalty, now: now}
}

type pgTokenBucket struct {
	b      *PostgresBackend
	name   string
	burst  int
	window time.Duration
	now    func() time.Time
}

func (p *pgTokenBucket) Allow(ctx context.Context, key string) (bool, time.Duration, error) {
	bk := BucketKey(p.b.pepper, p.name, key)
	now := p.now().UTC()
	ok, wait, err := p.b.db.RateLimitTake(ctx, bk, p.burst, p.window, true, now)
	if err != nil {
		return false, 0, err
	}
	if !ok && wait > 0 {
		p.b.setBlocked(bk, now.Add(wait))
	}
	return ok, wait, nil
}

func (p *pgTokenBucket) Check(ctx context.Context, key string) (bool, time.Duration, error) {
	bk := BucketKey(p.b.pepper, p.name, key)
	now := p.now().UTC()
	if blocked, wait := p.b.localBlocked(bk, now); blocked {
		return false, wait, nil
	}
	attached, healthy := p.b.listenerMode()
	if attached && healthy && p.name == "prefix_fail" {
		// Allowed API-key hot path: listener is healthy and prefix is not blocked.
		return true, 0, nil
	}
	return p.b.db.RateLimitTake(ctx, bk, p.burst, p.window, false, now)
}

type pgBackoff struct {
	b          *PostgresBackend
	name       string
	limit      int
	window     time.Duration
	cleanReset time.Duration
	maxPenalty time.Duration
	now        func() time.Time
}

func (p *pgBackoff) Check(ctx context.Context, key string) (bool, time.Duration, error) {
	bk := BucketKey(p.b.pepper, p.name, key)
	now := p.now().UTC()
	if blocked, wait := p.b.localBlocked(bk, now); blocked {
		return false, wait, nil
	}
	attached, healthy := p.b.listenerMode()
	if attached && healthy && p.name == "ip_fail" {
		// Allowed API-key hot path: zero DB round trips when IP has no active lockout and LISTEN is healthy.
		return true, 0, nil
	}
	return p.b.db.RateLimitFailCheck(ctx, bk, now)
}

func (p *pgBackoff) Fail(ctx context.Context, key string) (bool, time.Duration, error) {
	bk := BucketKey(p.b.pepper, p.name, key)
	now := p.now().UTC()
	already, wait, err := p.b.db.RateLimitFailRecord(ctx, bk, p.limit, p.window, p.cleanReset, p.maxPenalty, now)
	if err != nil {
		return false, 0, err
	}
	if wait > 0 {
		p.b.setBlocked(bk, now.Add(wait))
	}
	return already, wait, nil
}
