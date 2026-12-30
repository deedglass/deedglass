package securitypackapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/deedglass/deedglass/internal/httpx"
)

func TestRoutesAndTarWriter(t *testing.T) {
	if got := Routes(nil); len(got) != 2 {
		t.Fatalf("len(Routes(nil)) = %d, want 2", len(got))
	}

	rec := httptest.NewRecorder()
	tw := &tarWriter{w: rec}
	if _, err := tw.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if !tw.started || rec.Code != http.StatusOK {
		t.Fatalf("started=%v code=%d", tw.started, rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-tar" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if got := httpx.LogSafe("org_1\nforged"); strings.Contains(got, "\n") || got != "org_1 forged" {
		t.Fatalf("LogSafe = %q", got)
	}
}
