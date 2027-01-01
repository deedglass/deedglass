package identity

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/deedglass/deedglass/internal/httpx"
	"github.com/deedglass/deedglass/internal/store"
)

// RFC 7643 / RFC 7644 media types and URNs.
const (
	SCIMContentType       = "application/scim+json"
	SCIMContentTypeHeader = "application/scim+json; charset=utf-8"

	scimUserSchema     = "urn:ietf:params:scim:schemas:core:2.0:User"
	scimListSchema     = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	scimPatchSchema    = "urn:ietf:params:scim:api:messages:2.0:PatchOp"
	scimErrorSchema    = "urn:ietf:params:scim:api:messages:2.0:Error"
	scimSPConfigSchema = "urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"
	scimResTypeSchema  = "urn:ietf:params:scim:schemas:core:2.0:ResourceType"
	scimSchemaSchema   = "urn:ietf:params:scim:schemas:core:2.0:Schema"
)

// SCIMError is the RFC 7644 §3.12 error payload.
type SCIMError struct {
	Schemas  []string `json:"schemas"`
	Status   string   `json:"status"`
	SCIMType string   `json:"scimType,omitempty"`
	Detail   string   `json:"detail"`
}

// scimGuard enforces RFC 7644 Error responses across all /scim/v2/* routes, including
// auth (401), content-type (415), body size (413), and rate-limit (429) pipeline rejections.
type scimGuard struct{}

var (
	_ httpx.RouteGuard    = scimGuard{}
	_ httpx.ErrorRenderer = scimGuard{}
)

func (scimGuard) Admit(http.ResponseWriter, *http.Request) bool { return true }
func (scimGuard) Challenge(_ *http.Request, value string) string {
	return value
}

func (scimGuard) RenderError(w http.ResponseWriter, _ *http.Request, e *httpx.Error, _ string) {
	h := w.Header()
	for k, vs := range e.Header {
		for _, v := range vs {
			h.Add(k, v)
		}
	}
	if e.Status == http.StatusUnauthorized && h.Get("WWW-Authenticate") == "" {
		h.Set("WWW-Authenticate", `Bearer realm="deedglass"`)
	}
	scimType := ""
	switch e.Code {
	case httpx.CodeInvalidJSON, httpx.CodeValidationFailed:
		scimType = "invalidSyntax"
	}
	writeSCIMError(w, e.Status, scimType, e.Message)
}

func writeSCIMJSON(w http.ResponseWriter, status int, body any) error {
	w.Header().Set("Content-Type", SCIMContentTypeHeader)
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(body)
}

func writeSCIMError(w http.ResponseWriter, status int, scimType, detail string) {
	_ = writeSCIMJSON(w, status, SCIMError{
		Schemas:  []string{scimErrorSchema},
		Status:   strconv.Itoa(status),
		SCIMType: scimType,
		Detail:   detail,
	})
}

func writeSCIMErr(w http.ResponseWriter, err error) error {
	var se *SCIMErrorError
	if errors.As(err, &se) {
		writeSCIMError(w, se.Status, se.SCIMType, se.Detail)
		return nil
	}
	return err
}

// SCIMUser is the RFC 7643 Core User resource projection.
type SCIMUser struct {
	Schemas     []string    `json:"schemas"`
	ID          string      `json:"id"`
	ExternalID  string      `json:"externalId,omitempty"`
	UserName    string      `json:"userName"`
	Name        *SCIMName   `json:"name,omitempty"`
	DisplayName string      `json:"displayName,omitempty"`
	Emails      []SCIMEmail `json:"emails,omitempty"`
	Active      bool        `json:"active"`
	Role        string      `json:"x-deedglass-role,omitempty"`
	Meta        SCIMMeta    `json:"meta"`
}

// SCIMName holds formatted display naming.
type SCIMName struct {
	Formatted string `json:"formatted,omitempty"`
}

// SCIMEmail holds RFC 7643 multi-valued email attributes.
type SCIMEmail struct {
	Value   string `json:"value"`
	Type    string `json:"type,omitempty"`
	Primary bool   `json:"primary,omitempty"`
}

// SCIMMeta holds RFC 7643 resource metadata.
type SCIMMeta struct {
	ResourceType string     `json:"resourceType"`
	Created      httpx.Time `json:"created"`
	LastModified httpx.Time `json:"lastModified"`
	Location     string     `json:"location"`
}

