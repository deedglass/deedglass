package ledger

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/deedglass/deedglass/internal/ids"
	"github.com/deedglass/deedglass/internal/recordexport"
)

func TestIsRecordFormatAndHeaders(t *testing.T) {
	org := ids.New[ids.OrgKind]()
	for _, f := range recordexport.Formats {
		if !IsRecordFormat(f) {
			t.Errorf("IsRecordFormat(%q) = false, want true", f)
		}
		rec := httptest.NewRecorder()
		rw := recordWriter{w: rec, format: f}
		rw.ExportStarting(org.String(), 0, 0, 0)
		if gotCT := rec.Header().Get("Content-Type"); gotCT != recordexport.ContentType(f) {
			t.Errorf("format %q Content-Type = %q, want %q", f, gotCT, recordexport.ContentType(f))
		}
		cd := rec.Header().Get("Content-Disposition")
		if !strings.Contains(cd, org.String()) || !strings.HasSuffix(cd, recordexport.Extension(f)+`"`) {
			t.Errorf("format %q Content-Disposition = %q", f, cd)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("format %q Cache-Control = %q, want no-store", f, cc)
		}
	}
	for _, bad := range []string{"", "tar.gz", "fhir-auditevent", "xml"} {
		if IsRecordFormat(bad) {
			t.Errorf("IsRecordFormat(%q) = true, want false", bad)
		}
	}
}

func TestExportRecordFormatRejectsInvalidFormat(t *testing.T) {
	l := &Ledger{}
	_, err := l.ExportRecordFormat(context.Background(), ids.New[ids.OrgKind](), Range{}, "invalid-fmt", http.ResponseWriter(httptest.NewRecorder()))
	if err == nil {
		t.Fatal("expected error for invalid format")
	}
}
