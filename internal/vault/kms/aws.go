package kms

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/deedglass/deedglass/internal/vault"
)

const awsAADContextKey = "deedglass_aad"

// AWSProvider implements vault.KeyStatusProvider over AWS KMS Encrypt/Decrypt using pure-stdlib SigV4.
type AWSProvider struct {
	keyID       string
	kekID       string
	region      string
	endpoint    string
	stsEndpoint string
	client      *http.Client
	timeout     time.Duration
	static      AWSCredentials
	now         func() time.Time

	stsMu    sync.Mutex
	cached   AWSCredentials
	cachedAt time.Time
	cachedTo time.Time
}

var _ vault.KeyStatusProvider = (*AWSProvider)(nil)

func newAWS(cfg Config, client *http.Client, timeout time.Duration) (*AWSProvider, error) {
	keyID := strings.TrimSpace(cfg.KeyID)
	region := strings.TrimSpace(cfg.AWSRegion)
	if keyID == "" {
		return nil, errors.New("vault/kms (aws): kms_key_id is required")
	}
	if region == "" {
		return nil, errors.New("vault/kms (aws): aws_region is required")
	}
	kekID := "aws-kms:" + keyID
	if err := checkKEKIDBounds(kekID); err != nil {
		return nil, err
	}
	ep := strings.TrimRight(strings.TrimSpace(cfg.KMSEndpoint), "/")
	if ep == "" {
		ep = "https://kms." + region + ".amazonaws.com"
	}
	return &AWSProvider{
		keyID:       keyID,
		kekID:       kekID,
		region:      region,
		endpoint:    ep,
		stsEndpoint: "https://sts." + region + ".amazonaws.com",
		client:      client,
		timeout:     timeout,
		static:      cfg.AWSCredentials,
		now:         func() time.Time { return time.Now().UTC() },
	}, nil
}

func (p *AWSProvider) ActiveID() string      { return p.kekID }
func (p *AWSProvider) KnownIDs() []string    { return []string{p.kekID} }
func (p *AWSProvider) HasKEK(id string) bool { return id == p.kekID }

type awsEncryptReq struct {
	KeyID             string            `json:"KeyId"`
	Plaintext         string            `json:"Plaintext"`
	EncryptionContext map[string]string `json:"EncryptionContext"`
}

type awsEncryptResp struct {
	KeyID          string `json:"KeyId"`
	CiphertextBlob string `json:"CiphertextBlob"`
}

type awsDecryptReq struct {
	CiphertextBlob    string            `json:"CiphertextBlob"`
	KeyID             string            `json:"KeyId,omitempty"`
	EncryptionContext map[string]string `json:"EncryptionContext"`
}

type awsDecryptResp struct {
	KeyID     string `json:"KeyId"`
	Plaintext string `json:"Plaintext"`
}

