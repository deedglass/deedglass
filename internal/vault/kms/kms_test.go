package kms

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/deedglass/deedglass/internal/config"
	"github.com/deedglass/deedglass/internal/connector/egress"
	"github.com/deedglass/deedglass/internal/ids"
	"github.com/deedglass/deedglass/internal/vault"
)

const (
	canaryAWSKey    = "AKIA_CANARY_KEY_0123"
	canaryAWSSecret = "SECRET_ACCESS_CANARY_0123456789ABCDEF"
	canaryVaultTok  = "hvs.VAULT_CANARY_TOKEN_1234567890"
)

// verifySigV4 independently recomputes AWS SigV4 authorization on incoming mock KMS requests so
// canonical URI/headers/payload hashing and derived HMAC keys are proven cryptographically.
func verifySigV4(t *testing.T, r *http.Request, body []byte, secret, region, service string) bool {
	t.Helper()
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 ") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(auth, "AWS4-HMAC-SHA256 "), ", ")
	if len(parts) != 3 {
		return false
	}
	cred := strings.TrimPrefix(parts[0], "Credential=")
	signed := strings.TrimPrefix(parts[1], "SignedHeaders=")
	gotSig := strings.TrimPrefix(parts[2], "Signature=")
	credParts := strings.Split(cred, "/")
	if len(credParts) != 5 || credParts[2] != region || credParts[3] != service || credParts[4] != "aws4_request" {
		return false
	}
	dateStamp := credParts[1]
	amzDate := r.Header.Get("X-Amz-Date")
	if !strings.HasPrefix(amzDate, dateStamp+"T") {
		return false
	}
	var ch strings.Builder
	for _, h := range strings.Split(signed, ";") {
		val := r.Header.Get(h)
		if h == "host" {
			val = r.Host
		}
		ch.WriteString(h + ":" + strings.TrimSpace(val) + "\n")
	}
	sumBody := sha256.Sum256(body)
	canonReq := r.Method + "\n/\n\n" + ch.String() + "\n" + signed + "\n" + hex.EncodeToString(sumBody[:])
	canonSum := sha256.Sum256([]byte(canonReq))
	scope := dateStamp + "/" + region + "/" + service + "/aws4_request"
	sts := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(canonSum[:])

	mac := func(k []byte, d string) []byte {
		h := hmac.New(sha256.New, k)
		_, _ = h.Write([]byte(d))
		return h.Sum(nil)
	}
	kDate := mac([]byte("AWS4"+secret), dateStamp)
	kRegion := mac(kDate, region)
	kService := mac(kRegion, service)
	kSigning := mac(kService, "aws4_request")
	wantSig := hex.EncodeToString(mac(kSigning, sts))
	return hmac.Equal([]byte(gotSig), []byte(wantSig))
}

