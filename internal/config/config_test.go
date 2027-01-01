package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const bridgeSecret = `[server]
api_key = "bridge-test-key"
`

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func loadTestConfig(t *testing.T, override, secrets string) (Config, Secrets, error) {
	t.Helper()
	dir := t.TempDir()
	overridePath := filepath.Join(dir, "config.toml")
	secretsPath := filepath.Join(dir, "secrets.toml")
	if override != "" {
		writeFile(t, overridePath, override)
	}
	writeFile(t, secretsPath, secrets)
	return Load(filepath.Join("..", "..", "config.default.toml"), overridePath, secretsPath)
}

func TestLoadDefaultsWithoutOverrides(t *testing.T) {
	cfg, credentials, err := loadTestConfig(t, "", bridgeSecret)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Host != "127.0.0.1" || cfg.Server.Port != 8080 {
		t.Fatalf("unexpected server defaults: %+v", cfg.Server)
	}
	if cfg.Balancer.Strategy != "round-robin" || len(cfg.Balancer.Order) != 2 || cfg.Balancer.ProviderTimeoutSeconds != 30 {
		t.Fatalf("unexpected balancer defaults: %+v", cfg.Balancer)
	}
	for _, name := range []string{"tavily", "firecrawl"} {
		provider, ok := cfg.Providers[name]
		if !ok || provider.Adapter != name || provider.Enabled || provider.Weight != 1 || provider.MonthlyLimit != 0 || provider.MonthlyResetDay != 1 {
			t.Errorf("unexpected provider defaults for %s: %+v", name, provider)
		}
	}
	if credentials.Server.APIKey != "bridge-test-key" {
		t.Error("bridge credential was not loaded")
	}
}

func TestLoadOverridesMergeTablesAndReplaceArrays(t *testing.T) {
	cfg, credentials, err := loadTestConfig(t, `[server]
port = 9000

[balancer]
strategy = "priority"
order = ["tavily"]

[providers.tavily]
enabled = true
monthly_limit = 100
monthly_reset_day = 15
`, bridgeSecret+`
[providers.tavily]
api_key = "provider-test-key"
`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Host != "127.0.0.1" || cfg.Server.Port != 9000 {
		t.Fatalf("server override did not preserve default host: %+v", cfg.Server)
	}
	if cfg.Balancer.Strategy != "priority" || len(cfg.Balancer.Order) != 1 || cfg.Balancer.Order[0] != "tavily" ||
		cfg.Balancer.FailureThreshold != 3 || cfg.Balancer.CooldownSeconds != 60 || cfg.Balancer.ProviderTimeoutSeconds != 30 {
		t.Fatalf("balancer overrides did not preserve defaults and replace order: %+v", cfg.Balancer)
	}
	if p := cfg.Providers["tavily"]; !p.Enabled || p.MonthlyLimit != 100 || p.Weight != 1 || p.MonthlyResetDay != 15 {
		t.Errorf("partial provider override failed: %+v", p)
	}
	if cfg.Providers["firecrawl"].Enabled || cfg.Providers["firecrawl"].Weight != 1 {
		t.Error("unmodified provider defaults were not retained")
	}
	if credentials.Providers["tavily"].APIKey != "provider-test-key" {
		t.Error("provider credential was not loaded")
	}
}

func TestLoadRejectsInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name     string
		override string
		secrets  string
		want     string
	}{
		{"unknown setting", "[server]\nporrt = 9000", bridgeSecret, "unknown keys"},
		{"unknown provider setting", "[providers.tavily]\nweigth = 2", bridgeSecret, "unknown keys"},
		{"wrong value type", "[server]\nport = \"invalid-value\"", bridgeSecret, "effective configuration"},
		{"invalid port", "[server]\nport = 0", bridgeSecret, "server.port"},
		{"invalid strategy", "[balancer]\nstrategy = \"invalid\"", bridgeSecret, "balancer.strategy"},
		{"invalid threshold", "[balancer]\nfailure_threshold = 0", bridgeSecret, "balancer.failure_threshold"},
		{"invalid cooldown", "[balancer]\ncooldown_seconds = 0", bridgeSecret, "balancer.cooldown_seconds"},
		{"invalid timeout", "[balancer]\nprovider_timeout_seconds = 0", bridgeSecret, "balancer.provider_timeout_seconds"},
		{"invalid reset day", "[providers.tavily]\nmonthly_reset_day = 32", bridgeSecret, "monthly_reset_day"},
		{"missing adapter", "[providers.tavily]\nadapter = \"\"", bridgeSecret, "providers.tavily.adapter"},
		{"invalid weight", "[providers.tavily]\nweight = 0", bridgeSecret, "providers.tavily.weight"},
		{"negative quota", "[providers.tavily]\nmonthly_limit = -1", bridgeSecret, "monthly_limit"},
		{"enabled without quota", "[providers.tavily]\nenabled = true", bridgeSecret, "monthly_limit"},
		{"duplicate order", "[balancer]\norder = [\"tavily\", \"tavily\"]", bridgeSecret, "duplicate provider"},
		{"unknown order", "[balancer]\norder = [\"unknown\"]", bridgeSecret, "unknown provider"},
		{"enabled missing from order", "[balancer]\norder = []\n[providers.tavily]\nenabled = true\nmonthly_limit = 100", bridgeSecret, "enabled provider"},
		{"missing provider key", "[providers.tavily]\nenabled = true\nmonthly_limit = 100", bridgeSecret, "secrets.providers.tavily.api_key"},
		{"invalid provider key", "[providers.tavily]\nenabled = true\nmonthly_limit = 100", bridgeSecret+"\n[providers.tavily]\napi_key = \"secret-marker invalid\"", "secrets.providers.tavily.api_key"},
		{"missing bridge key", "", "[server]\napi_key = \"\"", "secrets.server.api_key"},
		{"bridge key with whitespace", "", "[server]\napi_key = \"has whitespace\"", "secrets.server.api_key"},
		{"unknown secret setting", "", bridgeSecret+"\n[providers.tavily]\napi_keey = \"secret-marker\"", "unknown keys"},
		{"unknown provider credentials", "", bridgeSecret+"\n[providers.unknown]\napi_key = \"secret-marker\"", "unknown provider"},
		{"malformed secret", "", "[server]\napi_key = \"secret-marker", "secrets"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := loadTestConfig(t, tt.override, tt.secrets)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected error containing %q, got %v", tt.want, err)
			}
			if strings.Contains(err.Error(), "secret-marker") {
				t.Error("error contains a credential value")
			}
		})
	}
}