type awsErrResp struct {
	Type    string `json:"__type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (p *AWSProvider) Wrap(ctx context.Context, dek, aad []byte) (string, []byte, error) {
	if len(dek) != vault.OrgSecretLen || len(aad) == 0 {
		return "", nil, vault.ErrIntegrity
	}
	reqBody, err := json.Marshal(awsEncryptReq{
		KeyID:             p.keyID,
		Plaintext:         base64.StdEncoding.EncodeToString(dek),
		EncryptionContext: map[string]string{awsAADContextKey: base64.StdEncoding.EncodeToString(aad)},
	})
	if err != nil {
		return "", nil, err
	}
	defer clear(reqBody)

	status, raw, err := p.callKMS(ctx, "TrentService.Encrypt", reqBody)
	if err != nil {
		return "", nil, err
	}
	if status != http.StatusOK {
		return "", nil, classifyAWSError(status, raw, false)
	}
	var resp awsEncryptResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", nil, fmt.Errorf("vault/kms (aws): malformed Encrypt response: %w", err)
	}
	blob, err := base64.StdEncoding.DecodeString(resp.CiphertextBlob)
	if err != nil || !isValidWrappedLen(blob) {
		return "", nil, errors.New("vault/kms (aws): invalid CiphertextBlob returned")
	}
	return p.kekID, blob, nil
}

func (p *AWSProvider) Unwrap(ctx context.Context, kekID string, wrapped, aad []byte) ([]byte, error) {
	if !p.HasKEK(kekID) {
		return nil, &vault.UnknownKEKError{KEKID: kekID}
	}
	if !isValidWrappedLen(wrapped) || len(aad) == 0 {
		return nil, vault.ErrIntegrity
	}
	reqBody, err := json.Marshal(awsDecryptReq{
		CiphertextBlob:    base64.StdEncoding.EncodeToString(wrapped),
		KeyID:             p.keyID,
		EncryptionContext: map[string]string{awsAADContextKey: base64.StdEncoding.EncodeToString(aad)},
	})
	if err != nil {
		return nil, err
	}
	status, raw, err := p.callKMS(ctx, "TrentService.Decrypt", reqBody)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, classifyAWSError(status, raw, true)
	}
	var resp awsDecryptResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, vault.ErrIntegrity
	}
	if !p.matchesReturnedKey(resp.KeyID) {
		return nil, vault.ErrIntegrity
	}
	dek, err := base64.StdEncoding.DecodeString(resp.Plaintext)
	if err != nil || len(dek) != vault.OrgSecretLen {
		clear(dek)
		return nil, vault.ErrIntegrity
	}
	return dek, nil
}

func (p *AWSProvider) matchesReturnedKey(returned string) bool {
	if returned == "" || returned == p.keyID {
		return true
	}
	if strings.HasPrefix(p.keyID, "arn:") {
		return returned == p.keyID
	}
	if strings.HasPrefix(p.keyID, "alias/") || strings.HasPrefix(p.keyID, "mrk-") {
		return true
	}
	return strings.HasSuffix(returned, "/"+p.keyID)
}

func (p *AWSProvider) callKMS(ctx context.Context, target string, body []byte) (int, []byte, error) {
	creds, err := p.resolveCredentials(ctx)
	if err != nil {
		return 0, nil, err
	}
	return postBounded(ctx, p.client, p.timeout, ProviderAWS, p.endpoint+"/", body, func(r *http.Request) error {
		r.Header.Set("Content-Type", "application/x-amz-json-1.1")
		r.Header.Set("X-Amz-Target", target)
		signAWSV4(r, p.region, "kms", body, p.now(), creds)
		return nil
	})
}

func classifyAWSError(status int, raw []byte, decrypt bool) error {
	var e awsErrResp
	_ = json.Unmarshal(raw, &e)
	typ := e.Type
	if idx := strings.LastIndex(typ, "#"); idx >= 0 {
		typ = typ[idx+1:]
	}
	if typ == "" {
		typ = e.Code
	}
	if isTransientHTTP(status) || typ == "ThrottlingException" || typ == "ServiceUnavailableException" || typ == "DependencyTimeoutException" || typ == "KMSInternalException" {
		return &unavailableErr{provider: ProviderAWS, status: status, detail: typ}
	}
	if decrypt && (typ == "InvalidCiphertextException" || typ == "IncorrectKeyException") {
		return vault.ErrIntegrity
	}
	msg := vault.Scrub(strings.TrimSpace(e.Message))
	if msg == "" {
		msg = typ
	}
	return fmt.Errorf("vault/kms (aws): HTTP %d %s: %s", status, typ, msg)
}

func (p *AWSProvider) resolveCredentials(ctx context.Context) (AWSCredentials, error) {
	if p.static.AccessKeyID != "" && p.static.SecretAccessKey != "" {
		return p.static, nil
	}
	if id, sec := trimZero(os.Getenv("AWS_ACCESS_KEY_ID")), trimZero(os.Getenv("AWS_SECRET_ACCESS_KEY")); id != "" && sec != "" {
		return AWSCredentials{AccessKeyID: id, SecretAccessKey: sec, SessionToken: trimZero(os.Getenv("AWS_SESSION_TOKEN"))}, nil
	}
	tokFile, roleARN := trimZero(os.Getenv("AWS_WEB_IDENTITY_TOKEN_FILE")), trimZero(os.Getenv("AWS_ROLE_ARN"))
	if tokFile != "" && roleARN != "" {
		return p.webIdentityCredentials(ctx, tokFile, roleARN)
	}
	return AWSCredentials{}, &unavailableErr{provider: ProviderAWS, detail: "no AWS KMS credentials configured (env or IRSA web identity)"}
}

func (p *AWSProvider) webIdentityCredentials(ctx context.Context, tokFile, roleARN string) (AWSCredentials, error) {
	p.stsMu.Lock()
	defer p.stsMu.Unlock()
	if p.cached.AccessKeyID != "" && p.now().Add(time.Minute).Before(p.cachedTo) {
		return p.cached, nil
	}
	tokBytes, err := os.ReadFile(tokFile)
	if err != nil {
		return AWSCredentials{}, &unavailableErr{provider: ProviderAWS, detail: "read web identity token failed", err: err}
	}
	form := url.Values{
		"Action":           {"AssumeRoleWithWebIdentity"},
		"Version":          {"2011-06-15"},
		"RoleArn":          {roleARN},
		"RoleSessionName":  {"deedglass-kms"},
		"WebIdentityToken": {strings.TrimSpace(string(tokBytes))},
	}
	stsURL := strings.TrimRight(p.stsEndpoint, "/") + "/"
	status, raw, err := postBounded(ctx, p.client, p.timeout, ProviderAWS, stsURL, []byte(form.Encode()), func(r *http.Request) error {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return nil
	})
	if err != nil {
		return AWSCredentials{}, err
	}
	if status != http.StatusOK {
		return AWSCredentials{}, &unavailableErr{provider: ProviderAWS, status: status, detail: "STS AssumeRoleWithWebIdentity failed"}
	}
	var parsed struct {
		Credentials struct {
			AccessKeyID     string `xml:"AccessKeyId"`
			SecretAccessKey string `xml:"SecretAccessKey"`
			SessionToken    string `xml:"SessionToken"`
			Expiration      string `xml:"Expiration"`
		} `xml:"AssumeRoleWithWebIdentityResult>Credentials"`
	}
	if err := xml.Unmarshal(raw, &parsed); err != nil || parsed.Credentials.AccessKeyID == "" {
		return AWSCredentials{}, &unavailableErr{provider: ProviderAWS, status: status, detail: "malformed STS response", err: err}
	}
	exp, err := time.Parse(time.RFC3339, parsed.Credentials.Expiration)
	if err != nil {
		exp = p.now().Add(5 * time.Minute)
	}
	p.cached = AWSCredentials{
		AccessKeyID:     parsed.Credentials.AccessKeyID,
		SecretAccessKey: parsed.Credentials.SecretAccessKey,
		SessionToken:    parsed.Credentials.SessionToken,
	}
	p.cachedAt = p.now()
	p.cachedTo = exp
	return p.cached, nil
}

// signAWSV4 attaches AWS Signature Version 4 headers directly using Go stdlib crypto primitives.
func signAWSV4(req *http.Request, region, service string, body []byte, now time.Time, creds AWSCredentials) {
	now = now.UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	payloadSum := sha256.Sum256(body)
	payloadHash := hex.EncodeToString(payloadSum[:])

	host := req.Host
	if host == "" {
		host = req.URL.Host
		req.Host = host
	}
	req.Header.Set("X-Amz-Date", amzDate)
	if creds.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", creds.SessionToken)
	}

	hdrMap := map[string]string{
		"content-type": req.Header.Get("Content-Type"),
		"host":         host,
		"x-amz-date":   amzDate,
		"x-amz-target": req.Header.Get("X-Amz-Target"),
	}
	if creds.SessionToken != "" {
		hdrMap["x-amz-security-token"] = creds.SessionToken
	}
	keys := make([]string, 0, len(hdrMap))
	for k := range hdrMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var canonHdrs strings.Builder
	for _, k := range keys {
		canonHdrs.WriteString(k)
		canonHdrs.WriteByte(':')
		canonHdrs.WriteString(strings.TrimSpace(hdrMap[k]))
		canonHdrs.WriteByte('\n')
	}
	signedHdrs := strings.Join(keys, ";")

	uri := req.URL.EscapedPath()
	if uri == "" {
		uri = "/"
	}
	canonReq := req.Method + "\n" + uri + "\n" + req.URL.RawQuery + "\n" + canonHdrs.String() + "\n" + signedHdrs + "\n" + payloadHash
	canonSum := sha256.Sum256([]byte(canonReq))

	scope := dateStamp + "/" + region + "/" + service + "/aws4_request"
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(canonSum[:])

	mac := func(key []byte, msg string) []byte {
		h := hmac.New(sha256.New, key)
		_, _ = h.Write([]byte(msg))
		return h.Sum(nil)
	}
	kDate := mac([]byte("AWS4"+creds.SecretAccessKey), dateStamp)
	kRegion := mac(kDate, region)
	kService := mac(kRegion, service)
	kSigning := mac(kService, "aws4_request")
	sig := hex.EncodeToString(mac(kSigning, stringToSign))

	req.Header.Set("Authorization", fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		creds.AccessKeyID, scope, signedHdrs, sig,
	))
}
