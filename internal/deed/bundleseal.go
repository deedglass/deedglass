package deed

import (
	"crypto/ed25519"
	"fmt"
	"slices"
	"strings"
	"time"
)

// BundleSeal is manifest.seal.json in an export bundle (docs/BUNDLE_FORMAT.md): the exporter's
// seal over the exact bytes of manifest.json. It makes tail truncation detectable, because the
// sealed manifest names the chain head and the count.
//
// Version 1 (V == 0, omitted in JSON) carries a single Ed25519 seal (Seal + SealKeyID). Version 2
// (V == 2) carries dual post-quantum seals (Seals: Ed25519 + ML-DSA-65).
type BundleSeal struct {
	Object       string      `json:"object"`                // "deed_bundle_seal"
	V            int64       `json:"v,omitempty"`           // 0 (omitted in v1) or 2
	ManifestHash string      `json:"manifest_hash"`         // sha256:<hex of SHA-256(manifest.json bytes)>
	Seal         string      `json:"seal,omitempty"`        // v1: ed25519:<base64url>
	SealKeyID    string      `json:"seal_key_id,omitempty"` // v1: sk_...
	Seals        []SealValue `json:"seals,omitempty"`       // v2: one seal per algorithm
}

// PrimaryKeyID returns the primary seal key id (SealKeyID for v1, first seal's key id for v2).
func (bs *BundleSeal) PrimaryKeyID() string {
	if bs == nil {
		return ""
	}
	if bs.V == VersionV2 && len(bs.Seals) > 0 {
		return bs.Seals[0].SealKeyID
	}
	return bs.SealKeyID
}

// KeyIDs returns every seal key id recorded on bs.
func (bs *BundleSeal) KeyIDs() []string {
	if bs == nil {
		return nil
	}
	if bs.V == VersionV2 {
		out := make([]string, len(bs.Seals))
		for i, s := range bs.Seals {
			out[i] = s.SealKeyID
		}
		return out
	}
	if bs.SealKeyID == "" {
		return nil
	}
	return []string{bs.SealKeyID}
}

// BundleSealInput is the byte string a v1 manifest seal signs: "deedglass/bundle/v1\n" + manifest_hash.
func BundleSealInput(manifestHash string) []byte { return []byte(TagBundle + manifestHash) }

// BundleSealInputV2 is the domain-separated byte string a v2 manifest seal signs for alg.
func BundleSealInputV2(alg, manifestHash string) []byte {
	switch alg {
	case AlgEd25519:
		return []byte(TagBundleV2Ed25519 + manifestHash)
	case AlgMLDSA65:
		return []byte(TagBundleV2MLDSA65 + manifestHash)
	default:
		return []byte("deedglass/bundle/v2/" + strings.ToLower(alg) + "\n" + manifestHash)
	}
}

// SealManifest seals manifest.json's bytes with s as a v1 Ed25519 bundle seal.
func SealManifest(s Signer, manifest []byte) (*BundleSeal, error) {
	h := Digest(manifest)
	sig, err := s.Sign(BundleSealInput(h))
	if err != nil {
		return nil, fmt.Errorf("deed: sign the bundle manifest: %w", err)
	}
	if len(sig) != ed25519.SignatureSize {
		return nil, fmt.Errorf("deed: the signer returned a signature that is not 64 bytes")
	}
	return &BundleSeal{Object: "deed_bundle_seal", ManifestHash: h, Seal: SealPrefix + b64.EncodeToString(sig), SealKeyID: s.KeyID()}, nil
}

