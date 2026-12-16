package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestMigrateLegacyConfigLayoutKeepsSourceAndCanonicalPrecedence(t *testing.T) {
	configDir := t.TempDir()
	path := filepath.Join(configDir, "server.yml")
	original := []byte("# Existing operator configuration.\nserver:\n  port: 8080\n  pidfile: false\n  database:\n    driver: sqlite\n  branding:\n    # Keep this comment.\n    title: Legacy title\n  token: operator-token\ndb:\n  driver: postgres\n")
	require.NoError(t, os.WriteFile(path, original, 0600))

	migrateLegacyConfigFile(path)

	backup, err := os.ReadFile(path + ".bak")
	require.NoError(t, err)
	assert.Equal(t, original, backup)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), "# Keep this comment.")
	assert.Contains(t, string(data), "driver: postgres")
	assert.NotContains(t, string(data), "driver: sqlite")

	var migrated map[string]interface{}
	require.NoError(t, yaml.Unmarshal(data, &migrated))
	server, _ := migrated["server"].(map[string]interface{})
	require.NotContains(t, server, "database")
	require.NotContains(t, server, "pidfile")
	assert.Equal(t, false, server["pid"])
	assert.Equal(t, "operator-token", server["token"])
	assert.Contains(t, migrated, "branding")
}

func TestMigrateLegacyServerKeysAndNestedValues(t *testing.T) {
	var document yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(`server:
  port: 8080
  https_port: 8443
  email:
    smtp:
      host: mail.example
      password: mail-secret
    from_name: Legacy sender
  notifications:
    email:
      smtp:
        tls: true
  logging:
    access_format: nginx
    access:
      filename: access.log
      format: json
  schedule:
    backup_daily: "@hourly"
  scheduler:
    log_rotation:
      compress: false
  security_headers:
    hsts: true
    hsts_max_age: 600
`), &document))

	require.True(t, migrateLegacyServerNode(document.Content[0]))
	migrated, err := yaml.Marshal(&document)
	require.NoError(t, err)
	var values map[string]interface{}
	require.NoError(t, yaml.Unmarshal(migrated, &values))
	require.Equal(t, "8080,8443", getConfigPathValue(values, "server.port"))
	require.Equal(t, "mail.example", getConfigPathValue(values, "notify.email.smtp_host"))
	require.Equal(t, "mail-secret", getConfigPathValue(values, "notify.email.smtp_password"))
	require.Equal(t, "Legacy sender", getConfigPathValue(values, "notify.email.from_name"))
	require.Equal(t, true, getConfigPathValue(values, "notify.email.smtp_tls"))
	require.Equal(t, "nginx", getConfigPathValue(values, "log.access.type"))
	require.Equal(t, "access.log", getConfigPathValue(values, "log.access.file"))
	require.Equal(t, "@hourly", getConfigPathValue(values, "scheduler.backup_daily.schedule"))
	require.Equal(t, false, getConfigPathValue(values, "log.compress"))
	require.Equal(t, true, getConfigPathValue(values, "web.hsts.enabled"))
	require.Equal(t, 600, getConfigPathValue(values, "web.hsts.max_age_seconds"))
}

func TestMigrateLegacyTailRuleAndLanguageMaps(t *testing.T) {
	var document yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(`server:
  web:
    cache:
      static:
        before: 1
        max:
          age: 30
        min:
          age: 20
        max_age: 60
        after: 2
  branding:
    content:
      about:
        body:
          default: Default text
          fr: French text
    tagline:
      default: Default tagline
`), &document))

	require.True(t, migrateLegacyServerNode(document.Content[0]))
	migrated, err := yaml.Marshal(&document)
	require.NoError(t, err)
	var values map[string]interface{}
	require.NoError(t, yaml.Unmarshal(migrated, &values))
	assert.Equal(t, 60, getConfigPathValue(values, "web.cache.static.max_age"))
	assert.Equal(t, 20, getConfigPathValue(values, "web.cache.static.min_age"))
	assert.Less(t, strings.Index(string(migrated), "before:"), strings.Index(string(migrated), "min_age:"))
	assert.Less(t, strings.Index(string(migrated), "min_age:"), strings.Index(string(migrated), "after:"))
	assert.Equal(t, "Default text", getConfigPathValue(values, "branding.content.about.body.default"))
	assert.Equal(t, "French text", getConfigPathValue(values, "branding.content.about.body.fr"))
	assert.Equal(t, "Default tagline", getConfigPathValue(values, "branding.tagline.default"))
}

