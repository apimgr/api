package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/apimgr/api/src/health"
	"github.com/apimgr/api/src/paths"
)

// initTestPaths points the paths package at fresh temp directories for
// config/data/logs so Load/Save exercise real file I/O without touching the
// developer's actual config directory. paths has no per-test reset, so each
// call re-initializes with a distinct temp dir.
func initTestPaths(t *testing.T) (configDir, dataDir string) {
	t.Helper()
	configDir = t.TempDir()
	dataDir = t.TempDir()
	logDir := t.TempDir()
	paths.SetApplicationPathOverrides(configDir, dataDir, logDir)
	return configDir, dataDir
}

func TestUnreadableSecretsArePreservedWithoutGeneratingReplacement(t *testing.T) {
	configDir, _ := initTestPaths(t)
	resetGlobalConfig(t)
	t.Cleanup(func() {
		health.SetDegradedReasonSource("secrets_unreadable", "secrets_file", false)
		health.SetDegradedReasonSource("server_token_invalid", "operator_token", false)
	})
	secretsPath := filepath.Join(configDir, "secrets.yml")
	original := []byte("server:\n  token: [broken\n")
	require.NoError(t, os.WriteFile(secretsPath, original, 0600))

	cfg, err := Load(nil)
	require.NoError(t, err)
	assert.Empty(t, cfg.Server.Token)
	assert.True(t, health.HasDegradedReason("secrets_unreadable"))
	assert.True(t, health.HasDegradedReason("server_token_invalid"))
	after, err := os.ReadFile(secretsPath)
	require.NoError(t, err)
	assert.Equal(t, original, after)
}

func TestInvalidOperatorTokenIsPreservedAndDegradesHealth(t *testing.T) {
	configDir, _ := initTestPaths(t)
	resetGlobalConfig(t)
	t.Cleanup(func() { health.SetDegradedReasonSource("server_token_invalid", "operator_token", false) })
	secretsPath := filepath.Join(configDir, "secrets.yml")
	require.NoError(t, os.WriteFile(secretsPath, []byte("server:\n  token: invalid-token\n"), 0600))

	cfg, err := Load(nil)
	require.NoError(t, err)
	assert.Equal(t, "invalid-token", cfg.Server.Token)
	assert.True(t, health.HasDegradedReason("server_token_invalid"))
	assert.False(t, validOperatorToken(cfg.Server.Token))
}

func TestI2PConfigNormalization(t *testing.T) {
	cfg, warnings := (I2PConfig{SAMAddress: "", VirtualPort: 0, InboundLength: 8, OutboundLength: -1, InboundQuantity: 0, OutboundQuantity: 17, BootstrapTimeout: 29}).Normalized()
	assert.Equal(t, "127.0.0.1:7656", cfg.SAMAddress)
	assert.Equal(t, 80, cfg.VirtualPort)
	assert.Equal(t, 3, cfg.InboundLength)
	assert.Equal(t, 3, cfg.OutboundLength)
	assert.Equal(t, 5, cfg.InboundQuantity)
	assert.Equal(t, 5, cfg.OutboundQuantity)
	assert.Equal(t, 300, cfg.BootstrapTimeout)
	assert.Len(t, warnings, 6)
}

func TestI2PEnabledEnvironmentOverride(t *testing.T) {
	t.Setenv("I2P_ENABLED", "false")
	cfg := &ServerConfig{}
	cfg.Server.I2P.Enabled = true
	applyI2PEnvOverrides(cfg)
	assert.False(t, cfg.Server.I2P.Enabled)
	t.Setenv("I2P_ENABLED", "true")
	applyI2PEnvOverrides(cfg)
	assert.True(t, cfg.Server.I2P.Enabled)
}

// resetGlobalConfig clears the package-level currentConfig singleton so
// tests don't leak state into each other via Get()/Set().
func resetGlobalConfig(t *testing.T) {
	t.Helper()
	configMu.Lock()
	currentConfig = nil
	configMu.Unlock()
	t.Cleanup(func() {
		configMu.Lock()
		currentConfig = nil
		configMu.Unlock()
	})
}

