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
