package config

import (
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
)

func (c Config) validate(secrets Secrets) error {
	if strings.TrimSpace(c.Server.Host) == "" {
		return fmt.Errorf("server.host: required")
	}
	if c.Server.Port < 1 || c.Server.Port > 65535 {
		return fmt.Errorf("server.port: must be between 1 and 65535")
	}

	switch c.Balancer.Strategy {
	case "priority", "round-robin", "smooth-weighted-round-robin", "quota-proportional":
	default:
		return fmt.Errorf("balancer.strategy: unsupported strategy")
	}
	if c.Balancer.FailureThreshold <= 0 {
		return fmt.Errorf("balancer.failure_threshold: must be positive")
	}
	if c.Balancer.CooldownSeconds <= 0 || c.Balancer.CooldownSeconds > math.MaxInt64/int64(time.Second) {
		return fmt.Errorf("balancer.cooldown_seconds: must be a positive supported duration")
	}

	if c.Balancer.ProviderTimeoutSeconds <= 0 || c.Balancer.ProviderTimeoutSeconds > math.MaxInt64/int64(time.Second) {
		return fmt.Errorf("balancer.provider_timeout_seconds: must be a positive supported duration")
	}

	if strings.TrimSpace(c.Database.Path) == "" {
		return fmt.Errorf("database.path: required")
	}
	switch c.Logging.Level {
	case "DEBUG", "INFO", "WARN", "ERROR":
	default:
		return fmt.Errorf("logging.level: must be DEBUG, INFO, WARN or ERROR")
	}

	if secrets.Server.APIKey == "" || strings.IndexFunc(secrets.Server.APIKey, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0 {
		return fmt.Errorf("secrets.server.api_key: required without whitespace or control characters")
	}

	ordered := make(map[string]bool, len(c.Balancer.Order))
	for _, name := range c.Balancer.Order {
		if _, ok := c.Providers[name]; !ok {
			return fmt.Errorf("balancer.order: unknown provider %q", name)
		}
		if ordered[name] {
			return fmt.Errorf("balancer.order: duplicate provider %q", name)
		}
		ordered[name] = true
	}

	for name, provider := range c.Providers {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("providers: empty provider name")
		}
		if strings.TrimSpace(provider.Adapter) == "" || provider.Adapter != strings.TrimSpace(provider.Adapter) {
			return fmt.Errorf("providers.%s.adapter: required without surrounding whitespace", name)
		}
		if provider.Weight <= 0 {
			return fmt.Errorf("providers.%s.weight: must be positive", name)
		}
		if provider.MonthlyLimit < 0 || (provider.Enabled && provider.MonthlyLimit == 0) {
			return fmt.Errorf("providers.%s.monthly_limit: must be nonnegative and positive when enabled", name)
		}
		if provider.MonthlyResetDay < 1 || provider.MonthlyResetDay > 31 {
			return fmt.Errorf("providers.%s.monthly_reset_day: must be between 1 and 31", name)
		}
		if !provider.Enabled {
			continue
		}
		if !ordered[name] {
			return fmt.Errorf("balancer.order: enabled provider %q is missing", name)
		}
		credential, ok := secrets.Providers[name]
		if !ok {
			return fmt.Errorf("secrets.providers.%s.api_key: credential table required when enabled", name)
		}
		// Whether an empty key is supported depends on the provider.
		// The enabled adapter validates that requirement at startup.
		if strings.IndexFunc(credential.APIKey, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r)
		}) >= 0 {
			return fmt.Errorf("secrets.providers.%s.api_key: must not contain whitespace or control characters", name)
		}
	}

	for name := range secrets.Providers {
		if _, ok := c.Providers[name]; !ok {
			return fmt.Errorf("secrets.providers: unknown provider %q", name)
		}
	}
	return nil
}
