package hl7v2

import (
	"context"
	"encoding/json"

	"github.com/deedglass/deedglass/internal/connector"
	"github.com/deedglass/deedglass/internal/phi"
	"github.com/deedglass/deedglass/internal/policy"
)

// Type is the HL7 v2 Gate adapter connector type name.
const Type = "hl7v2"

// Options configures a Gate-compatible HL7 v2 connector bridge.
type Options struct {
	PHISalt []byte
}

// Connector provides Gate enrichment and fail-closed PHI projection for HL7 v2 ER7 messages.
type Connector struct {
	salt []byte
}

// New returns an HL7 v2 connector bound to the caller's per-org PHI salt.
func New(o Options) *Connector {
	return &Connector{salt: append([]byte(nil), o.PHISalt...)}
}

func (c *Connector) Type() string { return Type }

func routeSpecs() []connector.ToolSpec {
	return []connector.ToolSpec{{
		Name:        "route",
		Description: "Evaluate administrative HL7 v2 ER7 headers while hashing PID and clinical segments before storage.",
		SideEffect:  connector.SideEffectWrite,
		InputSchema: json.RawMessage(`{"type":"object","required":["message"],"properties":{"message":{"type":"string","maxLength":1048576}}}`),
	}}
}

func (c *Connector) Info() connector.TypeInfo {
	return connector.TypeInfo{
		Object:      "connector_type",
		Type:        Type,
		Title:       "HL7 v2",
		Description: "Bounded HL7 v2 ER7 administrative routing gate with mandatory salted PHI scrubbing (HC-P17).",
		Summary:     "Evaluates administrative HL7 v2 headers (MSH, PV1, ORC) while hashing patient and clinical fields before storage.",
		Status:      "beta",
		Levels:      []string{"L0"},
		Tools:       connector.CatalogTools(Type, routeSpecs()),
	}
}

func (c *Connector) Validate(_ context.Context, _ connector.Env, raw json.RawMessage) (json.RawMessage, []connector.FieldError) {
	if len(raw) == 0 {
		return json.RawMessage(`{}`), nil
	}
	return raw, nil
}

func (c *Connector) Tools(_ context.Context, _ *connector.Instance) ([]connector.ToolSpec, error) {
	return routeSpecs(), nil
}

func (c *Connector) Execute(_ context.Context, _ *connector.Instance, call connector.Call) (connector.Result, error) {
	var args struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(call.Args, &args); err != nil || args.Message == "" {
		return connector.Result{}, connector.ErrValidation("args.message", "must be a non-empty HL7 v2 ER7 message")
	}
	res, err := ScrubAndExtract([]byte(args.Message), c.salt)
	if err != nil {
		return connector.Result{}, &connector.Error{
			Kind:         connector.KindInvalidRequest,
			Code:         ErrCodeInvalidHL7v2,
			AgentMessage: "The HL7 v2 message failed validation or PHI salt requirements; nothing was routed.",
			Err:          err,
		}
	}
	out, _ := json.Marshal(map[string]any{
		"status":         "routed",
		"msh_type":       res.Facts.MSH.Type,
		"msh_trigger":    res.Facts.MSH.Trigger,
		"control_id":     res.Facts.MSH.ControlID,
		"message_digest": res.MessageDigest,
	})
	return connector.Result{
		Output: out,
		Meta: map[string]any{
			"msh_type":    res.Facts.MSH.Type,
			"msh_trigger": res.Facts.MSH.Trigger,
			"segments":    res.Facts.Segments,
		},
	}, nil
}

func (c *Connector) Test(context.Context, *connector.Instance) (connector.TestReport, error) {
	status := connector.CheckPass
	detail := "org PHI salt configured"
	if len(c.salt) < phi.MinSaltBytes {
		status = connector.CheckFail
		detail = "org PHI salt missing or shorter than 16 bytes"
	}
	return connector.TestReport{
		Checks: []connector.Check{{ID: "phi_salt", Title: "phi_salt", Status: status, Detail: detail}},
	}, nil
}

// Enrich extracts strictly administrative HL7 v2 routing headers after salted scrubbing.
func (c *Connector) Enrich(_ context.Context, _ *connector.Instance, _ connector.ToolSpec, raw json.RawMessage) (map[string]any, error) {
	var args struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.Message == "" {
		return map[string]any{"hl7v2": policy.HL7v2Facts{}}, nil
	}
	res, err := ScrubAndExtract([]byte(args.Message), c.salt)
	if err != nil {
		return map[string]any{"hl7v2": policy.HL7v2Facts{}}, nil
	}
	return map[string]any{"hl7v2": res.Facts}, nil
}

// PHIKeep retains only non-identifying structural headers and hashes the raw ER7 payload cleanly.
func (c *Connector) PHIKeep(*connector.Instance, connector.ToolSpec) connector.PHIKeep {
	return connector.PHIKeep{
		Args:   nil,
		Result: []string{"status", "msh_type", "msh_trigger", "control_id", "message_digest"},
	}
}
