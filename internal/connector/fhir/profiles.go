package fhir

import (
	"slices"
	"strings"
)

// Supported EHR vendor profile names (Config.Profile). Omitting Profile preserves "" in JSON and
// behaves identically to ProfileGeneric at runtime.
const (
	ProfileGeneric      = "generic"
	ProfileMedplum      = "medplum"
	ProfileHAPI         = "hapi"
	ProfileEpic         = "epic"
	ProfileOracleHealth = "oracle_health"
	ProfileMeditech     = "meditech"
	ProfileABDM         = "abdm"
)

// SupportedProfiles lists every accepted Config.Profile value in schema order.
var SupportedProfiles = []string{
	ProfileGeneric,
	ProfileMedplum,
	ProfileHAPI,
	ProfileEpic,
	ProfileOracleHealth,
	ProfileMeditech,
	ProfileABDM,
}

// DefaultProtectedFields are core clinical and billing identifiers whose values must never be
// normalized away by any EHR vendor profile.
var DefaultProtectedFields = []string{
	"resourceType",
	"code",
	"medicationCodeableConcept",
	"status",
	"intent",
	"identifier",
	"subject",
	"patient",
	"requester",
	"payor",
}

// ProfileSpec captures a vendor profile's L2 capability ceiling and L1 server-enrichment tolerance.
type ProfileSpec struct {
	Name                   string
	SupportsL2             bool
	MaxWitnessLevel        string // "proven_l2_max" or "checked_l1_max"
	ExpectedWitnessServer  string // empty unless locked to a specific open-source DB mapping
	AllowsNarrativeRewrite bool   // server updates or replaces top-level narrative text.*
	AllowsServerMeta       bool   // server appends extra meta.profile / meta.tag / meta.security entries
	AllowsReferenceDisplay bool   // server resolves Reference.display strings when omitted by the caller
	AllowsVendorExtensions bool   // server adds vendor extension[] items not sent by the caller
	AllowsServerContained  bool   // server materializes contained[] entries when omitted by the caller
	ProtectedFields        []string
}

var profileSpecs = map[string]ProfileSpec{
	ProfileGeneric: {
		Name:            ProfileGeneric,
		SupportsL2:      true,
		MaxWitnessLevel: "proven_l2_max",
		ProtectedFields: DefaultProtectedFields,
	},
	ProfileMedplum: {
		Name:                   ProfileMedplum,
		SupportsL2:             true,
		MaxWitnessLevel:        "proven_l2_max",
		ExpectedWitnessServer:  "medplum",
		AllowsReferenceDisplay: true,
		ProtectedFields:        DefaultProtectedFields,
	},
	ProfileHAPI: {
		Name:                  ProfileHAPI,
		SupportsL2:            true,
		MaxWitnessLevel:       "proven_l2_max",
		ExpectedWitnessServer: "hapi",
		ProtectedFields:       DefaultProtectedFields,
	},
	ProfileEpic: {
		Name:                   ProfileEpic,
		SupportsL2:             false,
		MaxWitnessLevel:        "checked_l1_max",
		AllowsNarrativeRewrite: true,
		AllowsServerMeta:       true,
		AllowsReferenceDisplay: true,
		AllowsVendorExtensions: true,
		AllowsServerContained:  true,
		ProtectedFields:        DefaultProtectedFields,
	},
	ProfileOracleHealth: {
		Name:                   ProfileOracleHealth,
		SupportsL2:             false,
		MaxWitnessLevel:        "checked_l1_max",
		AllowsNarrativeRewrite: true,
		AllowsServerMeta:       true,
		AllowsReferenceDisplay: true,
		AllowsVendorExtensions: true,
		AllowsServerContained:  true,
		ProtectedFields:        DefaultProtectedFields,
	},
	ProfileMeditech: {
		Name:                   ProfileMeditech,
		SupportsL2:             false,
		MaxWitnessLevel:        "checked_l1_max",
		AllowsNarrativeRewrite: true,
		AllowsServerMeta:       true,
		AllowsReferenceDisplay: true,
		AllowsVendorExtensions: true,
		AllowsServerContained:  true,
		ProtectedFields:        DefaultProtectedFields,
	},
	ProfileABDM: {
		Name:                   ProfileABDM,
		SupportsL2:             false,
		MaxWitnessLevel:        "checked_l1_max",
		AllowsNarrativeRewrite: true,
		AllowsServerMeta:       true,
		AllowsReferenceDisplay: true,
		AllowsVendorExtensions: true,
		AllowsServerContained:  true,
		ProtectedFields:        DefaultProtectedFields,
	},
}

// ProfileSpecOf returns the ProfileSpec for name (treating "" as ProfileGeneric) and whether the
// name is supported.
func ProfileSpecOf(name string) (ProfileSpec, bool) {
	if name == "" {
		return profileSpecs[ProfileGeneric], true
	}
	spec, ok := profileSpecs[name]
	return spec, ok
}

