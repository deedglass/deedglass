package weeklyapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/deedglass/deedglass/internal/httpx"
	"github.com/deedglass/deedglass/internal/ids"
	"github.com/deedglass/deedglass/internal/weekly"
	"github.com/deedglass/deedglass/internal/weekly/pgsource"
)

type who struct{ p httpx.Principal }

func (w who) AuthenticateSession(context.Context, *http.Request) (httpx.Principal, error) {
	if w.p.Kind != httpx.KindUser {
		return httpx.Principal{}, httpx.E(httpx.CodeAuthenticationRequired)
	}
	return w.p, nil
}

func (w who) AuthenticateKey(context.Context, string) (httpx.Principal, error) {
	if w.p.Kind == httpx.KindUser || w.p.Kind == "" {
		return httpx.Principal{}, httpx.E(httpx.CodeInvalidAPIKey)
	}
	return w.p, nil
}

func TestOffPageExpiredToken(t *testing.T) {
	key := weekly.OffKeyFrom([]byte("secret-key-32-bytes-long-for-test"))
	org := ids.New[ids.OrgKind]()
	user := ids.New[ids.UserKind]()

	expiredTime := time.Now().Add(-100 * 24 * time.Hour)
	tok, err := weekly.OffTokenWithExpiry(key, org, user, expiredTime)
	if err != nil {
		t.Fatal(err)
	}

	a := &API{
		OffKey:  key,
		Limiter: httpx.NewLimiter(10, time.Minute, nil),
		Source:  &pgsource.Source{},
	}

	req := httptest.NewRequest("GET", "/weekly/off?t="+tok, nil)
	rec := httptest.NewRecorder()

	if err := a.offPage(rec, req); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want %d", rec.Code, http.StatusBadRequest)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "This link has expired") {
		t.Fatalf("expected body to contain 'This link has expired', got: %s", body)
	}
}

func TestOffPageInvalidToken(t *testing.T) {
	key := weekly.OffKeyFrom([]byte("secret-key-32-bytes-long-for-test"))

	a := &API{
		OffKey:  key,
		Limiter: httpx.NewLimiter(10, time.Minute, nil),
		Source:  &pgsource.Source{},
	}

	req := httptest.NewRequest("GET", "/weekly/off?t=bad-token", nil)
	rec := httptest.NewRecorder()

	if err := a.offPage(rec, req); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want %d", rec.Code, http.StatusBadRequest)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "doesn&#39;t work") && !strings.Contains(body, "doesn't work") {
		t.Fatalf("expected body to contain 'doesn't work', got: %s", body)
	}
}

func TestOffPageRateLimit(t *testing.T) {
	key := weekly.OffKeyFrom([]byte("secret-key-32-bytes-long-for-test"))

	a := &API{
		OffKey:  key,
		Limiter: httpx.NewLimiter(2, time.Minute, nil),
		Source:  &pgsource.Source{},
	}

	// 1st request
	req1 := httptest.NewRequest("GET", "/weekly/off?t=x", nil)
	rec1 := httptest.NewRecorder()
	_ = a.offPage(rec1, req1)

	// 2nd request
	req2 := httptest.NewRequest("GET", "/weekly/off?t=x", nil)
	rec2 := httptest.NewRecorder()
	_ = a.offPage(rec2, req2)

	// 3rd request should hit rate limit
	req3 := httptest.NewRequest("GET", "/weekly/off?t=x", nil)
	rec3 := httptest.NewRecorder()
	err := a.offPage(rec3, req3)
	if err == nil {
		t.Fatalf("expected rate limit error, got nil")
	}
	var he *httpx.Error
	if errors.As(err, &he) {
		if he.Code != httpx.CodeRateLimited {
			t.Fatalf("code %s, want %s", he.Code, httpx.CodeRateLimited)
		}
	} else {
		t.Fatalf("expected *httpx.Error, got %T: %v", err, err)
	}
}

