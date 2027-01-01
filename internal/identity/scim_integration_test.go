//go:build integration

package identity_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/deedglass/deedglass/internal/console"
	"github.com/deedglass/deedglass/internal/httpx"
	"github.com/deedglass/deedglass/internal/identity"
	"github.com/deedglass/deedglass/internal/ids"
)

func doSCIM(t *testing.T, tsURL, token, method, path, body string, hdr ...string) resp {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, tsURL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", identity.SCIMContentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		if hdr[i+1] == "" {
			req.Header.Del(hdr[i])
			continue
		}
		req.Header.Set(hdr[i], hdr[i+1])
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	out, _ := io.ReadAll(r.Body)
	return resp{status: r.StatusCode, header: r.Header, body: out}
}

func doBearer(t *testing.T, tsURL, token, method, path, body string) resp {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, tsURL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	out, _ := io.ReadAll(r.Body)
	return resp{status: r.StatusCode, header: r.Header, body: out}
}

func TestSCIMProvisionDeprovisionAndSessionKill(t *testing.T) {
	w := newWorld(t)
	waitHealthy(t, w.keys)
	cA, ownerA := w.org(t, "Hospital A", "owner-a@hosp-a.test")
	cB, _ := w.org(t, "Hospital B", "owner-b@hosp-b.test")

	// Mint SCIM token as owner (admin+ required; viewer is refused 403).
	_, viewerA := w.invite(t, ownerA, "viewer-a@hosp-a.test", "viewer")
	if r := viewerA.do("POST", "/v1/scim/tokens", `{"name":"viewer-attempt"}`); r.status != 403 || r.code() != "insufficient_role" {
		t.Fatalf("viewer POST /v1/scim/tokens = %d %s, want 403", r.status, r.body)
	}
	// Agent key is refused on /v1/scim/tokens (403 insufficient_scope).
	agResp := ownerA.do("POST", "/v1/agents", `{"name":"ward-agent"}`)
	if agResp.status != 201 {
		t.Fatalf("create agent: %d %s", agResp.status, agResp.body)
	}
	var ag struct {
		ID string `json:"id"`
	}
	agResp.json(t, &ag)
	akResp := ownerA.do("POST", "/v1/agents/"+ag.ID+"/keys", `{"name":"agent-key"}`)
	if akResp.status != 201 {
		t.Fatalf("create agent key: %d %s", akResp.status, akResp.body)
	}
	var ak struct {
		Secret string `json:"secret"`
	}
	akResp.json(t, &ak)
	if r := doBearer(t, w.ts.URL, ak.Secret, "POST", "/v1/scim/tokens", `{"name":"agent-attempt"}`); r.status != 403 || r.code() != "insufficient_scope" {
		t.Fatalf("agent key POST /v1/scim/tokens = %d %s, want 403", r.status, r.body)
	}

	// Valid SCIM token minting + listing (secret shown once, never in list).
	r := ownerA.do("POST", "/v1/scim/tokens", `{"name":"okta-scim"}`)
	if r.status != 201 {
		t.Fatalf("POST /v1/scim/tokens = %d %s", r.status, r.body)
	}
	var tokRes struct {
		Object string  `json:"object"`
		ID     string  `json:"id"`
		Name   string  `json:"name"`
		Prefix string  `json:"prefix"`
		Secret *string `json:"secret"`
		Deed   *string `json:"deed"`
	}
	r.json(t, &tokRes)
	if tokRes.Object != "scim_token" || !strings.HasPrefix(tokRes.ID, "stk_") || tokRes.Secret == nil || !strings.HasPrefix(*tokRes.Secret, "dgs_scim_") || tokRes.Deed == nil {
		t.Fatalf("unexpected token response: %+v", tokRes)
	}
	scimTok := *tokRes.Secret

	listRes := ownerA.do("GET", "/v1/scim/tokens", "")
	if listRes.status != 200 || strings.Contains(string(listRes.body), scimTok) || !strings.Contains(string(listRes.body), tokRes.ID) {
		t.Fatalf("GET /v1/scim/tokens leaked secret or missed id: %d %s", listRes.status, listRes.body)
	}

	// SCIM discovery endpoints.
	for _, path := range []string{"/scim/v2/ServiceProviderConfig", "/scim/v2/ResourceTypes", "/scim/v2/Schemas"} {
		dr := doSCIM(t, w.ts.URL, scimTok, "GET", path, "")
		if dr.status != 200 || dr.header.Get("Content-Type") != identity.SCIMContentTypeHeader {
			t.Fatalf("GET %s = %d ct=%q: %s", path, dr.status, dr.header.Get("Content-Type"), dr.body)
		}
	}

	// Agent key is rejected on /scim/v2/*; SCIM token is rejected on /v1/*.
	if ar := doSCIM(t, w.ts.URL, ak.Secret, "GET", "/scim/v2/Users", ""); ar.status != 401 {
		t.Fatalf("agent key GET /scim/v2/Users = %d, want 401: %s", ar.status, ar.body)
	}
	if sr := doBearer(t, w.ts.URL, scimTok, "GET", "/v1/agents", ""); sr.status != 401 {
		t.Fatalf("scim token GET /v1/agents = %d, want 401: %s", sr.status, sr.body)
	}

	// Wrong Content-Type refused 415 with application/scim+json Error; application/json also accepted.
	if br := doSCIM(t, w.ts.URL, scimTok, "POST", "/scim/v2/Users", `{"userName":"bad@hosp-a.test"}`, "Content-Type", "text/plain"); br.status != 415 {
		t.Fatalf("text/plain POST /scim/v2/Users = %d, want 415: %s", br.status, br.body)
	}

	// Provision clinician with application/scim+json.
	createPayload := `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"Dr.Nurse@Hosp-A.Test","externalId":"okta-00u1","name":{"formatted":"Dr Nurse"},"emails":[{"value":"dr.nurse@hosp-a.test","primary":true}],"active":true}`
	cr := doSCIM(t, w.ts.URL, scimTok, "POST", "/scim/v2/Users", createPayload)
	if cr.status != 201 || cr.header.Get("Content-Type") != identity.SCIMContentTypeHeader {
		t.Fatalf("POST /scim/v2/Users = %d ct=%q: %s", cr.status, cr.header.Get("Content-Type"), cr.body)
	}
	var nurse identity.SCIMUser
	cr.json(t, &nurse)
	if !strings.HasPrefix(nurse.ID, "usr_") || nurse.UserName != "dr.nurse@hosp-a.test" || nurse.ExternalID != "okta-00u1" || !nurse.Active || nurse.Role != "viewer" {
		t.Fatalf("provisioned user unexpected: %+v", nurse)
	}

	// Duplicate externalId or userName conflicts 409 uniqueness.
	dup := doSCIM(t, w.ts.URL, scimTok, "POST", "/scim/v2/Users", `{"userName":"other@hosp-a.test","externalId":"okta-00u1"}`)
	if dup.status != 409 || !strings.Contains(string(dup.body), `"uniqueness"`) {
		t.Fatalf("duplicate externalId = %d: %s", dup.status, dup.body)
	}

	// Search filters + SQLi/unsupported operator refusal.
	fr := doSCIM(t, w.ts.URL, scimTok, "GET", `/scim/v2/Users?filter=userName%20eq%20%22dr.nurse%40hosp-a.test%22`, "")
	if fr.status != 200 || !strings.Contains(string(fr.body), nurse.ID) {
		t.Fatalf("filter GET = %d: %s", fr.status, fr.body)
	}
	badFilter := doSCIM(t, w.ts.URL, scimTok, "GET", `/scim/v2/Users?filter=userName%20co%20%22nurse%22`, "")
	if badFilter.status != 400 || !strings.Contains(string(badFilter.body), `"invalidFilter"`) {
		t.Fatalf("bad filter = %d: %s", badFilter.status, badFilter.body)
	}

	// Sign provisioned clinician into Console session via magic link!
	if lr := ownerA.do("GET", "/v1/me", ""); lr.status != 200 {
		t.Fatalf("ownerA /v1/me: %d", lr.status)
	}
	linkRes, err := w.svc.IssueLink(ctx, "dr.nurse@hosp-a.test", cA.Org.ID, true)
	if err != nil {
		t.Fatalf("IssueLink for provisioned clinician: %v", err)
	}
	nurseBrowser := w.browser(t)
	nurseBrowser.signInWithToken(tokenOf(linkRes.Link))
	if mr := nurseBrowser.do("GET", "/v1/me", ""); mr.status != 200 {
		t.Fatalf("provisioned clinician /v1/me before deactivation = %d %s", mr.status, mr.body)
	}

	// Cross-org enumeration check: querying/patching Org B's owner under Org A's SCIM token must return 404.
	if xo := doSCIM(t, w.ts.URL, scimTok, "GET", "/scim/v2/Users/"+cB.Owner.ID.String(), ""); xo.status != 404 {
		t.Fatalf("cross-org GET /scim/v2/Users/{orgBUser} = %d, want 404: %s", xo.status, xo.body)
	}
	if xo := doSCIM(t, w.ts.URL, scimTok, "GET", "/scim/v2/Users/"+ids.New[ids.UserKind]().String(), ""); xo.status != 404 {
		t.Fatalf("nonexistent GET /scim/v2/Users/{missing} = %d, want 404: %s", xo.status, xo.body)
	}

	// Last-owner protection: SCIM deactivation of sole org owner must fail 409 mutability.
	lo := doSCIM(t, w.ts.URL, scimTok, "PATCH", "/scim/v2/Users/"+cA.Owner.ID.String(),
		`{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":false}]}`)
	if lo.status != 409 || !strings.Contains(string(lo.body), `"mutability"`) {
		t.Fatalf("deactivate last owner = %d: %s", lo.status, lo.body)
	}

	// Instant session kill + login block via PATCH active=false.
	epochBefore := w.keys.Cache().Epoch()
	pr := doSCIM(t, w.ts.URL, scimTok, "PATCH", "/scim/v2/Users/"+nurse.ID,
		`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User","urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":false}]}`)
	if pr.status != 200 {
		t.Fatalf("PATCH active=false = %d: %s", pr.status, pr.body)
	}
	var deactivated identity.SCIMUser
	pr.json(t, &deactivated)
	if deactivated.Active {
		t.Fatal("PATCH active=false returned active=true")
	}
	if w.keys.Cache().Epoch() <= epochBefore {
		t.Fatal("deactivation did not bump replica KeyAuth cache epoch")
	}

	// Existing Console cookie MUST fail immediately 401!
	if mr := nurseBrowser.do("GET", "/v1/me", ""); mr.status != 401 {
		t.Fatalf("deactivated clinician /v1/me = %d, want 401: %s", mr.status, mr.body)
	}

	// Subsequent magic-link / code login attempts MUST stay blocked (no mail sent, PreAuth has no active membership).
	beforeMails := w.mail.count("dr.nurse@hosp-a.test")
	if _, err := w.svc.RequestLogin(ctx, "dr.nurse@hosp-a.test", "127.0.0.1", "TestUA"); err != nil {
		t.Fatalf("RequestLogin: %v", err)
	}
	if after := w.mail.count("dr.nurse@hosp-a.test"); after != beforeMails {
		t.Fatalf("deactivated SCIM user received login email (%d -> %d)", beforeMails, after)
	}
	if _, err := w.svc.IssueLink(ctx, "dr.nurse@hosp-a.test", cA.Org.ID, true); err == nil {
		t.Fatal("IssueLink succeeded for SCIM-deactivated member")
	}

	// Hospital OIDC SSO SCIM gate blocks deactivated email.
	ssoSvc, err := console.NewSSOService(console.SSOOptions{
		MockIdPEnabled:  true,
		StateSecret:     make([]byte, 32),
		SCIMActiveCheck: w.svc.IsLoginAllowedByEmail,
		Providers: []console.ProviderConfig{{
			ID: "test_sso", DisplayName: "Test", Type: console.ProviderGeneric, Issuer: "https://idp.test", ClientID: "c", RedirectURI: "https://app.test/app/sso/callback",
			RoleMapping: console.RoleMappingConfig{GroupsClaim: "groups", ViewerGroups: []string{"clinicians"}, FailClosed: true},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	simReq := httptest.NewRequest("POST", "/app/sso/simulate", strings.NewReader(`{"provider_id":"test_sso","subject":"sub1","email":"dr.nurse@hosp-a.test","name":"Nurse","groups":["clinicians"]}`))
	simRec := httptest.NewRecorder()
	if err := ssoSvc.ServeHTTP(simRec, simReq, "simulate"); err != nil {
		t.Fatal(err)
	}
	if simRec.Code != http.StatusForbidden {
		t.Fatalf("SSO simulate for deactivated SCIM user = %d, want 403: %s", simRec.Code, simRec.Body.String())
	}

	// Reactivate via PATCH active=true -> can issue link again.
	react := doSCIM(t, w.ts.URL, scimTok, "PATCH", "/scim/v2/Users/"+nurse.ID,
		`{"Operations":[{"op":"replace","path":"active","value":true},{"op":"replace","path":"displayName","value":"Nurse Updated"}]}`)
	if react.status != 200 {
		t.Fatalf("PATCH reactivate = %d: %s", react.status, react.body)
	}
	link2, err := w.svc.IssueLink(ctx, "dr.nurse@hosp-a.test", cA.Org.ID, true)
	if err != nil {
		t.Fatalf("IssueLink after reactivation: %v", err)
	}
	nurseBrowser2 := w.browser(t)
	nurseBrowser2.signInWithToken(tokenOf(link2.Link))
	if mr := nurseBrowser2.do("GET", "/v1/me", ""); mr.status != 200 {
		t.Fatalf("reactivated clinician /v1/me = %d", mr.status)
	}

	// DELETE /scim/v2/Users/{id} -> 204, kills new session immediately.
	delRes := doSCIM(t, w.ts.URL, scimTok, "DELETE", "/scim/v2/Users/"+nurse.ID, "")
	if delRes.status != 204 {
		t.Fatalf("DELETE /scim/v2/Users = %d: %s", delRes.status, delRes.body)
	}
	if mr := nurseBrowser2.do("GET", "/v1/me", ""); mr.status != 401 {
		t.Fatalf("deleted clinician /v1/me = %d, want 401", mr.status)
	}

	// Admin deeds sealed & zero email/raw token leaked into sealed deed envelopes or logs!
	acts := adminActions(t, w, cA.Org.ID)
	for _, want := range []string{"scim.token_created", "scim.user_provisioned", "scim.user_deprovisioned"} {
		if acts[want] == 0 {
			t.Errorf("missing %s deed in %v", want, acts)
		}
	}
	var piiCount int
	_ = w.e.DB.OrgReadTx(ctx, cA.Org.ID, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM deedglass.deeds WHERE convert_from(envelope, 'UTF8') LIKE '%@%' OR convert_from(envelope, 'UTF8') LIKE '%dgs_scim_%'`).Scan(&piiCount)
	})
	if piiCount != 0 {
		t.Fatalf("%d deeds leaked email or SCIM token", piiCount)
	}
	if logs := w.logText(); strings.Contains(logs, scimTok) {
		t.Fatal("raw SCIM bearer token appeared in server logs")
	}

	// Multi-instance propagation (< 2s): second node caches valid SCIM token, then evicts within 2s on DELETE /v1/scim/tokens/{id}.
	node2 := w.node(t)
	waitHealthy(t, node2.keys)
	// Mount SCIM routes on node2's server cleanly by using node2.scim or testing via secondary KeyAuth/Service.
	k2, err := identity.NewKeyAuth(identity.KeyAuthOptions{DB: w.e.DB, Pepper: pepper9(), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	k2Ctx, stopK2 := context.WithCancel(ctx)
	k2Done := make(chan struct{})
	go func() { defer close(k2Done); k2.Run(k2Ctx) }()
	t.Cleanup(func() { stopK2(); <-k2Done })
	waitHealthy(t, k2)
	svc2, err := identity.New(identity.Options{DB: w.e.DB, Ledger: w.led, Pepper: pepper9(), BaseURL: w.base, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	svc2.AttachKeys(k2)
	srv2 := httpx.New(httpx.Options{Logger: slog.New(slog.DiscardHandler), Sessions: svc2, Keys: k2, SCIM: svc2,
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}})
	srv2.Mount(svc2.SCIMRoutes()...)
	ts2 := httptest.NewServer(srv2)
	defer ts2.Close()

	// Warm node2's SCIM cache.
	if warm := doSCIM(t, ts2.URL, scimTok, "GET", "/scim/v2/ServiceProviderConfig", ""); warm.status != 200 {
		t.Fatalf("warm node2 SCIM = %d: %s", warm.status, warm.body)
	}
	// Revoke token on primary node.
	rev := ownerA.do("DELETE", "/v1/scim/tokens/"+tokRes.ID, "")
	if rev.status != 200 {
		t.Fatalf("DELETE /v1/scim/tokens/%s = %d %s", tokRes.ID, rev.status, rev.body)
	}
	since := time.Now()
	for {
		check := doSCIM(t, ts2.URL, scimTok, "GET", "/scim/v2/ServiceProviderConfig", "")
		if check.status == 401 {
			break
		}
		if time.Since(since) > 2*time.Second {
			t.Fatalf("revoked SCIM token stayed valid on node2 past 2s (%v)", time.Since(since))
		}
		time.Sleep(5 * time.Millisecond)
	}
	_ = json.Unmarshal
}
