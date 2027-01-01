package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/deedglass/deedglass/internal/ids"
)

// SCIMToken is a row of deedglass.scim_tokens (secret hash never leaves the store).
type SCIMToken struct {
	ID         ids.SCIMTokenID
	OrgID      ids.OrgID
	Name       string
	Prefix     string
	CreatedBy  string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
	RevokedBy  *string
}

// SCIMUserRow is a SCIM-projected org membership joined with its user record.
type SCIMUserRow struct {
	UserID        ids.UserID
	MembershipID  ids.MembershipID
	OrgID         ids.OrgID
	ExternalID    *string
	UserName      string
	DisplayName   string
	Role          string
	Status        string // membership status: invited | active | removed
	SCIMActive    bool
	UserCreatedAt time.Time
	UserUpdatedAt time.Time
}

const scimUserCols = `m.user_id, m.id, m.org_id, m.scim_external_id, u.email, COALESCE(u.display_name, ''), m.role, m.status, m.scim_active, u.created_at, u.updated_at`

func scanSCIMUserRow(row pgx.Row) (SCIMUserRow, error) {
	var u SCIMUserRow
	if err := row.Scan(&u.UserID, &u.MembershipID, &u.OrgID, &u.ExternalID, &u.UserName, &u.DisplayName,
		&u.Role, &u.Status, &u.SCIMActive, &u.UserCreatedAt, &u.UserUpdatedAt); err != nil {
		return SCIMUserRow{}, notFound(err)
	}
	return u, nil
}

const scimTokenCols = `id, org_id, name, prefix, created_by, created_at, last_used_at, revoked_at, revoked_by`

func scanSCIMToken(row pgx.Row) (SCIMToken, error) {
	var t SCIMToken
	if err := row.Scan(&t.ID, &t.OrgID, &t.Name, &t.Prefix, &t.CreatedBy, &t.CreatedAt, &t.LastUsedAt, &t.RevokedAt, &t.RevokedBy); err != nil {
		return SCIMToken{}, notFound(err)
	}
	return t, nil
}

// InsertSCIMToken inserts a new hashed SCIM bearer token inside tx (OrgTx).
func InsertSCIMToken(ctx context.Context, tx pgx.Tx, id ids.SCIMTokenID, org ids.OrgID, name, prefix string, tokenHash []byte, createdBy string) (SCIMToken, error) {
	return scanSCIMToken(tx.QueryRow(ctx, `INSERT INTO deedglass.scim_tokens (id, org_id, name, prefix, token_hash, created_by)
	    VALUES ($1, $2, $3, $4, $5, $6) RETURNING `+scimTokenCols,
		id, org, name, prefix, tokenHash, createdBy))
}

// ListSCIMTokens lists up to limit SCIM tokens for org, newest first.
func ListSCIMTokens(ctx context.Context, tx pgx.Tx, org ids.OrgID, limit int) ([]SCIMToken, error) {
	rows, err := tx.Query(ctx, `SELECT `+scimTokenCols+` FROM deedglass.scim_tokens
	    WHERE org_id = $1 ORDER BY id DESC LIMIT $2`, org, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SCIMToken, error) { return scanSCIMToken(r) })
}

// RevokeSCIMToken revokes one SCIM token atomically if it belongs to org and is unrevoked.
func RevokeSCIMToken(ctx context.Context, tx pgx.Tx, org ids.OrgID, id ids.SCIMTokenID, revokedBy string, now time.Time) (SCIMToken, bool, error) {
	cur, err := scanSCIMToken(tx.QueryRow(ctx, `SELECT `+scimTokenCols+` FROM deedglass.scim_tokens WHERE org_id = $1 AND id = $2 FOR UPDATE`, org, id))
	if err != nil {
		return SCIMToken{}, false, err
	}
	if cur.RevokedAt != nil {
		return cur, false, nil
	}
	upd, err := scanSCIMToken(tx.QueryRow(ctx, `UPDATE deedglass.scim_tokens SET revoked_at = $3, revoked_by = $4
	    WHERE org_id = $1 AND id = $2 RETURNING `+scimTokenCols, org, id, now, revokedBy))
	return upd, true, err
}

