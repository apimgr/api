package update

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/api/src/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidBranch(t *testing.T) {
	assert.True(t, ValidBranch(BranchStable))
	assert.True(t, ValidBranch(BranchBeta))
	assert.True(t, ValidBranch(BranchDaily))
	assert.False(t, ValidBranch("nightly"))
	assert.False(t, ValidBranch(""))
}

func TestSetBranch(t *testing.T) {
	cfg := &config.UpdateConfig{Branch: BranchStable}

	require.NoError(t, SetBranch(cfg, BranchBeta))
	assert.Equal(t, BranchBeta, cfg.Branch)

	err := SetBranch(cfg, "invalid")
	assert.Error(t, err)
	// An invalid branch must never overwrite the existing value.
	assert.Equal(t, BranchBeta, cfg.Branch)
}

func TestNormalizeBranchAliases(t *testing.T) {
	for _, alias := range []string{"devel", "daily", "rolling", "dev", "development"} {
		got, ok := NormalizeBranch(alias)
		assert.True(t, ok, alias)
		assert.Equal(t, BranchDevel, got, alias)
	}
}

func TestIsNewerRelease(t *testing.T) {
	assert.True(t, isNewerRelease("1.2.4", "1.2.3"))
	assert.True(t, isNewerRelease("20261123000000-beta", "1.2.3"))
	assert.True(t, isNewerRelease("devel", "1.2.3"))
	assert.False(t, isNewerRelease("1.2.3", "1.2.3"))
	assert.False(t, isNewerRelease("1.2.2", "1.2.3"))
	assert.True(t, isNewerRelease("1.2.3", "1.2.3-beta"))
}

func TestMatchesBranch(t *testing.T) {
	stable := Release{TagName: "1.2.3", Prerelease: false}
	beta := Release{TagName: "20260101000000-beta", Prerelease: true}
	devel := Release{TagName: "devel", Prerelease: true}

	// Stable releases match every channel.
	assert.True(t, matchesBranch(stable, BranchStable))
	assert.True(t, matchesBranch(stable, BranchBeta))
	assert.True(t, matchesBranch(stable, BranchDaily))
	assert.False(t, matchesBranch(Release{TagName: "latest", Prerelease: false}, BranchStable))

	// Beta releases match beta and devel, never stable.
	assert.False(t, matchesBranch(beta, BranchStable))
	assert.True(t, matchesBranch(beta, BranchBeta))
	assert.True(t, matchesBranch(beta, BranchDaily))

	// The rolling devel release matches only the devel channel.
	assert.False(t, matchesBranch(devel, BranchStable))
	assert.False(t, matchesBranch(devel, BranchBeta))
	assert.True(t, matchesBranch(devel, BranchDaily))
}

func TestValidVersionForBranch(t *testing.T) {
	for _, test := range []struct {
		name   string
		tag    string
		branch string
		want   bool
	}{
		{name: "stable lowercase v", tag: "v1.2.3", branch: BranchStable, want: true},
		{name: "stable uppercase V", tag: "V1.2.3", branch: BranchStable, want: true},
		{name: "stable is cumulative for beta", tag: "1.2.3", branch: BranchBeta, want: true},
		{name: "timestamp beta", tag: "20251205143022-beta", branch: BranchBeta, want: true},
		{name: "semver beta is cumulative for devel", tag: "0.0.9-beta", branch: BranchDevel, want: true},
		{name: "beta rejected by stable", tag: "0.0.9-beta", branch: BranchStable, want: false},
		{name: "devel rolling tag", tag: "devel", branch: BranchDevel, want: true},
		{name: "devel rejected by beta", tag: "devel", branch: BranchBeta, want: false},
		{name: "malformed beta", tag: "anything-beta", branch: BranchBeta, want: false},
		{name: "invalid channel defaults to stable", tag: "1.2.3-beta", branch: "invalid", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, validVersionForBranch(test.tag, test.branch))
		})
	}
}

