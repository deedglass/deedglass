//go:build integration

package kms_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/deedglass/deedglass/internal/connector/egress"
	"github.com/deedglass/deedglass/internal/deed"
	"github.com/deedglass/deedglass/internal/ids"
	"github.com/deedglass/deedglass/internal/ledger"
	"github.com/deedglass/deedglass/internal/orgcrypto"
	"github.com/deedglass/deedglass/internal/store"
	"github.com/deedglass/deedglass/internal/store/storetest"
	"github.com/deedglass/deedglass/internal/vault"
	"github.com/deedglass/deedglass/internal/vault/kms"
)

func TestKMSRewrapCredentialsAndOrgCryptoPostgres(t *testing.T) {
	ctx := context.Background()
	e := storetest.New(t, storetest.Options{MaxConns: 16})
	seed, err := deed.NewSeed(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := deed.NewFileSigner(ids.New[ids.SealKeyKind]().String(), seed)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.DB.RegisterSealKey(ctx, signer.KeyID(), signer.PublicKey()); err != nil {
		t.Fatal(err)
	}
	led := ledger.New(e.DB, deed.NewSealer(signer), signer, ledger.WithDev(true))

	keyARN := "arn:aws:kms:us-east-1:111122223333:key/s11-live-rewrap-test"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch r.Header.Get("X-Amz-Target") {
		case "TrentService.Encrypt":
			var req struct {
				Plaintext         string            `json:"Plaintext"`
				EncryptionContext map[string]string `json:"EncryptionContext"`
			}
			_ = json.Unmarshal(raw, &req)
			blob, _ := json.Marshal(map[string]string{"pt": req.Plaintext, "ctx": req.EncryptionContext["deedglass_aad"], "pad": strings.Repeat("k", 180)})
			_ = json.NewEncoder(w).Encode(map[string]string{"KeyId": keyARN, "CiphertextBlob": base64.StdEncoding.EncodeToString(blob)})
		case "TrentService.Decrypt":
			var req struct {
				CiphertextBlob    string            `json:"CiphertextBlob"`
				EncryptionContext map[string]string `json:"EncryptionContext"`
			}
			_ = json.Unmarshal(raw, &req)
			b, _ := base64.StdEncoding.DecodeString(req.CiphertextBlob)
			var env struct {
				PT  string `json:"pt"`
				Ctx string `json:"ctx"`
			}
			if err := json.Unmarshal(b, &env); err != nil || env.Ctx != req.EncryptionContext["deedglass_aad"] {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"__type":"InvalidCiphertextException"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"KeyId": keyARN, "Plaintext": env.PT})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer func() { srv.CloseClientConnections(); srv.Close() }()

	ring, err := vault.NewRing(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x44}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	client := egress.Wrap(srv.Client().Transport, egress.ClientOptions{Timeout: 2 * time.Second, Redirects: egress.RedirectNone})
	awsCfg := kms.Config{
		Provider:       kms.ProviderAWS,
		KeyID:          keyARN,
		AWSRegion:      "us-east-1",
		KMSEndpoint:    srv.URL,
		AWSCredentials: kms.AWSCredentials{AccessKeyID: "AKIATESTKEY12345678", SecretAccessKey: "secret-test-key"},
	}

	// 1. Seed a legacy Ring-protected connector credential in Postgres.
	orgA, _, _, err := e.DB.CreateOrg(ctx, store.NewOrg{Name: "KMS Hospital", Slug: "kms-hosp", OwnerEmail: "admin@kms.test"})
	if err != nil {
		t.Fatal(err)
	}
	conID := ids.New[ids.ConnectorKind]()
	if err := e.DB.OrgTx(ctx, orgA.ID, func(ctx context.Context, tx pgx.Tx) error {
		return store.InsertConnector(ctx, tx, store.Connector{ID: conID.String(), OrgID: orgA.ID.String(), Type: "rest", Name: "fhir",
			Config: []byte(`{}`), ConfigHash: "sha256:" + strings.Repeat("0", 64), Status: "active", Livemode: true, CreatedBy: "operator"})
	}); err != nil {
		t.Fatal(err)
	}
	actor := vault.Actor{Ref: deed.Ref{Type: "system", ID: "operator"}, By: "operator"}
	ringStore := vault.NewStore(e.DB, ring, vault.StoreOptions{Ledger: led, Logger: slog.New(slog.DiscardHandler)})
	ref := vault.Ref{Org: orgA.ID, Connector: conID}
	if _, err := ringStore.Put(ctx, ref, vault.KindBearer, map[string][]byte{"token": []byte("tok-legacy-before-kms")}, actor); err != nil {
		t.Fatal(err)
	}

	// 2. Rotate live from local Ring onto AWS KMS with MultiProvider (zero downtime).
	multiKP, err := kms.New(awsCfg, kms.WithHTTPClient(client), kms.WithFallbackRing(ring))
	if err != nil {
		t.Fatal(err)
	}
	multiStore := vault.NewStore(e.DB, multiKP, vault.StoreOptions{Ledger: led, Logger: slog.New(slog.DiscardHandler)})
	stBefore, err := multiStore.Status(ctx)
	if err != nil || stBefore.Pending != 1 || stBefore.ByKEK[ring.ActiveID()] != 1 {
		t.Fatalf("Status before Rotate: %+v err=%v", stBefore, err)
	}
	rot, err := multiStore.Rotate(ctx, nil)
	if err != nil || rot.Rewrapped != 1 || rot.Active != multiKP.ActiveID() {
		t.Fatalf("Rotate Ring->AWS: %+v err=%v", rot, err)
	}

	// 3. Drop the legacy Ring completely and verify KMS-only provider opens the rewrapped secret cleanly!
	kmsOnly, err := kms.New(awsCfg, kms.WithHTTPClient(client))
	if err != nil {
		t.Fatal(err)
	}
	kmsStore := vault.NewStore(e.DB, kmsOnly, vault.StoreOptions{Ledger: led, Logger: slog.New(slog.DiscardHandler)})
	sec, err := kmsStore.Open(ctx, ref)
	if err != nil || sec.Field("token") != "tok-legacy-before-kms" {
		t.Fatalf("Open after removing legacy Ring: %v", err)
	}
	sec.Destroy()

	// 4. Verify S10 per-org seal keys & PHI salts persist > 60-byte KMS blobs into Postgres 0036 constraints.
	orgB, _, _, err := e.DB.CreateOrg(ctx, store.NewOrg{Name: "KMS Hospital B", Slug: "kms-hosp-b", OwnerEmail: "b@kms.test"})
	if err != nil {
		t.Fatal(err)
	}
	mgr := orgcrypto.New(e.DB, kmsOnly, orgcrypto.WithPerOrgSealKeys(true), orgcrypto.WithLazyBackfill(false))
	for _, oid := range []ids.OrgID{orgA.ID, orgB.ID} {
		if err := e.DB.OrgTx(ctx, oid, func(ctx context.Context, tx pgx.Tx) error {
			return mgr.EnsureOrgTx(ctx, tx, oid)
		}); err != nil {
			t.Fatal(err)
		}
	}
	adm := e.Admin(t)
	var wrappedSaltA []byte
	var kekIDA string
	if err := adm.QueryRow(ctx, `SELECT phi_salt_wrapped, kek_id FROM deedglass.org_crypto_secrets WHERE org_id = $1`, orgA.ID).Scan(&wrappedSaltA, &kekIDA); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.Exec(ctx, `UPDATE deedglass.org_crypto_secrets SET phi_salt_wrapped = $2, kek_id = $3 WHERE org_id = $1`, orgB.ID, wrappedSaltA, kekIDA); err != nil {
		t.Fatal(err)
	}
	mgr.InvalidateAll()
	if _, err := mgr.PHISaltForOrg(ctx, orgB.ID); !errors.Is(err, vault.ErrIntegrity) {
		t.Fatalf("KMS swapped org_crypto_secrets err=%v want vault.ErrIntegrity", err)
	}
}