// TestDefaultConfig checks the built-in defaults match what AI.md PART 12
// / the struct doc comments promise: sane hostname fallback, expected
// feature toggles, and a port in the documented 64xxx random range.
func TestDefaultConfig(t *testing.T) {
	initTestPaths(t)

	cfg := defaultConfig()
	require.NotNil(t, cfg)
	assert.Equal(t, "https://services.nvd.nist.gov/rest/json/cves/2.0", cfg.Data["cve"].(map[string]interface{})["source"])
	assert.Equal(t, false, cfg.Data["cve"].(map[string]interface{})["filter_by_cpe"])
	assert.Equal(t, false, cfg.Data["trivy"].(map[string]interface{})["enabled"])

	assert.Equal(t, "[::]", cfg.Server.Address)
	assert.Equal(t, "production", cfg.Server.Mode)
	assert.True(t, cfg.Server.PIDFile)
	assert.Equal(t, "v1", cfg.Server.APIVersion)
	assert.False(t, cfg.Server.SSL.Enabled)
	assert.Equal(t, RateLimitClassConfig{Requests: 10, Window: 900}, cfg.Server.RateLimit.Strict)
	assert.Equal(t, RateLimitClassConfig{Requests: 5, Window: 900}, cfg.Server.RateLimit.AuthFailures)
	assert.Equal(t, "sqlite", cfg.Server.Database.Driver)
	assert.Equal(t, DatabaseCacheConfig{
		Enabled: false, Path: filepath.Join(paths.DataDir(), "db", "cache.db"),
		SyncInterval: "30s", OfflineMode: true, MaxAge: "1h",
	}, cfg.Server.Database.Cache)
	assert.Equal(t, "dark", cfg.Web.UI.Theme)
	assert.Equal(t, "", cfg.Web.UI.Accent)
	assert.Equal(t, 3, cfg.Server.Notifications.WebUI.Duration)
	assert.Equal(t, 5, cfg.Server.Notifications.WebUI.WarningDuration)
	assert.Equal(t, []string{"*"}, cfg.Web.CORS.AllowedOrigins)
	assert.NotEmpty(t, cfg.Server.FQDN)
	assert.Equal(t, "en", cfg.Server.I18N.DefaultLanguage)
	assert.Equal(t, []string{"en", "es", "zh", "fr", "ar", "de", "it", "ja"}, cfg.Server.I18N.AvailableLanguages)
	assert.Equal(t, ServerTokenConfig{MaxLinked: 25, CookieMaxAge: "1y", IdlePurgeDays: 0}, cfg.Server.Tokens)
	assert.Equal(t, DefaultRestoreConfig(), cfg.Server.Restore)
	assert.Equal(t, "none", cfg.Server.Logs.Audit.Keep)
	assert.Empty(t, cfg.Server.Logs.Audit.Group)
	assert.Equal(t, 10, cfg.Server.Security.AbuseDetection.RequestFlood.Multiplier)
	assert.Equal(t, 60*time.Second, cfg.Server.Security.AbuseDetection.RequestFlood.Window)
	assert.Equal(t, time.Hour, cfg.Server.Security.AbuseDetection.RequestFlood.BlockDuration)
	assert.Equal(t, WebReportsConfig{RateLimitPerMinute: 60, RateLimitPerIPBurst: 10}, cfg.Web.Reports)
	assert.Equal(t, DefaultServerLimitsConfig(), cfg.Server.Limits)
	assert.Equal(t, DefaultDiskLowConfig(), cfg.Server.Notifications.DiskLow)
	assert.Equal(t, DefaultDatabaseErrorConfig(), cfg.Server.Notifications.DatabaseError)
	assert.Equal(t, DebugConfig{
		Pprof:                true,
		LogQueries:           true,
		LogCache:             true,
		LogBodies:            false,
		MaxBodyLogSize:       "10KB",
		BlockProfileRate:     1,
		MutexProfileFraction: 1,
		RuntimeEndpoints:     true,
	}, cfg.Debug)

	if paths.IsRunningInContainer() {
		assert.Equal(t, "80", cfg.Server.Port)
	} else {
		port, err := stringToInt(cfg.Server.Port)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, port, 64000)
		assert.LessOrEqual(t, port, 64999)
	}
	encoded, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), "debug:")
	assert.NotContains(t, string(encoded), "server:\n  debug:")
}

func TestUIAccentNormalization(t *testing.T) {
	got, warnings := (UIConfig{Accent: "#Ab12Ef"}).Normalized()
	assert.Equal(t, "#ab12ef", got.Accent)
	assert.Empty(t, warnings)

	got, warnings = (UIConfig{Accent: "blue"}).Normalized()
	assert.Empty(t, got.Accent)
	assert.Equal(t, []string{"invalid web.ui.accent; using the built-in color"}, warnings)
}

func TestInvalidRuntimeConfigLayerFallsThrough(t *testing.T) {
	base := map[string]interface{}{
		"web":    map[string]interface{}{"ui": map[string]interface{}{"accent": "#abcdef"}},
		"notify": map[string]interface{}{"webui": map[string]interface{}{"warning_duration": 8}},
	}
	values := map[string]interface{}{
		"web":    map[string]interface{}{"ui": map[string]interface{}{"accent": "bad"}},
		"notify": map[string]interface{}{"webui": map[string]interface{}{"warning_duration": -1}},
	}
	got := discardInvalidRuntimeConfig(canonicalConfigMap(values), "server.d/20-test.yml")
	if _, exists := getConfigPath(got, "web.ui.accent"); exists {
		t.Fatal("invalid accent remains in the layer")
	}
	if _, exists := getConfigPath(got, "server.notifications.webui.warning_duration"); exists {
		t.Fatal("invalid warning duration remains in the layer")
	}
	canonicalBase := canonicalConfigMap(base)
	merged := mergeConfigMap(canonicalBase, canonicalBase, got)
	if value := getPathValue(merged, "web.ui.accent"); value != "#abcdef" {
		t.Fatalf("merged accent = %v, want lower-layer value", value)
	}
	if value := getPathValue(merged, "server.notifications.webui.warning_duration"); value != 8 {
		t.Fatalf("merged warning duration = %v, want lower-layer value", value)
	}
}

func TestRuntimeConfigWarningUsesLayerSourceLine(t *testing.T) {
	configDir, _ := initTestPaths(t)
	dropInDir := filepath.Join(configDir, "server.d")
	require.NoError(t, os.MkdirAll(dropInDir, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(dropInDir, "20-ui.yml"), []byte("web:\n  ui:\n    theme: dark\n    accent: invalid\nnotify:\n  webui:\n    duration: -1\n"), 0600))
	location := findConfigLayerValueLocation("server.d/20-ui.yml", "web.ui.accent")
	assert.Equal(t, "server.d/20-ui.yml", location.file)
	assert.Equal(t, 4, location.line)
	location = findConfigLayerValueLocation("server.d/20-ui.yml", "server.notifications.webui.duration")
	assert.Equal(t, "server.d/20-ui.yml", location.file)
	assert.Equal(t, 7, location.line)
}

