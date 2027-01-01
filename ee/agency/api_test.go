package agency

import (
	"context"
	"encoding/json"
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
)

type apiSession struct{ p httpx.Principal }

func (s apiSession) AuthenticateSession(context.Context, *http.Request) (httpx.Principal, error) {
	if s.p.Kind != httpx.KindUser {
		return httpx.Principal{}, httpx.E(httpx.CodeAuthenticationRequired)
	}
	return s.p, nil
}

func (s apiSession) AuthenticateKey(context.Context, string) (httpx.Principal, error) {
	return httpx.Principal{}, httpx.E(httpx.CodeInvalidAPIKey)
}

func TestPeriodParam(t *testing.T) {
	now := time.Date(2026, 10, 28, 10, 0, 0, 0, time.UTC)
	for _, q := range []string{"", "current", "2026-W43", "2026-10"} {
		if p, err := PeriodParam(q, now); err != nil || p.Key == "" {
			t.Fatalf("PeriodParam(%q) = %+v, %v", q, p, err)
		}
	}
	if _, err := PeriodParam("nope", now); err == nil {
		t.Fatal("accepted bad period")
	}
}

func TestRoutesAndList(t *testing.T) {
	if got := Routes(nil); len(got) != 1 {
		t.Fatalf("len(Routes(nil)) = %d, want 1", len(got))
	}
	org := ids.New[ids.OrgKind]()
	user := ids.New[ids.UserKind]()
	viewer := httpx.Principal{Kind: httpx.KindUser, OrgID: org, UserID: user, Role: httpx.RoleViewer, OrgName: "Agency"}

	// nil API -> 503
	srvNil := httpx.New(httpx.Options{Logger: slog.New(slog.DiscardHandler), Sessions: apiSession{viewer}, Keys: apiSession{viewer}})
	srvNil.Mount(Routes(nil)...)
	tsNil := httptest.NewServer(srvNil)
	defer tsNil.Close()
	if r, err := http.Get(tsNil.URL + "/v1/clients"); err != nil {
		t.Fatal(err)
	} else {
		r.Body.Close()
		if r.StatusCode != 503 {
			t.Fatalf("nil API = %d, want 503", r.StatusCode)
		}
	}

	// Allowed() == false -> 403 pro_required
	rd := &fakeReader{rows: map[ids.OrgID]Row{
		org: {Object: "client", Org: org.String(), Slug: "acme", Name: "Acme", Role: "owner"},
	}}
	membersFn := func(context.Context, ids.OrgID, ids.UserID) ([]Membership, error) {
		return []Membership{{OrgID: org, Role: "owner", Status: "active", OrgStatus: "active"}}, nil
	}
	srvLocked := httpx.New(httpx.Options{Logger: slog.New(slog.DiscardHandler), Sessions: apiSession{viewer}, Keys: apiSession{viewer}})
	srvLocked.Mount(Routes(&API{Reader: rd, Memberships: membersFn, Allowed: func() bool { return false }})...)
	tsLocked := httptest.NewServer(srvLocked)
	defer tsLocked.Close()
	if r, err := http.Get(tsLocked.URL + "/v1/clients"); err != nil {
		t.Fatal(err)
	} else {
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != 403 || !strings.Contains(string(b), "pro_required") {
			t.Fatalf("locked = %d %s", r.StatusCode, b)
		}
	}

	// Allowed() == true: validation errors + 200 list
	srv := httpx.New(httpx.Options{Logger: slog.New(slog.DiscardHandler), Sessions: apiSession{viewer}, Keys: apiSession{viewer}})
	srv.Mount(Routes(&API{
		Reader:      rd,
		Memberships: membersFn,
		Allowed:     func() bool { return true },
		Now:         func() time.Time { return time.Date(2026, 10, 28, 10, 0, 0, 0, time.UTC) },
	})...)
	ts := httptest.NewServer(srv)
	defer ts.Close()

	for _, q := range []string{"?period=bad", "?limit=0", "?limit=201", "?limit=abc", "?cursor=org_00000000000000000000000000"} {
		r, err := http.Get(ts.URL + "/v1/clients" + q)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != 400 {
			t.Fatalf("GET /v1/clients%s = %d, want 400", q, r.StatusCode)
		}
	}

	r, err := http.Get(ts.URL + "/v1/clients?period=2026-W43&limit=10")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("GET /v1/clients = %d %s", r.StatusCode, b)
	}
	var got List
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Total != 1 || len(got.Data) != 1 || got.Data[0].Slug != "acme" || got.Period.Key != "2026-W43" {
		t.Fatalf("unexpected list: %+v", got)
	}

	// Memberships error returns 500
	srvErr := httpx.New(httpx.Options{Logger: slog.New(slog.DiscardHandler), Sessions: apiSession{viewer}, Keys: apiSession{viewer}})
	srvErr.Mount(Routes(&API{
		Reader:      rd,
		Memberships: func(context.Context, ids.OrgID, ids.UserID) ([]Membership, error) { return nil, errors.New("boom") },
		Allowed:     func() bool { return true },
	})...)
	tsErr := httptest.NewServer(srvErr)
	defer tsErr.Close()
	if r, err := http.Get(tsErr.URL + "/v1/clients"); err != nil {
		t.Fatal(err)
	} else {
		r.Body.Close()
		if r.StatusCode != 500 {
			t.Fatalf("memberships err = %d, want 500", r.StatusCode)
		}
	}
	_ = weekly.KindWeek
}
