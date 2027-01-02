package ratelimit

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/deedglass/deedglass/internal/connector/egress"
	"github.com/deedglass/deedglass/internal/httpx"
)

// RedisOptions configure the stdlib RESP2 rate-limiter backend routed via egress.Policy.
type RedisOptions struct {
	URL     string
	Egress  *egress.Policy
	Pepper  []byte
	Timeout time.Duration
}

// RedisBackend implements LimiterBackend over RESP2 + atomic Lua scripts with TLS/auth support.
type RedisBackend struct {
	addr    string
	host    string
	useTLS  bool
	user    string
	pass    string
	dbIndex int
	egress  *egress.Policy
	pepper  []byte
	timeout time.Duration

	mu   sync.Mutex
	conn net.Conn
	r    *bufio.Reader
}

// NewRedisBackend validates url (redis:// or rediss://) and returns a fail-closed RESP2 backend.
func NewRedisBackend(o RedisOptions) (*RedisBackend, error) {
	u, err := url.Parse(strings.TrimSpace(o.URL))
	if err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") || u.Host == "" {
		return nil, errors.New("ratelimit: redis URL must use redis:// or rediss:// with host:port")
	}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		port = "6379"
	}
	dbIndex := 0
	if p := strings.TrimPrefix(u.Path, "/"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("ratelimit: invalid redis DB index %q", p)
		}
		dbIndex = n
	}
	pass, _ := u.User.Password()
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	pol := o.Egress
	if pol == nil {
		pol = &egress.Policy{}
	}
	return &RedisBackend{
		addr:    net.JoinHostPort(host, port),
		host:    host,
		useTLS:  u.Scheme == "rediss",
		user:    u.User.Username(),
		pass:    pass,
		dbIndex: dbIndex,
		egress:  pol,
		pepper:  o.Pepper,
		timeout: timeout,
	}, nil
}

// Close closes any pooled Redis connection.
func (r *RedisBackend) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dropConn()
}

func (r *RedisBackend) dropConn() {
	if r.conn != nil {
		_ = r.conn.Close()
		r.conn = nil
		r.r = nil
	}
}

func (r *RedisBackend) ensureConn(ctx context.Context) error {
	if r.conn != nil {
		return nil
	}
	dctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	c, err := r.egress.DialContext(dctx, "tcp", r.addr)
	if err != nil {
		return err
	}
	if r.useTLS {
		tc := tls.Client(c, &tls.Config{ServerName: r.host, MinVersion: tls.VersionTLS12})
		if err := tc.HandshakeContext(dctx); err != nil {
			_ = tc.Close()
			return err
		}
		c = tc
	}
	r.conn = c
	r.r = bufio.NewReaderSize(c, 4096)
	if r.pass != "" {
		var authArgs []string
		if r.user != "" {
			authArgs = []string{"AUTH", r.user, r.pass}
		} else {
			authArgs = []string{"AUTH", r.pass}
		}
		if err := r.execOK(dctx, authArgs...); err != nil {
			r.dropConn()
			return err
		}
	}
	if r.dbIndex > 0 {
		if err := r.execOK(dctx, "SELECT", strconv.Itoa(r.dbIndex)); err != nil {
			r.dropConn()
			return err
		}
	}
	return nil
}

func (r *RedisBackend) execOK(ctx context.Context, args ...string) error {
	dl := time.Now().Add(r.timeout)
	if cd, ok := ctx.Deadline(); ok && cd.Before(dl) {
		dl = cd
	}
	_ = r.conn.SetDeadline(dl)
	if _, err := writeRESP(r.conn, args...); err != nil {
		return err
	}
	line, err := r.r.ReadString('\n')
	if err != nil {
		return err
	}
	if !strings.HasPrefix(line, "+OK") {
		return fmt.Errorf("ratelimit: redis error %s", strings.TrimSpace(line))
	}
	return nil
}

func (r *RedisBackend) evalIntPair(ctx context.Context, script, key string, extra ...string) (int64, int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.ensureConn(ctx); err != nil {
		return 0, 0, err
	}
	dl := time.Now().Add(r.timeout)
	if cd, ok := ctx.Deadline(); ok && cd.Before(dl) {
		dl = cd
	}
	_ = r.conn.SetDeadline(dl)
	cmd := make([]string, 0, 4+len(extra))
	cmd = append(cmd, "EVAL", script, "1", key)
	cmd = append(cmd, extra...)
	if _, err := writeRESP(r.conn, cmd...); err != nil {
		r.dropConn()
		return 0, 0, err
	}
	line, err := r.r.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "*2") {
		r.dropConn()
		if err != nil {
			return 0, 0, err
		}
		return 0, 0, fmt.Errorf("ratelimit: unexpected redis reply %q", strings.TrimSpace(line))
	}
	a, err := readRESPInt(r.r)
	if err != nil {
		r.dropConn()
		return 0, 0, err
	}
	b, err := readRESPInt(r.r)
	if err != nil {
		r.dropConn()
		return 0, 0, err
	}
	return a, b, nil
}

func writeRESP(w io.Writer, args ...string) (int, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	return io.WriteString(w, b.String())
}

func readRESPInt(r *bufio.Reader) (int64, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return 0, err
	}
	if !strings.HasPrefix(line, ":") {
		return 0, fmt.Errorf("ratelimit: expected integer reply, got %q", strings.TrimSpace(line))
	}
	return strconv.ParseInt(strings.TrimSpace(line[1:]), 10, 64)
}

