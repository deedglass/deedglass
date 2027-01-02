package ratelimit

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/deedglass/deedglass/internal/connector/egress"
)

func TestBucketKeyDeterministicNoPII(t *testing.T) {
	pepper := []byte("0123456789abcdef0123456789abcdef")
	k1 := BucketKey(pepper, "login_ip", "203.0.113.42")
	k2 := BucketKey(pepper, "login_ip", "203.0.113.42")
	k3 := BucketKey(pepper, "login_email", "alice@hospital.example")
	kNoPepper := BucketKey(nil, "login_ip", "203.0.113.42")
	if k1 != k2 || k1 == kNoPepper {
		t.Fatalf("expected keyed deterministic bucket key, got k1=%q k2=%q empty=%q", k1, k2, kNoPepper)
	}
	if strings.Contains(k1, "203.0.113.42") || strings.Contains(k3, "alice") || len(k1) > 128 {
		t.Fatalf("bucket key leaked raw identifier or exceeded length: %q %q", k1, k3)
	}
}

func TestRedisBackendFakeServer(t *testing.T) {
	srv := startFakeRedis(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	pol := &egress.Policy{Env: egress.EnvDev, AllowPrivate: true}
	backend, err := NewRedisBackend(RedisOptions{
		URL:     "redis://:secretpw@" + srv.addr + "/2",
		Egress:  pol,
		Pepper:  []byte("0123456789abcdef0123456789abcdef"),
		Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("NewRedisBackend: %v", err)
	}

	ctx := context.Background()
	rl := backend.TokenBucket("login_ip", 2, time.Minute, func() time.Time { return now })
	for range 2 {
		ok, _, err := rl.Allow(ctx, "203.0.113.7")
		if err != nil || !ok {
			t.Fatalf("Allow failed: ok=%v err=%v", ok, err)
		}
	}
	ok, wait, err := rl.Allow(ctx, "203.0.113.7")
	if err != nil || ok || wait <= 0 {
		t.Fatalf("3rd request must rate limit: ok=%v wait=%v err=%v", ok, wait, err)
	}
	if !srv.authed || srv.dbSelected != 2 {
		t.Fatalf("expected AUTH + SELECT 2, got authed=%v db=%d", srv.authed, srv.dbSelected)
	}

	fl := backend.Backoff("ip_fail", 10, time.Minute, 10*time.Minute, 15*time.Minute, func() time.Time { return now })
	for i := range 9 {
		already, _, err := fl.Fail(ctx, "198.51.100.5")
		if err != nil || already {
			t.Fatalf("fail %d unexpected: already=%v err=%v", i, already, err)
		}
	}
	already, wait, err := fl.Fail(ctx, "198.51.100.5")
	if err != nil || already || wait != time.Second {
		t.Fatalf("10th failure unexpected: already=%v wait=%v err=%v", already, wait, err)
	}
	ok, wait, err = fl.Check(ctx, "198.51.100.5")
	if err != nil || ok || wait != time.Second {
		t.Fatalf("Check after 10th fail: ok=%v wait=%v err=%v", ok, wait, err)
	}
	// Outage fails closed with error.
	srv.close()
	if _, _, err := fl.Fail(ctx, "198.51.100.5"); err == nil {
		t.Fatal("expected error when Redis closes")
	}
}

type fakeRedis struct {
	ln         net.Listener
	addr       string
	mu         sync.Mutex
	conns      map[net.Conn]struct{}
	authed     bool
	dbSelected int
	buckets    map[string]*rlMemState
}

type rlMemState struct {
	windowStart time.Time
	hits        int
	tokens      float64
	penaltySecs int
	until       time.Time
	lastFail    time.Time
}

func startFakeRedis(t *testing.T) *fakeRedis {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeRedis{ln: ln, addr: ln.Addr().String(), conns: map[net.Conn]struct{}{}, buckets: map[string]*rlMemState{}}
	go s.serve()
	t.Cleanup(func() { s.close() })
	return s
}

func (s *fakeRedis) close() {
	_ = s.ln.Close()
	s.mu.Lock()
	for c := range s.conns {
		_ = c.Close()
	}
	clear(s.conns)
	s.mu.Unlock()
}

func (s *fakeRedis) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns[c] = struct{}{}
		s.mu.Unlock()
		go s.handleConn(c)
	}
}