func TestLoadRequiresDefaultsAndSecrets(t *testing.T) {
	dir := t.TempDir()
	missingPath := filepath.Join(dir, "missing.toml")
	_, _, err := Load(missingPath, missingPath, missingPath)
	if err == nil || !strings.Contains(err.Error(), "default configuration") {
		t.Fatalf("expected missing defaults error, got %v", err)
	}
	_, _, err = Load(filepath.Join("..", "..", "config.default.toml"), missingPath, missingPath)
	if err == nil || !strings.Contains(err.Error(), "read secrets") {
		t.Fatalf("expected missing secrets error, got %v", err)
	}
}

func TestLoadAllowsExplicitEmptyCredentialForAdaptersToValidate(t *testing.T) {
	cfg, credentials, err := loadTestConfig(t, `[providers.firecrawl]
enabled = true
monthly_limit = 50
`, bridgeSecret+`
[providers.firecrawl]
api_key = ""
`)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Providers["firecrawl"].Enabled {
		t.Fatal("configured provider was not enabled")
	}
	if credential, ok := credentials.Providers["firecrawl"]; !ok || credential.APIKey != "" {
		t.Fatal("explicit empty credential was not retained")
	}
}

func TestLoadMultipleInstancesOfSameAdapter(t *testing.T) {
	cfg, credentials, err := loadTestConfig(t, `[balancer]
order = ["firecrawl-keyless", "firecrawl-account"]

[providers.firecrawl-keyless]
adapter = "firecrawl"
enabled = true
weight = 1
monthly_limit = 250
monthly_reset_day = 1

[providers.firecrawl-account]
adapter = "firecrawl"
enabled = true
weight = 4
monthly_limit = 1000
monthly_reset_day = 15
`, bridgeSecret+`
[providers.firecrawl-keyless]
api_key = ""

[providers.firecrawl-account]
api_key = "account-test-key"
`)
	if err != nil {
		t.Fatal(err)
	}
	keyless := cfg.Providers["firecrawl-keyless"]
	account := cfg.Providers["firecrawl-account"]
	if !keyless.Enabled || !account.Enabled || keyless.Adapter != "firecrawl" || account.Adapter != "firecrawl" ||
		keyless.MonthlyLimit != 250 || account.MonthlyLimit != 1000 || keyless.Weight != 1 || account.Weight != 4 ||
		keyless.MonthlyResetDay != 1 || account.MonthlyResetDay != 15 {
		t.Fatalf("unexpected instance configuration: %+v, %+v", keyless, account)
	}
	if credentials.Providers["firecrawl-keyless"].APIKey != "" || credentials.Providers["firecrawl-account"].APIKey != "account-test-key" {
		t.Fatal("instance credentials were not kept separate")
	}
	if cfg.Providers["firecrawl"].Enabled || cfg.Providers["tavily"].Enabled {
		t.Fatal("adding instances enabled shipped defaults")
	}
}