func TestDefaultConfigOmitsAccountAndPermissionsPolicySettings(t *testing.T) {
	cfg := defaultConfig()
	encoded, err := yaml.Marshal(cfg)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "users:")
	assert.NotContains(t, string(encoded), "permissions_policy:")
	header := cfg.Web.PermissionsPolicy.Header()
	assert.Contains(t, header, "camera=()")
	assert.Contains(t, header, "autoplay=(self)")
	assert.Contains(t, header, "attribution-reporting=()")
	assert.NotContains(t, header, "ambient-light-sensor")
	assert.NotContains(t, header, "battery=")
	assert.NotContains(t, header, "interest-cohort")
	assert.NotContains(t, header, "web-share")
}

func TestRateLimitConfigNormalization(t *testing.T) {
	got, warnings := (RateLimitConfig{}).Normalized()
	assert.Equal(t, RateLimitClassConfig{Requests: 120, Window: 60}, got.Read)
	assert.Equal(t, RateLimitClassConfig{Requests: 10, Window: 900}, got.Strict)
	assert.Equal(t, RateLimitClassConfig{Requests: 5, Window: 900}, got.AuthFailures)
	assert.Equal(t, 240, got.GlobalBurst)
	assert.Len(t, warnings, 6)
}

func TestServerTokenConfigNormalization(t *testing.T) {
	cfg, warnings := (ServerTokenConfig{
		MaxLinked:     -1,
		CookieMaxAge:  "0s",
		IdlePurgeDays: -1,
	}).Normalized()
	assert.Equal(t, ServerTokenConfig{MaxLinked: 25, CookieMaxAge: "1y", IdlePurgeDays: 0}, cfg)
	assert.Len(t, warnings, 3)

	duration, err := parseTokenCookieMaxAge("1y")
	require.NoError(t, err)
	assert.Equal(t, int64(365*24*time.Hour), int64(duration))
	duration, err = parseTokenCookieMaxAge("24h")
	require.NoError(t, err)
	assert.Equal(t, int64(24*time.Hour), int64(duration))
}

func TestDatabaseCacheConfigNormalization(t *testing.T) {
	initTestPaths(t)
	cfg, warnings := (DatabaseCacheConfig{SyncInterval: "invalid", MaxAge: "0s"}).Normalized()
	assert.Equal(t, filepath.Join(paths.DataDir(), "db", "cache.db"), cfg.Path)
	assert.Equal(t, "30s", cfg.SyncInterval)
	assert.Equal(t, "1h", cfg.MaxAge)
	assert.Len(t, warnings, 2)

	cfg, warnings = (DatabaseCacheConfig{Enabled: true, Path: "/var/lib/api/cache.db", SyncInterval: "10s", OfflineMode: false, MaxAge: "5m"}).Normalized()
	assert.True(t, cfg.Enabled)
	assert.Equal(t, "/var/lib/api/cache.db", cfg.Path)
	assert.Equal(t, "10s", cfg.SyncInterval)
	assert.False(t, cfg.OfflineMode)
	assert.Equal(t, "5m", cfg.MaxAge)
	assert.Empty(t, warnings)
}

func TestDebugConfigNormalization(t *testing.T) {
	cfg, warnings := (DebugConfig{BlockProfileRate: -1, MutexProfileFraction: -2}).Normalized()
	assert.Equal(t, 1, cfg.BlockProfileRate)
	assert.Equal(t, 1, cfg.MutexProfileFraction)
	assert.Len(t, warnings, 2)
}

