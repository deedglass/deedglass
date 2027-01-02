package identity

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/deedglass/deedglass/internal/deed"
	"github.com/deedglass/deedglass/internal/httpx"
	"github.com/deedglass/deedglass/internal/ids"
	"github.com/deedglass/deedglass/internal/ledger"
	"github.com/deedglass/deedglass/internal/store"
)

// SCIM 2.0 bearer tokens & provisioning (S08 / ADR-121).
const (
	SCIMTokenLen       = 50 // dgs_scim_ (9) + 8 prefix + _ (1) + 32 secret
	SCIMTokenPrefixLen = 8
	SCIMTokenSecretLen = 32
	SCIMMaxTokens      = 10
	SCIMMaxTokenName   = 80
	SCIMMaxExtIDLen    = 256
	SCIMMaxDisplayName = 120
	scimTokenDomain    = "deedglass/scim-token/v1\n"
)

var scimTokenRE = regexp.MustCompile(`^dgs_scim_([0-9A-Za-z]{8})_([0-9A-Za-z]{32})$`)

// ErrMalformedSCIMToken reports a bearer string not matching dgs_scim_<8 base62>_<32 base62>.
var ErrMalformedSCIMToken = errors.New("identity: not a Deedglass SCIM bearer token")

// ErrInvalidSCIMFilter reports an unsupported or malformed RFC 7644 SCIM filter expression.
var ErrInvalidSCIMFilter = errors.New("identity: unsupported SCIM filter; use userName eq \"...\" or externalId eq \"...\"")

// ParsedSCIMToken holds the public prefix and secret parts of a SCIM bearer token.
type ParsedSCIMToken struct {
	Prefix string
	Secret string
}

// DisplaySCIMPrefix returns dgs_scim_<8 chars>.
func DisplaySCIMPrefix(prefix string) string { return "dgs_scim_" + prefix }

// Display returns the masked bearer token form for UI/API responses.
func (p ParsedSCIMToken) Display() string { return DisplaySCIMPrefix(p.Prefix) + "_••••" }

// NewSCIMToken mints a fresh CSPRNG SCIM bearer token (dgs_scim_<8>_<32>).
func NewSCIMToken() (string, ParsedSCIMToken, error) {
	chars, err := randomBase62(SCIMTokenPrefixLen + SCIMTokenSecretLen)
	if err != nil {
		return "", ParsedSCIMToken{}, err
	}
	p := ParsedSCIMToken{Prefix: chars[:SCIMTokenPrefixLen], Secret: chars[SCIMTokenPrefixLen:]}
	return DisplaySCIMPrefix(p.Prefix) + "_" + p.Secret, p, nil
}

// ParseSCIMToken strictly parses a SCIM bearer secret without trimming or normalizing.
func ParseSCIMToken(s string) (ParsedSCIMToken, error) {
	if len(s) != SCIMTokenLen {
		return ParsedSCIMToken{}, ErrMalformedSCIMToken
	}
	m := scimTokenRE.FindStringSubmatch(s)
	if m == nil {
		return ParsedSCIMToken{}, ErrMalformedSCIMToken
	}
	return ParsedSCIMToken{Prefix: m[1], Secret: m[2]}, nil
}

// HashSCIMToken computes sha256(pepper || domain || fullToken).
func HashSCIMToken(pepper []byte, raw string) [32]byte {
	h := sha256.New()
	h.Write(pepper)
	h.Write([]byte(scimTokenDomain))
	h.Write([]byte(raw))
	var out [32]byte
	h.Sum(out[:0])
	return out
}

// SCIMFilter is a parsed single equality predicate (userName eq "..." | externalId eq "...").
type SCIMFilter struct {
	Attr  string // "userName" | "externalId"
	Value string
}

