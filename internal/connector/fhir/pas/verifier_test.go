package pas

import (
	"strings"
	"testing"
)

func validTestPASBundle(amountUSD float64) map[string]any {
	return map[string]any{
		"resourceType": "Bundle",
		"type":         "collection",
		"meta": map[string]any{
			"profile": []any{ProfilePASRequestBundle},
		},
		"entry": []any{
			map[string]any{
				"resource": map[string]any{
					"resourceType": "Claim",
					"id":           "pas-claim-001",
					"use":          "preauthorization",
					"status":       "active",
					"patient": map[string]any{
						"reference": "Patient/pat-us-101",
					},
					"provider": map[string]any{
						"reference": "PractitionerRole/pr-001",
					},
					"total": map[string]any{
						"currency": "USD",
						"value":    amountUSD,
					},
					"item": []any{
						map[string]any{
							"sequence": 1,
							"productOrService": map[string]any{
								"coding": []any{
									map[string]any{
										"system": "http://www.ama-assn.org/go/cpt",
										"code":   "72148",
									},
								},
							},
							"net": map[string]any{
								"currency": "USD",
								"value":    amountUSD,
							},
						},
					},
				},
			},
			map[string]any{
				"resource": map[string]any{
					"resourceType": "Patient",
					"id":           "pat-us-101",
				},
			},
			map[string]any{
				"resource": map[string]any{
					"resourceType": "Coverage",
					"id":           "cov-001",
				},
			},
			map[string]any{
				"resource": map[string]any{
					"resourceType": "Organization",
					"id":           "payer-001",
				},
			},
			map[string]any{
				"resource": map[string]any{
					"resourceType": "PractitionerRole",
					"id":           "pr-001",
					"identifier": []any{
						map[string]any{
							"system": NPISystem,
							"value":  "1234567890",
						},
					},
				},
			},
			map[string]any{
				"resource": map[string]any{
					"resourceType": "Condition",
					"id":           "cond-001",
				},
			},
		},
	}
}

func TestVerifyPASBundle_ValidRoutine(t *testing.T) {
	b := validTestPASBundle(1200.0)
	res, err := VerifyPASBundle(b)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Valid {
		t.Fatalf("expected valid bundle, got errors: %v", res.Errors)
	}
	if res.RequiresDualApproval {
		t.Errorf("expected routine $1,200 request to NOT require dual approval")
	}
	if res.ClaimAmountUSD != 1200.0 {
		t.Errorf("expected claim amount 1200, got %f", res.ClaimAmountUSD)
	}
	if res.MissingGrounding {
		t.Errorf("expected grounding to be present")
	}
}

func TestVerifyPASBundle_HighValueDualApproval(t *testing.T) {
	b := validTestPASBundle(7500.0)
	res, err := VerifyPASBundle(b)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Valid {
		t.Fatalf("expected valid bundle, got errors: %v", res.Errors)
	}
	if !res.RequiresDualApproval {
		t.Errorf("expected $7,500 USD request to require dual approval under rule pas-preauth-two-people")
	}
}

func TestVerifyPASBundle_MissingPatient(t *testing.T) {
	b := validTestPASBundle(1200.0)
	// Remove Patient entry
	entries := b["entry"].([]any)
	b["entry"] = append(entries[:1], entries[2:]...)

	res, err := VerifyPASBundle(b)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Valid {
		t.Fatalf("expected invalid bundle due to missing Patient")
	}
	var hasPatientErr bool
	for _, e := range res.Errors {
		if strings.Contains(e, "Patient") {
			hasPatientErr = true
			break
		}
	}
	if !hasPatientErr {
		t.Errorf("expected missing Patient error, got: %v", res.Errors)
	}
}

func TestVerifyPASBundle_InvalidCurrency(t *testing.T) {
	b := validTestPASBundle(1200.0)
	entries := b["entry"].([]any)
	claim := entries[0].(map[string]any)["resource"].(map[string]any)
	total := claim["total"].(map[string]any)
	total["currency"] = "INR"

	res, err := VerifyPASBundle(b)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Valid {
		t.Fatalf("expected invalid bundle due to non-USD currency")
	}
}

func TestVerifyPASBundle_InvalidNPI(t *testing.T) {
	b := validTestPASBundle(1200.0)
	entries := b["entry"].([]any)
	pr := entries[4].(map[string]any)["resource"].(map[string]any)
	idents := pr["identifier"].([]any)
	ident := idents[0].(map[string]any)
	ident["value"] = "12345" // only 5 digits

	res, err := VerifyPASBundle(b)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Valid {
		t.Fatalf("expected invalid bundle due to invalid NPI length")
	}
}

func TestVerifyPASBundle_TotalMismatch(t *testing.T) {
	b := validTestPASBundle(1200.0)
	entries := b["entry"].([]any)
	claim := entries[0].(map[string]any)["resource"].(map[string]any)
	total := claim["total"].(map[string]any)
	total["value"] = 1500.0 // mismatch: items sum to 1200

	res, err := VerifyPASBundle(b)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Valid {
		t.Fatalf("expected invalid bundle due to total mismatch")
	}
}

func TestVerifyPASBundle_MissingClinicalGrounding(t *testing.T) {
	b := validTestPASBundle(1200.0)
	// Remove Condition entry (index 5)
	entries := b["entry"].([]any)
	b["entry"] = entries[:5]

	res, err := VerifyPASBundle(b)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.MissingGrounding {
		t.Errorf("expected MissingGrounding = true when Condition/Procedure absent")
	}
}

