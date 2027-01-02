package phi

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestSaltedPHIDigestsRefuseShortSaltsAndIsolateTenants(t *testing.T) {
	saltA := bytes.Repeat([]byte{0x1a}, 32)
	saltB := bytes.Repeat([]byte{0x2b}, 32)

	for _, bad := range [][]byte{nil, {}, make([]byte, 15)} {
		if _, err := DigestWithSalt(bad, []byte(`"Penicillin"`)); !errors.Is(err, ErrSaltTooShort) {
			t.Fatalf("DigestWithSalt(len=%d) err=%v want ErrSaltTooShort", len(bad), err)
		}
		if _, err := MinimizeWithSalt(bad, json.RawMessage(`{"patient":"Jane"}`), nil); !errors.Is(err, ErrSaltTooShort) {
			t.Fatalf("MinimizeWithSalt(len=%d) err=%v want ErrSaltTooShort", len(bad), err)
		}
		if _, err := MinimizeArgsWithSalt(bad, json.RawMessage(`{"patient":"Jane"}`), nil); !errors.Is(err, ErrSaltTooShort) {
			t.Fatalf("MinimizeArgsWithSalt(len=%d) err=%v want ErrSaltTooShort", len(bad), err)
		}
		if _, err := TextWithSalt(bad, "Penicillin"); !errors.Is(err, ErrSaltTooShort) {
			t.Fatalf("TextWithSalt(len=%d) err=%v want ErrSaltTooShort", len(bad), err)
		}
	}

	for _, code := range []string{`"Penicillin"`, `"E11.9"`, `"A+"`, `72.5`} {
		dA, err := DigestWithSalt(saltA, []byte(code))
		if err != nil {
			t.Fatal(err)
		}
		dA2, err := DigestWithSalt(saltA, []byte(code))
		if err != nil {
			t.Fatal(err)
		}
		dB, err := DigestWithSalt(saltB, []byte(code))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(dA, SaltedDigestPrefix) || len(dA) != len(SaltedDigestPrefix)+64 {
			t.Fatalf("bad digest format %q", dA)
		}
		if dA != dA2 {
			t.Fatalf("salted digest not deterministic for %s: %q vs %q", code, dA, dA2)
		}
		if dA == dB {
			t.Fatalf("same clinical code %s collided across disjoint org salts: %q", code, dA)
		}
		if dA == Digest([]byte(code)) {
			t.Fatalf("salted digest equals unsalted digest for %s", code)
		}
	}

	// Canonical JSON ordering preserves same digest under same salt while remaining distinct across salts.
	j1, err := DigestWithSalt(saltA, []byte(`{"b":2,"a":1}`))
	if err != nil {
		t.Fatal(err)
	}
	j2, err := DigestWithSalt(saltA, []byte(`{"a":1,"b":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if j1 != j2 {
		t.Fatalf("canonical JSON mismatch: %q vs %q", j1, j2)
	}

	args := json.RawMessage(`{"id":"med-101","medication":"Penicillin","icd10":"E11.9"}`)
	outA, err := MinimizeArgsWithSalt(saltA, args, []string{"id"})
	if err != nil {
		t.Fatal(err)
	}
	outB, err := MinimizeArgsWithSalt(saltB, args, []string{"id"})
	if err != nil {
		t.Fatal(err)
	}
	var mA, mB map[string]string
	_ = json.Unmarshal(outA, &mA)
	_ = json.Unmarshal(outB, &mB)
	if mA["id"] != "med-101" || mB["id"] != "med-101" {
		t.Fatalf("kept id lost: %s %s", outA, outB)
	}
	for _, k := range []string{"medication", "icd10"} {
		if !strings.HasPrefix(mA[k], SaltedDigestPrefix) || !strings.HasPrefix(mB[k], SaltedDigestPrefix) || mA[k] == mB[k] {
			t.Fatalf("key %s leaked or collided across orgs: %q vs %q", k, mA[k], mB[k])
		}
	}
}