func TestApplyStagedRejectsVersionOutsideConfiguredBranch(t *testing.T) {
	dataDir := t.TempDir()
	updateDir := filepath.Join(dataDir, "update")
	require.NoError(t, os.Mkdir(updateDir, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(updateDir, stagedVersionSelector), []byte("20251205143022-beta\n"), 0600))

	didStage, err := ApplyStaged(dataDir, "1.2.3", BranchStable, os.Getuid())
	require.True(t, didStage)
	require.ErrorContains(t, err, "invalid for update branch")
	_, statErr := os.Stat(updateDir)
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestCheckEligibleIgnoresDeferDaysOnDevel(t *testing.T) {
	published := time.Now().UTC()
	withStubGitHubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]Release{{TagName: "devel", Prerelease: true, PublishedAt: published}})
	})
	release, err := CheckEligible(context.Background(), "1.2.3", BranchDevel, published.Add(-time.Hour).Unix(), 365)
	require.NoError(t, err)
	require.NotNil(t, release)
	assert.Equal(t, "devel", release.TagName)
}

func TestBinaryAssetName(t *testing.T) {
	name := binaryAssetName()
	assert.Contains(t, name, "api-")
}

func TestVerifyChecksum(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "binary")
	require.NoError(t, os.WriteFile(path, []byte("hello world"), 0644))

	// Known SHA256 digest of the literal bytes "hello world".
	const expected = "b94d27b9934d3e08a52e52d7da7dabfac484efe37a5380ee9088f7ace2efcde9"

	require.NoError(t, verifyChecksum(path, expected))
	assert.Error(t, verifyChecksum(path, "deadbeef"))
}

func TestReadStagedVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, stagedVersionSelector)
	require.NoError(t, os.WriteFile(path, []byte("v1.2.3\n"), 0600))
	version, err := readStagedVersion(path, os.Getuid())
	require.NoError(t, err)
	assert.Equal(t, "v1.2.3", version)

	for _, value := range []string{"", "v1.2.3\n\n", strings.Repeat("a", 65)} {
		require.NoError(t, os.WriteFile(path, []byte(value), 0600))
		_, err := readStagedVersion(path, os.Getuid())
		assert.Error(t, err)
	}
}

func TestFetchExpectedChecksum(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad  api-linux-amd64\ncb8379ac2098aa165029e3938a51da0bcecfc008fd6795f401178647f96c5b34  api-darwin-arm64\n"))
	}))
	defer srv.Close()

	release := &Release{
		Assets: []Asset{
			{Name: "sha256.txt", BrowserDownloadURL: srv.URL},
		},
	}

	hash, err := fetchExpectedChecksum(context.Background(), release, "api-linux-amd64")
	require.NoError(t, err)
	assert.Equal(t, "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", hash)

	_, err = fetchExpectedChecksum(context.Background(), release, "api-windows-amd64.exe")
	assert.Error(t, err)
}

func TestFetchExpectedChecksumMissingAsset(t *testing.T) {
	release := &Release{Assets: []Asset{}}
	_, err := fetchExpectedChecksum(context.Background(), release, "api-linux-amd64")
	assert.Error(t, err)
}

// withStubGitHubAPI points apiBaseURL at an httptest server for the
// duration of the test and restores it afterward.
func withStubGitHubAPI(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	original := apiBaseURL
	apiBaseURL = srv.URL
	t.Cleanup(func() { apiBaseURL = original })
}

func TestCheckForUpdateStableAlreadyCurrent(t *testing.T) {
	withStubGitHubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		require.Contains(t, r.URL.Path, "/releases/latest")
		if err := json.NewEncoder(w).Encode(Release{TagName: "1.2.3", Prerelease: false, PublishedAt: time.Now()}); err != nil {
			t.Errorf("encode release: %v", err)
		}
	})

	release, err := CheckForUpdate(context.Background(), "1.2.3", BranchStable, 0)
	require.NoError(t, err)
	assert.Nil(t, release)
}

func TestCheckForUpdateStableNewer(t *testing.T) {
	withStubGitHubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode(Release{TagName: "1.3.0", Prerelease: false, PublishedAt: time.Now()}); err != nil {
			t.Errorf("encode release: %v", err)
		}
	})

	release, err := CheckForUpdate(context.Background(), "1.2.3", BranchStable, 0)
	require.NoError(t, err)
	require.NotNil(t, release)
	assert.Equal(t, "1.3.0", release.TagName)
}

