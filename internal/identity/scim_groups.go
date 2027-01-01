package identity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/deedglass/deedglass/internal/deed"
	"github.com/deedglass/deedglass/internal/httpx"
	"github.com/deedglass/deedglass/internal/ids"
	"github.com/deedglass/deedglass/internal/ledger"
	"github.com/deedglass/deedglass/internal/store"
)

const (
	scimGroupSchema = "urn:ietf:params:scim:schemas:core:2.0:Group"

	// SCIMMaxGroupMembers caps group member entries per request/group cleanly against JSON payload abuse.
	SCIMMaxGroupMembers    = 2000
	SCIMMaxGroupDisplayLen = 256
	SCIMMaxGroupSlugLen    = 64
	scimMaxGroupPatchOps   = 100
)

type scimMemberRef struct {
	Value   string `json:"value"`
	Display string `json:"display,omitempty"`
}

// SCIMGroup is the RFC 7643 Core Group projection exposed on /scim/v2/Groups.
type SCIMGroup struct {
	Schemas     []string        `json:"schemas"`
	ID          string          `json:"id"`
	ExternalID  string          `json:"externalId,omitempty"`
	Slug        string          `json:"x-deedglass-slug,omitempty"`
	DisplayName string          `json:"displayName"`
	Members     []scimMemberRef `json:"members"`
	Meta        SCIMMeta        `json:"meta"`
}

// SCIMGroupWriteInput carries POST/PUT Group fields for SCIM group writes.
type SCIMGroupWriteInput struct {
	DisplayName string
	ExternalID  *string
	Members     []string
}

// SCIMGroupPatchOp represents a single RFC 7644 §3.5.2 PatchOp mutation element.
type SCIMGroupPatchOp struct {
	Op    string          `json:"op"`
	Path  string          `json:"path"`
	Value json.RawMessage `json:"value"`
}

func scimGroupFromRow(baseURL string, r store.SCIMGroupRow) SCIMGroup {
	members := make([]scimMemberRef, 0, len(r.Members))
	for _, m := range r.Members {
		members = append(members, scimMemberRef{
			Value:   m.UserID.String(),
			Display: m.DisplayName,
		})
	}
	g := SCIMGroup{
		Schemas:     []string{scimGroupSchema},
		ID:          r.ID.String(),
		Slug:        r.Slug,
		DisplayName: r.DisplayName,
		Members:     members,
		Meta: SCIMMeta{
			ResourceType: "Group",
			Created:      httpx.Time(r.CreatedAt),
			LastModified: httpx.Time(r.UpdatedAt),
			Location:     strings.TrimSuffix(baseURL, "/") + "/scim/v2/Groups/" + r.ID.String(),
		},
	}
	if r.ExternalID != nil {
		g.ExternalID = *r.ExternalID
	}
	return g
}

// NormalizeSCIMGroupSlug converts an IdP displayName into a canonical lowercase approver slug (<= 64 chars).
func NormalizeSCIMGroupSlug(displayName string) (string, error) {
	trimmed := strings.TrimSpace(displayName)
	if trimmed == "" || utf8.RuneCountInString(trimmed) > SCIMMaxGroupDisplayLen ||
		strings.ContainsFunc(trimmed, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "displayName must be 1 to 256 printable characters."}
	}
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(trimmed) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_':
			b.WriteRune(r)
			prevDash = false
		default:
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	slug := strings.Trim(b.String(), "-_")
	if slug == "" || len(slug) > SCIMMaxGroupSlugLen {
		return "", &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "Group displayName must normalize to 1..64 slug characters [a-z0-9_-]."}
	}
	return slug, nil
}

// ParseSCIMGroupFilter parses ONLY `displayName eq "<v>"` or `externalId eq "<v>"`.
func ParseSCIMGroupFilter(raw string) (SCIMFilter, error) {
	return parseSCIMQuotedPredicate(raw, map[string]string{
		"displayname": "displayName",
		"externalid":  "externalId",
	})
}