func TestRestoreConfigNormalizationAndSizeParsing(t *testing.T) {
	cfg, warnings := (RestoreConfig{MaxArchiveSize: "bad", MaxExpandedSize: "8G", MaxFiles: 0, MaxFileSize: "1G", MaxRatio: 0}).Normalized()
	assert.Equal(t, "1G", cfg.MaxArchiveSize)
	assert.Equal(t, "8G", cfg.MaxExpandedSize)
	assert.Equal(t, 10000, cfg.MaxFiles)
	assert.Equal(t, "1G", cfg.MaxFileSize)
	assert.Equal(t, int64(100), cfg.MaxRatio)
	assert.Len(t, warnings, 3)

	for input, want := range map[string]int64{"1G": 1 << 30, "512M": 512 << 20, "2KiB": 2 << 10, "64B": 64} {
		got, err := ParseByteSize(input)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	for _, input := range []string{"", "0", "-1M", "9XB", "999999999999999999999G"} {
		_, err := ParseByteSize(input)
		assert.Error(t, err, input)
	}
}

func TestUpdateConfigNormalizedDeferDaysBounds(t *testing.T) {
	for _, deferDays := range []int{-1, 366} {
		cfg, warnings := (UpdateConfig{Branch: "daily", DeferDays: deferDays}).Normalized()
		if cfg.Branch != "devel" || cfg.DeferDays != 0 || len(warnings) != 2 {
			t.Fatalf("Normalized() = %#v, %v; want devel, defer 0, two warnings", cfg, warnings)
		}
	}
	cfg, warnings := (UpdateConfig{Branch: "stable", DeferDays: 365}).Normalized()
	if cfg.DeferDays != 365 || len(warnings) != 0 {
		t.Fatalf("Normalized() = %#v, %v; want defer 365 without warnings", cfg, warnings)
	}
}

func TestServerLimitsNormalization(t *testing.T) {
	got, warnings := (ServerLimitsConfig{MaxBodySize: "0", ReadTimeout: "bad", WriteTimeout: "0s", IdleTimeout: "-1m"}).Normalized()
	assert.Equal(t, DefaultServerLimitsConfig(), got)
	assert.Len(t, warnings, 4)
	assert.Equal(t, int64(10<<20), got.MaxBodySizeBytes())
}

func TestPrivacyDefaultsMatchProjectDataHandling(t *testing.T) {
	privacy := defaultPrivacyConfig()

	assert.True(t, privacy.Retention.ExportAvailable)
	assert.True(t, privacy.Retention.DeletionAvailable)
	assert.Empty(t, privacy.Retention.PeriodFor("en"))
	assert.Contains(t, privacy.DataCollectionContent(), "not retained as user records")
	assert.Contains(t, privacy.DataUsageContent(), "does not create user accounts")

	privacy.Data.Sold = true
	assert.Contains(t, privacy.DataUsageContent(), "may be shared or sold")
}

func TestPrivacyRetentionPeriodSupportsLanguageMapAndFallback(t *testing.T) {
	period := PrivacyRetentionConfig{Period: map[string]any{
		"en":      "English retention text",
		"fr":      "Texte de conservation",
		"default": "Fallback retention text",
	}}
	assert.Equal(t, "English retention text", period.PeriodFor("en"))
	assert.Equal(t, "Texte de conservation", period.PeriodFor("fr"))
	assert.Equal(t, "Fallback retention text", period.PeriodFor("ja"))
	assert.Equal(t, "Same in every language", (PrivacyRetentionConfig{Period: "Same in every language"}).PeriodFor("ja"))
	var fromYAML PrivacyRetentionConfig
	require.NoError(t, yaml.Unmarshal([]byte("period:\n  fr: Texte configure\n  default: Fallback\n"), &fromYAML))
	assert.Equal(t, "Texte configure", fromYAML.PeriodFor("fr"))
	assert.Equal(t, "Fallback", fromYAML.PeriodFor("de"))
}

func TestI18NConfigKeepsRequiredLanguagesAndAllowsOptionalNarrowing(t *testing.T) {
	cfg, warnings := (I18NConfig{
		DefaultLanguage:    "it",
		AvailableLanguages: []string{"en", "es", "fr", "de", "it", "ar", "ja", "xx"},
	}).Normalized()
	assert.Equal(t, []string{"en", "es", "fr", "ar", "de", "it", "ja"}, cfg.AvailableLanguages)
	assert.Equal(t, "it", cfg.DefaultLanguage)
	assert.Len(t, warnings, 1)

	cfg, warnings = (I18NConfig{AvailableLanguages: []string{"en", "ja"}}).Normalized()
	assert.Equal(t, []string{"en", "es", "fr", "ar", "de", "it", "ja"}, cfg.AvailableLanguages)
	assert.Equal(t, "en", cfg.DefaultLanguage)
	assert.Len(t, warnings, 5)
}

// stringToInt is a tiny local helper so the port-range assertion above
// doesn't need to pull in strconv just for one test.
func stringToInt(s string) (int, error) {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("not a digit: %q", r)
		}
		n = n*10 + int(r-'0')
	}
	return n, nil
}

// TestGenerateRandomPort checks the port is always exactly 5 digits and
// falls in the documented 64000-64999 range across many samples, since the
// generator does manual digit-by-digit string building that's easy to get
// wrong at the boundaries.
func TestGenerateRandomPort(t *testing.T) {
	for i := 0; i < 200; i++ {
		port := generateRandomPort()
		require.Len(t, port, 5)
		n, err := stringToInt(port)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, n, 64000)
		assert.LessOrEqual(t, n, 64999)
	}
}

// TestLoadCreatesDefaultWhenMissing verifies Load() writes a default
// server.yml the first time it's called against an empty config dir, and
// that the returned config is usable.
func TestLoadCreatesDefaultWhenMissing(t *testing.T) {
	configDir, _ := initTestPaths(t)
	resetGlobalConfig(t)

	cfg, err := Load(nil)
	require.NoError(t, err)
	require.NotNil(t, cfg)
	assert.True(t, cfg.FirstRun)

	configFile := filepath.Join(configDir, "server.yml")
	assert.FileExists(t, configFile)

	data, err := os.ReadFile(configFile)
	require.NoError(t, err)
	assert.Contains(t, string(data), "# Base configuration. Files in server.d/ override it")
	assert.FileExists(t, filepath.Join(configDir, "secrets.yml"))
}

// TestLoadReadsExistingFile verifies Load() parses an existing server.yml
// rather than overwriting it, and that a round-tripped value survives.
func TestLoadReadsExistingFile(t *testing.T) {
	configDir, _ := initTestPaths(t)
	resetGlobalConfig(t)

	cfg := defaultConfig()
	cfg.Server.FQDN = "roundtrip.example.com"
	cfg.Server.Branding.Title = "Custom Title"
	require.NoError(t, Save(cfg))
	_ = configDir

	loaded, err := Load(nil)
	require.NoError(t, err)
	assert.False(t, loaded.FirstRun)
	assert.Equal(t, "roundtrip.example.com", loaded.Server.FQDN)
	assert.Equal(t, "Custom Title", loaded.Server.Branding.Title)
}

// TestLoadInvalidYAMLUsesDefaults verifies malformed YAML is ignored at
// startup when no last-good in-memory copy exists.
func TestLoadInvalidYAMLUsesDefaults(t *testing.T) {
	configDir, _ := initTestPaths(t)
	resetGlobalConfig(t)

	require.NoError(t, os.MkdirAll(configDir, 0755))
	badFile := filepath.Join(configDir, "server.yml")
	require.NoError(t, os.WriteFile(badFile, []byte("server: [unterminated"), 0644))

	cfg, err := Load(nil)
	require.NoError(t, err)
	assert.Equal(t, defaultConfig().Server.Address, cfg.Server.Address)
	data, err := os.ReadFile(badFile)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "unterminated")
}

