package approve

import (
	"strings"
	"testing"
)

func TestWardLightCardAccessibility(t *testing.T) {
	b, err := pagesFS.ReadFile("pages/approve.html")
	if err != nil {
		t.Fatalf("read approve.html: %v", err)
	}
	html := string(b)
	required := []string{
		`id="cl-tag-status" class="pill pill-waiting" role="status" aria-live="polite"`,
		`id="cl-diff-wrap" class="diff-summary-wrap" role="region" aria-label="Clinician Edit Diff Summary"`,
		`id="cl-btn-edit" class="btn btn-secondary btn-sm" type="button" aria-label="Edit order inline" aria-keyshortcuts="e"`,
		`id="cl-session-expired" class="session-expired-banner" role="alert"`,
		`id="cl-btn-reauth" class="btn btn-secondary btn-sm" type="button" aria-label="Unlock session"`,
	}
	for _, want := range required {
		if !strings.Contains(html, want) {
			t.Errorf("approve.html missing accessibility marker %q", want)
		}
	}
}