func TestPeriodAndRoutesAndValidation(t *testing.T) {
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	if p, err := period("", time.UTC, now); err != nil || p.Kind != weekly.KindWeek {
		t.Fatalf("empty period = %+v, %v", p, err)
	}
	if p, err := period("current", time.UTC, now); err != nil || p.Key != "2026-W44" {
		t.Fatalf("current period = %+v, %v", p, err)
	}
	if p, err := period("2026-10", time.UTC, now); err != nil || p.Kind != weekly.KindMonth {
		t.Fatalf("month period = %+v, %v", p, err)
	}
	if _, err := period("bad-period", time.UTC, now); err == nil {
		t.Fatal("accepted bad period")
	}

	org := ids.New[ids.OrgKind]()
	user := httpx.Principal{Kind: httpx.KindUser, OrgID: org, UserID: ids.New[ids.UserKind](), Role: httpx.RoleViewer, OrgName: "Acme"}
	agentKey := httpx.Principal{Kind: httpx.KindAgentKey, OrgID: org, KeyID: ids.New[ids.APIKeyKind](), AgentID: ids.New[ids.AgentKind](),
		Scopes: []string{httpx.ScopeActionsExecute}, AgentStatus: "active", AgentName: "bot"}
	key := weekly.OffKeyFrom([]byte("secret-key-32-bytes-long-for-test"))

	if got := Routes(nil); len(got) != 4 {
		t.Fatalf("len(Routes(nil)) = %d, want 4", len(got))
	}

	// nil Source -> 503 service_unavailable for /v1/weekly and /v1/weekly/email, and direct /weekly/off calls
	srvNil := httpx.New(httpx.Options{Logger: slog.New(slog.DiscardHandler), Sessions: who{user}, Keys: who{user}})
	srvNil.Mount(Routes(&API{})...)
	tsNil := httptest.NewServer(srvNil)
	defer tsNil.Close()
	if r, err := http.Get(tsNil.URL + "/v1/weekly"); err != nil {
		t.Fatal(err)
	} else {
		r.Body.Close()
		if r.StatusCode != 503 {
			t.Fatalf("nil API GET /v1/weekly = %d, want 503", r.StatusCode)
		}
	}
	if r, err := http.Post(tsNil.URL+"/v1/weekly/email", "application/json", strings.NewReader(`{"weekly_email":false}`)); err != nil {
		t.Fatal(err)
	} else {
		r.Body.Close()
		if r.StatusCode != 503 {
			t.Fatalf("nil API POST /v1/weekly/email = %d, want 503", r.StatusCode)
		}
	}

	// Agent key refused with MsgAgentKey
	srvAgent := httpx.New(httpx.Options{Logger: slog.New(slog.DiscardHandler), Sessions: who{agentKey}, Keys: who{agentKey}})
	srvAgent.Mount(Routes(&API{Source: &pgsource.Source{}, OffKey: key})...)
	tsAgent := httptest.NewServer(srvAgent)
	defer tsAgent.Close()
	for _, ep := range []string{"GET /v1/weekly", "POST /v1/weekly/email"} {
		verb, path, _ := strings.Cut(ep, " ")
		var body io.Reader
		if verb == "POST" {
			body = strings.NewReader(`{"weekly_email":true}`)
		}
		req, _ := http.NewRequest(verb, tsAgent.URL+path, body)
		req.Header.Set("Authorization", "Bearer dg_test_AAAAAAAA_"+strings.Repeat("B", 32))
		if verb == "POST" {
			req.Header.Set("Content-Type", "application/json")
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		want := MsgAgentKey
		if verb == "POST" {
			want = "insufficient_role"
		}
		if r.StatusCode != 403 || !strings.Contains(string(b), want) {
			t.Fatalf("%s agent key = %d %s (want %q)", ep, r.StatusCode, b, want)
		}
	}

	// nil /weekly/off routes -> 503
	for _, r := range []*http.Request{
		httptest.NewRequest("GET", "/weekly/off?t=x", nil),
		httptest.NewRequest("POST", "/weekly/off", strings.NewReader("t=x")),
	} {
		rec := httptest.NewRecorder()
		err := (&API{}).offPage(rec, r)
		if r.Method == "POST" {
			err = (&API{}).off(rec, r)
		}
		var he *httpx.Error
		if !errors.As(err, &he) || he.Code != httpx.CodeServiceUnavailable {
			t.Fatalf("%s nil Source -> %v", r.Method, err)
		}
	}

	// Valid user: setEmail empty body -> 400 validation_failed; POST /weekly/off expired & bad token -> 400 HTML
	a := &API{Source: &pgsource.Source{}, OffKey: key, Limiter: httpx.NewLimiter(10, time.Minute, nil), Now: func() time.Time { return now }}
	srvUser := httpx.New(httpx.Options{Logger: slog.New(slog.DiscardHandler), Sessions: who{user}, Keys: who{user}})
	srvUser.Mount(Routes(a)...)
	tsUser := httptest.NewServer(srvUser)
	defer tsUser.Close()

	if r, err := http.Post(tsUser.URL+"/v1/weekly/email", "application/json", strings.NewReader(`{}`)); err != nil {
		t.Fatal(err)
	} else {
		r.Body.Close()
		if r.StatusCode != 400 {
			t.Fatalf("empty weekly_email -> %d, want 400", r.StatusCode)
		}
	}

	expiredTok, _ := weekly.OffTokenWithExpiry(key, org, user.UserID, now.Add(-time.Hour))
	for name, tok := range map[string]string{"bad": "not-valid", "expired": expiredTok} {
		r, err := http.Post(tsUser.URL+"/weekly/off", "application/x-www-form-urlencoded", strings.NewReader("t="+tok))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != 400 || !strings.Contains(string(b), "<!doctype html>") {
			t.Fatalf("POST /weekly/off (%s) -> %d %s", name, r.StatusCode, b)
		}
	}
	if a.now().Year() != 2026 || a.log() == nil {
		t.Fatal("API helpers unexpected")
	}
}
