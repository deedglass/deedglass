package phimode

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/deedglass/deedglass/internal/connector"
	"github.com/deedglass/deedglass/internal/store"
)

func TestProject(t *testing.T) {
	msg := `The service refused the request (HTTP 400): Patient "Jane Q Synthetic" not found.`
	p := store.PHIPending{ID: "act_x", Tool: "fhir.update_observation", Mode: "gateway",
		Request: json.RawMessage(`{"id":"1001","resource_id":"1001","status":"final","subject":{"reference":"Patient/MRN-0042-SYN"}}`),
		Result: json.RawMessage(`{"status":200,"headers":{"etag":"W/\"2\"","content-type":"application/fhir+json"},
		  "body":{"resourceType":"Observation","id":"1001","subject":{"reference":"Patient/MRN-0042-SYN"}}}`),
		ErrorMessage:  &msg,
		WitnessDetail: json.RawMessage(`{"object":"witness_detail","summary":"Read back: subject.reference is Patient/MRN-0042-SYN.","claim":{"verdict":"VERIFIED"}}`),
	}
	keep := connector.PHIKeep{Args: []string{"id"}, Result: []string{"status", "headers.etag"}}
	m := Project(p, keep)
	all := string(m.Request) + string(m.Result) + string(m.WitnessDetail) + *m.ErrorMessage
	for _, bad := range []string{"MRN-0042-SYN", "Jane Q Synthetic", "final", "application/fhir+json"} {
		if strings.Contains(all, bad) {
			t.Errorf("kept %q: %s", bad, all)
		}
	}
	for _, good := range []string{`"id":"1001"`, `"status":200`, `"etag":"W/\"2\""`, `"verdict":"VERIFIED"`} {
		if !strings.Contains(all, good) {
			t.Errorf("lost %s: %s", good, all)
		}
	}
	if !strings.HasPrefix(*m.ErrorMessage, "sha256:") || m.ID != "act_x" {
		t.Fatalf("%+v", m)
	}
	// Empty payloads stay empty (SQL NULL), and a proxy-mode action keeps nothing.
	m = Project(store.PHIPending{ID: "act_y"}, connector.PHIKeep{})
	if m.Request != nil || m.Result != nil || m.WitnessDetail != nil || m.ErrorMessage != nil {
		t.Fatalf("empty: %+v", m)
	}
}

func FuzzPHIModeProject(f *testing.F) {
	f.Add("Jane Q Synthetic", "MRN-0042-SYN", "91-9988776655", "Patient took 500mg metformin after dinner")
	f.Add("Dr. Arjun", "ABHA-1234-5678", "aadhaar=999900001111", `note with "quotes" and \n newlines`)
	f.Add("", "id-only", "", "{malformed-json")

	f.Fuzz(func(t *testing.T, patientName, mrn, contact, note string) {
		secName := "DG_PHI_NAME_" + patientName
		secMRN := "DG_PHI_MRN_" + mrn
		secContact := "DG_PHI_PHONE_" + contact
		secNote := "DG_PHI_NOTE_" + note
		p := store.PHIPending{
			ID:           "act_fuzz",
			Tool:         "fhir.create_medication_request",
			Mode:         "gateway",
			ErrorMessage: &secNote,
		}
		if reqB, err := json.Marshal(map[string]any{
			"id":           "res_safe_1",
			"patient_name": secName,
			"mrn":          secMRN,
			"contact":      secContact,
			"note":         map[string]any{"text": secNote},
		}); err == nil {
			p.Request = json.RawMessage(reqB)
		}
		if resB, err := json.Marshal(map[string]any{
			"status": 201,
			"body": map[string]any{
				"resourceType": "MedicationRequest",
				"subject":      map[string]any{"display": secName, "identifier": secMRN},
				"note":         []map[string]any{{"text": secNote}},
			},
		}); err == nil {
			p.Result = json.RawMessage(resB)
		}
		if wdB, err := json.Marshal(map[string]any{
			"object":  "witness_detail",
			"summary": secNote + " " + secMRN,
			"claim":   map[string]any{"verdict": "MISMATCH"},
		}); err == nil {
			p.WitnessDetail = json.RawMessage(wdB)
		}

		keep := connector.PHIKeep{Args: []string{"id"}, Result: []string{"status"}}
		m := Project(p, keep)
		if m.ID != "act_fuzz" {
			t.Fatalf("unexpected ID %q", m.ID)
		}
		if m.ErrorMessage == nil || !strings.HasPrefix(*m.ErrorMessage, "sha256:") {
			t.Fatalf("error message not hashed: %v", m.ErrorMessage)
		}
		combined := string(m.Request) + string(m.Result) + string(m.WitnessDetail)
		for _, prefix := range []string{"DG_PHI_NAME_", "DG_PHI_MRN_", "DG_PHI_PHONE_", "DG_PHI_NOTE_"} {
			if strings.Contains(combined, prefix) {
				t.Fatalf("leaked PHI marker %q in %s", prefix, combined)
			}
		}
	})
}
