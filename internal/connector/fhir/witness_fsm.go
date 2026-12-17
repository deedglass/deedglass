package fhir

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/deedglass/deedglass/internal/connector"
	"github.com/deedglass/deedglass/internal/connector/saas"
)

const (
	// ReasonVersionJump indicates meta.versionId skipped at least one intermediate version (09-lost-update).
	ReasonVersionJump = "fhir_lost_update_version_jump"
	// ReasonDanglingReference indicates a stored reference points to a missing FHIR resource (13-dangling-reference).
	ReasonDanglingReference = "fhir_dangling_reference"
	// ReasonDuplicateCreate indicates multiple resources share the created resource's identifier (16-retry-duplicate).
	ReasonDuplicateCreate = "fhir_duplicate_create"
)

// WitnessState represents a Glushkov NFA state bitmask for FHIR mutation verification.
type WitnessState uint64

const (
	StateInit WitnessState = 1 << iota
	StatePreRead
	StateMutated
	StateVerified
	StateLostUpdate
	StateDanglingRef
)

// WitnessEvent labels deterministic transitions in the Glushkov witness state machine.
type WitnessEvent uint8

const (
	EventPreRead WitnessEvent = iota
	EventWriteCommitted
	EventReadBackMatch
	EventVersionJump
	EventDanglingRef
)

// WitnessFSM tracks valid post-write verification transitions using bitmask NFA steps.
type WitnessFSM struct {
	State WitnessState
}

// NewWitnessFSM returns a Glushkov witness state machine initialized at StateInit.
func NewWitnessFSM() *WitnessFSM {
	return &WitnessFSM{State: StateInit}
}

// Step advances the Glushkov state bitmask for ev and returns the active state mask.
func (w *WitnessFSM) Step(ev WitnessEvent) WitnessState {
	var next WitnessState
	if w.State&StateInit != 0 && ev == EventPreRead {
		next |= StatePreRead
	}
	if w.State&(StateInit|StatePreRead) != 0 && ev == EventWriteCommitted {
		next |= StateMutated
	}
	if w.State&StateMutated != 0 {
		switch ev {
		case EventReadBackMatch:
			next |= StateVerified
		case EventVersionJump:
			next |= StateLostUpdate
		case EventDanglingRef:
			next |= StateDanglingRef
		}
	}
	if next != 0 {
		w.State = next
	}
	return w.State
}

// VerifyVersionContinuity detects concurrent overwrites (09-lost-update) when a client read
// readVersion earlier and the server-assigned newVersion jumped over an intermediate version.
func VerifyVersionContinuity(readVersion, newVersion string) *connector.L1Finding {
	rStr, nStr := strings.TrimSpace(readVersion), strings.TrimSpace(newVersion)
	if rStr == "" || nStr == "" {
		return nil
	}
	rNum, errR := strconv.ParseInt(rStr, 10, 64)
	nNum, errN := strconv.ParseInt(nStr, 10, 64)
	if errR != nil || errN != nil {
		return nil
	}
	if nNum > rNum+1 {
		return &connector.L1Finding{
			Field:    "meta.versionId",
			Expected: fmt.Sprintf("%d (contiguous from read version %d)", rNum+1, rNum),
			Observed: nStr,
			Code:     ReasonVersionJump,
		}
	}
	return nil
}

// VerifyReferenceTargets walks relative FHIR references in got (e.g. "Patient/123") and verifies
// each target exists on the FHIR server, catching 13-dangling-reference when checkReferencesOnWrite is off.
func VerifyReferenceTargets(ctx context.Context, cl *saas.Client, got map[string]any) []connector.L1Finding {
	if cl == nil {
		return nil
	}
	return VerifyReferenceTargetsWith(ctx, got, func(ctx context.Context, ref string) (int, error) {
		typ, id, ok := strings.Cut(ref, "/")
		if !ok {
			return 0, nil
		}
		path, err := saas.Segments(typ, id)
		if err != nil {
			return 0, err
		}
		resp, err := cl.Do(ctx, saas.Request{Path: path, Idempotent: true})
		if resp != nil {
			return resp.Status, err
		}
		return 0, err
	})
}

