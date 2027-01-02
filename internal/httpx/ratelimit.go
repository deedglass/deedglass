package httpx

import (
	"context"
	"hash/maphash"
	"math"
	"sync"
	"time"
)

// RateLimiter enforces per-key token-bucket limits. Allow spends a token when available; Check
// reports whether a token is available without spending it. Non-nil errors indicate store failures,
// which callers must handle by failing closed.
type RateLimiter interface {
	Allow(ctx context.Context, key string) (ok bool, retryAfter time.Duration, err error)
	Check(ctx context.Context, key string) (ok bool, retryAfter time.Duration, err error)
}

// FailLimiter enforces escalating failure lockouts per key (used for invalid API keys and SCIM
// tokens). Check reports whether key is currently unblocked; Fail records a failure and returns
// whether key was already blocked prior to this attempt along with any active lockout duration.
type FailLimiter interface {
	Check(ctx context.Context, key string) (ok bool, retryAfter time.Duration, err error)
	Fail(ctx context.Context, key string) (alreadyBlocked bool, retryAfter time.Duration, err error)
}

// LimiterBackend constructs rate-limit and backoff limiters for identity and auth paths.
type LimiterBackend interface {
	TokenBucket(name string, burst int, window time.Duration, now func() time.Time) RateLimiter
	Backoff(name string, limit int, window, cleanReset, maxPenalty time.Duration, now func() time.Time) FailLimiter
}

// MemoryBackend creates in-process limiters (suitable for single-node local runs and tests).
type MemoryBackend struct{}

// TokenBucket returns an in-process RateLimiter backed by Limiter.
func (MemoryBackend) TokenBucket(_ string, burst int, window time.Duration, now func() time.Time) RateLimiter {
	return NewLimiter(burst, window, now).AsRateLimiter()
}

// Backoff returns an in-process FailLimiter with doubling lockout penalties.
func (MemoryBackend) Backoff(_ string, limit int, window, cleanReset, maxPenalty time.Duration, now func() time.Time) FailLimiter {
	return NewMemoryFailLimiter(limit, window, cleanReset, maxPenalty, now)
}

// Limiter is an in-process token-bucket rate limiter keyed by string (a client IP, a hashed email,
// a key id). Each key may spend Burst tokens at once and earns them back at Burst per Window. It
// has no dependency and no goroutine: the map is sharded to keep lock contention low, and each
// shard drops buckets that have refilled completely (they are the same as no bucket) at most once
// per Window.
//
// Buckets live in one process. Behind several instances each instance counts on its own, so the
// effective budget is up to N times larger; callers that need a global cap also count in the
// database (S07 caps sign-in tokens per user there).
type Limiter struct {
	burst  float64
	rate   float64 // tokens per second
	window time.Duration
	now    func() time.Time
	seed   maphash.Seed
	shards [limiterShards]limiterShard
}

const limiterShards = 32

type limiterShard struct {
	mu        sync.Mutex
	buckets   map[string]*bucket
	lastSweep time.Time
}

type bucket struct {
	tokens float64
	at     time.Time
}

// NewLimiter allows burst events per window for each key. now may be nil (time.Now).
func NewLimiter(burst int, window time.Duration, now func() time.Time) *Limiter {
	if burst < 1 || window <= 0 {
		panic("httpx: a limiter needs burst ≥ 1 and a positive window")
	}
	if now == nil {
		now = time.Now
	}
	l := &Limiter{burst: float64(burst), rate: float64(burst) / window.Seconds(), window: window, now: now, seed: maphash.MakeSeed()}
	for i := range l.shards {
		l.shards[i].buckets = map[string]*bucket{}
	}
	return l
}

// Allow spends one token for key. When none is left it spends nothing and returns false with how
// long until one is back.
func (l *Limiter) Allow(key string) (ok bool, retryAfter time.Duration) {
	return l.take(key, true)
}

// Check reports whether key has a token, without spending it (for budgets charged only on
// failure: check first, then Allow when the attempt fails).
func (l *Limiter) Check(key string) (ok bool, retryAfter time.Duration) {
	return l.take(key, false)
}

