package connector

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode"
)

// ToolLevels is the levels a tool reaches: L0 always; L1 when it is read back (a native L1
// sentence or a ReadBack spec). Postgres adds L2 itself.
func ToolLevels(t ToolSpec) []string {
	if t.SideEffect != SideEffectRead && (t.L1 != "" || t.ReadBack != nil) {
		return []string{"L0", "L1"}
	}
	return []string{"L0"}
}

// ToolTitle turns a tool name into a title: "create_refund" → "Create refund".
func ToolTitle(name string) string {
	s := strings.ReplaceAll(name, "_", " ")
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// CatalogTools is the catalog form of a type's fixed tools, qualified with typ.
func CatalogTools(typ string, specs []ToolSpec) []ToolInfo {
	out := make([]ToolInfo, 0, len(specs))
	for _, t := range specs {
		if t.Internal {
			continue
		}
		rb := ""
		if t.SideEffect != SideEffectRead {
			rb = t.L1
		}
		out = append(out, ToolInfo{Object: "tool", Name: typ + "." + t.Name, Title: ToolTitle(t.Name), Description: t.Description,
			SideEffect: t.SideEffect, Idempotent: t.Idempotent, Levels: ToolLevels(t), ReadBack: rb, RequiresScope: t.RequiresScope,
			InputSchema: t.InputSchema})
	}
	return out
}

// PropSchema describes one property in a closed JSON Schema object for tool inputs.
type PropSchema struct {
	Type        string      `json:"type"`
	Pattern     string      `json:"pattern,omitempty"`
	Minimum     int         `json:"minimum,omitempty"`
	Maximum     int         `json:"maximum,omitempty"`
	MaxLength   int         `json:"maxLength,omitempty"`
	Items       *PropSchema `json:"items,omitempty"`
	Description string      `json:"description,omitempty"`
}

// ToolObjectSchema marshals a closed object JSON Schema while preserving struct field order and
// unescaped characters such as angle brackets inside descriptions.
func ToolObjectSchema(req []string, hasRequired bool, props any) json.RawMessage {
	type closedObject struct {
		Type                 string    `json:"type"`
		AdditionalProperties bool      `json:"additionalProperties"`
		Required             *[]string `json:"required,omitempty"`
		Properties           any       `json:"properties"`
	}
	var r *[]string
	if hasRequired {
		s := req
		if s == nil {
			s = []string{}
		}
		r = &s
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(closedObject{
		Type:                 "object",
		AdditionalProperties: false,
		Required:             r,
		Properties:           props,
	})
	return json.RawMessage(bytes.TrimSpace(b.Bytes()))
}
