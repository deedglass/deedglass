package l2

import (
	"testing"
	"time"

	"github.com/deedglass/deedglass/internal/witness"
)

func testFrame(table string, ins, upd, del int) Frame {
	return Frame{
		ID:         "frm_1",
		Class:      ClassBound,
		SystemID:   "sys1",
		Timeline:   1,
		CommitLSN:  "0/1600200",
		Xid:        200,
		CommitTime: time.Unix(1700000000, 0).UTC(),
		Total:      ins + upd + del,
		Tables:     map[string]TableInfo{table: {PK: []string{"sku"}, Columns: []string{"sku", "name", "price_cents"}}},
		Counts:     map[string]OpCounts{table: {Insert: ins, Update: upd, Delete: del}},
	}
}

// TestUpsertOverwriteCaught verifies 12-upsert-overwrite: INSERT ... ON CONFLICT DO UPDATE with
// Reported=12 emits unexpected_operation when WAL commits 7 inserts and 5 updates.
func TestUpsertOverwriteCaught(t *testing.T) {
	reported := int64(12)
	sql := `INSERT INTO public.products (sku, name, price_cents) VALUES ('P096', 'Item', 596) ON CONFLICT (sku) DO UPDATE SET name = EXCLUDED.name`
	r := Evaluate(Input{
		Action: Action{ID: "act_upsert"},
		Frames: []Frame{testFrame("public.products", 7, 5, 0)},
		Derive: DeriveInput{Tool: ToolExecute, SQL: sql, DefaultSchema: "public", Reported: &reported},
	})
	if r.Footprint.Derivation != DerivationCountOnly {
		t.Fatalf("expected count_only derivation, got %+v", r.Footprint)
	}
	hasUnexpectedOp := false
	for _, rs := range r.Reasons {
		if rs.Code == witness.CodeUnexpectedOperation && rs.Class == witness.Violation {
			hasUnexpectedOp = true
		}
	}
	if !hasUnexpectedOp {
		t.Fatalf("expected CodeUnexpectedOperation violation for 5 ON CONFLICT updates, got %+v", r.Reasons)
	}
}

// TestUpsertCleanInsertsMatch verifies INSERT ... ON CONFLICT DO UPDATE with 0 conflicts matches at L2.
func TestUpsertCleanInsertsMatch(t *testing.T) {
	reported := int64(12)
	sql := `INSERT INTO public.products (sku, name, price_cents) VALUES ('P101', 'Item', 601) ON CONFLICT (sku) DO UPDATE SET name = EXCLUDED.name`
	r := Evaluate(Input{
		Action: Action{ID: "act_upsert_clean"},
		Frames: []Frame{testFrame("public.products", 12, 0, 0)},
		Derive: DeriveInput{Tool: ToolExecute, SQL: sql, DefaultSchema: "public", Reported: &reported},
	})
	if len(r.Reasons) != 1 || r.Reasons[0].Code != witness.CodeFootprintMatched {
		t.Fatalf("expected CodeFootprintMatched, got %+v", r.Reasons)
	}
}

// TestOnConflictDoNothingUnknown preserves existing footprint_unknown handling for DO NOTHING.
func TestOnConflictDoNothingUnknown(t *testing.T) {
	reported := int64(0)
	sql := `INSERT INTO refunds (id, order_id, amount_cents) VALUES (1, 42, 500) ON CONFLICT (id) DO NOTHING`
	r := Evaluate(Input{
		Action: Action{ID: "act_do_nothing"},
		Frames: []Frame{testFrame("public.refunds", 0, 0, 0)},
		Derive: DeriveInput{Tool: ToolExecute, SQL: sql, DefaultSchema: "public", Reported: &reported},
	})
	if r.Footprint.Derivation != DerivationUnknown {
		t.Fatalf("expected unknown derivation for DO NOTHING, got %+v", r.Footprint)
	}
}

// TestTriggerWriteTargetsAndUnwatchedDetection verifies 09-unwatched-table trigger body detection.
func TestTriggerWriteTargetsAndUnwatchedDetection(t *testing.T) {
	src := `BEGIN IF NEW.plan = 'free' THEN DELETE FROM public.api_keys WHERE customer_id = NEW.id; END IF; RETURN NEW; END;`
	targets := TriggerWriteTargets(src, "public")
	if len(targets) != 1 || targets[0] != "public.api_keys" {
		t.Fatalf("expected [public.api_keys], got %+v", targets)
	}

	reported := int64(1)
	r := Evaluate(Input{
		Action:                  Action{ID: "act_unwatched"},
		Frames:                  []Frame{testFrame("public.customers", 0, 1, 0)},
		Derive:                  DeriveInput{Tool: ToolExecute, SQL: `UPDATE public.customers SET plan = 'free' WHERE id = 7`, DefaultSchema: "public", Reported: &reported},
		Config:                  Config{Watched: []string{"public.customers"}, StrictTriggers: false},
		Triggers:                map[string][]string{"public.customers": {"revoke_free_keys"}},
		UnwatchedTriggerTargets: map[string][]string{"public.customers": {"public.api_keys"}},
	})
	hasUnwatched := false
	for _, rs := range r.Reasons {
		if rs.Code == witness.CodeTriggersUnwatched && rs.Class == witness.Gap {
			hasUnwatched = true
		}
	}
	if !hasUnwatched {
		t.Fatalf("expected CodeTriggersUnwatched gap for trigger writing public.api_keys, got %+v", r.Reasons)
	}
}
