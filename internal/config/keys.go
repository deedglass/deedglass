package config

// The key table. Every DEEDGLASS_* setting is declared here once; config print, unknown-name
// detection, did-you-mean and the table in docs/CONFIG.md all derive from it (TestDocsTable fails
// when the docs drift). A new setting is one row here, in the session that needs it.

// Kind is how a key's value is parsed.
type Kind int

const (
	KindString Kind = iota
	KindSecret
	KindEnum
	KindInt
	KindBool
	KindURL
	KindCIDRList
	KindPath
	KindListen
	KindPostgresURL
)

// Key describes one setting.
type Key struct {
	Name     string   // DEEDGLASS_DATABASE_URL
	Kind     Kind     // how the value is parsed
	Default  string   // "" means no default
	Secret   bool     // redacted everywhere; refused in deedglass.yaml in prod
	Client   bool     // read by the CLI, MCP commands and SDKs; `serve` ignores it
	DevOnly  bool     // refused in prod when set
	Enum     []string // allowed values for KindEnum
	Commands string   // who needs it, for the docs
	Doc      string   // one sentence for the docs
	Owner    string   // the session that added it
}

// YAMLName is the key's name in deedglass.yaml: the env name without the prefix, lowercased.
func (k Key) YAMLName() string { return yamlName(k.Name) }

const envPrefix = "DEEDGLASS_"

