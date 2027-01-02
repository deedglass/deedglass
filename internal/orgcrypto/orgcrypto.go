// Package orgcrypto manages per-organization cryptographic material (S10):
//   - Wrapped per-org Ed25519 (+ optional ML-DSA-65) seal keys stored in deedglass.seal_keys
//     with AEAD associated data bound strictly to (org_id, seal_key_id).
//   - Wrapped 32-byte per-org PHI digest salts stored in deedglass.org_crypto_secrets with AEAD
//     associated data bound strictly to org_id.
//
// Reads and signing keys are cached per org_id in memory with LISTEN/NOTIFY invalidation across
// replicas so Gate and Ledger sealing avoid extra round trips on the hot path.
package orgcrypto

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/deedglass/deedglass/internal/deed"
	"github.com/deedglass/deedglass/internal/ids"
	"github.com/deedglass/deedglass/internal/store"
	"github.com/deedglass/deedglass/internal/vault"
)

// ErrOrgSealKeyMissing is returned fail-closed when an org requires or owns per-org seal keys
// and has no usable active/overlapping seal key (never falling back to another org or global key).
var ErrOrgSealKeyMissing = errors.New("orgcrypto: organization has no usable active seal key")

type cachedOrgSigner struct {
	keyID  string
	pqID   string
	sealer *deed.Sealer
	signer deed.Signer
	pq     deed.AlgSigner
	at     time.Time
}

// Manager resolves, provisions, caches, and unwraps per-org seal keys and PHI digest salts.
type Manager struct {
	db             *store.DB
	kek            vault.KEKProvider
	perOrgSealKeys bool
	lazyBackfill   bool
	fallback       deed.Signer
	fallbackPQ     deed.AlgSigner
	fallbackSealer *deed.Sealer
	ttl            time.Duration
	rand           io.Reader

	mu      sync.RWMutex
	signers map[ids.OrgID]*cachedOrgSigner
	salts   map[ids.OrgID][]byte
}

// Option configures a Manager.
type Option func(*Manager)

// WithPerOrgSealKeys requires every org to seal strictly with its own org-scoped key in seal_keys
// (never falling back to global deployment keys).
func WithPerOrgSealKeys(on bool) Option {
	return func(m *Manager) { m.perOrgSealKeys = on }
}

// WithFallbackSigner configures the deployment-wide fallback signer used ONLY for orgs that do
// not use per-org keys when WithPerOrgSealKeys(false).
func WithFallbackSigner(signer deed.Signer, pq deed.AlgSigner) Option {
	return func(m *Manager) {
		m.fallback = signer
		m.fallbackPQ = pq
		if signer != nil {
			if pq != nil {
				m.fallbackSealer = deed.NewSealer(signer, deed.WithExtraSigners(pq))
			} else {
				m.fallbackSealer = deed.NewSealer(signer)
			}
		}
	}
}

// WithLazyBackfill controls whether writable OrgTx paths lazily provision missing secrets for
// pre-0035 orgs on first write.
func WithLazyBackfill(on bool) Option {
	return func(m *Manager) { m.lazyBackfill = on }
}

// WithCacheTTL overrides the in-memory signer cache lifetime (default 15s; NOTIFY also evicts).
func WithCacheTTL(d time.Duration) Option {
	return func(m *Manager) { m.ttl = d }
}

// New constructs a Manager backed by db and kek (kek may be nil in dev/test modes without VAULT_KEY).
func New(db *store.DB, kek vault.KEKProvider, opts ...Option) *Manager {
	m := &Manager{
		db:           db,
		kek:          kek,
		lazyBackfill: kek != nil,
		ttl:          15 * time.Second,
		rand:         rand.Reader,
		signers:      make(map[ids.OrgID]*cachedOrgSigner),
		salts:        make(map[ids.OrgID][]byte),
	}
	for _, o := range opts {
		o(m)
	}
	return m
}

// InvalidateOrg evicts one org's cached signer and PHI salt on rotation or NOTIFY events.
func (m *Manager) InvalidateOrg(raw string) {
	if m == nil {
		return
	}
	if raw == "" {
		m.InvalidateAll()
		return
	}
	org, err := ids.Parse[ids.OrgKind](raw)
	if err != nil {
		return
	}
	m.mu.Lock()
	delete(m.signers, org)
	delete(m.salts, org)
	m.mu.Unlock()
}

// InvalidateAll drops every cached signer and PHI salt across all orgs (after LISTEN reconnect).
func (m *Manager) InvalidateAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	clear(m.signers)
	clear(m.salts)
	m.mu.Unlock()
}

