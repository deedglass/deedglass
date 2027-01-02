package helm_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"text/template"

	"go.yaml.in/yaml/v3"
)

type ChartMetadata struct {
	APIVersion  string   `yaml:"apiVersion"`
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Version     string   `yaml:"version"`
	AppVersion  string   `yaml:"appVersion"`
	Keywords    []string `yaml:"keywords"`
}

type ValuesConfig struct {
	Env     string `yaml:"env"`
	BaseURL string `yaml:"baseUrl"`
	Phimode struct {
		Enabled bool   `yaml:"enabled"`
		Mode    string `yaml:"mode"`
	} `yaml:"phimode"`
	OIDC struct {
		Enabled      bool   `yaml:"enabled"`
		ProviderType string `yaml:"providerType"`
		RoleMapping  struct {
			DefaultRole string `yaml:"defaultRole"`
			FailClosed  bool   `yaml:"failClosed"`
		} `yaml:"roleMapping"`
	} `yaml:"oidc"`
	SecurityContext struct {
		RunAsNonRoot             bool `yaml:"runAsNonRoot"`
		ReadOnlyRootFilesystem   bool `yaml:"readOnlyRootFilesystem"`
		AllowPrivilegeEscalation bool `yaml:"allowPrivilegeEscalation"`
	} `yaml:"securityContext"`
	NetworkPolicy struct {
		Enabled bool `yaml:"enabled"`
	} `yaml:"networkPolicy"`
}

func TestHelmChartMetadata(t *testing.T) {
	chartPath := filepath.Join("deedglass", "Chart.yaml")
	data, err := os.ReadFile(chartPath)
	if err != nil {
		t.Fatalf("failed to read Chart.yaml: %v", err)
	}

	var meta ChartMetadata
	if err := yaml.Unmarshal(data, &meta); err != nil {
		t.Fatalf("failed to parse Chart.yaml: %v", err)
	}

	if meta.APIVersion != "v2" {
		t.Errorf("expected apiVersion v2, got %q", meta.APIVersion)
	}
	if meta.Name != "deedglass" {
		t.Errorf("expected chart name deedglass, got %q", meta.Name)
	}
	if meta.Version != "0.15.0" {
		t.Errorf("expected chart version 0.15.0, got %q", meta.Version)
	}
	if meta.AppVersion != "0.15.0" {
		t.Errorf("expected appVersion 0.15.0, got %q", meta.AppVersion)
	}
	if len(meta.Keywords) == 0 {
		t.Errorf("expected keywords in Chart.yaml")
	}
}

func TestHelmValuesDefaults(t *testing.T) {
	valuesPath := filepath.Join("deedglass", "values.yaml")
	data, err := os.ReadFile(valuesPath)
	if err != nil {
		t.Fatalf("failed to read values.yaml: %v", err)
	}

	var values ValuesConfig
	if err := yaml.Unmarshal(data, &values); err != nil {
		t.Fatalf("failed to parse values.yaml: %v", err)
	}

	if values.Env != "prod" {
		t.Errorf("expected default env=prod, got %q", values.Env)
	}
	if !values.Phimode.Enabled || values.Phimode.Mode != "digest" {
		t.Errorf("expected phimode enabled with digest mode, got %+v", values.Phimode)
	}
	if !values.SecurityContext.RunAsNonRoot {
		t.Errorf("expected securityContext.runAsNonRoot=true")
	}
	if !values.SecurityContext.ReadOnlyRootFilesystem {
		t.Errorf("expected securityContext.readOnlyRootFilesystem=true")
	}
	if values.SecurityContext.AllowPrivilegeEscalation {
		t.Errorf("expected securityContext.allowPrivilegeEscalation=false")
	}
	if !values.NetworkPolicy.Enabled {
		t.Errorf("expected networkPolicy.enabled=true for P-093 zero outbound telemetry")
	}
	if !values.OIDC.RoleMapping.FailClosed {
		t.Errorf("expected oidc.roleMapping.failClosed=true for enterprise clinical safety")
	}
}