func TestAssertJurisdiction(t *testing.T) {
	b := validTestPASBundle(1200.0)
	// US route accepts US Da Vinci bundle
	if err := AssertJurisdiction(b, JurisdictionUS); err != nil {
		t.Errorf("expected US jurisdiction to accept bundle, got: %v", err)
	}

	// Indian route rejects US Da Vinci bundle (Hazard CH-17)
	if err := AssertJurisdiction(b, JurisdictionIndia); err == nil {
		t.Errorf("expected Indian route to reject US Da Vinci bundle")
	}

	// Test Indian NRCeS profile dispatched to US Da Vinci route
	indiaBundle := map[string]any{
		"resourceType": "Bundle",
		"meta": map[string]any{
			"profile": []any{"https://nrces.in/ndhm/fhir/r4/StructureDefinition/ClaimBundle"},
		},
	}
	if err := AssertJurisdiction(indiaBundle, JurisdictionUS); err == nil {
		t.Errorf("expected US route to reject Indian NRCeS profile")
	}
}

func TestVerifyCRDAndDTRAndParsers(t *testing.T) {
	if _, err := VerifyCRDBundle(nil); err == nil {
		t.Fatal("expected error for nil CRD bundle")
	}
	if res, err := VerifyCRDBundle(map[string]any{"resourceType": "Patient"}); err != nil || res.Valid {
		t.Fatalf("non-Bundle CRD: %+v, %v", res, err)
	}
	if res, err := VerifyCRDBundle(map[string]any{"resourceType": "Bundle", "type": "collection"}); err != nil || res.Valid {
		t.Fatalf("empty CRD bundle: %+v, %v", res, err)
	}
	crdValid := map[string]any{
		"resourceType": "Bundle",
		"type":         "collection",
		"entry": []any{
			map[string]any{"resource": map[string]any{
				"resourceType": "CoverageEligibilityRequest",
				"purpose":      []any{"validation"},
				"patient":      map[string]any{"reference": "Patient/p1"},
				"insurance":    []any{map[string]any{"coverage": map[string]any{"reference": "Coverage/c1"}}},
			}},
			map[string]any{"resource": map[string]any{
				"resourceType": "Practitioner",
				"identifier":   []any{map[string]any{"system": NPISystem, "value": "1234567890"}},
			}},
		},
	}
	if res, err := VerifyCRDBundle(crdValid); err != nil || !res.Valid {
		t.Fatalf("valid CRD failed: %+v, %v", res, err)
	}
	crdBadNPI := map[string]any{
		"resourceType": "Bundle",
		"type":         "collection",
		"entry": []any{
			map[string]any{"resource": map[string]any{"resourceType": "PractitionerRole", "identifier": []any{map[string]any{"system": "http://hl7.org/fhir/sid/us-npi", "value": "bad"}}}},
		},
	}
	if res, err := VerifyCRDBundle(crdBadNPI); err != nil || res.Valid || res.HasPatient || res.HasCoverage {
		t.Fatalf("invalid CRD should fail: %+v, %v", res, err)
	}

	if _, err := VerifyDTRBundle(nil); err == nil {
		t.Fatal("expected nil DTR bundle error")
	}
	if _, err := VerifyDTRQuestionnaireResponse(nil); err == nil {
		t.Fatal("expected nil DTR QR error")
	}
	if res, err := VerifyDTRBundle(map[string]any{"resourceType": "Patient"}); err != nil || res.Valid {
		t.Fatalf("non-Bundle DTR: %+v, %v", res, err)
	}
	if res, err := VerifyDTRBundle(map[string]any{"resourceType": "Bundle", "entry": []any{}}); err != nil || res.Valid {
		t.Fatalf("empty DTR bundle: %+v, %v", res, err)
	}
	dtrQR := map[string]any{
		"resourceType":  "QuestionnaireResponse",
		"status":        "completed",
		"questionnaire": "http://example.org/q/1",
		"subject":       map[string]any{"reference": "Patient/1"},
		"item": []any{
			map[string]any{
				"answer": []any{map[string]any{"valueString": "yes"}},
				"item":   []any{map[string]any{"answer": []any{map[string]any{"valueBoolean": true}}}},
			},
		},
	}
	if res, err := VerifyDTRBundle(dtrQR); err != nil || !res.Valid || !res.RequiresClinicianReview || res.AnswerCount != 2 {
		t.Fatalf("valid direct QR failed: %+v, %v", res, err)
	}
	for _, st := range []string{"in-progress", "entered-in-error", "bad-status"} {
		qr := map[string]any{"resourceType": "QuestionnaireResponse", "status": st}
		res, err := VerifyDTRBundle(map[string]any{"resourceType": "Bundle", "entry": []any{map[string]any{"resource": qr}}})
		if err != nil || res.Valid {
			t.Fatalf("DTR %s missing required fields accepted: %+v, %v", st, res, err)
		}
	}
	if res, err := VerifyDTRQuestionnaireResponse(map[string]any{
		"resourceType": "QuestionnaireResponse", "status": "completed", "questionnaire": "urn:q", "subject": map[string]any{"reference": "Patient/1"},
	}); err != nil || !res.Valid || len(res.Warnings) != 1 {
		t.Fatalf("empty completed QR warnings = %+v, %v", res, err)
	}
	if v, ok := parseAmountFloat("$12.50"); !ok || v != 12.5 {
		t.Fatalf("parseAmountFloat($12.50) = %v, %v", v, ok)
	}
	if v, ok := parseAmountFloat(int64(9)); !ok || v != 9 {
		t.Fatalf("parseAmountFloat(int64) = %v, %v", v, ok)
	}
	if v, ok := parseSequence("42"); !ok || v != 42 {
		t.Fatalf("parseSequence(42) = %v, %v", v, ok)
	}
	if _, ok := parseSequence("nope"); ok {
		t.Fatal("parseSequence(nope) accepted")
	}
}