// Keys lists every server and client setting, in display order.
var Keys = []Key{
	{Name: "DEEDGLASS_ENV", Kind: KindEnum, Default: "dev", Enum: []string{"dev", "prod"},
		Commands: "all", Doc: "dev or prod. Prod ignores .env and dev secrets and refuses unsafe settings.", Owner: "S01"},
	{Name: "DEEDGLASS_DATABASE_URL", Kind: KindPostgresURL, Secret: true,
		Commands: "serve, migrate, org, dev", Doc: "The control-plane Postgres URL for the runtime role. Printed with only the password hidden. Prod needs sslmode=require or verify-full unless the host is loopback or a Unix socket.", Owner: "S01"},
	{Name: "DEEDGLASS_MIGRATE_DATABASE_URL", Kind: KindPostgresURL, Secret: true,
		Commands: "migrate", Doc: "The control-plane Postgres URL for the migrator role (deedglass_migrator), used only by deedglass migrate. Dev falls back to DEEDGLASS_DATABASE_URL; prod requires it or --database-url.", Owner: "S02"},
	{Name: "DEEDGLASS_LISTEN", Kind: KindListen, Default: "127.0.0.1:8080",
		Commands: "serve", Doc: "Address the API, the Gate and the Console listen on (host:port).", Owner: "S01"},
	{Name: "DEEDGLASS_BASE_URL", Kind: KindURL, Default: "http://127.0.0.1:8080",
		Commands: "serve, org login-link", Doc: "The URL people and agents use to reach this server. Prod needs https.", Owner: "S01"},
	{Name: "DEEDGLASS_SEAL_KEY_FILE", Kind: KindPath,
		Commands: "serve, keys", Doc: "Path to the seal key file used to seal deeds.", Owner: "S01"},
	{Name: "DEEDGLASS_SEAL_PQ_KEY_FILE", Kind: KindPath,
		Commands: "serve, keys", Doc: "Path to an ML-DSA-65 seal key file (keys rotate --alg ML-DSA-65). With it, deeds carry a second, post-quantum seal beside Ed25519 (deed v2, ADR-109).", Owner: "TY-02"},
	{Name: "DEEDGLASS_SEAL_PER_ORG_KEYS", Kind: KindBool, Default: "false",
		Commands: "serve, org, keys", Doc: "Generate and seal with per-organization Ed25519 keys wrapped by DEEDGLASS_VAULT_KEY instead of one deployment-wide key.", Owner: "S10"},
	{Name: "DEEDGLASS_VAULT_KEY", Kind: KindSecret, Secret: true,
		Commands: "serve, vault, connector credentials", Doc: "A key ring of 1 to 4 comma-separated base64 keys of exactly 32 bytes; the first encrypts connector credentials, the rest only decrypt during a rotation (S16). config print shows only the key ids (kek:…). Dev generates one in .deedglass/.", Owner: "S01"},
	{Name: "DEEDGLASS_KMS_PROVIDER", Kind: KindEnum, Default: "local", Enum: []string{"local", "aws", "vault"},
		Commands: "serve, vault, org, keys", Doc: "Key-encryption key provider: local (DEEDGLASS_VAULT_KEY ring), aws (AWS KMS), or vault (HashiCorp Vault Transit).", Owner: "S11"},
	{Name: "DEEDGLASS_KMS_KEY_ID", Kind: KindString,
		Commands: "serve, vault, org, keys", Doc: "External KMS key ID, ARN, alias (aws), or Transit key name (vault). Required when kms_provider is aws or vault.", Owner: "S11"},
	{Name: "DEEDGLASS_AWS_REGION", Kind: KindString,
		Commands: "serve, vault, org, keys", Doc: "AWS region for AWS KMS API calls (for example us-east-1). Required when kms_provider is aws.", Owner: "S11"},
	{Name: "DEEDGLASS_KMS_ENDPOINT", Kind: KindURL,
		Commands: "serve, vault, org, keys", Doc: "Optional custom https endpoint URL for AWS KMS (or VPC endpoint), audited by connector egress rules.", Owner: "S11"},
	{Name: "DEEDGLASS_VAULT_ADDR", Kind: KindURL,
		Commands: "serve, vault, org, keys", Doc: "Base https URL for HashiCorp Vault Transit (for example https://vault.internal:8200). Required when kms_provider is vault.", Owner: "S11"},
	{Name: "DEEDGLASS_VAULT_MOUNT", Kind: KindString, Default: "transit",
		Commands: "serve, vault, org, keys", Doc: "HashiCorp Vault Transit secrets engine mount path (default transit).", Owner: "S11"},
	{Name: "DEEDGLASS_VAULT_TOKEN", Kind: KindSecret, Secret: true,
		Commands: "serve, vault, org, keys", Doc: "HashiCorp Vault token (env only; never put in deedglass.yaml). Required when kms_provider is vault.", Owner: "S11"},
	{Name: "DEEDGLASS_API_KEY_PEPPER", Kind: KindSecret, Secret: true,
		Commands: "serve, org keys, agent keys", Doc: "Base64 of at least 32 bytes, mixed into API key hashes. Keep it stable: changing it invalidates every API key. Dev generates one in .deedglass/.", Owner: "S01"},
	{Name: "DEEDGLASS_LOG_LEVEL", Kind: KindEnum, Default: "info", Enum: []string{"debug", "info", "warn", "error"},
		Commands: "all", Doc: "Log level.", Owner: "S01"},
	{Name: "DEEDGLASS_SIGNUP", Kind: KindEnum, Default: "invite", Enum: []string{"invite", "closed"},
		Commands: "serve", Doc: "Who can join: invite (people an admin invites) or closed.", Owner: "S01"},
	{Name: "DEEDGLASS_RESEND_API_KEY", Kind: KindSecret, Secret: true,
		Commands: "serve", Doc: "Resend API key for sign-in and approval emails (starts with re_). Without it, dev prints emails to the log.", Owner: "S01"},
	{Name: "DEEDGLASS_MAIL_FROM", Kind: KindString,
		Commands: "serve, org create", Doc: "The From address of sign-in and invite emails, e.g. Deedglass <signin@deedglass.com>. Required when DEEDGLASS_RESEND_API_KEY is set.", Owner: "S07"},
	{Name: "DEEDGLASS_ANTHROPIC_API_KEY", Kind: KindSecret, Secret: true,
		Commands: "serve, insights", Doc: "Optional Anthropic API key for Insights phrasing (starts with sk-ant-).", Owner: "S01"},
	{Name: "DEEDGLASS_ANTHROPIC_MODEL", Kind: KindString, Default: "claude-sonnet-5-5",
		Commands: "serve", Doc: "The Claude model that rewords Insights suggestions when an org turns phrasing on (a model id like claude-sonnet-5-5, no date suffix).", Owner: "S28"},
	{Name: "DEEDGLASS_TRUSTED_PROXIES", Kind: KindCIDRList,
		Commands: "serve", Doc: "Comma-separated CIDRs whose X-Forwarded-For is believed.", Owner: "S01"},
	{Name: "DEEDGLASS_ALLOW_PRIVATE_NETWORKS", Kind: KindBool, Default: "false", DevOnly: true,
		Commands: "serve", Doc: "Dev only: lets connectors reach private networks. Refused in prod.", Owner: "S01"},
	{Name: "DEEDGLASS_EGRESS_ALLOW_CIDRS", Kind: KindCIDRList,
		Commands: "serve", Doc: "Comma-separated CIDRs of private networks connectors may reach, in prod too, for example 10.20.0.0/16. Never cloud metadata, reserved, IPv4-embedding or loopback ranges. Deedglass's own database is reachable only when its exact address is listed (a /32 or /128).", Owner: "S16"},
	{Name: "DEEDGLASS_METRICS_LISTEN", Kind: KindListen,
		Commands: "serve", Doc: "Address for a separate listener serving Prometheus metrics at /metrics (host:port). Off when unset; bind it to localhost or a private network.", Owner: "S03"},
	{Name: "DEEDGLASS_SLOT_LAG_ALERT_MB", Kind: KindInt, Default: "512",
		Commands: "serve", Doc: "Alert when a Postgres replication slot holds more WAL than this (1-1048576 MB).", Owner: "S01"},
	{Name: "DEEDGLASS_MAX_CONNECTIONS", Kind: KindInt, Default: "1024",
		Commands: "serve", Doc: "Maximum open connections accepted by the API listener (1-1048576). Extra clients wait for a slot instead of failing with EOF.", Owner: "I11"},
	{Name: "DEEDGLASS_DECODER_PAUSE", Kind: KindBool, Default: "false", DevOnly: true,
		Commands: "serve", Doc: "Dev only: decoder runners stop reading after their current poll, so tests can see late evidence. Refused in prod.", Owner: "S20"},
	{Name: "DEEDGLASS_LOCKDOWN", Kind: KindBool, Default: "false",
		Commands: "serve, doctor, lockdown", Doc: "Lockdown mode for every org on this server (docs/LOCKDOWN.md): every write waits for a person, high-risk writes need two, Proven where the connector reaches it, Can't check holds the agent's writes, no DROP, TRUNCATE, ALTER or unbounded writes, one connector per agent, PHI mode for FHIR. Prod needs DEEDGLASS_SEAL_PQ_KEY_FILE and timestamps.at_export on. Turning it off for an org needs a second person.", Owner: "lockdown"},
	{Name: "DEEDGLASS_SSO_CONFIG", Kind: KindPath,
		Commands: "serve", Doc: "Path to hospital OIDC SSO JSON config (or inline JSON).", Owner: "helm-sso"},
	{Name: "DEEDGLASS_SSO_CLIENT_SECRET", Kind: KindSecret, Secret: true,
		Commands: "serve", Doc: "Hospital OIDC SSO client secret fallback when provider secret is empty.", Owner: "helm-sso"},
	{Name: "DEEDGLASS_SSO_STATE_SECRET", Kind: KindSecret, Secret: true,
		Commands: "serve", Doc: "HMAC secret protecting hospital OIDC state cookies and CSRF challenges.", Owner: "helm-sso"},
	{Name: "DEEDGLASS_SSO_SUBJECT_SALT", Kind: KindSecret, Secret: true,
		Commands: "serve", Doc: "Salt for SHA-256 pseudonymous SSO clinician subject digests in PHI mode.", Owner: "helm-sso"},
	{Name: "DEEDGLASS_SSO_MOCK_ENABLED", Kind: KindBool, Default: "false", DevOnly: true,
		Commands: "serve", Doc: "Dev only: enables the simulated IdP mode in SSO config files. Refused in prod.", Owner: "helm-sso"},
	{Name: "DEEDGLASS_OIDC_ENABLED", Kind: KindBool, Default: "false",
		Commands: "serve", Doc: "Enables single-provider hospital OIDC SSO from DEEDGLASS_OIDC_* settings.", Owner: "helm-sso"},
	{Name: "DEEDGLASS_OIDC_PROVIDER", Kind: KindString, Default: "entra_id",
		Commands: "serve", Doc: "Hospital OIDC provider preset: entra_id, okta, google, or generic.", Owner: "helm-sso"},
	{Name: "DEEDGLASS_OIDC_DISPLAY_NAME", Kind: KindString, Default: "Hospital Clinical SSO",
		Commands: "serve", Doc: "Display label shown on the hospital OIDC sign-in button.", Owner: "helm-sso"},
	{Name: "DEEDGLASS_OIDC_ISSUER", Kind: KindURL,
		Commands: "serve", Doc: "Hospital OIDC provider issuer discovery URL.", Owner: "helm-sso"},
	{Name: "DEEDGLASS_OIDC_CLIENT_ID", Kind: KindString,
		Commands: "serve", Doc: "OAuth 2.0 client ID issued by the hospital identity provider.", Owner: "helm-sso"},
	{Name: "DEEDGLASS_OIDC_CLIENT_SECRET", Kind: KindSecret, Secret: true,
		Commands: "serve", Doc: "OAuth 2.0 client secret for single-provider hospital OIDC SSO.", Owner: "helm-sso"},
	{Name: "DEEDGLASS_OIDC_REDIRECT_URI", Kind: KindURL,
		Commands: "serve", Doc: "Callback URL registered with the hospital identity provider (/app/sso/callback).", Owner: "helm-sso"},
	{Name: "DEEDGLASS_OIDC_ROLE_MAPPING", Kind: KindString,
		Commands: "serve", Doc: "JSON object mapping hospital IdP groups and duty rota metadata to roles.", Owner: "helm-sso"},
	{Name: "DEEDGLASS_OIDC_MOCK", Kind: KindBool, Default: "false", DevOnly: true,
		Commands: "serve", Doc: "Dev only: enables the simulated IdP mode for DEEDGLASS_OIDC_* setup. Refused in prod.", Owner: "helm-sso"},
	{Name: "DEEDGLASS_RATELIMIT_STORE", Kind: KindEnum, Default: "postgres", Enum: []string{"memory", "postgres", "redis"},
		Commands: "serve", Doc: "Auth and failed-key rate-limiter backend across replicas: postgres (HA default), memory (single process), or redis.", Owner: "S13"},
	{Name: "DEEDGLASS_REDIS_URL", Kind: KindSecret, Secret: true,
		Commands: "serve", Doc: "Redis URL (redis:// or rediss://, env only) when ratelimit.store is redis.", Owner: "S13"},

	// Client-side keys: the CLI, MCP commands and SDKs read them; serve ignores them.
	{Name: "DEEDGLASS_API_KEY", Kind: KindSecret, Secret: true, Client: true,
		Commands: "CLI, mcp, SDKs", Doc: "An agent or admin API key (dg_live_… or dg_test_…) for client commands.", Owner: "S01"},
	{Name: "DEEDGLASS_API_KEY_FILE", Kind: KindString, Client: true,
		Commands: "mcp serve", Doc: "A file holding the agent key (mode 0600, an absolute path), read when DEEDGLASS_API_KEY is unset; deedglass connect prints it in the MCP line so the key stays out of the client's config.", Owner: "adoption-v1"},
	{Name: "DEEDGLASS_SERVER", Kind: KindURL, Client: true,
		Commands: "CLI, mcp, SDKs", Doc: "The Deedglass server client commands talk to.", Owner: "S01"},
	{Name: "DEEDGLASS_INIT_DSN", Kind: KindSecret, Secret: true, Client: true,
		Commands: "connector postgres init", Doc: "The admin DSN deedglass connector postgres init connects with to prepare a customer database (a superuser, or a role with CREATEROLE such as the RDS master user). Read once, never stored or printed. Rename it with --admin-dsn-env.", Owner: "S17"},
	{Name: "DEEDGLASS_NO_BANNER", Kind: KindBool, Default: "false", Client: true,
		Commands: "CLI", Doc: "Never show the terminal banner or the inline mark (bare deedglass, version, help). Scripts, pipes and CI never see them anyway.", Owner: "S05X"},
	{Name: "DEEDGLASS_THEME", Kind: KindEnum, Default: "auto", Enum: []string{"auto", "light", "dark"}, Client: true,
		Commands: "CLI", Doc: "Draw the terminal mark for a light or dark terminal. auto: COLORFGBG decides, else dark.", Owner: "S05X"},
	{Name: "DEEDGLASS_NO_STAR", Kind: KindBool, Default: "false", Client: true,
		Commands: "scan", Doc: "Never show the one-line GitHub star note after a scan. It shows at most once per machine, only in a terminal, and never in CI or with --json; scan --no-star hides it for one run.", Owner: "VIRAL2"},
	{Name: "DEEDGLASS_NO_ANIM", Kind: KindBool, Default: "false", Client: true,
		Commands: "CLI", Doc: "Turn off the Sealed animation at the end of deedglass init; only its final frame shows.", Owner: "S05X"},
	{Name: "DEEDGLASS_LICENCE_FILE", Kind: KindPath, Client: true,
		Commands: "licence, scan --full", Doc: "Where a licence token lives (default .deedglass/licence.json); the key sits next to it as licence.key. Both are 0600. Nothing reads it today: every feature is free while we grow.", Owner: "S48"},
	{Name: "DEEDGLASS_NO_NETWORK", Kind: KindBool, Default: "false", Client: true,
		Commands: "licence, scan --full", Doc: "Never call Dodo Payments or deedglass.com from the licence commands (nothing else calls them; every feature is free while we grow).", Owner: "S48"},
	{Name: "DEEDGLASS_LICENCE_MODE", Kind: KindEnum, Default: "live", Enum: []string{"live", "test"}, Client: true,
		Commands: "licence, scan --full", Doc: "Which Dodo Payments mode licence keys come from: live, or test for test-mode keys while setting up checkout.", Owner: "S48"},
	{Name: "DEEDGLASS_LICENCE_SERVER", Kind: KindURL, Client: true,
		Commands: "licence", Doc: "Where licence tokens are signed (default https://deedglass.com); a local site in development.", Owner: "S48"},
}

// toolingPrefixes are DEEDGLASS_ names that scripts use and the binary ignores.
var toolingPrefixes = []string{"DEEDGLASS_IT_", "DEEDGLASS_DEV_", "DEEDGLASS_BENCH_"} // S35: DEEDGLASS_BENCH_HOST, DEEDGLASS_BENCH_PG_MODE (dgbench)

var toolingNames = map[string]bool{"DEEDGLASS_REPO_PUBLIC": true}

// retiredNames maps V0 tooling names whose new name isn't just the prefix swap.
var retiredNames = map[string]string{
	"TXV_PG":          "DEEDGLASS_IT_PG",
	"TXV_PG_PASSWORD": "DEEDGLASS_DEV_PG_PASSWORD",
}

var keyByName = func() map[string]*Key {
	m := make(map[string]*Key, len(Keys))
	for i := range Keys {
		m[Keys[i].Name] = &Keys[i]
	}
	return m
}()

// Lookup returns the key with this env name.
func Lookup(name string) (Key, bool) {
	k, ok := keyByName[name]
	if !ok {
		return Key{}, false
	}
	return *k, true
}
