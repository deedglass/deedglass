package l2

import (
	"testing"
	"time"
)

// FuzzBuildDiffAndBitBlocks exercises WAL diff construction, unchanged TOAST skipping (!v.U),
// and Four-Russians bitblock diffing against arbitrary inputs.
func FuzzBuildDiffAndBitBlocks(f *testing.F) {
	f.Add("public.orders", "U", "status", "shipped", "body", true, uint64(3))
	f.Add("public.claims", "I", "amount", "100", "payload", false, uint64(17))
	f.Add("", "D", "", "", "", true, uint64(0))

	f.Fuzz(func(t *testing.T, table, op, col, val, toastCol string, toastUnchanged bool, mask uint64) {
		if op != "I" && op != "U" && op != "D" {
			op = "U"
		}
		if table == "" {
			table = "public.t"
		}
		id := "1"
		vCopy := val
		newCols := map[string]Value{}
		if col != "" {
			newCols[col] = Value{T: &vCopy}
		}
		if toastCol != "" && toastCol != col {
			if toastUnchanged {
				newCols[toastCol] = Value{U: true}
			} else {
				tv := val
				newCols[toastCol] = Value{T: &tv}
			}
		}

		frame := &Frame{
			SystemID:   "fuzz-sys",
			Timeline:   1,
			CommitLSN:  "0/1600100",
			Xid:        1,
			CommitTime: time.Unix(1700000000, 0).UTC(),
			Total:      1,
			Tables: map[string]TableInfo{
				table: {PK: []string{"id"}, Columns: []string{"id", col, toastCol}},
			},
			Changes: []Change{{
				Table: table,
				Op:    op,
				Key:   map[string]*string{"id": &id},
				New:   newCols,
			}},
		}
		fp := Footprint{
			Tables: []TableExpect{{Table: table, Columns: []string{col, toastCol}}},
		}
		ev := BuildDiff(fp, frame, Config{})
		if toastUnchanged && toastCol != "" && toastCol != col && op == "U" {
			for _, row := range ev.Rows {
				for _, c := range row.Cells {
					if c.Column == toastCol {
						t.Fatalf("unchanged TOAST column %q surfaced in BuildDiff", toastCol)
					}
				}
			}
		}

		exp := NewBitBlockIndex(64)
		obs := NewBitBlockIndex(64)
		for i := range 64 {
			if (mask & (1 << uint(i))) != 0 {
				exp.Set(i)
			}
			if ((mask ^ 0x55) & (1 << uint(i))) != 0 {
				obs.Set(i)
			}
		}
		unexpected, missed, matched := DiffBitBlocks(exp, obs)
		if unexpected < 0 || missed < 0 || matched < 0 || unexpected+missed+matched > 64 {
			t.Fatalf("invalid DiffBitBlocks partition (%d, %d, %d)", unexpected, missed, matched)
		}
	})
}