// VerifyReferenceTargetsWith checks relative FHIR references in got using lookup(ctx, ref) -> HTTP status.
func VerifyReferenceTargetsWith(ctx context.Context, got map[string]any, lookup func(ctx context.Context, ref string) (int, error)) []connector.L1Finding {
	if got == nil || lookup == nil {
		return nil
	}
	var fs []connector.L1Finding
	seen := map[string]bool{}
	collectRefs(got, "", func(field, ref string) {
		if seen[ref] || !isRelativeFHIRRef(ref) {
			return
		}
		seen[ref] = true
		status, err := lookup(ctx, ref)
		if status == 404 || status == 410 || (err != nil && (status == 404 || status == 410)) {
			fs = append(fs, connector.L1Finding{
				Field:    field,
				Expected: "existing " + ref,
				Observed: fmt.Sprintf("%d Not Found", status),
				Code:     ReasonDanglingReference,
			})
		}
	})
	return fs
}

func collectRefs(v any, path string, fn func(field, ref string)) {
	switch x := v.(type) {
	case map[string]any:
		if ref, ok := x["reference"].(string); ok && ref != "" {
			f := "reference"
			if path != "" {
				f = path + ".reference"
			}
			fn(f, ref)
		}
		for k, val := range x {
			if k == "reference" {
				continue
			}
			next := k
			if path != "" {
				next = path + "." + k
			}
			collectRefs(val, next, fn)
		}
	case []any:
		for i, item := range x {
			collectRefs(item, fmt.Sprintf("%s[%d]", path, i), fn)
		}
	}
}

func isRelativeFHIRRef(ref string) bool {
	if strings.Contains(ref, "://") || strings.HasPrefix(ref, "#") || strings.HasPrefix(ref, "urn:") {
		return false
	}
	typ, id, ok := strings.Cut(ref, "/")
	return ok && typ != "" && id != "" && !strings.Contains(id, "/") && reID.MatchString(id)
}

// VerifyCreateUniqueness searches for matching identifiers after a create to detect duplicates
// created across retried requests (16-retry-duplicate).
func VerifyCreateUniqueness(ctx context.Context, cl *saas.Client, resourceType string, got map[string]any) *connector.L1Finding {
	if cl == nil || resourceType == "" || got == nil {
		return nil
	}
	idents, _ := got["identifier"].([]any)
	var queryVal string
	for _, raw := range idents {
		m, _ := raw.(map[string]any)
		val, _ := m["value"].(string)
		if val == "" {
			continue
		}
		sys, _ := m["system"].(string)
		if sys != "" {
			queryVal = sys + "|" + val
		} else {
			queryVal = val
		}
		break
	}
	if queryVal == "" {
		return nil
	}
	path, err := saas.Segments(resourceType)
	if err != nil {
		return nil
	}
	resp, err := cl.Do(ctx, saas.Request{Path: path, Query: url.Values{"identifier": {queryVal}}, Idempotent: true})
	if err != nil || resp == nil || resp.Status != 200 {
		return nil
	}
	var bundle struct {
		ResourceType string `json:"resourceType"`
		Total        *int   `json:"total"`
		Entry        []any  `json:"entry"`
	}
	if json.Unmarshal(resp.Body, &bundle) != nil || bundle.ResourceType != "Bundle" {
		return nil
	}
	count := len(bundle.Entry)
	if bundle.Total != nil && *bundle.Total > count {
		count = *bundle.Total
	}
	if count > 1 {
		return &connector.L1Finding{
			Field:    "identifier",
			Expected: "1 " + resourceType,
			Observed: fmt.Sprintf("%d %s resources sharing identifier", count, resourceType),
			Code:     ReasonDuplicateCreate,
		}
	}
	return nil
}