const luaTakeScript = `
local k = KEYS[1]
local now_ms = tonumber(ARGV[2])
local burst = tonumber(ARGV[3])
local win_ms = tonumber(ARGV[4])
local spend = tonumber(ARGV[5])
local rate = burst / (win_ms / 1000.0)
local vals = redis.call('HMGET', k, 'tokens', 'ts')
local tokens = burst
if vals[1] then
  local prev_t = tonumber(vals[1])
  local prev_ts = tonumber(vals[2])
  local elapsed = math.max(0, (now_ms - prev_ts) / 1000.0)
  tokens = math.min(burst, prev_t + elapsed * rate)
end
if tokens < 1 then
  local wait_ms = math.max(1000, math.ceil(((1.0 - tokens) / rate) * 1000.0))
  return {0, wait_ms}
end
if spend == 1 then
  redis.call('HSET', k, 'tokens', string.format('%.6f', tokens - 1), 'ts', now_ms)
  redis.call('PEXPIRE', k, math.max(win_ms, 86400000))
end
return {1, 0}
`

const luaFailScript = `
local k = KEYS[1]
local mode = ARGV[1]
local now_ms = tonumber(ARGV[2])
local vals = redis.call('HMGET', k, 'ws', 'hits', 'pen', 'until', 'last')
local until_ms = tonumber(vals[4] or '0')
if mode == 'fcheck' then
  if until_ms > now_ms then
    return {0, until_ms - now_ms}
  end
  return {1, 0}
end
if until_ms > now_ms then
  return {1, until_ms - now_ms}
end
local limit = tonumber(ARGV[3])
local win_ms = tonumber(ARGV[4])
local clean_ms = tonumber(ARGV[5])
local max_pen_s = tonumber(ARGV[6])
local ws = tonumber(vals[1] or '0')
local hits = tonumber(vals[2] or '0')
local pen = tonumber(vals[3] or '0')
local last = tonumber(vals[5] or '0')
if last == 0 or (now_ms - last) >= clean_ms then
  ws = now_ms
  hits = 1
  pen = 0
else
  if (now_ms - ws) >= win_ms then
    ws = now_ms
    hits = 1
  else
    hits = hits + 1
  end
end
local out_wait = 0
local next_until = 0
if hits >= limit then
  if pen <= 0 then pen = 1 else pen = math.min(pen * 2, max_pen_s) end
  out_wait = pen * 1000
  next_until = now_ms + out_wait
end
redis.call('HSET', k, 'ws', ws, 'hits', hits, 'pen', pen, 'until', next_until, 'last', now_ms)
redis.call('PEXPIRE', k, math.max(clean_ms + max_pen_s * 1000, 86400000))
return {0, out_wait}
`

// TokenBucket creates a Redis-backed RateLimiter.
func (r *RedisBackend) TokenBucket(name string, burst int, window time.Duration, now func() time.Time) httpx.RateLimiter {
	if now == nil {
		now = time.Now
	}
	return &redisTokenBucket{r: r, name: name, burst: burst, window: window, now: now}
}

// Backoff creates a Redis-backed FailLimiter.
func (r *RedisBackend) Backoff(name string, limit int, window, cleanReset, maxPenalty time.Duration, now func() time.Time) httpx.FailLimiter {
	if now == nil {
		now = time.Now
	}
	return &redisBackoff{r: r, name: name, limit: limit, window: window, cleanReset: cleanReset, maxPenalty: maxPenalty, now: now}
}

type redisTokenBucket struct {
	r      *RedisBackend
	name   string
	burst  int
	window time.Duration
	now    func() time.Time
}

func (rt *redisTokenBucket) Allow(ctx context.Context, key string) (bool, time.Duration, error) {
	return rt.take(ctx, key, "1")
}

func (rt *redisTokenBucket) Check(ctx context.Context, key string) (bool, time.Duration, error) {
	return rt.take(ctx, key, "0")
}

func (rt *redisTokenBucket) take(ctx context.Context, key, spend string) (bool, time.Duration, error) {
	bk := BucketKey(rt.r.pepper, rt.name, key)
	now := rt.now().UTC()
	okInt, waitMS, err := rt.r.evalIntPair(ctx, luaTakeScript, bk,
		"take",
		strconv.FormatInt(now.UnixMilli(), 10),
		strconv.Itoa(rt.burst),
		strconv.FormatInt(rt.window.Milliseconds(), 10),
		spend,
	)
	if err != nil {
		return false, 0, err
	}
	return okInt == 1, time.Duration(waitMS) * time.Millisecond, nil
}

type redisBackoff struct {
	r          *RedisBackend
	name       string
	limit      int
	window     time.Duration
	cleanReset time.Duration
	maxPenalty time.Duration
	now        func() time.Time
}

func (rb *redisBackoff) Check(ctx context.Context, key string) (bool, time.Duration, error) {
	bk := BucketKey(rb.r.pepper, rb.name, key)
	now := rb.now().UTC()
	okInt, waitMS, err := rb.r.evalIntPair(ctx, luaFailScript, bk,
		"fcheck",
		strconv.FormatInt(now.UnixMilli(), 10),
	)
	if err != nil {
		return false, 0, err
	}
	return okInt == 1, time.Duration(waitMS) * time.Millisecond, nil
}

func (rb *redisBackoff) Fail(ctx context.Context, key string) (bool, time.Duration, error) {
	bk := BucketKey(rb.r.pepper, rb.name, key)
	now := rb.now().UTC()
	alreadyInt, waitMS, err := rb.r.evalIntPair(ctx, luaFailScript, bk,
		"ffail",
		strconv.FormatInt(now.UnixMilli(), 10),
		strconv.Itoa(rb.limit),
		strconv.FormatInt(rb.window.Milliseconds(), 10),
		strconv.FormatInt(rb.cleanReset.Milliseconds(), 10),
		strconv.Itoa(max(1, int(rb.maxPenalty.Seconds()))),
	)
	if err != nil {
		return false, 0, err
	}
	return alreadyInt == 1, time.Duration(waitMS) * time.Millisecond, nil
}
