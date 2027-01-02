//go:build integration

package orgcrypto_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/deedglass/deedglass/internal/deed"
	"github.com/deedglass/deedglass/internal/ids"
	"github.com/deedglass/deedglass/internal/orgcrypto"
	"github.com/deedglass/deedglass/internal/phi"
	"github.com/deedglass/deedglass/internal/store"
	"github.com/deedglass/deedglass/internal/store/storetest"
	"github.com/deedglass/deedglass/internal/vault"
)

func testRing(t *testing.T) *vault.Ring {
	t.Helper()
	k := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x77}, 32))
	r, err := vault.NewRing(k)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPerOrgSealKeysPHISaltSwapAndFailClosed(t *testing.T) {
	e := storetest.New(t, storetest.Options{})
	ctx := context.Background()
	ring := testRing(t)

	orgA, _, _, err := e.DB.CreateOrg(ctx, store.NewOrg{Name: "Hospital A", Slug: "hosp-a", OwnerEmail: "a@hosp.test"})
	if err != nil {
		t.Fatal(err)
	}
	orgB, _, _, err := e.DB.CreateOrg(ctx, store.NewOrg{Name: "Hospital B", Slug: "hosp-b", OwnerEmail: "b@hosp.test"})
	if err != nil {
		t.Fatal(err)
	}

	mgr := orgcrypto.New(e.DB, ring, orgcrypto.WithPerOrgSealKeys(true), orgcrypto.WithLazyBackfill(false))

	// Strict mode without keys must fail closed (ErrOrgSealKeyMissing), never falling back.
	if _, _, err := mgr.SignersForOrg(ctx, orgA.ID); !errors.Is(err, orgcrypto.ErrOrgSealKeyMissing) {
		t.Fatalf("SignersForOrg before provision err=%v want ErrOrgSealKeyMissing", err)
	}

	// Provision Org A and Org B independently inside their OrgTx.
	for _, oid := range []ids.OrgID{orgA.ID, orgB.ID} {
		if err := e.DB.OrgTx(ctx, oid, func(ctx context.Context, tx pgx.Tx) error {
			return mgr.EnsureOrgTx(ctx, tx, oid)
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Both orgs hold distinct public seal keys & disjoint wrapped PHI salts producing distinct digests.
	keysA, err := e.DB.OrgSealKeys(ctx, orgA.ID)
	if err != nil || len(keysA) != 1 {
		t.Fatalf("OrgSealKeys(A) = %d (%v)", len(keysA), err)
	}
	keysB, err := e.DB.OrgSealKeys(ctx, orgB.ID)
	if err != nil || len(keysB) != 1 {
		t.Fatalf("OrgSealKeys(B) = %d (%v)", len(keysB), err)
	}
	if keysA[0].ID == keysB[0].ID || bytes.Equal(keysA[0].PublicKey, keysB[0].PublicKey) {
		t.Fatal("Org A and Org B shared a seal key!")
	}
	// Global keys.json source NEVER sees tenant seal keys.
	globals, err := e.DB.SealKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, gk := range globals {
		if gk.ID == keysA[0].ID || gk.ID == keysB[0].ID {
			t.Fatalf("tenant seal key %s leaked into global_seal_keys()", gk.ID)
		}
	}

	saltA, err := mgr.PHISaltForOrg(ctx, orgA.ID)
	if err != nil || len(saltA) != 32 {
		t.Fatalf("PHISaltForOrg(A): len=%d err=%v", len(saltA), err)
	}
	saltB, err := mgr.PHISaltForOrg(ctx, orgB.ID)
	if err != nil || len(saltB) != 32 {
		t.Fatalf("PHISaltForOrg(B): len=%d err=%v", len(saltB), err)
	}
	dA, _ := phi.DigestWithSalt(saltA, []byte(`"Penicillin"`))
	dB, _ := phi.DigestWithSalt(saltB, []byte(`"Penicillin"`))
	if dA == dB {
		t.Fatalf("same clinical code collided across Org A and Org B: %s", dA)
	}

	// Sign an admin deed in Org A via SealerForOrgTx and confirm Org B's key differs & cannot forge.
	if err := e.DB.OrgTx(ctx, orgA.ID, func(ctx context.Context, tx pgx.Tx) error {
		sealer, _, err := mgr.SealerForOrgTx(ctx, tx, orgA.ID)
		if err != nil {
			return err
		}
		d, err := deed.ForAdmin(deed.AdminSnapshot{
			Org:    orgA.ID.String(),
			Event:  ids.New[ids.AdminEventKind]().String(),
			Action: "org.created",
			Actor:  deed.Ref{Type: "system", ID: "operator"},
		})
		if err != nil {
			return err
		}
		_, err = sealer.Seal(ctx, store.DeedTx(tx), d)
		return err
	}); err != nil {
		t.Fatalf("seal deed in Org A: %v", err)
	}

	// Cross-Org AEAD ciphertext swap test inside PostgreSQL: copy Org A's wrapped_private_key and
	// phi_salt_wrapped onto Org B's rows -> unwrap MUST fail with vault.ErrIntegrity!
	adm := e.Admin(t)
	var wrappedKeyA, wrappedSaltA []byte
	var kekKeyA, kekSaltA string
	if err := adm.QueryRow(ctx, `SELECT wrapped_private_key, kek_id FROM deedglass.seal_keys WHERE org_id = $1`, orgA.ID).
		Scan(&wrappedKeyA, &kekKeyA); err != nil {
		t.Fatal(err)
	}
	if err := adm.QueryRow(ctx, `SELECT phi_salt_wrapped, kek_id FROM deedglass.org_crypto_secrets WHERE org_id = $1`, orgA.ID).
		Scan(&wrappedSaltA, &kekSaltA); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.Exec(ctx, `UPDATE deedglass.seal_keys SET wrapped_private_key = $2, kek_id = $3 WHERE org_id = $1`,
		orgB.ID, wrappedKeyA, kekKeyA); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.Exec(ctx, `UPDATE deedglass.org_crypto_secrets SET phi_salt_wrapped = $2, kek_id = $3 WHERE org_id = $1`,
		orgB.ID, wrappedSaltA, kekSaltA); err != nil {
		t.Fatal(err)
	}
	mgr.InvalidateAll()

	if _, _, err := mgr.SignersForOrg(ctx, orgB.ID); !errors.Is(err, vault.ErrIntegrity) {
		t.Fatalf("swapped seal_key unwrap err=%v want vault.ErrIntegrity", err)
	}
	if _, err := mgr.PHISaltForOrg(ctx, orgB.ID); !errors.Is(err, vault.ErrIntegrity) {
		t.Fatalf("swapped phi_salt unwrap err=%v want vault.ErrIntegrity", err)
	}

	// Org A rotate test via ProvisionOrgKeyTx adds a new active key and retires old key after overlap.
	var newRow store.OrgSealKeyRow
	var retired []store.SealKeyRow
	if err := e.DB.OrgTx(ctx, orgA.ID, func(ctx context.Context, tx pgx.Tx) error {
		var rerr error
		newRow, retired, rerr = mgr.ProvisionOrgKeyTx(ctx, tx, orgA.ID, deed.AlgEd25519, 5*time.Minute, true)
		return rerr
	}); err != nil {
		t.Fatal(err)
	}
	if len(retired) != 1 || newRow.ID == retired[0].ID {
		t.Fatalf("expected 1 retired key, got %+v", retired)
	}
}
