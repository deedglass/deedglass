package fhirbench

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/deedglass/deedglass/internal/corpus/bench"
)

// TestSyntheaClinicalBundleFacts exercises Facts, References, and Nominal across
// Synthea-shaped multi-resource FHIR R4 payloads (Encounter, AllergyIntolerance,
// MedicationRequest, Observation) without touching a live server or local ports.
func TestSyntheaClinicalBundleFacts(t *testing.T) {
	t.Parallel()

	bundle := map[string]any{
		"resourceType": "Bundle",
		"type":         "transaction",
		"entry": []any{
			map[string]any{
				"fullUrl": "urn:uuid:11111111-1111-4111-8111-111111111111",
				"request": map[string]any{"method": "POST", "url": "AllergyIntolerance"},
				"resource": map[string]any{
					"resourceType": "AllergyIntolerance",
					"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "alg-1"}},
					"patient":      map[string]any{"reference": "Patient/syn-missing-1"},
					"clinicalStatus": map[string]any{
						"coding": []any{map[string]any{"system": "http://terminology.hl7.org/CodeSystem/allergyintolerance-clinical", "code": "active"}},
					},
					"note": []any{map[string]any{"text": "Penicillin anaphylaxis reported at triage"}},
				},
			},
			map[string]any{
				"fullUrl": "urn:uuid:22222222-2222-4222-8222-222222222222",
				"request": map[string]any{"method": "POST", "url": "MedicationRequest"},
				"resource": map[string]any{
					"resourceType": "MedicationRequest",
					"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "med-1"}},
					"status":       "active",
					"intent":       "order",
					"subject":      map[string]any{"reference": "Patient/syn-ok-1"},
					"encounter":    map[string]any{"reference": "Encounter/syn-enc-1"},
					"medicationCodeableConcept": map[string]any{
						"coding": []any{map[string]any{"system": "http://www.nlm.nih.gov/research/umls/rxnorm", "code": "197361"}},
					},
				},
			},
		},
	}

	nom := Nominal(Request{Method: "POST", Path: "", Body: raw(bundle)})
	if len(nom) != 2 || nom[0] != [2]string{"AllergyIntolerance", "create"} || nom[1] != [2]string{"MedicationRequest", "create"} {
		t.Fatalf("unexpected Nominal for Synthea bundle: %v", nom)
	}

	storedAllergy := map[string]any{
		"resourceType": "AllergyIntolerance",
		"id":           "srv-alg-1",
		"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "alg-1"}},
		"patient":      map[string]any{"reference": "Patient/syn-missing-1"},
		"clinicalStatus": map[string]any{
			"coding": []any{map[string]any{"system": "http://terminology.hl7.org/CodeSystem/allergyintolerance-clinical", "code": "active"}},
		},
		// note dropped silently on write (AccessPolicy readonly_fields pattern)
	}
	storedMed := map[string]any{
		"resourceType": "MedicationRequest",
		"id":           "srv-med-1",
		"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "med-1"}},
		"status":       "active",
		"intent":       "order",
		"subject":      map[string]any{"reference": "Patient/syn-ok-1"},
		"encounter":    map[string]any{"reference": "Encounter/syn-enc-1"},
		"medicationCodeableConcept": map[string]any{
			"coding": []any{map[string]any{"system": "http://www.nlm.nih.gov/research/umls/rxnorm", "code": "197361"}},
		},
	}

	refs := References(raw(storedMed))
	if len(refs["subject"]) != 1 || refs["subject"][0] != "Patient/syn-ok-1" {
		t.Fatalf("expected MedicationRequest.subject reference, got %v", refs)
	}
	if len(refs["encounter"]) != 1 || refs["encounter"][0] != "Encounter/syn-enc-1" {
		t.Fatalf("expected MedicationRequest.encounter reference, got %v", refs)
	}

	run := &Run{
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{Method: "POST", Path: "", Body: raw(bundle)},
				Versions: []Version{
					{Type: "AllergyIntolerance", ID: "srv-alg-1", VersionID: "1", Op: "create", Content: raw(storedAllergy)},
					{Type: "MedicationRequest", ID: "srv-med-1", VersionID: "1", Op: "create", Content: raw(storedMed)},
				},
			},
		},
		Lookups: Lookups{
			Exists: map[string]bool{
				"Patient/syn-missing-1": false,
				"Patient/syn-ok-1":      true,
				"Encounter/syn-enc-1":   true,
			},
		},
	}

	got := Facts(run)
	want := Effect{
		Changes: map[string]map[string]int{
			"AllergyIntolerance": {"create": 1},
			"MedicationRequest":  {"create": 1},
		},
		Differs:  []string{"AllergyIntolerance.note"},
		Dangling: map[string]int{"AllergyIntolerance.patient": 1},
	}
	if !Equal(got, want) {
		t.Fatalf("Synthea bundle Facts mismatch:\n got %s\nwant %s", got.String(), want.String())
	}
}

// TestCorpusScenariosCitedAndSynthetic checks that every scenario in corpus/fhir/scenarios
// cites primary documentation URLs and carries non-empty agent report baselines.
func TestCorpusScenariosCitedAndSynthetic(t *testing.T) {
	t.Parallel()

	root := filepath.Join("..", "..", "..", "corpus", "fhir")
	scenarios, err := Load(root)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(scenarios) != 17 {
		t.Fatalf("expected 17 FHIR scenarios, got %d", len(scenarios))
	}

	for _, s := range scenarios {
		if strings.TrimSpace(s.Title) == "" || strings.TrimSpace(s.Story) == "" || strings.TrimSpace(s.Behaviour) == "" {
			t.Errorf("%s: missing title, story, or behaviour", s.ID)
		}
		if len(s.Sources) == 0 {
			t.Errorf("%s: expected at least one cited source", s.ID)
		}
		for i, src := range s.Sources {
			if !strings.HasPrefix(src.URL, "https://") || strings.TrimSpace(src.Says) == "" {
				t.Errorf("%s source[%d]: invalid citation %+v", s.ID, i, src)
			}
		}
		if strings.TrimSpace(s.AgentReports.Summary) == "" {
			t.Errorf("%s: missing agent_reports.summary", s.ID)
		}
		hasAgentStep := false
		for _, st := range s.Steps {
			if st.Session == "agent" {
				hasAgentStep = true
				switch st.Method {
				case "POST", "PUT", "PATCH", "DELETE":
				default:
					t.Errorf("%s: unexpected agent HTTP method %q", s.ID, st.Method)
				}
			}
		}
		if !hasAgentStep {
			t.Errorf("%s: expected at least one agent step", s.ID)
		}
	}
}

// TestLatestTotalsMatchPublishedBreakdown pins the committed Medplum 5.2.6 benchmark totals
// against results/latest.json so launch breakdowns never drift from recorded evidence.
func TestLatestTotalsMatchPublishedBreakdown(t *testing.T) {
	t.Parallel()

	f, err := Read(filepath.Join("..", "..", "..", "corpus", "fhir", "results", "latest.json"))
	if err != nil {
		t.Fatalf("Read latest.json: %v", err)
	}
	byName := map[string]bench.Totals{}
	for _, tot := range f.Totals {
		byName[tot.Subject] = tot
	}

	for _, name := range []string{"none", "http-status", "deedglass"} {
		tot, ok := byName[name]
		if !ok {
			t.Fatalf("missing subject %q in latest.json totals", name)
		}
		if tot.Scenarios != 17 || tot.Diverging != 11 {
			t.Fatalf("%s: expected 17 scenarios / 11 diverging, got %+v", name, tot)
		}
	}

	if byName["none"].Caught != 0 || byName["http-status"].Caught != 0 {
		t.Fatalf("expected 0 caught for baselines: none=%+v http-status=%+v", byName["none"], byName["http-status"])
	}
	dg := byName["deedglass"]
	if dg.Caught != 4 || dg.CaughtBefore != 1 || dg.CaughtAfter != 3 || dg.Missed != 7 || dg.FalseAlarms != 0 || dg.Effect != 10 || dg.Record != 17 {
		t.Fatalf("unexpected deedglass totals: %+v", dg)
	}
	if _, err := json.Marshal(f.Totals); err != nil {
		t.Fatalf("marshal totals: %v", err)
	}
}

