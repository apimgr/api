package tor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestValidateVanityPrefixUsesSixCharacterLimit(t *testing.T) {
	require.NoError(t, ValidateVanityPrefix("abc237"))
	require.Error(t, ValidateVanityPrefix("abc237a"))
	require.Error(t, ValidateVanityPrefix("abc190"))
	require.Error(t, ValidateVanityPrefix("ABC"))
}

func TestPersistVanityCandidateUsesTorFileLayoutAndPrivateModes(t *testing.T) {
	dataDir := t.TempDir()
	manager := NewManager(DefaultConfig(), t.TempDir(), dataDir)
	address := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.onion"
	result := &VanityResult{
		Address: address,
		Blob:    append([]byte("== ed25519v1-secret: type0 =="), make([]byte, 64)...),
		Public:  append([]byte("== ed25519v1-public: type0 =="), make([]byte, 32)...),
	}
	require.NoError(t, manager.persistVanityCandidate(result))

	candidateDir := filepath.Join(dataDir, "tor", "vanity", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	info, err := os.Stat(candidateDir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0700), info.Mode().Perm())
	for name, want := range map[string][]byte{
		"hs_ed25519_secret_key": result.Blob,
		"hs_ed25519_public_key": result.Public,
		"hostname":              []byte(address + "\n"),
	} {
		path := filepath.Join(candidateDir, name)
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, want, got)
		fileInfo, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0600), fileInfo.Mode().Perm())
	}
	status := manager.VanityStatus()
	require.Equal(t, "found", status.State)
	require.Equal(t, []string{address}, status.Candidates)
}

func TestVanitySearchCanBeStoppedAndReportsIdle(t *testing.T) {
	manager := NewManager(DefaultConfig(), t.TempDir(), t.TempDir())
	require.NoError(t, manager.StartVanitySearch("abcdef", 1))
	require.Equal(t, "running", manager.VanityStatus().State)
	require.True(t, manager.StopVanity())

	deadline := time.Now().Add(2 * time.Second)
	for manager.VanityStatus().State != "idle" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	require.Equal(t, "idle", manager.VanityStatus().State)
	require.False(t, manager.StopVanity())
}

func TestApplyVanityRejectsNoAndAmbiguousCandidatesWithoutRestart(t *testing.T) {
	dataDir := t.TempDir()
	manager := NewManager(DefaultConfig(), t.TempDir(), dataDir)
	_, err := manager.ApplyVanity(context.Background(), "")
	var candidateErr *VanityCandidateError
	require.ErrorAs(t, err, &candidateErr)
	require.False(t, candidateErr.Ambiguous)

	for _, address := range []string{
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.onion",
		"aaaaaaabbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.onion",
	} {
		root := filepath.Join(dataDir, "tor", "vanity", address[:56])
		require.NoError(t, os.MkdirAll(root, 0700))
		require.NoError(t, os.WriteFile(filepath.Join(root, "hostname"), []byte(address+"\n"), 0600))
	}
	_, err = manager.ApplyVanity(context.Background(), "aaaaaaa")
	require.ErrorAs(t, err, &candidateErr)
	require.True(t, candidateErr.Ambiguous)
	require.Len(t, candidateErr.Candidates, 2)
}