func (s *fakeRedis) handleConn(c net.Conn) {
	defer func() {
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
		_ = c.Close()
	}()
	r := bufio.NewReader(c)
	for {
		args, err := readRESPArray(r)
		if err != nil {
			return
		}
		if len(args) == 0 {
			_, _ = io.WriteString(c, "-ERR empty\r\n")
			continue
		}
		cmd := strings.ToUpper(args[0])
		switch cmd {
		case "AUTH":
			if args[len(args)-1] != "secretpw" {
				_, _ = io.WriteString(c, "-WRONGPASS\r\n")
				continue
			}
			s.mu.Lock()
			s.authed = true
			s.mu.Unlock()
			_, _ = io.WriteString(c, "+OK\r\n")
		case "SELECT":
			n, _ := strconv.Atoi(args[1])
			s.mu.Lock()
			s.dbSelected = n
			s.mu.Unlock()
			_, _ = io.WriteString(c, "+OK\r\n")
		case "EVAL":
			// EVAL <script> <numkeys> <key> ...
			out := s.eval(args[3:])
			_, _ = io.WriteString(c, out)
		default:
			_, _ = io.WriteString(c, "-ERR unsupported\r\n")
		}
	}
}

func (s *fakeRedis) eval(args []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := args[0]
	mode := args[1]
	nowMS, _ := strconv.ParseInt(args[2], 10, 64)
	now := time.UnixMilli(nowMS).UTC()
	st := s.buckets[key]
	switch mode {
	case "take":
		burst, _ := strconv.Atoi(args[3])
		winMS, _ := strconv.ParseInt(args[4], 10, 64)
		spend := args[5] == "1"
		win := time.Duration(winMS) * time.Millisecond
		rate := float64(burst) / win.Seconds()
		tokens := float64(burst)
		if st != nil {
			tokens = min(float64(burst), st.tokens+now.Sub(st.windowStart).Seconds()*rate)
		}
		if tokens < 1 {
			waitMS := max(int64(1000), int64(((1-tokens)/rate)*1000.0))
			return fmt.Sprintf("*2\r\n:0\r\n:%d\r\n", waitMS)
		}
		if spend {
			if st == nil {
				st = &rlMemState{}
				s.buckets[key] = st
			}
			st.tokens, st.windowStart = tokens-1, now
		}
		return "*2\r\n:1\r\n:0\r\n"
	case "fcheck":
		if st == nil || st.until.IsZero() || !now.Before(st.until) {
			return "*2\r\n:1\r\n:0\r\n"
		}
		return fmt.Sprintf("*2\r\n:0\r\n:%d\r\n", max(int64(1), st.until.Sub(now).Milliseconds()))
	case "ffail":
		limit, _ := strconv.Atoi(args[3])
		winMS, _ := strconv.ParseInt(args[4], 10, 64)
		cleanMS, _ := strconv.ParseInt(args[5], 10, 64)
		maxPenS, _ := strconv.Atoi(args[6])
		win := time.Duration(winMS) * time.Millisecond
		clean := time.Duration(cleanMS) * time.Millisecond
		if st != nil && !st.until.IsZero() && now.Before(st.until) {
			return fmt.Sprintf("*2\r\n:1\r\n:%d\r\n", max(int64(1), st.until.Sub(now).Milliseconds()))
		}
		if st == nil || now.Sub(st.lastFail) >= clean {
			st = &rlMemState{windowStart: now}
			s.buckets[key] = st
		}
		if now.Sub(st.windowStart) >= win {
			st.windowStart, st.hits = now, 0
		}
		st.hits++
		st.lastFail = now
		if st.hits >= limit {
			if st.penaltySecs <= 0 {
				st.penaltySecs = 1
			} else {
				st.penaltySecs = min(st.penaltySecs*2, maxPenS)
			}
			st.until = now.Add(time.Duration(st.penaltySecs) * time.Second)
			return fmt.Sprintf("*2\r\n:0\r\n:%d\r\n", st.until.Sub(now).Milliseconds())
		}
		return "*2\r\n:0\r\n:0\r\n"
	}
	return "-ERR bad mode\r\n"
}

func readRESPArray(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(line, "*") {
		return nil, fmt.Errorf("bad prefix: %q", line)
	}
	n, err := strconv.Atoi(strings.TrimSpace(line[1:]))
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, n)
	for range n {
		hline, err := r.ReadString('\n')
		if err != nil || !strings.HasPrefix(hline, "$") {
			return nil, fmt.Errorf("bad bulk len: %q %v", hline, err)
		}
		sz, err := strconv.Atoi(strings.TrimSpace(hline[1:]))
		if err != nil {
			return nil, err
		}
		buf := make([]byte, sz+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		out = append(out, string(buf[:sz]))
	}
	return out, nil
}