// parseSCIMGroupMemberFilterPath parses Entra ID's `members[value eq "<usr_...>"]` remove path.
func parseSCIMGroupMemberFilterPath(path string) (userID string, matched bool, err error) {
	s := strings.TrimSpace(path)
	if !strings.HasPrefix(strings.ToLower(s), "members") {
		return "", false, nil
	}
	rest := strings.TrimSpace(s[len("members"):])
	if rest == "" {
		return "", false, nil
	}
	if !strings.HasPrefix(rest, "[") || !strings.HasSuffix(rest, "]") {
		return "", false, &SCIMErrorError{Status: 400, SCIMType: "invalidPath", Detail: "Malformed SCIM member path filter."}
	}
	f, perr := parseSCIMQuotedPredicate(rest[1:len(rest)-1], map[string]string{"value": "value"})
	if perr != nil {
		return "", false, &SCIMErrorError{Status: 400, SCIMType: "invalidPath", Detail: `Group member filter path must be members[value eq "<user_id>"].`}
	}
	return f.Value, true, nil
}

func dedupMemberIDs(refs []scimMemberRef) ([]string, error) {
	if len(refs) > SCIMMaxGroupMembers {
		return nil, &SCIMErrorError{Status: 400, SCIMType: "tooMany", Detail: fmt.Sprintf("Group members list cannot exceed %d entries per request.", SCIMMaxGroupMembers)}
	}
	seen := make(map[string]struct{}, len(refs))
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		id := strings.TrimSpace(r.Value)
		if id == "" {
			return nil, &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "Every group member entry must specify a non-empty value."}
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out, nil
}

func validateSCIMGroupExternalID(raw *string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	ext := strings.TrimSpace(*raw)
	if ext == "" {
		return nil, nil
	}
	if utf8.RuneCountInString(ext) > SCIMMaxExtIDLen || strings.ContainsFunc(ext, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return nil, &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "externalId is invalid or exceeds 256 characters."}
	}
	return &ext, nil
}

func parseGroupUserIDs(rawIDs []string) ([]ids.UserID, error) {
	if len(rawIDs) > SCIMMaxGroupMembers {
		return nil, &SCIMErrorError{Status: 400, SCIMType: "tooMany", Detail: fmt.Sprintf("Group membership cannot exceed %d members.", SCIMMaxGroupMembers)}
	}
	seen := make(map[ids.UserID]struct{}, len(rawIDs))
	out := make([]ids.UserID, 0, len(rawIDs))
	for _, raw := range rawIDs {
		uid, err := ids.Parse[ids.UserKind](strings.TrimSpace(raw))
		if err != nil {
			return nil, &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "Every group member value must be a valid usr_ ID."}
		}
		if _, dup := seen[uid]; dup {
			continue
		}
		seen[uid] = struct{}{}
		out = append(out, uid)
	}
	return out, nil
}

func mapSCIMGroupStoreErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, store.ErrSCIMMemberNotFound) {
		return &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "One or more group members do not belong to this organization."}
	}
	if store.SQLState(err) == store.CodeUniqueViolation {
		return &SCIMErrorError{Status: 409, SCIMType: "uniqueness", Detail: "A SCIM group with that normalized slug or externalId already exists in this organization."}
	}
	return err
}

func scimGroupDeedData(tokID ids.SCIMTokenID, gid ids.SCIMGroupID, slug string, extID *string, memberCount int) map[string]any {
	d := map[string]any{
		"scim_token":   tokID.String(),
		"group":        gid.String(),
		"slug":         slug,
		"member_count": memberCount,
	}
	if extID != nil {
		d["external_id_digest"] = hashDigestHex(*extID)
	}
	return d
}

// ListSCIMGroups returns paginated SCIM groups in org matching an optional displayName/externalId filter.
func (s *Service) ListSCIMGroups(ctx context.Context, org ids.OrgID, filter *SCIMFilter, startIndex, count int) ([]SCIMGroup, int, error) {
	var attr, val string
	if filter != nil {
		attr, val = filter.Attr, filter.Value
	}
	var out []SCIMGroup
	var total int
	err := s.db.OrgReadTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		rows, n, err := store.ListSCIMGroups(ctx, tx, org, attr, val, startIndex, count)
		if err != nil {
			return err
		}
		total = n
		out = make([]SCIMGroup, 0, len(rows))
		for _, r := range rows {
			out = append(out, scimGroupFromRow(s.baseURL(), r))
		}
		return nil
	})
	return out, total, err
}