func (st *state) profileSpec() ProfileSpec {
	spec, _ := ProfileSpecOf(st.cfg.Profile)
	return spec
}

func isProtectedField(p ProfileSpec, key string) bool {
	return slices.Contains(p.ProtectedFields, key)
}

// normaliseForProfile applies baseline FHIR normalization first and then strips only the explicit
// benign vendor enrichments permitted for p without ever stripping protected clinical/billing keys.
func normaliseForProfile(p ProfileSpec, m, sent map[string]any, servers []string, create bool) {
	normalise(m, sent, servers, create)
	if m == nil {
		return
	}
	if !p.AllowsNarrativeRewrite && !p.AllowsServerMeta && !p.AllowsReferenceDisplay && !p.AllowsVendorExtensions && !p.AllowsServerContained {
		return
	}
	if p.AllowsNarrativeRewrite && !isProtectedField(p, "text") {
		if sent == nil {
			delete(m, "text")
		} else if _, gotText := m["text"].(map[string]any); gotText {
			delete(m, "text")
			delete(sent, "text")
		}
	}
	if p.AllowsServerContained && sent != nil && sent["contained"] == nil && !isProtectedField(p, "contained") {
		delete(m, "contained")
	}
	if p.AllowsServerMeta && sent != nil {
		normaliseVendorMeta(m, sent)
	}
	if sent != nil && (p.AllowsReferenceDisplay || p.AllowsVendorExtensions) {
		stripVendorAdditions(p, m, sent)
	}
}

func normaliseVendorMeta(got, sent map[string]any) {
	gotMeta, _ := got["meta"].(map[string]any)
	if gotMeta == nil {
		return
	}
	var sentMeta map[string]any
	if sent != nil {
		sentMeta, _ = sent["meta"].(map[string]any)
	}
	for _, k := range []string{"profile", "tag", "security"} {
		list, _ := gotMeta[k].([]any)
		if len(list) == 0 {
			continue
		}
		if sentMeta == nil || sentMeta[k] == nil {
			delete(gotMeta, k)
			continue
		}
		var keep []any
		for _, e := range list {
			if containsJSON(sentMeta[k], e) {
				keep = append(keep, e)
			}
		}
		if len(keep) == 0 {
			delete(gotMeta, k)
		} else {
			gotMeta[k] = keep
		}
	}
	if len(gotMeta) == 0 {
		delete(got, "meta")
	}
}

func stripVendorAdditions(p ProfileSpec, gotVal, sentVal any) {
	gm, gok := gotVal.(map[string]any)
	sm, sok := sentVal.(map[string]any)
	if gok && sok {
		if p.AllowsReferenceDisplay && !isProtectedField(p, "display") {
			if _, hasRef := gm["reference"]; hasRef {
				if _, sentHasDisplay := sm["display"]; !sentHasDisplay {
					delete(gm, "display")
				}
			}
		}
		if p.AllowsVendorExtensions && !isProtectedField(p, "extension") {
			stripVendorExtensionSlice(gm, sm, "extension")
			stripVendorExtensionSlice(gm, sm, "modifierExtension")
		}
		for k, sv := range sm {
			if gv, ok := gm[k]; ok {
				stripVendorAdditions(p, gv, sv)
			}
		}
		return
	}
	gs, gIsArr := gotVal.([]any)
	ss, sIsArr := sentVal.([]any)
	if gIsArr && sIsArr {
		for i := 0; i < len(gs) && i < len(ss); i++ {
			stripVendorAdditions(p, gs[i], ss[i])
		}
	}
}

func stripVendorExtensionSlice(gm, sm map[string]any, key string) {
	gotExt, ok := gm[key].([]any)
	if !ok {
		return
	}
	sentExt, hasSent := sm[key]
	if !hasSent || sentExt == nil {
		delete(gm, key)
		return
	}
	var keep []any
	for _, item := range gotExt {
		if containsJSON(sentExt, item) {
			keep = append(keep, item)
		}
	}
	gm[key] = keep
}

// validateWitnessProfile enforces checked_l1_max for closed managed EHRs and checks open-source DB
// pairing for HAPI and Medplum.
func validateWitnessProfile(profile string, w *Witness, add func(param, format string, a ...any)) {
	if profile == "" || !w.Enabled {
		return
	}
	spec, ok := ProfileSpecOf(profile)
	if !ok {
		return
	}
	if !spec.SupportsL2 {
		add("config.witness.enabled", "profile %s is %s (closed managed database; Proven L2 WAL witness is unsupported).", profile, strings.ToLower(spec.MaxWitnessLevel))
		return
	}
	if spec.ExpectedWitnessServer != "" && w.Server != "" && w.Server != spec.ExpectedWitnessServer {
		add("config.witness.server", "profile %s requires witness.server %q when witness.enabled is true.", profile, spec.ExpectedWitnessServer)
	}
}
