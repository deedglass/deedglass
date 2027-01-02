//go:build integration

package ratelimit

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/deedglass/deedglass/internal/deed"
	"github.com/deedglass/deedglass/internal/httpx"
	"github.com/deedglass/deedglass/internal/identity"
	"github.com/deedglass/deedglass/internal/ids"
	"github.com/deedglass/deedglass/internal/ledger"
	"github.com/deedglass/deedglass/internal/store/storetest"
)

type testPod struct {
	srv    *httptest.Server
	svc    *identity.Service
	keys   *identity.KeyAuth
	stopFn func()
}

type fakeMailQueue struct{}

func (fakeMailQueue) Submit(string, string, string, interface{}) bool { return true }

type atomicClock struct{ nsec atomic.Int64 }

func (c *atomicClock) Now() time.Time      { return time.Unix(0, c.nsec.Load()).UTC() }
func (c *atomicClock) Add(d time.Duration) { c.nsec.Add(int64(d)) }

func spawnHACluster(t *testing.T, count int) (*storetest.Env, *atomicClock, []*testPod) {
	t.Helper()
	ctx := context.Background()
	e := storetest.New(t, storetest.Options{MaxConns: 24})
	seed, err := deed.NewSeed(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := deed.NewFileSigner(ids.New[ids.SealKeyKind]().String(), seed)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.DB.RegisterSealKey(ctx, signer.KeyID(), signer.PublicKey()); err != nil {
		t.Fatal(err)
	}
	clock := &atomicClock{}
	clock.nsec.Store(time.Now().UTC().Truncate(time.Second).UnixNano())
	pepper := bytes.Repeat([]byte{9}, 32)
	log := slog.New(slog.DiscardHandler)
	led := ledger.New(e.DB, deed.NewSealer(signer), signer, ledger.WithDev(true), ledger.WithLogger(log))

	pods := make([]*testPod, count)
	for i := range count {
		rl := NewPostgresBackend(e.DB, pepper, log)
		srvURL, _ := url.Parse("https://ha.hospital.internal")
		keys, err := identity.NewKeyAuth(identity.KeyAuthOptions{DB: e.DB, Pepper: pepper, Logger: log, Now: clock.Now, RateLimits: rl})
		if err != nil {
			t.Fatal(err)
		}
		rl.BindListener(keys.Listener())
		svc, err := identity.New(identity.Options{DB: e.DB, Ledger: led, Pepper: pepper, BaseURL: srvURL, Logger: log, Now: clock.Now, RateLimits: rl})
		if err != nil {
			t.Fatal(err)
		}
		svc.AttachKeys(keys)

		rctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); keys.Run(rctx) }()
		stopFn := func() { cancel(); <-done }
		t.Cleanup(stopFn)

		mux := httpx.New(httpx.Options{Logger: log, Sessions: svc, Keys: keys, SCIM: svc, BaseURL: srvURL,
			TrustedProxies: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}})
		mux.Mount(svc.Routes()...)
		mux.Mount(svc.AgentRoutes()...)
		mux.Mount(svc.SCIMRoutes()...)
		ts := httptest.NewServer(mux)
		t.Cleanup(ts.Close)
		pods[i] = &testPod{srv: ts, svc: svc, keys: keys, stopFn: stopFn}

		deadline := time.Now().Add(3 * time.Second)
		for keys.Cache().Bypassed() && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
	}
	return e, clock, pods
}

func doReq(t *testing.T, url, method, path, bearer, body, xff string) (int, http.Header, []byte) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, b
}

func errCode(b []byte) string {
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(b, &env)
	return env.Error.Code
}

