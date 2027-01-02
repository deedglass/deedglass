package phimode

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/deedglass/deedglass/internal/connector"
	"github.com/deedglass/deedglass/internal/ids"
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

type stubResolver struct {
	spec connector.ToolSpec
	keep connector.PHIKeep
	err  error
}

type fakePHIExecutor struct{ keep connector.PHIKeep }

func (f fakePHIExecutor) Execute(_ context.Context, _ connector.Call) (connector.Result, error) {
	return connector.Result{}, nil
}
func (f fakePHIExecutor) PHIKeep(_ connector.ToolSpec) connector.PHIKeep { return f.keep }

func (s stubResolver) Resolve(_ context.Context, _ ids.OrgID, tool string) (connector.Executor, connector.ToolSpec, string, error) {
	if s.err != nil {
		return nil, connector.ToolSpec{}, "", s.err
	}
	if tool == "with_keeper" {
		return fakePHIExecutor{keep: s.keep}, s.spec, "", nil
	}
	return nil, s.spec, "", nil
}

func TestKeepFromAndProjectEdgeCases(t *testing.T) {
	org := ids.New[ids.OrgKind]()
	fn := KeepFrom(stubResolver{keep: connector.PHIKeep{Args: []string{"id"}, Result: []string{"status"}}})
	if k := fn(context.Background(), org, "with_keeper"); len(k.Args) != 1 || k.Args[0] != "id" {
		t.Fatalf("got keep %+v", k)
	}
	if k := fn(context.Background(), org, "no_keeper"); len(k.Args) != 0 || len(k.Result) != 0 {
		t.Fatalf("expected empty keep, got %+v", k)
	}
	fnErr := KeepFrom(stubResolver{err: errors.New("not found")})
	if k := fnErr(context.Background(), org, "any"); len(k.Args) != 0 || len(k.Result) != 0 {
		t.Fatalf("expected empty keep on resolve error, got %+v", k)
	}

	// Non-object request JSON, nested claims in WitnessDetail without summary/text, and empty keep in gateway mode.
	m := Project(store.PHIPending{
		ID:            "act_edge",
		Tool:          "fhir.batch",
		Mode:          "gateway",
		Request:       json.RawMessage(`["raw-secret"]`),
		Result:        json.RawMessage(`{"status":200,"body":{"token":"secret-tok"}}`),
		WitnessDetail: json.RawMessage(`{"object":"witness_detail","detail":"secret detail"}`),
	}, connector.PHIKeep{Args: []string{"id"}, Result: []string{"status"}})
	if strings.Contains(string(m.Request)+string(m.Result)+string(m.WitnessDetail), "secret") {
		t.Fatalf("PHI leaked in edge projection: req=%s res=%s wd=%s", m.Request, m.Result, m.WitnessDetail)
	}
	// Empty keep in proxy mode drops both Args and Result fields.
	mp := Project(store.PHIPending{
		ID:      "act_proxy",
		Mode:    "proxy",
		Request: json.RawMessage(`{"id":"1001","secret":"abc"}`),
		Result:  json.RawMessage(`{"status":200,"secret":"xyz"}`),
	}, connector.PHIKeep{})
	if strings.Contains(string(mp.Request)+string(mp.Result), "1001") {
		t.Fatalf("proxy mode with empty keep preserved id: %s %s", mp.Request, mp.Result)
	}

	// Per-org salted projection emits hmac-sha256: and yields distinct outputs for identical inputs.
	saltA := []byte("0123456789abcdef0123456789abcdef")
	saltB := []byte("fedcba9876543210fedcba9876543210")
	if _, err := ProjectWithSalt(store.PHIPending{ID: "act_short"}, connector.PHIKeep{}, []byte("short")); err == nil {
		t.Fatal("ProjectWithSalt accepted <16B salt")
	}
	sample := store.PHIPending{
		ID:      "act_salted",
		Tool:    "fhir.create",
		Mode:    "gateway",
		Request: json.RawMessage(`{"id":"obs-1","code":"E11.9","note":"Penicillin allergy"}`),
		Result:  json.RawMessage(`{"status":201,"body":{"blood_type":"A+"}}`),
	}
	mA, err := ProjectWithSalt(sample, connector.PHIKeep{Args: []string{"id"}, Result: []string{"status"}}, saltA)
	if err != nil {
		t.Fatal(err)
	}
	mB, err := ProjectWithSalt(sample, connector.PHIKeep{Args: []string{"id"}, Result: []string{"status"}}, saltB)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mA.Request), `"hmac-sha256:`) || string(mA.Request) == string(mB.Request) {
		t.Fatalf("salted PHI projection failed isolation: A=%s B=%s", mA.Request, mB.Request)
	}
	if !strings.Contains(string(mA.Result), `"hmac-sha256:`) || string(mA.Result) == string(mB.Result) {
		t.Fatalf("salted PHI result failed isolation: A=%s B=%s", mA.Result, mB.Result)
	}
}
