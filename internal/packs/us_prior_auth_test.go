package packs

import (
	"testing"

	"go.yaml.in/yaml/v3"
)

type usPriorAuthPolicyDoc struct {
	Deedglass string `yaml:"deedglass"`
	Name      string `yaml:"name"`
	Defaults  struct {
		Decision string `yaml:"decision"`
		Verify   string `yaml:"verify"`
	} `yaml:"defaults"`
	Rules []policyRule `yaml:"rules"`
}

// TestUSPriorAuthPackBoundary verifies CMS-0057-F structural invariants for the
// embedded us-prior-auth policy pack: fail-closed defaults, L1 witness default,
// and presence of core non-deletion, PHI-mode, and read-only coverage gates.
func TestUSPriorAuthPackBoundary(t *testing.T) {
	t.Parallel()

	src := Embedded()
	raw, ok := src.Files["us-prior-auth/us-prior-auth.yaml"]
	if !ok {
		t.Fatal("missing embedded us-prior-auth/us-prior-auth.yaml")
	}

	var doc usPriorAuthPolicyDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal us-prior-auth.yaml: %v", err)
	}

	if doc.Name != "us-prior-auth" {
		t.Errorf("expected pack name us-prior-auth, got %q", doc.Name)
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
		"profile-mismatch",
		"coverage-read-only",
		"phi-minimum-read",
	}
	for _, id := range requiredDeny {
		r, exists := rulesByID[id]
		if !exists {
			t.Errorf("missing required CMS-0057-F rule %q", id)
			continue
		}
		if r.Decision != "deny" {
			t.Errorf("rule %q decision = %q, want deny", id, r.Decision)
		}
	}
}
