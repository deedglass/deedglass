package l2

import (
	"testing"
	"time"
)

// TestBuildDiffSkipsUnchangedTOAST verifies unchanged TOAST columns (Value.U == true, omitted by Postgres)
// are never surfaced as false changed/nil cells in UPDATE diffs.
func TestBuildDiffSkipsUnchangedTOAST(t *testing.T) {
	id := "42"
	newStatus := "updated"
	f := &Frame{
		SystemID:   "sys1",
		Timeline:   1,
		CommitLSN:  "0/1600100",
		Xid:        100,
		CommitTime: time.Unix(1700000000, 0).UTC(),
		Total:      1,
		Tables: map[string]TableInfo{
			"public.notes": {
				PK:      []string{"id"},
				Columns: []string{"id", "status", "big_body"},
			},
		},
		Changes: []Change{
			{
				Table: "public.notes",
				Op:    "U",
				Key:   map[string]*string{"id": &id},
				New: map[string]Value{
					"status":   {T: &newStatus},
					"big_body": {U: true},
				},
			},
		},
	}
	fp := Footprint{
		Tables: []TableExpect{{Table: "public.notes", Columns: []string{"status", "big_body"}}},
	}
	ev := BuildDiff(fp, f, Config{})
	if len(ev.Rows) != 1 || len(ev.Rows[0].Cells) != 1 || ev.Rows[0].Cells[0].Column != "status" {
		t.Fatalf("expected only changed 'status' column (skipping unchanged TOAST 'big_body'), got %+v", ev.Rows)
	}
}
