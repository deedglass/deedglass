package scan

import (
	"strings"
	"testing"
)

func TestRenderStarterPolicy(t *testing.T) {
	r := &Report{}
	yml := RenderStarterPolicy(r)
	for _, want := range []string{"deedglass: policy/v1", "rules:", "block-destructive-sql", "writes-need-approval", "budgets:", "agent-rate"} {
		if !strings.Contains(yml, want) {
			t.Fatalf("starter policy missing %q:\n%s", want, yml)
		}
	}
}
