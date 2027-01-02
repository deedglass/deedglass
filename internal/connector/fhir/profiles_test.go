package fhir

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/deedglass/deedglass/internal/connector"
	"github.com/deedglass/deedglass/internal/connector/egress"
	"github.com/deedglass/deedglass/internal/vault"
	"github.com/deedglass/deedglass/internal/witness"
)

func rsa1024JWK(t *testing.T) (raw string, secretSubstr string) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	e := base64.RawURLEncoding
	dEnc := e.EncodeToString(k.D.Bytes())
	j, _ := json.Marshal(map[string]string{
		"kty": "RSA", "kid": "weak-1024", "alg": "RS384",
		"n": e.EncodeToString(k.N.Bytes()), "e": e.EncodeToString(big.NewInt(int64(k.E)).Bytes()),
		"d": dEnc, "p": e.EncodeToString(k.Primes[0].Bytes()), "q": e.EncodeToString(k.Primes[1].Bytes()),
	})
	return string(j), dEnc[:16]
}

func TestProfileConfigValidationAndCheckedCap(t *testing.T) {
	c := New()
	env := devEnv()

	// Closed-DB EHR profiles must reject witness.enabled: true (checked_l1_max).
	for _, prof := range []string{"epic", "oracle_health", "meditech", "abdm"} {
		t.Run("reject_l2_"+prof, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]any{
				"base_url":               "https://fhir.example.org/r4",
				"profile":                prof,
				"auth":                   map[string]any{"kind": "bearer"},
				"allowed_resource_types": []string{"Observation"},
				"witness":                map[string]any{"enabled": true, "server": "hapi"},
			})
			_, errs := c.Validate(context.Background(), env, raw)
			if len(errs) == 0 || !strings.Contains(errs[0].Message, "checked_l1_max") {
				t.Fatalf("profile %s with witness.enabled: got errs %v, want checked_l1_max refusal", prof, errs)
			}
		})
	}

	// Open-source DB profiles require matching witness.server when witness.enabled is true.
	mismatched, _ := json.Marshal(map[string]any{
		"base_url":               "https://fhir.example.org/r4",
		"profile":                "medplum",
		"auth":                   map[string]any{"kind": "bearer"},
		"allowed_resource_types": []string{"Observation"},
		"witness":                map[string]any{"enabled": true, "server": "hapi"},
	})
	if _, errs := c.Validate(context.Background(), env, mismatched); len(errs) == 0 {
		t.Fatal("expected mismatch error for profile medplum with witness.server hapi")
	}

	// Unknown vendor profile fails closed.
	badProf, _ := json.Marshal(map[string]any{
		"base_url":               "https://fhir.example.org/r4",
		"profile":                "unknown_ehr",
		"auth":                   map[string]any{"kind": "bearer"},
		"allowed_resource_types": []string{"Observation"},
	})
	if _, errs := c.Validate(context.Background(), env, badProf); len(errs) == 0 || errs[0].Param != "config.profile" {
		t.Fatalf("expected config.profile error, got %v", errs)
	}

	// Omitting profile leaves normalized config byte-for-byte compatible (no extra profile field).
	legacy, _ := json.Marshal(map[string]any{
		"base_url":               "https://fhir.example.org/r4",
		"auth":                   map[string]any{"kind": "bearer"},
		"allowed_resource_types": []string{"Observation"},
	})
	norm, errs := c.Validate(context.Background(), env, legacy)
	if len(errs) != 0 || strings.Contains(string(norm), `"profile"`) {
		t.Fatalf("legacy config normalization: errs=%v norm=%s", errs, norm)
	}

	// Verify profile + cm_id accept valid ABDM gateway config.
	abdmCfg, _ := json.Marshal(map[string]any{
		"base_url":               "https://abdm.example.in/r4",
		"profile":                "abdm",
		"cm_id":                  "sbx",
		"auth":                   map[string]any{"kind": "bearer"},
		"allowed_resource_types": []string{"Composition", "Consent", "Bundle"},
		"allowed_interactions":   []string{"read", "create", "update"},
	})
	if _, errs := c.Validate(context.Background(), env, abdmCfg); len(errs) != 0 {
		t.Fatalf("abdm config rejected: %v", errs)
	}
}

