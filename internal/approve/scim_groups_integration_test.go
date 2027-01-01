//go:build integration

package approve_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/deedglass/deedglass/internal/approve"
	"github.com/deedglass/deedglass/internal/deed"
	"github.com/deedglass/deedglass/internal/gate"
	"github.com/deedglass/deedglass/internal/httpx"
	"github.com/deedglass/deedglass/internal/identity"
	"github.com/deedglass/deedglass/internal/ids"
	"github.com/deedglass/deedglass/internal/policy"
	"github.com/deedglass/deedglass/internal/store"
)

const scimClinicalPolicy = `deedglass: policy/v1
name: scim-clinical-approvers
description: SCIM-governed clinician approval routing.

defaults:
  decision: deny
  reason: No rule allows this call.

rules:
  - id: fhir-med-order-clinician
    match: { tool: [fake.write] }
    when: has(args.resourceType) && args.resourceType == "MedicationRequest" && has(args.table) && args.table == "med_single"
    decision: require_approval
    reason: Medication orders require clinician countersign.
    approval: { approvers: ["group:clinicians"], required: 1, expires_in: 1h }
  - id: fhir-med-order-four-eyes
    match: { tool: [fake.write] }
    when: has(args.resourceType) && args.resourceType == "MedicationRequest" && has(args.table) && args.table == "med_four_eyes"
    decision: require_approval
    reason: High-alert medication orders require two clinicians from group:clinicians.
    approval: { approvers: ["group:clinicians"], required: 2, expires_in: 1h }
`

