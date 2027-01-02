package hl7v2

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/deedglass/deedglass/internal/connector"
	"github.com/deedglass/deedglass/internal/phimode"
	"github.com/deedglass/deedglass/internal/policy"
	"github.com/deedglass/deedglass/internal/store"
)

func TestHL7v2GatePolicyAndPHISaltZeroCanaryLeak(t *testing.T) {
	msg := strings.Join([]string{
		`MSH|^~\&|MIRTH_ADT|MCODS_DENTAL|HIS_CORE|KMC_MAIN|20270102140000||ADT^A01|CTL-9912|P|2.5`,
		`PID|||999001234||Prabhakaran^Arjun||19990101|M|||123 Manipal Way||+919999999999`,
		`PV1||I|WARD-3B^02^01||||DOC123^Rao^Santhosha`,
		`ORC|NW|ORD-778|FIL-889`,
		`OBX|1|NM|GLU||412-canarya||||||F`,
		`NTE|1||Canary clinical diagnosis note`,
	}, "\r")

	salt := bytes.Repeat([]byte{0x9a}, 32)
	c := New(Options{PHISalt: salt})
	argsRaw, _ := json.Marshal(map[string]string{"message": msg})
	specs, err := c.Tools(context.Background(), nil)
	if err != nil || len(specs) != 1 {
		t.Fatalf("Tools = %v, %v", specs, err)
	}

	// 1. Enrich extracts ONLY administrative HL7 v2 headers for CEL evaluation.
	enrMap, err := c.Enrich(context.Background(), nil, specs[0], argsRaw)
	if err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	facts, ok := enrMap["hl7v2"].(policy.HL7v2Facts)
	if !ok || !facts.Enriched {
		t.Fatalf("missing HL7v2Facts in enrich: %#v", enrMap)
	}

	// 2. Compile and evaluate HC-P17 CEL rule against administrative fields.
	polYAML := []byte(`
deedglass: policy/v1
name: test-hl7v2
defaults:
  decision: deny
  reason: denied
rules:
  - id: allow-adt-admit-ward
    match: { connector_type: hl7v2 }
    when: request.hl7v2.enriched && request.hl7v2.msh.type == "ADT" && request.hl7v2.msh.trigger == "A01" && request.hl7v2.msh.sending_app == "MIRTH_ADT" && request.hl7v2.pv1.ward == "WARD-3B"
    decision: allow
`)
	p, diags := policy.Compile(polYAML, policy.Options{})
	if p == nil {
		t.Fatalf("policy.Compile failed: %v", diags)
	}
	dec := policy.Evaluate(context.Background(), p, policy.Input{
		Tool: policy.ToolInput{ToolFacts: policy.ToolFacts{Name: "hl7v2.route", Connector: "hl7v2", ConnectorType: "hl7v2", SideEffect: "write"}},
		Request: policy.RequestFacts{
			Mode:  "gateway",
			HL7v2: facts,
		},
		Time: time.Date(2027, 1, 2, 14, 0, 0, 0, time.UTC),
	}, policy.EvalOptions{})
	if dec.Outcome != policy.Allow || dec.RuleID != "allow-adt-admit-ward" {
		t.Fatalf("unexpected decision: %+v", dec)
	}

	// 3. Execute tool call and minimize action record with per-org salt (PHIKeep + ProjectWithSalt).
	res, err := c.Execute(context.Background(), nil, connector.Call{Tool: specs[0], Args: argsRaw})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	keep := c.PHIKeep(nil, specs[0])
	minRec, err := phimode.ProjectWithSalt(store.PHIPending{
		Request: json.RawMessage(`{"tool":"hl7v2.route","args":` + string(argsRaw) + `}`),
		Result:  res.Output,
	}, keep, salt)
	if err != nil {
		t.Fatalf("ProjectWithSalt: %v", err)
	}

	factsJSON, _ := json.Marshal(facts)
	combined := string(factsJSON) + "\n" + string(res.Output) + "\n" + string(minRec.Request) + "\n" + string(minRec.Result)
	for _, canary := range []string{"999001234", "Prabhakaran", "Arjun", "19990101", "123 Manipal Way", "+919999999999", "Santhosha", "412-canarya", "Canary clinical diagnosis note"} {
		if strings.Contains(combined, canary) {
			t.Fatalf("PHI canary %q leaked into Gate/deed JSON:\n%s", canary, combined)
		}
	}
}
