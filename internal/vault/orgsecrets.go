package vault

import (
	"context"
	"errors"
	"fmt"

	"github.com/deedglass/deedglass/internal/ids"
)

// OrgSecretLen is the required byte length of wrapped per-org cryptographic seeds/salts (32 bytes).
const OrgSecretLen = 32

// AADOrgSealKey builds the strict AEAD associated data binding a wrapped per-org signing key seed
// to its exact (org_id, seal_key_id) tuple. Swapping ciphertext rows across tenants fails AEAD open.
func AADOrgSealKey(org ids.OrgID, kid string) []byte {
	return []byte("deedglass/org-seal-key/v1\x00" + org.String() + "\x00" + kid)
}

// AADOrgPHISalt builds the strict AEAD associated data binding a wrapped per-org PHI digest salt
// to its org_id. Swapping ciphertext rows across tenants fails AEAD open.
func AADOrgPHISalt(org ids.OrgID) []byte {
	return []byte("deedglass/org-phi-salt/v1\x00" + org.String())
}

// WrapSecret encrypts a 32-byte tenant seed/salt using kp under explicit domain-separated AAD.
func WrapSecret(ctx context.Context, kp KEKProvider, plaintext, aad []byte) (kekID string, wrapped []byte, err error) {
	if kp == nil {
		return "", nil, ErrNoVault
	}
	if len(plaintext) != OrgSecretLen {
		return "", nil, fmt.Errorf("vault: org secret must be %d bytes (got %d)", OrgSecretLen, len(plaintext))
	}
	if len(aad) == 0 {
		return "", nil, errors.New("vault: empty AAD for org secret wrap")
	}
	kekID, wrapped, err = kp.Wrap(ctx, plaintext, aad)
	if err != nil {
		return "", nil, err
	}
	if len(wrapped) == 0 || len(wrapped) > MaxWrappedBlobLen {
		return "", nil, fmt.Errorf("vault: wrapped org secret length %d outside 1..%d", len(wrapped), MaxWrappedBlobLen)
	}
	return kekID, wrapped, nil
}

// UnwrapSecret decrypts a wrapped 32-byte tenant seed/salt using kp under matching AAD.
// Authentication tag mismatches return ErrIntegrity; unknown KEK IDs return *UnknownKEKError.
func UnwrapSecret(ctx context.Context, kp KEKProvider, kekID string, wrapped, aad []byte) ([]byte, error) {
	if kp == nil {
		return nil, ErrNoVault
	}
	if len(aad) == 0 || len(wrapped) == 0 || len(wrapped) > MaxWrappedBlobLen {
		return nil, ErrIntegrity
	}
	pt, err := kp.Unwrap(ctx, kekID, wrapped, aad)
	if err != nil {
		return nil, err
	}
	if len(pt) != OrgSecretLen {
		zero(pt)
		return nil, ErrIntegrity
	}
	return pt, nil
}
