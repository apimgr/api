package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestShowConfigurationMasksSecretsAndReportsSources(t *testing.T) {
	configDir, _ := initTestPaths(t)
	databaseURL := strings.Join([]string{"postgres", "://", "apiuser", ":", "database-secret", "@db.example.test:5432/app"}, "")
	serverConfig := "server:\n  port: 8080\n  database:\n    url: " + databaseURL + "\n  cache:\n    url: host=cache.example.test port=6379 password=cache-secret\n"
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "server.yml"), []byte(serverConfig), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "secrets.yml"), []byte("server:\n  token: adm_01234567890123456789012345678901\n"), 0600))

	output, err := ShowConfiguration()
	require.NoError(t, err)
	portLine, tokenLine, databaseURLLine, nativeURLLine := "", "", "", ""
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, "server.port:") {
			portLine = line
		}
		if strings.HasPrefix(line, "server.token:") {
			tokenLine = line
		}
		if strings.HasPrefix(line, "server.database.url:") {
			databaseURLLine = line
		}
		if strings.HasPrefix(line, "server.cache.url:") {
			nativeURLLine = line
		}
	}
	require.Contains(t, portLine, "8080")
	require.Contains(t, portLine, "[server.yml]")
	require.Contains(t, tokenLine, "********")
	require.Contains(t, tokenLine, "[secrets.yml]")
	require.Contains(t, databaseURLLine, "db.example.test")
	require.Contains(t, databaseURLLine, "********")
	require.Contains(t, databaseURLLine, "[secrets.yml]")
	require.Contains(t, nativeURLLine, "host=cache.example.test")
	require.Contains(t, nativeURLLine, "password=********")
	require.Contains(t, nativeURLLine, "[secrets.yml]")
	require.NotContains(t, output, "database-secret")
	require.NotContains(t, output, "cache-secret")
	require.NotContains(t, output, "adm_01234567890123456789012345678901")
	require.True(t, strings.HasPrefix(output, "Configuration (effective values; secret values masked)\n"))
}

func TestShowConfigurationIncludesRuntimeOverridesAndSources(t *testing.T) {
	configDir, _ := initTestPaths(t)
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  port: 8080\n  address: '[::]'\n"), 0600))
	options := RuntimeOptions{
		Port:    "8081",
		Address: "127.0.0.1",
		BaseURL: "/service",
		RawArgs: []string{"--port", "8081", "--address=127.0.0.1", "--baseurl", "/service", "--maintenance", "config", "show"},
	}
	output, err := ShowConfigurationWithOptions(options)
	require.NoError(t, err)
	for key, expected := range map[string][]string{
		"server.port:":    {"8081", "[command-line --port]"},
		"server.address:": {"127.0.0.1", "[command-line --address]"},
		"server.baseurl:": {"/service", "[command-line --baseurl]"},
	} {
		var valueLine string
		for _, line := range strings.Split(output, "\n") {
			if strings.HasPrefix(line, key) {
				valueLine = line
				break
			}
		}
		require.NotEmpty(t, valueLine, key)
		for _, part := range expected {
			require.Contains(t, valueLine, part)
		}
	}
}

func TestShowConfigurationListsDatabaseDirectoryEnvironmentSource(t *testing.T) {
	configDir, _ := initTestPaths(t)
	t.Setenv("DATABASE_DIR", "/custom/sqlite")
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  port: 8080\n"), 0600))

	output, err := ShowConfiguration()
	require.NoError(t, err)
	require.Contains(t, output, "environment.DATABASE_DIR: /custom/sqlite  [environment]")
}