func (l *Limiter) take(key string, spend bool) (bool, time.Duration) {
	sh := &l.shards[maphash.String(l.seed, key)%limiterShards]
	now := l.now()
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if now.Sub(sh.lastSweep) >= l.window {
		l.sweep(sh, now)
	}
	b := sh.buckets[key]
	tokens := l.burst
	if b != nil {
		tokens = math.Min(l.burst, b.tokens+now.Sub(b.at).Seconds()*l.rate)
	}
	if tokens < 1 {
		wait := time.Duration((1 - tokens) / l.rate * float64(time.Second))
		return false, max(wait, time.Second)
	}
	if spend {
		if b == nil {
			b = &bucket{}
			sh.buckets[key] = b
		}
		b.tokens, b.at = tokens-1, now
	}
	return true, 0
}

// sweep drops buckets that have refilled completely. The caller holds sh.mu.
func (l *Limiter) sweep(sh *limiterShard, now time.Time) {
	for k, b := range sh.buckets {
		if b.tokens+now.Sub(b.at).Seconds()*l.rate >= l.burst {
			delete(sh.buckets, k)
		}
	}
	sh.lastSweep = now
}

// Len is the number of keys holding a bucket (tests and metrics).
func (l *Limiter) Len() int {
	n := 0
	for i := range l.shards {
		l.shards[i].mu.Lock()
		n += len(l.shards[i].buckets)
		l.shards[i].mu.Unlock()
	}
	return n
}

// RetryMinutes rounds a wait up to whole minutes, at least 1, for messages ("Try again in 14
// minutes.").
func RetryMinutes(d time.Duration) int {
	return max(1, int(math.Ceil(d.Minutes())))
}

// AsRateLimiter adapts Limiter to the context-aware RateLimiter interface.
func (l *Limiter) AsRateLimiter() RateLimiter { return limiterAdapter{l} }

type limiterAdapter struct{ *Limiter }

func (a limiterAdapter) Allow(_ context.Context, key string) (bool, time.Duration, error) {
	ok, wait := a.Limiter.Allow(key)
	return ok, wait, nil
}

func (a limiterAdapter) Check(_ context.Context, key string) (bool, time.Duration, error) {
	ok, wait := a.Limiter.Check(key)
	return ok, wait, nil
}

// MemoryFailLimiter counts failures per key in memory and applies an escalating penalty once the
// per-window limit is reached.
type MemoryFailLimiter struct {
	limit      int
	window     time.Duration
	cleanReset time.Duration
	maxPenalty time.Duration
	now        func() time.Time

	mu        sync.Mutex
	m         map[string]*failState
	lastSweep time.Time
}

type failState struct {
	windowStart time.Time
	count       int
	penalty     time.Duration
	until       time.Time
	lastFail    time.Time
}

// NewMemoryFailLimiter builds an in-process escalating FailLimiter.
func NewMemoryFailLimiter(limit int, window, cleanReset, maxPenalty time.Duration, now func() time.Time) *MemoryFailLimiter {
	if now == nil {
		now = time.Now
	}
	return &MemoryFailLimiter{limit: limit, window: window, cleanReset: cleanReset, maxPenalty: maxPenalty, now: now, m: map[string]*failState{}}
}

// Check reports whether key is currently unblocked.
func (f *MemoryFailLimiter) Check(_ context.Context, key string) (bool, time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.m[key]
	now := f.now()
	if st == nil || !now.Before(st.until) {
		return true, 0, nil
	}
	return false, st.until.Sub(now), nil
}

// Fail records a failed attempt for key and arms/doubles its lockout penalty when over limit.
func (f *MemoryFailLimiter) Fail(_ context.Context, key string) (bool, time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	if now.Sub(f.lastSweep) > time.Minute {
		for k, st := range f.m {
			if now.Sub(st.lastFail) > f.cleanReset && !now.Before(st.until) {
				delete(f.m, k)
			}
		}
		f.lastSweep = now
	}
	st := f.m[key]
	if st != nil && now.Before(st.until) {
		return true, st.until.Sub(now), nil
	}
	if st == nil || now.Sub(st.lastFail) >= f.cleanReset {
		st = &failState{windowStart: now}
		f.m[key] = st
	}
	if now.Sub(st.windowStart) >= f.window {
		st.windowStart, st.count = now, 0
	}
	st.count++
	st.lastFail = now
	if st.count >= f.limit {
		if st.penalty == 0 {
			st.penalty = time.Second
		} else {
			st.penalty = min(st.penalty*2, f.maxPenalty)
		}
		st.until = now.Add(st.penalty)
		return false, st.penalty, nil
	}
	return false, 0, nil
}