// TouchSCIMTokenUsed stamps last_used_at best-effort inside an OrgTx.
func TouchSCIMTokenUsed(ctx context.Context, tx pgx.Tx, org ids.OrgID, id ids.SCIMTokenID, now time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE deedglass.scim_tokens SET last_used_at = $3 WHERE org_id = $1 AND id = $2 AND revoked_at IS NULL`, org, id, now)
	return err
}

// GetSCIMUser fetches one SCIM user in org (404 across orgs via OrgReadTx RLS).
func GetSCIMUser(ctx context.Context, tx pgx.Tx, org ids.OrgID, userID ids.UserID) (SCIMUserRow, error) {
	return scanSCIMUserRow(tx.QueryRow(ctx, `SELECT `+scimUserCols+`
	    FROM deedglass.memberships AS m
	    JOIN deedglass.users AS u ON u.id = m.user_id
	    WHERE m.org_id = $1 AND m.user_id = $2 AND m.status <> 'removed'`, org, userID))
}

// ListSCIMUsers queries SCIM-visible users in org with optional strict equality filter (userName|externalId) and 1-based offset pagination.
func ListSCIMUsers(ctx context.Context, tx pgx.Tx, org ids.OrgID, filterAttr, filterVal string, startIndex, count int) ([]SCIMUserRow, int, error) {
	var total int
	var rows pgx.Rows
	var err error
	offset := max(0, startIndex-1)

	switch filterAttr {
	case "":
		if err := tx.QueryRow(ctx, `SELECT pg_catalog.count(*)::integer FROM deedglass.memberships AS m
		    JOIN deedglass.users AS u ON u.id = m.user_id
		    WHERE m.org_id = $1 AND m.status <> 'removed'`, org).Scan(&total); err != nil {
			return nil, 0, err
		}
		rows, err = tx.Query(ctx, `SELECT `+scimUserCols+`
		    FROM deedglass.memberships AS m
		    JOIN deedglass.users AS u ON u.id = m.user_id
		    WHERE m.org_id = $1 AND m.status <> 'removed'
		    ORDER BY m.user_id LIMIT $2 OFFSET $3`, org, count, offset)
	case "userName":
		if err := tx.QueryRow(ctx, `SELECT pg_catalog.count(*)::integer FROM deedglass.memberships AS m
		    JOIN deedglass.users AS u ON u.id = m.user_id
		    WHERE m.org_id = $1 AND m.status <> 'removed' AND u.email = $2`, org, filterVal).Scan(&total); err != nil {
			return nil, 0, err
		}
		rows, err = tx.Query(ctx, `SELECT `+scimUserCols+`
		    FROM deedglass.memberships AS m
		    JOIN deedglass.users AS u ON u.id = m.user_id
		    WHERE m.org_id = $1 AND m.status <> 'removed' AND u.email = $2
		    ORDER BY m.user_id LIMIT $3 OFFSET $4`, org, filterVal, count, offset)
	case "externalId":
		if err := tx.QueryRow(ctx, `SELECT pg_catalog.count(*)::integer FROM deedglass.memberships AS m
		    JOIN deedglass.users AS u ON u.id = m.user_id
		    WHERE m.org_id = $1 AND m.status <> 'removed' AND m.scim_external_id = $2`, org, filterVal).Scan(&total); err != nil {
			return nil, 0, err
		}
		rows, err = tx.Query(ctx, `SELECT `+scimUserCols+`
		    FROM deedglass.memberships AS m
		    JOIN deedglass.users AS u ON u.id = m.user_id
		    WHERE m.org_id = $1 AND m.status <> 'removed' AND m.scim_external_id = $2
		    ORDER BY m.user_id LIMIT $3 OFFSET $4`, org, filterVal, count, offset)
	default:
		return nil, 0, errors.New("store: unsupported SCIM filter attribute")
	}
	if err != nil {
		return nil, 0, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (SCIMUserRow, error) { return scanSCIMUserRow(r) })
	return out, total, err
}

// GetMemberSCIMByExternalID finds an active/invited membership in org by scim_external_id.
func GetMemberSCIMByExternalID(ctx context.Context, tx pgx.Tx, org ids.OrgID, extID string) (SCIMUserRow, error) {
	return scanSCIMUserRow(tx.QueryRow(ctx, `SELECT `+scimUserCols+`
	    FROM deedglass.memberships AS m
	    JOIN deedglass.users AS u ON u.id = m.user_id
	    WHERE m.org_id = $1 AND m.scim_external_id = $2`, org, extID))
}

// ErrSCIMExternalConflict reports duplicate scim_external_id within an org.
var ErrSCIMExternalConflict = errors.New("store: scim externalId conflict")
