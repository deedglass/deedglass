//go:build integration

package identity_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/deedglass/deedglass/internal/identity"
	"github.com/deedglass/deedglass/internal/ids"
)

func TestSCIMGroupsLifecycleEntraOktaAndCrossOrg(t *testing.T) {
	w := newWorld(t)
	waitHealthy(t, w.keys)
	cA, ownerA := w.org(t, "Hospital Alpha", "owner-a@hosp-alpha.test")
	_, ownerB := w.org(t, "Hospital Beta", "owner-b@hosp-beta.test")

	// Mint SCIM tokens for Org A and Org B.
	mintSCIM := func(b *browser, name string) string {
		r := b.do("POST", "/v1/scim/tokens", `{"name":"`+name+`"}`)
		if r.status != 201 {
			t.Fatalf("POST /v1/scim/tokens = %d %s", r.status, r.body)
		}
		var out struct {
			Secret string `json:"secret"`
		}
		r.json(t, &out)
		return out.Secret
	}
	tokA := mintSCIM(ownerA, "okta-alpha")
	tokB := mintSCIM(ownerB, "entra-beta")

	// Discovery documents must advertise Group resourceType & schema cleanly.
	rt := doSCIM(t, w.ts.URL, tokA, "GET", "/scim/v2/ResourceTypes", "")
	if rt.status != 200 || !strings.Contains(string(rt.body), `"Group"`) {
		t.Fatalf("ResourceTypes missing Group: %d %s", rt.status, rt.body)
	}
	sc := doSCIM(t, w.ts.URL, tokA, "GET", "/scim/v2/Schemas", "")
	if sc.status != 200 || !strings.Contains(string(sc.body), `urn:ietf:params:scim:schemas:core:2.0:Group`) {
		t.Fatalf("Schemas missing Group: %d %s", sc.status, sc.body)
	}

	// Provision two clinicians in Org A and one foreign clinician in Org B.
	createUser := func(tok, email, name, ext string) identity.SCIMUser {
		r := doSCIM(t, w.ts.URL, tok, "POST", "/scim/v2/Users",
			`{"userName":"`+email+`","externalId":"`+ext+`","displayName":"`+name+`","active":true}`)
		if r.status != 201 {
			t.Fatalf("createUser %s = %d %s", email, r.status, r.body)
		}
		var u identity.SCIMUser
		r.json(t, &u)
		return u
	}
	maya := createUser(tokA, "maya@hosp-alpha.test", "Dr. Maya", "ext-maya")
	raj := createUser(tokA, "raj@hosp-alpha.test", "Dr. Raj", "ext-raj")
	foreign := createUser(tokB, "foreign@hosp-beta.test", "Dr. Foreign", "ext-foreign")

	// Reject foreign user ID or non-existent user ID in POST /scim/v2/Groups.
	badCreate := doSCIM(t, w.ts.URL, tokA, "POST", "/scim/v2/Groups",
		`{"displayName":"Clinicians","externalId":"grp-clinicians","members":[{"value":"`+maya.ID+`"},{"value":"`+foreign.ID+`"}]}`)
	if badCreate.status != 400 && badCreate.status != 404 {
		t.Fatalf("foreign group member POST = %d, want 400/404: %s", badCreate.status, badCreate.body)
	}

	// Create Clinicians group (normalized slug: "clinicians") with Dr. Maya & Dr. Raj.
	cg := doSCIM(t, w.ts.URL, tokA, "POST", "/scim/v2/Groups",
		`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"Clinicians","externalId":"grp-clinicians","members":[{"value":"`+maya.ID+`"},{"value":"`+raj.ID+`"},{"value":"`+maya.ID+`"}]}`)
	if cg.status != 201 || cg.header.Get("Content-Type") != identity.SCIMContentTypeHeader {
		t.Fatalf("POST /scim/v2/Groups = %d ct=%q: %s", cg.status, cg.header.Get("Content-Type"), cg.body)
	}
	var grp identity.SCIMGroup
	cg.json(t, &grp)
	if !strings.HasPrefix(grp.ID, "sgrp_") || grp.DisplayName != "Clinicians" || grp.Slug != "clinicians" || len(grp.Members) != 2 {
		t.Fatalf("unexpected group: %+v", grp)
	}

	// Normalized slug collision must fail 409 uniqueness.
	dupSlug := doSCIM(t, w.ts.URL, tokA, "POST", "/scim/v2/Groups", `{"displayName":"  Clinicians! "}`)
	if dupSlug.status != 409 || !strings.Contains(string(dupSlug.body), `"uniqueness"`) {
		t.Fatalf("slug collision = %d, want 409 uniqueness: %s", dupSlug.status, dupSlug.body)
	}

	// Filter GET /scim/v2/Groups & invalidFilter rejection.
	lg := doSCIM(t, w.ts.URL, tokA, "GET", `/scim/v2/Groups?filter=displayName%20eq%20%22Clinicians%22`, "")
	if lg.status != 200 || !strings.Contains(string(lg.body), grp.ID) {
		t.Fatalf("filtered list groups = %d: %s", lg.status, lg.body)
	}
	if badF := doSCIM(t, w.ts.URL, tokA, "GET", `/scim/v2/Groups?filter=displayName%20co%20%22Clin%22`, ""); badF.status != 400 || !strings.Contains(string(badF.body), `"invalidFilter"`) {
		t.Fatalf("bad group filter = %d: %s", badF.status, badF.body)
	}

	// Cross-org enumeration check: Org B's SCIM token fetching/patching/deleting Org A's group must return 404 identically to unknown id.
	unknownGrp := ids.New[ids.SCIMGroupKind]().String()
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/scim/v2/Groups/" + grp.ID, ""},
		{"PUT", "/scim/v2/Groups/" + grp.ID, `{"displayName":"Hack"}`},
		{"PATCH", "/scim/v2/Groups/" + grp.ID, `{"Operations":[{"op":"replace","path":"displayName","value":"Hack"}]}`},
		{"DELETE", "/scim/v2/Groups/" + grp.ID, ""},
	} {
		rB := doSCIM(t, w.ts.URL, tokB, tc.method, tc.path, tc.body)
		rUnk := doSCIM(t, w.ts.URL, tokB, tc.method, strings.Replace(tc.path, grp.ID, unknownGrp, 1), tc.body)
		if rB.status != 404 || rUnk.status != 404 {
			t.Fatalf("cross-org %s = %d (unknown=%d), want 404: %s", tc.method, rB.status, rUnk.status, rB.body)
		}
	}

	// Atomic Entra PATCH rollback check: op 1 adds Maya or updates displayName, op 2 tries to add foreign user -> whole PATCH must roll back cleanly.
	badPatch := doSCIM(t, w.ts.URL, tokA, "PATCH", "/scim/v2/Groups/"+grp.ID,
		`{"Operations":[{"op":"replace","path":"displayName","value":"Rolled Back Name"},{"op":"Add","path":"members","value":[{"value":"`+foreign.ID+`"}]}]}`)
	if badPatch.status != 400 {
		t.Fatalf("atomic rollback PATCH = %d, want 400: %s", badPatch.status, badPatch.body)
	}
	afterBad := doSCIM(t, w.ts.URL, tokA, "GET", "/scim/v2/Groups/"+grp.ID, "")
	var checkGrp identity.SCIMGroup
	afterBad.json(t, &checkGrp)
	if checkGrp.DisplayName != "Clinicians" || len(checkGrp.Members) != 2 {
		t.Fatalf("PATCH op 1 leaked despite op 2 error: %+v", checkGrp)
	}

	// Entra filtered remove path (`members[value eq "..."]` + capitalized op "Remove").
	entraRem := doSCIM(t, w.ts.URL, tokA, "PATCH", "/scim/v2/Groups/"+grp.ID,
		`{"Operations":[{"op":"Remove","path":"members[value eq \"`+raj.ID+`\"]"}]}`)
	if entraRem.status != 200 {
		t.Fatalf("Entra PATCH remove = %d: %s", entraRem.status, entraRem.body)
	}
	var afterRem identity.SCIMGroup
	entraRem.json(t, &afterRem)
	if len(afterRem.Members) != 1 || afterRem.Members[0].Value != maya.ID {
		t.Fatalf("after Entra remove expected only Maya, got: %+v", afterRem.Members)
	}

	// Okta PUT full replacement back to [Maya, Raj] with renamed displayName "ER Attendings".
	putRes := doSCIM(t, w.ts.URL, tokA, "PUT", "/scim/v2/Groups/"+grp.ID,
		`{"displayName":"ER Attendings","externalId":"grp-clinicians","members":[{"value":"`+maya.ID+`"},{"value":"`+raj.ID+`"}]}`)
	if putRes.status != 200 {
		t.Fatalf("PUT /scim/v2/Groups = %d: %s", putRes.status, putRes.body)
	}
	var afterPut identity.SCIMGroup
	putRes.json(t, &afterPut)
	if afterPut.Slug != "er-attendings" || len(afterPut.Members) != 2 {
		t.Fatalf("after PUT unexpected: %+v", afterPut)
	}

	// Okta PATCH with omitted path (`{"op":"replace","value":{"members":[...]}}`).
	oktaPatch := doSCIM(t, w.ts.URL, tokA, "PATCH", "/scim/v2/Groups/"+grp.ID,
		`{"Operations":[{"op":"replace","value":{"displayName":"Clinicians","members":[{"value":"`+raj.ID+`"}]}}]}`)
	if oktaPatch.status != 200 {
		t.Fatalf("Okta replace without path = %d: %s", oktaPatch.status, oktaPatch.body)
	}
	var afterOkta identity.SCIMGroup
	oktaPatch.json(t, &afterOkta)
	if afterOkta.Slug != "clinicians" || len(afterOkta.Members) != 1 || afterOkta.Members[0].Value != raj.ID {
		t.Fatalf("after Okta PATCH unexpected: %+v", afterOkta)
	}

	// DELETE /scim/v2/Groups/{id} -> 204 & then 404.
	del := doSCIM(t, w.ts.URL, tokA, "DELETE", "/scim/v2/Groups/"+grp.ID, "")
	if del.status != 204 {
		t.Fatalf("DELETE /scim/v2/Groups = %d: %s", del.status, del.body)
	}
	if gone := doSCIM(t, w.ts.URL, tokA, "GET", "/scim/v2/Groups/"+grp.ID, ""); gone.status != 404 {
		t.Fatalf("deleted group still returned %d", gone.status)
	}

	// Sealed deeds verify zero email/token PII leak and cover group lifecycle actions.
	acts := adminActions(t, w, cA.Org.ID)
	for _, want := range []string{"scim.group_created", "scim.group_updated", "scim.group_deleted"} {
		if acts[want] == 0 {
			t.Errorf("missing %s admin deed in %v", want, acts)
		}
	}
	var pii int
	_ = w.e.DB.OrgReadTx(ctx, cA.Org.ID, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM deedglass.deeds WHERE convert_from(envelope, 'UTF8') LIKE '%@%'`).Scan(&pii)
	})
	if pii != 0 {
		t.Fatalf("%d deeds leaked email address", pii)
	}
	_ = json.Unmarshal
}
