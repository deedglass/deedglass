package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBenchCLI(t *testing.T) {
	r := cli(t, nil, false, "--json", "bench", "--rows", "256", "--rules", "16")
	if r.code != ExitOK {
		t.Fatalf("expected ExitOK, got %d stderr=%s", r.code, r.stderr)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
		t.Fatalf("invalid json: %v (%s)", err, r.stdout)
	}
	if out["object"] != "bench_report" || out["rules_pruned"] != float64(15) {
		t.Fatalf("unexpected bench_report: %#v", out)
	}

	rText := cli(t, nil, false, "bench", "--rows", "128", "--rules", "8")
	if rText.code != ExitOK || !strings.Contains(rText.stdout, "Ershov specialization") {
		t.Fatalf("unexpected text output: code=%d out=%s", rText.code, rText.stdout)
	}
}
