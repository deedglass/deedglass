package identity

import (
	"encoding/json"
	"net/http"

	"github.com/deedglass/deedglass/internal/httpx"
)

type scimGroupPayload struct {
	Schemas     []string        `json:"schemas"`
	DisplayName string          `json:"displayName"`
	ExternalID  *string         `json:"externalId"`
	Members     []scimMemberRef `json:"members"`
}

type scimGroupPatchPayload struct {
	Schemas    []string           `json:"schemas"`
	Operations []SCIMGroupPatchOp `json:"Operations"`
}

func (s *Service) handleSCIMListGroups(w http.ResponseWriter, r *http.Request) error {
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
		f, ferr := ParseSCIMGroupFilter(rawFilter)
		if ferr != nil {
			writeSCIMError(w, http.StatusBadRequest, "invalidFilter", ferr.Error())
			return nil
		}
		filter = &f
	}
	groups, total, err := s.ListSCIMGroups(r.Context(), p.OrgID, filter, startIndex, count)
	if err != nil {
		return writeSCIMErr(w, err)
	}
	if groups == nil {
		groups = []SCIMGroup{}
	}
	return writeSCIMJSON(w, http.StatusOK, map[string]any{
		"schemas":      []string{scimListSchema},
		"totalResults": total,
		"itemsPerPage": len(groups),
		"startIndex":   startIndex,
		"Resources":    groups,
	})
}

func (s *Service) handleSCIMCreateGroup(w http.ResponseWriter, r *http.Request) error {
	p, err := scimPrincipal(r)
	if err != nil {
		return err
	}
	var body scimGroupPayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", "Malformed JSON in SCIM Group request body.")
		return nil
	}
	memberIDs, err := dedupMemberIDs(body.Members)
	if err != nil {
		return writeSCIMErr(w, err)
	}
	g, err := s.CreateSCIMGroup(r.Context(), p.OrgID, p.SCIMTokenID, SCIMGroupWriteInput{
		DisplayName: body.DisplayName,
		ExternalID:  body.ExternalID,
		Members:     memberIDs,
	})
	if err != nil {
		return writeSCIMErr(w, err)
	}
	return writeSCIMJSON(w, http.StatusCreated, g)
}

func (s *Service) handleSCIMGetGroup(w http.ResponseWriter, r *http.Request) error {
	p, err := scimPrincipal(r)
	if err != nil {
		return err
	}
	g, err := s.GetSCIMGroup(r.Context(), p.OrgID, r.PathValue("id"))
	if err != nil {
		return writeSCIMErr(w, err)
	}
	return writeSCIMJSON(w, http.StatusOK, g)
}

func (s *Service) handleSCIMReplaceGroup(w http.ResponseWriter, r *http.Request) error {
	p, err := scimPrincipal(r)
	if err != nil {
		return err
	}
	var body scimGroupPayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", "Malformed JSON in SCIM Group PUT request.")
		return nil
	}
	memberIDs, err := dedupMemberIDs(body.Members)
	if err != nil {
		return writeSCIMErr(w, err)
	}
	g, err := s.ReplaceSCIMGroup(r.Context(), p.OrgID, p.SCIMTokenID, r.PathValue("id"), SCIMGroupWriteInput{
		DisplayName: body.DisplayName,
		ExternalID:  body.ExternalID,
		Members:     memberIDs,
	})
	if err != nil {
		return writeSCIMErr(w, err)
	}
	return writeSCIMJSON(w, http.StatusOK, g)
}

func (s *Service) handleSCIMPatchGroup(w http.ResponseWriter, r *http.Request) error {
	p, err := scimPrincipal(r)
	if err != nil {
		return err
	}
	var body scimGroupPatchPayload
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", "Malformed SCIM PatchOp request body.")
		return nil
	}
	g, err := s.PatchSCIMGroup(r.Context(), p.OrgID, p.SCIMTokenID, r.PathValue("id"), body.Operations)
	if err != nil {
		return writeSCIMErr(w, err)
	}
	return writeSCIMJSON(w, http.StatusOK, g)
}

func (s *Service) handleSCIMDeleteGroup(w http.ResponseWriter, r *http.Request) error {
	p, err := scimPrincipal(r)
	if err != nil {
		return err
	}
	if err := s.DeleteSCIMGroup(r.Context(), p.OrgID, p.SCIMTokenID, r.PathValue("id")); err != nil {
		return writeSCIMErr(w, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

var _ = httpx.SCIMToken