type fakeRLStore struct {
	mu           sync.Mutex
	takeCalls    int
	fcheckCalls  int
	ffailCalls   int
	takeOK       bool
	takeWait     time.Duration
	takeErr      error
	fcheckOK     bool
	fcheckWait   time.Duration
	fcheckErr    error
	ffailAlready bool
	ffailWait    time.Duration
	ffailErr     error
}

func (f *fakeRLStore) RateLimitTake(_ context.Context, _ string, _ int, _ time.Duration, _ bool, _ time.Time) (bool, time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.takeCalls++
	return f.takeOK, f.takeWait, f.takeErr
}

func (f *fakeRLStore) RateLimitFailCheck(_ context.Context, _ string, _ time.Time) (bool, time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fcheckCalls++
	return f.fcheckOK, f.fcheckWait, f.fcheckErr
}

func (f *fakeRLStore) RateLimitFailRecord(_ context.Context, _ string, _ int, _, _, _ time.Duration, _ time.Time) (bool, time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ffailCalls++
	return f.ffailAlready, f.ffailWait, f.ffailErr
}

type fakeRLListener struct {
	healthy bool
	ch      string
	onMsg   func(string)
	onReset func()
}

func (l *fakeRLListener) Listen(channel string, onMsg func(string), onReset func()) {
	l.ch = channel
	l.onMsg = onMsg
	l.onReset = onReset
}

func (l *fakeRLListener) Healthy() bool { return l.healthy }

func TestPostgresBackendListenerCacheAndFailClosed(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	st := &fakeRLStore{takeOK: true, fcheckOK: true}
	b := NewPostgresBackend(st, []byte("pepper"), nil)
	b.BindListener(nil) // safe no-op

	ln := &fakeRLListener{healthy: true}
	b.BindListener(ln)
	if ln.onMsg == nil || ln.onReset == nil {
		t.Fatal("expected listener callbacks bound")
	}

	ctx := context.Background()
	tbPrefix := b.TokenBucket("prefix_fail", 5, time.Minute, func() time.Time { return now })
	tbLogin := b.TokenBucket("login_ip", 5, time.Minute, nil)
	flIP := b.Backoff("ip_fail", 5, time.Minute, 10*time.Minute, 15*time.Minute, func() time.Time { return now })
	flEmail := b.Backoff("scim_fail", 5, time.Minute, 10*time.Minute, 15*time.Minute, nil)

	// Healthy listener skips DB queries on prefix_fail / ip_fail hot paths.
	if ok, _, err := tbPrefix.Check(ctx, "k1"); err != nil || !ok {
		t.Fatalf("healthy prefix Check: ok=%v err=%v", ok, err)
	}
	if ok, _, err := flIP.Check(ctx, "ip1"); err != nil || !ok {
		t.Fatalf("healthy ip_fail Check: ok=%v err=%v", ok, err)
	}
	if st.takeCalls != 0 || st.fcheckCalls != 0 {
		t.Fatalf("expected zero DB queries on healthy hot path, got take=%d fcheck=%d", st.takeCalls, st.fcheckCalls)
	}

	// Non-hot-path buckets query DB directly.
	if ok, _, err := tbLogin.Check(ctx, "u1"); err != nil || !ok || st.takeCalls != 1 {
		t.Fatalf("login_ip Check should hit DB: ok=%v err=%v calls=%d", ok, err, st.takeCalls)
	}
	if ok, _, err := flEmail.Check(ctx, "s1"); err != nil || !ok || st.fcheckCalls != 1 {
		t.Fatalf("scim_fail Check should hit DB: ok=%v err=%v calls=%d", ok, err, st.fcheckCalls)
	}

	// Malformed/expired NOTIFY payloads are ignored cleanly; valid future block updates cache.
	ln.onMsg("no-separator")
	ln.onMsg("k|notanumber")
	ln.onMsg("k|-5")
	bkPrefix := BucketKey([]byte("pepper"), "prefix_fail", "k1")
	ln.onMsg(bkPrefix + "|" + strconv.FormatInt(now.Add(15*time.Second).UnixMilli(), 10))
	if ok, wait, err := tbPrefix.Check(ctx, "k1"); err != nil || ok || wait != 15*time.Second {
		t.Fatalf("cached NOTIFY block mismatch: ok=%v wait=%v err=%v", ok, wait, err)
	}

	// Exceeding 10000 cached entries triggers expired-entry prune without error.
	expired := time.Now().UTC().Add(-time.Minute)
	for i := range 10005 {
		b.setBlocked(fmt.Sprintf("v1:expired_%d", i), expired)
	}
	if _, _ = b.localBlocked("v1:expired_0", time.Now().UTC()); len(b.blocked) > 100 {
		t.Fatalf("expected expired cache sweep on >10000 inserts, got len=%d", len(b.blocked))
	}

	// Reset clears cached blocks; unhealthy listener falls back to DB.
	ln.onReset()
	ln.healthy = false
	if ok, _, err := flIP.Check(ctx, "ip1"); err != nil || !ok || st.fcheckCalls != 2 {
		t.Fatalf("unhealthy listener should fall back to DB: ok=%v err=%v calls=%d", ok, err, st.fcheckCalls)
	}

	// Store blocks & errors update negative cache / fail closed.
	st.takeOK, st.takeWait = false, 9*time.Second
	if ok, wait, err := tbPrefix.Allow(ctx, "k2"); err != nil || ok || wait != 9*time.Second {
		t.Fatalf("Allow block mismatch: ok=%v wait=%v err=%v", ok, wait, err)
	}
	if ok, wait, err := tbPrefix.Check(ctx, "k2"); err != nil || ok || wait != 9*time.Second {
		t.Fatalf("local block after Allow should hit cache: ok=%v wait=%v err=%v", ok, wait, err)
	}

	st.ffailAlready, st.ffailWait = false, 4*time.Second
	if already, wait, err := flIP.Fail(ctx, "ip2"); err != nil || already || wait != 4*time.Second {
		t.Fatalf("Fail lockout mismatch: already=%v wait=%v err=%v", already, wait, err)
	}
	if ok, wait, err := flIP.Check(ctx, "ip2"); err != nil || ok || wait != 4*time.Second {
		t.Fatalf("local block after Fail should hit cache: ok=%v wait=%v err=%v", ok, wait, err)
	}

	wantErr := errors.New("db down")
	st.takeErr, st.ffailErr = wantErr, wantErr
	if _, _, err := tbPrefix.Allow(ctx, "k3"); !errors.Is(err, wantErr) {
		t.Fatalf("expected Allow store error, got %v", err)
	}
	if _, _, err := flIP.Fail(ctx, "ip3"); !errors.Is(err, wantErr) {
		t.Fatalf("expected Fail store error, got %v", err)
	}
}