// SealManifestV2 dual-seals manifest.json's bytes with each AlgSigner in signers.
func SealManifestV2(signers []AlgSigner, manifest []byte) (*BundleSeal, error) {
	if len(signers) == 0 || len(signers) > MaxSeals {
		return nil, fmt.Errorf("deed: dual bundle manifest requires 1..%d signers", MaxSeals)
	}
	h := Digest(manifest)
	seals := make([]SealValue, 0, len(signers))
	seenAlg := map[string]bool{}
	seenID := map[string]bool{}
	for i, s := range signers {
		if s == nil {
			return nil, fmt.Errorf("deed: bundle signer[%d] is nil", i)
		}
		alg, kid := s.Alg(), s.KeyID()
		a, ok := algs[alg]
		if !ok {
			return nil, fmt.Errorf("deed: unsupported bundle signer algorithm %q", alg)
		}
		if !isID(pSealKey, kid) {
			return nil, fmt.Errorf("deed: seal key id %q is not an sk_ id", kid)
		}
		if seenAlg[alg] || seenID[kid] {
			return nil, fmt.Errorf("deed: duplicate signer algorithm or key id in dual bundle seal")
		}
		seenAlg[alg], seenID[kid] = true, true
		sig, err := s.Sign(BundleSealInputV2(alg, h))
		if err != nil {
			return nil, fmt.Errorf("deed: sign the bundle manifest (%s): %w", alg, err)
		}
		if len(sig) != a.sigSize {
			return nil, fmt.Errorf("deed: %s signer returned %d bytes, want %d", alg, len(sig), a.sigSize)
		}
		seals = append(seals, SealValue{Alg: alg, Seal: a.prefix + b64.EncodeToString(sig), SealKeyID: kid})
	}
	return &BundleSeal{Object: "deed_bundle_seal", V: VersionV2, ManifestHash: h, Seals: seals}, nil
}

// ParseBundleSeal reads manifest.seal.json strictly (closed v1 or v2 schema).
func ParseBundleSeal(raw []byte) (*BundleSeal, error) {
	tree, err := parseStrictTree(raw)
	if err != nil {
		return nil, err
	}
	o, verr := asObj(tree, "")
	if verr != nil {
		return nil, verr
	}
	if _, hasV := o.m["v"]; hasV {
		return parseBundleSealV2(o)
	}
	if verr := o.closed([]string{"object", "manifest_hash", "seal", "seal_key_id"}); verr != nil {
		return nil, verr
	}
	d := &decoder{}
	bs := &BundleSeal{Object: d.s(o, "object"), ManifestHash: d.s(o, "manifest_hash"), Seal: d.s(o, "seal"), SealKeyID: d.s(o, "seal_key_id")}
	if d.err != nil {
		return nil, d.err
	}
	switch {
	case bs.Object != "deed_bundle_seal":
		return nil, errSchemaField("object", `must be "deed_bundle_seal"`)
	case !reDigest.MatchString(bs.ManifestHash):
		return nil, errSchemaField("manifest_hash", "must be sha256:<64 hex>")
	case !reSeal.MatchString(bs.Seal):
		return nil, errSchemaField("seal", "must be ed25519:<86 base64url characters>")
	case !isID(pSealKey, bs.SealKeyID):
		return nil, errSchemaField("seal_key_id", "must be an sk_ id")
	}
	return bs, nil
}

func parseBundleSealV2(o obj) (*BundleSeal, error) {
	if verr := o.closed([]string{"object", "v", "manifest_hash", "seals"}); verr != nil {
		return nil, verr
	}
	d := &decoder{}
	objName := d.s(o, "object")
	ver := d.i(o, "v")
	mh := d.s(o, "manifest_hash")
	if d.err != nil {
		return nil, d.err
	}
	switch {
	case objName != "deed_bundle_seal":
		return nil, errSchemaField("object", `must be "deed_bundle_seal"`)
	case ver != VersionV2:
		return nil, errSchemaField("v", "must be 2")
	case !reDigest.MatchString(mh):
		return nil, errSchemaField("manifest_hash", "must be sha256:<64 hex>")
	}
	seals, verr := sealValues(o.m["seals"])
	if verr != nil {
		return nil, verr
	}
	seenAlg := map[string]bool{}
	seenID := map[string]bool{}
	for i, s := range seals {
		if seenAlg[s.Alg] {
			return nil, errSchemaField(fmt.Sprintf("seals[%d].alg", i), "duplicate algorithm")
		}
		if seenID[s.SealKeyID] {
			return nil, errSchemaField(fmt.Sprintf("seals[%d].seal_key_id", i), "duplicate seal_key_id")
		}
		seenAlg[s.Alg], seenID[s.SealKeyID] = true, true
	}
	return &BundleSeal{Object: objName, V: ver, ManifestHash: mh, Seals: seals}, nil
}