// TestLoadMigratesLegacyBareStringCORS verifies that an old-format
// server.yml with `web.cors` as a bare string (the pre-migration format)
// is auto-migrated on load into the nested
// `web.cors.allowed_origins: [<value>]` struct form, per AI.md PART 16 →
// "CORS Allow-list Resolution Order".
func TestLoadMigratesLegacyBareStringCORS(t *testing.T) {
	configDir, _ := initTestPaths(t)
	resetGlobalConfig(t)

	require.NoError(t, os.MkdirAll(configDir, 0755))
	legacyFile := filepath.Join(configDir, "server.yml")
	legacyYAML := "web:\n  cors: https://legacy.example.com\n"
	require.NoError(t, os.WriteFile(legacyFile, []byte(legacyYAML), 0644))

	cfg, err := Load(nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"https://legacy.example.com"}, cfg.Web.CORS.AllowedOrigins)
}

func TestWebLLMSDefaultsAndConfig(t *testing.T) {
	configDir, _ := initTestPaths(t)
	resetGlobalConfig(t)
	defaults := defaultConfig().Web.LLMS
	assert.True(t, defaults.IncludeEndpoints)
	assert.False(t, defaults.IncludeSchemas)
	assert.Empty(t, defaults.CustomSections)

	require.NoError(t, os.MkdirAll(configDir, 0700))
	content := "web:\n  llms:\n    include_endpoints: false\n    include_schemas: true\n"
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "server.yml"), []byte(content), 0600))
	cfg, err := Load(nil)
	require.NoError(t, err)
	assert.False(t, cfg.Web.LLMS.IncludeEndpoints)
	assert.True(t, cfg.Web.LLMS.IncludeSchemas)
	assert.Empty(t, cfg.Web.LLMS.CustomSections)
}

// TestCORSConfigUnmarshalYAML_StructForm verifies the current nested-struct
// form still parses correctly (not just the legacy scalar fallback).
func TestCORSConfigUnmarshalYAML_StructForm(t *testing.T) {
	configDir, _ := initTestPaths(t)
	resetGlobalConfig(t)

	require.NoError(t, os.MkdirAll(configDir, 0755))
	structFile := filepath.Join(configDir, "server.yml")
	structYAML := "web:\n  cors:\n    allowed_origins:\n      - https://a.example.com\n      - https://b.example.com\n"
	require.NoError(t, os.WriteFile(structFile, []byte(structYAML), 0644))

	cfg, err := Load(nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"https://a.example.com", "https://b.example.com"}, cfg.Web.CORS.AllowedOrigins)
}

// TestApplyDatabaseEnvOverrides covers init-only database seed variables.
func TestApplyDatabaseEnvOverrides(t *testing.T) {
	clearDatabaseEnv := func(t *testing.T) {
		t.Helper()
		for _, name := range []string{"DATABASE_URL", "DB_TYPE", "DATABASE_DRIVER", "DB_HOST", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DB_TOKEN"} {
			t.Setenv(name, "")
		}
	}

	t.Run("no env vars leaves config untouched", func(t *testing.T) {
		clearDatabaseEnv(t)
		cfg := &ServerConfig{Server: ServerSettings{Database: DatabaseConfig{Driver: "sqlite", URL: "orig"}}}
		assert.False(t, applyDatabaseEnvOverrides(cfg))
		assert.Equal(t, "sqlite", cfg.Server.Database.Driver)
		assert.Equal(t, "orig", cfg.Server.Database.URL)
	})

	t.Run("DB_TYPE overrides the deprecated driver alias", func(t *testing.T) {
		clearDatabaseEnv(t)
		t.Setenv("DB_TYPE", "PostgreSQL")
		t.Setenv("DATABASE_DRIVER", "postgres")
		cfg := &ServerConfig{Server: ServerSettings{Database: DatabaseConfig{Driver: "sqlite"}}}
		applyDatabaseEnvOverrides(cfg)
		assert.Equal(t, "postgres", cfg.Server.Database.Driver)
	})

	t.Run("separate settings populate fields and normalize aliases", func(t *testing.T) {
		clearDatabaseEnv(t)
		t.Setenv("DB_TYPE", "mariadb")
		t.Setenv("DB_HOST", "database.example.test")
		t.Setenv("DB_PORT", "3307")
		t.Setenv("DB_NAME", "apidata")
		t.Setenv("DB_USER", "apiuser")
		t.Setenv("DB_PASSWORD", "database-password")
		cfg := defaultConfig()
		require.True(t, applyDatabaseEnvOverrides(cfg))
		assert.Equal(t, "mysql", cfg.Server.Database.Driver)
		assert.Empty(t, cfg.Server.Database.URL)
		assert.Equal(t, "database.example.test", cfg.Server.Database.Host)
		assert.Equal(t, 3307, cfg.Server.Database.Port)
		assert.Equal(t, "apidata", cfg.Server.Database.Name)
		assert.Equal(t, "apiuser", cfg.Server.Database.Username)
		assert.Equal(t, "database-password", cfg.Server.Database.Password)
	})

	t.Run("SQLite host infers the driver from an absolute path", func(t *testing.T) {
		clearDatabaseEnv(t)
		t.Setenv("DB_HOST", "/var/lib/api/server.db")
		cfg := defaultConfig()
		require.True(t, applyDatabaseEnvOverrides(cfg))
		assert.Equal(t, "sqlite", cfg.Server.Database.Driver)
		assert.Equal(t, "/var/lib/api/server.db", cfg.Server.Database.URL)
		assert.Empty(t, cfg.Server.Database.Host)
	})

	t.Run("explicit driver keeps an absolute host as a host", func(t *testing.T) {
		clearDatabaseEnv(t)
		t.Setenv("DB_TYPE", "postgres")
		t.Setenv("DB_HOST", "/var/run/postgresql")
		cfg := defaultConfig()
		require.True(t, applyDatabaseEnvOverrides(cfg))
		assert.Equal(t, "postgres", cfg.Server.Database.Driver)
		assert.Equal(t, "/var/run/postgresql", cfg.Server.Database.Host)
		assert.Empty(t, cfg.Server.Database.URL)
	})

	t.Run("hostname requires an explicit database type", func(t *testing.T) {
		clearDatabaseEnv(t)
		t.Setenv("DB_HOST", "database.example.test")
		cfg := defaultConfig()
		require.True(t, applyDatabaseEnvOverrides(cfg))
		assert.Equal(t, "unsupported", cfg.Server.Database.Driver)
		assert.Equal(t, "database.example.test", cfg.Server.Database.Host)
		assert.Empty(t, cfg.Server.Database.URL)
	})

	t.Run("DATABASE_URL wins over all separate settings", func(t *testing.T) {
		clearDatabaseEnv(t)
		t.Setenv("DATABASE_URL", "postgres://host/db")
		t.Setenv("DB_TYPE", "mysql")
		t.Setenv("DB_HOST", "ignored.example.test")
		t.Setenv("DB_PASSWORD", "ignored-database-password")
		cfg := defaultConfig()
		applyDatabaseEnvOverrides(cfg)
		assert.Equal(t, "postgres://host/db", cfg.Server.Database.URL)
		assert.Equal(t, "postgres", cfg.Server.Database.Driver)
		assert.Empty(t, cfg.Server.Database.Host)
		assert.Empty(t, cfg.Server.Database.Password)
	})

	t.Run("DATABASE_DIR does not rewrite database configuration", func(t *testing.T) {
		clearDatabaseEnv(t)
		t.Setenv("DATABASE_DIR", "/custom/data")
		cfg := &ServerConfig{Server: ServerSettings{Database: DatabaseConfig{URL: "orig"}}}
		assert.False(t, applyDatabaseEnvOverrides(cfg))
		assert.Equal(t, "orig", cfg.Server.Database.URL)
	})
}