func TestMultiPodSharedRateLimiter(t *testing.T) {
	e, clock, pods := spawnHACluster(t, 2)
	podA, podB := pods[0], pods[1]
	ctx := context.Background()

	// 1. KeyAuth invalid API key brute force: 5 bad keys hit Pod A, 5 hit Pod B -> #11 on Pod B AND Pod A return 429 (1x global budget, 0 drift).
	attackerIP := "198.51.100.77"
	for i := range 10 {
		target := podA
		if i >= 5 {
			target = podB
		}
		bad := fmt.Sprintf("dg_live_Bad%05d_%s", i, strings.Repeat("x", 32))
		st, _, b := doReq(t, target.srv.URL, "GET", "/v1/whoami", bad, "", attackerIP)
		if st != 401 || errCode(b) != "invalid_api_key" {
			t.Fatalf("attempt %d: status=%d code=%s body=%s", i+1, st, errCode(b), b)
		}
	}
	st, hdr, b := doReq(t, podB.srv.URL, "GET", "/v1/whoami", "dg_live_Bad99999_"+strings.Repeat("x", 32), "", attackerIP)
	if st != 429 || errCode(b) != "rate_limited" || hdr.Get("Retry-After") != "1" {
		t.Fatalf("11th attempt on Pod B expected 429 Retry-After=1, got st=%d code=%s ra=%q body=%s", st, errCode(b), hdr.Get("Retry-After"), b)
	}
	stA, _, bA := doReq(t, podA.srv.URL, "GET", "/v1/whoami", "dg_live_Bad99998_"+strings.Repeat("x", 32), "", attackerIP)
	if stA != 429 || errCode(bA) != "rate_limited" {
		t.Fatalf("11th attempt check on Pod A expected 429, got st=%d body=%s", stA, bA)
	}

	// Penalty doubles across pods after 1.1s.
	clock.Add(1100 * time.Millisecond)
	st, _, _ = doReq(t, podA.srv.URL, "GET", "/v1/whoami", "dg_live_Bad88888_"+strings.Repeat("x", 32), "", attackerIP)
	if st != 401 {
		t.Fatalf("post-expiry 12th attempt expected 401, got %d", st)
	}
	st, hdr, _ = doReq(t, podB.srv.URL, "GET", "/v1/whoami", "dg_live_Bad88887_"+strings.Repeat("x", 32), "", attackerIP)
	if st != 429 || hdr.Get("Retry-After") != "2" {
		t.Fatalf("doubled penalty across pods expected 429 Retry-After=2, got st=%d ra=%q", st, hdr.Get("Retry-After"))
	}

	// 2. Login email rate limit split across Pod A (3) + Pod B (2) -> #6 trips 429 (1x per-email budget).
	targetEmail := "clinician-ha@hospital.test"
	for i := range 5 {
		target := podA
		if i >= 3 {
			target = podB
		}
		st, _, b := doReq(t, target.srv.URL, "POST", "/v1/auth/login", "", `{"email":"`+targetEmail+`"}`, fmt.Sprintf("203.0.113.%d", i+10))
		if st != 202 {
			t.Fatalf("login %d failed: %d %s", i+1, st, b)
		}
	}
	st, hdr, b = doReq(t, podB.srv.URL, "POST", "/v1/auth/login", "", `{"email":"`+targetEmail+`"}`, "203.0.113.99")
	if st != 429 || errCode(b) != "rate_limited" || hdr.Get("Retry-After") != "720" {
		t.Fatalf("6th login across pods expected 429 Retry-After=720, got st=%d ra=%q body=%s", st, hdr.Get("Retry-After"), b)
	}

	// 3. SCIM invalid bearer brute force split across Pod A (5) + Pod B (5) -> #11 trips 429.
	scimIP := "192.0.2.88"
	for i := range 10 {
		target := podA
		if i >= 5 {
			target = podB
		}
		st, _, b := doReq(t, target.srv.URL, "GET", "/scim/v2/Users", "dgs_scim_BadToken_"+strings.Repeat("y", 24), "", scimIP)
		if st != 401 {
			t.Fatalf("scim attempt %d expected 401, got %d %s", i+1, st, b)
		}
	}
	st, _, b = doReq(t, podB.srv.URL, "GET", "/scim/v2/Users", "dgs_scim_BadToken_"+strings.Repeat("z", 24), "", scimIP)
	if st != 429 {
		t.Fatalf("11th scim attempt on Pod B expected 429, got %d %s", st, b)
	}

	// 4. Verify zero raw IPs or emails exist in deedglass.rate_limits.
	admin := e.Migrator(t)
	rows, err := admin.Query(ctx, `SELECT bucket_key FROM deedglass.rate_limits`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		count++
		for _, raw := range []string{attackerIP, scimIP, targetEmail, "203.0.113"} {
			if strings.Contains(k, raw) {
				t.Fatalf("raw PII %q stored in rate_limits bucket_key %q", raw, k)
			}
		}
	}
	if count == 0 {
		t.Fatal("expected rows in deedglass.rate_limits")
	}

	// 5. Prune only expired unblocked rows.
	if _, err := admin.Exec(ctx, `INSERT INTO deedglass.rate_limits (bucket_key, window_start, hits, tokens, last_seen) VALUES ('old:bucket', now() - interval '2 days', 1, 1, now() - interval '2 days')`); err != nil {
		t.Fatal(err)
	}
	pruned, err := e.DB.PreAuth().PruneRateLimits(ctx, 100)
	if err != nil || pruned < 1 {
		t.Fatalf("PruneRateLimits pruned=%d err=%v", pruned, err)
	}

	// 6. Fail-closed 503 when database drops.
	e.DB.Close()
	st, _, b = doReq(t, podB.srv.URL, "POST", "/v1/auth/login", "", `{"email":"outage@hospital.test"}`, "203.0.113.101")
	if st != 503 || errCode(b) != "service_unavailable" {
		t.Fatalf("expected 503 service_unavailable on DB outage during login, got %d %s", st, b)
	}
	st, _, b = doReq(t, podB.srv.URL, "GET", "/v1/whoami", "dg_live_AnyBadKey"+strings.Repeat("a", 32), "", "203.0.113.102")
	if st != 503 || errCode(b) != "service_unavailable" {
		t.Fatalf("expected 503 service_unavailable on DB outage during invalid key check, got %d %s", st, b)
	}
}
