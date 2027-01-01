package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/deedglass/deedglass/internal/weekly"
)

func TestFaultsS04NoDatabaseHint(t *testing.T) {
	home := t.TempDir()
	env := map[string]string{
		"NO_COLOR":          "1",
		"HOME":              home,
		"DEEDGLASS_APP_DIR": home,
	}
	for _, args := range [][]string{
		{"keys", "list"},
		{"lockdown", "status"},
		{"report"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			r := cli(t, env, false, args...)
			if r.code != 1 {
				t.Fatalf("code = %d, want 1\nstdout=%s\nstderr=%s", r.code, r.stdout, r.stderr)
			}
			if !strings.Contains(r.stderr, "DEEDGLASS_DATABASE_URL") {
				t.Fatalf("expected DEEDGLASS_DATABASE_URL in stderr: %q", r.stderr)
			}
			if !strings.Contains(r.stderr, "deedglass init") || !strings.Contains(r.stderr, "deedglass app") {
				t.Fatalf("expected stack discovery hint in stderr: %q", r.stderr)
			}

			jargs := append([]string{"--json"}, args...)
			jr := cli(t, env, false, jargs...)
			if jr.code != 1 || jr.stdout != "" {
				t.Fatalf("--json code=%d stdout=%q stderr=%q", jr.code, jr.stdout, jr.stderr)
			}
			var obj map[string]any
			if err := json.Unmarshal([]byte(jr.stderr), &obj); err != nil {
				t.Fatalf("--json stderr not valid JSON (%v): %q", err, jr.stderr)
			}
		})
	}
}

func TestFaultsS04ReportWeekCurrent(t *testing.T) {
	savedNow := reportNow
	savedVals := reportValues
	t.Cleanup(func() {
		reportNow = savedNow
		reportValues = savedVals
	})
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	reportNow = func() time.Time { return now }
	reportValues = struct {
		week, month, format, out, as, brand string
		exclude                             string
		allClients                          bool
	}{week: "current"}

	p, err := reportPeriod(time.UTC, false)
	if err != nil {
		t.Fatalf("reportPeriod(current): %v", err)
	}
	want := weekly.WeekOf(now, time.UTC)
	if p.Key != want.Key || !p.From.Equal(want.From) || !p.To.Equal(want.To) {
		t.Fatalf("got %+v, want %+v", p, want)
	}
}

func TestFaultsS04ActUnknownToolAndInvalidAPIKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer dg_test_valid" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"type":"authentication_error","code":"invalid_api_key","message":"The API key isn't valid. Check that you copied all of it (it starts with dg_live_ or dg_test_), or create a new one in Console › Agents (or Settings › API keys for org admin keys).","param":null,"request_id":"req_badkey","doc_url":"https://docs.deedglass.com/errors/invalid_api_key"}}`)
			return
		}
		if r.URL.RequestURI() == "/v1/actions" && strings.Contains(string(func() []byte { b, _ := io.ReadAll(r.Body); return b }()), "fallback.tool") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","code":"tool_unknown","message":"No tool named \"fallback.tool\". Tools look like \"connector.tool\", for example \"fake.echo\".","param":"tool","request_id":"req_unk2","doc_url":"https://docs.deedglass.com/errors/tool_unknown"}}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","code":"tool_unknown","message":"No tool named \"nope.tool\". Tools look like \"connector.tool\", for example \"fake.echo\".","param":"tool","request_id":"req_unk","doc_url":"https://docs.deedglass.com/errors/tool_unknown","action":{"object":"action","id":"act_01k633s0x9h4m2z7c1v8b3n5q6","org":"org_01k6h7kp6msmzrhdzwtcr3jnkp","agent":{"id":"agt_01k633rrmh3bcz2p39gg4vp46q","name":"bot"},"tool":"nope.tool","mode":"gateway","status":"denied","decision":{"outcome":"deny","source":"builtin","rule_id":"tool_unknown","code":"tool_unknown","message":"No tool named \"nope.tool\". Tools look like \"connector.tool\", for example \"fake.echo\"."}}}}`)
	}))
	defer srv.Close()

	// F11: act unknown tool shows clear Next guidance (with action payload and fallback apiErr).
	r := cli(t, map[string]string{"NO_COLOR": "1", "DEEDGLASS_SERVER": srv.URL, "DEEDGLASS_API_KEY": "dg_test_valid"}, false, "act", "nope.tool")
	if r.code != 1 {
		t.Fatalf("unknown tool code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, `No tool named "nope.tool"`) || !strings.Contains(r.stdout, "Next: check the tool name, or add it to the connector's tool list.") {
		t.Fatalf("unknown tool stdout missing guidance: stdout=%q stderr=%q", r.stdout, r.stderr)
	}
	fb := cli(t, map[string]string{"NO_COLOR": "1", "DEEDGLASS_SERVER": srv.URL, "DEEDGLASS_API_KEY": "dg_test_valid"}, false, "act", "fallback.tool")
	if fb.code != 1 || !strings.Contains(fb.stderr, `No tool named "fallback.tool"`) || !strings.Contains(fb.stderr, "Check the tool name, or add it to the connector's tool list.") {
		t.Fatalf("fallback tool_unknown code=%d stderr=%q", fb.code, fb.stderr)
	}

	// F12: act invalid API key exits 3 (ExitNotAuthed) with key prefix & Console guidance in text & JSON.
	for _, args := range [][]string{{"act", "fake.echo"}, {"--json", "act", "fake.echo"}} {
		bad := cli(t, map[string]string{"NO_COLOR": "1", "DEEDGLASS_SERVER": srv.URL, "DEEDGLASS_API_KEY": "dg_test_wrong"}, false, args...)
		if bad.code != ExitNotAuthed {
			t.Fatalf("%v code=%d, want %d; stderr=%q", args, bad.code, ExitNotAuthed, bad.stderr)
		}
		if !strings.Contains(bad.stderr, "dg_live_") || !strings.Contains(bad.stderr, "Console › Agents") || !strings.Contains(bad.stderr, "Settings › API keys") {
			t.Fatalf("%v stderr missing key recovery guidance: %q", args, bad.stderr)
		}
	}
}
