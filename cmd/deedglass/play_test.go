package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func splitPOSIXArgs(t *testing.T, cmd string) []string {
	t.Helper()
	var args []string
	var cur strings.Builder
	inTok := false
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		switch {
		case c == ' ' || c == '\t':
			if inTok {
				args = append(args, cur.String())
				cur.Reset()
				inTok = false
			}
		case c == '\'':
			inTok = true
			i++
			for i < len(cmd) && cmd[i] != '\'' {
				cur.WriteByte(cmd[i])
				i++
			}
		case c == '\\' && i+1 < len(cmd):
			inTok = true
			i++
			cur.WriteByte(cmd[i])
		default:
			inTok = true
			cur.WriteByte(c)
		}
	}
	if inTok {
		args = append(args, cur.String())
	}
	return args
}

func TestPlayPrintPolicyAndEvaluateParity(t *testing.T) {
	polRes := cli(t, nil, false, "play", "--print-policy")
	if polRes.code != 0 || !strings.Contains(polRes.stdout, "name: acme-demo") {
		t.Fatalf("play --print-policy: %d\n%s\n%s", polRes.code, polRes.stdout, polRes.stderr)
	}
	polPath := filepath.Join(t.TempDir(), "acme-demo.yaml")
	if err := os.WriteFile(polPath, []byte(polRes.stdout), 0o600); err != nil {
		t.Fatal(err)
	}

	j := cli(t, nil, false, "--json", "play", "--fast")
	if j.code != 0 {
		t.Fatalf("--json play: %d\n%s", j.code, j.stderr)
	}
	var res struct {
		Decisions map[string]struct {
			Outcome  string `json:"decision"`
			Rule     string `json:"rule_id"`
			Evaluate string `json:"evaluate"`
		} `json:"decisions"`
	}
	if err := json.Unmarshal([]byte(j.stdout), &res); err != nil {
		t.Fatalf("%v\n%s", err, j.stdout)
	}
	for k, d := range res.Decisions {
		if !strings.HasPrefix(d.Evaluate, "deedglass policy evaluate ") {
			t.Fatalf("%s evaluate missing: %q", k, d.Evaluate)
		}
		argv := splitPOSIXArgs(t, strings.TrimPrefix(d.Evaluate, "deedglass "))
		for idx := range argv {
			if argv[idx] == "acme-demo.yaml" {
				argv[idx] = polPath
			}
		}
		argv = append(argv, "--json")
		er := cli(t, nil, false, argv...)
		if er.code != 0 {
			t.Fatalf("%s evaluate CLI failed (%v): %d\n%s\n%s", k, argv, er.code, er.stdout, er.stderr)
		}
		var ev struct {
			Decision string `json:"decision"`
			RuleID   string `json:"rule_id"`
		}
		if err := json.Unmarshal([]byte(er.stdout), &ev); err != nil {
			t.Fatalf("%s decode: %v\n%s", k, err, er.stdout)
		}
		if ev.Decision != d.Outcome || ev.RuleID != d.Rule {
			t.Errorf("%s mismatch: play=(%s, %s), evaluate=(%s, %s)", k, d.Outcome, d.Rule, ev.Decision, ev.RuleID)
		}
	}
}
