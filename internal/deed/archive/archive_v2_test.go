package archive_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/deedglass/deedglass/internal/deed"
	"github.com/deedglass/deedglass/internal/deed/archive"
	"github.com/deedglass/deedglass/internal/deed/deedtest"
)

func TestBundleV2DualSealedRoundTrip(t *testing.T) {
	b := deedtest.TestKey("b")
	q := deedtest.KeyQ()
	c := deedtest.NewChainV2(10, deedtest.V2ChainOpts{
		ChainOpts: deedtest.ChainOpts{Start: deedtest.QActivated},
		SignersFor: func(int64) []deed.AlgSigner {
			return []deed.AlgSigner{b.Signer, q}
		},
	})
	ksV2 := deedtest.KeySetV2()
	ksBytes, err := deed.StrictCanonical(ksV2)
	if err != nil {
		t.Fatal(err)
	}
	var size int64
	for _, l := range c.Lines {
		size += int64(len(l)) + 1
	}
	h := archive.Header{
		Org: c.Org, Issuer: deedtest.Issuer, CreatedAt: deedtest.QActivated.Add(time.Minute),
		Generator: archive.Generator{Name: "deedglass", Version: "0.17.0-dev", Commit: "test"},
		FirstSeq:  1, LastSeq: 10, From: c.Deeds[0].Body.IssuedAt, To: c.Deeds[9].Body.IssuedAt,
	}
	var out bytes.Buffer
	w, err := archive.NewWriter(&out, h, ksBytes, size, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range c.Lines {
		if err := w.WriteDeed(l); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.CloseDual(b.Signer, q); err != nil {
		t.Fatalf("CloseDual: %v", err)
	}

	r, err := archive.Open(bytes.NewReader(out.Bytes()), archive.Limits{})
	if err != nil {
		t.Fatalf("Open dual-sealed bundle: %v", err)
	}
	v := deed.NewVerifier(deed.StreamOptions{Keys: ksV2, KeysPinned: true})
	if err := v.Stream(context.Background(), r.Deeds(), "deeds.jsonl"); err != nil {
		t.Fatal(err)
	}
	m, seal, err := r.Finish()
	if err != nil {
		t.Fatalf("Finish dual-sealed bundle: %v", err)
	}
	rep := v.Report()
	if rep.Result != deed.ResultValid || rep.Intact != 10 {
		t.Fatalf("stream verification failed: %+v", rep.Failures)
	}
	obs := archive.Observed{
		Count: rep.Intact, FirstSeq: *rep.FirstSeq, LastSeq: *rep.LastSeq,
		From: *rep.From, To: *rep.To, Kinds: rep.Kinds,
		FirstPrevHash: m.Chain.Anchor.BodyHash, Head: m.Chain.Head,
	}
	if err := m.Check(obs); err != nil {
		t.Fatalf("manifest check: %v", err)
	}
	if seal == nil || seal.V != 2 || len(seal.Seals) != 2 {
		t.Fatalf("expected v2 dual seal, got %+v", seal)
	}
	created, _ := deed.ParseTime(m.CreatedAt)
	if err := deed.VerifyBundleSeal(seal, r.ManifestBytes(), ksV2, created); err != nil {
		t.Fatalf("VerifyBundleSeal v2: %v", err)
	}

	// Tampered PQ seal byte inside bundle must be caught cleanly.
	tampered := rewrite(t, out.Bytes(), func(name string, d []byte) []byte {
		if name != archive.NameManifestSeal {
			return d
		}
		i := bytes.Index(d, []byte("ml-dsa-65:")) + len("ml-dsa-65:") + 10
		cp := bytes.Clone(d)
		if cp[i] == 'A' {
			cp[i] = 'B'
		} else {
			cp[i] = 'A'
		}
		return cp
	})
	rt, err := archive.Open(bytes.NewReader(tampered), archive.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	_, badSeal, err := rt.Finish()
	if err != nil {
		t.Fatal(err)
	}
	if err := deed.VerifyBundleSeal(badSeal, rt.ManifestBytes(), ksV2, created); deed.CodeOf(err) != deed.CodeBundleSealInvalid {
		t.Fatalf("tampered bundle seal: got %v, want bundle_seal_invalid", err)
	}
}
