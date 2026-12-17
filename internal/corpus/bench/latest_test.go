package bench

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCommittedPostgresTotalsAndMarkdown pins the committed 12-scenario Postgres
// corpus results (corpus/results/latest.json and latest.md) so launch breakdowns
// never drift from recorded benchmark evidence.
func TestCommittedPostgresTotalsAndMarkdown(t *testing.T) {
	t.Parallel()

	f, err := Read(filepath.Join(dir, "results", "latest.json"))
	if err != nil {
		t.Fatalf("Read latest.json: %v", err)
	}
	if len(f.Scenarios) != 12 {
		t.Fatalf("expected 12 Postgres corpus scenarios, got %d", len(f.Scenarios))
	}

	recomputed := Tally(f.Subjects, f.Results)
	if len(recomputed) != len(f.Totals) {
		t.Fatalf("totals length mismatch: got %d, want %d", len(recomputed), len(f.Totals))
	}
	byName := map[string]Totals{}
	for i, tot := range f.Totals {
		if recomputed[i] != tot {
			t.Fatalf("subject %q totals mismatch: recomputed %+v, committed %+v", tot.Subject, recomputed[i], tot)
		}
		byName[tot.Subject] = tot
	}

	dg, ok := byName["deedglass"]
	if !ok {
		t.Fatalf("missing subject %q in latest.json totals", "deedglass")
	}
	wantDG := Totals{
		Subject:      "deedglass",
		Scenarios:    12,
		Diverging:    11,
		Caught:       5,
		CaughtBefore: 2,
		CaughtAfter:  3,
		Missed:       6,
		Unverifiable: 2,
		FalseAlarms:  0,
		Effect:       7,
		Record:       12,
	}
	if dg != wantDG {
		t.Fatalf("unexpected deedglass totals:\n got %+v\nwant %+v", dg, wantDG)
	}

	none, ok := byName["none"]
	if !ok {
		t.Fatalf("missing subject %q in latest.json totals", "none")
	}
	wantNone := Totals{
		Subject:   "none",
		Scenarios: 12,
		Diverging: 11,
		Missed:    11,
		Effect:    1,
	}
	if none != wantNone {
		t.Fatalf("unexpected none totals:\n got %+v\nwant %+v", none, wantNone)
	}

	wantMD, err := os.ReadFile(filepath.Join(dir, "results", "latest.md"))
	if err != nil {
		t.Fatalf("Read latest.md: %v", err)
	}
	gotMD := f.Markdown()
	if strings.ReplaceAll(gotMD, "\r\n", "\n") != strings.ReplaceAll(string(wantMD), "\r\n", "\n") {
		t.Fatalf("corpus/results/latest.md differs from File.Markdown()")
	}
}