func TestCheckForUpdateStableNotFound(t *testing.T) {
	withStubGitHubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})

	release, err := CheckForUpdate(context.Background(), "1.2.3", BranchStable, 0)
	require.NoError(t, err)
	assert.Nil(t, release)
}

func TestCheckForUpdateBetaSkipsOlderMatchesFirstNewer(t *testing.T) {
	now := time.Now()
	withStubGitHubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode([]Release{
			{TagName: "20260201000000-beta", Prerelease: true, PublishedAt: now},
			{TagName: "1.2.3", Prerelease: false, PublishedAt: now.Add(-time.Hour)},
		}); err != nil {
			t.Errorf("encode release response: %v", err)
		}
	})

	release, err := CheckForUpdate(context.Background(), "1.2.3", BranchBeta, 0)
	require.NoError(t, err)
	require.NotNil(t, release)
	assert.Equal(t, "20260201000000-beta", release.TagName)
}

func TestCheckForUpdateDevelNewerNightly(t *testing.T) {
	buildEpoch := time.Now().Add(-48 * time.Hour).Unix()
	publishedAt := time.Now().Add(-time.Hour)
	withStubGitHubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode([]Release{
			{TagName: "devel", Prerelease: true, PublishedAt: publishedAt},
		}); err != nil {
			t.Errorf("encode release response: %v", err)
		}
	})

	release, err := CheckForUpdate(context.Background(), "1.2.3", BranchDaily, buildEpoch)
	require.NoError(t, err)
	require.NotNil(t, release)
	assert.Equal(t, "devel", release.TagName)
}

func TestCheckForUpdateDevelStaleNightly(t *testing.T) {
	buildEpoch := time.Now().Unix()
	publishedAt := time.Now().Add(-48 * time.Hour)
	withStubGitHubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode([]Release{
			{TagName: "devel", Prerelease: true, PublishedAt: publishedAt},
		}); err != nil {
			t.Errorf("encode release response: %v", err)
		}
	})

	release, err := CheckForUpdate(context.Background(), "1.2.3", BranchDaily, buildEpoch)
	require.NoError(t, err)
	assert.Nil(t, release)
}

func TestCheckEligibleRespectsDeferDays(t *testing.T) {
	now := time.Now()
	withStubGitHubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]Release{
			{TagName: "1.2.5", Prerelease: false, PublishedAt: now.Add(-5 * 24 * time.Hour)},
			{TagName: "1.2.4", Prerelease: false, PublishedAt: now.Add(-40 * 24 * time.Hour)},
		})
	})

	// Under a 30 day defer window, only the older (1.2.4, published 40 days
	// ago) release is eligible; the newer 1.2.5 (5 days old) is skipped.
	release, err := CheckEligible(context.Background(), "1.2.3", BranchStable, 0, 30)
	require.NoError(t, err)
	require.NotNil(t, release)
	assert.Equal(t, "1.2.4", release.TagName)
}

func TestCheckEligibleZeroDeferAdoptsNewest(t *testing.T) {
	now := time.Now()
	withStubGitHubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]Release{
			{TagName: "1.2.5", Prerelease: false, PublishedAt: now},
		})
	})

	release, err := CheckEligible(context.Background(), "1.2.3", BranchStable, 0, 0)
	require.NoError(t, err)
	require.NotNil(t, release)
	assert.Equal(t, "1.2.5", release.TagName)
}

func TestCheckEligibleNoneEligible(t *testing.T) {
	now := time.Now()
	withStubGitHubAPI(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]Release{
			{TagName: "1.2.5", Prerelease: false, PublishedAt: now},
		})
	})

	release, err := CheckEligible(context.Background(), "1.2.3", BranchStable, 0, 30)
	require.NoError(t, err)
	assert.Nil(t, release)
}

func TestInstallNoMatchingAsset(t *testing.T) {
	release := &Release{
		TagName: "1.3.0",
		Assets:  []Asset{{Name: "some-other-binary", BrowserDownloadURL: "https://example.invalid/x"}},
	}

	err := Install(context.Background(), release)
	assert.Error(t, err)
}
