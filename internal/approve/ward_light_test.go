package approve

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWardLightClinicianCardAssets verifies the embedded Ward Light 10-second
// clinician review card assets remain present and intact.
func TestWardLightClinicianCardAssets(t *testing.T) {
	t.Parallel()

	pagesDir := filepath.Join("pages")
	htmlBytes, err := os.ReadFile(filepath.Join(pagesDir, "approve.html"))
	if err != nil {
		t.Fatalf("read approve.html: %v", err)
	}
	html := string(htmlBytes)
	for _, want := range []string{
		`id="cl-tag-status"`,
		`10-second clinician review`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("approve.html missing %q", want)
		}
	}

	jsBytes, err := os.ReadFile(filepath.Join(pagesDir, "approve.js"))
	if err != nil {
		t.Fatalf("read approve.js: %v", err)
	}
	if !strings.Contains(string(jsBytes), "clinical_preview") {
		t.Errorf("approve.js missing clinical_preview renderer")
	}

	cssBytes, err := os.ReadFile(filepath.Join(pagesDir, "approve.css"))
	if err != nil {
		t.Fatalf("read approve.css: %v", err)
	}
	if !strings.Contains(string(cssBytes), "Ward Light") {
		t.Errorf("approve.css missing Ward Light styles")
	}
}
