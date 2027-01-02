package kms

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/deedglass/deedglass/internal/vault"
)

// VaultTransitProvider implements vault.KeyStatusProvider over HashiCorp Vault Transit API.
type VaultTransitProvider struct {
	addr      string
	mount     string
	keyName   string
	kekID     string
	token     string
	namespace string
	client    *http.Client
	timeout   time.Duration
}

var _ vault.KeyStatusProvider = (*VaultTransitProvider)(nil)

func newVaultTransit(cfg Config, client *http.Client, timeout time.Duration) (*VaultTransitProvider, error) {
	addr := strings.TrimRight(strings.TrimSpace(cfg.VaultAddr), "/")
	mount := strings.Trim(strings.TrimSpace(cfg.VaultMount), "/")
	if mount == "" {
		mount = "transit"
	}
	keyName := strings.TrimSpace(cfg.KeyID)
	token := cfg.VaultToken
	if addr == "" {
		return nil, errors.New("vault/kms (vault): vault_addr is required")
	}
	if keyName == "" {
		return nil, errors.New("vault/kms (vault): kms_key_id is required")
	}
	if token == "" {
		return nil, errors.New("vault/kms (vault): vault_token is required")
	}
	kekID := "vault-transit:" + mount + ":" + keyName
	if err := checkKEKIDBounds(kekID); err != nil {
		return nil, err
	}
	return &VaultTransitProvider{
		addr:      addr,
		mount:     mount,
		keyName:   keyName,
		kekID:     kekID,
		token:     token,
		namespace: strings.TrimSpace(cfg.VaultNamespace),
		client:    client,
		timeout:   timeout,
	}, nil
}

func (p *VaultTransitProvider) ActiveID() string      { return p.kekID }
func (p *VaultTransitProvider) KnownIDs() []string    { return []string{p.kekID} }
func (p *VaultTransitProvider) HasKEK(id string) bool { return id == p.kekID }

func (p *VaultTransitProvider) endpoint(op string) string {
	return p.addr + "/v1/" + p.mount + "/" + op + "/" + url.PathEscape(p.keyName)
}

func (p *VaultTransitProvider) Wrap(ctx context.Context, dek, aad []byte) (string, []byte, error) {
	if len(dek) != vault.OrgSecretLen || len(aad) == 0 {
		return "", nil, vault.ErrIntegrity
	}
	body, err := json.Marshal(map[string]string{
		"plaintext":       base64.StdEncoding.EncodeToString(dek),
		"associated_data": base64.StdEncoding.EncodeToString(aad),
	})
	if err != nil {
		return "", nil, err
	}
	defer clear(body)

	status, raw, err := p.callTransit(ctx, "encrypt", body)
	if err != nil {
		return "", nil, err
	}
	if status != http.StatusOK {
		return "", nil, classifyVaultError(status, raw, false)
	}
	var resp struct {
		Data struct {
			Ciphertext string `json:"ciphertext"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", nil, fmt.Errorf("vault/kms (vault): malformed encrypt response: %w", err)
	}
	ct := []byte(resp.Data.Ciphertext)
	if !strings.HasPrefix(resp.Data.Ciphertext, "vault:") || !isValidWrappedLen(ct) {
		return "", nil, errors.New("vault/kms (vault): invalid transit ciphertext returned")
	}
	return p.kekID, ct, nil
}

func (p *VaultTransitProvider) Unwrap(ctx context.Context, kekID string, wrapped, aad []byte) ([]byte, error) {
	if !p.HasKEK(kekID) {
		return nil, &vault.UnknownKEKError{KEKID: kekID}
	}
	if !isValidWrappedLen(wrapped) || len(aad) == 0 {
		return nil, vault.ErrIntegrity
	}
	body, err := json.Marshal(map[string]string{
		"ciphertext":      string(wrapped),
		"associated_data": base64.StdEncoding.EncodeToString(aad),
	})
	if err != nil {
		return nil, err
	}
	status, raw, err := p.callTransit(ctx, "decrypt", body)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, classifyVaultError(status, raw, true)
	}
	var resp struct {
		Data struct {
			Plaintext string `json:"plaintext"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, vault.ErrIntegrity
	}
	dek, err := base64.StdEncoding.DecodeString(resp.Data.Plaintext)
	if err != nil || len(dek) != vault.OrgSecretLen {
		clear(dek)
		return nil, vault.ErrIntegrity
	}
	return dek, nil
}

func (p *VaultTransitProvider) callTransit(ctx context.Context, op string, body []byte) (int, []byte, error) {
	return postBounded(ctx, p.client, p.timeout, ProviderVault, p.endpoint(op), body, func(r *http.Request) error {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Vault-Token", p.token)
		if p.namespace != "" {
			r.Header.Set("X-Vault-Namespace", p.namespace)
		}
		return nil
	})
}

func classifyVaultError(status int, raw []byte, decrypt bool) error {
	var parsed struct {
		Errors []string `json:"errors"`
	}
	_ = json.Unmarshal(raw, &parsed)
	joined := vault.Scrub(strings.Join(parsed.Errors, "; "))
	if isTransientHTTP(status) {
		return &unavailableErr{provider: ProviderVault, status: status, detail: joined}
	}
	if decrypt && status == http.StatusBadRequest {
		return vault.ErrIntegrity
	}
	if joined == "" {
		joined = http.StatusText(status)
	}
	return fmt.Errorf("vault/kms (vault): HTTP %d: %s", status, joined)
}
