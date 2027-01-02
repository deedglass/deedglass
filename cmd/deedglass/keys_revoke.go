package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/deedglass/deedglass/internal/config"
	"github.com/deedglass/deedglass/internal/deed"
	"github.com/deedglass/deedglass/internal/httpx"
	"github.com/deedglass/deedglass/internal/ids"
	"github.com/deedglass/deedglass/internal/ledger"
	"github.com/deedglass/deedglass/internal/orgcrypto"
	"github.com/deedglass/deedglass/internal/store"
)

const keysRevokeFutureSkew = 5 * time.Minute

type lazyCallback struct {
	fn atomic.Pointer[func()]
}

func (l *lazyCallback) Set(fn func()) { l.fn.Store(&fn) }

func (l *lazyCallback) Call() {
	if fn := l.fn.Load(); fn != nil {
		(*fn)()
	}
}

type globalSealKeyRevoker interface {
	RevokeGlobalSealKey(ctx context.Context, id string, effective *time.Time, reason string, allowNoActive bool) (store.SealKeyRevokeResult, error)
}

var openOrgRevokeDB = func(ctx context.Context, u config.Secret) (*store.DB, error) {
	return store.Open(ctx, u, store.Options{})
}

var keysRevokeValues struct {
	kid           string
	reason        string
	effective     string
	allowNoActive bool
}

func keysRevokeFlags(fs *flag.FlagSet) {
	keysRevokeValues.kid = ""
	keysRevokeValues.reason = ""
	keysRevokeValues.effective = ""
	keysRevokeValues.allowNoActive = false
	fs.StringVar(&keysRevokeValues.kid, "kid", "", "seal key id to revoke (sk_…)")
	fs.StringVar(&keysRevokeValues.reason, "reason", "", "why the key is being revoked (required)")
	fs.StringVar(&keysRevokeValues.effective, "effective", "", "compromise/effective RFC 3339 timestamp (default now)")
	fs.BoolVar(&keysRevokeValues.allowNoActive, "allow-no-active-key", false, "allow revoking the sole active seal key")
}

func hasCtrlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func runKeysRevoke(ctx context.Context, e *Env, args []string) error {
	pos, err := mixedArgs("deedglass keys revoke", keysRevokeFlags, args)
	if err != nil {
		return err
	}
	kid := strings.TrimSpace(keysRevokeValues.kid)
	if kid == "" && len(pos) == 1 {
		kid = strings.TrimSpace(pos[0])
		pos = nil
	}
	if len(pos) > 0 {
		return usageErr(fmt.Errorf("deedglass keys revoke takes flags only (got %q)", pos[0]),
			`deedglass keys revoke --kid sk_… --reason "key compromised"`)
	}
	if kid == "" {
		return usageErr(errors.New("--kid is required"),
			`deedglass keys revoke --kid sk_… --reason "key compromised"`)
	}
	if ids.Check(ids.SealKey, kid) != nil {
		return usageErr(fmt.Errorf("%q isn't a seal key id (expected sk_…)", clean(kid)),
			`deedglass keys revoke --kid sk_01j9zq4m6e8r0t2v4x6z8b0d2f --reason "key compromised"`)
	}
	reason := strings.TrimSpace(keysRevokeValues.reason)
	if reason == "" {
		return usageErr(errors.New("--reason is required when revoking a seal key"),
			fmt.Sprintf(`deedglass keys revoke --kid %s --reason "compromised host"`, kid))
	}
	if len([]rune(reason)) > 500 || hasCtrlChars(reason) {
		return usageErr(errors.New("--reason must be 1 to 500 characters without control characters"),
			fmt.Sprintf(`deedglass keys revoke --kid %s --reason "compromised host"`, kid))
	}
	var effPtr *time.Time
	if raw := strings.TrimSpace(keysRevokeValues.effective); raw != "" {
		parsed, perr := time.Parse(time.RFC3339Nano, raw)
		if perr != nil {
			return usageErr(fmt.Errorf("--effective must be an RFC 3339 timestamp (got %q)", clean(raw)),
				`For example --effective 2026-10-02T08:00:00Z.`)
		}
		t := parsed.UTC().Truncate(time.Millisecond)
		if t.After(keysNow().Add(keysRevokeFutureSkew)) {
			return usageErr(errors.New("--effective cannot be more than 5 minutes in the future"),
				`Omit --effective to revoke as of now, or pass the compromise time.`)
		}
		effPtr = &t
	}

	cfg, err := loadFor(e, config.NeedDatabase)
	if err != nil {
		return err
	}
	if orgFlag := strings.TrimSpace(e.Globals.Org); orgFlag != "" {
		return runOrgSealKeyRevoke(ctx, e, cfg, kid, effPtr, reason, keysRevokeValues.allowNoActive)
	}
	ks, err := openKeys(ctx, cfg)
	if err != nil {
		return err
	}
	defer ks.Close()
	revoker, ok := ks.(globalSealKeyRevoker)
	if !ok {
		return errors.New("keys revoke: database store does not support global key revocation")
	}
	res, err := revoker.RevokeGlobalSealKey(ctx, kid, effPtr, reason, keysRevokeValues.allowNoActive)
	if err != nil {
		return sealKeyRevokeError(e, kid, err)
	}
	return writeSealKeyRevokeResult(e, res, nil)
}