// VerifyBundleSeal checks bs over the exact manifest bytes: hash, key validity in ks at createdAt,
// cryptographic signatures, and post-quantum anti-downgrade requirements.
func VerifyBundleSeal(bs *BundleSeal, manifest []byte, ks *KeySet, createdAt time.Time) error {
	fail := func(keyID, detail string) error {
		return &VerifyError{Code: CodeBundleSealInvalid, Key: keyID, Detail: detail}
	}
	if Digest(manifest) != bs.ManifestHash { //deedglass:allow-compare a bundle's public manifest hash
		return fail(bs.PrimaryKeyID(), "manifest_hash does not match manifest.json")
	}
	active := ks.activeAlgs(createdAt)
	if bs.V == VersionV2 {
		return verifyBundleSealV2(bs, ks, createdAt, active, fail)
	}
	if !acceptedAlone(AlgEd25519, createdAt) {
		return fail(bs.SealKeyID, "Ed25519 alone is not accepted at "+FormatTime(createdAt))
	}
	if slices.Contains(active, AlgMLDSA65) {
		return fail(bs.SealKeyID, "manifest seal is missing ML-DSA-65 while an ML-DSA-65 key is active")
	}
	_, pub, ok := ks.Lookup(bs.SealKeyID)
	if !ok {
		return fail(bs.SealKeyID, "seal key "+bs.SealKeyID+" is not in the key set")
	}
	if ks.validAt(bs.SealKeyID, createdAt) != "" {
		return fail(bs.SealKeyID, "seal key "+bs.SealKeyID+" was not active when the bundle was created")
	}
	sig, err := b64.DecodeString(bs.Seal[len(SealPrefix):])
	if err != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(pub, BundleSealInput(bs.ManifestHash), sig) {
		return fail(bs.SealKeyID, "the seal does not verify")
	}
	return nil
}

func verifyBundleSealV2(bs *BundleSeal, ks *KeySet, createdAt time.Time, active []string, fail func(string, string) error) error {
	if len(bs.Seals) == 0 {
		return fail("", "v2 manifest seal has no seals")
	}
	seenAlg := map[string]bool{}
	for _, s := range bs.Seals {
		a, ok := algs[s.Alg]
		if !ok {
			return fail(s.SealKeyID, "unsupported manifest seal algorithm "+s.Alg)
		}
		e, ok := ks.entry(s.SealKeyID)
		if !ok {
			return fail(s.SealKeyID, "seal key "+s.SealKeyID+" is not in the key set")
		}
		if e.key.Alg != s.Alg {
			return fail(s.SealKeyID, "manifest seal algorithm "+s.Alg+" does not match key algorithm "+e.key.Alg)
		}
		if ks.validAt(s.SealKeyID, createdAt) != "" {
			return fail(s.SealKeyID, "seal key "+s.SealKeyID+" was not active when the bundle was created")
		}
		if !openAlgSealRaw(a, e.pub, BundleSealInputV2(s.Alg, bs.ManifestHash), s.Seal) {
			return fail(s.SealKeyID, "the seal does not verify")
		}
		seenAlg[s.Alg] = true
	}
	if !seenAlg[AlgMLDSA65] {
		return fail(bs.PrimaryKeyID(), "v2 manifest seal is missing ML-DSA-65")
	}
	for _, req := range active {
		if !seenAlg[req] {
			return fail(bs.PrimaryKeyID(), "manifest seal is missing "+req+" while "+req+" key is active")
		}
	}
	return nil
}

// openAlgSealRaw verifies a seal over an arbitrary pre-tagged payload without stack truncation.
func openAlgSealRaw(a *algSpec, pub any, msg []byte, seal string) bool {
	if !a.sealShapeOK(seal) {
		return false
	}
	sig, err := b64.DecodeString(seal[len(a.prefix):])
	if err != nil || len(sig) != a.sigSize {
		return false
	}
	return a.verify(pub, msg, sig)
}
