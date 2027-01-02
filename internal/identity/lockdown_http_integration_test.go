//go:build integration

package identity_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/deedglass/deedglass/internal/identity"
)

// TestLockdownHTTPRoutes verifies S14 session-only HTTP lockdown routes:
// GET /v1/org/lockdown (viewer+), POST /v1/org/lockdown/on (admin+),
// POST /v1/org/lockdown/off-request (admin+), POST /v1/org/lockdown/off-ack (distinct second admin+).
// API keys are refused; same-user multi-session countersign returns 403 countersign_same_person;
// host-pinned LockdownPinned returns 409 lockdown_pinned_by_config.
func TestLockdownHTTPRoutes(t *testing.T) {
	w := newWorld(t)
	c, priya := w.org(t, "Acme Health", "priya@acme.test")
	_, sam := w.invite(t, priya, "sam@acme.test", "admin")
	_, bob := w.invite(t, priya, "bob@acme.test", "viewer")

	// Mint a second distinct browser session for Priya to prove user-ID (not session-ID) two-person enforcement.
	l2, err := w.svc.IssueLink(ctx, "priya@acme.test", c.Org.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	priyaSecond := w.browser(t)
	priyaSecond.signInWithToken(tokenOf(l2.Link))

	// Mint an admin API key to confirm all lockdown HTTP routes reject bearer keys (Session-only).
	var adminKey struct {
		Secret string `json:"secret"`
	}
	if r := priya.do("POST", "/v1/org/keys", `{"name":"ci-admin"}`); r.status != 201 {
		t.Fatalf("create admin key: %d %s", r.status, r.body)
	} else {
		r.json(t, &adminKey)
	}
	callWithKey := func(method, path string) int {
		t.Helper()
		var body io.Reader
		if method != http.MethodGet {
			body = strings.NewReader(`{}`)
		}
		req, _ := http.NewRequest(method, w.ts.URL+path, body)
		req.Header.Set("Authorization", "Bearer "+adminKey.Secret)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	for _, tc := range [][2]string{
		{"GET", "/v1/org/lockdown"},
		{"POST", "/v1/org/lockdown/on"},
		{"POST", "/v1/org/lockdown/off-request"},
		{"POST", "/v1/org/lockdown/off-ack"},
	} {
		if code := callWithKey(tc[0], tc[1]); code != 403 {
			t.Fatalf("%s %s with API key = %d, want 403", tc[0], tc[1], code)
		}
	}

	// Viewer reads status (200) and is refused mutations (403).
	var st identity.LockdownStatus
	if r := bob.do("GET", "/v1/org/lockdown", ""); r.status != 200 {
		t.Fatalf("viewer GET: %d %s", r.status, r.body)
	} else {
		r.json(t, &st)
	}
	if st.Pinned || st.OrgSetting || st.OffRequest != nil {
		t.Fatalf("initial status: %+v", st)
	}
	if r := bob.do("POST", "/v1/org/lockdown/on", `{}`); r.status != 403 {
		t.Fatalf("viewer POST on: %d %s", r.status, r.body)
	}

	// Request unlock while lockdown is off -> 409 lockdown_off.
	if r := priya.do("POST", "/v1/org/lockdown/off-request", `{}`); r.status != 409 || r.code() != "lockdown_off" {
		t.Fatalf("off-request while off: %d %s", r.status, r.body)
	}

	// Turn lockdown on (idempotent on repeat).
	if r := priya.do("POST", "/v1/org/lockdown/on", `{"reason":"incident containment"}`); r.status != 200 {
		t.Fatalf("on: %d %s", r.status, r.body)
	} else {
		r.json(t, &st)
	}
	if !st.OrgSetting || st.ChangedDeed == nil || !strings.HasPrefix(*st.ChangedDeed, "deed_") {
		t.Fatalf("expected org_setting=true and deed after on: %+v", st)
	}
	if n := adminActions(t, w, c.Org.ID)["org.updated"]; n != 1 {
		t.Fatalf("expected 1 org.updated deed, got %d", n)
	}
	if r := priya.do("POST", "/v1/org/lockdown/on", `{}`); r.status != 200 {
		t.Fatalf("repeat on: %d %s", r.status, r.body)
	}
	if n := adminActions(t, w, c.Org.ID)["org.updated"]; n != 1 {
		t.Fatalf("repeat on sealed extra deed: %d", n)
	}

	// Countersign before off-request -> 409 lockdown_no_off_request.
	if r := sam.do("POST", "/v1/org/lockdown/off-ack", `{}`); r.status != 409 || r.code() != "lockdown_no_off_request" {
		t.Fatalf("ack without request: %d %s", r.status, r.body)
	}

	// Requester opens unlock window; same user on same OR second session cannot countersign.
	if r := priya.do("POST", "/v1/org/lockdown/off-request", `{"reason":"change window"}`); r.status != 200 {
		t.Fatalf("off-request: %d %s", r.status, r.body)
	} else {
		r.json(t, &st)
	}
	if !st.OrgSetting || st.OffRequest == nil || st.OffRequest.Email != "priya@acme.test" {
		t.Fatalf("after off-request: %+v", st)
	}
	if n := adminActions(t, w, c.Org.ID)["lockdown.off_requested"]; n != 1 {
		t.Fatalf("expected 1 lockdown.off_requested deed, got %d", n)
	}
	if r := priya.do("POST", "/v1/org/lockdown/off-ack", `{}`); r.status != 403 || r.code() != "countersign_same_person" {
		t.Fatalf("same session countersign: %d %s", r.status, r.body)
	}
	if r := priyaSecond.do("POST", "/v1/org/lockdown/off-ack", `{}`); r.status != 403 || r.code() != "countersign_same_person" {
		t.Fatalf("same user second session countersign: %d %s", r.status, r.body)
	}

	// Distinct second admin countersigns -> unlocks cleanly and seals org.updated deed.
	if r := sam.do("POST", "/v1/org/lockdown/off-ack", `{"reason":"verified safe to resume"}`); r.status != 200 {
		t.Fatalf("second admin off-ack: %d %s", r.status, r.body)
	} else {
		r.json(t, &st)
	}
	if st.OrgSetting || st.OffRequest != nil || st.ChangedDeed == nil || !strings.HasPrefix(*st.ChangedDeed, "deed_") {
		t.Fatalf("expected unlocked status with deed: %+v", st)
	}
	if n := adminActions(t, w, c.Org.ID)["org.updated"]; n != 2 {
		t.Fatalf("expected 2 org.updated deeds after unlock, got %d", n)
	}
	if r := sam.do("GET", "/v1/org/lockdown", ""); r.status != 200 {
		t.Fatalf("final GET: %d %s", r.status, r.body)
	} else {
		r.json(t, &st)
	}
	if st.OrgSetting || st.OffRequest != nil {
		t.Fatalf("persisted status after unlock: %+v", st)
	}
}

func TestLockdownHTTPPinnedByConfig(t *testing.T) {
	w := newWorld(t, func(o *identity.Options) { o.LockdownPinned = true })
	_, priya := w.org(t, "Pinned Clinic", "priya@pinned.test")
	_, sam := w.invite(t, priya, "sam@pinned.test", "admin")

	var st identity.LockdownStatus
	if r := priya.do("GET", "/v1/org/lockdown", ""); r.status != 200 {
		t.Fatalf("GET: %d %s", r.status, r.body)
	} else {
		r.json(t, &st)
	}
	if !st.Pinned {
		t.Fatalf("expected pinned=true: %+v", st)
	}
	if r := priya.do("POST", "/v1/org/lockdown/off-request", `{}`); r.status != 409 || r.code() != "lockdown_pinned_by_config" {
		t.Fatalf("pinned off-request: %d %s", r.status, r.body)
	}
	if r := sam.do("POST", "/v1/org/lockdown/off-ack", `{}`); r.status != 409 || r.code() != "lockdown_pinned_by_config" {
		t.Fatalf("pinned off-ack: %d %s", r.status, r.body)
	}
}