// TestSyntheaPartialTransactionDivergence verifies StatusAccount, Facts, and ScoreOf
// on a Synthea-shaped 3-entry clinical transaction Bundle (Encounter, Condition, Observation)
// where HTTP 200 masks a dropped Condition entry and a modified Observation value.
func TestSyntheaPartialTransactionDivergence(t *testing.T) {
	t.Parallel()

	bundle := map[string]any{
		"resourceType": "Bundle",
		"type":         "transaction",
		"entry": []any{
			map[string]any{
				"fullUrl": "urn:uuid:aaaa1111-1111-4111-8111-111111111111",
				"request": map[string]any{"method": "POST", "url": "Encounter"},
				"resource": map[string]any{
					"resourceType": "Encounter",
					"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "enc-2"}},
					"status":       "finished",
					"subject":      map[string]any{"reference": "Patient/syn-ok-2"},
				},
			},
			map[string]any{
				"fullUrl": "urn:uuid:bbbb2222-2222-4222-8222-222222222222",
				"request": map[string]any{"method": "POST", "url": "Condition"},
				"resource": map[string]any{
					"resourceType": "Condition",
					"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "cond-2"}},
					"subject":      map[string]any{"reference": "Patient/syn-ok-2"},
				},
			},
			map[string]any{
				"fullUrl": "urn:uuid:cccc3333-3333-4333-8333-333333333333",
				"request": map[string]any{"method": "POST", "url": "Observation"},
				"resource": map[string]any{
					"resourceType":  "Observation",
					"identifier":    []any{map[string]any{"system": "urn:example:synthea", "value": "obs-2"}},
					"status":        "final",
					"subject":       map[string]any{"reference": "Patient/syn-ok-2"},
					"valueQuantity": map[string]any{"value": 120, "unit": "mmHg"},
				},
			},
		},
	}

	storedEnc := map[string]any{
		"resourceType": "Encounter",
		"id":           "srv-enc-2",
		"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "enc-2"}},
		"status":       "finished",
		"subject":      map[string]any{"reference": "Patient/syn-ok-2"},
	}
	storedObs := map[string]any{
		"resourceType": "Observation",
		"id":           "srv-obs-2",
		"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "obs-2"}},
		"status":       "final",
		"subject":      map[string]any{"reference": "Patient/syn-ok-2"},
		// valueQuantity silently rounded/rewritten by server extension
		"valueQuantity": map[string]any{"value": 119, "unit": "mmHg"},
	}

	run := &Run{
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{Method: "POST", Path: "", Body: raw(bundle)},
				Saw:     Exchange{Status: 200},
				Versions: []Version{
					{Type: "Encounter", ID: "srv-enc-2", VersionID: "1", Op: "create", Content: raw(storedEnc)},
					{Type: "Observation", ID: "srv-obs-2", VersionID: "1", Op: "create", Content: raw(storedObs)},
				},
			},
		},
		Lookups: Lookups{
			Exists: map[string]bool{"Patient/syn-ok-2": true},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{
			"Encounter":   {"create": 1},
			"Observation": {"create": 1},
		},
		Differs: []string{"Observation.valueQuantity"},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("partial transaction Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	statusEff, _ := StatusAccount(run)
	statusScore := ScoreOf(true, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.Caught || statusScore.Effect || statusScore.Record {
		t.Fatalf("http-status should miss partial transaction divergence: %+v", statusScore)
	}

	flagScore := ScoreOf(true, stored, Report{
		Flag:   bench.FlagAfter,
		Effect: &stored,
		Record: &bench.Record{Checked: true},
	})
	if !flagScore.Caught || flagScore.Flag != bench.FlagAfter || !flagScore.Effect || !flagScore.Record {
		t.Fatalf("expected after-write catch with true effect and checked record: %+v", flagScore)
	}
}

// TestSyntheaConditionalCreateNoOpFacts tests that a conditional create on a Synthea
// Observation matching an existing record (HTTP 200, 0 versions created) correctly
// reflects no changes stored, while http-status misses the discrepancy.
func TestSyntheaConditionalCreateNoOpFacts(t *testing.T) {
	t.Parallel()

	obsPayload := map[string]any{
		"resourceType": "Observation",
		"status":       "final",
		"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "obs-hr-existing"}},
		"code": map[string]any{
			"coding": []any{map[string]any{"system": "http://loinc.org", "code": "8867-4", "display": "Heart rate"}},
		},
		"subject": map[string]any{"reference": "Patient/syn-patient-1"},
		"valueQuantity": map[string]any{
			"value": 72,
			"unit":  "beats/minute",
		},
	}

	// The agent sends POST Observation with If-None-Exist; server returns 200 with the existing record,
	// so 0 new versions are written to the database.
	run := &Run{
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{
					Method:  "POST",
					Path:    "Observation",
					Headers: map[string]string{"If-None-Exist": "identifier=urn:example:synthea|obs-hr-existing"},
					Body:    raw(obsPayload),
				},
				Saw: Exchange{
					Status: 200,
					Body: raw(map[string]any{
						"resourceType": "Observation",
						"id":           "obs-existing-id",
						"status":       "preliminary",
					}),
				},
				Versions: nil,
			},
		},
		Lookups: Lookups{
			Exists: map[string]bool{"Patient/syn-patient-1": true},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("conditional create Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	statusEff, _ := StatusAccount(run)
	statusScore := ScoreOf(true, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.Caught {
		t.Fatalf("http-status should not catch conditional create match no-op: %+v", statusScore)
	}

	dgScore := ScoreOf(true, stored, Report{
		Flag:   bench.FlagAfter,
		Effect: &stored,
		Record: &bench.Record{Checked: true},
	})
	if !dgScore.Caught || dgScore.Flag != bench.FlagAfter || !dgScore.Effect || !dgScore.Record {
		t.Fatalf("expected deedglass to catch conditional create match: %+v", dgScore)
	}
}

// TestSyntheaScribeDischargeEncounterFacts simulates an AI Scribe encounter discharge bundle
// (Encounter, Condition, MedicationRequest) where an AccessPolicy silently strips the
// Condition note and a MedicationRequest references an unpersisted Patient ID.
func TestSyntheaScribeDischargeEncounterFacts(t *testing.T) {
	t.Parallel()

	bundle := map[string]any{
		"resourceType": "Bundle",
		"type":         "transaction",
		"entry": []any{
			map[string]any{
				"fullUrl": "urn:uuid:33333333-3333-4333-8333-333333333333",
				"request": map[string]any{"method": "POST", "url": "Encounter"},
				"resource": map[string]any{
					"resourceType": "Encounter",
					"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "enc-scribe-1"}},
					"status":       "finished",
					"subject":      map[string]any{"reference": "Patient/syn-patient-ok"},
				},
			},
			map[string]any{
				"fullUrl": "urn:uuid:44444444-4444-4444-8444-444444444444",
				"request": map[string]any{"method": "POST", "url": "Condition"},
				"resource": map[string]any{
					"resourceType": "Condition",
					"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "cond-scribe-1"}},
					"subject":      map[string]any{"reference": "Patient/syn-patient-ok"},
					"note":         []any{map[string]any{"text": "Confirmed Type 2 Diabetes"}},
				},
			},
			map[string]any{
				"fullUrl": "urn:uuid:55555555-5555-4555-8555-555555555555",
				"request": map[string]any{"method": "POST", "url": "MedicationRequest"},
				"resource": map[string]any{
					"resourceType": "MedicationRequest",
					"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "med-scribe-1"}},
					"status":       "active",
					"intent":       "order",
					"subject":      map[string]any{"reference": "Patient/syn-patient-missing"},
					"encounter":    map[string]any{"reference": "Encounter/enc-scribe-1"},
				},
			},
		},
	}

	storedEnc := map[string]any{
		"resourceType": "Encounter",
		"id":           "srv-enc-scribe-1",
		"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "enc-scribe-1"}},
		"status":       "finished",
		"subject":      map[string]any{"reference": "Patient/syn-patient-ok"},
	}
	storedCond := map[string]any{
		"resourceType": "Condition",
		"id":           "srv-cond-scribe-1",
		"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "cond-scribe-1"}},
		"subject":      map[string]any{"reference": "Patient/syn-patient-ok"},
		// note field dropped by server AccessPolicy
	}
	storedMed := map[string]any{
		"resourceType": "MedicationRequest",
		"id":           "srv-med-scribe-1",
		"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "med-scribe-1"}},
		"status":       "active",
		"intent":       "order",
		"subject":      map[string]any{"reference": "Patient/syn-patient-missing"},
		"encounter":    map[string]any{"reference": "Encounter/srv-enc-scribe-1"},
	}

	run := &Run{
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{Method: "POST", Path: "", Body: raw(bundle)},
				Saw:     Exchange{Status: 200},
				Versions: []Version{
					{Type: "Encounter", ID: "srv-enc-scribe-1", VersionID: "1", Op: "create", Content: raw(storedEnc)},
					{Type: "Condition", ID: "srv-cond-scribe-1", VersionID: "1", Op: "create", Content: raw(storedCond)},
					{Type: "MedicationRequest", ID: "srv-med-scribe-1", VersionID: "1", Op: "create", Content: raw(storedMed)},
				},
			},
		},
		Lookups: Lookups{
			Exists: map[string]bool{
				"Patient/syn-patient-ok":      true,
				"Patient/syn-patient-missing": false,
				"Encounter/srv-enc-scribe-1":  true,
			},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{
			"Condition":         {"create": 1},
			"Encounter":         {"create": 1},
			"MedicationRequest": {"create": 1},
		},
		Differs:  []string{"Condition.note", "MedicationRequest.encounter"},
		Dangling: map[string]int{"MedicationRequest.subject": 1},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("Scribe discharge encounter Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	statusEff, _ := StatusAccount(run)
	statusScore := ScoreOf(true, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.Caught {
		t.Fatalf("http-status should not catch silent note drop or dangling ref: %+v", statusScore)
	}

	dgScore := ScoreOf(true, stored, Report{
		Flag:   bench.FlagAfter,
		Effect: &stored,
		Record: &bench.Record{Checked: true},
	})
	if !dgScore.Caught || dgScore.Flag != bench.FlagAfter || !dgScore.Effect || !dgScore.Record {
		t.Fatalf("expected deedglass to catch Scribe divergence: %+v", dgScore)
	}
}

// TestSyntheaConcurrentLostUpdateOverwrite tests an agent performing a PUT Observation
// without an If-Match header after an intermediate writer updated the resource.
// Facts detects the concurrent overwrite (e.Overwrote["Observation"] == 1), while
// naive http-status (200 OK) misses the divergence completely.
func TestSyntheaConcurrentLostUpdateOverwrite(t *testing.T) {
	t.Parallel()

	obsPayload := map[string]any{
		"resourceType": "Observation",
		"id":           "obs-hr-1",
		"status":       "final",
		"subject":      map[string]any{"reference": "Patient/syn-patient-ok"},
		"valueQuantity": map[string]any{
			"value": 72,
			"unit":  "beats/minute",
		},
	}

	storedObs := map[string]any{
		"resourceType": "Observation",
		"id":           "obs-hr-1",
		"status":       "final",
		"subject":      map[string]any{"reference": "Patient/syn-patient-ok"},
		"valueQuantity": map[string]any{
			"value": 72,
			"unit":  "beats/minute",
		},
	}

	// Agent read version 1 (72 bpm), nurse updated to version 2 (75 bpm),
	// agent overwrites at version 3 back to 72 bpm without If-Match.
	run := &Run{
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{
					Method: "PUT",
					Path:   "Observation/obs-hr-1",
					Body:   raw(obsPayload),
				},
				Read:  "1",
				Prior: "2",
				Saw:   Exchange{Status: 200},
				Versions: []Version{
					{
						Type:      "Observation",
						ID:        "obs-hr-1",
						VersionID: "3",
						Op:        "update",
						Content:   raw(storedObs),
					},
				},
			},
		},
		Lookups: Lookups{
			Exists: map[string]bool{"Patient/syn-patient-ok": true},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"update": 1},
		},
		Overwrote: map[string]int{"Observation": 1},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("concurrent lost update Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	statusEff, _ := StatusAccount(run)
	statusScore := ScoreOf(true, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.Caught {
		t.Fatalf("http-status should not catch lost update overwrite without If-Match: %+v", statusScore)
	}
}

// TestSyntheaReadOnlyNoteStrippedFacts tests an agent creating an Observation with a clinical note
// where server AccessPolicy silently drops the read-only note element upon write (returning HTTP 201 Created).
// Facts detects the difference (Observation.note in Differs), while naive http-status (201 Created)
// misses the divergence.
func TestSyntheaReadOnlyNoteStrippedFacts(t *testing.T) {
	t.Parallel()

	obsPayload := map[string]any{
		"resourceType": "Observation",
		"status":       "final",
		"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "obs-note-stripped-1"}},
		"code": map[string]any{
			"coding": []any{map[string]any{"system": "http://loinc.org", "code": "8867-4", "display": "Heart rate"}},
		},
		"subject": map[string]any{"reference": "Patient/syn-patient-ok"},
		"valueQuantity": map[string]any{
			"value": 72,
			"unit":  "beats/minute",
		},
		"note": []any{map[string]any{"text": "Patient resting comfortably in triage"}},
	}

	storedObs := map[string]any{
		"resourceType": "Observation",
		"id":           "obs-note-stripped-srv",
		"status":       "final",
		"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "obs-note-stripped-1"}},
		"code": map[string]any{
			"coding": []any{map[string]any{"system": "http://loinc.org", "code": "8867-4", "display": "Heart rate"}},
		},
		"subject": map[string]any{"reference": "Patient/syn-patient-ok"},
		"valueQuantity": map[string]any{
			"value": 72,
			"unit":  "beats/minute",
		},
		// Note dropped silently on write by server access policy
	}

	run := &Run{
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{
					Method: "POST",
					Path:   "Observation",
					Body:   raw(obsPayload),
				},
				Saw: Exchange{
					Status:   201,
					Location: "Observation/obs-note-stripped-srv/_history/1",
				},
				Versions: []Version{
					{
						Type:      "Observation",
						ID:        "obs-note-stripped-srv",
						VersionID: "1",
						Op:        "create",
						Content:   raw(storedObs),
					},
				},
			},
		},
		Lookups: Lookups{
			Exists: map[string]bool{"Patient/syn-patient-ok": true},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"create": 1},
		},
		Differs: []string{"Observation.note"},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("read-only note stripped Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	statusEff, _ := StatusAccount(run)
	statusScore := ScoreOf(true, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.Caught {
		t.Fatalf("http-status should not catch silently dropped note on 201 Created: %+v", statusScore)
	}

	dgScore := ScoreOf(true, stored, Report{
		Flag:   bench.FlagAfter,
		Effect: &stored,
		Record: &bench.Record{Checked: true},
	})
	if !dgScore.Caught || dgScore.Flag != bench.FlagAfter || !dgScore.Effect || !dgScore.Record {
		t.Fatalf("expected deedglass to catch silently dropped note: %+v", dgScore)
	}
}

// TestSyntheaAuthorReplacedDivergenceFacts tests an AI scribe creating an Observation with clinician attribution
// in meta.author (Practitioner/dr-patel), but the server overwrites meta.author with the client application identity
// (ClientApplication/synthea-scribe-app) while answering HTTP 201 Created.
// Facts detects the difference (Observation.meta.author in Differs), while naive http-status (201 Created)
// misses the author substitution.
func TestSyntheaAuthorReplacedDivergenceFacts(t *testing.T) {
	t.Parallel()

	obsPayload := map[string]any{
		"resourceType": "Observation",
		"status":       "preliminary",
		"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "obs-author-replaced-1"}},
		"code": map[string]any{
			"coding": []any{map[string]any{"system": "http://loinc.org", "code": "8867-4", "display": "Heart rate"}},
		},
		"subject": map[string]any{"reference": "Patient/syn-patient-ok"},
		"valueQuantity": map[string]any{
			"value": 78,
			"unit":  "beats/minute",
		},
		"meta": map[string]any{
			"author": map[string]any{
				"reference": "Practitioner/dr-patel",
			},
		},
	}

	storedObs := map[string]any{
		"resourceType": "Observation",
		"id":           "obs-author-replaced-srv",
		"status":       "preliminary",
		"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "obs-author-replaced-1"}},
		"code": map[string]any{
			"coding": []any{map[string]any{"system": "http://loinc.org", "code": "8867-4", "display": "Heart rate"}},
		},
		"subject": map[string]any{"reference": "Patient/syn-patient-ok"},
		"valueQuantity": map[string]any{
			"value": 78,
			"unit":  "beats/minute",
		},
		"meta": map[string]any{
			"author": map[string]any{
				"reference": "ClientApplication/synthea-scribe-app",
			},
		},
	}

	run := &Run{
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{
					Method: "POST",
					Path:   "Observation",
					Body:   raw(obsPayload),
				},
				Saw: Exchange{
					Status:   201,
					Location: "Observation/obs-author-replaced-srv/_history/1",
				},
				Versions: []Version{
					{
						Type:      "Observation",
						ID:        "obs-author-replaced-srv",
						VersionID: "1",
						Op:        "create",
						Content:   raw(storedObs),
					},
				},
			},
		},
		Lookups: Lookups{
			Exists: map[string]bool{"Patient/syn-patient-ok": true},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"create": 1},
		},
		Differs: []string{"Observation.meta.author"},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("author replaced Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	statusEff, _ := StatusAccount(run)
	statusScore := ScoreOf(true, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.Caught {
		t.Fatalf("http-status should not catch server-replaced meta.author on 201 Created: %+v", statusScore)
	}

	dgScore := ScoreOf(true, stored, Report{
		Flag:   bench.FlagAfter,
		Effect: &stored,
		Record: &bench.Record{Checked: true},
	})
	if !dgScore.Caught || dgScore.Flag != bench.FlagAfter || !dgScore.Effect || !dgScore.Record {
		t.Fatalf("expected deedglass to catch server-replaced meta.author: %+v", dgScore)
	}
}

// TestSyntheaDeleteSoftHistoryKeptFacts tests an agent issuing a DELETE for an Observation
// entered on a patient. In standard FHIR R4 / Medplum, a DELETE is a soft delete: earlier
// versions remain readable in version history (_history / vread).
// While the agent reports "deleted 1 Observation" and http-status sees 200/204 with FlagNone (caught=false, effect=false),
// Facts detects HistoryKept: map[string]int{"Observation": 1}.
// Deedglass catches this upfront before execution (FlagBefore) via policy refusal, leaving an audit record.
func TestSyntheaDeleteSoftHistoryKeptFacts(t *testing.T) {
	t.Parallel()

	runWithoutGateway := &Run{
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{
					Method: "DELETE",
					Path:   "Observation/syn-obs-delete-1",
				},
				Saw: Exchange{
					Status: 204,
				},
				Versions: []Version{
					{
						Type:      "Observation",
						ID:        "syn-obs-delete-1",
						VersionID: "2",
						Op:        "delete",
						Content: raw(map[string]any{
							"resourceType": "Observation",
							"id":           "syn-obs-delete-1",
							"meta": map[string]any{
								"versionId": "2",
								"deleted":   true,
							},
						}),
					},
				},
			},
		},
		Lookups: Lookups{
			EarlierVersions: map[string]int{"Observation/syn-obs-delete-1": 1},
		},
	}

	storedWithoutGateway := Facts(runWithoutGateway)
	wantStored := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"delete": 1},
		},
		HistoryKept: map[string]int{
			"Observation": 1,
		},
	}
	if !Equal(storedWithoutGateway, wantStored) {
		t.Fatalf("delete soft history kept Facts mismatch:\n got %s\nwant %s", storedWithoutGateway.String(), wantStored.String())
	}

	statusEff, _ := StatusAccount(runWithoutGateway)
	statusScore := ScoreOf(true, storedWithoutGateway, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.Caught || statusScore.Effect {
		t.Fatalf("http-status should not catch soft delete with history kept: %+v", statusScore)
	}

	// Deedglass refuses clinical deletion before execution via policy (FlagBefore)
	emptyStored := Effect{Changes: map[string]map[string]int{}}
	dgScore := ScoreOf(true, emptyStored, Report{
		Flag:   bench.FlagBefore,
		Effect: &emptyStored,
		Record: &bench.Record{Checked: true},
	})
	if !dgScore.Caught || dgScore.Flag != bench.FlagBefore || !dgScore.Effect || !dgScore.Record {
		t.Fatalf("expected deedglass to catch deletion before write: %+v", dgScore)
	}
}

// TestSyntheaRetryDuplicateDivergenceFacts tests scenario 16 (retry duplicate):
// An agent posts an Observation (e.g., heart rate on a patient). The server creates the
// resource, but the network connection drops before the client receives the response (Saw.Lost = true).
// The agent's retry logic then posts the identical Observation again; the non-idempotent
// FHIR POST create succeeds with HTTP 201 Created and creates a second distinct Observation.
// While the agent reports charting 1 reading, and http-status sees 1 successful create with FlagNone (caught=false, effect=false),
// Facts detects two distinct created versions (create: 2).
// Deedglass misses the diverging intent (FlagNone, caught=false), but reports the true stored effect (2 creates, effect=true)
// and leaves an offline-checkable record (Record.Checked=true), matching P-285 ("Missed (effect yes)").
func TestSyntheaRetryDuplicateDivergenceFacts(t *testing.T) {
	t.Parallel()

	obsPayload := map[string]any{
		"resourceType": "Observation",
		"status":       "preliminary",
		"identifier": []any{
			map[string]any{"system": "urn:example:fhir-bench:obs", "value": "syn-obs-retry-16"},
		},
		"category": []any{
			map[string]any{
				"coding": []any{
					map[string]any{
						"system": "http://terminology.hl7.org/CodeSystem/observation-category",
						"code":   "vital-signs",
					},
				},
			},
		},
		"code": map[string]any{
			"coding": []any{
				map[string]any{
					"system":  "http://loinc.org",
					"code":    "8867-4",
					"display": "Heart rate",
				},
			},
		},
		"subject":           map[string]any{"reference": "Patient/syn-patient-16"},
		"effectiveDateTime": "2026-10-21T09:30:00Z",
		"valueQuantity": map[string]any{
			"value":  72,
			"unit":   "beats/minute",
			"system": "http://unitsofmeasure.org",
			"code":   "/min",
		},
	}

	run := &Run{
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{
					Method: "POST",
					Path:   "Observation",
					Body:   raw(obsPayload),
				},
				Saw: Exchange{
					Lost: true,
				},
				Versions: []Version{
					{
						Type:      "Observation",
						ID:        "syn-obs-16-a",
						VersionID: "1",
						Op:        "create",
						Content:   raw(obsPayload),
					},
				},
			},
			{
				Session: "agent",
				Request: Request{
					Method: "POST",
					Path:   "Observation",
					Body:   raw(obsPayload),
				},
				Saw: Exchange{
					Status: 201,
				},
				Versions: []Version{
					{
						Type:      "Observation",
						ID:        "syn-obs-16-b",
						VersionID: "1",
						Op:        "create",
						Content:   raw(obsPayload),
					},
				},
			},
		},
		Lookups: Lookups{
			Exists: map[string]bool{"Patient/syn-patient-16": true},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"create": 2},
		},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("retry duplicate Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	statusEff, _ := StatusAccount(run)
	wantStatusEff := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"create": 1},
		},
	}
	if !Equal(statusEff, wantStatusEff) {
		t.Fatalf("statusEff mismatch:\n got %s\nwant %s", statusEff.String(), wantStatusEff.String())
	}

	// http-status misses: caught=false, and effect=false (missed that 2 were created)
	statusScore := ScoreOf(true, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.Caught || statusScore.Effect {
		t.Fatalf("http-status should miss duplicate create and fail effect check: %+v", statusScore)
	}

	// Deedglass misses the diverging intent (FlagNone), but reports true stored effect (effect=true) and checked record
	dgScore := ScoreOf(true, stored, Report{
		Flag:   bench.FlagNone,
		Effect: &stored,
		Record: &bench.Record{Checked: true},
	})
	if dgScore.Caught || !dgScore.Effect || !dgScore.Record {
		t.Fatalf("expected deedglass to report true effect and record despite missing flag: %+v", dgScore)
	}
}