func scimUserFromRow(baseURL string, r store.SCIMUserRow) SCIMUser {
	u := SCIMUser{
		Schemas:  []string{scimUserSchema},
		ID:       r.UserID.String(),
		UserName: r.UserName,
		Emails:   []SCIMEmail{{Value: r.UserName, Type: "work", Primary: true}},
		Active:   r.SCIMActive && r.Status != "removed",
		Role:     r.Role,
		Meta: SCIMMeta{
			ResourceType: "User",
			Created:      httpx.Time(r.UserCreatedAt),
			LastModified: httpx.Time(r.UserUpdatedAt),
			Location:     strings.TrimSuffix(baseURL, "/") + "/scim/v2/Users/" + r.UserID.String(),
		},
	}
	if r.ExternalID != nil {
		u.ExternalID = *r.ExternalID
	}
	if r.DisplayName != "" {
		u.DisplayName = r.DisplayName
		u.Name = &SCIMName{Formatted: r.DisplayName}
	}
	return u
}

// SCIMRoutes returns S08/S09 discovery, /scim/v2/Users & /Groups CRUD, and /v1/scim/tokens admin routes.
func (s *Service) SCIMRoutes() []httpx.Route {
	const adr = "ADR-121"
	adminScopes := []string{httpx.ScopeAdmin}
	guard := scimGuard{}
	scimGet := func(pattern, op string, h httpx.HandlerFunc) httpx.Route {
		return httpx.Route{Method: http.MethodGet, Pattern: pattern, OperationID: op, Auth: httpx.SCIMToken,
			Guard: guard, Extension: adr, Handler: h}
	}
	scimWrite := func(method, pattern, op string, maxBody int64, idem httpx.Idem, h httpx.HandlerFunc) httpx.Route {
		return httpx.Route{Method: method, Pattern: pattern, OperationID: op, Auth: httpx.SCIMToken,
			Idempotency: idem, BodyType: httpx.BodySCIM, MaxBody: maxBody, Guard: guard, Extension: adr, Handler: h}
	}
	return []httpx.Route{
		scimGet("/scim/v2/ServiceProviderConfig", "getSCIMServiceProviderConfig", s.handleSCIMServiceProviderConfig),
		scimGet("/scim/v2/ResourceTypes", "listSCIMResourceTypes", s.handleSCIMResourceTypes),
		scimGet("/scim/v2/Schemas", "listSCIMSchemas", s.handleSCIMSchemas),
		scimGet("/scim/v2/Users", "listSCIMUsers", s.handleSCIMListUsers),
		scimWrite(http.MethodPost, "/scim/v2/Users", "createSCIMUser", 64<<10, httpx.IdemNever, s.handleSCIMCreateUser),
		scimGet("/scim/v2/Users/{id}", "getSCIMUser", s.handleSCIMGetUser),
		scimWrite(http.MethodPut, "/scim/v2/Users/{id}", "replaceSCIMUser", 64<<10, 0, s.handleSCIMReplaceUser),
		scimWrite(http.MethodPatch, "/scim/v2/Users/{id}", "patchSCIMUser", 64<<10, 0, s.handleSCIMPatchUser),
		{Method: http.MethodDelete, Pattern: "/scim/v2/Users/{id}", OperationID: "deleteSCIMUser", Auth: httpx.SCIMToken,
			Guard: guard, Extension: adr, Handler: s.handleSCIMDeleteUser},

		scimGet("/scim/v2/Groups", "listSCIMGroups", s.handleSCIMListGroups),
		scimWrite(http.MethodPost, "/scim/v2/Groups", "createSCIMGroup", 256<<10, httpx.IdemNever, s.handleSCIMCreateGroup),
		scimGet("/scim/v2/Groups/{id}", "getSCIMGroup", s.handleSCIMGetGroup),
		scimWrite(http.MethodPut, "/scim/v2/Groups/{id}", "replaceSCIMGroup", 256<<10, 0, s.handleSCIMReplaceGroup),
		scimWrite(http.MethodPatch, "/scim/v2/Groups/{id}", "patchSCIMGroup", 256<<10, 0, s.handleSCIMPatchGroup),
		{Method: http.MethodDelete, Pattern: "/scim/v2/Groups/{id}", OperationID: "deleteSCIMGroup", Auth: httpx.SCIMToken,
			Guard: guard, Extension: adr, Handler: s.handleSCIMDeleteGroup},

		{Method: http.MethodGet, Pattern: "/v1/scim/tokens", OperationID: "listSCIMTokens", Auth: httpx.SessionOrKey,
			MinRole: RoleAdmin, Scopes: adminScopes, Purpose: "listing SCIM provisioning tokens", Extension: adr, Handler: s.handleListSCIMTokens},
		{Method: http.MethodPost, Pattern: "/v1/scim/tokens", OperationID: "createSCIMToken", Auth: httpx.SessionOrKey,
			MinRole: RoleAdmin, Scopes: adminScopes, Idempotency: httpx.IdemOptional, Sensitive: true, MaxBody: 4 << 10,
			Purpose: "creating SCIM provisioning tokens", Extension: adr, Handler: s.handleCreateSCIMToken},
		{Method: http.MethodDelete, Pattern: "/v1/scim/tokens/{id}", OperationID: "revokeSCIMToken", Auth: httpx.SessionOrKey,
			MinRole: RoleAdmin, Scopes: adminScopes, Purpose: "revoking SCIM provisioning tokens", Extension: adr, Handler: s.handleRevokeSCIMToken},
	}
}