func TestLoadQuotaProportionalStrategy(t *testing.T) {
	cfg, _, err := loadTestConfig(t, "[balancer]\nstrategy = \"quota-proportional\"\n", bridgeSecret)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Balancer.Strategy != "quota-proportional" {
		t.Fatalf("unexpected strategy: %q", cfg.Balancer.Strategy)
	}
}

func TestLoadRejectsModifiedDefaults(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "config.default.toml"))
	if err != nil {
		t.Fatal(err)
	}
	original := string(source)
	tests := []struct {
		name    string
		content string
	}{
		{"changed setting", strings.Replace(original, "port = 8080", "port = 8081", 1)},
		{"added comment", original + "\n# local edit\n"},
		{"missing bytes", original[:len(original)-1]},
		{"empty file", ""},
		{"invalid TOML", original + "\nprivate-marker = \""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			defaultPath := filepath.Join(dir, "config.default.toml")
			overridePath := filepath.Join(dir, "config.toml")
			secretsPath := filepath.Join(dir, "secrets.toml")
			writeFile(t, defaultPath, tt.content)
			// Even an override restoring the changed setting cannot bypass
			// verification of the shipped file.
			writeFile(t, overridePath, "[server]\nport = 8080\n")
			writeFile(t, secretsPath, bridgeSecret)

			_, _, err := Load(defaultPath, overridePath, secretsPath)
			if err == nil || !strings.Contains(err.Error(), "differs from the defaults embedded in this executable") ||
				!strings.Contains(err.Error(), "config.toml") {
				t.Fatalf("expected actionable integrity error; got %v", err)
			}
			if strings.Contains(err.Error(), "private-marker") {
				t.Error("integrity error exposed file contents")
			}
			data, err := os.ReadFile(defaultPath)
			if err != nil || string(data) != tt.content {
				t.Fatalf("modified defaults must not be rewritten: %v", err)
			}
		})
	}
}

func TestLoadRejectsNonRegularDefaults(t *testing.T) {
	t.Run("directory", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.default.toml")
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		_, _, err := Load(path, filepath.Join(dir, "config.toml"), filepath.Join(dir, "secrets.toml"))
		if err == nil || !strings.Contains(err.Error(), "must be a regular file") {
			t.Fatalf("expected non-regular default configuration error; got %v", err)
		}
	})

	t.Run("symbolic link", func(t *testing.T) {
		source, err := os.ReadFile(filepath.Join("..", "..", "config.default.toml"))
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		target := filepath.Join(dir, "matching-defaults.toml")
		writeFile(t, target, string(source))
		path := filepath.Join(dir, "config.default.toml")
		if err := os.Symlink(target, path); err != nil {
			t.Skipf("symbolic links unavailable: %v", err)
		}
		_, _, err = Load(path, filepath.Join(dir, "config.toml"), filepath.Join(dir, "secrets.toml"))
		if err == nil || !strings.Contains(err.Error(), "must be a regular file") {
			t.Fatalf("expected symbolic link rejection; got %v", err)
		}
	})
}
