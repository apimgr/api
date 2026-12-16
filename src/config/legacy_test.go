package config

import (
	"os"
	"path/filepath"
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
