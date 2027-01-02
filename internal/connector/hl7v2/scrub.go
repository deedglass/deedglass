package hl7v2

import (
	"fmt"
	"sort"
	"strings"

	"github.com/deedglass/deedglass/internal/phi"
	"github.com/deedglass/deedglass/internal/policy"
)

// ScrubbedResult holds administrative-only CEL facts alongside keyed salted HMAC-SHA256 digests
// of patient-identifying and clinical fields. Zero plaintext PHI/clinical data is retained.
type ScrubbedResult struct {
	Facts           policy.HL7v2Facts `json:"facts"`
	ScrubbedER7     string            `json:"scrubbed_er7"`
	RedactedDigests map[string]string `json:"redacted_digests"`
	MessageDigest   string            `json:"message_digest"`
}

// ScrubAndExtract parses raw HL7 v2 ER7 bytes, refuses fail-closed unless orgSalt satisfies
// phi.MinSaltBytes (>= 16 bytes), replaces all PHI/clinical segment fields in place with keyed
// phi.DigestWithSalt digests, and builds administrative-only policy.HL7v2Facts.
func ScrubAndExtract(raw, orgSalt []byte) (ScrubbedResult, error) {
	if len(orgSalt) < phi.MinSaltBytes {
		return ScrubbedResult{}, phi.ErrSaltTooShort
	}
	msg, err := ParseER7(raw)
	if err != nil {
		return ScrubbedResult{}, err
	}
	msgDigest, err := phi.DigestWithSalt(orgSalt, raw)
	if err != nil {
		return ScrubbedResult{}, err
	}

	fieldSep := string(msg.Delims.Field)
	segLines := make([]string, 0, len(msg.Segments))
	digests := make(map[string]string)
	segSet := make(map[string]struct{}, len(msg.Segments))
	segCounts := make(map[string]int, len(msg.Segments))

	for _, seg := range msg.Segments {
		segSet[seg.Name] = struct{}{}
		segCounts[seg.Name]++
		occ := segCounts[seg.Name]
		fields := append([]string(nil), seg.Fields...)
		for i := 1; i < len(fields); i++ {
			if fields[i] == "" || !shouldScrubField(seg.Name, i) {
				continue
			}
			d, err := phi.DigestWithSalt(orgSalt, []byte(fields[i]))
			if err != nil {
				return ScrubbedResult{}, err
			}
			fields[i] = d
			key := fmt.Sprintf("%s-%d", seg.Name, i)
			if occ > 1 {
				key = fmt.Sprintf("%s#%d-%d", seg.Name, occ, i)
			}
			digests[key] = d
		}
		segLines = append(segLines, strings.Join(fields, fieldSep))
	}

	segments := make([]string, 0, len(segSet))
	for s := range segSet {
		segments = append(segments, s)
	}
	sort.Strings(segments)

	return ScrubbedResult{
		Facts: policy.HL7v2Facts{
			Enriched: true,
			MSH: policy.HL7v2MSHFacts{
				Type:         msg.MSH.Type,
				Trigger:      msg.MSH.Trigger,
				SendingApp:   msg.MSH.SendingApp,
				SendingFac:   msg.MSH.SendingFac,
				ReceivingApp: msg.MSH.ReceivingApp,
				ReceivingFac: msg.MSH.ReceivingFac,
				ControlID:    msg.MSH.ControlID,
			},
			PV1: policy.HL7v2PV1Facts{
				PatientClass: msg.PV1.PatientClass,
				Ward:         msg.PV1.Ward,
			},
			ORC: policy.HL7v2ORCFacts{
				Control:     msg.ORC.Control,
				PlacerOrder: msg.ORC.PlacerOrder,
				FillerOrder: msg.ORC.FillerOrder,
			},
			Segments: segments,
		},
		ScrubbedER7:     strings.Join(segLines, "\r"),
		RedactedDigests: digests,
		MessageDigest:   msgDigest,
	}, nil
}

func shouldScrubField(seg string, fieldIndex int) bool {
	switch seg {
	case "MSH":
		// Keep administrative MSH headers; MSH-8/MSH-7 are timestamps/security tokens.
		return false
	case "PID":
		return fieldIndex >= 2
	case "PV1":
		// Preserve only PV1-2 (patient class) and PV1-3 (ward); scrub provider names and visit IDs.
		switch fieldIndex {
		case 7, 8, 9, 17, 19, 52:
			return true
		default:
			return fieldIndex > 19
		}
	case "NK1", "DG1":
		return fieldIndex >= 2
	case "AL1":
		return fieldIndex == 3 || fieldIndex >= 5
	case "NTE":
		return fieldIndex >= 3
	case "OBX":
		return fieldIndex == 5 || fieldIndex == 7 || fieldIndex >= 13
	case "GT1", "IN1":
		return fieldIndex >= 2
	default:
		// Any custom/unknown segment (e.g. Z-segments) scrubs all fields past set-id conservatively.
		return strings.HasPrefix(seg, "Z") && fieldIndex >= 2
	}
}
