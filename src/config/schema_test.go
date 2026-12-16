package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCanonicalConfigMapsDeclaredFlatWebhookAndNotificationKeys(t *testing.T) {
	canonical := canonicalConfigMap(map[string]interface{}{
		"metrics": map[string]interface{}{
			"prometheus": map[string]interface{}{"token": "prom-token"},
			"loki": map[string]interface{}{
				"token":    map[string]interface{}{"pull": "loki-pull", "push": "loki-push"},
				"username": "loki-user", "password": "loki-password",
			},
		},
		"backup": map[string]interface{}{"encryption": map[string]interface{}{"password": "backup-password"}},
		"contact": map[string]interface{}{"admin": map[string]interface{}{
			"webhooks_telegram":        "https://hooks.example/telegram",
			"webhooks_telegram_secret": "signing-key",
		}},
		"notify": map[string]interface{}{"email": map[string]interface{}{
			"smtp_host": "mail.example", "smtp_password": "mail-secret",
			"from_email": "noreply@example.test", "events_startup": true,
		}},
	})
	require.Equal(t, "https://hooks.example/telegram", getPathValue(canonical, "server.contact.admin.webhooks.telegram"))
	require.Equal(t, "signing-key", getPathValue(canonical, "server.contact.admin.webhooks.telegram_secret"))
	require.Equal(t, "mail.example", getPathValue(canonical, "server.notifications.email.smtp.host"))
	require.Equal(t, "mail-secret", getPathValue(canonical, "server.notifications.email.smtp.password"))
	require.Equal(t, true, getPathValue(canonical, "server.notifications.email.events.startup"))
	require.Equal(t, "prom-token", getPathValue(canonical, "server.metrics.auth.tokens.prometheus"))
	require.Equal(t, "loki-pull", getPathValue(canonical, "server.metrics.auth.tokens.loki"))
	require.Equal(t, "loki-push", getPathValue(canonical, "server.metrics.loki.token.push"))
	require.Equal(t, "loki-user", getPathValue(canonical, "server.metrics.loki.username"))
	require.Equal(t, "loki-password", getPathValue(canonical, "server.metrics.loki.password"))
	require.Equal(t, "backup-password", getPathValue(canonical, "server.backup.encryption_password"))
	require.Equal(t, "contact.admin.webhooks_telegram", canonicalConfigPath("server.contact.admin.webhooks.telegram"))
	require.Equal(t, "contact.admin.webhooks_telegram_secret", canonicalConfigPath("server.contact.admin.webhooks.telegram_secret"))
	require.Equal(t, "notify.email.smtp_password", canonicalConfigPath("server.notifications.email.smtp.password"))
	require.Equal(t, "metrics.prometheus.token", canonicalConfigPath("server.metrics.auth.tokens.prometheus"))
	require.Equal(t, "metrics.loki.token.pull", canonicalConfigPath("server.metrics.auth.tokens.loki"))
	require.Equal(t, "backup.encryption.password", canonicalConfigPath("server.backup.encryption_password"))
}

func TestSecretsConfigFilterKeepsOnlyCredentials(t *testing.T) {
	filtered := filterSecretConfig(map[string]interface{}{
		"server": map[string]interface{}{
			"token":   "adm_secret",
			"address": "127.0.0.1",
			"metrics": map[string]interface{}{
				"loki": map[string]interface{}{
					"token":    map[string]interface{}{"push": "loki-push"},
					"username": "loki-user", "password": "loki-password",
				},
			},
			"contact": map[string]interface{}{"admin": map[string]interface{}{
				"webhooks": map[string]interface{}{"telegram": "https://hooks.example/secret"},
			}},
		},
	}, "")
	require.Equal(t, "adm_secret", getPathValue(filtered, "server.token"))
	require.Equal(t, "https://hooks.example/secret", getPathValue(filtered, "server.contact.admin.webhooks.telegram"))
	require.Equal(t, "loki-push", getPathValue(filtered, "server.metrics.loki.token.push"))
	require.Equal(t, "loki-user", getPathValue(filtered, "server.metrics.loki.username"))
	require.Equal(t, "loki-password", getPathValue(filtered, "server.metrics.loki.password"))
	_, exists := getConfigPath(filtered, "server.address")
	require.False(t, exists)
}
