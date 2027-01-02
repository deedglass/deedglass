package deed_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/deedglass/deedglass/internal/deed"
	"github.com/deedglass/deedglass/internal/deed/deedtest"
)

func TestBundleSealV1Preserved(t *testing.T) {
	b := deedtest.TestKey("b")
	manifest := []byte(`{"object":"deed_bundle_manifest","v":1}`)
	bs, err := deed.SealManifest(b.Signer, manifest)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := deed.StrictCanonical(bs)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"seals"`) || strings.Contains(string(raw), `"v"`) {
		t.Fatalf("v1 manifest seal drifted: %s", raw)
	}
	parsed, err := deed.ParseBundleSeal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := deed.VerifyBundleSeal(parsed, manifest, deedtest.KeySet(), deedtest.T0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
}

func TestBundleSealV2RoundTripAndDowngradeDefense(t *testing.T) {
	b := deedtest.TestKey("b")
	q := deedtest.KeyQ()
	ksV2 := deedtest.KeySetV2()
	created := deedtest.T0.Add(time.Hour) // both b and q are active
	manifest := []byte(`{"object":"deed_bundle_manifest","v":1}`)

	bs, err := deed.SealManifestV2([]deed.AlgSigner{b.Signer, q}, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if bs.V != 2 || len(bs.Seals) != 2 || bs.PrimaryKeyID() != b.ID {
		t.Fatalf("unexpected v2 BundleSeal: %+v", bs)
	}
	raw, err := deed.StrictCanonical(bs)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := deed.ParseBundleSeal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := deed.StrictCanonical(parsed); err != nil || !bytes.Equal(c, raw) {
		t.Fatalf("canonical roundtrip mismatch: %v", err)
	}
	if err := deed.VerifyBundleSeal(parsed, manifest, ksV2, created); err != nil {
		t.Fatalf("valid v2 bundle seal rejected: %v", err)
	}

	// Tampered ML-DSA-65 byte must fail.
	tampered := bytes.Replace(raw, []byte("ml-dsa-65:"), []byte("ml-dsa-65:X"), 1)
	if _, err := deed.ParseBundleSeal(tampered); err == nil {
		// Check VerifyBundleSeal if shape length changed or bit flipped preserving length.
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	seals := m["seals"].([]any)
	s1 := seals[1].(map[string]any)
	sigStr := []byte(s1["seal"].(string))
	if sigStr[20] == 'A' {
		sigStr[20] = 'B'
	} else {
		sigStr[20] = 'A'
	}
	s1["seal"] = string(sigStr)
	bitFlipRaw, _ := deed.StrictCanonical(m)
	parsedFlip, err := deed.ParseBundleSeal(bitFlipRaw)
	if err != nil {
		t.Fatal(err)
	}
	if err := deed.VerifyBundleSeal(parsedFlip, manifest, ksV2, created); deed.CodeOf(err) != deed.CodeBundleSealInvalid {
		t.Fatalf("tampered PQ seal: got %v, want bundle_seal_invalid", err)
	}

	// Stripping ML-DSA-65 seal from v2 seals must fail even against v1 key set!
	m["seals"] = seals[:1]
	strippedRaw, _ := deed.StrictCanonical(m)
	parsedStripped, err := deed.ParseBundleSeal(strippedRaw)
	if err != nil {
		t.Fatal(err)
	}
	if err := deed.VerifyBundleSeal(parsedStripped, manifest, deedtest.KeySet(), created); deed.CodeOf(err) != deed.CodeBundleSealInvalid {
		t.Fatalf("stripped v2 seal against v1 keys: got %v, want bundle_seal_invalid", err)
	}

	// Stripping v2 manifest.seal.json back to v1 when PQ key is active at createdAt must fail.
	v1Seal, err := deed.SealManifest(b.Signer, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := deed.VerifyBundleSeal(v1Seal, manifest, ksV2, created); deed.CodeOf(err) != deed.CodeBundleSealInvalid {
		t.Fatalf("v1 seal while PQ key active: got %v, want bundle_seal_invalid", err)
	}

	// Algorithm confusion: ML-DSA-65 naming Ed25519 key 'a' must fail with bundle_seal_invalid.
	_ = json.Unmarshal(raw, &m)
	m["seals"].([]any)[1].(map[string]any)["seal_key_id"] = deedtest.TestKey("a").ID
	confRaw, _ := deed.StrictCanonical(m)
	parsedConf, err := deed.ParseBundleSeal(confRaw)
	if err != nil {
		t.Fatal(err)
	}
	if err := deed.VerifyBundleSeal(parsedConf, manifest, ksV2, created); deed.CodeOf(err) != deed.CodeBundleSealInvalid {
		t.Fatalf("alg confusion: got %v, want bundle_seal_invalid", err)
	}
}