func TestHelmTemplatesExist(t *testing.T) {
	requiredTemplates := []string{
		"_helpers.tpl",
		"configmap.yaml",
		"secret.yaml",
		"deployment.yaml",
		"service.yaml",
		"serviceaccount.yaml",
		"ingress.yaml",
		"networkpolicy.yaml",
		"job-migrate.yaml",
		"tests/test-connection.yaml",
	}

	for _, tmpl := range requiredTemplates {
		p := filepath.Join("deedglass", "templates", tmpl)
		info, err := os.Stat(p)
		if err != nil {
			t.Errorf("missing required Helm template: %s (%v)", p, err)
			continue
		}
		if info.Size() == 0 {
			t.Errorf("empty Helm template: %s", p)
		}
	}
}

func TestHelmBannedWordsScan(t *testing.T) {
	wordsPath := filepath.Join("..", "..", "scripts", "banned_words.txt")
	wordsBytes, err := os.ReadFile(wordsPath)
	if err != nil {
		t.Fatalf("failed to read %s: %v", wordsPath, err)
	}

	var bannedPhrases []string
	for _, line := range strings.Split(string(wordsBytes), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "@") {
			continue
		}
		bannedPhrases = append(bannedPhrases, strings.ToLower(line))
	}

	err = filepath.Walk("deedglass", func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		content := strings.ToLower(string(data))
		for _, b := range bannedPhrases {
			if strings.Contains(content, b) {
				t.Errorf("file %s contains banned phrase %q", path, b)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("filepath.Walk failed: %v", err)
	}
}

func TestValuesSchemaJSON(t *testing.T) {
	schemaPath := filepath.Join("deedglass", "values.schema.json")
	data, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("failed to read values.schema.json: %v", err)
	}

	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("values.schema.json is not valid JSON: %v", err)
	}

	required, ok := schema["required"].([]any)
	if !ok || len(required) == 0 {
		t.Errorf("expected non-empty required fields in values schema")
	}
}

func TestNetworkPolicyZeroWildcardEgress(t *testing.T) {
	netPolPath := filepath.Join("deedglass", "templates", "networkpolicy.yaml")
	content, err := os.ReadFile(netPolPath)
	if err != nil {
		t.Fatalf("failed to read networkpolicy.yaml: %v", err)
	}

	// Must never permit 0.0.0.0/0 egress anywhere in the policy (P-093)
	if strings.Contains(string(content), "0.0.0.0/0") {
		t.Fatalf("network policy violates P-093: contains wildcard 0.0.0.0/0 egress")
	}
}

func TestDeploymentUsesOIDCEnvVars(t *testing.T) {
	depPath := filepath.Join("deedglass", "templates", "deployment.yaml")
	content, err := os.ReadFile(depPath)
	if err != nil {
		t.Fatalf("failed to read deployment.yaml: %v", err)
	}
	s := string(content)
	if strings.Contains(s, "DEEDGLASS_SSO_CLIENT_SECRET") {
		t.Errorf("deployment.yaml references legacy DEEDGLASS_SSO_CLIENT_SECRET; expected DEEDGLASS_OIDC_CLIENT_SECRET")
	}
	if !strings.Contains(s, "DEEDGLASS_OIDC_CLIENT_SECRET") {
		t.Errorf("deployment.yaml missing DEEDGLASS_OIDC_CLIENT_SECRET")
	}
}