func testRing(t *testing.T, b byte) *vault.Ring {
	t.Helper()
	r, err := vault.NewRing(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAWSKMSRoundTripSigV4TamperAndTimeout(t *testing.T) {
	keyARN := "arn:aws:kms:us-east-1:111122223333:key/12345678-1234-1234-1234-1234567890ab"
	var stall atomic.Bool
	var forceErrCode atomic.Value
	forceErrCode.Store("")

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stall.Load() {
			select {
			case <-r.Context().Done():
			case <-time.After(400 * time.Millisecond):
			}
			return
		}
		raw, _ := io.ReadAll(r.Body)
		if !verifySigV4(t, r, raw, canaryAWSSecret, "us-east-1", "kms") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"__type":"UnrecognizedClientException","message":"bad sigv4"}`))
			return
		}
		if code := forceErrCode.Load().(string); code != "" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"__type":"` + code + `","message":"kms backend down"}`))
			return
		}
		target := r.Header.Get("X-Amz-Target")
		switch target {
		case "TrentService.Encrypt":
			var req struct {
				KeyId             string            `json:"KeyId"`
				Plaintext         string            `json:"Plaintext"`
				EncryptionContext map[string]string `json:"EncryptionContext"`
			}
			_ = json.Unmarshal(raw, &req)
			pt, _ := base64.StdEncoding.DecodeString(req.Plaintext)
			env := map[string]any{"pt": base64.StdEncoding.EncodeToString(pt), "ctx": req.EncryptionContext["deedglass_aad"], "pad": strings.Repeat("A", 160)}
			blob, _ := json.Marshal(env)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"KeyId":          keyARN,
				"CiphertextBlob": base64.StdEncoding.EncodeToString(blob),
			})
		case "TrentService.Decrypt":
			var req struct {
				CiphertextBlob    string            `json:"CiphertextBlob"`
				KeyId             string            `json:"KeyId"`
				EncryptionContext map[string]string `json:"EncryptionContext"`
			}
			_ = json.Unmarshal(raw, &req)
			blob, _ := base64.StdEncoding.DecodeString(req.CiphertextBlob)
			var env struct {
				PT  string `json:"pt"`
				Ctx string `json:"ctx"`
			}
			if err := json.Unmarshal(blob, &env); err != nil || env.Ctx != req.EncryptionContext["deedglass_aad"] {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"__type":"InvalidCiphertextException","message":"EncryptionContext mismatch"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{
				"KeyId":     keyARN,
				"Plaintext": env.PT,
			})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer func() { srv.CloseClientConnections(); srv.Close() }()

	client := egress.Wrap(srv.Client().Transport, egress.ClientOptions{Timeout: 200 * time.Millisecond, Redirects: egress.RedirectNone})
	ring := testRing(t, 0x33)

	kp, err := New(Config{
		Provider:       ProviderAWS,
		KeyID:          keyARN,
		AWSRegion:      "us-east-1",
		KMSEndpoint:    srv.URL,
		AWSCredentials: AWSCredentials{AccessKeyID: canaryAWSKey, SecretAccessKey: canaryAWSSecret},
	}, WithHTTPClient(client), WithTimeout(200*time.Millisecond), WithFallbackRing(ring))
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	orgA := ids.MustParse[ids.OrgKind]("org_01k6c9kb2zcjsyn7b8g2k1vqvp")
	con1 := ids.MustParse[ids.ConnectorKind]("con_01j9zq7c4m8x2v6t0r3n5k1h7d")
	con2 := ids.MustParse[ids.ConnectorKind]("con_01j9zq7c4m8x2v6t0r3n5k1h7e")
	ref1 := vault.Ref{Org: orgA, Connector: con1}
	ref2 := vault.Ref{Org: orgA, Connector: con2}

	sealed, err := vault.Seal(ctx, kp, nil, ref1, 1, vault.KindBearer, map[string][]byte{"token": []byte("tok-super-secret-123")})
	if err != nil {
		t.Fatalf("Seal with AWS KMS: %v", err)
	}
	if !strings.HasPrefix(sealed.KEKID, "aws-kms:") || len(sealed.WrappedDEK) < vault.WrappedDEKLen {
		t.Fatalf("unexpected KEKID=%q wrapped_len=%d", sealed.KEKID, len(sealed.WrappedDEK))
	}
	sec, err := vault.Open(ctx, kp, ref1, sealed)
	if err != nil || sec.Field("token") != "tok-super-secret-123" {
		t.Fatalf("Open with AWS KMS: %v", err)
	}
	sec.Destroy()

	// Cross-context AAD swap MUST fail closed with vault.ErrIntegrity.
	if _, err := vault.Open(ctx, kp, ref2, sealed); !errors.Is(err, vault.ErrIntegrity) {
		t.Fatalf("cross-connector Open err=%v want vault.ErrIntegrity", err)
	}

	// Rewrap legacy Ring ciphertext onto AWS KMS cleanly via MultiProvider.
	legacy, err := vault.Seal(ctx, ring, nil, ref1, 2, vault.KindBearer, map[string][]byte{"token": []byte("legacy-token-123456")})
	if err != nil {
		t.Fatal(err)
	}
	migrated, err := vault.Rewrap(ctx, kp, ref1, legacy)
	if err != nil || !strings.HasPrefix(migrated.KEKID, "aws-kms:") {
		t.Fatalf("Rewrap ring->aws err=%v kek=%q", err, migrated.KEKID)
	}
	if s2, err := vault.Open(ctx, kp, ref1, migrated); err != nil || s2.Field("token") != "legacy-token-123456" {
		t.Fatalf("Open migrated secret: %v", err)
	} else {
		s2.Destroy()
	}

	// S10 per-org secret wrapping via AWS KMS fails closed on cross-org AAD swap.
	salt := bytes.Repeat([]byte{0x55}, 32)
	kekID, wrappedSalt, err := vault.WrapSecret(ctx, kp, salt, vault.AADOrgPHISalt(orgA))
	if err != nil {
		t.Fatalf("WrapSecret via AWS KMS: %v", err)
	}
	if _, err := vault.UnwrapSecret(ctx, kp, kekID, wrappedSalt, []byte("deedglass/org-phi-salt/v1\x00org_other")); !errors.Is(err, vault.ErrIntegrity) {
		t.Fatalf("WrapSecret swapped AAD err=%v want vault.ErrIntegrity", err)
	}

	// 5xx maps cleanly to kms_unavailable (ErrUnavailable / vault.ErrKMSUnavailable).
	forceErrCode.Store("ServiceUnavailableException")
	if _, err := vault.Open(ctx, kp, ref1, sealed); !errors.Is(err, ErrUnavailable) || !errors.Is(err, vault.ErrKMSUnavailable) || !strings.Contains(err.Error(), "kms_unavailable") {
		t.Fatalf("503 err=%v want ErrUnavailable", err)
	}
	forceErrCode.Store("")

	// Timeout returns kms_unavailable promptly inside bounded timeout.
	stall.Store(true)
	start := time.Now()
	_, err = vault.Open(ctx, kp, ref1, sealed)
	if !errors.Is(err, ErrUnavailable) || time.Since(start) > time.Second {
		t.Fatalf("timeout err=%v took=%v", err, time.Since(start))
	}
}