func TestDatabasePasswordIsSavedOnlyInSecrets(t *testing.T) {
	configDir, _ := initTestPaths(t)
	cfg := defaultConfig()
	cfg.Server.Database.Driver = "postgres"
	cfg.Server.Database.URL = ""
	cfg.Server.Database.Host = "database.example.test"
	cfg.Server.Database.Password = "database-password"
	require.NoError(t, Save(cfg))

	secrets, ok := readConfigFile(filepath.Join(configDir, "secrets.yml"), false, false)
	require.True(t, ok)
	assert.Equal(t, "database-password", getPathValue(canonicalConfigMap(secrets), "server.database.password"))
	serverBytes, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	require.NoError(t, err)
	assert.NotContains(t, string(serverBytes), "database-password")
	assert.Contains(t, string(serverBytes), "host: database.example.test")
}

func TestDatabaseTLSFilePathsAreSavedAndLoaded(t *testing.T) {
	configDir, _ := initTestPaths(t)
	resetGlobalConfig(t)

	cfg := defaultConfig()
	cfg.Server.Database.Driver = "postgres"
	cfg.Server.Database.SSLCA = "roots/private-ca.pem"
	cfg.Server.Database.SSLCert = "client/client.pem"
	cfg.Server.Database.SSLKey = "client/client-key.pem"
	require.NoError(t, Save(cfg))

	serverBytes, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	require.NoError(t, err)
	serverYAML := string(serverBytes)
	assert.Contains(t, serverYAML, "ssl_ca: roots/private-ca.pem")
	assert.Contains(t, serverYAML, "ssl_cert: client/client.pem")
	assert.Contains(t, serverYAML, "ssl_key: client/client-key.pem")

	secretPath := filepath.Join(configDir, "secrets.yml")
	secretBytes, err := os.ReadFile(secretPath)
	if err == nil {
		var secrets map[string]interface{}
		require.NoError(t, yaml.Unmarshal(secretBytes, &secrets))
		secretConfig := canonicalConfigMap(secrets)
		assert.Empty(t, getPathValue(secretConfig, "server.database.ssl_ca"))
		assert.Empty(t, getPathValue(secretConfig, "server.database.ssl_cert"))
		assert.Empty(t, getPathValue(secretConfig, "server.database.ssl_key"))
	} else {
		require.ErrorIs(t, err, os.ErrNotExist)
	}

	loaded, err := Load(nil)
	require.NoError(t, err)
	assert.Equal(t, "roots/private-ca.pem", loaded.Server.Database.SSLCA)
	assert.Equal(t, "client/client.pem", loaded.Server.Database.SSLCert)
	assert.Equal(t, "client/client-key.pem", loaded.Server.Database.SSLKey)
}