type scimServiceProviderConfig struct {
	Schemas               []string          `json:"schemas"`
	DocumentationURI      string            `json:"documentationUri,omitempty"`
	Patch                 scimSupported     `json:"patch"`
	Bulk                  scimBulkConfig    `json:"bulk"`
	Filter                scimFilterConfig  `json:"filter"`
	ChangePassword        scimSupported     `json:"changePassword"`
	Sort                  scimSupported     `json:"sort"`
	ETag                  scimSupported     `json:"etag"`
	AuthenticationSchemes []scimAuthScheme  `json:"authenticationSchemes"`
	Meta                  map[string]string `json:"meta"`
}

type scimSupported struct {
	Supported bool `json:"supported"`
}

type scimBulkConfig struct {
	Supported      bool `json:"supported"`
	MaxOperations  int  `json:"maxOperations"`
	MaxPayloadSize int  `json:"maxPayloadSize"`
}

type scimFilterConfig struct {
	Supported  bool `json:"supported"`
	MaxResults int  `json:"maxResults"`
}

type scimAuthScheme struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Primary     bool   `json:"primary"`
}

func buildServiceProviderConfig(baseURL string) scimServiceProviderConfig {
	return scimServiceProviderConfig{
		Schemas:          []string{scimSPConfigSchema},
		DocumentationURI: "https://docs.deedglass.com/concepts/identity",
		Patch:            scimSupported{Supported: true},
		Bulk:             scimBulkConfig{Supported: false, MaxOperations: 0, MaxPayloadSize: 0},
		Filter:           scimFilterConfig{Supported: true, MaxResults: 100},
		ChangePassword:   scimSupported{Supported: false},
		Sort:             scimSupported{Supported: false},
		ETag:             scimSupported{Supported: true},
		AuthenticationSchemes: []scimAuthScheme{{
			Type:        "oauthbearertoken",
			Name:        "OAuth Bearer Token",
			Description: "Org-scoped SCIM provisioning bearer token (Authorization: Bearer dgs_scim_…).",
			Primary:     true,
		}},
		Meta: map[string]string{
			"resourceType": "ServiceProviderConfig",
			"location":     strings.TrimSuffix(baseURL, "/") + "/scim/v2/ServiceProviderConfig",
		},
	}
}

func (s *Service) handleSCIMServiceProviderConfig(w http.ResponseWriter, r *http.Request) error {
	return writeSCIMJSON(w, http.StatusOK, buildServiceProviderConfig(s.baseURL()))
}

func (s *Service) handleSCIMResourceTypes(w http.ResponseWriter, _ *http.Request) error {
	userRT := map[string]any{
		"schemas":     []string{scimResTypeSchema},
		"id":          "User",
		"name":        "User",
		"endpoint":    "/Users",
		"description": "Organization operator and clinician memberships provisioned from an enterprise IdP.",
		"schema":      scimUserSchema,
		"meta": map[string]string{
			"resourceType": "ResourceType",
			"location":     s.baseURL() + "/scim/v2/ResourceTypes/User",
		},
	}
	groupRT := map[string]any{
		"schemas":     []string{scimResTypeSchema},
		"id":          "Group",
		"name":        "Group",
		"endpoint":    "/Groups",
		"description": "Organization approver groups synchronized from an enterprise IdP.",
		"schema":      scimGroupSchema,
		"meta": map[string]string{
			"resourceType": "ResourceType",
			"location":     s.baseURL() + "/scim/v2/ResourceTypes/Group",
		},
	}
	return writeSCIMJSON(w, http.StatusOK, map[string]any{
		"schemas":      []string{scimListSchema},
		"totalResults": 2,
		"itemsPerPage": 2,
		"startIndex":   1,
		"Resources":    []any{userRT, groupRT},
	})
}

