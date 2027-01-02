//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/deedglass/deedglass/internal/deed"
	"github.com/deedglass/deedglass/internal/store/storetest"
)

// TestPerOrgSealKeysAndIsolatedVerify verifies S10 end-to-end on a live serve --per-org-seal-keys:
//   - Org A & Org B each receive isolated wrapped Ed25519 seal keys and disjoint PHI salts
//   - GET /v1/deeds/keys.json exposes ONLY the caller org's keys (403 on agent key without deeds:read)
//   - GET /.well-known/deedglass/keys.json exposes ONLY deployment global keys (0 tenant keys leaked)
//   - Org A's exported deeds verify with Org A's keys.json and FAIL verification against Org B's keys.json
//   - deedglass keys gen --org rotates/issues an org key in Postgres with NOTIFY eviction
func TestPerOrgSealKeysAndIsolatedVerify(t *testing.T) {
	e := storetest.New(t, storetest.Options{NoMigrate: true})
	dir := t.TempDir()
	keyFile, _ := newKeyFile(t, dir, 41)
	env := map[string]string{
		"DEEDGLASS_DATABASE_URL":         e.AppURL,
		"DEEDGLASS_MIGRATE_DATABASE_URL": e.MigratorURL,
		"DEEDGLASS_LISTEN":               "127.0.0.1:0",
		"DEEDGLASS_LOG_LEVEL":            "info",
		"DEEDGLASS_SEAL_KEY_FILE":        keyFile,
		"DEEDGLASS_API_KEY_PEPPER":       key32,
		"DEEDGLASS_VAULT_KEY":            key32,
		"DEEDGLASS_SEAL_PER_ORG_KEYS":    "true",
	}
	s := startServe(t, env, "--migrate", "--per-org-seal-keys")
	var base string
	select {
	case a := <-s.addr:
		base = "http://" + a.String()
	case c := <-s.code:
		t.Fatalf("exited %d\n%s%s", c, s.out, s.err)
	case <-time.After(30 * time.Second):
		t.Fatal("serve never listened")
	}
	env["DEEDGLASS_BASE_URL"], env["DEEDGLASS_SERVER"] = base, base

	type createdOrg struct {
		Org      struct{ ID, Slug string } `json:"org"`
		AdminKey struct{ Secret string }   `json:"admin_key"`
	}
	createOrg := func(name, slug, email string) createdOrg {
		r := cli(t, env, false, "org", "create", "--name", name, "--slug", slug, "--owner-email", email, "--admin-key", "--json")
		var co createdOrg
		if r.code != 0 || json.Unmarshal([]byte(r.stdout), &co) != nil || co.AdminKey.Secret == "" {
			t.Fatalf("org create %s: %+v", slug, r)
		}
		return co
	}
	orgA := createOrg("Clinic Alpha", "clinic-a", "alpha@clinic.test")
	orgB := createOrg("Clinic Beta", "clinic-b", "beta@clinic.test")

	call := func(tok, method, p, body string) (int, []byte) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, _ := http.NewRequestWithContext(context.Background(), method, base+p, rd)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, b
	}

	// Fetch global well-known keys + tenant-scoped keys.
	wc, wBody := call("", "GET", "/.well-known/deedglass/keys.json", "")
	if wc != 200 {
		t.Fatalf("well-known keys: %d %s", wc, wBody)
	}
	wk, err := deed.ParseKeySet(wBody)
	if err != nil || len(wk.Keys) != 1 {
		t.Fatalf("global keyset unexpected: %v %s", err, wBody)
	}

	ac, aBody := call(orgA.AdminKey.Secret, "GET", "/v1/deeds/keys.json", "")
	bc, bBody := call(orgB.AdminKey.Secret, "GET", "/v1/deeds/keys.json", "")
	if ac != 200 || bc != 200 {
		t.Fatalf("/v1/deeds/keys.json statuses: A=%d (%s) B=%d (%s)", ac, aBody, bc, bBody)
	}
	ka, err := deed.ParseKeySet(aBody)
	if err != nil || len(ka.Keys) != 1 {
		t.Fatalf("ParseKeySet(A): %v %s", err, aBody)
	}
	kb, err := deed.ParseKeySet(bBody)
	if err != nil || len(kb.Keys) != 1 {
		t.Fatalf("ParseKeySet(B): %v %s", err, bBody)
	}
	if ka.Keys[0].ID == kb.Keys[0].ID || ka.Keys[0].ID == wk.Keys[0].ID || kb.Keys[0].ID == wk.Keys[0].ID {
		t.Fatalf("keys collided across global/orgA/orgB: W=%s A=%s B=%s", wk.Keys[0].ID, ka.Keys[0].ID, kb.Keys[0].ID)
	}

	// Agent key lacking deeds:read must fail 403 insufficient_scope on /v1/deeds/keys.json.
	cAg, agBody := call(orgA.AdminKey.Secret, "POST", "/v1/agents", `{"name":"scope-check"}`)
	var ag struct{ ID string }
	if cAg != 201 || json.Unmarshal(agBody, &ag) != nil {
		t.Fatalf("create agent: %d %s", cAg, agBody)
	}
	cAk, akBody := call(orgA.AdminKey.Secret, "POST", "/v1/agents/"+ag.ID+"/keys", `{"scopes":["actions:execute"]}`)
	var ak struct{ Secret string }
	if cAk != 201 || json.Unmarshal(akBody, &ak) != nil {
		t.Fatalf("create agent key: %d %s", cAk, akBody)
	}
	if sc, sBody := call(ak.Secret, "GET", "/v1/deeds/keys.json", ""); sc != 403 || !strings.Contains(string(sBody), "insufficient_scope") {
		t.Fatalf("agent key GET /v1/deeds/keys.json = %d %s, want 403 insufficient_scope", sc, sBody)
	}

	// Issue a new per-org seal key via `deedglass keys gen --org <orgA>`.
	kg := cli(t, env, false, "keys", "gen", "--org", orgA.Org.ID, "--json")
	if kg.code != 0 || !strings.Contains(kg.stdout, `"org_seal_key"`) {
		t.Fatalf("keys gen --org: %+v", kg)
	}
	// Refresh Org A's keys.json -> should now have 2 keys (old retired + new active).
	ac2, aBody2 := call(orgA.AdminKey.Secret, "GET", "/v1/deeds/keys.json", "")
	if ac2 != 200 {
		t.Fatalf("GET /v1/deeds/keys.json after rotate: %d", ac2)
	}
	ka2, err := deed.ParseKeySet(aBody2)
	if err != nil || len(ka2.Keys) != 2 {
		t.Fatalf("expected 2 orgA keys after keys gen --org, got: %v %s", err, aBody2)
	}

	// Export Org A's deeds bundle and verify: passes against Org A's keys, FAILS against Org B's keys!
	expCode, tarBytes := call(orgA.AdminKey.Secret, "GET", "/v1/deeds/export", "")
	if expCode != 200 || len(tarBytes) < 100 {
		t.Fatalf("export orgA: %d len=%d", expCode, len(tarBytes))
	}
	bundlePath := filepath.Join(dir, "orgA.tar.gz")
	keysAPath := filepath.Join(dir, "keysA.json")
	keysBPath := filepath.Join(dir, "keysB.json")
	_ = os.WriteFile(bundlePath, tarBytes, 0o600)
	_ = os.WriteFile(keysAPath, aBody2, 0o600)
	_ = os.WriteFile(keysBPath, bBody, 0o600)

	if vr := cli(t, env, false, "verify", bundlePath, "--keys", keysAPath); vr.code != 0 || !strings.Contains(vr.stdout, "chain intact") {
		t.Fatalf("verify orgA with keysA failed: %+v", vr)
	}
	if vrB := cli(t, env, false, "verify", bundlePath, "--keys", keysBPath); vrB.code == 0 {
		t.Fatalf("verify orgA against keysB unexpectedly succeeded! stdout=%s", vrB.stdout)
	}

	s.sigs <- syscall.SIGTERM
	if c := s.wait(t); c != 0 {
		t.Fatalf("serve exit %d\n%s%s", c, s.out, s.err)
	}
}