func TestMigrateLegacyDNSCredentialAliases(t *testing.T) {
	var document yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(`server:
  ssl:
    letsencrypt:
      dns_credentials_CF_DNS_API_TOKEN: legacy-token
      dns_credentials_CF_ZONE_API_TOKEN: zone-token
      dns_credentials:
        CF_DNS_API_TOKEN: canonical-token
`), &document))

	require.True(t, migrateLegacyServerNode(document.Content[0]))
	migrated, err := yaml.Marshal(&document)
	require.NoError(t, err)
	var values map[string]interface{}
	require.NoError(t, yaml.Unmarshal(migrated, &values))
	assert.Equal(t, "canonical-token", getConfigPathValue(values, "ssl.letsencrypt.dns_credentials.CF_DNS_API_TOKEN"))
	assert.Equal(t, "zone-token", getConfigPathValue(values, "ssl.letsencrypt.dns_credentials.CF_ZONE_API_TOKEN"))
	assert.Nil(t, getConfigPathValue(values, "ssl.letsencrypt.dns_credentials_CF_DNS_API_TOKEN"))
}

func TestMigrateLegacySecurityWebAdminAndDatabaseAliases(t *testing.T) {
	var document yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(`server:
  admin:
    email: admin@example.test
    password: old-password
  security:
    hsts:
      enabled: true
    csrf:
      enabled: true
    nel:
      enabled: true
    headers:
      clear_site_data:
        enabled: true
        directives: ["cache", "cookies"]
      permissions_policy: "camera=()"
  web:
    favicon_url: https://example.test/favicon.ico
    ui:
      favicon: https://old.example.test/favicon.ico
      logo: https://example.test/logo.svg
    footer:
      custom_html: "<p>Footer</p>"
    cookie_consent:
      enabled: false
      message: Please choose
      policy_url: /privacy
db:
  type: postgres
  primary:
    host: db.example.test
    port: 5432
  cache:
    enabled: false
    offline_mode: true
`), &document))

	require.True(t, migrateLegacyServerNode(document.Content[0]))
	migrated, err := yaml.Marshal(&document)
	require.NoError(t, err)
	var values map[string]interface{}
	require.NoError(t, yaml.Unmarshal(migrated, &values))
	require.Equal(t, "admin@example.test", getConfigPathValue(values, "contact.admin.email"))
	require.Nil(t, getConfigPathValue(values, "contact.admin.password"))
	require.Equal(t, true, getConfigPathValue(values, "web.hsts.enabled"))
	require.Equal(t, true, getConfigPathValue(values, "web.csrf.enabled"))
	require.Equal(t, true, getConfigPathValue(values, "web.headers.nel_enabled"))
	require.Equal(t, true, getConfigPathValue(values, "web.headers.clear_site_data_enabled"))
	require.Equal(t, "https://example.test/favicon.ico", getConfigPathValue(values, "branding.favicon"))
	require.Equal(t, "https://example.test/logo.svg", getConfigPathValue(values, "branding.logo"))
	require.Equal(t, "<p>Footer</p>", getConfigPathValue(values, "branding.content.footer.body"))
	require.Equal(t, "html", getConfigPathValue(values, "branding.content.footer.format"))
	require.Equal(t, "Please choose", getConfigPathValue(values, "privacy.consent.message"))
	require.Equal(t, "/privacy", getConfigPathValue(values, "privacy.consent.policy_url"))
	require.Equal(t, "postgres", getConfigPathValue(values, "db.driver"))
	require.Equal(t, "db.example.test", getConfigPathValue(values, "db.host"))
	require.Equal(t, 5432, getConfigPathValue(values, "db.port"))
	require.Nil(t, getConfigPathValue(values, "db.cache.enabled"))
	require.Nil(t, getConfigPathValue(values, "db.cache.offline_mode"))
	require.Nil(t, getConfigPathValue(values, "web.permissions_policy"))
}

func TestMigrateLegacyScheduleKeepsUnmigratedValuesInBackup(t *testing.T) {
	configDir := t.TempDir()
	path := filepath.Join(configDir, "server.yml")
	original := []byte("server:\n  schedule:\n    unknown_task: '@hourly'\n    backup_daily: '99 99 * * *'\n")
	require.NoError(t, os.WriteFile(path, original, 0600))

	migrateLegacyConfigFile(path)

	backup, err := os.ReadFile(path + ".bak")
	require.NoError(t, err)
	assert.Equal(t, original, backup)
	migrated, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(migrated), "unknown_task")
	assert.NotContains(t, string(migrated), "99 99 * * *")
}

