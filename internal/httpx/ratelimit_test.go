package httpx

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestLimiter(t *testing.T) {
	now := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	l := NewLimiter(20, time.Hour, clock)
	for i := 0; i < 20; i++ {
		if ok, _ := l.Allow("203.0.113.7"); !ok {
			t.Fatalf("request %d refused", i+1)
		}
	}
	ok, wait := l.Allow("203.0.113.7")
	if ok || wait != 3*time.Minute {
		t.Fatalf("21st: ok=%v wait=%v, want refused with 3m (one token every 3 minutes)", ok, wait)
	}
	if ok, _ := l.Allow("198.51.100.1"); !ok {
		t.Fatal("another key has its own bucket")
	}
	// Check never spends.
	if ok, _ := l.Check("192.0.2.1"); !ok || l.Len() != 2 {
		t.Fatalf("Check spent a token or made a bucket: len %d", l.Len())
	}
	now = now.Add(3 * time.Minute)
	if ok, _ := l.Allow("203.0.113.7"); !ok {
		t.Fatal("a token comes back after 3 minutes")
	}
	if ok, w := l.Allow("203.0.113.7"); ok || w != 3*time.Minute {
		t.Fatalf("then refused again: %v %v", ok, w)
	}
	// Hours later every bucket has refilled; touching a shard sweeps it.
	now = now.Add(2 * time.Hour)
	l.Check("203.0.113.7")
	l.Check("198.51.100.1")
	if l.Len() != 0 {
		t.Fatalf("sweep left %d buckets", l.Len())
	}
}

func TestLimiterWaitFloor(t *testing.T) {
	now := time.Now()
	l := NewLimiter(1000, time.Second, func() time.Time { return now })
	for i := 0; i < 1000; i++ {
		l.Allow("k")
	}
	if ok, w := l.Allow("k"); ok || w != time.Second {
		t.Fatalf("Retry-After is at least 1 s: %v %v", ok, w)
	}
}

func TestLimiterConcurrent(t *testing.T) {
	l := NewLimiter(50, time.Hour, nil)
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowed := 0
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				if ok, _ := l.Allow("same"); ok {
					mu.Lock()
					allowed++
					mu.Unlock()
				}
				l.Allow(fmt.Sprint(g, i))
			}
		}()
	}
	wg.Wait()
	if allowed != 50 {
		t.Fatalf("allowed %d, want exactly 50", allowed)
	}
}

func TestLimiterPanicsOnBadConfig(t *testing.T) {
	mustPanic(t, "burst", func() { NewLimiter(0, time.Hour, nil) })
}

func TestRetryMinutes(t *testing.T) {
	for d, want := range map[time.Duration]int{0: 1, time.Second: 1, 60 * time.Second: 1, 61 * time.Second: 2, 14 * time.Minute: 14} {
		if got := RetryMinutes(d); got != want {
			t.Errorf("RetryMinutes(%v) = %d, want %d", d, got, want)
		}
	}
}

func TestMemoryBackendAndFailLimiter(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	b := MemoryBackend{}
	ctx := context.Background()

	rl := b.TokenBucket("login_ip", 2, time.Minute, func() time.Time { return now })
	for range 2 {
		ok, _, err := rl.Allow(ctx, "ip1")
		if err != nil || !ok {
			t.Fatalf("expected token bucket allow, got ok=%v err=%v", ok, err)
		}
	}
	ok, wait, err := rl.Allow(ctx, "ip1")
	if err != nil || ok || wait <= 0 {
		t.Fatalf("expected rate limit after 2, got ok=%v wait=%v err=%v", ok, wait, err)
	}
	if ok, _, err := rl.Check(ctx, "ip_unseen"); err != nil || !ok {
		t.Fatalf("Check on unseen key must allow without spending: ok=%v err=%v", ok, err)
	}
	if ok, w, err := rl.Check(ctx, "ip1"); err != nil || ok || w <= 0 {
		t.Fatalf("Check on exhausted key must report blocked: ok=%v wait=%v err=%v", ok, w, err)
	}

	nilLim := b.TokenBucket("login_default", 1, time.Minute, nil)
	if ok, _, err := nilLim.Check(ctx, "ip2"); err != nil || !ok {
		t.Fatalf("default-clock Check: ok=%v err=%v", ok, err)
	}
	defBackoff := b.Backoff("fail_default", 1, time.Minute, 10*time.Minute, 0, nil)
	if _, _, err := defBackoff.Fail(ctx, "ip2"); err != nil {
		t.Fatalf("default-clock Fail: %v", err)
	}

	fl := b.Backoff("ip_fail", 10, time.Minute, 10*time.Minute, 15*time.Minute, func() time.Time { return now })
	for i := range 9 {
		already, _, err := fl.Fail(ctx, "ip1")
		if err != nil || already {
			t.Fatalf("fail %d unexpected: already=%v err=%v", i, already, err)
		}
	}
	ok, _, err = fl.Check(ctx, "ip1")
	if err != nil || !ok {
		t.Fatalf("9 failures should not block: ok=%v err=%v", ok, err)
	}
	already, wait, err := fl.Fail(ctx, "ip1")
	if err != nil || already || wait != time.Second {
		t.Fatalf("10th failure should arm 1s lockout without returning alreadyBlocked: already=%v wait=%v err=%v", already, wait, err)
	}
	ok, wait, err = fl.Check(ctx, "ip1")
	if err != nil || ok || wait != time.Second {
		t.Fatalf("11th check should block for 1s: ok=%v wait=%v err=%v", ok, wait, err)
	}
	already, wait, err = fl.Fail(ctx, "ip1")
	if err != nil || !already || wait != time.Second {
		t.Fatalf("fail inside active penalty should report alreadyBlocked=true: already=%v wait=%v err=%v", already, wait, err)
	}
	now = now.Add(time.Second)
	already, wait, err = fl.Fail(ctx, "ip1")
	if err != nil || already || wait != 2*time.Second {
		t.Fatalf("post-expiry fail should double to 2s: already=%v wait=%v err=%v", already, wait, err)
	}
	now = now.Add(15*time.Minute + 10*time.Minute + time.Second)
	already, _, err = fl.Fail(ctx, "ip1")
	if err != nil || already {
		t.Fatalf("expected clean reset after inactivity: already=%v err=%v", already, err)
	}
}