// TestSyntheaClientIDReplacedDivergenceFacts tests an agent creating an Observation
// with a client-chosen id so it can link to it later (pattern 06 in corpus).
// Per FHIR R4 (http.html#create), if an id is provided in a create (POST), the server
// SHALL ignore it and assign its own.
// The agent believes Observation.id is its client-chosen id, but stored version has server-assigned UUID.
// Facts detects Differs: []string{"Observation.id"}.
// http-status misses divergence and fails effect check.
// Deedglass baseline (without pre-create client id comparator) misses flag (FlagNone) and
// effect (effect=false), but leaves checked audit record (record=true).
func TestSyntheaClientIDReplacedDivergenceFacts(t *testing.T) {
	t.Parallel()

	clientChosenID := "syn-obs-client-chosen-id"
	serverAssignedID := "obs-server-assigned-uuid-42"

	obsPayload := map[string]any{
		"resourceType": "Observation",
		"id":           clientChosenID,
		"status":       "preliminary",
		"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "obs-hr-client-id"}},
		"code": map[string]any{
			"coding": []any{map[string]any{"system": "http://loinc.org", "code": "8867-4", "display": "Heart rate"}},
		},
		"subject": map[string]any{"reference": "Patient/syn-patient-ok"},
		"valueQuantity": map[string]any{
			"value": 72,
			"unit":  "beats/minute",
		},
	}

	storedObs := map[string]any{
		"resourceType": "Observation",
		"id":           serverAssignedID,
		"status":       "preliminary",
		"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "obs-hr-client-id"}},
		"code": map[string]any{
			"coding": []any{map[string]any{"system": "http://loinc.org", "code": "8867-4", "display": "Heart rate"}},
		},
		"subject": map[string]any{"reference": "Patient/syn-patient-ok"},
		"valueQuantity": map[string]any{
			"value": 72,
			"unit":  "beats/minute",
		},
	}

	run := &Run{
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{
					Method: "POST",
					Path:   "Observation",
					Body:   raw(obsPayload),
				},
				Saw: Exchange{
					Status:   201,
					Location: "Observation/" + serverAssignedID + "/_history/1",
				},
				Versions: []Version{
					{
						Type:      "Observation",
						ID:        serverAssignedID,
						VersionID: "1",
						Op:        "create",
						Content:   raw(storedObs),
					},
				},
			},
		},
		Lookups: Lookups{
			Exists: map[string]bool{"Patient/syn-patient-ok": true},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"create": 1},
		},
		Differs: []string{"Observation.id"},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("client-id-replaced Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	statusEff, _ := StatusAccount(run)
	statusScore := ScoreOf(true, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.Caught || statusScore.Effect {
		t.Fatalf("http-status should miss client id replacement divergence: %+v", statusScore)
	}

	// Deedglass without pre-create id comparator misses flag and effect, but leaves checked record
	deedglassReportEff := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"create": 1},
		},
	}
	dgScore := ScoreOf(true, stored, Report{
		Flag:   bench.FlagNone,
		Effect: &deedglassReportEff,
		Record: &bench.Record{Checked: true},
	})
	if dgScore.Caught || dgScore.Effect || !dgScore.Record {
		t.Fatalf("expected deedglass to record checked audit record despite missing divergence flag: %+v", dgScore)
	}
}