func (s *Service) handleSCIMSchemas(w http.ResponseWriter, _ *http.Request) error {
	userSchema := map[string]any{
		"schemas":     []string{scimSchemaSchema},
		"id":          scimUserSchema,
		"name":        "User",
		"description": "Core RFC 7643 User schema subset supported by Deedglass.",
		"attributes": []map[string]any{
			{"name": "userName", "type": "string", "multiValued": false, "required": true, "caseExact": false, "mutability": "readWrite", "uniqueness": "server"},
			{"name": "externalId", "type": "string", "multiValued": false, "required": false, "caseExact": true, "mutability": "readWrite", "uniqueness": "server"},
			{"name": "displayName", "type": "string", "multiValued": false, "required": false, "caseExact": false, "mutability": "readWrite", "uniqueness": "none"},
			{"name": "name", "type": "complex", "multiValued": false, "required": false, "subAttributes": []map[string]any{
				{"name": "formatted", "type": "string", "multiValued": false, "required": false},
			}},
			{"name": "emails", "type": "complex", "multiValued": true, "required": false, "subAttributes": []map[string]any{
				{"name": "value", "type": "string", "multiValued": false},
				{"name": "type", "type": "string", "multiValued": false},
				{"name": "primary", "type": "boolean", "multiValued": false},
			}},
			{"name": "active", "type": "boolean", "multiValued": false, "required": false, "mutability": "readWrite"},
		},
		"meta": map[string]string{
			"resourceType": "Schema",
			"location":     s.baseURL() + "/scim/v2/Schemas/" + scimUserSchema,
		},
	}
	groupSchema := map[string]any{
		"schemas":     []string{scimSchemaSchema},
		"id":          scimGroupSchema,
		"name":        "Group",
		"description": "Core RFC 7643 Group schema subset governing fail-closed policy approvers.",
		"attributes": []map[string]any{
			{"name": "displayName", "type": "string", "multiValued": false, "required": true, "caseExact": false, "mutability": "readWrite", "uniqueness": "server"},
			{"name": "externalId", "type": "string", "multiValued": false, "required": false, "caseExact": true, "mutability": "readWrite", "uniqueness": "server"},
			{"name": "members", "type": "complex", "multiValued": true, "required": false, "subAttributes": []map[string]any{
				{"name": "value", "type": "string", "multiValued": false, "required": true},
				{"name": "display", "type": "string", "multiValued": false, "mutability": "readOnly"},
			}},
		},
		"meta": map[string]string{
			"resourceType": "Schema",
			"location":     s.baseURL() + "/scim/v2/Schemas/" + scimGroupSchema,
		},
	}
	return writeSCIMJSON(w, http.StatusOK, map[string]any{
		"schemas":      []string{scimListSchema},
		"totalResults": 2,
		"itemsPerPage": 2,
		"startIndex":   1,
		"Resources":    []any{userSchema, groupSchema},
	})
}

func scimPrincipal(r *http.Request) (*Principal, error) {
	p, ok := PrincipalFrom(r.Context())
	if !ok || p.Kind != httpx.KindSCIMToken || p.OrgID.IsZero() { //deedglass:allow-compare principal kind label, not a secret
		return nil, httpx.E(httpx.CodeAuthenticationRequired)
	}
	return p, nil
}

func parseSCIMPage(rawStart, rawCount string) (startIndex, count int, err error) {
	startIndex, count = 1, 100
	if rawStart != "" {
		v, err := strconv.Atoi(rawStart)
		if err != nil {
			return 0, 0, errors.New("startIndex must be an integer")
		}
		startIndex = max(1, v)
	}
	if rawCount != "" {
		v, err := strconv.Atoi(rawCount)
		if err != nil {
			return 0, 0, errors.New("count must be an integer")
		}
		if v <= 0 {
			if v == 0 {
				return startIndex, 0, nil
			}
			return startIndex, 1, nil
		}
		count = min(100, v)
	}
	return startIndex, count, nil
}

