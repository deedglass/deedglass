package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/deedglass/deedglass/internal/ids"
)

// SCIMGroupMemberRow is a resolved active member attached to a SCIM group.
type SCIMGroupMemberRow struct {
	UserID      ids.UserID
	DisplayName string
	UserName    string
}

// SCIMGroupRow is a row of deedglass.scim_groups with its resolved member list.
type SCIMGroupRow struct {
	ID          ids.SCIMGroupID
	OrgID       ids.OrgID
	ExternalID  *string
	Slug        string
	DisplayName string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	Members     []SCIMGroupMemberRow
}

const scimGroupCols = `id, org_id, external_id, slug, display_name, created_at, updated_at`

func scanSCIMGroupHeader(row pgx.Row) (SCIMGroupRow, error) {
	var g SCIMGroupRow
	if err := row.Scan(&g.ID, &g.OrgID, &g.ExternalID, &g.Slug, &g.DisplayName, &g.CreatedAt, &g.UpdatedAt); err != nil {
		return SCIMGroupRow{}, notFound(err)
	}
	return g, nil
}

// ErrSCIMMemberNotFound reports one or more group member user IDs missing from the org.
var ErrSCIMMemberNotFound = errors.New("store: group member user not found in organization")

// InsertSCIMGroup creates a SCIM group header row inside tx (OrgTx).
func InsertSCIMGroup(ctx context.Context, tx pgx.Tx, id ids.SCIMGroupID, org ids.OrgID, extID *string, slug, displayName string) (SCIMGroupRow, error) {
	return scanSCIMGroupHeader(tx.QueryRow(ctx, `INSERT INTO deedglass.scim_groups (id, org_id, external_id, slug, display_name)
	    VALUES ($1, $2, $3, $4, $5) RETURNING `+scimGroupCols, id, org, extID, slug, displayName))
}

// VerifyOrgMembersExist ensures every user ID in memberIDs holds a non-removed membership in org.
func VerifyOrgMembersExist(ctx context.Context, tx pgx.Tx, org ids.OrgID, memberIDs []ids.UserID) error {
	if len(memberIDs) == 0 {
		return nil
	}
	raw := make([]string, len(memberIDs))
	for i, id := range memberIDs {
		raw[i] = id.String()
	}
	rows, err := tx.Query(ctx, `SELECT user_id FROM deedglass.memberships
	    WHERE org_id = $1 AND status <> 'removed' AND user_id = ANY($2::text[])`, org, raw)
	if err != nil {
		return err
	}
	found := make(map[string]struct{}, len(raw))
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			rows.Close()
			return err
		}
		found[uid] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range raw {
		if _, ok := found[id]; !ok {
			return ErrSCIMMemberNotFound
		}
	}
	return nil
}

// listMembersForGroups batch-loads members for one or more group IDs within org.
func listMembersForGroups(ctx context.Context, tx pgx.Tx, org ids.OrgID, groupIDs []ids.SCIMGroupID) (map[ids.SCIMGroupID][]SCIMGroupMemberRow, error) {
	res := make(map[ids.SCIMGroupID][]SCIMGroupMemberRow, len(groupIDs))
	if len(groupIDs) == 0 {
		return res, nil
	}
	rawIDs := make([]string, len(groupIDs))
	for i, id := range groupIDs {
		rawIDs[i] = id.String()
	}
	rows, err := tx.Query(ctx, `SELECT gm.group_id, gm.user_id, COALESCE(NULLIF(u.display_name, ''), u.email), u.email
	    FROM deedglass.scim_group_members AS gm
	    JOIN deedglass.memberships AS m ON m.org_id = gm.org_id AND m.user_id = gm.user_id
	    JOIN deedglass.users AS u ON u.id = gm.user_id
	    WHERE gm.org_id = $1 AND gm.group_id = ANY($2::text[]) AND m.status <> 'removed'
	    ORDER BY gm.group_id, gm.user_id`, org, rawIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			gid ids.SCIMGroupID
			m   SCIMGroupMemberRow
		)
		if err := rows.Scan(&gid, &m.UserID, &m.DisplayName, &m.UserName); err != nil {
			return nil, err
		}
		res[gid] = append(res[gid], m)
	}
	return res, rows.Err()
}

// GetSCIMGroup fetches a single SCIM group in org (404 across orgs via RLS) with its members.
func GetSCIMGroup(ctx context.Context, tx pgx.Tx, org ids.OrgID, id ids.SCIMGroupID, forUpdate bool) (SCIMGroupRow, error) {
	q := `SELECT ` + scimGroupCols + ` FROM deedglass.scim_groups WHERE org_id = $1 AND id = $2`
	if forUpdate {
		q += ` FOR UPDATE`
	}
	g, err := scanSCIMGroupHeader(tx.QueryRow(ctx, q, org, id))
	if err != nil {
		return SCIMGroupRow{}, err
	}
	mMap, err := listMembersForGroups(ctx, tx, org, []ids.SCIMGroupID{id})
	if err != nil {
		return SCIMGroupRow{}, err
	}
	g.Members = mMap[id]
	return g, nil
}