func TestRedisBackendValidationCheckAndClose(t *testing.T) {
	for _, bad := range []string{
		"",
		"http://127.0.0.1:6379",
		"redis://",
		"redis://127.0.0.1:6379/notanint",
		"redis://127.0.0.1:6379/-1",
	} {
		if _, err := NewRedisBackend(RedisOptions{URL: bad}); err == nil {
			t.Fatalf("expected error for invalid Redis URL %q", bad)
		}
	}

	srv := startFakeRedis(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	pol := &egress.Policy{Env: egress.EnvDev, AllowPrivate: true}
	backend, err := NewRedisBackend(RedisOptions{
		URL:    "redis://acluser:secretpw@" + srv.addr + "/1",
		Egress: pol,
		Pepper: []byte("pepper"),
	})
	if err != nil {
		t.Fatalf("NewRedisBackend: %v", err)
	}
	defer backend.Close()

	ctx := context.Background()
	rl := backend.TokenBucket("prefix_fail", 1, time.Minute, func() time.Time { return now })
	if ok, _, err := rl.Check(ctx, "pfx1"); err != nil || !ok {
		t.Fatalf("TokenBucket.Check unused key: ok=%v err=%v", ok, err)
	}
	if ok, _, err := rl.Allow(ctx, "pfx1"); err != nil || !ok {
		t.Fatalf("TokenBucket.Allow 1st: ok=%v err=%v", ok, err)
	}
	if ok, wait, err := rl.Check(ctx, "pfx1"); err != nil || ok || wait <= 0 {
		t.Fatalf("TokenBucket.Check exhausted: ok=%v wait=%v err=%v", ok, wait, err)
	}
	backend.Close()

	// Bad AUTH error fails closed on connect.
	badAuth, err := NewRedisBackend(RedisOptions{
		URL:    "redis://bad/1",
		Egress: pol,
	})
	if err == nil {
		// Unreachable host fails closed when Allow dials.
		if _, _, err := badAuth.TokenBucket("login_ip", 1, time.Minute, nil).Allow(ctx, "x"); err == nil {
			t.Fatal("expected dial error for unreachable redis host")
		}
		badAuth.Close()
	}
}