// EnsureOrgTx provisions org's PHI digest salt (whenever kek is configured) and, when
// WithPerOrgSealKeys(true), provisions its initial Ed25519 org seal key before org.created seals.
func (m *Manager) EnsureOrgTx(ctx context.Context, tx pgx.Tx, org ids.OrgID) error {
	if m == nil || m.kek == nil {
		if m != nil && m.perOrgSealKeys {
			return vault.ErrNoVault
		}
		return nil
	}
	if _, _, err := m.ensurePHISaltTx(ctx, tx, org); err != nil {
		return err
	}
	if m.perOrgSealKeys {
		rows, err := store.ReadOrgSealKeyRecords(ctx, tx, org)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			if _, err := m.createOrgKeyTx(ctx, tx, org, deed.AlgEd25519, 0, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// ProvisionOrgKeyTx generates a new wrapped org seal key inside tx (rotating active keys of alg
// with overlap when rotate is true) and broadcasts NOTIFY deedglass_sealkeys on commit.
func (m *Manager) ProvisionOrgKeyTx(ctx context.Context, tx pgx.Tx, org ids.OrgID, alg string, overlap time.Duration, rotate bool) (store.OrgSealKeyRow, []store.SealKeyRow, error) {
	if m == nil || m.kek == nil {
		return store.OrgSealKeyRow{}, nil, vault.ErrNoVault
	}
	if _, _, err := m.ensurePHISaltTx(ctx, tx, org); err != nil {
		return store.OrgSealKeyRow{}, nil, err
	}
	if alg == "" {
		alg = deed.AlgEd25519
	}
	seed := make([]byte, vault.OrgSecretLen)
	defer clear(seed)
	if _, err := io.ReadFull(m.rand, seed); err != nil {
		return store.OrgSealKeyRow{}, nil, err
	}
	kid := ids.New[ids.SealKeyKind]().String()
	var pub []byte
	switch alg {
	case deed.AlgEd25519:
		s, err := deed.NewFileSigner(kid, seed)
		if err != nil {
			return store.OrgSealKeyRow{}, nil, err
		}
		pub = s.PublicKey()
	case deed.AlgMLDSA65:
		s, err := deed.NewMLDSASigner(kid, seed)
		if err != nil {
			return store.OrgSealKeyRow{}, nil, err
		}
		pub = s.PublicKeyBytes()
	default:
		return store.OrgSealKeyRow{}, nil, fmt.Errorf("orgcrypto: unsupported seal algorithm %q", alg)
	}
	kekID, wrapped, err := vault.WrapSecret(ctx, m.kek, seed, vault.AADOrgSealKey(org, kid))
	if err != nil {
		return store.OrgSealKeyRow{}, nil, err
	}
	var (
		created store.OrgSealKeyRow
		retired []store.SealKeyRow
	)
	if rotate {
		created, retired, err = store.RotateOrgSealKey(ctx, tx, org, kid, alg, pub, wrapped, kekID, 1, overlap)
	} else {
		created, err = store.InsertOrgSealKey(ctx, tx, org, kid, alg, pub, wrapped, kekID, 1)
	}
	if err != nil {
		return store.OrgSealKeyRow{}, nil, err
	}
	if err := store.NotifySealKeys(ctx, tx, org.String()); err != nil {
		return store.OrgSealKeyRow{}, nil, err
	}
	m.InvalidateOrg(org.String())
	return created, retired, nil
}

func (m *Manager) createOrgKeyTx(ctx context.Context, tx pgx.Tx, org ids.OrgID, alg string, overlap time.Duration, notify bool) (store.OrgSealKeyRow, error) {
	seed := make([]byte, vault.OrgSecretLen)
	defer clear(seed)
	if _, err := io.ReadFull(m.rand, seed); err != nil {
		return store.OrgSealKeyRow{}, err
	}
	kid := ids.New[ids.SealKeyKind]().String()
	s, err := deed.NewFileSigner(kid, seed)
	if err != nil {
		return store.OrgSealKeyRow{}, err
	}
	kekID, wrapped, err := vault.WrapSecret(ctx, m.kek, seed, vault.AADOrgSealKey(org, kid))
	if err != nil {
		return store.OrgSealKeyRow{}, err
	}
	row, err := store.InsertOrgSealKey(ctx, tx, org, kid, alg, s.PublicKey(), wrapped, kekID, 1)
	if err != nil {
		return store.OrgSealKeyRow{}, err
	}
	if notify {
		_ = store.NotifySealKeys(ctx, tx, org.String())
	}
	_ = overlap
	return row, nil
}

// SealerForOrgTx resolves the Sealer and primary Signer for org inside an active writable OrgTx.
// When an org owns rows in seal_keys (or WithPerOrgSealKeys(true)), it strictly unwraps and uses
// the org's own key (failing closed with ErrOrgSealKeyMissing / vault.ErrIntegrity on any failure).
func (m *Manager) SealerForOrgTx(ctx context.Context, tx pgx.Tx, org ids.OrgID) (*deed.Sealer, deed.Signer, error) {
	if m == nil {
		return nil, nil, ErrOrgSealKeyMissing
	}
	if c := m.cachedSigner(org); c != nil {
		return c.sealer, c.signer, nil
	}
	rows, err := store.ReadOrgSealKeyRecords(ctx, tx, org)
	if err != nil {
		return nil, nil, err
	}
	if len(rows) == 0 {
		if m.perOrgSealKeys {
			if m.lazyBackfill && m.kek != nil {
				var hasDeeds bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM deedglass.deeds WHERE org_id = $1)`, org).Scan(&hasDeeds); err != nil {
					return nil, nil, err
				}
				if !hasDeeds {
					row, err := m.createOrgKeyTx(ctx, tx, org, deed.AlgEd25519, 0, false)
					if err != nil {
						return nil, nil, err
					}
					c, err := m.buildSignerFromRows(ctx, org, []store.OrgSealKeyRow{row})
					if err != nil {
						return nil, nil, err
					}
					return c.sealer, c.signer, nil
				}
			}
			return nil, nil, ErrOrgSealKeyMissing
		}
		if m.fallbackSealer != nil {
			return m.fallbackSealer, m.fallback, nil
		}
		return nil, nil, nil
	}
	c, err := m.buildSignerFromRows(ctx, org, rows)
	if err != nil {
		return nil, nil, err
	}
	m.storeCachedSigner(org, c)
	return c.sealer, c.signer, nil
}

// SignersForOrg resolves org's read-only primary Ed25519 (+ optional PQ) signers for COSE and bundle
// manifests, using cached signers or an OrgReadTx without mutating database state.
func (m *Manager) SignersForOrg(ctx context.Context, org ids.OrgID) (deed.Signer, deed.AlgSigner, error) {
	if m == nil {
		return nil, nil, ErrOrgSealKeyMissing
	}
	if c := m.cachedSigner(org); c != nil {
		return c.signer, c.pq, nil
	}
	var rows []store.OrgSealKeyRow
	if err := m.db.OrgReadTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rows, err = store.ReadOrgSealKeyRecords(ctx, tx, org)
		return err
	}); err != nil {
		return nil, nil, err
	}
	if len(rows) == 0 {
		if m.perOrgSealKeys {
			return nil, nil, ErrOrgSealKeyMissing
		}
		return m.fallback, m.fallbackPQ, nil
	}
	c, err := m.buildSignerFromRows(ctx, org, rows)
	if err != nil {
		return nil, nil, err
	}
	m.storeCachedSigner(org, c)
	return c.signer, c.pq, nil
}

func pickUsableKey(rows []store.OrgSealKeyRow, alg string) (store.OrgSealKeyRow, bool) {
	for _, r := range rows {
		if r.Alg == alg && r.Status == deed.KeyActive && r.RevokedAt == nil {
			return r, true
		}
	}
	for _, r := range rows {
		if r.Alg == alg && r.Status == deed.KeyRetired && r.RevokedAt == nil {
			return r, true
		}
	}
	return store.OrgSealKeyRow{}, false
}

func (m *Manager) buildSignerFromRows(ctx context.Context, org ids.OrgID, rows []store.OrgSealKeyRow) (*cachedOrgSigner, error) {
	edRow, ok := pickUsableKey(rows, deed.AlgEd25519)
	if !ok {
		return nil, ErrOrgSealKeyMissing
	}
	if edRow.KEKID == nil || len(edRow.WrappedPrivateKey) == 0 {
		return nil, ErrOrgSealKeyMissing
	}
	seed, err := vault.UnwrapSecret(ctx, m.kek, *edRow.KEKID, edRow.WrappedPrivateKey, vault.AADOrgSealKey(org, edRow.ID))
	if err != nil {
		return nil, err
	}
	defer clear(seed)
	edSigner, err := deed.NewFileSigner(edRow.ID, seed)
	if err != nil {
		return nil, err
	}

	var pqSigner *deed.MLDSASigner
	if pqRow, hasPQ := pickUsableKey(rows, deed.AlgMLDSA65); hasPQ {
		if pqRow.KEKID == nil || len(pqRow.WrappedPrivateKey) == 0 {
			return nil, ErrOrgSealKeyMissing
		}
		pqSeed, err := vault.UnwrapSecret(ctx, m.kek, *pqRow.KEKID, pqRow.WrappedPrivateKey, vault.AADOrgSealKey(org, pqRow.ID))
		if err != nil {
			return nil, err
		}
		defer clear(pqSeed)
		pqSigner, err = deed.NewMLDSASigner(pqRow.ID, pqSeed)
		if err != nil {
			return nil, err
		}
	}
	var sealer *deed.Sealer
	var pqIface deed.AlgSigner
	var pqID string
	if pqSigner != nil {
		pqIface = pqSigner
		pqID = pqSigner.KeyID()
		sealer = deed.NewSealer(edSigner, deed.WithExtraSigners(pqSigner))
	} else {
		sealer = deed.NewSealer(edSigner)
	}
	return &cachedOrgSigner{keyID: edRow.ID, pqID: pqID, sealer: sealer, signer: edSigner, pq: pqIface, at: time.Now()}, nil
}

func (m *Manager) cachedSigner(org ids.OrgID) *cachedOrgSigner {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.signers[org]
	if !ok {
		return nil
	}
	if m.ttl > 0 && time.Since(c.at) >= m.ttl {
		return nil
	}
	return c
}

func (m *Manager) storeCachedSigner(org ids.OrgID, c *cachedOrgSigner) {
	m.mu.Lock()
	m.signers[org] = c
	m.mu.Unlock()
}

// PHISaltForOrg returns org's 32-byte PHI digest salt (lazily provisioning & persisting it if absent
// when kek is configured), returning nil when vault keys are disabled.
func (m *Manager) PHISaltForOrg(ctx context.Context, org ids.OrgID) ([]byte, error) {
	if m == nil || m.kek == nil {
		return nil, nil
	}
	if s := m.cachedSalt(org); s != nil {
		return s, nil
	}
	var row store.OrgCryptoSecretRow
	err := m.db.OrgReadTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		var rerr error
		row, rerr = store.GetOrgCryptoSecret(ctx, tx, org)
		return rerr
	})
	if err == nil {
		salt, uerr := vault.UnwrapSecret(ctx, m.kek, row.KEKID, row.PHISaltWrapped, vault.AADOrgPHISalt(org))
		if uerr != nil {
			return nil, uerr
		}
		m.storeCachedSalt(org, salt)
		return append([]byte(nil), salt...), nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	var out []byte
	if err := m.db.OrgTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		var created bool
		var serr error
		out, created, serr = m.ensurePHISaltTx(ctx, tx, org)
		_ = created
		return serr
	}); err != nil {
		return nil, err
	}
	m.storeCachedSalt(org, out)
	return append([]byte(nil), out...), nil
}

// PHISaltForOrgTx returns org's 32-byte PHI digest salt inside an active writable OrgTx, lazily
// generating and storing a wrapped salt if absent.
func (m *Manager) PHISaltForOrgTx(ctx context.Context, tx pgx.Tx, org ids.OrgID) ([]byte, error) {
	if m == nil || m.kek == nil {
		return nil, nil
	}
	if s := m.cachedSalt(org); s != nil {
		return s, nil
	}
	salt, created, err := m.ensurePHISaltTx(ctx, tx, org)
	if err != nil {
		return nil, err
	}
	if !created {
		m.storeCachedSalt(org, salt)
	}
	return append([]byte(nil), salt...), nil
}

func (m *Manager) ensurePHISaltTx(ctx context.Context, tx pgx.Tx, org ids.OrgID) ([]byte, bool, error) {
	row, err := store.GetOrgCryptoSecret(ctx, tx, org)
	if err == nil {
		salt, uerr := vault.UnwrapSecret(ctx, m.kek, row.KEKID, row.PHISaltWrapped, vault.AADOrgPHISalt(org))
		return salt, false, uerr
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, false, err
	}
	salt := make([]byte, vault.OrgSecretLen)
	if _, err := io.ReadFull(m.rand, salt); err != nil {
		clear(salt)
		return nil, false, err
	}
	kekID, wrapped, err := vault.WrapSecret(ctx, m.kek, salt, vault.AADOrgPHISalt(org))
	if err != nil {
		clear(salt)
		return nil, false, err
	}
	if err := store.InsertOrgCryptoSecretIfAbsent(ctx, tx, org, wrapped, kekID, 1); err != nil {
		clear(salt)
		return nil, false, err
	}
	// Re-read inside tx so concurrent writers see the single committed salt row cleanly.
	row, err = store.GetOrgCryptoSecret(ctx, tx, org)
	if err != nil {
		clear(salt)
		return nil, false, err
	}
	clear(salt)
	unwrapped, err := vault.UnwrapSecret(ctx, m.kek, row.KEKID, row.PHISaltWrapped, vault.AADOrgPHISalt(org))
	return unwrapped, true, err
}

func (m *Manager) cachedSalt(org ids.OrgID) []byte {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.salts[org]
	if !ok {
		return nil
	}
	return append([]byte(nil), s...)
}

func (m *Manager) storeCachedSalt(org ids.OrgID, salt []byte) {
	m.mu.Lock()
	m.salts[org] = append([]byte(nil), salt...)
	m.mu.Unlock()
}