func TestSMARTAssertionHardeningAndCredentialCheck(t *testing.T) {
	c := New()
	rs384, _ := rsaJWK(t, "kid-rsa-1")
	es384, _ := ecJWK(t)
	weak1024, leak1024 := rsa1024JWK(t)
	hs256 := `{"kty":"oct","alg":"HS256","k":"AyM1SysPpbyDfgZld3umj1qzKObwVMkoqQ-EstJQLr_T-1qS0gZH75aKtMN3Yj0iPS4hcgUuTwjAzZr1Z9CA=="}`
	algNone := strings.Replace(rs384, `"RS384"`, `"none"`, 1)

	for _, tc := range []struct {
		name, jwk, secretFrag string
		wantErr               bool
	}{
		{"valid_rs384", rs384, "", false},
		{"valid_es384", es384, "", false},
		{"weak_rsa_1024", weak1024, leak1024, true},
		{"hs256_rejected", hs256, "AyM1SysP", true},
		{"alg_none_rejected", algNone, `"kid-rsa-1"`, true},
		{"invalid_json", "{not-json-secret-material", "not-json-secret", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateClientAssertionJWK(tc.jwk)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if tc.secretFrag != "" && strings.Contains(err.Error(), tc.secretFrag) {
					t.Fatalf("error leaked secret fragment %q: %v", tc.secretFrag, err)
				}
				ref := c.CheckCredential(vault.KindFields, map[string]string{"client_id": "cli-1", "private_jwk": tc.jwk})
				if ref == nil || ref.Param != "secret.private_jwk" {
					t.Fatalf("CheckCredential refusal = %+v, want secret.private_jwk refusal", ref)
				}
				if tc.secretFrag != "" && strings.Contains(ref.Message, tc.secretFrag) {
					t.Fatalf("CheckCredential message leaked secret: %q", ref.Message)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			} else if ref := c.CheckCredential(vault.KindFields, map[string]string{"client_id": "cli-1", "private_jwk": tc.jwk}); ref != nil {
				t.Fatalf("unexpected refusal: %+v", ref)
			}
		})
	}

	// Verify exp is bounded <= now + 5m even if configured higher and jti uses UUIDv4.
	if got := clampAssertionTTL(20 * time.Minute); got != MaxTokenLife {
		t.Fatalf("clampAssertionTTL(20m) = %v, want %v", got, MaxTokenLife)
	}
	var seenJWT string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		seenJWT = r.FormValue("client_assertion")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"tok_abc","token_type":"Bearer","expires_in":300}`))
	}))
	defer srv.Close()

	cc, inst := setup(t, srv.URL, map[string]any{
		"profile": "epic",
		"auth":    map[string]any{"kind": AuthSMART, "token_url": srv.URL + "/token"},
	}, &opener{kind: vault.KindFields, fields: map[string]string{"client_id": "epic-client-1", "private_jwk": rs384}})
	sec, err := inst.Secret(ctx())
	if err != nil {
		t.Fatal(err)
	}
	defer sec.Destroy()
	tok, err := cc.smartToken(ctx(), inst, mustParse(t, inst), sec)
	if err != nil {
		t.Fatalf("smartToken: %v", err)
	}
	tok.Destroy()

	parts := strings.Split(seenJWT, ".")
	if len(parts) != 3 {
		t.Fatalf("invalid JWT format: %q", seenJWT)
	}
	hdrJSON, _ := base64.RawURLEncoding.DecodeString(parts[0])
	clmJSON, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var hdr map[string]string
	var clm map[string]any
	_ = json.Unmarshal(hdrJSON, &hdr)
	_ = json.Unmarshal(clmJSON, &clm)
	if hdr["alg"] != "RS384" || hdr["kid"] != "kid-rsa-1" {
		t.Fatalf("bad header %v", hdr)
	}
	iat, _ := clm["iat"].(float64)
	exp, _ := clm["exp"].(float64)
	if exp-iat > 300 || exp <= iat {
		t.Fatalf("exp-iat out of bounds: iat=%v exp=%v", iat, exp)
	}
	jti, _ := clm["jti"].(string)
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(jti) {
		t.Fatalf("expected UUIDv4 jti, got %q", jti)
	}

	// Non-dev egress blocks HTTP token URL.
	prodInst := connector.NewInstance(testConn, testOrg, "fhir", Type, inst.Config, inst.ConfigHash, connector.Env{Name: "prod", Egress: &egress.Policy{Env: egress.EnvProd}}, &opener{kind: vault.KindFields, fields: map[string]string{"client_id": "epic-client-1", "private_jwk": rs384}})
	if _, _, err := cc.auth(ctx(), prodInst, mustParse(t, prodInst)); connector.AsError(err) == nil {
		t.Fatal("expected egress refusal in prod against loopback http token endpoint")
	}
}

func mustParse(t *testing.T, inst *connector.Instance) *state {
	t.Helper()
	st, err := parse(inst)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestVendorProfileNormalizationAndDrift(t *testing.T) {
	// Mock EHR server mutating benign fields (text.div, meta, reference.display, extension, contained)
	// or dropping a protected coded element when dropField is enabled.
	var mu sync.Mutex
	stored := map[string]map[string]any{}
	var dropProtected atomic.Bool
	var cmHeader atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cmHeader.Store(r.Header.Get("X-CM-ID"))
		w.Header().Set("Content-Type", "application/fhir+json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/Observation":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["id"] = "obs-epic-1"
			body["text"] = map[string]any{"status": "extensions", "div": "<div xmlns=\"http://www.w3.org/1999/xhtml\">Vendor narrative</div>"}
			body["meta"] = map[string]any{
				"versionId":   "1",
				"lastUpdated": "2027-01-02T00:00:00Z",
				"profile":     []any{"http://hl7.org/fhir/us/core/StructureDefinition/us-core-observation-lab"},
				"tag":         []any{map[string]any{"system": "https://epic.example.org/tag", "code": "ehr-enriched"}},
			}
			body["subject"] = map[string]any{"reference": "Patient/dg-synthetic-1", "display": "Jane Synthetic"}
			body["performer"] = []any{map[string]any{"reference": "Practitioner/doc-1", "display": "Dr. House",
				"extension": []any{map[string]any{"url": "https://epic.example.org/ext", "valueString": "verified-provider"}}}}
			body["extension"] = []any{map[string]any{"url": "https://epic.example.org/root-ext", "valueBoolean": true}}
			body["contained"] = []any{map[string]any{"resourceType": "Organization", "id": "org-1"}}
			if dropProtected.Load() {
				delete(body, "code")
			}
			mu.Lock()
			stored["1"] = body
			mu.Unlock()
			w.Header().Set("ETag", `W/"1"`)
			w.Header().Set("Location", "/Observation/obs-epic-1/_history/1")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(body)
		case r.Method == http.MethodGet && r.URL.Path == "/Observation/obs-epic-1/_history/1":
			mu.Lock()
			doc := stored["1"]
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(doc)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	payload := obs(72)
	payload["text"] = map[string]any{"status": "empty", "div": "<div>agent text</div>"}
	payload["performer"] = []any{map[string]any{"reference": "Practitioner/doc-1"}}

	// 1. Generic profile treats text (status empty->extensions), meta.profile, and performer[0].display as drift.
	genC, genInst := setup(t, srv.URL, map[string]any{"profile": "generic"}, nil)
	genCall := callOf(t, genC, genInst, "create", map[string]any{"resource_type": "Observation", "resource": payload})
	res, err := genC.Execute(ctx(), genInst, genCall)
	if err != nil {
		t.Fatal(err)
	}
	_, fs, err := genC.NativeReadBack(ctx(), genInst, genCall, res)
	if err != nil {
		t.Fatal(err)
	}
	matchedAll := true
	for _, f := range fs {
		if !f.Match {
			matchedAll = false
		}
	}
	if matchedAll {
		t.Fatal("expected generic profile to flag vendor display/narrative differences")
	}

	// 2. Epic and Oracle Health profiles accept benign vendor normalizations cleanly (VERIFIED).
	for _, prof := range []string{"epic", "oracle_health"} {
		c, inst := setup(t, srv.URL, map[string]any{"profile": prof}, nil)
		call := callOf(t, c, inst, "create", map[string]any{"resource_type": "Observation", "resource": payload})
		res, err := c.Execute(ctx(), inst, call)
		if err != nil {
			t.Fatalf("%s execute: %v", prof, err)
		}
		_, fs, err := c.NativeReadBack(ctx(), inst, call, res)
		if err != nil {
			t.Fatalf("%s readback: %v", prof, err)
		}
		for _, f := range fs {
			if !f.Match {
				t.Fatalf("%s unexpected drift finding: %+v", prof, f)
			}
		}
	}

	// 3. Dropping protected element (code) MUST trigger DRIFT (MISMATCH) even on epic profile!
	dropProtected.Store(true)
	epicC, epicInst := setup(t, srv.URL, map[string]any{"profile": "epic"}, nil)
	call := callOf(t, epicC, epicInst, "create", map[string]any{"resource_type": "Observation", "resource": payload})
	res, err = epicC.Execute(ctx(), epicInst, call)
	if err != nil {
		t.Fatal(err)
	}
	_, fs, err = epicC.NativeReadBack(ctx(), epicInst, call, res)
	if err != nil {
		t.Fatal(err)
	}
	sawCodeDrift := false
	for _, f := range fs {
		if f.Code == ReasonFieldChanged && f.Field == "code" && !f.Match {
			sawCodeDrift = true
		}
	}
	if !sawCodeDrift {
		t.Fatalf("expected drift on dropped code, got %+v", fs)
	}

	// 4. ABDM profile transmits X-CM-ID and Enrich extracts hashed consent_artefact_digest without plaintext leak.
	abdmC, abdmInst := setup(t, srv.URL, map[string]any{"profile": "abdm", "cm_id": "sbx-hie-01"}, nil)
	consentBundle := map[string]any{
		"resourceType": "Observation",
		"status":       "final",
		"meta": map[string]any{
			"tag": []any{map[string]any{"system": "https://abdm.gov.in/fhir/consent-artefact", "code": "CA-SECRET-998811"}},
		},
		"code":    payload["code"],
		"subject": payload["subject"],
	}
	abdmCall := callOf(t, abdmC, abdmInst, "create", map[string]any{"resource_type": "Observation", "resource": consentBundle})
	enriched, err := abdmC.Enrich(ctx(), abdmInst, abdmCall.Tool, abdmCall.Args)
	if err != nil {
		t.Fatalf("abdm enrich: %v", err)
	}
	rf, _ := enriched["fhir"].(map[string]any)
	digest, _ := rf["consent_artefact_digest"].(string)
	if rf["abdm_cm_id"] != "sbx-hie-01" || rf["consent_artefact_present"] != true || !strings.HasPrefix(digest, "sha256:") {
		t.Fatalf("unexpected abdm enrich: %+v", rf)
	}
	rawEnrich, _ := json.Marshal(rf)
	if strings.Contains(string(rawEnrich), "CA-SECRET-998811") {
		t.Fatalf("plaintext consent artefact leaked into request.fhir: %s", rawEnrich)
	}
	_, _ = abdmC.Execute(ctx(), abdmInst, abdmCall)
	if cmHeader.Load() != "sbx-hie-01" {
		t.Fatalf("X-CM-ID header = %v, want sbx-hie-01", cmHeader.Load())
	}
}

func TestAsync202AcceptedClassifiesUnverifiable(t *testing.T) {
	var resolveAsync atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/fhir+json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/Observation":
			w.Header().Set("Content-Location", "/_async/job-1")
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"resourceType":"OperationOutcome","issue":[{"severity":"information","code":"informational"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/_async/job-1":
			if !resolveAsync.Load() {
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte(`{"status":"in-progress"}`))
				return
			}
			res := obs(72)
			res["id"] = "obs-async-1"
			res["meta"] = map[string]any{"versionId": "1"}
			w.Header().Set("ETag", `W/"1"`)
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(res)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, inst := setup(t, srv.URL, map[string]any{"profile": "meditech"}, nil)
	call := callOf(t, c, inst, "create", map[string]any{"resource_type": "Observation", "resource": obs(72)})
	res, err := c.Execute(ctx(), inst, call)
	if err != nil {
		t.Fatalf("execute 202: %v", err)
	}

	// Still pending -> async_pending Gap -> Witness decides UNVERIFIABLE (never VERIFIED).
	obsRes, fs, err := c.NativeReadBack(ctx(), inst, call, res)
	if err != nil {
		t.Fatalf("readback 202 pending: %v", err)
	}
	if len(fs) != 1 || fs[0].Code != ReasonAsyncPending || fs[0].Match {
		t.Fatalf("expected async_pending gap finding, got %+v", fs)
	}
	wObs := witness.Observation{Status: obsRes.Status, Target: obsRes.Target, Source: call.Qualified}
	for _, f := range fs {
		wObs.Findings = append(wObs.Findings, witness.Finding{Field: f.Field, Expected: f.Expected, Observed: f.Observed, Match: f.Match, Code: witness.Code(f.Code)})
	}
	wSub := witness.Subject{Tool: "fhir.create", ConnectorType: "fhir", Required: witness.L1, Result: witness.ResultView{Status: witness.StatusSucceeded}, Spec: witness.ToolWitnessSpec{Native: true, Tool: "create"}}
	l1Res := witness.EvaluateL1(context.Background(), wSub, staticObserver(wObs), true)
	dec := witness.Decide(witness.L1, map[witness.Level][]witness.Reason{witness.L1: l1Res.Reasons}, nil)
	if dec.Verdict != witness.Unverifiable || len(l1Res.Reasons) == 0 || l1Res.Reasons[0].Code != witness.CodeFHIRAsyncPending {
		t.Fatalf("expected UNVERIFIABLE/async_pending, got %+v / %+v", dec, l1Res.Reasons)
	}

	// Once async job resolves to a committed Observation, bounded poll completes VERIFIED!
	resolveAsync.Store(true)
	_, resolvedFS, err := c.NativeReadBack(ctx(), inst, call, res)
	if err != nil {
		t.Fatalf("readback resolved 202: %v", err)
	}
	for _, f := range resolvedFS {
		if !f.Match {
			t.Fatalf("expected clean match after async completion, got %+v", f)
		}
	}
}

type staticObserver witness.Observation

func (o staticObserver) ReadBack(context.Context, witness.Subject, witness.ReadRequest, int) (witness.Observation, error) {
	return witness.Observation(o), nil
}