// GetSCIMGroup returns one SCIM group in org or SCIMErrorError 404 (indistinguishable across orgs).
func (s *Service) GetSCIMGroup(ctx context.Context, org ids.OrgID, rawGroupID string) (SCIMGroup, error) {
	gid, err := ids.Parse[ids.SCIMGroupKind](rawGroupID)
	if err != nil {
		return SCIMGroup{}, &SCIMErrorError{Status: 404, Detail: "Group not found."}
	}
	var out SCIMGroup
	err = s.db.OrgReadTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		row, err := store.GetSCIMGroup(ctx, tx, org, gid, false)
		if errors.Is(err, store.ErrNotFound) {
			return &SCIMErrorError{Status: 404, Detail: "Group not found."}
		}
		if err != nil {
			return err
		}
		out = scimGroupFromRow(s.baseURL(), row)
		return nil
	})
	return out, err
}

// CreateSCIMGroup provisions a SCIM group and initial member bindings atomically.
func (s *Service) CreateSCIMGroup(ctx context.Context, org ids.OrgID, tokID ids.SCIMTokenID, in SCIMGroupWriteInput) (SCIMGroup, error) {
	slug, err := NormalizeSCIMGroupSlug(in.DisplayName)
	if err != nil {
		return SCIMGroup{}, err
	}
	displayName := strings.TrimSpace(in.DisplayName)
	extPtr, err := validateSCIMGroupExternalID(in.ExternalID)
	if err != nil {
		return SCIMGroup{}, err
	}
	memberIDs, err := parseGroupUserIDs(in.Members)
	if err != nil {
		return SCIMGroup{}, err
	}

	gid := ids.New[ids.SCIMGroupKind]()
	var out SCIMGroup
	err = s.orgTxNotify(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := lockOrg(ctx, tx, org); err != nil {
			return err
		}
		if err := store.VerifyOrgMembersExist(ctx, tx, org, memberIDs); err != nil {
			return mapSCIMGroupStoreErr(err)
		}
		if _, err := store.InsertSCIMGroup(ctx, tx, gid, org, extPtr, slug, displayName); err != nil {
			return mapSCIMGroupStoreErr(err)
		}
		if err := store.AddSCIMGroupMembers(ctx, tx, org, gid, memberIDs); err != nil {
			return err
		}
		full, err := store.GetSCIMGroup(ctx, tx, org, gid, false)
		if err != nil {
			return err
		}
		if _, err := s.recordAdmin(ctx, tx, ledger.AdminEvent{
			Action: ledger.AdminSCIMGroupCreated,
			Actor:  scimActor(),
			Target: &deed.Ref{Type: "scim_group", ID: gid.String()},
			Data:   scimGroupDeedData(tokID, gid, slug, extPtr, len(full.Members)),
		}); err != nil {
			return err
		}
		out = scimGroupFromRow(s.baseURL(), full)
		return nil
	})
	return out, err
}

// ReplaceSCIMGroup handles PUT /scim/v2/Groups/{id}, replacing displayName, externalId, and member set atomically.
func (s *Service) ReplaceSCIMGroup(ctx context.Context, org ids.OrgID, tokID ids.SCIMTokenID, rawGroupID string, in SCIMGroupWriteInput) (SCIMGroup, error) {
	gid, err := ids.Parse[ids.SCIMGroupKind](rawGroupID)
	if err != nil {
		return SCIMGroup{}, &SCIMErrorError{Status: 404, Detail: "Group not found."}
	}
	slug, err := NormalizeSCIMGroupSlug(in.DisplayName)
	if err != nil {
		return SCIMGroup{}, err
	}
	displayName := strings.TrimSpace(in.DisplayName)
	extPtr, err := validateSCIMGroupExternalID(in.ExternalID)
	if err != nil {
		return SCIMGroup{}, err
	}
	memberIDs, err := parseGroupUserIDs(in.Members)
	if err != nil {
		return SCIMGroup{}, err
	}

	var out SCIMGroup
	err = s.orgTxNotify(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := lockOrg(ctx, tx, org); err != nil {
			return err
		}
		if _, err := store.GetSCIMGroup(ctx, tx, org, gid, true); errors.Is(err, store.ErrNotFound) {
			return &SCIMErrorError{Status: 404, Detail: "Group not found."}
		} else if err != nil {
			return err
		}
		if err := store.VerifyOrgMembersExist(ctx, tx, org, memberIDs); err != nil {
			return mapSCIMGroupStoreErr(err)
		}
		if err := store.UpdateSCIMGroupMeta(ctx, tx, org, gid, extPtr, slug, displayName); err != nil {
			return mapSCIMGroupStoreErr(err)
		}
		if err := store.ReplaceSCIMGroupMembers(ctx, tx, org, gid, memberIDs); err != nil {
			return err
		}
		full, err := store.GetSCIMGroup(ctx, tx, org, gid, false)
		if err != nil {
			return err
		}
		if _, err := s.recordAdmin(ctx, tx, ledger.AdminEvent{
			Action: ledger.AdminSCIMGroupUpdated,
			Actor:  scimActor(),
			Target: &deed.Ref{Type: "scim_group", ID: gid.String()},
			Data:   scimGroupDeedData(tokID, gid, slug, extPtr, len(full.Members)),
		}); err != nil {
			return err
		}
		out = scimGroupFromRow(s.baseURL(), full)
		return nil
	})
	return out, err
}

