package main

import (
	"context"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/deedglass/deedglass/internal/policy"
	"github.com/deedglass/deedglass/internal/witness/l2"
)

var benchValues struct {
	rows, rules int
}

func benchFlags(fs *flag.FlagSet) {
	v := &benchValues
	*v = struct{ rows, rules int }{rows: 10000, rules: 64}
	fs.IntVar(&v.rows, "rows", 10000, "rows to compare in the Four-Russians bitblock WAL diff")
	fs.IntVar(&v.rules, "rules", 64, "synthetic policy rules to prune via Ershov specialization")
}

func runBench(ctx context.Context, e *Env, args []string) error {
	_ = ctx
	v := benchValues
	if len(args) > 0 {
		return usageErr(fmt.Errorf("deedglass bench takes no arguments (got %q)", args[0]), "Run deedglass bench --rows 10000 --rules 64.")
	}
	if v.rows < 1 {
		v.rows = 10000
	}
	if v.rules < 1 {
		v.rules = 64
	}

	var pb strings.Builder
	pb.WriteString("deedglass: policy/v1\nname: bench\ndefaults:\n  decision: deny\n  reason: default deny\nrules:\n")
	for i := range v.rules {
		ct, tool := "postgres", fmt.Sprintf("pg.table_%d", i)
		if i == 0 {
			ct, tool = "fhir", "ehr.Observation.create"
		}
		fmt.Fprintf(&pb, "  - id: r-%d\n    match:\n      connector_type: %s\n      tool: %s\n    decision: allow\n", i, ct, tool)
	}
	compiled, diags := policy.Compile([]byte(pb.String()), policy.Options{})
	if len(diags) > 0 {
		return fmt.Errorf("policy compile failed: %s", diags[0].Message)
	}

	t0 := time.Now()
	const evalIters = 1000
	sp := policy.Specialize(compiled, "fhir", "ehr.Observation.create")
	for range evalIters {
		_ = policy.Specialize(compiled, "fhir", "ehr.Observation.create")
	}
	ershovNS := time.Since(t0).Nanoseconds() / evalIters

	exp := l2.NewBitBlockIndex(v.rows)
	obs := l2.NewBitBlockIndex(v.rows)
	for i := 0; i < v.rows; i += 2 {
		exp.Set(i)
		obs.Set(i)
	}
	if v.rows > 1 {
		obs.Set(1)
	}

	t1 := time.Now()
	const diffIters = 200
	var unexp, missed, matched int
	for range diffIters {
		unexp, missed, matched = l2.DiffBitBlocks(exp, obs)
	}
	diffNS := time.Since(t1).Nanoseconds() / diffIters

	report := map[string]any{
		"object":           "bench_report",
		"rules_total":      v.rules,
		"rules_active":     len(sp.ActiveRules),
		"rules_pruned":     sp.PrunedRules,
		"ershov_ns_per_op": ershovNS,
		"rows_total":       v.rows,
		"bitblock_ns":      diffNS,
		"unexpected_rows":  unexp,
		"missed_rows":      missed,
		"matched_rows":     matched,
		"residual_hash":    sp.ResidualHash,
	}
	if e.Globals.JSON {
		return writeJSON(e, report)
	}
	fmt.Fprintf(e.Stdout, "Deedglass Bench (offline · zero network)\n")
	fmt.Fprintf(e.Stdout, "  Ershov specialization : %d -> %d active rules (%d pruned) in %d ns/op\n", v.rules, len(sp.ActiveRules), sp.PrunedRules, ershovNS)
	fmt.Fprintf(e.Stdout, "  Four-Russians bitblock: %d rows diffed in %d ns/op (unexpected=%d missed=%d matched=%d)\n", v.rows, diffNS, unexp, missed, matched)
	return nil
}