func runOrgSealKeyRevoke(ctx context.Context, e *Env, cfg *config.Config, kid string, effective *time.Time, reason string, allowNoActive bool) error {
	octx, cancel := context.WithTimeout(ctx, openBudget)
	db, err := openOrgRevokeDB(octx, cfg.DatabaseURL)
	cancel()
	if err != nil {
		t := targetOf(cfg.DatabaseURL)
		return &ExitError{Code: ExitFailure, ErrCode: "database_unreachable",
			Err:  fmt.Errorf("Can't connect to %s as %s: %s", t.addr(), t.User, connectReason(err, cfg.DatabaseURL.Reveal())),
			Next: "Check that Postgres is running, or run deedglass init for a local stack."}
	}
	defer db.Close()
	org, err := pickOrg(ctx, e, db)
	if err != nil {
		return err
	}

	var oc *orgcrypto.Manager
	var led *ledger.Ledger
	if cfg.HasVault() {
		if m, merr := newOrgCrypto(db, nil, cfg, true); merr == nil {
			oc = m
			led = newLedger(db, nil, cfg, slog.New(slog.DiscardHandler), ledger.WithOrgCrypto(oc))
		}
	}

	var res store.SealKeyRevokeResult
	var deedID *string
	err = db.OrgTx(ctx, org.ID, func(ctx context.Context, tx pgx.Tx) error {
		var rerr error
		res, rerr = store.RevokeOrgSealKey(ctx, tx, org.ID, kid, effective, reason, allowNoActive)
		if rerr != nil || res.AlreadyRevoked {
			return rerr
		}
		if led == nil || res.Row.RevokedAt == nil {
			return nil
		}
		if oc != nil {
			oc.InvalidateOrg(org.ID.String())
		}
		data := map[string]any{
			"kid":              res.Row.ID,
			"alg":              res.Row.Alg,
			"revoked_at":       deed.FormatTime(*res.Row.RevokedAt),
			"remaining_active": res.RemainingActive,
		}
		if effective != nil {
			data["effective_at"] = deed.FormatTime(*effective)
		}
		sp, serr := tx.Begin(ctx)
		if serr != nil {
			return serr
		}
		env, lerr := led.RecordAdmin(ctx, sp, ledger.AdminEvent{
			Action: ledger.AdminSealKeyRevoked,
			Actor:  deed.Ref{Type: "system", ID: "operator"},
			Reason: reason,
			Target: &deed.Ref{Type: "seal_key", ID: res.Row.ID},
			Data:   data,
		})
		if lerr != nil {
			_ = sp.Rollback(ctx)
			// When --allow-no-active-key revokes the org's last signing key, no active Ed25519
			// key remains to seal the audit deed in the same transaction; keep the revocation.
			if res.RemainingActive == 0 && allowNoActive &&
				(errors.Is(lerr, orgcrypto.ErrOrgSealKeyMissing) || errors.Is(lerr, deed.ErrSealKeyRetired)) {
				return nil
			}
			return lerr
		}
		if cerr := sp.Commit(ctx); cerr != nil {
			return cerr
		}
		id := env.ID
		deedID = &id
		return nil
	})
	if err != nil {
		return sealKeyRevokeError(e, kid, err)
	}
	return writeSealKeyRevokeResult(e, res, deedID)
}

func sealKeyRevokeError(e *Env, kid string, err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return failNext(e, ExitFailure, "not_found", fmt.Sprintf("There's no seal key %s in that scope.", kid),
			"Run deedglass keys list to verify the seal key id and --org scope.")
	case errors.Is(err, store.ErrSoleActiveSealKey):
		return failNext(e, ExitFailure, "sole_active_seal_key", fmt.Sprintf("Seal key %s is the sole active key in its scope.", kid),
			"Generate or rotate to a replacement seal key first, or pass --allow-no-active-key.")
	default:
		if he := httpx.AsError(err); he != nil {
			return failNext(e, ExitFailure, string(he.Code), he.Message, "")
		}
		return &ExitError{Code: ExitFailure, ErrCode: "seal_key_revoke_failed",
			Err:  fmt.Errorf("The seal key was not revoked: %s", lastPart(err)),
			Next: "Nothing changed. Check the database connection and run deedglass keys revoke again."}
	}
}

func writeSealKeyRevokeResult(e *Env, res store.SealKeyRevokeResult, deedID *string) error {
	sk := deed.NewSealKey(res.Row.Record())
	if e.Globals.JSON {
		out := map[string]any{
			"object":           "seal_key_revocation",
			"key":              sk,
			"already_revoked":  res.AlreadyRevoked,
			"remaining_active": res.RemainingActive,
			"deed":             deedID,
		}
		return writeJSON(e, out)
	}
	s := e.Style
	if res.AlreadyRevoked {
		at := ""
		if sk.RevokedAt != nil {
			at = " (revoked at " + *sk.RevokedAt + ")"
		}
		fmt.Fprintln(e.Stdout, s.OKLine(fmt.Sprintf("Seal key %s was already revoked%s · no change", sk.ID, at)))
		return nil
	}
	revAt := ""
	if sk.RevokedAt != nil {
		revAt = *sk.RevokedAt
	}
	fmt.Fprintln(e.Stdout, s.OKLine(fmt.Sprintf("Seal key revoked · %s · %s", sk.ID, revAt)))
	if deedID != nil {
		fmt.Fprintf(e.Stdout, "  Record sealed · %s · %s\n", ledger.AdminSealKeyRevoked, *deedID)
	}
	if res.RemainingActive == 0 {
		fmt.Fprintln(e.Stdout, "  No active replacement key remains in this scope. Rotate or generate one before sealing new deeds.")
	}
	return nil
}