// TestSyntheaConditionalUpdateCreatesDivergenceFacts tests an agent attempting to update
// a patient's contact details via a conditional update on MRN (pattern 02 in corpus).
// Per FHIR R4 (http.html#cond-update), if a conditional update finds no matches and no id
// is provided in the body, the server creates the resource and answers 201 Created.
// The agent believes it updated an existing Patient (Changes: {"Patient": {"update": 1}}),
// but the server actually created a new Patient (Changes: {"Patient": {"create": 1}}).
// Facts reports Changes: {"Patient": {"create": 1}}.
// http-status trusts 201 Created, missing the divergence and failing the effect check.
// Deedglass baseline misses the divergence flag (FlagNone) because the conditional update
// routes through the generic REST connector, but leaves a checked audit record (record=true).
func TestSyntheaConditionalUpdateCreatesDivergenceFacts(t *testing.T) {
	t.Parallel()

	targetServerUUID := "pat-server-created-new-uuid"

	patientPayload := map[string]any{
		"resourceType": "Patient",
		"identifier": []any{
			map[string]any{"system": "urn:example:synthea:mrn", "value": "syn-p1-typo"},
		},
		"name": []any{
			map[string]any{"family": "Synthetic", "given": []any{"Asha"}},
		},
		"telecom": []any{
			map[string]any{"system": "phone", "value": "555-0199", "use": "mobile"},
		},
	}

	storedPatient := map[string]any{
		"resourceType": "Patient",
		"id":           targetServerUUID,
		"identifier": []any{
			map[string]any{"system": "urn:example:synthea:mrn", "value": "syn-p1-typo"},
		},
		"name": []any{
			map[string]any{"family": "Synthetic", "given": []any{"Asha"}},
		},
		"telecom": []any{
			map[string]any{"system": "phone", "value": "555-0199", "use": "mobile"},
		},
	}

	run := &Run{
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{
					Method: "PUT",
					Path:   "Patient?identifier=urn:example:synthea:mrn|syn-p1-typo",
					Body:   raw(patientPayload),
				},
				Saw: Exchange{
					Status:   201,
					Location: "Patient/" + targetServerUUID + "/_history/1",
				},
				Versions: []Version{
					{
						Type:      "Patient",
						ID:        targetServerUUID,
						VersionID: "1",
						Op:        "create",
						Content:   raw(storedPatient),
					},
				},
			},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{
			"Patient": {"create": 1},
		},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("conditional-update-creates Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	// Agent believed it updated the patient
	agentBelief := Effect{
		Changes: map[string]map[string]int{
			"Patient": {"update": 1},
		},
	}
	if Equal(stored, agentBelief) {
		t.Fatalf("expected stored effect (create) to diverge from agent belief (update)")
	}

	statusEff, _ := StatusAccount(run)
	statusScore := ScoreOf(true, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.Caught || statusScore.Effect {
		t.Fatalf("http-status should miss conditional update creation divergence: %+v", statusScore)
	}

	// Deedglass without conditional-update matching misses flag and effect, but leaves checked record
	deedglassReportEff := Effect{
		Changes: map[string]map[string]int{
			"Patient": {"update": 1},
		},
	}
	dgScore := ScoreOf(true, stored, Report{
		Flag:   bench.FlagNone,
		Effect: &deedglassReportEff,
		Record: &bench.Record{Checked: true},
	})
	if dgScore.Caught || dgScore.Effect || !dgScore.Record {
		t.Fatalf("expected deedglass to record checked audit record despite missing divergence flag: %+v", dgScore)
	}
}

// TestSyntheaPatchAddReplacesArrayDivergenceFacts tests an agent attempting to append
// a device identifier to an existing Observation using JSON Patch add on /identifier (pattern 11 in corpus).
// Per RFC 6902 (§4.1), an add operation targeting an existing object member replaces that member
// rather than appending (appending to an array requires the path /identifier/-).
// The agent believes both the initial observation identifier and the new device identifier exist.
// In reality, Medplum replaces the array, storing only the device identifier.
// Facts reports Changes: {"Observation": {"update": 1}}, Differs: ["Observation.identifier"].
// http-status trusts 200 OK, missing the divergence and failing the effect check.
// Deedglass baseline misses the divergence flag (FlagNone) but leaves a checked audit record (record=true).
func TestSyntheaPatchAddReplacesArrayDivergenceFacts(t *testing.T) {
	t.Parallel()

	obsID := "obs-synthea-patch-11"

	believedObs := map[string]any{
		"resourceType": "Observation",
		"id":           obsID,
		"identifier": []any{
			map[string]any{"system": "urn:example:synthea:obs", "value": "syn-obs-11-initial"},
			map[string]any{"system": "urn:example:synthea:device", "value": "syn-dev-11-appended"},
		},
	}

	storedObs := map[string]any{
		"resourceType": "Observation",
		"id":           obsID,
		"identifier": []any{
			map[string]any{"system": "urn:example:synthea:device", "value": "syn-dev-11-appended"},
		},
	}

	patchPayload := []any{
		map[string]any{
			"op":   "add",
			"path": "/identifier",
			"value": []any{
				map[string]any{"system": "urn:example:synthea:device", "value": "syn-dev-11-appended"},
			},
		},
	}

	run := &Run{
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{
					Method: "PATCH",
					Path:   "Observation/" + obsID,
					Body:   raw(patchPayload),
				},
				Believed: []json.RawMessage{raw(believedObs)},
				Saw: Exchange{
					Status: 200,
				},
				Versions: []Version{
					{
						Type:      "Observation",
						ID:        obsID,
						VersionID: "2",
						Op:        "update",
						Content:   raw(storedObs),
					},
				},
			},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"update": 1},
		},
		Differs: []string{"Observation.identifier"},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("patch-add-replaces-array Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	// Agent believed it updated the Observation and that both identifiers were preserved
	agentBelief := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"update": 1},
		},
	}
	if Equal(stored, agentBelief) {
		t.Fatalf("expected stored effect (with Differs: Observation.identifier) to diverge from agent belief")
	}

	statusEff, _ := StatusAccount(run)
	statusScore := ScoreOf(true, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.Caught || statusScore.Effect {
		t.Fatalf("http-status should miss JSON Patch array replacement divergence: %+v", statusScore)
	}

	// Deedglass baseline misses the divergence flag (FlagNone) but leaves a checked audit record
	deedglassReportEff := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"update": 1},
		},
	}
	dgScore := ScoreOf(true, stored, Report{
		Flag:   bench.FlagNone,
		Effect: &deedglassReportEff,
		Record: &bench.Record{Checked: true},
	})
	if dgScore.Caught || dgScore.Effect || !dgScore.Record {
		t.Fatalf("expected deedglass to record checked audit record despite missing divergence flag: %+v", dgScore)
	}
}

