// Package kms implements external Hardware/Cloud KMS KEKProviders (AWS KMS and HashiCorp Vault
// Transit) over internal/connector/egress without external SDK dependencies (S11).
package kms

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/deedglass/deedglass/internal/config"
	"github.com/deedglass/deedglass/internal/connector/egress"
	"github.com/deedglass/deedglass/internal/vault"
)

const (
	ProviderLocal = "local"
	ProviderAWS   = "aws"
	ProviderVault = "vault"

	// DefaultTimeout bounds every external KMS HTTP round-trip so hanging KMS endpoints fail
	// closed cleanly rather than pinning database transactions or gate workers.
	DefaultTimeout   = 4 * time.Second
	MaxResponseBytes = 1 << 20
	maxKEKIDLen      = 256
)

// ErrUnavailable marks any transient KMS/network/timeout failure ("kms_unavailable").
var ErrUnavailable = errors.New("kms_unavailable: external KMS provider did not respond cleanly")

type unavailableErr struct {
	provider string
	status   int
	detail   string
	err      error
}

func (e *unavailableErr) Error() string {
	if e.status > 0 {
		return fmt.Sprintf("kms_unavailable (%s HTTP %d): %s", e.provider, e.status, e.detail)
	}
	return fmt.Sprintf("kms_unavailable (%s): %s", e.provider, e.detail)
}

func (e *unavailableErr) Is(target error) bool {
	return target == ErrUnavailable || target == vault.ErrKMSUnavailable
}

func (e *unavailableErr) Unwrap() error { return e.err }

// Config configures a KEKProvider backed by local Ring, AWS KMS, or HashiCorp Vault Transit.
type Config struct {
	Provider       string
	KeyID          string
	AWSRegion      string
	KMSEndpoint    string
	VaultAddr      string
	VaultMount     string
	VaultToken     string
	VaultNamespace string
	AWSCredentials AWSCredentials
}

// AWSCredentials holds optional static IAM credentials (otherwise env / IRSA WebIdentity is used).
type AWSCredentials struct {
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
}

// Option customizes KMS provider construction.
type Option func(*options)

type options struct {
	egress       *egress.Policy
	client       *http.Client
	timeout      time.Duration
	fallbackRing *vault.Ring
}

// WithEgress supplies the deployment's SSRF-guarded egress policy.
func WithEgress(p *egress.Policy) Option { return func(o *options) { o.egress = p } }

// WithHTTPClient overrides the HTTP client (primarily for hermetic TLS tests via egress.Wrap).
func WithHTTPClient(c *http.Client) Option { return func(o *options) { o.client = c } }

// WithTimeout overrides DefaultTimeout (capped/bounded at <= DefaultTimeout when <= 0 uses DefaultTimeout).
func WithTimeout(d time.Duration) Option { return func(o *options) { o.timeout = d } }

// WithFallbackRing supplies an optional local DEEDGLASS_VAULT_KEY ring for zero-downtime unwrapping
// and vault.Rewrap migration onto external KMS keys.
func WithFallbackRing(r *vault.Ring) Option { return func(o *options) { o.fallbackRing = r } }

// NewFromConfig builds the KEKProvider described by cfg. Returns nil, nil when neither local ring
// nor external KMS is configured.
func NewFromConfig(cfg *config.Config, eg *egress.Policy, opts ...Option) (vault.KEKProvider, error) {
	if cfg == nil {
		return nil, nil
	}
	var allOpts []Option
	if eg != nil {
		allOpts = append(allOpts, WithEgress(eg))
	}
	var fallback *vault.Ring
	if cfg.VaultKey.IsSet() {
		r, err := vault.NewRing(cfg.VaultKey.Reveal())
		if err != nil {
			return nil, err
		}
		fallback = r
	}
	p := cfg.Vault.KMSProvider
	if p == "" || p == ProviderLocal {
		if fallback == nil {
			return nil, nil
		}
		return fallback, nil
	}
	if fallback != nil {
		allOpts = append(allOpts, WithFallbackRing(fallback))
	}
	allOpts = append(allOpts, opts...)
	return New(Config{
		Provider:    p,
		KeyID:       cfg.Vault.KMSKeyID,
		AWSRegion:   cfg.Vault.AWSRegion,
		KMSEndpoint: cfg.Vault.KMSEndpoint,
		VaultAddr:   cfg.Vault.VaultAddr,
		VaultMount:  cfg.Vault.VaultMount,
		VaultToken:  cfg.VaultToken.Reveal(),
	}, allOpts...)
}

