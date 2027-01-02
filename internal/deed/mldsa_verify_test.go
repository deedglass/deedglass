package deed

import (
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/binary"
	"testing"
)

func TestMLDSA65PreexpandedEquivalence(t *testing.T) {
	t.Parallel()
	for sIdx := range 4 {
		var seed [32]byte
		binary.LittleEndian.PutUint32(seed[:], uint32(sIdx+1))
		seedSum := sha256.Sum256(seed[:])
		sk, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), seedSum[:])
		if err != nil {
			t.Fatal(err)
		}
		pkBytes := sk.PublicKey().Bytes()
		stdPK := sk.PublicKey()

		parsed, err := parseMLDSA65Key(pkBytes)
		if err != nil {
			t.Fatalf("parseMLDSA65Key(%d): %v", sIdx, err)
		}
		fastPK := parsed.(*mldsa65Pub)

		for mIdx := range 8 {
			msg := []byte("deedglass/deed/v2/ml-dsa-65\nsha256:" + string(rune('a'+mIdx)) + string(rune('0'+sIdx)))
			sig, err := sk.SignDeterministic(msg, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !fastPK.verify(msg, sig) {
				t.Fatalf("seed %d msg %d: fast verifier rejected valid stdlib signature", sIdx, mIdx)
			}
			if mldsa.Verify(stdPK, msg, sig, nil) != nil {
				t.Fatal("stdlib rejected its own signature")
			}

			// Mutate across ch (0..47), z (48..3247), and hint/padding (3248..3308).
			for _, pos := range []int{0, 23, 47, 48, 500, 1800, 3247, 3248, 3270, 3302, 3308} {
				bad := append([]byte(nil), sig...)
				bad[pos] ^= 0x01
				want := mldsa.Verify(stdPK, msg, bad, nil) == nil
				got := fastPK.verify(msg, bad)
				if got != want {
					t.Fatalf("seed %d msg %d pos %d: got %v, stdlib %v", sIdx, mIdx, pos, got, want)
				}
			}

			// Wrong context / wrong message / wrong length must always fail.
			wrongCtxSig, _ := sk.SignDeterministic(msg, &mldsa.Options{Context: "ctx"})
			if fastPK.verify(msg, wrongCtxSig) {
				t.Fatal("accepted non-empty context signature")
			}
			if fastPK.verify(append(msg, '!'), sig) {
				t.Fatal("accepted wrong message")
			}
			if fastPK.verify(msg, sig[:len(sig)-1]) || fastPK.verify(msg, append(sig, 0)) {
				t.Fatal("accepted wrong length signature")
			}
		}

		// Malformed hint edge cases must agree with stdlib (false).
		baseSig, _ := sk.SignDeterministic([]byte("hint-test"), nil)
		// 1. Non-zero unused hint padding before omega.
		badTail := append([]byte(nil), baseSig...)
		badTail[len(badTail)-7] = 0xff
		if fastPK.verify([]byte("hint-test"), badTail) {
			t.Fatal("accepted non-zero hint padding")
		}
		// 2. Hint limit > omega (55).
		badLimit := append([]byte(nil), baseSig...)
		badLimit[len(badLimit)-1] = 56
		if fastPK.verify([]byte("hint-test"), badLimit) {
			t.Fatal("accepted hint limit > omega")
		}
		// 3. Decreasing hint limit.
		badOrder := append([]byte(nil), baseSig...)
		badOrder[len(badOrder)-6] = 2
		badOrder[len(badOrder)-5] = 1
		if fastPK.verify([]byte("hint-test"), badOrder) {
			t.Fatal("accepted decreasing hint limits")
		}
	}

	if _, err := parseMLDSA65Key([]byte{1, 2, 3}); err == nil {
		t.Fatal("expected error for short public key")
	}
}
