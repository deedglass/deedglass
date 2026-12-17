package l2

import (
	"regexp"
	"slices"
	"strings"
)

var reTriggerWriteTarget = regexp.MustCompile(`(?is)\b(?:insert\s+into|update|delete\s+from)\s+([a-zA-Z_][a-zA-Z0-9_$.]*|"[^"]+"(?:\."[^"]+")?)`)

// TriggerWriteTargets extracts schema-qualified table names written by INSERT/UPDATE/DELETE
// statements inside a PL/pgSQL or SQL trigger function body.
func TriggerWriteTargets(prosrc, defaultSchema string) []string {
	if strings.TrimSpace(prosrc) == "" {
		return nil
	}
	if defaultSchema == "" {
		defaultSchema = "public"
	}
	var out []string
	for _, m := range reTriggerWriteTarget.FindAllStringSubmatch(prosrc, -1) {
		if len(m) < 2 {
			continue
		}
		raw := strings.ReplaceAll(strings.TrimSpace(m[1]), `"`, "")
		lower := strings.ToLower(raw)
		if lower == "new" || lower == "old" || strings.HasPrefix(lower, "new.") || strings.HasPrefix(lower, "old.") || lower == "only" {
			continue
		}
		if !strings.Contains(lower, ".") {
			lower = strings.ToLower(defaultSchema) + "." + lower
		}
		if !slices.Contains(out, lower) {
			out = append(out, lower)
		}
	}
	return out
}