func TestVaultTransitRoundTripTamperTimeoutAndRedaction(t *testing.T) {
	var stall atomic.Bool
	var status503 atomic.Bool

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stall.Load() {
			select {
			case <-r.Context().Done():
			case <-time.After(400 * time.Millisecond):
			}
			return
		}
		if r.Header.Get("X-Vault-Token") != canaryVaultTok {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"errors":["permission denied"]}`))
			return
		}
		if status503.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"errors":["vault sealed"]}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/v1/transit/encrypt/deedglass-root":
			var req struct {
				Plaintext      string `json:"plaintext"`
				AssociatedData string `json:"associated_data"`
			}
			_ = json.Unmarshal(raw, &req)
			payload, _ := json.Marshal(map[string]string{"pt": req.Plaintext, "aad": req.AssociatedData, "pad": strings.Repeat("v", 80)})
			ct := "vault:v1:" + base64.StdEncoding.EncodeToString(payload)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"ciphertext": ct}})
		case "/v1/transit/decrypt/deedglass-root":
			var req struct {
				Ciphertext     string `json:"ciphertext"`
				AssociatedData string `json:"associated_data"`
			}
			_ = json.Unmarshal(raw, &req)
			b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(req.Ciphertext, "vault:v1:"))
			var env struct {
				PT  string `json:"pt"`
				AAD string `json:"aad"`
			}
			if err != nil || json.Unmarshal(b, &env) != nil || env.AAD != req.AssociatedData {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"errors":["cipher: message authentication failed"]}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"plaintext": env.PT}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer func() { srv.CloseClientConnections(); srv.Close() }()

	client := egress.Wrap(srv.Client().Transport, egress.ClientOptions{Timeout: 200 * time.Millisecond, Redirects: egress.RedirectNone})
	kp, err := New(Config{
		Provider:   ProviderVault,
		KeyID:      "deedglass-root",
		VaultAddr:  srv.URL,
		VaultMount: "transit",
		VaultToken: canaryVaultTok,
	}, WithHTTPClient(client), WithTimeout(200*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	orgA := ids.MustParse[ids.OrgKind]("org_01k6c9kb2zcjsyn7b8g2k1vqvp")
	ref1 := vault.Ref{Org: orgA, Connector: ids.MustParse[ids.ConnectorKind]("con_01j9zq7c4m8x2v6t0r3n5k1h7d")}
	ref2 := vault.Ref{Org: orgA, Connector: ids.MustParse[ids.ConnectorKind]("con_01j9zq7c4m8x2v6t0r3n5k1h7e")}

	sealed, err := vault.Seal(ctx, kp, nil, ref1, 1, vault.KindHeader, map[string][]byte{"value": []byte("vault-header-secret")})
	if err != nil || !strings.HasPrefix(sealed.KEKID, "vault-transit:transit:") || len(sealed.WrappedDEK) < vault.WrappedDEKLen {
		t.Fatalf("Vault Seal failed: %v %+v", err, sealed)
	}
	if sec, err := vault.Open(ctx, kp, ref1, sealed); err != nil || sec.Field("value") != "vault-header-secret" {
		t.Fatalf("Vault Open failed: %v", err)
	} else {
		sec.Destroy()
	}

	// Tampered AAD fails closed.
	if _, err := vault.Open(ctx, kp, ref2, sealed); !errors.Is(err, vault.ErrIntegrity) {
		t.Fatalf("Vault tampered AAD err=%v want vault.ErrIntegrity", err)
	}

	// 503 + Timeout fail as kms_unavailable without leaking canary token in error or slog!
	var logBuf bytes.Buffer
	log := slog.New(vault.NewRedactingHandler(slog.NewJSONHandler(&logBuf, nil)))
	status503.Store(true)
	_, err = vault.Open(ctx, kp, ref1, sealed)
	log.Error("kms check failed", "err", err, "raw_token", canaryVaultTok, "aws", "AKIAIOSFODNN7EXAMPLE")
	if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), canaryVaultTok) {
		t.Fatalf("Vault 503 err=%v leaked canary or wrong error", err)
	}
	if strings.Contains(logBuf.String(), canaryVaultTok) || strings.Contains(logBuf.String(), "AKIAIOSFODNN7EXAMPLE") {
		t.Fatalf("canary survived slog RedactingHandler: %s", logBuf.String())
	}
	status503.Store(false)

	stall.Store(true)
	if _, err := vault.Open(ctx, kp, ref1, sealed); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Vault timeout err=%v want ErrUnavailable", err)
	}
}

func TestConfigPrintAndDefaultTimeoutContract(t *testing.T) {
	if DefaultTimeout != 4*time.Second {
		t.Fatalf("DefaultTimeout=%v want 4s", DefaultTimeout)
	}
	c, _, err := config.Load(config.LoadOptions{
		Dir: t.TempDir(),
		Env: map[string]string{
			"DEEDGLASS_KMS_PROVIDER":   "vault",
			"DEEDGLASS_KMS_KEY_ID":     "deedglass-root",
			"DEEDGLASS_VAULT_ADDR":     "https://vault.internal:8200",
			"DEEDGLASS_VAULT_MOUNT":    "transit",
			"DEEDGLASS_VAULT_TOKEN":    canaryVaultTok,
			"DEEDGLASS_API_KEY_PEPPER": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x12}, 32)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := c.Print(&buf, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), canaryVaultTok) {
		t.Fatalf("DEEDGLASS_VAULT_TOKEN leaked in config.Print(): %s", buf.String())
	}
}

func TestKMSFactoryEdgeCasesKeyMismatchAndWebIdentitySTS(t *testing.T) {
	ctx := context.Background()
	if kp, err := NewFromConfig(nil, nil); err != nil || kp != nil {
		t.Fatalf("NewFromConfig(nil): %v %v", kp, err)
	}
	ring := testRing(t, 0x11)
	localCfg, _, err := config.Load(config.LoadOptions{
		Dir: t.TempDir(),
		Env: map[string]string{
			"DEEDGLASS_VAULT_KEY":      base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, 32)),
			"DEEDGLASS_API_KEY_PEPPER": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x22}, 32)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if kp, err := NewFromConfig(localCfg, &egress.Policy{Env: egress.EnvDev}); err != nil || kp.ActiveID() != ring.ActiveID() {
		t.Fatalf("NewFromConfig local: %v", err)
	}

	// Empty local New fails cleanly with ErrNoVault.
	if _, err := New(Config{Provider: ProviderLocal}); !errors.Is(err, vault.ErrNoVault) {
		t.Fatalf("New(local without ring) err=%v want ErrNoVault", err)
	}
	if _, err := New(Config{Provider: "gcp-unknown"}); err == nil {
		t.Fatal("expected unknown provider error")
	}
	if _, err := New(Config{Provider: ProviderAWS, KeyID: strings.Repeat("k", 260), AWSRegion: "us-east-1"}); err == nil {
		t.Fatal("expected kek_id length >256 error")
	}
	if _, err := New(Config{Provider: ProviderAWS, KeyID: "k\nbad", AWSRegion: "us-east-1"}); err == nil {
		t.Fatal("expected kek_id control char error")
	}
	if _, err := New(Config{Provider: ProviderVault, KeyID: "k", AWSRegion: "us-east-1"}); err == nil {
		t.Fatal("expected missing vault_addr error")
	}
	if _, err := New(Config{Provider: ProviderVault, KeyID: "k", VaultAddr: "https://vault.test"}); err == nil {
		t.Fatal("expected missing vault_token error")
	}

	// Test AWS KeyId substitution attack rejection + IRSA WebIdentity STS credential exchange.
	var returnWrongKey atomic.Bool
	var seenSecTok atomic.Value
	seenSecTok.Store("")

	awsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/" && r.Header.Get("X-Amz-Target") == "" {
			if !strings.Contains(string(raw), "AssumeRoleWithWebIdentity") {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<AssumeRoleWithWebIdentityResponse><AssumeRoleWithWebIdentityResult><Credentials><AccessKeyId>` + canaryAWSKey + `</AccessKeyId><SecretAccessKey>` + canaryAWSSecret + `</SecretAccessKey><SessionToken>sts-tok-canary</SessionToken><Expiration>` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `</Expiration></Credentials></AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`))
			return
		}
		seenSecTok.Store(r.Header.Get("X-Amz-Security-Token"))
		if !verifySigV4(t, r, raw, canaryAWSSecret, "us-east-1", "kms") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"__type":"AccessDeniedException","message":"bad auth"}`))
			return
		}
		switch r.Header.Get("X-Amz-Target") {
		case "TrentService.Encrypt":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"KeyId":          "arn:aws:kms:us-east-1:111122223333:key/expected-id",
				"CiphertextBlob": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x77}, 96)),
			})
		case "TrentService.Decrypt":
			kid := "arn:aws:kms:us-east-1:111122223333:key/expected-id"
			if returnWrongKey.Load() {
				kid = "arn:aws:kms:us-east-1:111122223333:key/attacker-key"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{
				"KeyId":     kid,
				"Plaintext": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x22}, 32)),
			})
		}
	}))
	defer func() { awsSrv.CloseClientConnections(); awsSrv.Close() }()

	tokPath := filepath.Join(t.TempDir(), "web-id-token")
	_ = os.WriteFile(tokPath, []byte("jwt-token"), 0o600)
	t.Setenv("AWS_WEB_IDENTITY_TOKEN_FILE", tokPath)
	t.Setenv("AWS_ROLE_ARN", "arn:aws:iam::111122223333:role/deedglass")
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")

	client := egress.Wrap(awsSrv.Client().Transport, egress.ClientOptions{Timeout: time.Second, Redirects: egress.RedirectNone})
	awsCfg, _, err := config.Load(config.LoadOptions{
		Dir: t.TempDir(),
		Env: map[string]string{
			"DEEDGLASS_KMS_PROVIDER":   "aws",
			"DEEDGLASS_KMS_KEY_ID":     "arn:aws:kms:us-east-1:111122223333:key/expected-id",
			"DEEDGLASS_AWS_REGION":     "us-east-1",
			"DEEDGLASS_KMS_ENDPOINT":   awsSrv.URL,
			"DEEDGLASS_API_KEY_PEPPER": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x44}, 32)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	kp, err := NewFromConfig(awsCfg, nil, WithHTTPClient(client), WithEgress(&egress.Policy{Env: egress.EnvDev}))
	if err != nil {
		t.Fatal(err)
	}
	awsP := kp.(*AWSProvider)
	awsP.stsEndpoint = awsSrv.URL

	kid, blob, err := kp.Wrap(ctx, bytes.Repeat([]byte{0x22}, 32), []byte("aad-1"))
	if err != nil || seenSecTok.Load().(string) != "sts-tok-canary" {
		t.Fatalf("IRSA Wrap failed: err=%v sec=%v", err, seenSecTok.Load())
	}
	if !slices.Equal(awsP.KnownIDs(), []string{kid}) {
		t.Fatalf("KnownIDs=%v", awsP.KnownIDs())
	}
	// Cached STS creds work without re-fetching STS; key substitution fails closed with vault.ErrIntegrity!
	returnWrongKey.Store(true)
	if _, err := kp.Unwrap(ctx, kid, blob, []byte("aad-1")); !errors.Is(err, vault.ErrIntegrity) {
		t.Fatalf("KeyId mismatch err=%v want vault.ErrIntegrity", err)
	}

	// Verify MultiProvider KnownIDs / HasKEK / UnknownKEKError and Vault Namespace header.
	var seenNS atomic.Value
	seenNS.Store("")
	vSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenNS.Store(r.Header.Get("X-Vault-Namespace"))
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"errors":["permission denied"]}`))
	}))
	defer func() { vSrv.CloseClientConnections(); vSrv.Close() }()

	vp, err := New(Config{
		Provider:       ProviderVault,
		KeyID:          "dg-ns-key",
		VaultAddr:      vSrv.URL,
		VaultMount:     "transit",
		VaultToken:     canaryVaultTok,
		VaultNamespace: "hospital-ns",
	}, WithHTTPClient(egress.Wrap(vSrv.Client().Transport, egress.ClientOptions{Timeout: time.Second, Redirects: egress.RedirectNone})), WithFallbackRing(ring))
	if err != nil {
		t.Fatal(err)
	}
	sp := vp.(vault.KeyStatusProvider)
	if !sp.HasKEK(vp.ActiveID()) || !sp.HasKEK(ring.ActiveID()) || sp.HasKEK("kek:000000000000") || len(sp.KnownIDs()) != 2 {
		t.Fatalf("MultiProvider status mismatch: known=%v", sp.KnownIDs())
	}
	if _, err := vp.Unwrap(ctx, "kek:000000000000", bytes.Repeat([]byte{1}, 60), []byte("aad")); err == nil {
		t.Fatal("expected UnknownKEKError")
	}
	if _, _, err := vp.Wrap(ctx, bytes.Repeat([]byte{1}, 32), []byte("aad")); err == nil || seenNS.Load().(string) != "hospital-ns" {
		t.Fatalf("expected 403 error & X-Vault-Namespace, got err=%v ns=%v", err, seenNS.Load())
	}
}