func TestTemplateBracesBalanced(t *testing.T) {
	templatesDir := filepath.Join("deedglass", "templates")
	err := filepath.Walk(templatesDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		opens := strings.Count(string(content), "{{")
		closes := strings.Count(string(content), "}}")
		if opens != closes {
			t.Errorf("template %s has unbalanced delimiters: {{ count=%d, }} count=%d", path, opens, closes)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestHelmSecurityContextAndOIDCWiring(t *testing.T) {
	valuesPath := filepath.Join("deedglass", "values.yaml")
	valuesBytes, err := os.ReadFile(valuesPath)
	if err != nil {
		t.Fatalf("failed to read values.yaml: %v", err)
	}
	values := string(valuesBytes)
	for _, want := range []string{"runAsNonRoot: true", "allowPrivilegeEscalation: false", "oidc:"} {
		if !strings.Contains(values, want) {
			t.Errorf("values.yaml missing expected hardening/OIDC key %q", want)
		}
	}

	deployPath := filepath.Join("deedglass", "templates", "deployment.yaml")
	deployBytes, err := os.ReadFile(deployPath)
	if err != nil {
		t.Fatalf("failed to read deployment.yaml: %v", err)
	}
	deploy := string(deployBytes)
	for _, want := range []string{".Values.oidc.enabled", ".Values.oidc.clientSecretExistingSecret"} {
		if !strings.Contains(deploy, want) {
			t.Errorf("deployment.yaml missing expected OIDC wiring %q", want)
		}
	}
}

func renderHelmChartForTest(t *testing.T, releaseName string, overrides map[string]any) map[string]string {
	t.Helper()

	valuesBytes, err := os.ReadFile(filepath.Join("deedglass", "values.yaml"))
	if err != nil {
		t.Fatalf("read values.yaml: %v", err)
	}
	var values map[string]any
	if err := yaml.Unmarshal(valuesBytes, &values); err != nil {
		t.Fatalf("unmarshal values.yaml: %v", err)
	}
	mergeMap(values, overrides)

	chartBytes, err := os.ReadFile(filepath.Join("deedglass", "Chart.yaml"))
	if err != nil {
		t.Fatalf("read Chart.yaml: %v", err)
	}
	var chart ChartMetadata
	if err := yaml.Unmarshal(chartBytes, &chart); err != nil {
		t.Fatalf("unmarshal Chart.yaml: %v", err)
	}

	rootData := map[string]any{
		"Values": values,
		"Chart":  chart,
		"Release": map[string]any{
			"Name":      releaseName,
			"Namespace": "hospital-prod",
			"Service":   "Helm",
		},
		"Template": map[string]any{
			"BasePath": "deedglass/templates",
		},
	}

	var tmpl *template.Template
	funcs := template.FuncMap{
		"default": func(def, val any) any {
			if val == nil || val == "" || val == false || val == 0 {
				return def
			}
			return val
		},
		"empty": func(val any) bool {
			switch v := val.(type) {
			case nil:
				return true
			case string:
				return v == ""
			case bool:
				return !v
			case []any:
				return len(v) == 0
			case map[string]any:
				return len(v) == 0
			default:
				return false
			}
		},
		"coalesce": func(vals ...any) any {
			for _, v := range vals {
				if v != nil && v != "" && v != false {
					return v
				}
			}
			return nil
		},
		"dict": func(kv ...any) map[string]any {
			m := make(map[string]any, len(kv)/2)
			for i := 0; i+1 < len(kv); i += 2 {
				m[fmt.Sprint(kv[i])] = kv[i+1]
			}
			return m
		},
		"contains":   func(sub, s any) bool { return strings.Contains(fmt.Sprint(s), fmt.Sprint(sub)) },
		"replace":    func(o, n, s any) string { return strings.ReplaceAll(fmt.Sprint(s), fmt.Sprint(o), fmt.Sprint(n)) },
		"trimSuffix": func(suf, s any) string { return strings.TrimSuffix(fmt.Sprint(s), fmt.Sprint(suf)) },
		"trunc": func(n int, s any) string {
			str := fmt.Sprint(s)
			if n < 0 || len(str) <= n {
				return str
			}
			return str[:n]
		},
		"quote": func(v any) string { return fmt.Sprintf("%q", fmt.Sprint(v)) },
		"b64enc": func(v any) string {
			return base64.StdEncoding.EncodeToString([]byte(fmt.Sprint(v)))
		},
		"randAlphaNum": func(n int) string { return strings.Repeat("x", n) },
		"sha256sum": func(v any) string {
			sum := sha256.Sum256([]byte(fmt.Sprint(v)))
			return hex.EncodeToString(sum[:])
		},
		"toJson": func(v any) string {
			b, _ := json.Marshal(v)
			return string(b)
		},
		"toYaml": func(v any) string {
			b, _ := yaml.Marshal(v)
			return strings.TrimRight(string(b), "\n")
		},
		"nindent": func(n int, v any) string {
			pad := strings.Repeat(" ", n)
			lines := strings.Split(fmt.Sprint(v), "\n")
			for i, l := range lines {
				if l != "" {
					lines[i] = pad + l
				}
			}
			return "\n" + strings.Join(lines, "\n")
		},
		"include": func(name string, dot any) (string, error) {
			name = strings.TrimPrefix(name, "deedglass/templates/")
			var buf bytes.Buffer
			if err := tmpl.ExecuteTemplate(&buf, name, dot); err != nil {
				return "", err
			}
			return buf.String(), nil
		},
	}

	tmpl = template.New("root").Funcs(funcs)
	err = filepath.WalkDir(filepath.Join("deedglass", "templates"), func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || path == filepath.Join("deedglass", "templates", "NOTES.txt") {
			return walkErr
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		rel, _ := filepath.Rel(filepath.Join("deedglass", "templates"), path)
		rel = filepath.ToSlash(rel)
		_, parseErr := tmpl.New(rel).Parse(string(raw))
		return parseErr
	})
	if err != nil {
		t.Fatalf("parse helm templates: %v", err)
	}

	rendered := make(map[string]string)
	for _, sub := range tmpl.Templates() {
		name := sub.Name()
		if !strings.HasSuffix(name, ".yaml") {
			continue
		}
		var buf bytes.Buffer
		if err := tmpl.ExecuteTemplate(&buf, name, rootData); err != nil {
			t.Fatalf("execute template %s: %v", name, err)
		}
		out := strings.TrimSpace(buf.String())
		rendered[name] = out
		if out == "" {
			continue
		}
		for _, doc := range strings.Split(out, "\n---") {
			doc = strings.TrimSpace(doc)
			if doc == "" {
				continue
			}
			var parsed any
			if err := yaml.Unmarshal([]byte(doc), &parsed); err != nil {
				t.Fatalf("template %s produced invalid YAML:\n%s\nerr: %v", name, doc, err)
			}
		}
	}
	return rendered
}

func mergeMap(dst, src map[string]any) {
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			if dm, ok2 := dst[k].(map[string]any); ok2 {
				mergeMap(dm, sm)
				continue
			}
		}
		dst[k] = v
	}
}

func TestHelmTemplatesRenderAndCrossReferences(t *testing.T) {
	rendered := renderHelmChartForTest(t, "hospital", nil)

	dep := rendered["deployment.yaml"]
	cm := rendered["configmap.yaml"]
	svc := rendered["service.yaml"]
	netpol := rendered["networkpolicy.yaml"]

	if !strings.Contains(cm, "name: hospital-deedglass-sso-config") || !strings.Contains(cm, "sso.json:") {
		t.Fatalf("configmap.yaml did not render expected SSO ConfigMap and key:\n%s", cm)
	}
	if !strings.Contains(dep, "name: hospital-deedglass-sso-config") || !strings.Contains(dep, "key: sso.json") || !strings.Contains(dep, "DEEDGLASS_SSO_CONFIG") {
		t.Fatalf("deployment.yaml SSO ConfigMap mount/env mismatch:\n%s", dep)
	}
	if strings.Contains(dep, "hospital-deedglass-config\n") || strings.Contains(dep, "sso-config.json") {
		t.Fatalf("deployment.yaml still references nonexistent legacy -config/sso-config.json:\n%s", dep)
	}
	if !strings.Contains(dep, "DEEDGLASS_DATABASE_URL") || !strings.Contains(dep, "name: deedglass-db-credentials") {
		t.Fatalf("deployment.yaml missing external existingSecret database wiring:\n%s", dep)
	}
	if !strings.Contains(svc, "name: metrics") {
		t.Fatalf("service.yaml missing metrics port referenced by ServiceMonitor:\n%s", svc)
	}
	if strings.Contains(netpol, "0.0.0.0/0") {
		t.Fatalf("networkpolicy.yaml contains wildcard egress:\n%s", netpol)
	}

	airgapped := renderHelmChartForTest(t, "clinic", map[string]any{
		"lockdown": true,
		"fips140": map[string]any{
			"enabled": true,
			"mode":    "only",
		},
		"image": map[string]any{
			"digest": "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		},
		"customCA": map[string]any{
			"existingConfigMap": "hospital-pki-ca",
			"key":               "ca.crt",
		},
		"sealKeys": map[string]any{
			"existingSecret": "hospital-seal-keys",
			"pqKey":          "pq-key.json",
		},
		"vault": map[string]any{
			"existingSecret": "hospital-vault-keys",
		},
		"database": map[string]any{
			"bundled": map[string]any{
				"enabled": true,
			},
		},
	})
	agDep := airgapped["deployment.yaml"]
	for _, want := range []string{
		"ghcr.io/deedglass/deedglass@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		`value: "fips140=only"`,
		"DEEDGLASS_LOCKDOWN",
		"SSL_CERT_FILE",
		"hospital-pki-ca",
		"DEEDGLASS_SEAL_KEY_FILE",
		"DEEDGLASS_SEAL_PQ_KEY_FILE",
		"DEEDGLASS_VAULT_KEY",
		"DEEDGLASS_API_KEY_PEPPER",
		"clinic-deedglass-postgresql",
	} {
		if !strings.Contains(agDep, want) {
			t.Errorf("air-gapped FIPS deployment missing %q:\n%s", want, agDep)
		}
	}
	if !strings.Contains(airgapped["bundled-postgres.yaml"], "wal_level=logical") {
		t.Errorf("bundled-postgres.yaml failed to enable via database.bundled.enabled")
	}
	if !strings.Contains(airgapped["networkpolicy.yaml"], "app.kubernetes.io/component: database") {
		t.Errorf("networkpolicy.yaml missing bundled Postgres pod egress")
	}
}

func TestHelmMultiReplicaHARateLimitAndAffinity(t *testing.T) {
	rendered := renderHelmChartForTest(t, "ha-hosp", map[string]any{
		"ratelimit": map[string]any{
			"store":               "redis",
			"redisExistingSecret": "hospital-redis-creds",
			"redisSecretKey":      "url",
		},
		"vault": map[string]any{
			"existingSecret":      "hospital-vault-keys",
			"kmsProvider":         "vault",
			"kmsKeyId":            "deedglass-master",
			"vaultAddr":           "https://vault.hospital.internal:8200",
			"tokenExistingSecret": "hospital-vault-token",
		},
		"networkPolicy": map[string]any{
			"egress": map[string]any{
				"redisCIDR": "10.3.0.0/16",
			},
		},
	})
	dep := rendered["deployment.yaml"]
	pdb := rendered["pdb.yaml"]
	hpa := rendered["hpa.yaml"]
	netpol := rendered["networkpolicy.yaml"]

	for _, want := range []string{
		"DEEDGLASS_RATELIMIT_STORE",
		"DEEDGLASS_REDIS_URL",
		"hospital-redis-creds",
		"DEEDGLASS_VAULT_TOKEN",
		"hospital-vault-token",
		"DEEDGLASS_KMS_PROVIDER",
		"podAntiAffinity",
		"preferredDuringSchedulingIgnoredDuringExecution",
	} {
		if !strings.Contains(dep, want) {
			t.Errorf("HA deployment.yaml missing %q:\n%s", want, dep)
		}
	}
	if !strings.Contains(pdb, "minAvailable: 1") {
		t.Errorf("pdb.yaml missing minAvailable: 1:\n%s", pdb)
	}
	if !strings.Contains(hpa, "minReplicas: 2") {
		t.Errorf("hpa.yaml missing minReplicas: 2:\n%s", hpa)
	}
	if !strings.Contains(netpol, "10.3.0.0/16") || !strings.Contains(netpol, "port: 6379") {
		t.Errorf("networkpolicy.yaml missing scoped Redis egress CIDR:\n%s", netpol)
	}

	// Default HA configuration uses postgres rate limiting with zero wildcard egress.
	defDep := renderHelmChartForTest(t, "ha-default", nil)["deployment.yaml"]
	if !strings.Contains(defDep, "DEEDGLASS_RATELIMIT_STORE") || !strings.Contains(defDep, `value: "postgres"`) {
		t.Errorf("default HA chart did not configure DEEDGLASS_RATELIMIT_STORE=postgres:\n%s", defDep)
	}
}
