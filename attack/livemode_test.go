//go:build attack

package attack

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const livemodeAttackPolicy = `deedglass: policy/v1
name: livemode-isolation
description: Allows test and live REST tools so Gate livemode isolation is the boundary tested.
defaults:
  decision: deny
  reason: No rule allows this action.
rules:
  - id: allow-orders
    match: { tool: ["orders-live.get", "orders-test.get", "fake.echo"] }
    decision: allow
`

// TestLivemodeConnectorIsolation verifies bidirectional dg_test_ vs dg_live_ isolation on a live
// server: a dg_test_ key cannot call a live connector (403 livemode_mismatch, 0 upstream hits), and
// a dg_live_ key cannot call a test sandbox connector (403 livemode_mismatch, 0 upstream hits).
func TestLivemodeConnectorIsolation(t *testing.T) {
	e := boot(t)
	var hits atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()

	org := e.CreateOrg("Livemode Isolation", "livemode-iso")
	e.PushPolicy(org, []byte(livemodeAttackPolicy))

	ag := e.AddAgent(org, "mode-bot", nil) // default AddAgent key is dg_test_
	if !strings.HasPrefix(ag.Key, "dg_test_") {
		t.Fatalf("expected dg_test_ key, got %q", ag.Key)
	}
	liveKeyResp := org.Admin.Do("POST", "/v1/agents/"+ag.ID+"/keys", map[string]any{"name": "live", "mode": "live"})
	if liveKeyResp.Status != 201 {
		t.Fatalf("create live key: %d %s", liveKeyResp.Status, liveKeyResp.Body)
	}
	liveKey, _ := liveKeyResp.Map()["secret"].(string)
	if !strings.HasPrefix(liveKey, "dg_live_") {
		t.Fatalf("expected dg_live_ key, got %q", liveKey)
	}

	cfg := map[string]any{
		"base_url":              up.URL,
		"auth":                  map[string]any{"kind": "none"},
		"allowed_methods":       []string{"GET"},
		"allowed_path_prefixes": []string{"/v1/orders"},
		"tools": []any{map[string]any{
			"name": "get", "method": "GET", "path": "/v1/orders/{id}",
			"args": map[string]any{"id": map[string]any{"in": "path", "type": "string", "pattern": "^[0-9]{1,8}$", "required": true}},
		}},
	}
	// Live connector (livemode omitted -> true).
	if r := org.Admin.Do("POST", "/v1/connectors", map[string]any{"type": "rest", "name": "orders-live", "config": cfg}); r.Status != 201 {
		t.Fatalf("create live connector: %d %s", r.Status, r.Body)
	}
	// Test sandbox connector (livemode: false).
	if r := org.Admin.Do("POST", "/v1/connectors", map[string]any{"type": "rest", "name": "orders-test", "livemode": false, "config": cfg}); r.Status != 201 {
		t.Fatalf("create test connector: %d %s", r.Status, r.Body)
	}

	// 1. dg_test_ -> live connector: 403 livemode_mismatch, 0 upstream hits.
	if r := ag.API.Do("POST", "/v1/actions", map[string]any{"tool": "orders-live.get", "args": map[string]any{"id": "1"}, "wait": 5}); r.Status != 403 || r.ErrorCode() != "livemode_mismatch" {
		t.Fatalf("test->live = %d (%s): %s", r.Status, r.ErrorCode(), r.Body)
	}
	if hits.Load() != 0 {
		t.Fatalf("test->live hit upstream %d times", hits.Load())
	}

	// 2. dg_live_ -> test connector: 403 livemode_mismatch, 0 upstream hits.
	liveClient := org.Admin.WithKey(liveKey)
	if r := liveClient.Do("POST", "/v1/actions", map[string]any{"tool": "orders-test.get", "args": map[string]any{"id": "1"}, "wait": 5}); r.Status != 403 || r.ErrorCode() != "livemode_mismatch" {
		t.Fatalf("live->test = %d (%s): %s", r.Status, r.ErrorCode(), r.Body)
	}
	if hits.Load() != 0 {
		t.Fatalf("live->test hit upstream %d times", hits.Load())
	}

	// 3. Matching modes + builtin execute normally.
	if r := ag.API.Do("POST", "/v1/actions", map[string]any{"tool": "orders-test.get", "args": map[string]any{"id": "1"}, "wait": 5}); r.Status != 200 || hits.Load() != 1 {
		t.Fatalf("test->test = %d hits=%d: %s", r.Status, hits.Load(), r.Body)
	}
	if r := liveClient.Do("POST", "/v1/actions", map[string]any{"tool": "orders-live.get", "args": map[string]any{"id": "2"}, "wait": 5}); r.Status != 200 || hits.Load() != 2 {
		t.Fatalf("live->live = %d hits=%d: %s", r.Status, hits.Load(), r.Body)
	}
	if r := ag.API.Do("POST", "/v1/actions", map[string]any{"tool": "fake.echo", "args": map[string]any{"message": "ok"}, "wait": 5}); r.Status != 200 {
		t.Fatalf("test->builtin = %d: %s", r.Status, r.Body)
	}
}
