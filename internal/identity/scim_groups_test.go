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

	"github.com/deedglass/deedglass/internal/httpx"
)

func TestNormalizeSCIMGroupSlug(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"Clinicians", "clinicians", false},
		{"ER Attendings", "er-attendings", false},
		{"  ICU / Triage Team! ", "icu-triage-team", false},
		{"on_call-2", "on_call-2", false},
		{"Pharmacy   Reviewers", "pharmacy-reviewers", false},
		{"", "", true},
		{"   ", "", true},
		{"!!!---!!!", "", true},
		{strings.Repeat("a", 65), "", true},
	}
	for _, tc := range cases {
		got, err := NormalizeSCIMGroupSlug(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("NormalizeSCIMGroupSlug(%q) err=%v wantErr=%v", tc.in, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && got != tc.want {
			t.Errorf("NormalizeSCIMGroupSlug(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseSCIMGroupFilter(t *testing.T) {
	valid := []struct {
		in, attr, val string
	}{
		{`displayName eq "Clinicians"`, "displayName", "Clinicians"},
		{`DISPLAYNAME EQ "ER Attendings"`, "displayName", "ER Attendings"},
		{`externalId eq "okta-grp-1"`, "externalId", "okta-grp-1"},
		{`externalId eq "a\"b\\c"`, "externalId", `a"b\c`},
	}
	for _, tc := range valid {
		f, err := ParseSCIMGroupFilter(tc.in)
		if err != nil {
			t.Errorf("ParseSCIMGroupFilter(%q) unexpected err: %v", tc.in, err)
			continue
		}
		if f.Attr != tc.attr || f.Value != tc.val {
			t.Errorf("ParseSCIMGroupFilter(%q) = %+v", tc.in, f)
		}
	}
	for _, bad := range []string{
		"", "   ", `displayName co "Clin"`, `userName eq "a@b.test"`,
		`displayName eq "Clinicians" or externalId eq "1"`, `displayName eq ""`, `(displayName eq "a")`,
	} {
		if _, err := ParseSCIMGroupFilter(bad); !errors.Is(err, ErrInvalidSCIMFilter) {
			t.Errorf("ParseSCIMGroupFilter(%q) = %v, want ErrInvalidSCIMFilter", bad, err)
		}
	}
}

func TestParseSCIMGroupMemberPath(t *testing.T) {
	id, ok, err := parseSCIMGroupMemberFilterPath(`members[value eq "usr_01j9zr3m5k8q2w7x4t6v0b1c9d"]`)
	if err != nil || !ok || id != "usr_01j9zr3m5k8q2w7x4t6v0b1c9d" {
		t.Fatalf("got (%q, %v, %v)", id, ok, err)
	}
	id2, ok2, err2 := parseSCIMGroupMemberFilterPath(`  MEMBERS [ VALUE EQ "usr_01j9zr3m5k8q2w7x4t6v0b1c9d" ] `)
	if err2 != nil || !ok2 || id2 != "usr_01j9zr3m5k8q2w7x4t6v0b1c9d" {
		t.Fatalf("case-insensitive got (%q, %v, %v)", id2, ok2, err2)
	}
	if _, ok, err := parseSCIMGroupMemberFilterPath("members"); ok || err != nil {
		t.Fatalf("plain members path got (%v, %v)", ok, err)
	}
	for _, bad := range []string{
		`members[value co "usr_1"]`,
		`members[displayName eq "Dr"]`,
		`members[value eq ""]`,
		`members[value eq "a" or value eq "b"]`,
		`members[unterminated`,
	} {
		if _, _, err := parseSCIMGroupMemberFilterPath(bad); err == nil {
			t.Errorf("parseSCIMGroupMemberFilterPath(%q) succeeded, want error", bad)
		}
	}
}

func TestSCIMGroupsPatchCap(t *testing.T) {
	refs := make([]scimMemberRef, SCIMMaxGroupMembers+1)
	for i := range refs {
		refs[i] = scimMemberRef{Value: "usr_01j9zr3m5k8q2w7x4t6v0b1c9d"}
	}
	if _, err := dedupMemberIDs(refs); err == nil {
		t.Fatal("expected cap error when members slice exceeds SCIMMaxGroupMembers")
	}
}

func TestSCIMGroupsAuthAndRFC7644Responses(t *testing.T) {
	base, _ := url.Parse("https://app.deedglass.example")
	pepper := bytes.Repeat([]byte{2}, 32)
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

	apiKey, _, _ := NewAPIKey(ModeLive)
	for _, tc := range []struct {
		method, path, body string
	}{
		{"GET", "/scim/v2/Groups", ""},
		{"POST", "/scim/v2/Groups", `{"displayName":"Clinicians"}`},
		{"GET", "/scim/v2/Groups/sgrp_01j9zr3m5k8q2w7x4t6v0b1c9d", ""},
		{"PUT", "/scim/v2/Groups/sgrp_01j9zr3m5k8q2w7x4t6v0b1c9d", `{"displayName":"Clinicians"}`},
		{"PATCH", "/scim/v2/Groups/sgrp_01j9zr3m5k8q2w7x4t6v0b1c9d", `{"Operations":[{"op":"replace","path":"displayName","value":"x"}]}`},
		{"DELETE", "/scim/v2/Groups/sgrp_01j9zr3m5k8q2w7x4t6v0b1c9d", ""},
	} {
		for _, auth := range []string{"", "Bearer " + apiKey} {
			var rd io.Reader
			if tc.body != "" {
				rd = strings.NewReader(tc.body)
			}
			req, _ := http.NewRequest(tc.method, ts.URL+tc.path, rd)
			if tc.body != "" {
				req.Header.Set("Content-Type", SCIMContentType)
			}
			if auth != "" {
				req.Header.Set("Authorization", auth)
			}
			r, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(r.Body)
			r.Body.Close()
			if r.StatusCode != 401 {
				t.Fatalf("%s %s (auth=%q) status=%d want 401: %s", tc.method, tc.path, auth, r.StatusCode, b)
			}
			if r.Header.Get("Content-Type") != SCIMContentTypeHeader {
				t.Fatalf("%s %s Content-Type=%q want %q", tc.method, tc.path, r.Header.Get("Content-Type"), SCIMContentTypeHeader)
			}
			var e SCIMError
			if err := json.Unmarshal(b, &e); err != nil || e.Status != "401" || len(e.Schemas) == 0 || e.Schemas[0] != scimErrorSchema {
				t.Fatalf("%s %s unexpected error body: %s", tc.method, tc.path, b)
			}
		}
	}
}
