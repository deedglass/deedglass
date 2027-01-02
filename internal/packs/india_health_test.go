package packs

import (
	"testing"

	"go.yaml.in/yaml/v3"
)

type indiaHealthPolicyDoc struct {
	Deedglass string `yaml:"deedglass"`
	Name      string `yaml:"name"`
	Defaults  struct {
		Decision string `yaml:"decision"`
		Verify   string `yaml:"verify"`
	} `yaml:"defaults"`
	Rules []policyRule `yaml:"rules"`
}

// TestIndiaHealthPackBoundary verifies ABDM/NHCX structural invariants for the
// embedded india-health policy pack: fail-closed defaults, L1 witness default,
// and presence of core non-deletion, PHI-mode, and read-only coverage gates.
func TestIndiaHealthPackBoundary(t *testing.T) {
	t.Parallel()

	src := Embedded()
	raw, ok := src.Files["india-health/india-health.yaml"]
	if !ok {
		t.Fatal("missing embedded india-health/india-health.yaml")
	}

	var doc indiaHealthPolicyDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal india-health.yaml: %v", err)
	}

	if doc.Name != "india-health" {
		t.Errorf("expected pack name india-health, got %q", doc.Name)
	}
	if doc.Defaults.Decision != "deny" {
		t.Errorf("expected fail-closed default decision deny, got %q", doc.Defaults.Decision)
	}
	if doc.Defaults.Verify != "L1" {
		t.Errorf("expected default verify L1, got %q", doc.Defaults.Verify)
	}

	rulesByID := make(map[string]policyRule, len(doc.Rules))
	for _, r := range doc.Rules {
		rulesByID[r.ID] = r
	}

	requiredDeny := []string{
		"phi-mode-first",
		"fhir-needs-a-request",
		"no-delete-clinical",
		"no-history-rewrite",
		"nhcx-profile-mismatch",
		"coverage-read-only",
		"phi-minimum-read",
	}
	for _, id := range requiredDeny {
		r, exists := rulesByID[id]
		if !exists {
			t.Errorf("missing required rule %q in india-health.yaml", id)
			continue
		}
		if r.Decision != "deny" {
			t.Errorf("rule %q must have decision deny, got %q", id, r.Decision)
		}
	}
	if r, ok := rulesByID["abdm-consent-artefact-required"]; !ok || r.Decision != "require_approval" {
		t.Errorf("abdm-consent-artefact-required rule = (%+v, %v), want decision require_approval", r, ok)
	}
}