// ParseSCIMFilter parses ONLY `<attr> eq "<value>"` where <attr> is userName or externalId
// (case-insensitive attr and operator). Every other operator, conjunction, paren, or SQL-like
// construct fails closed with ErrInvalidSCIMFilter (never interpolated into SQL).
func ParseSCIMFilter(raw string) (SCIMFilter, error) {
	f, err := parseSCIMQuotedPredicate(raw, map[string]string{
		"username":   "userName",
		"externalid": "externalId",
	})
	if err != nil {
		return SCIMFilter{}, err
	}
	if f.Attr == "userName" {
		if norm, err := NormalizeEmail(f.Value); err != nil {
			f.Value = strings.ToLower(strings.TrimSpace(f.Value))
		} else {
			f.Value = norm
		}
	}
	return f, nil
}

func parseSCIMQuotedPredicate(raw string, allowed map[string]string) (SCIMFilter, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return SCIMFilter{}, ErrInvalidSCIMFilter
	}
	i := 0
	for i < len(s) && s[i] != ' ' && s[i] != '\t' {
		i++
	}
	attr, ok := allowed[strings.ToLower(s[:i])]
	if !ok {
		return SCIMFilter{}, ErrInvalidSCIMFilter
	}
	rest := strings.TrimLeft(s[i:], " \t")
	j := 0
	for j < len(rest) && rest[j] != ' ' && rest[j] != '\t' {
		j++
	}
	if !strings.EqualFold(rest[:j], "eq") {
		return SCIMFilter{}, ErrInvalidSCIMFilter
	}
	rest = strings.TrimLeft(rest[j:], " \t")
	if len(rest) < 2 || rest[0] != '"' {
		return SCIMFilter{}, ErrInvalidSCIMFilter
	}
	var b strings.Builder
	closed := false
	k := 1
	for k < len(rest) {
		ch := rest[k]
		if ch == '\\' {
			if k+1 >= len(rest) {
				return SCIMFilter{}, ErrInvalidSCIMFilter
			}
			next := rest[k+1]
			if next != '"' && next != '\\' {
				return SCIMFilter{}, ErrInvalidSCIMFilter
			}
			b.WriteByte(next)
			k += 2
			continue
		}
		if ch == '"' {
			closed = true
			k++
			break
		}
		if ch < 0x20 || ch == 0x7f {
			return SCIMFilter{}, ErrInvalidSCIMFilter
		}
		b.WriteByte(ch)
		k++
	}
	if !closed || strings.TrimSpace(rest[k:]) != "" || b.Len() == 0 {
		return SCIMFilter{}, ErrInvalidSCIMFilter
	}
	return SCIMFilter{Attr: attr, Value: b.String()}, nil
}

// SCIMTokenView is the API representation of a provisioning bearer token.
type SCIMTokenView struct {
	Object     string      `json:"object"` // "scim_token"
	ID         string      `json:"id"`
	Name       string      `json:"name"`
	Prefix     string      `json:"prefix"` // dgs_scim_<8>
	Secret     *string     `json:"secret,omitempty"`
	LastUsedAt *httpx.Time `json:"last_used_at"`
	RevokedAt  *httpx.Time `json:"revoked_at"`
	CreatedAt  httpx.Time  `json:"created_at"`
	Deed       *string     `json:"deed,omitempty"`
}

func scimTokenView(r store.SCIMToken) SCIMTokenView {
	return SCIMTokenView{
		Object:     "scim_token",
		ID:         r.ID.String(),
		Name:       r.Name,
		Prefix:     DisplaySCIMPrefix(r.Prefix),
		LastUsedAt: optTime(r.LastUsedAt),
		RevokedAt:  optTime(r.RevokedAt),
		CreatedAt:  httpx.Time(r.CreatedAt),
	}
}

