package hl7v2

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/deedglass/deedglass/internal/phi"
)

func testSalt() []byte {
	return bytes.Repeat([]byte{0x42}, phi.MinSaltBytes)
}

func TestParseER7AndMSHIndexing(t *testing.T) {
	msg := strings.Join([]string{
		`MSH|^~\&|MIRTH_OUT|FAC_MHG|EPICSYS|FAC_MAIN|20270102120000||ADT^A01^ADT_A01|MSG00042|P|2.5`,
		`PID|||999001234||Prabhakaran^Arjun||19990101|M|||123 Manipal Way||+919999999999`,
		`PV1||I|WARD-ICU-3^01^B2||||DOC001^Smith^Alice||||||||||DOC002^Jones`,
		`ORC|NW|ORD-551|FIL-909`,
		`OBX|1|NM|GLU||412-mg-dl||||||F`,
		`NTE|1||Sensitive bedside clinician progress text`,
	}, "\r")

	salt := testSalt()
	res, err := ScrubAndExtract([]byte(msg), salt)
	if err != nil {
		t.Fatalf("ScrubAndExtract failed: %v", err)
	}

	// Verify exact MSH off-by-one indexing into administrative CEL facts.
	if !res.Facts.Enriched {
		t.Fatal("expected Enriched=true")
	}
	if res.Facts.MSH.SendingApp != "MIRTH_OUT" || res.Facts.MSH.SendingFac != "FAC_MHG" ||
		res.Facts.MSH.ReceivingApp != "EPICSYS" || res.Facts.MSH.ReceivingFac != "FAC_MAIN" ||
		res.Facts.MSH.Type != "ADT" || res.Facts.MSH.Trigger != "A01" || res.Facts.MSH.ControlID != "MSG00042" {
		t.Fatalf("MSH indexing wrong: %+v", res.Facts.MSH)
	}
	if res.Facts.PV1.PatientClass != "I" || res.Facts.PV1.Ward != "WARD-ICU-3" {
		t.Fatalf("PV1 facts wrong: %+v", res.Facts.PV1)
	}
	if res.Facts.ORC.Control != "NW" || res.Facts.ORC.PlacerOrder != "ORD-551" || res.Facts.ORC.FillerOrder != "FIL-909" {
		t.Fatalf("ORC facts wrong: %+v", res.Facts.ORC)
	}

	// Canary sweep: zero plaintext PHI or clinical values may survive anywhere.
	rawJSON, _ := json.Marshal(res)
	combined := string(rawJSON) + "\n" + res.ScrubbedER7
	canaries := []string{
		"999001234", "Prabhakaran", "Arjun", "19990101", "Manipal", "+919999999999",
		"Smith", "Alice", "Jones", "412-mg-dl", "Sensitive bedside clinician progress text",
	}
	for _, c := range canaries {
		if strings.Contains(combined, c) {
			t.Fatalf("PHI canary %q leaked into ScrubbedResult:\n%s", c, combined)
		}
	}
	if d, ok := res.RedactedDigests["PID-5"]; !ok || !strings.HasPrefix(d, phi.SaltedDigestPrefix) {
		t.Fatalf("expected salted hmac-sha256 digest for PID-5, got %q", d)
	}
}

func TestAlternateDelimiterAndRejections(t *testing.T) {
	alt := "MSH;^~\\&;CLOVER;MGH;HAPI;MAIN;20270102;;ORM^O01;CTRL9;P;2.5\n" +
		"PID;;;888777666;;Doe^Jane;;19850505\n" +
		"PV1;;O;CLINIC-A\n" +
		"ORC;CA;ORD-1;FIL-1\n" +
		"AL1;1;DA;PENICILLIN-CANARY;;SEVERE-RASH-CANARY"

	res, err := ScrubAndExtract([]byte(alt), testSalt())
	if err != nil {
		t.Fatalf("alternate delimiter parse failed: %v", err)
	}
	if res.Facts.MSH.Type != "ORM" || res.Facts.MSH.Trigger != "O01" || res.Facts.ORC.Control != "CA" || res.Facts.PV1.Ward != "CLINIC-A" {
		t.Fatalf("unexpected alternate delimiter facts: %+v", res.Facts)
	}
	rawJSON, _ := json.Marshal(res)
	for _, c := range []string{"888777666", "Doe", "Jane", "19850505", "PENICILLIN-CANARY", "SEVERE-RASH-CANARY"} {
		if strings.Contains(string(rawJSON)+res.ScrubbedER7, c) {
			t.Fatalf("canary %q leaked under alternate delimiter", c)
		}
	}

	// Duplicate delimiter characters must fail closed without echoing secret payload.
	badDelims := []string{
		"MSH|^~\\||APP|FAC||2027||ADT^A01|1|P|2.5\rPID|||SECRET-NAME-LEAK",
		"MSH;^~\\;;APP;FAC;;2027||ADT^A01|1|P|2.5\rPID;;;SECRET-NAME-LEAK",
		"NO_MSH|||SECRET-NAME-LEAK",
		"MSH|^~\\&|\x00BAD|FAC||2027||ADT^A01|1|P|2.5\rPID|||SECRET-NAME-LEAK",
	}
	for _, raw := range badDelims {
		_, err := ParseER7([]byte(raw))
		if err == nil {
			t.Fatalf("expected error on invalid HL7v2 input %q", raw)
		}
		if strings.Contains(err.Error(), "SECRET-NAME-LEAK") {
			t.Fatalf("parse error leaked payload: %v", err)
		}
	}

	// Size limit > 1 MiB must fail closed.
	oversized := "MSH|^~\\&|APP|FAC|RECV|RFAC|2027||ADT^A01|1|P|2.5\rNTE|1||" + strings.Repeat("X", MaxMsgBytes+64)
	if _, err := ParseER7([]byte(oversized)); err == nil {
		t.Fatal("expected oversized rejection")
	}

	// Missing or short org salt fails closed with ErrSaltTooShort.
	if _, err := ScrubAndExtract([]byte(alt), []byte("short")); !errors.Is(err, phi.ErrSaltTooShort) {
		t.Fatalf("expected ErrSaltTooShort, got %v", err)
	}
}
