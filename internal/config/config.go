// Package config loads and validates the application's TOML settings.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/BurntSushi/toml"
)

type Config struct {
	Server    ServerConfig              `toml:"server"`
	Balancer  BalancerConfig            `toml:"balancer"`
	Database  DatabaseConfig            `toml:"database"`
	Logging   LoggingConfig             `toml:"logging"`
	Providers map[string]ProviderConfig `toml:"providers"`
}

type ServerConfig struct {
	Host string `toml:"host"`
	Port int    `toml:"port"`
}

type BalancerConfig struct {
	Strategy               string   `toml:"strategy"`
	Order                  []string `toml:"order"`
	FailureThreshold       int64    `toml:"failure_threshold"`
	CooldownSeconds        int64    `toml:"cooldown_seconds"`
	ProviderTimeoutSeconds int64    `toml:"provider_timeout_seconds"`
}

type DatabaseConfig struct {
	Path string `toml:"path"`
}

type LoggingConfig struct {
	Level string `toml:"level"`
}

// ProviderConfig describes a named instance of a provider adapter.
type ProviderConfig struct {
	Adapter         string `toml:"adapter"`
	Enabled         bool   `toml:"enabled"`
	Weight          int64  `toml:"weight"`
	MonthlyLimit    int64  `toml:"monthly_limit"`
	MonthlyResetDay int    `toml:"monthly_reset_day"`
}

type Secrets struct {
	Server    Credential            `toml:"server"`
	Providers map[string]Credential `toml:"providers"`
}

type Credential struct {
	APIKey string `toml:"api_key"`
}

// Load reads mandatory defaults, optional deployment overrides and mandatory
// credentials. Tables merge by key, while scalars and arrays replace defaults.
// Credentials are decoded separately and never merged into Config.
func Load(defaultPath, overridePath, secretsPath string) (Config, Secrets, error) {
	defaults, err := loadTable(defaultPath, "default configuration", false)
	if err != nil {
		return Config{}, Secrets{}, err
	}
	overrides, err := loadTable(overridePath, "configuration overrides", true)
	if err != nil {
		return Config{}, Secrets{}, err
	}
	mergeTables(defaults, overrides)

	var merged bytes.Buffer
	if err := toml.NewEncoder(&merged).Encode(defaults); err != nil {
		return Config{}, Secrets{}, fmt.Errorf("encode effective configuration: invalid value")
	}
	var cfg Config
	if err := decodeStrict(merged.String(), "effective configuration", &cfg); err != nil {
		return Config{}, Secrets{}, err
	}

	data, err := os.ReadFile(secretsPath)
	if err != nil {
		return Config{}, Secrets{}, fmt.Errorf("read secrets: %w", err)
	}
	var secrets Secrets
	if err := decodeStrict(string(data), "secrets", &secrets); err != nil {
		return Config{}, Secrets{}, err
	}
	if err := cfg.validate(secrets); err != nil {
		return Config{}, Secrets{}, err
	}
	return cfg, secrets, nil
}

func loadTable(path, label string, optional bool) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if optional && errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", label, err)
	}

	table := make(map[string]any)
	if _, err := toml.Decode(string(data), &table); err != nil {
		return nil, configurationError(label, err)
	}
	return table, nil
}

func mergeTables(base, overrides map[string]any) {
	for key, value := range overrides {
		baseTable, baseOK := base[key].(map[string]any)
		overrideTable, overrideOK := value.(map[string]any)
		if baseOK && overrideOK {
			mergeTables(baseTable, overrideTable)
			continue
		}
		base[key] = value
	}
}

func decodeStrict(data, label string, dst any) error {
	metadata, err := toml.Decode(data, dst)
	if err != nil {
		return configurationError(label, err)
	}

	var unknown []string
	for _, key := range metadata.Undecoded() {
		unknown = append(unknown, key.String())
	}
	if len(unknown) != 0 {
		return fmt.Errorf("%s: unknown keys: %s", label, strings.Join(unknown, ", "))
	}
	return nil
}

// TOML decoding errors may include literal values or source lines. Report
// the stage and, when available, the line number instead of those values.
func configurationError(label string, err error) error {
	var parseError toml.ParseError
	if errors.As(err, &parseError) {
		return fmt.Errorf("%s: invalid TOML at line %d", label, parseError.Position.Line)
	}
	return fmt.Errorf("%s: invalid TOML or incompatible value type", label)
}
