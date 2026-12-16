package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnforceDropInPermissions(t *testing.T) {
	dropDir := filepath.Join(t.TempDir(), "server.d")
	require.NoError(t, os.Mkdir(dropDir, 0755))
	dropIn := filepath.Join(dropDir, "security.yml")
	require.NoError(t, os.WriteFile(dropIn, []byte("security: {}\n"), 0644))

	require.NoError(t, enforceDropInPermissions(dropDir))

	directoryInfo, err := os.Stat(dropDir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0700), directoryInfo.Mode().Perm())
	fileInfo, err := os.Stat(dropIn)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0600), fileInfo.Mode().Perm())
}

func TestEnforcePrivateConfigModeAllowsUnchangeablePrivateFile(t *testing.T) {
	chmodErr := os.ErrPermission
	called := false
	err := enforcePrivateConfigMode("/config/server.yml", "/config/server.yml", 0400, func(string, os.FileMode) error {
		called = true
		return chmodErr
	})
	assert.True(t, called)
	assert.NoError(t, err)
}

func TestEnforcePrivateConfigModeRejectsUnchangeableExposedFile(t *testing.T) {
	chmodErr := os.ErrPermission
	err := enforcePrivateConfigMode("/config/server.yml", "/config/server.yml", 0644, func(string, os.FileMode) error {
		return chmodErr
	})
	assert.ErrorIs(t, err, chmodErr)
}