// AuthenticateSCIM validates Authorization: Bearer dgs_scim_... via store.PreAuth.SCIMToken
// (using the replica cache when healthy, or Postgres directly when bypassed) and returns a
// KindSCIMToken principal scoped strictly to that token's org.
func (s *Service) AuthenticateSCIM(ctx context.Context, bearer string) (httpx.Principal, error) {
	ip := httpx.ClientIP(ctx)
	if s.scimFail != nil {
		if ok, wait, err := s.scimFail.Check(ctx, ip); err != nil {
			return httpx.Principal{}, rateLimitUnavailable(err)
		} else if !ok {
			return httpx.Principal{}, httpx.ErrKeyRateLimited(ceilSeconds(wait))
		}
	}
	fail := func(err error) (httpx.Principal, error) {
		if s.scimFail != nil {
			if already, wait, ferr := s.scimFail.Fail(ctx, ip); ferr != nil {
				return httpx.Principal{}, rateLimitUnavailable(ferr)
			} else if already {
				return httpx.Principal{}, httpx.ErrKeyRateLimited(ceilSeconds(wait))
			}
		}
		return httpx.Principal{}, err
	}
	pt, err := ParseSCIMToken(bearer)
	if err != nil {
		_ = HashSCIMToken(s.pepper, "")
		return fail(httpx.E(httpx.CodeAuthenticationRequired, httpx.Msg("The SCIM bearer token isn't valid.")))
	}
	h := HashSCIMToken(s.pepper, bearer)

	var (
		tokID      ids.SCIMTokenID
		orgID      ids.OrgID
		orgName    string
		orgStatus  string
		orgVersion string
		revokedAt  *time.Time
		stoppedAt  *time.Time
	)

	cacheHit := false
	if s.keys != nil && !s.keys.Cache().Bypassed() {
		if ce, ok := s.keys.Cache().SCIMToken(pt.Prefix); ok {
			if oe, okOrg := s.keys.Cache().Org(ce.OrgID); okOrg {
				if subtle.ConstantTimeCompare(h[:], ce.TokenHash[:]) != 1 {
					return fail(httpx.E(httpx.CodeAuthenticationRequired, httpx.Msg("The SCIM bearer token isn't valid.")))
				}
				cacheHit = true
				tokID, orgID = ce.TokenID, ce.OrgID
				orgName, orgVersion = oe.Name, oe.APIVersion
				if oe.Disabled {
					orgStatus = "disabled"
				} else {
					orgStatus = "active"
				}
				if !ce.RevokedAt.IsZero() {
					rt := ce.RevokedAt
					revokedAt = &rt
				}
				if !oe.StoppedAt.IsZero() {
					st := oe.StoppedAt
					stoppedAt = &st
				}
			}
		}
	}

	if !cacheHit {
		if !s.pre.Ready() {
			return httpx.Principal{}, httpx.E(httpx.CodeServiceUnavailable)
		}
		var e0 uint64
		if s.keys != nil {
			e0 = s.keys.Cache().Epoch()
		}
		row, err := s.pre.SCIMToken(ctx, h[:])
		if errors.Is(err, store.ErrNotFound) {
			return fail(httpx.E(httpx.CodeAuthenticationRequired, httpx.Msg("The SCIM bearer token isn't valid.")))
		}
		if err != nil {
			return httpx.Principal{}, httpx.E(httpx.CodeServiceUnavailable, httpx.Cause(err))
		}
		tokID, orgID = row.TokenID, row.OrgID
		orgName, orgStatus, orgVersion, revokedAt = row.OrgName, row.OrgStatus, row.OrgVersion, row.RevokedAt

		if s.keys != nil {
			var orgEntry OrgEntry
			haveOrg := false
			_ = s.db.OrgReadTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
				var st *time.Time
				if err := tx.QueryRow(ctx, `SELECT stopped_at FROM deedglass.orgs WHERE id = $1`, orgID).Scan(&st); err == nil {
					orgEntry = OrgEntry{ID: orgID, Name: orgName, Disabled: orgStatus != "active", APIVersion: orgVersion}
					if st != nil {
						orgEntry.StoppedAt = *st
						stoppedAt = st
					}
					haveOrg = true
				}
				return nil
			})
			se := SCIMTokenEntry{TokenID: tokID, OrgID: orgID, Prefix: pt.Prefix, TokenHash: h}
			if revokedAt != nil {
				se.RevokedAt = *revokedAt
			}
			l := Loaded{SCIMPrefix: pt.Prefix, SCIM: &se}
			if haveOrg {
				l.Org = &orgEntry
			}
			s.keys.Cache().PutIfCurrent(e0, l)
		}
	}

	if revokedAt != nil {
		return httpx.Principal{}, httpx.E(httpx.CodeAuthenticationRequired, httpx.Msg("This SCIM token has been revoked."))
	}
	if orgStatus != "active" {
		return fail(httpx.E(httpx.CodeAuthenticationRequired, httpx.Msg("This organization is disabled.")))
	}

	return httpx.Principal{
		Kind:        httpx.KindSCIMToken,
		OrgID:       orgID,
		SCIMTokenID: tokID,
		APIVersion:  orgVersion,
		OrgName:     orgName,
		OrgStopped:  stoppedAt != nil,
	}, nil
}