// PatchSCIMGroup applies RFC 7644 PatchOp Operations (Okta and Microsoft Entra ID) inside a single transaction.
func (s *Service) PatchSCIMGroup(ctx context.Context, org ids.OrgID, tokID ids.SCIMTokenID, rawGroupID string, ops []SCIMGroupPatchOp) (SCIMGroup, error) {
	gid, err := ids.Parse[ids.SCIMGroupKind](rawGroupID)
	if err != nil {
		return SCIMGroup{}, &SCIMErrorError{Status: 404, Detail: "Group not found."}
	}
	if len(ops) == 0 {
		return SCIMGroup{}, &SCIMErrorError{Status: 400, SCIMType: "invalidSyntax", Detail: "Operations must be a non-empty array."}
	}
	if len(ops) > scimMaxGroupPatchOps {
		return SCIMGroup{}, &SCIMErrorError{Status: 400, SCIMType: "tooMany", Detail: fmt.Sprintf("Patch Operations cannot exceed %d entries.", scimMaxGroupPatchOps)}
	}

	var out SCIMGroup
	err = s.orgTxNotify(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := lockOrg(ctx, tx, org); err != nil {
			return err
		}
		cur, err := store.GetSCIMGroup(ctx, tx, org, gid, true)
		if errors.Is(err, store.ErrNotFound) {
			return &SCIMErrorError{Status: 404, Detail: "Group not found."}
		}
		if err != nil {
			return err
		}
		displayName := cur.DisplayName
		slug := cur.Slug
		extPtr := cur.ExternalID

		for _, op := range ops {
			verb := strings.ToLower(strings.TrimSpace(op.Op))
			if verb != "add" && verb != "replace" && verb != "remove" {
				return &SCIMErrorError{Status: 400, SCIMType: "invalidSyntax", Detail: "Patch op must be add, replace, or remove."}
			}
			pathTrim := strings.TrimSpace(op.Path)
			if pathTrim == "" {
				var obj map[string]json.RawMessage
				if err := json.Unmarshal(op.Value, &obj); err != nil {
					return &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "Patch value without path must be a JSON object."}
				}
				keys := make([]string, 0, len(obj))
				for k := range obj {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					if err := applySCIMGroupAttrOp(ctx, tx, org, gid, strings.ToLower(k), verb, obj[k], &displayName, &slug, &extPtr); err != nil {
						return err
					}
				}
				continue
			}
			if uidStr, matched, perr := parseSCIMGroupMemberFilterPath(pathTrim); perr != nil {
				return perr
			} else if matched {
				if verb != "remove" {
					return &SCIMErrorError{Status: 400, SCIMType: "invalidSyntax", Detail: "Filtered member path supports only op=remove."}
				}
				uid, err := ids.Parse[ids.UserKind](uidStr)
				if err != nil {
					return &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "Member filter value must be a valid usr_ ID."}
				}
				if err := store.RemoveSCIMGroupMembers(ctx, tx, org, gid, []ids.UserID{uid}); err != nil {
					return err
				}
				continue
			}
			if err := applySCIMGroupAttrOp(ctx, tx, org, gid, strings.ToLower(pathTrim), verb, op.Value, &displayName, &slug, &extPtr); err != nil {
				return err
			}
		}

		if err := store.UpdateSCIMGroupMeta(ctx, tx, org, gid, extPtr, slug, displayName); err != nil {
			return mapSCIMGroupStoreErr(err)
		}
		full, err := store.GetSCIMGroup(ctx, tx, org, gid, false)
		if err != nil {
			return err
		}
		if len(full.Members) > SCIMMaxGroupMembers {
			return &SCIMErrorError{Status: 400, SCIMType: "tooMany", Detail: fmt.Sprintf("Group membership cannot exceed %d members.", SCIMMaxGroupMembers)}
		}
		if _, err := s.recordAdmin(ctx, tx, ledger.AdminEvent{
			Action: ledger.AdminSCIMGroupUpdated,
			Actor:  scimActor(),
			Target: &deed.Ref{Type: "scim_group", ID: gid.String()},
			Data:   scimGroupDeedData(tokID, gid, slug, extPtr, len(full.Members)),
		}); err != nil {
			return err
		}
		out = scimGroupFromRow(s.baseURL(), full)
		return nil
	})
	return out, err
}

