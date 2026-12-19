package server

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/database"
	"github.com/apimgr/api/src/paths"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

func TestCLIBinaryDownloadServesOnlyChecksumVerifiedArtifact(t *testing.T) {
	dir := t.TempDir()
	artifact := []byte("cli release")
	filename := "api-cli-linux-amd64"
	require.NoError(t, os.WriteFile(filepath.Join(dir, filename), artifact, 0600))
	sum := sha256.Sum256(artifact)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "version.txt"), []byte("1.2.3\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sha256.txt"), []byte(hex.EncodeToString(sum[:])+"  "+filename+"\n"), 0600))
	cfg := &config.ServerConfig{}
	cfg.CLI.BinaryDownload.Dir = dir
	router := chi.NewRouter()
	router.Get("/api/v9/cli/binaries/{artifact}", cliBinaryDownloadHandler(cfg))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v9/cli/binaries/"+filename, nil))
	require.Equal(t, 200, rec.Code)
	require.Equal(t, "application/octet-stream", rec.Header().Get("Content-Type"))
	require.Equal(t, string(artifact), rec.Body.String())
}

func TestCLIBinaryDownloadRequiresBearerWhenConfigured(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.CLI.BinaryDownload.RequireAuth = true
	router := chi.NewRouter()
	router.Get("/api/v9/cli/binaries/{artifact}", cliBinaryDownloadHandler(cfg))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v9/cli/binaries/api-cli-linux-amd64", nil))
	require.Equal(t, 401, rec.Code)
	require.Contains(t, rec.Body.String(), "TOKEN_REVOKED")
}

func TestRFC9110Section141And1537CLIBinaryRangeRequests(t *testing.T) {
	dir, filename := writeCLIDownloadFixture(t)
	httpServer := newCLIDownloadHTTPServer(t, dir, false)
	url := httpServer.URL + "/api/v9/cli/binaries/" + filename
	client := httpServer.Client()

	getResponse, err := client.Get(url)
	require.NoError(t, err)
	getBody, err := io.ReadAll(getResponse.Body)
	require.NoError(t, err)
	require.NoError(t, getResponse.Body.Close())
	require.Equal(t, http.StatusOK, getResponse.StatusCode)
	require.Equal(t, "cli release", string(getBody))

	headRequest, err := http.NewRequest(http.MethodHead, url, nil)
	require.NoError(t, err)
	headResponse, err := client.Do(headRequest)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, headResponse.Body)
	require.NoError(t, err)
	require.NoError(t, headResponse.Body.Close())
	require.Equal(t, getResponse.StatusCode, headResponse.StatusCode)
	require.Equal(t, getResponse.Header.Get("Content-Length"), headResponse.Header.Get("Content-Length"))
	require.Equal(t, getResponse.Header.Get("Content-Disposition"), headResponse.Header.Get("Content-Disposition"))
	require.Empty(t, headResponse.Header.Get("Set-Cookie"))

	var updateEvents int
	databaseConn := database.GetServerDB()
	require.NoError(t, databaseConn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM audit_log WHERE event = ?", "cli.update_started").Scan(&updateEvents))
	require.Equal(t, 1, updateEvents, "HEAD must not record a binary download event")

	rangedRequest, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	rangedRequest.Header.Set("Range", "bytes=1-3")
	rangedResponse, err := client.Do(rangedRequest)
	require.NoError(t, err)
	rangedBody, err := io.ReadAll(rangedResponse.Body)
	require.NoError(t, err)
	require.NoError(t, rangedResponse.Body.Close())
	require.Equal(t, http.StatusPartialContent, rangedResponse.StatusCode)
	require.Equal(t, "bytes 1-3/11", rangedResponse.Header.Get("Content-Range"))
	require.Equal(t, "li ", string(rangedBody))

	headRangeRequest, err := http.NewRequest(http.MethodHead, url, nil)
	require.NoError(t, err)
	headRangeRequest.Header.Set("Range", "bytes=1-3")
	headRangeResponse, err := client.Do(headRangeRequest)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, headRangeResponse.Body)
	require.NoError(t, err)
	require.NoError(t, headRangeResponse.Body.Close())
	require.Equal(t, rangedResponse.StatusCode, headRangeResponse.StatusCode)
	require.Equal(t, rangedResponse.Header.Get("Content-Range"), headRangeResponse.Header.Get("Content-Range"))
	require.Equal(t, rangedResponse.Header.Get("Content-Length"), headRangeResponse.Header.Get("Content-Length"))

	var updateEventsAfterRange int
	require.NoError(t, databaseConn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM audit_log WHERE event = ?", "cli.update_started").Scan(&updateEventsAfterRange))
	require.Equal(t, 2, updateEventsAfterRange, "only GET requests may record binary download events")
}