// CreateSCIMToken mints a new org SCIM token, stores only its salted/peppered SHA-256 digest, and seals scim.token_created.
func (s *Service) CreateSCIMToken(ctx context.Context, a Actor, org ids.OrgID, rawName string) (SCIMTokenView, error) {
	name := strings.TrimSpace(rawName)
	if name == "" || utf8.RuneCountInString(name) > SCIMMaxTokenName || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return SCIMTokenView{}, httpx.ErrValidation("name", "Token name must be 1 to 80 printable characters.")
	}
	full, pt, err := NewSCIMToken()
	if err != nil {
		return SCIMTokenView{}, err
	}
	h := HashSCIMToken(s.pepper, full)
	id := ids.New[ids.SCIMTokenKind]()
	var view SCIMTokenView
	err = s.orgTxNotify(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := lockOrg(ctx, tx, org); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT pg_catalog.count(*)::integer FROM deedglass.scim_tokens WHERE org_id = $1 AND revoked_at IS NULL`, org).Scan(&n); err != nil {
			return err
		}
		if n >= SCIMMaxTokens {
			return httpx.E(httpx.CodeConflict, httpx.Msgf("This org already has %d active SCIM tokens. Revoke one first.", SCIMMaxTokens))
		}
		row, err := store.InsertSCIMToken(ctx, tx, id, org, name, pt.Prefix, h[:], a.By)
		if err != nil {
			return err
		}
		d, err := s.recordAdmin(ctx, tx, ledger.AdminEvent{
			Action: ledger.AdminSCIMTokenCreated,
			Actor:  a.Ref,
			Target: &deed.Ref{Type: "scim_token", ID: id.String()},
			Data:   map[string]any{"token": id.String(), "prefix": DisplaySCIMPrefix(pt.Prefix)},
		})
		if err != nil {
			return err
		}
		view = scimTokenView(row)
		view.Secret = &full
		view.Deed = d
		return nil
	})
	return view, err
}

// ListSCIMTokens lists non-secret metadata for SCIM tokens in org.
func (s *Service) ListSCIMTokens(ctx context.Context, org ids.OrgID) ([]SCIMTokenView, error) {
	var out []SCIMTokenView
	err := s.db.OrgReadTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := store.ListSCIMTokens(ctx, tx, org, 100)
		if err != nil {
			return err
		}
		out = make([]SCIMTokenView, 0, len(rows))
		for _, r := range rows {
			out = append(out, scimTokenView(r))
		}
		return nil
	})
	return out, err
}

// RevokeSCIMToken revokes a SCIM token, seals scim.token_revoked, and evicts replica caches via NOTIFY.
func (s *Service) RevokeSCIMToken(ctx context.Context, a Actor, org ids.OrgID, rawID string) (SCIMTokenView, error) {
	tokID, err := ids.Parse[ids.SCIMTokenKind](rawID)
	if err != nil {
		return SCIMTokenView{}, httpx.E(httpx.CodeNotFound, httpx.Msgf("There's no SCIM token %s in this org.", clipID(rawID)))
	}
	var view SCIMTokenView
	err = s.orgTxNotify(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		now := s.now().UTC()
		row, changed, err := store.RevokeSCIMToken(ctx, tx, org, tokID, a.By, now)
		if errors.Is(err, store.ErrNotFound) {
			return httpx.E(httpx.CodeNotFound, httpx.Msgf("There's no SCIM token %s in this org.", tokID.String()))
		}
		if err != nil {
			return err
		}
		view = scimTokenView(row)
		if !changed {
			return nil
		}
		d, err := s.recordAdmin(ctx, tx, ledger.AdminEvent{
			Action: ledger.AdminSCIMTokenRevoked,
			Actor:  a.Ref,
			Target: &deed.Ref{Type: "scim_token", ID: tokID.String()},
			Data:   map[string]any{"token": tokID.String(), "prefix": DisplaySCIMPrefix(row.Prefix)},
		})
		if err != nil {
			return err
		}
		view.Deed = d
		return s.notify(ctx, tx, identityMsg{V: 1, T: "scim_token", Org: org.String(), ID: tokID.String(), P: row.Prefix, S: "revoked"})
	})
	return view, err
}

// IsLoginAllowedByEmail reports whether a person identified by email has not been SCIM-deprovisioned
// across every org membership. Users unknown to Postgres are allowed (SSO role-mapping governs).
func (s *Service) IsLoginAllowedByEmail(ctx context.Context, rawEmail string) (bool, error) {
	email, err := NormalizeEmail(rawEmail)
	if err != nil || !s.pre.Ready() {
		return true, nil
	}
	u, err := s.pre.UserByEmail(ctx, email)
	if errors.Is(err, store.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if u.Status == "disabled" {
		return false, nil
	}
	for _, m := range u.Memberships {
		if m.Status == "active" && m.OrgStatus == "active" {
			return true, nil
		}
	}
	return false, nil
}

// SCIMErrorError wraps an RFC 7644 error status, scimType, and detail message cleanly.
type SCIMErrorError struct {
	Status   int
	SCIMType string
	Detail   string
}

func (e *SCIMErrorError) Error() string {
	return fmt.Sprintf("scim %d (%s): %s", e.Status, e.SCIMType, e.Detail)
}

// SCIMUserWriteInput captures POST/PUT payload fields we validate & persist (never elevating RBAC).
type SCIMUserWriteInput struct {
	UserName    string
	ExternalID  *string
	DisplayName *string
	Active      *bool
}

func hashDigestHex(v string) string {
	sum := sha256.Sum256([]byte(v))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func scimActor() deed.Ref { return deed.Ref{Type: "system", ID: "scim"} }

// ListSCIMUsers returns paginated SCIM users in org (excluding removed memberships).
func (s *Service) ListSCIMUsers(ctx context.Context, org ids.OrgID, filter *SCIMFilter, startIndex, count int) ([]SCIMUser, int, error) {
	var attr, val string
	if filter != nil {
		attr, val = filter.Attr, filter.Value
	}
	var out []SCIMUser
	var total int
	err := s.db.OrgReadTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		rows, n, err := store.ListSCIMUsers(ctx, tx, org, attr, val, startIndex, count)
		if err != nil {
			return err
		}
		total = n
		out = make([]SCIMUser, 0, len(rows))
		for _, r := range rows {
			out = append(out, scimUserFromRow(s.baseURL(), r))
		}
		return nil
	})
	return out, total, err
}

// GetSCIMUser returns one SCIM user in org or SCIMErrorError 404 (indistinguishable across orgs).
func (s *Service) GetSCIMUser(ctx context.Context, org ids.OrgID, rawUserID string) (SCIMUser, error) {
	uid, err := ids.Parse[ids.UserKind](rawUserID)
	if err != nil {
		return SCIMUser{}, &SCIMErrorError{Status: 404, Detail: "User not found."}
	}
	var u SCIMUser
	err = s.db.OrgReadTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		row, err := store.GetSCIMUser(ctx, tx, org, uid)
		if errors.Is(err, store.ErrNotFound) {
			return &SCIMErrorError{Status: 404, Detail: "User not found."}
		}
		if err != nil {
			return err
		}
		u = scimUserFromRow(s.baseURL(), row)
		return nil
	})
	return u, err
}

// CreateSCIMUser provisions a clinician/operator into org (always defaulted to role viewer).
func (s *Service) CreateSCIMUser(ctx context.Context, org ids.OrgID, tokID ids.SCIMTokenID, in SCIMUserWriteInput) (SCIMUser, error) {
	email, err := NormalizeEmail(in.UserName)
	if err != nil {
		return SCIMUser{}, &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "userName must be a valid email address."}
	}
	active := true
	if in.Active != nil {
		active = *in.Active
	}
	var extPtr *string
	if in.ExternalID != nil {
		ext := strings.TrimSpace(*in.ExternalID)
		if ext != "" {
			if utf8.RuneCountInString(ext) > SCIMMaxExtIDLen || strings.ContainsFunc(ext, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
				return SCIMUser{}, &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "externalId is invalid or exceeds 256 characters."}
			}
			extPtr = &ext
		}
	}
	var dnPtr *string
	if in.DisplayName != nil {
		dn := strings.TrimSpace(*in.DisplayName)
		if dn != "" {
			if utf8.RuneCountInString(dn) > SCIMMaxDisplayName || strings.ContainsFunc(dn, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
				return SCIMUser{}, &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "displayName is invalid or exceeds 120 characters."}
			}
			dnPtr = &dn
		}
	}

	var out SCIMUser
	err = s.orgTxNotify(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		now := s.now().UTC()
		if _, err := lockOrg(ctx, tx, org); err != nil {
			return err
		}
		if extPtr != nil {
			if _, err := store.GetMemberSCIMByExternalID(ctx, tx, org, *extPtr); err == nil {
				return &SCIMErrorError{Status: 409, SCIMType: "uniqueness", Detail: "A user with this externalId already exists in this organization."}
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		u, err := s.pre.UserByEmailTx(ctx, tx, email)
		switch {
		case errors.Is(err, store.ErrNotFound):
			if err := insertInvitee(ctx, tx, email); err != nil {
				return err
			}
			if u, err = s.pre.UserByEmailTx(ctx, tx, email); err != nil {
				return err
			}
		case err != nil:
			return err
		}
		if u.Status == "disabled" {
			return &SCIMErrorError{Status: 409, SCIMType: "mutability", Detail: "This account is disabled at the platform level."}
		}

		var memID ids.MembershipID
		var curStatus string
		err = tx.QueryRow(ctx, `SELECT id, status FROM deedglass.memberships WHERE org_id = $1 AND user_id = $2 FOR UPDATE`, org, u.ID).Scan(&memID, &curStatus)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			memID = ids.New[ids.MembershipKind]()
			_, err = tx.Exec(ctx, `INSERT INTO deedglass.memberships (id, org_id, user_id, role, status, scim_external_id, scim_active, joined_at)
			    VALUES ($1, $2, $3, 'viewer', 'active', $4, $5, $6)`,
				memID, org, u.ID, extPtr, active, now)
		case err != nil:
			return err
		case curStatus != "removed":
			return &SCIMErrorError{Status: 409, SCIMType: "uniqueness", Detail: "A user with this userName already exists in this organization."}
		default:
			_, err = tx.Exec(ctx, `UPDATE deedglass.memberships
			    SET status = 'active', role = 'viewer', scim_external_id = $3, scim_active = $4, removed_at = NULL, joined_at = COALESCE(joined_at, $5)
			    WHERE org_id = $1 AND id = $2`, org, memID, extPtr, active, now)
		}
		if err != nil {
			if store.SQLState(err) == store.CodeUniqueViolation {
				return &SCIMErrorError{Status: 409, SCIMType: "uniqueness", Detail: "Duplicate userName or externalId."}
			}
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE deedglass.users
		    SET status = CASE WHEN status = 'invited' THEN 'active' ELSE status END,
		        display_name = COALESCE($2, display_name),
		        updated_at = $3
		    WHERE id = $1 AND status <> 'disabled'`, u.ID, dnPtr, now); err != nil {
			return err
		}
		data := map[string]any{
			"scim_token":   tokID.String(),
			"user":         u.ID.String(),
			"role":         string(RoleViewer),
			"active":       active,
			"email_digest": hashDigestHex(email),
		}
		if extPtr != nil {
			data["external_id_digest"] = hashDigestHex(*extPtr)
		}
		if _, err := s.recordAdmin(ctx, tx, ledger.AdminEvent{
			Action: ledger.AdminSCIMUserProvisioned,
			Actor:  scimActor(),
			Target: &deed.Ref{Type: "membership", ID: memID.String()},
			Data:   data,
		}); err != nil {
			return err
		}
		row, err := store.GetSCIMUser(ctx, tx, org, u.ID)
		if err != nil {
			return err
		}
		out = scimUserFromRow(s.baseURL(), row)
		return nil
	})
	return out, err
}