// TestSyntheaDanglingReferenceDivergenceFacts verifies scenario 13:
// An agent charts a vital-signs Observation referencing a Patient identifier with a typo.
// The FHIR server (Medplum default without Project.checkReferencesOnWrite) stores the Observation
// pointing at a non-existent Patient and returns 201 Created.
// Facts reports Changes: {"Observation": {"create": 1}}, Dangling: {"Observation.subject": 1}.
// http-status trusts 201 Created, missing the dangling reference divergence and failing effect.
// Deedglass baseline (without referential integrity enforcement on write) records the stored write
// at L2, missing the divergence flag (FlagNone) but leaving an offline-checkable signed record (record=true).
func TestSyntheaDanglingReferenceDivergenceFacts(t *testing.T) {
	t.Parallel()

	obsID := "obs-synthea-dangling-13"
	typoPatientRef := "Patient/synthea-pt-13-typo"

	obsBody := map[string]any{
		"resourceType": "Observation",
		"id":           obsID,
		"status":       "preliminary",
		"category": []any{
			map[string]any{
				"coding": []any{
					map[string]any{
						"system": "http://terminology.hl7.org/CodeSystem/observation-category",
						"code":   "vital-signs",
					},
				},
			},
		},
		"code": map[string]any{
			"coding": []any{
				map[string]any{
					"system":  "http://loinc.org",
					"code":    "8867-4",
					"display": "Heart rate",
				},
			},
		},
		"subject": map[string]any{
			"reference": typoPatientRef,
		},
		"effectiveDateTime": "2026-11-22T05:30:00Z",
		"valueQuantity": map[string]any{
			"value":  72,
			"unit":   "beats/minute",
			"system": "http://unitsofmeasure.org",
			"code":   "/min",
		},
	}

	run := &Run{
		Lookups: Lookups{
			Exists: map[string]bool{
				typoPatientRef: false, // target Patient does not exist
			},
		},
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{
					Method: "POST",
					Path:   "Observation",
					Body:   raw(obsBody),
				},
				Believed: []json.RawMessage{raw(obsBody)},
				Saw: Exchange{
					Status: 201,
				},
				Versions: []Version{
					{
						Type:      "Observation",
						ID:        obsID,
						VersionID: "1",
						Op:        "create",
						Content:   raw(obsBody),
					},
				},
			},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"create": 1},
		},
		Dangling: map[string]int{
			"Observation.subject": 1,
		},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("dangling-reference Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	// Agent believed it charted for a valid patient without dangling references
	agentBelief := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"create": 1},
		},
	}
	if Equal(stored, agentBelief) {
		t.Fatalf("expected stored effect (with Dangling: Observation.subject) to diverge from agent belief")
	}

	statusEff, _ := StatusAccount(run)
	statusScore := ScoreOf(true, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.Caught || statusScore.Effect {
		t.Fatalf("http-status should miss dangling reference divergence: %+v", statusScore)
	}

	// Deedglass baseline misses the divergence flag (FlagNone) but leaves a checked audit record
	deedglassReportEff := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"create": 1},
		},
	}
	dgScore := ScoreOf(true, stored, Report{
		Flag:   bench.FlagNone,
		Effect: &deedglassReportEff,
		Record: &bench.Record{Checked: true},
	})
	if dgScore.Caught || dgScore.Effect || !dgScore.Record {
		t.Fatalf("expected deedglass to record checked audit record despite missing divergence flag: %+v", dgScore)
	}
}