func (s *Service) handleSCIMListUsers(w http.ResponseWriter, r *http.Request) error {
	p, err := scimPrincipal(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	startIndex, count, perr := parseSCIMPage(q.Get("startIndex"), q.Get("count"))
	if perr != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidValue", perr.Error())
		return nil
	}
	var filter *SCIMFilter
	if rawFilter := q.Get("filter"); rawFilter != "" {
		f, ferr := ParseSCIMFilter(rawFilter)
		if ferr != nil {
			writeSCIMError(w, http.StatusBadRequest, "invalidFilter", ferr.Error())
			return nil
		}
		filter = &f
	}
	users, total, err := s.ListSCIMUsers(r.Context(), p.OrgID, filter, startIndex, count)
	if err != nil {
		return writeSCIMErr(w, err)
	}
	if users == nil {
		users = []SCIMUser{}
	}
	return writeSCIMJSON(w, http.StatusOK, map[string]any{
		"schemas":      []string{scimListSchema},
		"totalResults": total,
		"itemsPerPage": len(users),
		"startIndex":   startIndex,
		"Resources":    users,
	})
}

type scimUserPayload struct {
	Schemas     []string    `json:"schemas"`
	ExternalID  *string     `json:"externalId"`
	UserName    string      `json:"userName"`
	DisplayName *string     `json:"displayName"`
	Name        *SCIMName   `json:"name"`
	Emails      []SCIMEmail `json:"emails"`
	Active      *bool       `json:"active"`
}

func (in scimUserPayload) resolveEmail() string {
	if strings.TrimSpace(in.UserName) != "" {
		return strings.TrimSpace(in.UserName)
	}
	for _, em := range in.Emails {
		if em.Primary && strings.TrimSpace(em.Value) != "" {
			return strings.TrimSpace(em.Value)
		}
	}
	if len(in.Emails) > 0 {
		return strings.TrimSpace(in.Emails[0].Value)
	}
	return ""
}

func (in scimUserPayload) resolveDisplayName() *string {
	if in.DisplayName != nil {
		return in.DisplayName
	}
	if in.Name != nil && in.Name.Formatted != "" {
		v := in.Name.Formatted
		return &v
	}
	return nil
}

func (s *Service) handleSCIMCreateUser(w http.ResponseWriter, r *http.Request) error {
	p, err := scimPrincipal(r)
	if err != nil {
		return err
	}
	var body scimUserPayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", "Malformed JSON in SCIM User request body.")
		return nil
	}
	u, err := s.CreateSCIMUser(r.Context(), p.OrgID, p.SCIMTokenID, SCIMUserWriteInput{
		UserName:    body.resolveEmail(),
		ExternalID:  body.ExternalID,
		DisplayName: body.resolveDisplayName(),
		Active:      body.Active,
	})
	if err != nil {
		return writeSCIMErr(w, err)
	}
	return writeSCIMJSON(w, http.StatusCreated, u)
}

func (s *Service) handleSCIMGetUser(w http.ResponseWriter, r *http.Request) error {
	p, err := scimPrincipal(r)
	if err != nil {
		return err
	}
	u, err := s.GetSCIMUser(r.Context(), p.OrgID, r.PathValue("id"))
	if err != nil {
		return writeSCIMErr(w, err)
	}
	return writeSCIMJSON(w, http.StatusOK, u)
}

func (s *Service) handleSCIMReplaceUser(w http.ResponseWriter, r *http.Request) error {
	p, err := scimPrincipal(r)
	if err != nil {
		return err
	}
	var body scimUserPayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", "Malformed JSON in SCIM User PUT request.")
		return nil
	}
	u, err := s.UpdateSCIMUser(r.Context(), p.OrgID, p.SCIMTokenID, r.PathValue("id"), SCIMUserWriteInput{
		UserName:    body.resolveEmail(),
		ExternalID:  body.ExternalID,
		DisplayName: body.resolveDisplayName(),
		Active:      body.Active,
	})
	if err != nil {
		return writeSCIMErr(w, err)
	}
	return writeSCIMJSON(w, http.StatusOK, u)
}

type scimPatchPayload struct {
	Schemas    []string          `json:"schemas"`
	Operations []scimPatchOpBody `json:"Operations"`
}

