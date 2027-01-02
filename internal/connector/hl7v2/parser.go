// Package hl7v2 implements a bounded pure-Go HL7 v2 ER7 structural parser, mandatory PHI/clinical
// segment scrubber using per-org salted HMAC-SHA256 digests, and administrative routing header
// extraction for Gate policy decisions (HC-P17).
package hl7v2

import (
	"bytes"
	"errors"
	"strings"
)

// MaxMsgBytes caps a single ER7 message payload at 1 MiB.
const MaxMsgBytes = 1 << 20

const (
	ErrCodeInvalidHL7v2    = "invalid_hl7v2"
	ErrCodePayloadTooLarge = "payload_too_large"
)

var (
	errInvalidHL7v2    = errors.New(ErrCodeInvalidHL7v2 + ": malformed HL7 v2 ER7 message")
	errPayloadTooLarge = errors.New(ErrCodePayloadTooLarge + ": HL7 v2 message exceeds 1 MiB limit")
)

// Delimiters defines the five single-byte delimiters read from MSH-1 and MSH-2.
type Delimiters struct {
	Field        byte
	Component    byte
	Repetition   byte
	Escape       byte
	Subcomponent byte
}

// Segment holds one parsed HL7 v2 ER7 segment and its field slices split by Delimiters.Field.
// Note that on MSH, Fields[1] is MSH-2 (encoding characters) and Fields[N-1] is MSH-N for N>=2.
type Segment struct {
	Name   string
	Fields []string
}

// MSHHeader stores administrative routing headers from MSH only.
type MSHHeader struct {
	SendingApp   string
	SendingFac   string
	ReceivingApp string
	ReceivingFac string
	Type         string
	Trigger      string
	ControlID    string
}

// PV1Header stores non-identifying administrative visit location metadata.
type PV1Header struct {
	PatientClass string
	Ward         string
}

// ORCHeader stores administrative order control routing metadata.
type ORCHeader struct {
	Control     string
	PlacerOrder string
	FillerOrder string
}

// Message is the parsed structural ER7 representation.
type Message struct {
	RawLen   int
	Delims   Delimiters
	MSH      MSHHeader
	PV1      PV1Header
	ORC      ORCHeader
	Segments []Segment
}

// ParseER7 parses raw HL7 v2 ER7 bytes strictly, enforcing size limits, MSH magic prefix, pairwise
// distinct ASCII delimiters, no NUL bytes, and exact MSH-1/MSH-2 off-by-one field indexing.
// Returned errors never quote payload contents.
func ParseER7(raw []byte) (*Message, error) {
	if len(raw) == 0 {
		return nil, errInvalidHL7v2
	}
	if len(raw) > MaxMsgBytes {
		return nil, errPayloadTooLarge
	}
	if bytes.IndexByte(raw, 0) >= 0 {
		return nil, errInvalidHL7v2
	}
	if len(raw) < 8 || string(raw[:3]) != "MSH" {
		return nil, errInvalidHL7v2
	}
	fieldSep := raw[3]
	if !isDelimiterByte(fieldSep) {
		return nil, errInvalidHL7v2
	}

	// Split segments on \r\n, \r, or \n without reading past MaxMsgBytes.
	lines := splitSegments(string(raw))
	if len(lines) == 0 {
		return nil, errInvalidHL7v2
	}
	mshLine := lines[0]
	if !strings.HasPrefix(mshLine, "MSH") || len(mshLine) < 8 {
		return nil, errInvalidHL7v2
	}

	mshParts := strings.Split(mshLine, string(fieldSep))
	if len(mshParts) < 2 {
		return nil, errInvalidHL7v2
	}
	enc := mshParts[1]
	if len(enc) < 4 || len(enc) > 5 {
		return nil, errInvalidHL7v2
	}
	seen := map[byte]bool{fieldSep: true}
	for i := 0; i < len(enc); i++ {
		b := enc[i]
		if !isDelimiterByte(b) || seen[b] {
			return nil, errInvalidHL7v2
		}
		seen[b] = true
	}

	delims := Delimiters{
		Field:      fieldSep,
		Component:  enc[0],
		Repetition: enc[1],
		Escape:     enc[2],
	}
	if len(enc) >= 4 {
		delims.Subcomponent = enc[3]
	}

	msg := &Message{
		RawLen: len(raw),
		Delims: delims,
	}

	// MSH uses 1-based offset -1 because MSH-1 itself is the separator at byte 3.
	compSep := string(delims.Component)
	msg.MSH = MSHHeader{
		SendingApp:   firstComp(sliceGet(mshParts, 2), compSep),
		SendingFac:   firstComp(sliceGet(mshParts, 3), compSep),
		ReceivingApp: firstComp(sliceGet(mshParts, 4), compSep),
		ReceivingFac: firstComp(sliceGet(mshParts, 5), compSep),
		ControlID:    strings.TrimSpace(sliceGet(mshParts, 9)),
	}
	msgType := sliceGet(mshParts, 8)
	if msgType != "" {
		parts := strings.Split(msgType, compSep)
		msg.MSH.Type = strings.TrimSpace(sliceGet(parts, 0))
		msg.MSH.Trigger = strings.TrimSpace(sliceGet(parts, 1))
	}
	msg.Segments = append(msg.Segments, Segment{Name: "MSH", Fields: mshParts})

	for _, line := range lines[1:] {
		parts := strings.Split(line, string(fieldSep))
		name := parts[0]
		if !isSegmentName(name) {
			return nil, errInvalidHL7v2
		}
		if name == "PV1" && msg.PV1 == (PV1Header{}) {
			msg.PV1 = PV1Header{
				PatientClass: firstComp(sliceGet(parts, 2), compSep),
				Ward:         firstComp(sliceGet(parts, 3), compSep),
			}
		}
		if name == "ORC" && msg.ORC == (ORCHeader{}) {
			msg.ORC = ORCHeader{
				Control:     strings.TrimSpace(sliceGet(parts, 1)),
				PlacerOrder: firstComp(sliceGet(parts, 2), compSep),
				FillerOrder: firstComp(sliceGet(parts, 3), compSep),
			}
		}
		msg.Segments = append(msg.Segments, Segment{Name: name, Fields: parts})
	}
	return msg, nil
}

func splitSegments(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\r")
	s = strings.ReplaceAll(s, "\n", "\r")
	rawParts := strings.Split(s, "\r")
	out := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func isDelimiterByte(b byte) bool {
	if b < 0x21 || b > 0x7e {
		return false
	}
	if (b >= '0' && b <= '9') || (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') {
		return false
	}
	return true
}

func isSegmentName(s string) bool {
	if len(s) != 3 {
		return false
	}
	if s[0] < 'A' || s[0] > 'Z' {
		return false
	}
	for i := 1; i < 3; i++ {
		c := s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

func sliceGet(ss []string, idx int) string {
	if idx < 0 || idx >= len(ss) {
		return ""
	}
	return ss[idx]
}

func firstComp(val, compSep string) string {
	if val == "" {
		return ""
	}
	if c, _, ok := strings.Cut(val, compSep); ok {
		return strings.TrimSpace(c)
	}
	return strings.TrimSpace(val)
}