func TestDatabaseDriverAliasesAndURLSchemes(t *testing.T) {
	for alias, want := range map[string]string{
		"sqlite3":    "sqlite",
		"PostgreSQL": "postgres",
		"pgsql":      "postgres",
		"mariadb":    "mysql",
		"SQLSERVER":  "mssql",
		"turso":      "libsql",
	} {
		assert.Equal(t, want, normalizeDatabaseConfigDriver(alias), alias)
	}
	assert.Equal(t, "postgres", databaseDriverFromURL("postgresql://db.example.test/app"))
	assert.Equal(t, "sqlite", databaseDriverFromURL("file:///var/lib/api/server.db"))
	assert.Equal(t, "libsql", databaseDriverFromURL("https://db.example.test"))
	assert.Equal(t, "sqlite", databaseDriverFromURL("/var/lib/api/server.db"))
	assert.Equal(t, "sqlite", databaseDriverFromURL("relative/server.db"))
	assert.Equal(t, "postgres", databaseDriverFromURL("host=db.example.test dbname=api"))
	assert.Equal(t, "mssql", databaseDriverFromURL("Server=db.example.test;Database=api"))
}

// TestSaveCreatesConfigDir verifies Save() creates a missing config
// directory rather than failing.
func TestSaveCreatesConfigDir(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "nested", "config")
	dataDir := t.TempDir()
	paths.SetApplicationPathOverrides(configDir, dataDir, t.TempDir())

	cfg := defaultConfig()
	require.NoError(t, Save(cfg))
	assert.FileExists(t, filepath.Join(configDir, "server.yml"))
}

// TestGetSetReload covers the Get()/Set()/Reload() thread-safe accessor
// trio: Get() lazily loads when nothing has been set, Set() overrides in
// memory without touching disk, and Reload() re-reads from disk and
// overwrites whatever was in memory.
func TestGetSetReload(t *testing.T) {
	initTestPaths(t)
	resetGlobalConfig(t)

	// Get() with nothing set yet should lazily Load().
	got := Get()
	require.NotNil(t, got)

	// Set() should be visible to a subsequent Get() without touching disk.
	custom := defaultConfig()
	custom.Server.Branding.Title = "In-Memory Only"
	Set(custom)
	assert.Equal(t, "In-Memory Only", Get().Server.Branding.Title)

	// Reload() re-reads from disk, discarding the in-memory-only Set().
	require.NoError(t, Reload())
	assert.NotEqual(t, "In-Memory Only", Get().Server.Branding.Title)
}

// TestGetConfigPath verifies the path is always {configDir}/server.yml,
// never .yaml, per project convention.
func TestGetConfigPath(t *testing.T) {
	configDir, _ := initTestPaths(t)
	assert.Equal(t, filepath.Join(configDir, "server.yml"), GetConfigPath())
}

// TestConfigAccessorMethods covers the legacy Web-config accessor methods.
func TestConfigAccessorMethods(t *testing.T) {
	cfg := defaultConfig()
	assert.Equal(t, cfg.Web.UI, cfg.GetWebUI())
	assert.Equal(t, cfg.Web.Robots, cfg.GetWebRobots())
	assert.Equal(t, cfg.Web.Security, cfg.GetWebSecurity())
}

// TestConfigWatcherDetectsChanges drives the watcher's polling loop
// end-to-end: start watching, touch the config file with a newer mtime,
// and confirm the callback fires with a reloaded config. Uses a short
// custom poll by directly invoking checkForChanges rather than waiting on
// the real 5s ticker, keeping the test fast and deterministic.
func TestConfigWatcherDetectsChanges(t *testing.T) {
	configDir, _ := initTestPaths(t)
	resetGlobalConfig(t)

	cfg := defaultConfig()
	require.NoError(t, Save(cfg))

	var received *ServerConfig
	watcher := NewConfigWatcher(func(c *ServerConfig) {
		received = c
	})
	require.Equal(t, filepath.Join(configDir, "server.yml"), watcher.path)

	// Prime the tree snapshot the same way watch() does.
	watcher.lastSnapshot = configTreeSnapshot()

	// No change yet: checkForChanges must not invoke the callback.
	watcher.checkForChanges()
	assert.Nil(t, received)

	// Rewrite the file so the tree snapshot changes.
	modified := defaultConfig()
	modified.Server.Branding.Title = "Watcher Detected Me"
	require.NoError(t, Save(modified))

	watcher.checkForChanges()
	require.NotNil(t, received)
	assert.Equal(t, "Watcher Detected Me", received.Server.Branding.Title)
}

func TestConfigWatcherAuditsChangedKeysAndRejectsInvalidReload(t *testing.T) {
	_, _ = initTestPaths(t)
	resetGlobalConfig(t)
	initial := defaultConfig()
	initial.Server.Branding.Title = "Last Known Good"
	require.NoError(t, Save(initial))
	Set(initial)

	var changedKeys, rejectedKeys []string
	var rejection error
	watcher := NewConfigWatcherWithAuditCallbacks(func(cfg *ServerConfig) { Set(cfg) }, func(keys []string) {
		changedKeys = keys
	}, func(err error, keys []string) {
		rejection = err
		rejectedKeys = keys
	})
	watcher.lastSnapshot = configTreeSnapshot()

	updated := defaultConfig()
	updated.Server.Branding.Title = "Accepted Change"
	require.NoError(t, Save(updated))
	watcher.checkForChanges()
	require.Contains(t, changedKeys, "server.branding.title")

	// A malformed edit is rejected without replacing the in-memory config.
	require.NoError(t, os.WriteFile(GetConfigPath(), []byte("server: ["), 0600))
	watcher.checkForChanges()
	require.Error(t, rejection)
	require.NotEmpty(t, rejectedKeys)
	assert.Equal(t, "Accepted Change", Get().Server.Branding.Title)
}