func applySCIMGroupAttrOp(ctx context.Context, tx pgx.Tx, org ids.OrgID, gid ids.SCIMGroupID, attr, verb string, raw json.RawMessage,
	displayName, slug *string, extPtr **string,
) error {
	switch attr {
	case "displayname":
		if verb == "remove" {
			return &SCIMErrorError{Status: 400, SCIMType: "mutability", Detail: "displayName cannot be removed."}
		}
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "displayName must be a string."}
		}
		nextSlug, err := NormalizeSCIMGroupSlug(v)
		if err != nil {
			return err
		}
		*displayName = strings.TrimSpace(v)
		*slug = nextSlug
		return nil
	case "externalid":
		if verb == "remove" {
			*extPtr = nil
			return nil
		}
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "externalId must be a string."}
		}
		nextExt, err := validateSCIMGroupExternalID(&v)
		if err != nil {
			return err
		}
		*extPtr = nextExt
		return nil
	case "members":
		trimmed := bytes.TrimSpace(raw)
		if verb == "remove" && (len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))) {
			return store.ReplaceSCIMGroupMembers(ctx, tx, org, gid, nil)
		}
		refs, err := parseSCIMMemberRefs(trimmed)
		if err != nil {
			return err
		}
		deduped, err := dedupMemberIDs(refs)
		if err != nil {
			return err
		}
		uidList, err := parseGroupUserIDs(deduped)
		if err != nil {
			return err
		}
		if verb == "remove" {
			return store.RemoveSCIMGroupMembers(ctx, tx, org, gid, uidList)
		}
		if err := store.VerifyOrgMembersExist(ctx, tx, org, uidList); err != nil {
			return mapSCIMGroupStoreErr(err)
		}
		if verb == "replace" {
			return store.ReplaceSCIMGroupMembers(ctx, tx, org, gid, uidList)
		}
		return store.AddSCIMGroupMembers(ctx, tx, org, gid, uidList)
	default:
		return &SCIMErrorError{Status: 400, SCIMType: "invalidPath", Detail: "Unsupported SCIM group attribute path."}
	}
}

func parseSCIMMemberRefs(raw []byte) ([]scimMemberRef, error) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var arr []scimMemberRef
	if err := json.Unmarshal(raw, &arr); err == nil {
		return arr, nil
	}
	var single scimMemberRef
	if err := json.Unmarshal(raw, &single); err == nil && strings.TrimSpace(single.Value) != "" {
		return []scimMemberRef{single}, nil
	}
	return nil, &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "members must be an array of {value} member objects."}
}

// DeleteSCIMGroup removes a SCIM group atomically and seals scim.group_deleted.
func (s *Service) DeleteSCIMGroup(ctx context.Context, org ids.OrgID, tokID ids.SCIMTokenID, rawGroupID string) error {
	gid, err := ids.Parse[ids.SCIMGroupKind](rawGroupID)
	if err != nil {
		return &SCIMErrorError{Status: 404, Detail: "Group not found."}
	}
	return s.orgTxNotify(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := lockOrg(ctx, tx, org); err != nil {
			return err
		}
		deleted, err := store.DeleteSCIMGroup(ctx, tx, org, gid)
		if errors.Is(err, store.ErrNotFound) {
			return &SCIMErrorError{Status: 404, Detail: "Group not found."}
		}
		if err != nil {
			return err
		}
		_, err = s.recordAdmin(ctx, tx, ledger.AdminEvent{
			Action: ledger.AdminSCIMGroupDeleted,
			Actor:  scimActor(),
			Target: &deed.Ref{Type: "scim_group", ID: gid.String()},
			Data:   scimGroupDeedData(tokID, gid, deleted.Slug, deleted.ExternalID, len(deleted.Members)),
		})
		return err
	})
}