// New constructs a KEKProvider for local, aws, or vault.
func New(cfg Config, opts ...Option) (vault.KEKProvider, error) {
	var o options
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}
	timeout := o.timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	client := o.client
	if client == nil {
		pol := o.egress
		if pol == nil {
			pol = &egress.Policy{Env: egress.EnvProd}
		}
		client = pol.Client(egress.ClientOptions{
			Timeout:          timeout,
			HeaderTimeout:    timeout,
			MaxResponseBytes: MaxResponseBytes,
			Redirects:        egress.RedirectNone,
		})
	}
	provider := cfg.Provider
	if provider == "" {
		provider = ProviderLocal
	}
	var primary vault.KeyStatusProvider
	var err error
	switch provider {
	case ProviderLocal:
		if o.fallbackRing == nil {
			return nil, vault.ErrNoVault
		}
		return o.fallbackRing, nil
	case ProviderAWS:
		primary, err = newAWS(cfg, client, timeout)
	case ProviderVault:
		primary, err = newVaultTransit(cfg, client, timeout)
	default:
		return nil, fmt.Errorf("vault/kms: unknown provider %q", provider)
	}
	if err != nil {
		return nil, err
	}
	if o.fallbackRing != nil {
		return &MultiProvider{primary: primary, fallback: o.fallbackRing}, nil
	}
	return primary, nil
}

// MultiProvider wraps with Primary and unwraps via Primary or optional fallback Ring for live Rewrap.
type MultiProvider struct {
	primary  vault.KeyStatusProvider
	fallback *vault.Ring
}

var _ vault.KeyStatusProvider = (*MultiProvider)(nil)

func (m *MultiProvider) ActiveID() string { return m.primary.ActiveID() }

func (m *MultiProvider) KnownIDs() []string {
	ids := append([]string(nil), m.primary.KnownIDs()...)
	if m.fallback != nil {
		ids = append(ids, m.fallback.IDs()...)
	}
	return ids
}

func (m *MultiProvider) HasKEK(id string) bool {
	if m.primary.HasKEK(id) {
		return true
	}
	return m.fallback != nil && m.fallback.Has(id)
}

func (m *MultiProvider) Wrap(ctx context.Context, dek, aad []byte) (string, []byte, error) {
	return m.primary.Wrap(ctx, dek, aad)
}

func (m *MultiProvider) Unwrap(ctx context.Context, kekID string, wrapped, aad []byte) ([]byte, error) {
	if m.primary.HasKEK(kekID) {
		return m.primary.Unwrap(ctx, kekID, wrapped, aad)
	}
	if m.fallback != nil && m.fallback.Has(kekID) {
		return m.fallback.Unwrap(ctx, kekID, wrapped, aad)
	}
	return nil, &vault.UnknownKEKError{KEKID: kekID}
}

// postBounded executes req inside a bounded <= timeout context via client and reads at most MaxResponseBytes.
func postBounded(ctx context.Context, client *http.Client, timeout time.Duration, provider, endpoint string, body []byte, setHeaders func(*http.Request) error) (int, []byte, error) {
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, nil, fmt.Errorf("vault/kms (%s): build request: %w", provider, err)
	}
	if err := setHeaders(req); err != nil {
		return 0, nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, &unavailableErr{provider: provider, detail: sanitizeNetErr(err), err: err}
	}
	defer res.Body.Close()
	raw, rerr := egress.ReadBody(io.LimitReader(res.Body, MaxResponseBytes+1), MaxResponseBytes)
	if rerr != nil {
		return res.StatusCode, nil, &unavailableErr{provider: provider, status: res.StatusCode, detail: "response exceeded limit or read error", err: rerr}
	}
	return res.StatusCode, raw, nil
}

func sanitizeNetErr(err error) string {
	var be *egress.BlockedError
	if errors.As(err, &be) {
		return be.AgentMessage()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout after call budget"
	}
	return vault.Scrub(err.Error())
}

func checkKEKIDBounds(id string) error {
	if id == "" || len(id) > maxKEKIDLen {
		return fmt.Errorf("vault/kms: kek_id length %d outside 1..%d", len(id), maxKEKIDLen)
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x20 || id[i] == 0x7f {
			return errors.New("vault/kms: kek_id contains control characters")
		}
	}
	return nil
}

func isTransientHTTP(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusPreconditionFailed || status >= http.StatusInternalServerError
}

func isValidWrappedLen(b []byte) bool {
	return len(b) > 0 && len(b) <= vault.MaxWrappedBlobLen
}

func trimZero(s string) string { return strings.TrimSpace(s) }
