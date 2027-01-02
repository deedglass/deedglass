package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/deedglass/deedglass/internal/deed"
	"github.com/deedglass/deedglass/internal/ids"
)

// OrgSealKeyRow is a row of deedglass.seal_keys scoped to an org (including wrapped key material).
type OrgSealKeyRow struct {
	ID                string
	OrgID             ids.OrgID
	Alg               string // Ed25519 | ML-DSA-65
	PublicKey         []byte
	Thumbprint        string
	WrappedPrivateKey []byte
	KEKID             *string
	KeyVersion        int
	Status            string
	ActivatedAt       time.Time
	RetiredAt         *time.Time
	RevokedAt         *time.Time
	CreatedAt         time.Time
}

// SealRow converts an OrgSealKeyRow to its public SealKeyRow metadata (secrets stripped).
func (r OrgSealKeyRow) SealRow() SealKeyRow {
	return SealKeyRow{
		ID:          r.ID,
		Alg:         r.Alg,
		PublicKey:   r.PublicKey,
		Thumbprint:  r.Thumbprint,
		Status:      r.Status,
		ActivatedAt: r.ActivatedAt,
		RetiredAt:   r.RetiredAt,
		RevokedAt:   r.RevokedAt,
		CreatedAt:   r.CreatedAt,
	}
}

// OrgCryptoSecretRow is a row of deedglass.org_crypto_secrets storing a wrapped per-org PHI salt.
type OrgCryptoSecretRow struct {
	OrgID          ids.OrgID
	PHISaltWrapped []byte
	KEKID          string
	KeyVersion     int
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

const orgSealKeyCols = `id, org_id, alg, public_key, thumbprint, wrapped_private_key, kek_id, key_version, status, activated_at, retired_at, revoked_at, created_at`

func scanOrgSealKey(row pgx.Row) (OrgSealKeyRow, error) {
	var r OrgSealKeyRow
	err := row.Scan(&r.ID, &r.OrgID, &r.Alg, &r.PublicKey, &r.Thumbprint,
		&r.WrappedPrivateKey, &r.KEKID, &r.KeyVersion,
		&r.Status, &r.ActivatedAt, &r.RetiredAt, &r.RevokedAt, &r.CreatedAt)
	return r, err
}

// OrgSealKeys lists every public seal key belonging to org inside tx, oldest activation first.
func OrgSealKeys(ctx context.Context, tx pgx.Tx, org ids.OrgID) ([]SealKeyRow, error) {
	rows, err := tx.Query(ctx, `SELECT `+sealKeyCols+` FROM deedglass.seal_keys
	    WHERE org_id = $1 ORDER BY activated_at, id`, org)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SealKeyRow, error) { return scanSealKey(r) })
}

// OrgSealKeys opens an OrgReadTx on db and returns org's public seal keys (never global or other orgs' keys).
func (db *DB) OrgSealKeys(ctx context.Context, org ids.OrgID) ([]SealKeyRow, error) {
	var out []SealKeyRow
	err := db.OrgReadTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		out, err = OrgSealKeys(ctx, tx, org)
		return err
	})
	return out, err
}

// ReadOrgSealKeyRecords reads all org-scoped seal key rows including wrapped seeds inside tx (newest first).
func ReadOrgSealKeyRecords(ctx context.Context, tx pgx.Tx, org ids.OrgID) ([]OrgSealKeyRow, error) {
	rows, err := tx.Query(ctx, `SELECT `+orgSealKeyCols+` FROM deedglass.seal_keys
	    WHERE org_id = $1 ORDER BY activated_at DESC, id DESC`, org)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (OrgSealKeyRow, error) { return scanOrgSealKey(r) })
}

// InsertOrgSealKey inserts a newly generated wrapped per-org seal key inside tx (OrgTx).
func InsertOrgSealKey(ctx context.Context, tx pgx.Tx, org ids.OrgID, id, alg string, pub, wrappedPriv []byte, kekID string, keyVersion int) (OrgSealKeyRow, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('deedglass/org-seal-keys/' || $1::text, 0))`, org); err != nil {
		return OrgSealKeyRow{}, err
	}
	row, err := scanOrgSealKey(tx.QueryRow(ctx, `INSERT INTO deedglass.seal_keys
	    (id, org_id, alg, public_key, thumbprint, wrapped_private_key, kek_id, key_version, activated_at)
	  VALUES ($1, $2, $3, $4, $5, $6, $7, $8, `+activatedNow+`)
	  RETURNING `+orgSealKeyCols,
		id, org, alg, pub, deed.Digest(pub), wrappedPriv, kekID, keyVersion))
	if SQLState(err) == CodeUniqueViolation {
		return OrgSealKeyRow{}, ErrSealKeyConflict
	}
	return row, err
}

// RotateOrgSealKey retires active org-owned keys of alg at now + overlap and inserts id inside tx.
func RotateOrgSealKey(ctx context.Context, tx pgx.Tx, org ids.OrgID, id, alg string, pub, wrappedPriv []byte, kekID string, keyVersion int, overlap time.Duration) (OrgSealKeyRow, []SealKeyRow, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('deedglass/org-seal-keys/' || $1::text, 0))`, org); err != nil {
		return OrgSealKeyRow{}, nil, err
	}
	rows, err := tx.Query(ctx, `UPDATE deedglass.seal_keys
	    SET status = 'retired', retired_at = pg_catalog.date_trunc('milliseconds', pg_catalog.clock_timestamp() + $3::bigint * interval '1 millisecond')
	    WHERE org_id = $1 AND status = 'active' AND id <> $2 AND alg = $4
	    RETURNING `+sealKeyCols, org, id, overlap.Milliseconds(), alg)
	if err != nil {
		return OrgSealKeyRow{}, nil, err
	}
	retired, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (SealKeyRow, error) { return scanSealKey(r) })
	if err != nil {
		return OrgSealKeyRow{}, nil, err
	}
	created, err := InsertOrgSealKey(ctx, tx, org, id, alg, pub, wrappedPriv, kekID, keyVersion)
	if err != nil {
		return OrgSealKeyRow{}, nil, err
	}
	return created, retired, nil
}