// UpdateSCIMUser applies attribute/active mutations inside one transaction, killing sessions and
// bumping replica caches whenever active becomes false.
func (s *Service) UpdateSCIMUser(ctx context.Context, org ids.OrgID, tokID ids.SCIMTokenID, rawUserID string, in SCIMUserWriteInput) (SCIMUser, error) {
	uid, err := ids.Parse[ids.UserKind](rawUserID)
	if err != nil {
		return SCIMUser{}, &SCIMErrorError{Status: 404, Detail: "User not found."}
	}
	var out SCIMUser
	err = s.orgTxNotify(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		now := s.now().UTC()
		orgName, err := lockOrg(ctx, tx, org)
		if err != nil {
			return err
		}
		var (
			memID      ids.MembershipID
			role       string
			curStatus  string
			curActive  bool
			curExtID   *string
			curEmail   string
			userStatus string
		)
		err = tx.QueryRow(ctx, `SELECT m.id, m.role, m.status, m.scim_active, m.scim_external_id, u.email, u.status
		    FROM deedglass.memberships AS m
		    JOIN deedglass.users AS u ON u.id = m.user_id
		    WHERE m.org_id = $1 AND m.user_id = $2 FOR UPDATE OF m`, org, uid).
			Scan(&memID, &role, &curStatus, &curActive, &curExtID, &curEmail, &userStatus)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && curStatus == "removed") {
			return &SCIMErrorError{Status: 404, Detail: "User not found."}
		}
		if err != nil {
			return err
		}
		if in.UserName != "" {
			norm, err := NormalizeEmail(in.UserName)
			if err != nil {
				return &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "userName must be a valid email address."}
			}
			if norm != curEmail {
				return &SCIMErrorError{Status: 409, SCIMType: "mutability", Detail: "Changing userName on an existing account is not permitted; provision a new user instead."}
			}
		}

		newActive := curActive
		if in.Active != nil {
			newActive = *in.Active
		}
		if curActive && !newActive && role == string(RoleOwner) && curStatus == "active" {
			owners, err := activeOwners(ctx, tx)
			if err != nil {
				return err
			}
			if owners <= 1 {
				return &SCIMErrorError{Status: 409, SCIMType: "mutability", Detail: fmt.Sprintf("%s needs at least one active owner. Make another member an owner first.", orgName)}
			}
		}

		newExt := curExtID
		if in.ExternalID != nil {
			trimmed := strings.TrimSpace(*in.ExternalID)
			if trimmed == "" {
				newExt = nil
			} else {
				if utf8.RuneCountInString(trimmed) > SCIMMaxExtIDLen || strings.ContainsFunc(trimmed, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
					return &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "externalId is invalid or exceeds 256 characters."}
				}
				newExt = &trimmed
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE deedglass.memberships SET scim_external_id = $3, scim_active = $4 WHERE org_id = $1 AND id = $2`,
			org, memID, newExt, newActive); err != nil {
			if store.SQLState(err) == store.CodeUniqueViolation {
				return &SCIMErrorError{Status: 409, SCIMType: "uniqueness", Detail: "Another user in this organization already holds that externalId."}
			}
			return err
		}
		if in.DisplayName != nil {
			dn := strings.TrimSpace(*in.DisplayName)
			if utf8.RuneCountInString(dn) > SCIMMaxDisplayName || strings.ContainsFunc(dn, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
				return &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "displayName is invalid or exceeds 120 characters."}
			}
			if _, err := tx.Exec(ctx, `UPDATE deedglass.users SET display_name = NULLIF($2, ''), updated_at = $3 WHERE id = $1`, uid, dn, now); err != nil {
				return err
			}
		}

		action := ledger.AdminSCIMUserUpdated
		deactivated := curActive && !newActive
		if deactivated {
			action = ledger.AdminSCIMUserDeprovisioned
			if _, err := tx.Exec(ctx, `DELETE FROM deedglass.sessions WHERE org_id = $1 AND user_id = $2`, org, uid); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE deedglass.login_tokens SET voided_at = $2 WHERE user_id = $1 AND used_at IS NULL AND voided_at IS NULL`, uid, now); err != nil {
				return err
			}
		}
		if _, err := s.recordAdmin(ctx, tx, ledger.AdminEvent{
			Action: action,
			Actor:  scimActor(),
			Target: &deed.Ref{Type: "membership", ID: memID.String()},
			Data: map[string]any{
				"scim_token": tokID.String(),
				"user":       uid.String(),
				"active":     newActive,
			},
		}); err != nil {
			return err
		}
		if deactivated {
			if err := s.notify(ctx, tx, identityMsg{V: 1, T: "member", Org: org.String(), ID: memID.String(), S: "scim_deprovisioned"}); err != nil {
				return err
			}
		}
		row, err := store.GetSCIMUser(ctx, tx, org, uid)
		if err != nil {
			return err
		}
		out = scimUserFromRow(s.baseURL(), row)
		return nil
	})
	if err != nil {
		if store.SQLState(err) == store.CodeLastOwner {
			return SCIMUser{}, &SCIMErrorError{Status: 409, SCIMType: "mutability", Detail: "This org must keep at least one active owner."}
		}
		return SCIMUser{}, err
	}
	return out, nil
}