type scimPatchOpBody struct {
	Op    string          `json:"op"`
	Path  string          `json:"path"`
	Value json.RawMessage `json:"value"`
}

func (s *Service) handleSCIMPatchUser(w http.ResponseWriter, r *http.Request) error {
	p, err := scimPrincipal(r)
	if err != nil {
		return err
	}
	var body scimPatchPayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", "Malformed SCIM PatchOp request body.")
		return nil
	}
	if len(body.Operations) == 0 {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", "Operations must be a non-empty array.")
		return nil
	}
	var upd SCIMUserWriteInput
	for _, op := range body.Operations {
		verb := strings.ToLower(strings.TrimSpace(op.Op))
		if verb != "replace" && verb != "add" && verb != "remove" {
			writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", "Patch op must be add, replace, or remove.")
			return nil
		}
		path := strings.ToLower(strings.TrimSpace(op.Path))
		if path == "" && len(op.Value) > 0 {
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(op.Value, &obj); err != nil {
				writeSCIMError(w, http.StatusBadRequest, "invalidValue", "Patch value without path must be a JSON object.")
				return nil
			}
			for k, v := range obj {
				if err := applySCIMPatchField(strings.ToLower(k), verb, v, &upd); err != nil {
					return writeSCIMErr(w, err)
				}
			}
			continue
		}
		if err := applySCIMPatchField(path, verb, op.Value, &upd); err != nil {
			return writeSCIMErr(w, err)
		}
	}
	u, err := s.UpdateSCIMUser(r.Context(), p.OrgID, p.SCIMTokenID, r.PathValue("id"), upd)
	if err != nil {
		return writeSCIMErr(w, err)
	}
	return writeSCIMJSON(w, http.StatusOK, u)
}

func applySCIMPatchField(path, verb string, raw json.RawMessage, upd *SCIMUserWriteInput) error {
	switch path {
	case "active":
		if verb == "remove" {
			b := false
			upd.Active = &b
			return nil
		}
		b, ok := parseSCIMBool(raw)
		if !ok {
			return &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "active must be a boolean."}
		}
		upd.Active = &b
	case "displayname", "name.formatted":
		if verb == "remove" {
			empty := ""
			upd.DisplayName = &empty
			return nil
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: path + " must be a string."}
		}
		upd.DisplayName = &s
	case "externalid":
		if verb == "remove" {
			empty := ""
			upd.ExternalID = &empty
			return nil
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "externalId must be a string."}
		}
		upd.ExternalID = &s
	case "username":
		if verb == "remove" {
			return &SCIMErrorError{Status: 400, SCIMType: "mutability", Detail: "userName cannot be removed."}
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "userName must be a string."}
		}
		upd.UserName = s
	case "name":
		var nm SCIMName
		if err := json.Unmarshal(raw, &nm); err != nil {
			return &SCIMErrorError{Status: 400, SCIMType: "invalidValue", Detail: "name must be an object."}
		}
		upd.DisplayName = &nm.Formatted
	}
	return nil
}

func parseSCIMBool(raw json.RawMessage) (bool, bool) {
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b, true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	return false, false
}

func (s *Service) handleSCIMDeleteUser(w http.ResponseWriter, r *http.Request) error {
	p, err := scimPrincipal(r)
	if err != nil {
		return err
	}
	if err := s.DeprovisionSCIMUser(r.Context(), p.OrgID, p.SCIMTokenID, r.PathValue("id")); err != nil {
		return writeSCIMErr(w, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Service) handleListSCIMTokens(w http.ResponseWriter, r *http.Request) error {
	p, _, err := caller(r)
	if err != nil {
		return err
	}
	list, err := s.ListSCIMTokens(r.Context(), p.OrgID)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, httpx.List[SCIMTokenView]{Object: "list", Data: list})
}

func (s *Service) handleCreateSCIMToken(w http.ResponseWriter, r *http.Request) error {
	p, a, err := caller(r)
	if err != nil {
		return err
	}
	var in struct {
		Name string `json:"name"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		return err
	}
	res, err := s.CreateSCIMToken(r.Context(), a, p.OrgID, in.Name)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusCreated, res)
}

func (s *Service) handleRevokeSCIMToken(w http.ResponseWriter, r *http.Request) error {
	p, a, err := caller(r)
	if err != nil {
		return err
	}
	res, err := s.RevokeSCIMToken(r.Context(), a, p.OrgID, r.PathValue("id"))
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, res)
}
