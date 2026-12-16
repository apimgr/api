package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHasSourceFiles(t *testing.T) {
	configDir, _ := initTestPaths(t)
	assert.False(t, HasSourceFiles())

	require.NoError(t, os.MkdirAll(filepath.Join(configDir, "yaml.d"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "yaml.d", "branding.yml"), []byte("web: {}\n"), 0600))
	assert.True(t, HasSourceFiles())
	assert.FileExists(t, filepath.Join(configDir, "server.d", "branding.yml"))
	assert.NoDirExists(t, filepath.Join(configDir, "yaml.d"))
}

func TestMigrateServerYAML(t *testing.T) {
	configDir := t.TempDir()
	legacyPath := filepath.Join(configDir, "server.yaml")
	currentPath := filepath.Join(configDir, "server.yml")
	require.NoError(t, os.WriteFile(legacyPath, []byte("server:\n  port: 8080\n"), 0600))

	migrateServerYAML(configDir)

	assert.FileExists(t, currentPath)
	assert.NoFileExists(t, legacyPath)
}
