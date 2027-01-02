package vault

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/deedglass/deedglass/internal/ids"
)

func TestOrgSecretsRoundTripAndCrossOrgAADSwap(t *testing.T) {
	rawKey := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x42}, 32))
	ring, err := NewRing(rawKey)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	orgA := ids.New[ids.OrgKind]()
	orgB := ids.New[ids.OrgKind]()
	kid := ids.New[ids.SealKeyKind]().String()

	seed := bytes.Repeat([]byte{0xaa}, 32)
	kek, wrappedKey, err := WrapSecret(ctx, ring, seed, AADOrgSealKey(orgA, kid))
	if err != nil {
		t.Fatal(err)
	}
	gotKey, err := UnwrapSecret(ctx, ring, kek, wrappedKey, AADOrgSealKey(orgA, kid))
	if err != nil || !bytes.Equal(gotKey, seed) {
		t.Fatalf("round-trip seal key: err=%v eq=%v", err, bytes.Equal(gotKey, seed))
	}

	// Cross-org ciphertext swap or key ID mismatch must fail AEAD authentication (ErrIntegrity).
	if _, err := UnwrapSecret(ctx, ring, kek, wrappedKey, AADOrgSealKey(orgB, kid)); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("cross-org seal key swap err=%v want ErrIntegrity", err)
	}
	if _, err := UnwrapSecret(ctx, ring, kek, wrappedKey, AADOrgSealKey(orgA, "sk_other")); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("kid swap err=%v want ErrIntegrity", err)
	}

	salt := bytes.Repeat([]byte{0x55}, 32)
	kekSalt, wrappedSalt, err := WrapSecret(ctx, ring, salt, AADOrgPHISalt(orgA))
	if err != nil {
		t.Fatal(err)
	}
	gotSalt, err := UnwrapSecret(ctx, ring, kekSalt, wrappedSalt, AADOrgPHISalt(orgA))
	if err != nil || !bytes.Equal(gotSalt, salt) {
		t.Fatalf("round-trip phi salt: err=%v", err)
	}
	if _, err := UnwrapSecret(ctx, ring, kekSalt, wrappedSalt, AADOrgPHISalt(orgB)); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("cross-org phi salt swap err=%v want ErrIntegrity", err)
	}
	if _, _, err := WrapSecret(ctx, ring, make([]byte, 16), AADOrgPHISalt(orgA)); err == nil {
		t.Fatal("expected error wrapping 16-byte secret")
	}
}
