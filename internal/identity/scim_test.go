package identity

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/deedglass/deedglass/internal/httpx"
)

func TestSCIMTokenParseAndHash(t *testing.T) {
	full, tok, err := NewSCIMToken()
	if err != nil {
		t.Fatalf("NewSCIMToken: %v", err)
	}
	if len(full) != SCIMTokenLen || !strings.HasPrefix(full, "dgs_scim_") {
		t.Fatalf("unexpected token shape: len=%d val=%q", len(full), full)
	}
	if got := DisplaySCIMPrefix(tok.Prefix); got != "dgs_scim_"+tok.Prefix {
		t.Fatalf("DisplaySCIMPrefix = %q", got)
	}
	if !strings.HasSuffix(tok.Display(), "_••••") {
		t.Fatalf("Display = %q", tok.Display())
	}
	parsed, err := ParseSCIMToken(full)
	if err != nil || parsed.Prefix != tok.Prefix || parsed.Secret != tok.Secret {
		t.Fatalf("ParseSCIMToken(%q) = %+v, %v", full, parsed, err)
	}

	pepper := bytes.Repeat([]byte{7}, 32)
	h1 := HashSCIMToken(pepper, full)
	h2 := HashSCIMToken(pepper, full)
	if h1 != h2 {
		t.Fatal("HashSCIMToken not deterministic")
	}
	otherPepper := bytes.Repeat([]byte{8}, 32)
	if HashSCIMToken(otherPepper, full) == h1 {
		t.Fatal("HashSCIMToken did not mix pepper")
	}

	for _, bad := range []string{
		"",
		full[:len(full)-1],
		full + "a",
		strings.Replace(full, "dgs_scim_", "dg_live_", 1),
		strings.Replace(full, "dgs_scim_", "dg_test_", 1),
		" " + full,
		full + "\n",
		"dgs_scim_1234567_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"dgs_scim_12345678_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa!",
	} {
		if _, err := ParseSCIMToken(bad); !errors.Is(err, ErrMalformedSCIMToken) {
			t.Errorf("ParseSCIMToken(%q) = %v, want ErrMalformedSCIMToken", bad, err)
		}
	}
}

func TestSCIMFilterParser(t *testing.T) {
	valid := []struct {
		in        string
		wantAttr  string
		wantValue string
	}{
		{`userName eq "priya@acme.test"`, "userName", "priya@acme.test"},
		{`USERNAME EQ "priya@acme.test"`, "userName", "priya@acme.test"},
		{`  externalId   eq   "ext-nurse-01"  `, "externalId", "ext-nurse-01"},
		{`ExternalId eq "okta|00u123"`, "externalId", "okta|00u123"},
		{`userName eq "a\"b\\c@acme.test"`, "userName", `a"b\c@acme.test`},
	}
	for _, tc := range valid {
		f, err := ParseSCIMFilter(tc.in)
		if err != nil {
			t.Errorf("ParseSCIMFilter(%q) unexpected err: %v", tc.in, err)
			continue
		}
		if f.Attr != tc.wantAttr || f.Value != tc.wantValue {
			t.Errorf("ParseSCIMFilter(%q) = %+v, want {%s %q}", tc.in, f, tc.wantAttr, tc.wantValue)
		}
	}

	invalid := []string{
		"",
		"   ",
		`userName co "priya"`,
		`userName sw "priya"`,
		`userName pr`,
		`active eq true`,
		`displayName eq "Priya"`,
		`userName eq "a@b.test" or externalId eq "1"`,
		`userName eq "a@b.test" and active eq true`,
		`(userName eq "a@b.test")`,
		`userName eq 'priya@acme.test'`,
		`userName eq ""`,
		`userName eq "a@b.test" OR '1'='1'`,
		`userName eq "a@b.test"; DROP TABLE deedglass.users;--`,
		`userName eq "unterminated`,
		`userName eq "ok" extra`,
	}
	for _, raw := range invalid {
		if _, err := ParseSCIMFilter(raw); !errors.Is(err, ErrInvalidSCIMFilter) {
			t.Errorf("ParseSCIMFilter(%q) = %v, want ErrInvalidSCIMFilter", raw, err)
		}
	}
}