// DeprovisionSCIMUser handles DELETE /scim/v2/Users/{id}, removing membership access and killing sessions atomically.
func (s *Service) DeprovisionSCIMUser(ctx context.Context, org ids.OrgID, tokID ids.SCIMTokenID, rawUserID string) error {
	uid, err := ids.Parse[ids.UserKind](rawUserID)
	if err != nil {
		return &SCIMErrorError{Status: 404, Detail: "User not found."}
	}
	err = s.orgTxNotify(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		now := s.now().UTC()
		orgName, err := lockOrg(ctx, tx, org)
		if err != nil {
			return err
		}
		var (
			memID     ids.MembershipID
			role      string
			curStatus string
			curActive bool
		)
		err = tx.QueryRow(ctx, `SELECT id, role, status, scim_active FROM deedglass.memberships
		    WHERE org_id = $1 AND user_id = $2 FOR UPDATE`, org, uid).Scan(&memID, &role, &curStatus, &curActive)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && curStatus == "removed") {
			return &SCIMErrorError{Status: 404, Detail: "User not found."}
		}
		if err != nil {
			return err
		}
		if role == string(RoleOwner) && curStatus == "active" && curActive {
			owners, err := activeOwners(ctx, tx)
			if err != nil {
				return err
			}
			if owners <= 1 {
				return &SCIMErrorError{Status: 409, SCIMType: "mutability", Detail: fmt.Sprintf("%s needs at least one active owner. Make another member an owner first.", orgName)}
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE deedglass.memberships SET status = 'removed', removed_at = $3, scim_active = false
		    WHERE org_id = $1 AND id = $2`, org, memID, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM deedglass.sessions WHERE org_id = $1 AND user_id = $2`, org, uid); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE deedglass.login_tokens SET voided_at = $2 WHERE user_id = $1 AND used_at IS NULL AND voided_at IS NULL`, uid, now); err != nil {
			return err
		}
		if _, err := s.recordAdmin(ctx, tx, ledger.AdminEvent{
			Action: ledger.AdminSCIMUserDeprovisioned,
			Actor:  scimActor(),
			Target: &deed.Ref{Type: "membership", ID: memID.String()},
			Data: map[string]any{
				"scim_token": tokID.String(),
				"user":       uid.String(),
				"removed":    true,
			},
		}); err != nil {
			return err
		}
		return s.notify(ctx, tx, identityMsg{V: 1, T: "member", Org: org.String(), ID: memID.String(), S: "scim_deprovisioned"})
	})
	if store.SQLState(err) == store.CodeLastOwner {
		return &SCIMErrorError{Status: 409, SCIMType: "mutability", Detail: "This org must keep at least one active owner."}
	}
	return err
}