// ListSCIMGroups queries SCIM groups in org with optional displayName/externalId equality filter and 1-based offset pagination.
func ListSCIMGroups(ctx context.Context, tx pgx.Tx, org ids.OrgID, filterAttr, filterVal string, startIndex, count int) ([]SCIMGroupRow, int, error) {
	var total int
	var rows pgx.Rows
	var err error
	offset := max(0, startIndex-1)

	switch filterAttr {
	case "":
		if err := tx.QueryRow(ctx, `SELECT pg_catalog.count(*)::integer FROM deedglass.scim_groups WHERE org_id = $1`, org).Scan(&total); err != nil {
			return nil, 0, err
		}
		rows, err = tx.Query(ctx, `SELECT `+scimGroupCols+` FROM deedglass.scim_groups WHERE org_id = $1 ORDER BY id LIMIT $2 OFFSET $3`, org, count, offset)
	case "displayName":
		if err := tx.QueryRow(ctx, `SELECT pg_catalog.count(*)::integer FROM deedglass.scim_groups WHERE org_id = $1 AND pg_catalog.lower(display_name) = pg_catalog.lower($2)`, org, filterVal).Scan(&total); err != nil {
			return nil, 0, err
		}
		rows, err = tx.Query(ctx, `SELECT `+scimGroupCols+` FROM deedglass.scim_groups WHERE org_id = $1 AND pg_catalog.lower(display_name) = pg_catalog.lower($2) ORDER BY id LIMIT $3 OFFSET $4`, org, filterVal, count, offset)
	case "externalId":
		if err := tx.QueryRow(ctx, `SELECT pg_catalog.count(*)::integer FROM deedglass.scim_groups WHERE org_id = $1 AND external_id = $2`, org, filterVal).Scan(&total); err != nil {
			return nil, 0, err
		}
		rows, err = tx.Query(ctx, `SELECT `+scimGroupCols+` FROM deedglass.scim_groups WHERE org_id = $1 AND external_id = $2 ORDER BY id LIMIT $3 OFFSET $4`, org, filterVal, count, offset)
	default:
		return nil, 0, errors.New("store: unsupported SCIM group filter attribute")
	}
	if err != nil {
		return nil, 0, err
	}
	groups, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (SCIMGroupRow, error) { return scanSCIMGroupHeader(r) })
	if err != nil {
		return nil, 0, err
	}
	if len(groups) == 0 {
		return groups, total, nil
	}
	groupIDs := make([]ids.SCIMGroupID, len(groups))
	for i := range groups {
		groupIDs[i] = groups[i].ID
	}
	mMap, err := listMembersForGroups(ctx, tx, org, groupIDs)
	if err != nil {
		return nil, 0, err
	}
	for i := range groups {
		groups[i].Members = mMap[groups[i].ID]
	}
	return groups, total, nil
}

// UpdateSCIMGroupMeta updates external_id, slug, and display_name on a locked SCIM group row.
func UpdateSCIMGroupMeta(ctx context.Context, tx pgx.Tx, org ids.OrgID, id ids.SCIMGroupID, extID *string, slug, displayName string) error {
	_, err := tx.Exec(ctx, `UPDATE deedglass.scim_groups SET external_id = $3, slug = $4, display_name = $5
	    WHERE org_id = $1 AND id = $2`, org, id, extID, slug, displayName)
	return err
}

// AddSCIMGroupMembers idempotently inserts member user IDs into group_id.
func AddSCIMGroupMembers(ctx context.Context, tx pgx.Tx, org ids.OrgID, groupID ids.SCIMGroupID, memberIDs []ids.UserID) error {
	if len(memberIDs) == 0 {
		return nil
	}
	raw := make([]string, len(memberIDs))
	for i, id := range memberIDs {
		raw[i] = id.String()
	}
	_, err := tx.Exec(ctx, `INSERT INTO deedglass.scim_group_members (org_id, group_id, user_id)
	    SELECT $1, $2, u FROM pg_catalog.unnest($3::text[]) AS u ON CONFLICT DO NOTHING`, org, groupID, raw)
	return err
}

// ReplaceSCIMGroupMembers replaces the complete membership set of groupID within org.
func ReplaceSCIMGroupMembers(ctx context.Context, tx pgx.Tx, org ids.OrgID, groupID ids.SCIMGroupID, memberIDs []ids.UserID) error {
	if _, err := tx.Exec(ctx, `DELETE FROM deedglass.scim_group_members WHERE org_id = $1 AND group_id = $2`, org, groupID); err != nil {
		return err
	}
	return AddSCIMGroupMembers(ctx, tx, org, groupID, memberIDs)
}

// RemoveSCIMGroupMembers deletes specific member user IDs from groupID within org.
func RemoveSCIMGroupMembers(ctx context.Context, tx pgx.Tx, org ids.OrgID, groupID ids.SCIMGroupID, memberIDs []ids.UserID) error {
	if len(memberIDs) == 0 {
		return nil
	}
	raw := make([]string, len(memberIDs))
	for i, id := range memberIDs {
		raw[i] = id.String()
	}
	_, err := tx.Exec(ctx, `DELETE FROM deedglass.scim_group_members WHERE org_id = $1 AND group_id = $2 AND user_id = ANY($3::text[])`, org, groupID, raw)
	return err
}

// DeleteSCIMGroup removes a SCIM group row (and cascades scim_group_members) and returns its pre-delete snapshot.
func DeleteSCIMGroup(ctx context.Context, tx pgx.Tx, org ids.OrgID, id ids.SCIMGroupID) (SCIMGroupRow, error) {
	g, err := GetSCIMGroup(ctx, tx, org, id, true)
	if err != nil {
		return SCIMGroupRow{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM deedglass.scim_groups WHERE org_id = $1 AND id = $2`, org, id); err != nil {
		return SCIMGroupRow{}, err
	}
	return g, nil
}
