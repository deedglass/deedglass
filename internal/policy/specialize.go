package policy

import (
	"fmt"
	"strings"

	"github.com/deedglass/deedglass/internal/deed"
)

// SpecializedPolicy applies Ershov mixed computation (partial evaluation) to a Compiled policy
// for a fixed connector type and tool name, pruning rules and budgets that can never match.
type SpecializedPolicy struct {
	Base          *Compiled
	ConnectorType string
	Tool          string
	ActiveRules   []Rule
	ActiveBudgets []Budget
	PrunedRules   int
	PrunedBudgets int
	ResidualHash  string
}

func globsMatchAny(globs []Glob, val string) bool {
	if len(globs) == 0 {
		return true
	}
	for _, g := range globs {
		if g.Match(val) {
			return true
		}
	}
	return false
}

// Specialize statically narrows c to the rules and budgets reachable for (connectorType, toolName).
func Specialize(c *Compiled, connectorType, toolName string) *SpecializedPolicy {
	if c == nil {
		return nil
	}
	sp := &SpecializedPolicy{
		Base:          c,
		ConnectorType: connectorType,
		Tool:          toolName,
	}
	var sig strings.Builder
	sig.WriteString(c.VersionHash)
	sig.WriteByte('|')
	sig.WriteString(connectorType)
	sig.WriteByte('|')
	sig.WriteString(toolName)

	for _, r := range c.Rules {
		if globsMatchAny(r.Match.ConnectorType, connectorType) && globsMatchAny(r.Match.Tool, toolName) {
			sp.ActiveRules = append(sp.ActiveRules, r)
			sig.WriteString("|R:")
			sig.WriteString(r.ID)
		} else {
			sp.PrunedRules++
		}
	}
	for _, b := range c.Budgets {
		if globsMatchAny(b.Match.ConnectorType, connectorType) && globsMatchAny(b.Match.Tool, toolName) {
			sp.ActiveBudgets = append(sp.ActiveBudgets, b)
			sig.WriteString("|B:")
			sig.WriteString(b.ID)
		} else {
			sp.PrunedBudgets++
		}
	}
	sp.ResidualHash = deed.Digest([]byte(fmt.Sprintf("%s", sig.String())))
	return sp
}
