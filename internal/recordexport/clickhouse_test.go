package recordexport

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestWriteClickHouseJSONEachRow(t *testing.T) {
	ts := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
	rows := []ClickHouseRow{
		{
			DeedID:    "deed_01abc",
			Seq:       1,
			IssuedAt:  ts,
			Org:       "org_demo",
			Agent:     "mit-scribe",
			Connector: "fhir",
			Tool:      "ehr.MedicationRequest.create",
			Decision:  "hold",
			Verdict:   "matches",
			BodyHash:  "sha256:deadbeef",
			SealKeyID: "sk_01xyz",
		},
		{
			DeedID:    "deed_02def",
			Seq:       2,
			IssuedAt:  ts.Add(time.Second),
			Org:       "org_demo",
			Agent:     "claude-code",
			Connector: "postgres",
			Tool:      "postgres.query",
			Decision:  "allow",
			Verdict:   "doesnt_match",
			BodyHash:  "sha256:cafebabe",
			SealKeyID: "sk_01xyz",
		},
	}

	var out bytes.Buffer
	if err := WriteClickHouseJSONEachRow(&out, rows); err != nil {
		t.Fatalf("WriteClickHouseJSONEachRow: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 NDJSON lines, got %d", len(lines))
	}
	var got ClickHouseRow
	if err := json.Unmarshal([]byte(lines[1]), &got); err != nil {
		t.Fatalf("unmarshal line 2: %v", err)
	}
	if got.DeedID != "deed_02def" || got.Verdict != "doesnt_match" || got.Seq != 2 {
		t.Fatalf("unexpected row: %+v", got)
	}
}
