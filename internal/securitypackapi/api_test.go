package securitypackapi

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
	"github.com/deedglass/deedglass/internal/ledger"
	"github.com/deedglass/deedglass/internal/securitypack"
	"github.com/deedglass/deedglass/internal/securitypack/pgsource"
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

func TestRoutesAndTarWriter(t *testing.T) {
	if got := Routes(nil); len(got) != 2 {
		t.Fatalf("len(Routes(nil)) = %d, want 2", len(got))
	}

	rec := httptest.NewRecorder()
	tw := &tarWriter{w: rec}
	if _, err := tw.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(" world")); err != nil {
		t.Fatal(err)
	}
	if !tw.started || rec.Code != http.StatusOK || rec.Body.String() != "hello world" {
		t.Fatalf("started=%v code=%d body=%q", tw.started, rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-tar" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if got := httpx.LogSafe("org_1\nforged"); strings.Contains(got, "\n") || got != "org_1 forged" {
		t.Fatalf("LogSafe = %q", got)
	}
	if got := (&API{Now: func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) }}).now(); got.Year() != 2026 {
		t.Fatalf("now = %v", got)
	}
	zeroAPI := &API{}
	if zeroAPI.now().IsZero() || zeroAPI.log() == nil {
		t.Fatal("default API helpers returned zero")
	}
}

func TestReadinessAndBuildValidation(t *testing.T) {
	org := ids.New[ids.OrgKind]()
	viewer := httpx.Principal{Kind: httpx.KindUser, OrgID: org, UserID: ids.New[ids.UserKind](), Role: httpx.RoleViewer, OrgName: "Acme"}
	admin := httpx.Principal{Kind: httpx.KindUser, OrgID: org, UserID: ids.New[ids.UserKind](), Role: httpx.RoleAdmin, OrgName: "Acme"}
	agentKey := httpx.Principal{Kind: httpx.KindAgentKey, OrgID: org, KeyID: ids.New[ids.APIKeyKind](), AgentID: ids.New[ids.AgentKind](),
		Scopes: []string{httpx.ScopeActionsExecute}, AgentStatus: "active", AgentName: "bot"}

	// nil Source / Ledger -> 503 service_unavailable
	srvNil := httpx.New(httpx.Options{Logger: slog.New(slog.DiscardHandler), Sessions: who{admin}, Keys: who{admin}})
	srvNil.Mount(Routes(&API{})...)
	tsNil := httptest.NewServer(srvNil)
	defer tsNil.Close()
	resp, err := http.Get(tsNil.URL + "/v1/security_pack/readiness")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 {
		t.Fatalf("nil API readiness = %d, want 503", resp.StatusCode)
	}

	// Agent key refused with MsgAgentKey
	srvAgent := httpx.New(httpx.Options{Logger: slog.New(slog.DiscardHandler), Sessions: who{agentKey}, Keys: who{agentKey}})
	srvAgent.Mount(Routes(&API{Source: &pgsource.Source{}, Ledger: &ledger.Ledger{}})...)
	tsAgent := httptest.NewServer(srvAgent)
	defer tsAgent.Close()
	for _, m := range []string{"GET /v1/security_pack/readiness", "POST /v1/security_pack"} {
		verb, path, _ := strings.Cut(m, " ")
		var body io.Reader
		if verb == "POST" {
			body = strings.NewReader(`{}`)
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
		if r.StatusCode != 403 || !strings.Contains(string(b), MsgAgentKey) {
			t.Fatalf("%s agent key = %d %s", m, r.StatusCode, b)
		}
	}

	// Viewer cannot POST /v1/security_pack; admin gets period_days validation and pro_required without Builder.
	srv := httpx.New(httpx.Options{Logger: slog.New(slog.DiscardHandler), Sessions: who{viewer}, Keys: who{viewer}})
	srv.Mount(Routes(&API{Source: &pgsource.Source{}, Ledger: &ledger.Ledger{}, Builder: func() securitypack.Builder { return nil }})...)
	ts := httptest.NewServer(srv)
	defer ts.Close()
	for _, q := range []string{"abc", "6", "366"} {
		r, err := http.Get(ts.URL + "/v1/security_pack/readiness?period_days=" + q)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != 400 || !strings.Contains(string(b), "validation_failed") {
			t.Fatalf("readiness period_days=%s -> %d %s", q, r.StatusCode, b)
		}
	}

	srvAdmin := httpx.New(httpx.Options{Logger: slog.New(slog.DiscardHandler), Sessions: who{admin}, Keys: who{admin}})
	srvAdmin.Mount(Routes(&API{Source: &pgsource.Source{}, Ledger: &ledger.Ledger{}, Builder: func() securitypack.Builder { return nil }})...)
	tsAdmin := httptest.NewServer(srvAdmin)
	defer tsAdmin.Close()
	for _, body := range []string{`{"period_days":6}`, `{"period_days":366}`, `{"extra":1}`} {
		r, err := http.Post(tsAdmin.URL+"/v1/security_pack", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != 400 {
			t.Fatalf("build body %s -> %d, want 400", body, r.StatusCode)
		}
	}
	r, err := http.Post(tsAdmin.URL+"/v1/security_pack", "application/json", strings.NewReader(`{"period_days":90}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 403 || !strings.Contains(string(b), "pro_required") {
		t.Fatalf("nil builder -> %d %s", r.StatusCode, b)
	}
	_ = errors.New
}