func TestRFC9110Section932HEADInvalidCLITokenDoesNotAudit(t *testing.T) {
	dir, filename := writeCLIDownloadFixture(t)
	httpServer := newCLIDownloadHTTPServer(t, dir, true)
	client := httpServer.Client()
	url := httpServer.URL + "/api/v9/cli/binaries/" + filename

	getRequest, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	getRequest.Header.Set("Authorization", "Bearer invalid-token")
	getRequest.Header.Set("User-Agent", paths.ProjectName+"-cli/1.0")
	getResponse, err := client.Do(getRequest)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, getResponse.Body)
	require.NoError(t, err)
	require.NoError(t, getResponse.Body.Close())
	require.Equal(t, http.StatusUnauthorized, getResponse.StatusCode)
	require.Equal(t, `Bearer realm="`+paths.ProjectName+`", error="invalid_token"`, getResponse.Header.Get("WWW-Authenticate"))

	databaseConn := database.GetServerDB()
	var eventsBefore int
	require.NoError(t, databaseConn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM audit_log WHERE event = ?", "cli.token_revoked_detected").Scan(&eventsBefore))
	require.Equal(t, 1, eventsBefore)

	headRequest, err := http.NewRequest(http.MethodHead, url, nil)
	require.NoError(t, err)
	headRequest.Header = getRequest.Header.Clone()
	headResponse, err := client.Do(headRequest)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, headResponse.Body)
	require.NoError(t, err)
	require.NoError(t, headResponse.Body.Close())
	require.Equal(t, getResponse.StatusCode, headResponse.StatusCode)

	var eventsAfter int
	require.NoError(t, databaseConn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM audit_log WHERE event = ?", "cli.token_revoked_detected").Scan(&eventsAfter))
	require.Equal(t, eventsBefore, eventsAfter, "HEAD must not create a revoked-token audit event")
}

func TestRFC9110Section932HEADCLIDownloadDoesNotRecordOwnerUsage(t *testing.T) {
	dir, filename := writeCLIDownloadFixture(t)
	cfg := newTestConfig(t)
	httpServer := newCLIDownloadHTTPServerWithConfig(t, cfg, dir, true)
	client := httpServer.Client()
	url := httpServer.URL + "/api/v9/cli/binaries/" + filename
	token, credential, err := database.IssueOwnerToken(t.Context(), database.GetServerDB(), make([]byte, 32))
	require.NoError(t, err)

	headRequest, err := http.NewRequest(http.MethodHead, url, nil)
	require.NoError(t, err)
	headRequest.Header.Set("Authorization", "Bearer "+token)
	headResponse, err := client.Do(headRequest)
	require.NoError(t, err)
	bodyLength, err := io.Copy(io.Discard, headResponse.Body)
	require.NoError(t, err)
	require.NoError(t, headResponse.Body.Close())
	require.Zero(t, bodyLength)
	require.Equal(t, http.StatusOK, headResponse.StatusCode)

	require.NoError(t, database.Close())
	require.NoError(t, database.InitDatabase(cfg.Server.Database, paths.DataDir()))
	tokensAfterHead, err := database.ListOwnerTokens(t.Context(), database.GetServerDB(), credential.OwnerID)
	require.NoError(t, err)
	require.Len(t, tokensAfterHead, 1)
	require.Nil(t, tokensAfterHead[0].LastUsed, "HEAD must not update authenticated CLI owner-token usage")

	getRequest, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	getRequest.Header.Set("Authorization", "Bearer "+token)
	getResponse, err := client.Do(getRequest)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, getResponse.Body)
	require.NoError(t, err)
	require.NoError(t, getResponse.Body.Close())
	require.Equal(t, headResponse.StatusCode, getResponse.StatusCode)
	for _, header := range []string{"Content-Type", "Content-Length", "Content-Disposition"} {
		require.Equal(t, getResponse.Header.Get(header), headResponse.Header.Get(header), header)
	}
}

func writeCLIDownloadFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	filename := paths.ProjectName + "-cli-linux-amd64"
	artifact := []byte("cli release")
	sum := sha256.Sum256(artifact)
	require.NoError(t, os.WriteFile(filepath.Join(dir, filename), artifact, 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "version.txt"), []byte("1.2.3\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sha256.txt"), []byte(hex.EncodeToString(sum[:])+"  "+filename+"\n"), 0600))
	return dir, filename
}

func newCLIDownloadHTTPServer(t *testing.T, dir string, requireAuth bool) *httptest.Server {
	t.Helper()
	cfg := newTestConfig(t)
	return newCLIDownloadHTTPServerWithConfig(t, cfg, dir, requireAuth)
}

func newCLIDownloadHTTPServerWithConfig(t *testing.T, cfg *config.ServerConfig, dir string, requireAuth bool) *httptest.Server {
	t.Helper()
	cfg.CLI.BinaryDownload.Dir = dir
	cfg.CLI.BinaryDownload.RequireAuth = requireAuth
	require.NoError(t, database.InitDatabase(cfg.Server.Database, paths.DataDir()))
	t.Cleanup(func() { require.NoError(t, database.Close()) })
	require.NoError(t, database.EnsureAppSecrets(t.Context()))
	router := chi.NewRouter()
	router.Get("/api/v9/cli/binaries/{artifact}", cliBinaryDownloadHandler(cfg))
	httpServer := httptest.NewServer(headAwareRouter{Mux: router})
	t.Cleanup(httpServer.Close)
	return httpServer
}