func TestSaveUpdatesTheDropInThatSuppliesASetting(t *testing.T) {
	configDir, _ := initTestPaths(t)
	resetGlobalConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Join(configDir, "server.d"), 0700))
	base := "branding:\n  title: Base title\n"
	dropIn := "branding:\n  # Preserve this operator comment.\n  title: Drop-in title\ndb:\n  pool:\n    max_open: 5\n"
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "server.yml"), []byte(base), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "server.d", "branding.yml"), []byte(dropIn), 0600))

	cfg, err := Load(nil)
	require.NoError(t, err)
	cfg.Server.Branding.Title = "Updated title"
	cfg.Server.Database.Pool.MaxOpen = 7
	require.NoError(t, Save(cfg))

	updatedBase, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	require.NoError(t, err)
	assert.Contains(t, string(updatedBase), "title: Base title")
	updatedDropIn, err := os.ReadFile(filepath.Join(configDir, "server.d", "branding.yml"))
	require.NoError(t, err)
	assert.Contains(t, string(updatedDropIn), "Updated title")
	assert.Contains(t, string(updatedDropIn), "max_open: 7")
	assert.Contains(t, string(updatedDropIn), "# Preserve this operator comment.")
}

// TestConfigWatcherStartStop verifies Start/Stop don't panic and Stop
// actually terminates the watch goroutine (a second Stop on an already
// closed channel would panic, so we don't call it twice here - that
// behavior isn't guarded by the implementation, so we only assert the
// documented single Start/Stop cycle works).
func TestConfigWatcherStartStop(t *testing.T) {
	initTestPaths(t)
	resetGlobalConfig(t)

	cfg := defaultConfig()
	require.NoError(t, Save(cfg))

	watcher := NewConfigWatcher(func(*ServerConfig) {})
	watcher.Start()
	watcher.Stop()
}

func TestLoadReadsTermsFromBrandingDropIn(t *testing.T) {
	configDir, _ := initTestPaths(t)
	resetGlobalConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Join(configDir, "server.d"), 0700))
	require.NoError(t, Save(defaultConfig()))
	branding := `server:
  branding:
    content:
      terms:
        format: md
        body:
          default: "Using {app_name} is governed by Example terms."
          fr: "Les conditions Example s'appliquent."
`
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "server.d", "branding.yml"), []byte(branding), 0600))

	loaded, err := Load(nil)
	require.NoError(t, err)
	entry, ok := loaded.Server.Branding.Content["terms"]
	require.True(t, ok)
	assert.Equal(t, "md", entry.Format)
	body, ok := entry.Body.(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "Using {app_name} is governed by Example terms.", body["default"])

	serverYAML, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	require.NoError(t, err)
	assert.NotContains(t, string(serverYAML), "content:")
}

// TestOnChange verifies OnChange returns a starter function without
// starting the watcher immediately (the returned closure must be called to
// begin watching).
func TestOnChange(t *testing.T) {
	initTestPaths(t)
	resetGlobalConfig(t)

	cfg := defaultConfig()
	require.NoError(t, Save(cfg))

	called := false
	start := OnChange(func(*ServerConfig) { called = true })
	require.NotNil(t, start)
	assert.False(t, called, "OnChange must not start watching before the returned function is invoked")

	start()
}

// TestServerModeRoundTrip verifies every mode value AI.md PART 6 defines —
// including the third mode, debug — survives a save/load round trip
// unchanged. The config layer stores the operator's choice verbatim; the
// mode package owns parsing and the shortcut forms.
func TestServerModeRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		mode string
	}{
		{"production", "production"},
		{"development", "development"},
		{"debug", "debug"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			initTestPaths(t)
			resetGlobalConfig(t)

			cfg := defaultConfig()
			cfg.Server.Mode = tt.mode
			require.NoError(t, Save(cfg))

			loaded, err := Load(nil)
			require.NoError(t, err)
			assert.Equal(t, tt.mode, loaded.Server.Mode)
		})
	}
}

// TestCacheModeKeysDefaultToUnset verifies server.cache.templates and
// server.cache.static ship unset. Nil means "use the current mode's
// default"; any explicit value is honored in every mode, since caching is
// config-driven rather than mode-driven (AI.md PART 6).
func TestCacheModeKeysDefaultToUnset(t *testing.T) {
	initTestPaths(t)

	cfg := defaultConfig()
	require.NotNil(t, cfg)

	assert.Nil(t, cfg.Server.Cache.Templates)
	assert.Nil(t, cfg.Server.Cache.Static)
}

// TestCacheModeKeysRoundTrip verifies the tri-state caching keys survive a
// save/load cycle in all three states, so an operator who turns caching on
// in development (or off in production) keeps that choice across restarts.
func TestCacheModeKeysRoundTrip(t *testing.T) {
	enabled := true
	disabled := false

	tests := []struct {
		name      string
		templates *bool
		static    *bool
	}{
		{"unset uses mode default", nil, nil},
		{"explicitly enabled", &enabled, &enabled},
		{"explicitly disabled", &disabled, &disabled},
		{"mixed", &enabled, &disabled},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			initTestPaths(t)
			resetGlobalConfig(t)

			cfg := defaultConfig()
			cfg.Server.Cache.Templates = tt.templates
			cfg.Server.Cache.Static = tt.static
			require.NoError(t, Save(cfg))

			loaded, err := Load(nil)
			require.NoError(t, err)

			if tt.templates == nil {
				assert.Nil(t, loaded.Server.Cache.Templates)
			} else {
				require.NotNil(t, loaded.Server.Cache.Templates)
				assert.Equal(t, *tt.templates, *loaded.Server.Cache.Templates)
			}

			if tt.static == nil {
				assert.Nil(t, loaded.Server.Cache.Static)
			} else {
				require.NotNil(t, loaded.Server.Cache.Static)
				assert.Equal(t, *tt.static, *loaded.Server.Cache.Static)
			}
		})
	}
}