// RevokeOrgSealKey revokes an org-owned seal key inside tx (OrgTx), returning ErrNotFound for
// unknown, cross-org, or global keys and ErrSoleActiveSealKey unless allowNoActive is true.
func RevokeOrgSealKey(ctx context.Context, tx pgx.Tx, org ids.OrgID, id string, effective *time.Time, reason string, allowNoActive bool) (SealKeyRevokeResult, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('deedglass/org-seal-keys/' || $1::text, 0))`, org); err != nil {
		return SealKeyRevokeResult{}, err
	}
	row, err := scanSealKey(tx.QueryRow(ctx, `SELECT `+sealKeyCols+` FROM deedglass.seal_keys WHERE org_id = $1 AND id = $2 FOR UPDATE`, org, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return SealKeyRevokeResult{}, ErrNotFound
	}
	if err != nil {
		return SealKeyRevokeResult{}, err
	}
	var rem int
	if err := tx.QueryRow(ctx, `SELECT pg_catalog.count(*)::integer FROM deedglass.seal_keys
	    WHERE org_id = $1 AND alg = $2 AND status = 'active' AND revoked_at IS NULL AND id <> $3`, org, row.Alg, id).Scan(&rem); err != nil {
		return SealKeyRevokeResult{}, err
	}
	if row.Status == deed.KeyRevoked || row.RevokedAt != nil {
		return SealKeyRevokeResult{Row: row, AlreadyRevoked: true, RemainingActive: rem}, nil
	}
	if row.Status == deed.KeyActive && rem == 0 && !allowNoActive {
		return SealKeyRevokeResult{}, ErrSoleActiveSealKey
	}
	updated, err := scanSealKey(tx.QueryRow(ctx, `UPDATE deedglass.seal_keys
	    SET status = 'revoked',
	        revoked_at = COALESCE(pg_catalog.date_trunc('milliseconds', $3::timestamptz), pg_catalog.date_trunc('milliseconds', pg_catalog.clock_timestamp())),
	        revocation_reason = NULLIF($4, '')
	    WHERE org_id = $1 AND id = $2
	    RETURNING `+sealKeyCols, org, id, effective, reason))
	if err != nil {
		return SealKeyRevokeResult{}, err
	}
	if err := NotifySealKeys(ctx, tx, org.String()); err != nil {
		return SealKeyRevokeResult{}, err
	}
	return SealKeyRevokeResult{Row: updated, RemainingActive: rem}, nil
}

// GetOrgCryptoSecret reads org's wrapped PHI salt row inside tx, returning ErrNotFound when absent.
func GetOrgCryptoSecret(ctx context.Context, tx pgx.Tx, org ids.OrgID) (OrgCryptoSecretRow, error) {
	var r OrgCryptoSecretRow
	err := tx.QueryRow(ctx, `SELECT org_id, phi_salt_wrapped, kek_id, key_version, created_at, updated_at
	    FROM deedglass.org_crypto_secrets WHERE org_id = $1`, org).
		Scan(&r.OrgID, &r.PHISaltWrapped, &r.KEKID, &r.KeyVersion, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return OrgCryptoSecretRow{}, ErrNotFound
	}
	return r, err
}

// InsertOrgCryptoSecretIfAbsent inserts org's wrapped PHI salt inside tx if no row exists yet.
func InsertOrgCryptoSecretIfAbsent(ctx context.Context, tx pgx.Tx, org ids.OrgID, wrappedSalt []byte, kekID string, keyVersion int) error {
	_, err := tx.Exec(ctx, `INSERT INTO deedglass.org_crypto_secrets (org_id, phi_salt_wrapped, kek_id, key_version)
	    VALUES ($1, $2, $3, $4) ON CONFLICT (org_id) DO NOTHING`, org, wrappedSalt, kekID, keyVersion)
	return err
}