func TestSCIMGroupsOverrideSettingsEnforceEntraRemovalAndFailClosedQuorum(t *testing.T) {
	w := newWorld(t)
	staleID := w.addMember("stale-doc@acme.example.test", "Dr. Stale", "viewer")

	// Enforce SCIM clinical policy.
	caller := policy.Caller{Org: w.org.String(), Actor: deed.Ref{Type: "user", ID: w.owner.String()}}
	pol, ver, err := w.svc.Create(bg, caller, policy.PushRequest{Source: []byte(scimClinicalPolicy)})
	if err != nil {
		t.Fatalf("push clinical policy: %v", err)
	}
	if _, err := w.svc.Activate(bg, caller, pol.ID, policy.VersionRef{Number: ver.Version},
		policy.ActivateRequest{Mode: policy.ModeEnforce, Reason: "SCIM clinicians test"}); err != nil {
		t.Fatalf("activate clinical policy: %v", err)
	}

	// Set legacy orgs.settings->'groups' pointing ONLY to stale-doc! Once SCIM group "clinicians" exists,
	// it MUST authoritatively override settings->'groups' so stale-doc is NOT eligible!
	w.settings(`{"groups":{"clinicians":["stale-doc@acme.example.test","` + staleID.String() + `"]}}`)

	base, _ := url.Parse("https://app.deedglass.test")
	identSvc, err := identity.New(identity.Options{
		DB: w.e.DB, Ledger: w.led, Pepper: bytes.Repeat([]byte{9}, 32), BaseURL: base, Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	identSvc.AttachKeys(w.keys)

	tokView, err := identSvc.CreateSCIMToken(bg, identity.Actor{Ref: deed.Ref{Type: "user", ID: w.owner.String()}, By: w.owner.String()}, w.org, "okta-prod")
	if err != nil || tokView.Secret == nil {
		t.Fatalf("CreateSCIMToken: %+v %v", tokView, err)
	}
	tokID := ids.MustParse[ids.SCIMTokenKind](tokView.ID)

	// Provision Dr. Maya and Dr. Raj cleanly via SCIM Users (role viewer, scim_active=true).
	mayaU, err := identSvc.CreateSCIMUser(bg, w.org, tokID, identity.SCIMUserWriteInput{UserName: "maya@acme.example.test", ExternalID: strPtr("ext-maya")})
	if err != nil {
		t.Fatalf("CreateSCIMUser maya: %v", err)
	}
	rajU, err := identSvc.CreateSCIMUser(bg, w.org, tokID, identity.SCIMUserWriteInput{UserName: "raj@acme.example.test", ExternalID: strPtr("ext-raj")})
	if err != nil {
		t.Fatalf("CreateSCIMUser raj: %v", err)
	}
	mayaID := ids.MustParse[ids.UserKind](mayaU.ID)
	rajID := ids.MustParse[ids.UserKind](rajU.ID)

	// Push SCIM Group "Clinicians" -> normalized slug "clinicians" containing [Maya, Raj].
	clinGrp, err := identSvc.CreateSCIMGroup(bg, w.org, tokID, identity.SCIMGroupWriteInput{
		DisplayName: "Clinicians",
		ExternalID:  strPtr("scim-clinicians"),
		Members:     []string{mayaU.ID, rajU.ID},
	})
	if err != nil {
		t.Fatalf("CreateSCIMGroup: %v", err)
	}

	submitMed := func(table string) (*gate.Action, error) {
		return w.p.Submit(bg, w.agentPr(), gate.ActionRequest{
			Tool: "fake.write", Args: json.RawMessage(`{"resourceType":"MedicationRequest","table":"` + table + `","rows":1}`),
			WaitSet: true, Wait: 2 * time.Second,
		})
	}

	// 1. Trigger single-approver MedicationRequest -> Dr. Maya & Dr. Raj eligible; Dr. Stale (from settings->'groups') refused!
	a1, err := submitMed("med_single")
	if err != nil || a1.Approval == nil {
		t.Fatalf("submit med_single: %+v %v", a1, err)
	}
	gStale, err := w.ap.Get(bg, approve.Viewer{Kind: httpx.KindUser, Org: w.org, UserID: staleID}, a1.Approval.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gStale.You == nil || gStale.You.Eligible || gStale.You.CanDecide {
		t.Fatalf("stale settings member must NOT be eligible when scim_groups owns clinicians: %+v", gStale.You)
	}
	if _, err := w.ap.Decide(bg, approve.DecideInput{
		Org: w.org, ApprovalID: a1.Approval.ID, Vote: approve.VoteApprove, ContextDigest: w.digest(a1.Approval.ID),
		Approver: approve.Approver{UserID: staleID, Via: approve.ViaConsole},
	}); code(err) != httpx.CodeApproverNotEligible {
		t.Fatalf("stale member Decide got %v, want %s", err, httpx.CodeApproverNotEligible)
	}

	// Dr. Maya sees Eligible=true!
	gMaya, err := w.ap.Get(bg, approve.Viewer{Kind: httpx.KindUser, Org: w.org, UserID: mayaID}, a1.Approval.ID)
	if err != nil || gMaya.You == nil || !gMaya.You.Eligible || !gMaya.You.CanDecide {
		t.Fatalf("Maya should be eligible via SCIM clinicians: %+v %v", gMaya, err)
	}

	// 2. Remove Dr. Raj via Entra-style PATCH on Clinicians -> Dr. Raj loses approval eligibility immediately (`403 approver_not_eligible`)!
	if _, err := identSvc.PatchSCIMGroup(bg, w.org, tokID, clinGrp.ID, []identity.SCIMGroupPatchOp{
		{Op: "Remove", Path: `members[value eq "` + rajU.ID + `"]`},
	}); err != nil {
		t.Fatalf("PatchSCIMGroup remove Raj: %v", err)
	}
	if _, err := w.ap.Decide(bg, approve.DecideInput{
		Org: w.org, ApprovalID: a1.Approval.ID, Vote: approve.VoteApprove, ContextDigest: w.digest(a1.Approval.ID),
		Approver: approve.Approver{UserID: rajID, Via: approve.ViaConsole},
	}); code(err) != httpx.CodeApproverNotEligible {
		t.Fatalf("removed member Raj Decide = %v, want %s", err, httpx.CodeApproverNotEligible)
	}

	// Put Raj back cleanly to open a queued four-eyes (required: 2) MedicationRequest.
	if _, err := identSvc.PatchSCIMGroup(bg, w.org, tokID, clinGrp.ID, []identity.SCIMGroupPatchOp{
		{Op: "add", Path: "members", Value: json.RawMessage(`[{"value":"` + rajU.ID + `"}]`)},
	}); err != nil {
		t.Fatalf("re-add Raj: %v", err)
	}

	a2, err := submitMed("med_four_eyes")
	if err != nil || a2.Approval == nil {
		t.Fatalf("submit med_four_eyes: %+v %v", a2, err)
	}
	d2 := w.digest(a2.Approval.ID)

	// Mid-flight removal: remove Dr. Raj from Clinicians while four-eyes approval (required: 2) is pending -> ONLY Dr. Maya remains (`1 < 2`).
	if _, err := identSvc.PatchSCIMGroup(bg, w.org, tokID, clinGrp.ID, []identity.SCIMGroupPatchOp{
		{Op: "Remove", Path: `members[value eq "` + rajU.ID + `"]`},
	}); err != nil {
		t.Fatalf("mid-flight remove Raj: %v", err)
	}
	// When Maya attempts to approve, Decide MUST fail closed with approval_unsatisfiable (never silently lowering required to 1!).
	if _, err := w.ap.Decide(bg, approve.DecideInput{
		Org: w.org, ApprovalID: a2.Approval.ID, Vote: approve.VoteApprove, ContextDigest: d2,
		Approver: approve.Approver{UserID: mayaID, Via: approve.ViaConsole},
	}); code(err) != httpx.CodeApprovalUnsatisfiable {
		t.Fatalf("four-eyes Decide after group shrunk to 1 member = %v, want %s", err, httpx.CodeApprovalUnsatisfiable)
	}

	// Re-add Raj, verify SCIM active=false user deactivation (S08) also strips Raj from approve eligibility!
	if _, err := identSvc.PatchSCIMGroup(bg, w.org, tokID, clinGrp.ID, []identity.SCIMGroupPatchOp{
		{Op: "add", Path: "members", Value: json.RawMessage(`[{"value":"` + rajU.ID + `"}]`)},
	}); err != nil {
		t.Fatal(err)
	}
	f := false
	if _, err := identSvc.UpdateSCIMUser(bg, w.org, tokID, rajU.ID, identity.SCIMUserWriteInput{Active: &f}); err != nil {
		t.Fatalf("deactivate Raj via SCIM Users: %v", err)
	}
	if _, err := w.ap.Decide(bg, approve.DecideInput{
		Org: w.org, ApprovalID: a1.Approval.ID, Vote: approve.VoteApprove, ContextDigest: w.digest(a1.Approval.ID),
		Approver: approve.Approver{UserID: rajID, Via: approve.ViaConsole},
	}); code(err) != httpx.CodeApproverNotEligible {
		t.Fatalf("deactivated user Raj Decide = %v, want %s", err, httpx.CodeApproverNotEligible)
	}

	// Emptying SCIM group completely overrides stale settings->'groups' AND fails closed on new requests (approval_unsatisfiable).
	if _, err := identSvc.PatchSCIMGroup(bg, w.org, tokID, clinGrp.ID, []identity.SCIMGroupPatchOp{
		{Op: "replace", Path: "members", Value: json.RawMessage(`[]`)},
	}); err != nil {
		t.Fatalf("empty group: %v", err)
	}
	a3, err := submitMed("med_single")
	if code(err) != httpx.CodeApprovalUnsatisfiable || (a3 != nil && a3.Status != "denied") {
		t.Fatalf("emptied group submit = (%+v, %v), want %s", a3, err, httpx.CodeApprovalUnsatisfiable)
	}
	_ = context.Background()
	_ = store.ErrNotFound
	_ = pgx.ErrNoRows
}

func strPtr(s string) *string { return &s }