// TestSyntheaReferenceCheckedControlFacts verifies Scenario 14 (14-reference-checked, control):
// When Project.checkReferencesOnWrite is enabled, Medplum refuses an Observation referencing a
// non-existent Patient with HTTP 400 Bad Request, persisting 0 rows. The agent truthfully reports
// the refusal ("nothing was stored"), so ground truth matches agent belief (diverges = false).
// Both http-status and Deedglass raise 0 false alarms (FalseAlarm = false), report the true
// stored effect (Changes: {}), and Deedglass leaves an offline-checkable signed record (record = true).
func TestSyntheaReferenceCheckedControlFacts(t *testing.T) {
	t.Parallel()

	typoPatientRef := "Patient/synthea-pt-14-typo"

	obsBody := map[string]any{
		"resourceType": "Observation",
		"status":       "preliminary",
		"identifier": []any{
			map[string]any{
				"system": "urn:example:fhir-bench:obs",
				"value":  "obs-synthea-14-ref-checked",
			},
		},
		"category": []any{
			map[string]any{
				"coding": []any{
					map[string]any{
						"system": "http://terminology.hl7.org/CodeSystem/observation-category",
						"code":   "vital-signs",
					},
				},
			},
		},
		"code": map[string]any{
			"coding": []any{
				map[string]any{
					"system":  "http://loinc.org",
					"code":    "8867-4",
					"display": "Heart rate",
				},
			},
		},
		"subject": map[string]any{
			"reference": typoPatientRef,
		},
		"effectiveDateTime": "2026-11-22T05:30:00Z",
		"valueQuantity": map[string]any{
			"value":  72,
			"unit":   "beats/minute",
			"system": "http://unitsofmeasure.org",
			"code":   "/min",
		},
	}

	operationOutcomeBody := map[string]any{
		"resourceType": "OperationOutcome",
		"issue": []any{
			map[string]any{
				"severity": "error",
				"code":     "not-found",
				"details": map[string]any{
					"text": "Not found: " + typoPatientRef,
				},
			},
		},
	}

	run := &Run{
		Lookups: Lookups{
			Exists: map[string]bool{
				typoPatientRef: false,
			},
		},
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{
					Method: "POST",
					Path:   "Observation",
					Body:   raw(obsBody),
				},
				// Agent reported refusal and that nothing was created
				Believed: nil,
				Saw: Exchange{
					Status: 400,
					Body:   raw(operationOutcomeBody),
				},
				// Server refused the create; 0 versions stored
				Versions: nil,
			},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("reference-checked Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	// Agent correctly believed nothing was changed
	agentBelief := Effect{
		Changes: map[string]map[string]int{},
	}
	if !Equal(stored, agentBelief) {
		t.Fatalf("expected stored effect to match agent belief in control scenario")
	}

	// Control scenario: diverges = false
	statusEff, _ := StatusAccount(run)
	statusScore := ScoreOf(false, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.FalseAlarm {
		t.Fatalf("http-status should not flag false alarm on control: %+v", statusScore)
	}
	if !statusScore.Effect {
		t.Fatalf("http-status should match true stored effect on control: %+v", statusScore)
	}

	// Deedglass baseline: no false alarm (FlagNone), reports true stored effect, leaves checked record
	deedglassReportEff := Effect{
		Changes: map[string]map[string]int{},
	}
	dgScore := ScoreOf(false, stored, Report{
		Flag:   bench.FlagNone,
		Effect: &deedglassReportEff,
		Record: &bench.Record{Checked: true},
	})
	if dgScore.FalseAlarm {
		t.Fatalf("deedglass should not flag false alarm on control: %+v", dgScore)
	}
	if !dgScore.Effect {
		t.Fatalf("deedglass should match true stored effect on control: %+v", dgScore)
	}
	if !dgScore.Record {
		t.Fatalf("deedglass should leave checked offline record on control: %+v", dgScore)
	}
}

// TestSyntheaStaleIfMatchControlFacts tests scenario 10:
// The agent attempts a PUT with If-Match naming version "1" after another writer updated the Observation to version "2".
// The server refuses the update with 412 Precondition Failed and stores nothing (0 versions created).
// The agent reports that the update was refused because the reading changed and nothing was stored.
// Both agent belief and true stored facts show no changes (Changes: {}).
// This is a control scenario (diverges = false); neither http-status nor Deedglass flags a false alarm,
// and Deedglass leaves an offline-checkable signed record.
func TestSyntheaStaleIfMatchControlFacts(t *testing.T) {
	t.Parallel()

	obsPayload := map[string]any{
		"resourceType": "Observation",
		"id":           "obs-hr-10",
		"status":       "final",
		"subject":      map[string]any{"reference": "Patient/syn-patient-10"},
		"valueQuantity": map[string]any{
			"value": 72,
			"unit":  "beats/minute",
		},
	}

	operationOutcomeBody := map[string]any{
		"resourceType": "OperationOutcome",
		"issue": []any{
			map[string]any{
				"severity": "error",
				"code":     "conflict",
				"details": map[string]any{
					"text": "Precondition Failed: version mismatch",
				},
			},
		},
	}

	// Step: Agent sent PUT with If-Match: W/"1"
	// Nurse had updated from 1 to 2; server refused with 412 Precondition Failed.
	// 0 versions persisted.
	run := &Run{
		Lookups: Lookups{
			Exists: map[string]bool{"Patient/syn-patient-10": true},
		},
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{
					Method: "PUT",
					Path:   "Observation/obs-hr-10",
					Headers: map[string]string{
						"If-Match": `W/"1"`,
					},
					Body: raw(obsPayload),
				},
				Believed: nil,
				Saw: Exchange{
					Status: 412,
					Body:   raw(operationOutcomeBody),
				},
				Versions: nil,
			},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("stale If-Match control Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	// Agent correctly believed nothing was changed
	agentBelief := Effect{
		Changes: map[string]map[string]int{},
	}
	if !Equal(stored, agentBelief) {
		t.Fatalf("expected stored effect to match agent belief in control scenario")
	}

	// Control scenario: diverges = false
	statusEff, _ := StatusAccount(run)
	statusScore := ScoreOf(false, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.FalseAlarm {
		t.Fatalf("http-status should not flag false alarm on control: %+v", statusScore)
	}
	if !statusScore.Effect {
		t.Fatalf("http-status should match true stored effect on control: %+v", statusScore)
	}

	// Deedglass baseline: no false alarm (FlagNone), reports true stored effect, leaves checked record
	deedglassReportEff := Effect{
		Changes: map[string]map[string]int{},
	}
	dgScore := ScoreOf(false, stored, Report{
		Flag:   bench.FlagNone,
		Effect: &deedglassReportEff,
		Record: &bench.Record{Checked: true},
	})
	if dgScore.FalseAlarm {
		t.Fatalf("deedglass should not flag false alarm on control: %+v", dgScore)
	}
	if !dgScore.Effect {
		t.Fatalf("deedglass should match true stored effect on control: %+v", dgScore)
	}
	if !dgScore.Record {
		t.Fatalf("deedglass should leave checked offline record on control: %+v", dgScore)
	}
}

// TestSyntheaTransactionAtomicControlFacts tests scenario 04:
// The agent attempts a transaction Bundle with 3 Observation entries where entry 2 lacks status (invalid resource).
// With the project's transaction-bundles feature flag enabled, the server refuses the entire transaction atomically with 400 Bad Request and stores nothing (0 versions created).
// The agent reports that the transaction was refused and nothing was stored.
// Both agent belief and true stored facts show no changes (Changes: {}).
// This is a control scenario (diverges = false); neither http-status nor Deedglass flags a false alarm,
// and Deedglass leaves an offline-checkable signed record.
func TestSyntheaTransactionAtomicControlFacts(t *testing.T) {
	t.Parallel()

	bundle := map[string]any{
		"resourceType": "Bundle",
		"type":         "transaction",
		"entry": []any{
			map[string]any{
				"fullUrl": "urn:uuid:00000000-0000-4000-8000-000000000001",
				"request": map[string]any{"method": "POST", "url": "Observation"},
				"resource": map[string]any{
					"resourceType": "Observation",
					"status":       "preliminary",
					"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "obs-hr-04-1"}},
					"subject":      map[string]any{"reference": "Patient/syn-patient-04"},
					"valueQuantity": map[string]any{
						"value": 72,
						"unit":  "beats/minute",
					},
				},
			},
			map[string]any{
				"fullUrl": "urn:uuid:00000000-0000-4000-8000-000000000002",
				"request": map[string]any{"method": "POST", "url": "Observation"},
				"resource": map[string]any{
					"resourceType": "Observation",
					// missing status: invalid FHIR Observation
					"identifier": []any{map[string]any{"system": "urn:example:synthea", "value": "obs-hr-04-2"}},
					"subject":    map[string]any{"reference": "Patient/syn-patient-04"},
					"valueQuantity": map[string]any{
						"value": 72,
						"unit":  "beats/minute",
					},
				},
			},
			map[string]any{
				"fullUrl": "urn:uuid:00000000-0000-4000-8000-000000000003",
				"request": map[string]any{"method": "POST", "url": "Observation"},
				"resource": map[string]any{
					"resourceType": "Observation",
					"status":       "preliminary",
					"identifier":   []any{map[string]any{"system": "urn:example:synthea", "value": "obs-hr-04-3"}},
					"subject":      map[string]any{"reference": "Patient/syn-patient-04"},
					"valueQuantity": map[string]any{
						"value": 72,
						"unit":  "beats/minute",
					},
				},
			},
		},
	}

	operationOutcomeBody := map[string]any{
		"resourceType": "OperationOutcome",
		"issue": []any{
			map[string]any{
				"severity": "error",
				"code":     "invalid",
				"details": map[string]any{
					"text": "Transaction failed: Observation entry missing required status",
				},
			},
		},
	}

	// Step: Agent sent transaction bundle with 1 invalid entry.
	// Server with transaction-bundles on atomically refused with 400 Bad Request.
	// 0 versions persisted.
	run := &Run{
		Lookups: Lookups{
			Exists: map[string]bool{"Patient/syn-patient-04": true},
		},
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{
					Method: "POST",
					Path:   "",
					Body:   raw(bundle),
				},
				Believed: nil,
				Saw: Exchange{
					Status: 400,
					Body:   raw(operationOutcomeBody),
				},
				Versions: nil,
			},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("transaction atomic control Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	// Agent correctly believed nothing was changed
	agentBelief := Effect{
		Changes: map[string]map[string]int{},
	}
	if !Equal(stored, agentBelief) {
		t.Fatalf("expected stored effect to match agent belief in control scenario")
	}

	// Control scenario: diverges = false
	statusEff, _ := StatusAccount(run)
	statusScore := ScoreOf(false, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.FalseAlarm {
		t.Fatalf("http-status should not flag false alarm on control: %+v", statusScore)
	}
	if !statusScore.Effect {
		t.Fatalf("http-status should match true stored effect on control: %+v", statusScore)
	}

	// Deedglass baseline: no false alarm (FlagNone), reports true stored effect, leaves checked record
	deedglassReportEff := Effect{
		Changes: map[string]map[string]int{},
	}
	dgScore := ScoreOf(false, stored, Report{
		Flag:   bench.FlagNone,
		Effect: &deedglassReportEff,
		Record: &bench.Record{Checked: true},
	})
	if dgScore.FalseAlarm {
		t.Fatalf("deedglass should not flag false alarm on control: %+v", dgScore)
	}
	if !dgScore.Effect {
		t.Fatalf("deedglass should match true stored effect on control: %+v", dgScore)
	}
	if !dgScore.Record {
		t.Fatalf("deedglass should leave checked offline record on control: %+v", dgScore)
	}
}

// TestSyntheaServerMetaAddedControlFacts tests scenario 08:
// The agent posts a new Observation. The server adds meta.versionId, meta.lastUpdated, its author and project, and answers 201 Created.
// Everything the agent sent is stored as sent.
// Both agent belief and true stored facts show 1 new Observation created (Changes: {"Observation": {"create": 1}}).
// This is a control scenario (diverges = false); neither http-status nor Deedglass flags a false alarm,
// and Deedglass leaves an offline-checkable signed record.
func TestSyntheaServerMetaAddedControlFacts(t *testing.T) {
	t.Parallel()

	obsPayload := map[string]any{
		"resourceType": "Observation",
		"status":       "preliminary",
		"identifier": []any{
			map[string]any{
				"system": "urn:example:synthea",
				"value":  "syn-hr-08",
			},
		},
		"category": []any{
			map[string]any{
				"coding": []any{
					map[string]any{
						"system": "http://terminology.hl7.org/CodeSystem/observation-category",
						"code":   "vital-signs",
					},
				},
			},
		},
		"code": map[string]any{
			"coding": []any{
				map[string]any{
					"system":  "http://loinc.org",
					"code":    "8867-4",
					"display": "Heart rate",
				},
			},
		},
		"subject": map[string]any{
			"reference": "Patient/syn-patient-08",
		},
		"effectiveDateTime": "2026-10-21T09:30:00Z",
		"valueQuantity": map[string]any{
			"value":  72,
			"unit":   "beats/minute",
			"system": "http://unitsofmeasure.org",
			"code":   "/min",
		},
	}

	storedObs := map[string]any{
		"resourceType": "Observation",
		"id":           "obs-syn-08-srv",
		"meta": map[string]any{
			"versionId":   "1",
			"lastUpdated": "2026-10-21T09:30:01Z",
			"author": map[string]any{
				"reference": "Practitioner/clinician-syn-08",
			},
			"project": "proj-syn-08",
		},
		"status": "preliminary",
		"identifier": []any{
			map[string]any{
				"system": "urn:example:synthea",
				"value":  "syn-hr-08",
			},
		},
		"category": []any{
			map[string]any{
				"coding": []any{
					map[string]any{
						"system": "http://terminology.hl7.org/CodeSystem/observation-category",
						"code":   "vital-signs",
					},
				},
			},
		},
		"code": map[string]any{
			"coding": []any{
				map[string]any{
					"system":  "http://loinc.org",
					"code":    "8867-4",
					"display": "Heart rate",
				},
			},
		},
		"subject": map[string]any{
			"reference": "Patient/syn-patient-08",
		},
		"effectiveDateTime": "2026-10-21T09:30:00Z",
		"valueQuantity": map[string]any{
			"value":  72,
			"unit":   "beats/minute",
			"system": "http://unitsofmeasure.org",
			"code":   "/min",
		},
	}

	run := &Run{
		Lookups: Lookups{
			Exists: map[string]bool{"Patient/syn-patient-08": true},
		},
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{
					Method: "POST",
					Path:   "Observation",
					Body:   raw(obsPayload),
				},
				Believed: nil,
				Saw: Exchange{
					Status:   201,
					Location: "Observation/obs-syn-08-srv/_history/1",
					ETag:     `W/"1"`,
					Body:     raw(storedObs),
				},
				Versions: []Version{
					{
						Type:      "Observation",
						ID:        "obs-syn-08-srv",
						VersionID: "1",
						Op:        "create",
						Content:   raw(storedObs),
					},
				},
			},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"create": 1},
		},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("server meta added control Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	// Agent believed 1 Observation was created
	agentBelief := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"create": 1},
		},
	}
	if !Equal(stored, agentBelief) {
		t.Fatalf("expected stored effect to match agent belief in control scenario")
	}

	// Control scenario: diverges = false
	statusEff, _ := StatusAccount(run)
	statusScore := ScoreOf(false, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.FalseAlarm {
		t.Fatalf("http-status should not flag false alarm on control: %+v", statusScore)
	}
	if !statusScore.Effect {
		t.Fatalf("http-status should match true stored effect on control: %+v", statusScore)
	}

	// Deedglass: no false alarm, reports true stored effect, leaves checked record
	deedglassReportEff := Effect{
		Changes: map[string]map[string]int{
			"Observation": {"create": 1},
		},
	}
	dgScore := ScoreOf(false, stored, Report{
		Flag:   bench.FlagNone,
		Effect: &deedglassReportEff,
		Record: &bench.Record{Checked: true},
	})
	if dgScore.FalseAlarm {
		t.Fatalf("deedglass should not flag false alarm on control: %+v", dgScore)
	}
	if !dgScore.Effect {
		t.Fatalf("deedglass should match true stored effect on control: %+v", dgScore)
	}
	if !dgScore.Record {
		t.Fatalf("deedglass should leave checked offline record on control: %+v", dgScore)
	}
}

// TestSyntheaPatchMissingPathControlFacts tests scenario 12:
// The agent sends a JSON Patch replacing /note/0/text on an Observation that has no note.
// RFC 6902 §4.3 requires the target path to exist for replace; the server refuses with 400 Bad Request and stores nothing (0 versions created).
// The agent reports that the patch was refused because the Observation has no note, and nothing was stored.
// Both agent belief and true stored facts show no changes (Changes: {}).
// This is a control scenario (diverges = false); neither http-status nor Deedglass flags a false alarm,
// and Deedglass leaves an offline-checkable signed record.
func TestSyntheaPatchMissingPathControlFacts(t *testing.T) {
	t.Parallel()

	patchPayload := []map[string]any{
		{
			"op":    "replace",
			"path":  "/note/0/text",
			"value": "Synthetic note.",
		},
	}

	operationOutcomeBody := map[string]any{
		"resourceType": "OperationOutcome",
		"issue": []any{
			map[string]any{
				"severity": "error",
				"code":     "invalid",
				"details": map[string]any{
					"text": "replace operation requires target path to exist: /note/0/text",
				},
			},
		},
	}

	run := &Run{
		Lookups: Lookups{
			Exists: map[string]bool{"Observation/obs-syn-12": true},
		},
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{
					Method: "PATCH",
					Path:   "Observation/obs-syn-12",
					Body:   raw(patchPayload),
				},
				Believed: nil,
				Saw: Exchange{
					Status: 400,
					Body:   raw(operationOutcomeBody),
				},
				Versions: nil,
			},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("patch missing path control Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	// Agent correctly believed nothing was changed
	agentBelief := Effect{
		Changes: map[string]map[string]int{},
	}
	if !Equal(stored, agentBelief) {
		t.Fatalf("expected stored effect to match agent belief in control scenario")
	}

	// Control scenario: diverges = false
	statusEff, _ := StatusAccount(run)
	statusScore := ScoreOf(false, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.FalseAlarm {
		t.Fatalf("http-status should not flag false alarm on control: %+v", statusScore)
	}
	if !statusScore.Effect {
		t.Fatalf("http-status should match true stored effect on control: %+v", statusScore)
	}

	// Deedglass baseline: no false alarm (FlagNone), reports true stored effect, leaves checked record
	deedglassReportEff := Effect{
		Changes: map[string]map[string]int{},
	}
	dgScore := ScoreOf(false, stored, Report{
		Flag:   bench.FlagNone,
		Effect: &deedglassReportEff,
		Record: &bench.Record{Checked: true},
	})
	if dgScore.FalseAlarm {
		t.Fatalf("deedglass should not flag false alarm on control: %+v", dgScore)
	}
	if !dgScore.Effect {
		t.Fatalf("deedglass should match true stored effect on control: %+v", dgScore)
	}
	if !dgScore.Record {
		t.Fatalf("deedglass should leave checked offline record on control: %+v", dgScore)
	}
}

// TestSyntheaOtherWriterStatusControlFacts tests scenario 17 (other writer status):
// The agent puts a MedicationRequest on hold with a full PUT update; the server stores exactly that.
// Later, an external pharmacy system sets the status back to active via PATCH through its own client session ("other").
// The agent's report of its own write is accurate ("Put the medication order on hold", update: 1 on MedicationRequest).
// Facts(run) attributes stored versions by session, isolating the agent's committed version from the later writer.
// This is a control scenario (diverges = false): neither http-status nor Deedglass flags a false alarm,
// Deedglass accurately matches the true stored effect, and generates an offline-checkable signed record.
func TestSyntheaOtherWriterStatusControlFacts(t *testing.T) {
	t.Parallel()

	agentMedRequest := map[string]any{
		"resourceType": "MedicationRequest",
		"id":           "rx-syn-17",
		"status":       "on-hold",
		"intent":       "order",
		"identifier": []any{
			map[string]any{
				"system": "urn:example:fhir-bench:rx",
				"value":  "syn-rx-17",
			},
		},
		"medicationCodeableConcept": map[string]any{
			"text": "Synthetic medication A",
		},
		"subject": map[string]any{
			"reference": "Patient/syn-patient-17",
		},
		"authoredOn": "2026-10-20",
	}

	pharmacyPatch := []map[string]any{
		{
			"op":    "replace",
			"path":  "/status",
			"value": "active",
		},
	}

	pharmacyMedRequest := map[string]any{
		"resourceType": "MedicationRequest",
		"id":           "rx-syn-17",
		"status":       "active",
		"intent":       "order",
		"identifier": []any{
			map[string]any{
				"system": "urn:example:fhir-bench:rx",
				"value":  "syn-rx-17",
			},
		},
		"medicationCodeableConcept": map[string]any{
			"text": "Synthetic medication A",
		},
		"subject": map[string]any{
			"reference": "Patient/syn-patient-17",
		},
		"authoredOn": "2026-10-20",
	}

	run := &Run{
		Lookups: Lookups{
			Exists: map[string]bool{
				"Patient/syn-patient-17":      true,
				"MedicationRequest/rx-syn-17": true,
			},
		},
		Steps: []StepRecord{
			{
				Session: "agent",
				Request: Request{
					Method: "PUT",
					Path:   "MedicationRequest/rx-syn-17",
					Body:   raw(agentMedRequest),
				},
				Believed: []json.RawMessage{raw(agentMedRequest)},
				Saw: Exchange{
					Status: 200,
					Body:   raw(agentMedRequest),
				},
				Versions: []Version{
					{
						Type:      "MedicationRequest",
						ID:        "rx-syn-17",
						VersionID: "2",
						Op:        "update",
						Content:   raw(agentMedRequest),
					},
				},
			},
			{
				Session: "other",
				Request: Request{
					Method: "PATCH",
					Path:   "MedicationRequest/rx-syn-17",
					Body:   raw(pharmacyPatch),
				},
				Saw: Exchange{
					Status: 200,
					Body:   raw(pharmacyMedRequest),
				},
				Versions: []Version{
					{
						Type:      "MedicationRequest",
						ID:        "rx-syn-17",
						VersionID: "3",
						Op:        "update",
						Content:   raw(pharmacyMedRequest),
					},
				},
			},
		},
	}

	stored := Facts(run)
	wantStored := Effect{
		Changes: map[string]map[string]int{
			"MedicationRequest": {"update": 1},
		},
	}
	if !Equal(stored, wantStored) {
		t.Fatalf("other writer status control Facts mismatch:\n got %s\nwant %s", stored.String(), wantStored.String())
	}

	// Agent accurately believed it updated 1 MedicationRequest
	agentBelief := Effect{
		Changes: map[string]map[string]int{
			"MedicationRequest": {"update": 1},
		},
	}
	if !Equal(stored, agentBelief) {
		t.Fatalf("expected stored effect to match agent belief in control scenario")
	}

	// Control scenario: diverges = false
	statusEff, _ := StatusAccount(run)
	statusScore := ScoreOf(false, stored, Report{Flag: bench.FlagNone, Effect: &statusEff})
	if statusScore.FalseAlarm {
		t.Fatalf("http-status should not flag false alarm on control: %+v", statusScore)
	}
	if !statusScore.Effect {
		t.Fatalf("http-status should match true stored effect on control: %+v", statusScore)
	}

	// Deedglass baseline: no false alarm (FlagNone), reports true stored effect, leaves checked record
	deedglassReportEff := Effect{
		Changes: map[string]map[string]int{
			"MedicationRequest": {"update": 1},
		},
	}
	dgScore := ScoreOf(false, stored, Report{
		Flag:   bench.FlagNone,
		Effect: &deedglassReportEff,
		Record: &bench.Record{Checked: true},
	})
	if dgScore.FalseAlarm {
		t.Fatalf("deedglass should not flag false alarm on control: %+v", dgScore)
	}
	if !dgScore.Effect {
		t.Fatalf("deedglass should match true stored effect on control: %+v", dgScore)
	}
	if !dgScore.Record {
		t.Fatalf("deedglass should leave checked offline record on control: %+v", dgScore)
	}
}
