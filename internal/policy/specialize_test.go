package policy

import "testing"

func TestSpecializeErshovPruning(t *testing.T) {
	src := []byte(`deedglass: policy/v1
name: mixed-eval
defaults:
  decision: deny
  reason: default deny

budgets:
  - id: stripe-cap
    match:
      connector_type: stripe
      tool: stripe.refund
    per: agent
    window: day
    max_calls: 10
  - id: fhir-cap
    match:
      connector_type: fhir
      tool: "ehr.*"
    per: agent
    window: day
    max_calls: 100

rules:
  - id: allow-fhir-obs
    match:
      connector_type: fhir
      tool: "ehr.Observation.*"
    decision: allow
  - id: hold-fhir-med
    match:
      connector_type: fhir
      tool: "ehr.MedicationRequest.*"
    decision: require_approval
    reason: clinician countersigns medication orders
  - id: deny-postgres-drop
    match:
      connector_type: postgres
      tool: postgres.query
    decision: deny
    reason: no DDL
`)
	c, diags := Compile(src, Options{File: "mixed.yaml"})
	if c == nil {
		t.Fatalf("compile failed: %+v", diags)
	}
	sp := Specialize(c, "fhir", "ehr.MedicationRequest.create")
	if len(sp.ActiveRules) != 1 || sp.ActiveRules[0].ID != "hold-fhir-med" {
		t.Fatalf("expected only hold-fhir-med, got %+v", sp.ActiveRules)
	}
	if sp.PrunedRules != 2 || sp.PrunedBudgets != 1 || len(sp.ActiveBudgets) != 1 {
		t.Fatalf("unexpected pruning counts: rules pruned=%d budgets pruned=%d active=%d", sp.PrunedRules, sp.PrunedBudgets, len(sp.ActiveBudgets))
	}
	if sp.ResidualHash == "" {
		t.Fatal("expected non-empty ResidualHash")
	}
}