func TestMigrateLegacyTopLevelDatabaseWithoutServerSection(t *testing.T) {
	configDir := t.TempDir()
	path := filepath.Join(configDir, "server.yml")
	original := []byte("db:\n  type: postgres\n  primary:\n    host: db.example.test\n")
	require.NoError(t, os.WriteFile(path, original, 0600))

	migrateLegacyConfigFile(path)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var values map[string]interface{}
	require.NoError(t, yaml.Unmarshal(data, &values))
	require.Equal(t, "postgres", getConfigPathValue(values, "db.driver"))
	require.Equal(t, "db.example.test", getConfigPathValue(values, "db.host"))
	require.Nil(t, getConfigPathValue(values, "db.primary"))
}

func TestMigrateLegacyTopLevelSectionsInMixedLayout(t *testing.T) {
	configDir := t.TempDir()
	path := filepath.Join(configDir, "server.yml")
	original := []byte("server:\n  port: 8080\ndb:\n  type: postgres\nmetrics:\n  auth:\n    tokens:\n      prometheus: legacy-token\n")
	require.NoError(t, os.WriteFile(path, original, 0600))

	migrateLegacyConfigFile(path)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var values map[string]interface{}
	require.NoError(t, yaml.Unmarshal(data, &values))
	assert.Equal(t, "postgres", getConfigPathValue(values, "db.driver"))
	assert.Equal(t, "legacy-token", getConfigPathValue(values, "metrics.prometheus.token"))
	assert.Nil(t, getConfigPathValue(values, "metrics.auth"))
}

func getConfigPathValue(values map[string]interface{}, path string) interface{} {
	value, _ := getConfigPath(values, path)
	return value
}

func TestImportLegacyAppSecretsBacksUpBeforeRemovingValues(t *testing.T) {
	configDir := t.TempDir()
	path := filepath.Join(configDir, "server.yml")
	original := []byte("server:\n  security:\n    installation_secret: encoded-current\n    installation_secret_previous: encoded-old\n    installation_secret_previous_expires: 2026-12-31T00:00:00Z\n    encryption_key_previous: encoded-encryption-old\n    encryption_key_previous_expires: 2026-12-31T00:00:00Z\n")
	require.NoError(t, os.WriteFile(path, original, 0600))
	imported := map[string]string{}

	err := ImportLegacyAppSecrets(configDir, func(name, value string) error {
		if _, exists := imported[name]; !exists {
			imported[name] = value
		}
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"installation_secret":                "encoded-current",
		"installation_secret_previous":       "encoded-old",
		"installation_secret_previous_until": "2026-12-31T00:00:00Z",
		"encryption_key_previous":            "encoded-encryption-old",
		"encryption_key_previous_until":      "2026-12-31T00:00:00Z",
	}, imported)
	backup, err := os.ReadFile(path + ".bak")
	require.NoError(t, err)
	assert.Equal(t, original, backup)
	active, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(active), "installation_secret")
	assert.NotContains(t, string(active), "encryption_key_previous")
}

func TestImportLegacyAppSecretsKeepsFileWhenImportFails(t *testing.T) {
	configDir := t.TempDir()
	path := filepath.Join(configDir, "server.yml")
	original := []byte("security:\n  installation_secret: encoded-current\n")
	require.NoError(t, os.WriteFile(path, original, 0600))

	err := ImportLegacyAppSecrets(configDir, func(string, string) error {
		return errors.New("database unavailable")
	})
	require.Error(t, err)
	active, readErr := os.ReadFile(path)
	require.NoError(t, readErr)
	assert.Equal(t, original, active)
	assert.NoFileExists(t, path+".bak")
}

func TestImportLegacyAppSecretsUsesHighestPrecedenceFile(t *testing.T) {
	configDir := t.TempDir()
	dropDir := configDropInDir(configDir)
	require.NoError(t, os.MkdirAll(dropDir, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("security:\n  installation_secret: base\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dropDir, "a.yml"), []byte("security:\n  installation_secret: first-drop-in\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dropDir, "z.yml"), []byte("security:\n  installation_secret: last-drop-in\n"), 0600))
	imported := map[string]string{}

	err := ImportLegacyAppSecrets(configDir, func(name, value string) error {
		if _, exists := imported[name]; !exists {
			imported[name] = value
		}
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, "last-drop-in", imported["installation_secret"])
}