func TestSCIMPaginationClamping(t *testing.T) {
	cases := []struct {
		start, count string
		wantStart    int
		wantCount    int
		wantErr      bool
	}{
		{"", "", 1, 100, false},
		{"1", "25", 1, 25, false},
		{"5", "99999", 5, 100, false},
		{"0", "10", 1, 10, false},
		{"-3", "-10", 1, 1, false},
		{"2", "0", 2, 0, false},
		{"abc", "10", 0, 0, true},
		{"1", "xyz", 0, 0, true},
	}
	for _, tc := range cases {
		s, c, err := parseSCIMPage(tc.start, tc.count)
		if (err != nil) != tc.wantErr {
			t.Errorf("parseSCIMPage(%q, %q) err=%v wantErr=%v", tc.start, tc.count, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && (s != tc.wantStart || c != tc.wantCount) {
			t.Errorf("parseSCIMPage(%q, %q) = (%d, %d), want (%d, %d)", tc.start, tc.count, s, c, tc.wantStart, tc.wantCount)
		}
	}
}

func TestSCIMAuthAndRFC7644Responses(t *testing.T) {
	base, _ := url.Parse("https://app.deedglass.example")
	pepper := bytes.Repeat([]byte{1}, 32)
	s, err := New(Options{BaseURL: base, Pepper: pepper, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	ka, err := NewKeyAuth(KeyAuthOptions{Pepper: pepper, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	srv := httpx.New(httpx.Options{Logger: slog.New(slog.DiscardHandler), Sessions: s, Keys: ka, SCIM: s})
	srv.Mount(s.Routes()...)
	srv.Mount(s.AgentRoutes()...)
	srv.Mount(s.SCIMRoutes()...)
	ts := httptest.NewServer(srv)
	defer ts.Close()

	doReq := func(method, path, ct, body string, hdr ...string) (*http.Response, []byte) {
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rd)
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r, b
	}

	assertSCIM401 := func(method, path string, hdr ...string) {
		r, b := doReq(method, path, SCIMContentType, "", hdr...)
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s status=%d want 401: %s", method, path, r.StatusCode, b)
		}
		if ct := r.Header.Get("Content-Type"); ct != SCIMContentTypeHeader {
			t.Fatalf("%s %s Content-Type=%q want %q", method, path, ct, SCIMContentTypeHeader)
		}
		if r.Header.Get("WWW-Authenticate") == "" {
			t.Fatalf("%s %s missing WWW-Authenticate header", method, path)
		}
		var e SCIMError
		if err := json.Unmarshal(b, &e); err != nil {
			t.Fatalf("%s %s invalid SCIMError JSON: %v (%s)", method, path, err, b)
		}
		if len(e.Schemas) != 1 || e.Schemas[0] != scimErrorSchema || e.Status != "401" || e.Detail == "" {
			t.Fatalf("%s %s unexpected SCIMError: %+v", method, path, e)
		}
	}

	// Unauthenticated requests, API keys, and sessions must fail 401 on every /scim/v2/* route.
	scimPaths := []string{
		"/scim/v2/ServiceProviderConfig",
		"/scim/v2/ResourceTypes",
		"/scim/v2/Schemas",
		"/scim/v2/Users",
		"/scim/v2/Users/usr_01j9zr3m5k8q2w7x4t6v0b1c9d",
	}
	apiKey, _, _ := NewAPIKey(ModeLive)
	for _, p := range scimPaths {
		assertSCIM401("GET", p)
		assertSCIM401("GET", p, "Authorization", "Bearer "+apiKey)
		assertSCIM401("GET", p, "Cookie", "deedglass_session=fake")
	}

	// Sending a SCIM bearer token to /v1/* routes must fail 401/403 and never reach the handler.
	scimTok, _, _ := NewSCIMToken()
	for _, tc := range []struct {
		method, path, body string
	}{
		{"GET", "/v1/agents", ""},
		{"GET", "/v1/whoami", ""},
		{"GET", "/v1/scim/tokens", ""},
		{"POST", "/v1/scim/tokens", `{"name":"x"}`},
		{"GET", "/v1/me", ""},
		{"POST", "/v1/org/members", `{"email":"x@y.test","role":"viewer"}`},
	} {
		r, b := doReq(tc.method, tc.path, "application/json", tc.body, "Authorization", "Bearer "+scimTok)
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s with scim_token got %d, want 401: %s", tc.method, tc.path, r.StatusCode, b)
		}
		if strings.Contains(string(b), scimTok) {
			t.Fatalf("%s %s leaked raw SCIM token in response body", tc.method, tc.path)
		}
	}

	// /v1/scim/tokens without credentials must answer 401 with Deedglass envelope.
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/v1/scim/tokens", ""},
		{"POST", "/v1/scim/tokens", `{"name":"okta"}`},
		{"DELETE", "/v1/scim/tokens/stk_01j9zr3m5k8q2w7x4t6v0b1c9d", ""},
	} {
		r, b := doReq(tc.method, tc.path, "application/json", tc.body)
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s status=%d want 401: %s", tc.method, tc.path, r.StatusCode, b)
		}
	}

	// Verify static metadata shapes without hitting Postgres.
	spc := buildServiceProviderConfig(base.String())
	if !spc.Patch.Supported || spc.Bulk.Supported || !spc.Filter.Supported || spc.Filter.MaxResults != 100 || !spc.ETag.Supported {
		t.Fatalf("unexpected ServiceProviderConfig: %+v", spc)
	}
	_ = time.Second
}
