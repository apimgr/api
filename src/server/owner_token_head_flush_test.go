package server

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/api/src/database"
	"github.com/apimgr/api/src/paths"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

func TestRFC9110Section932HEADOwnerTokenListDoesNotQueueUsage(t *testing.T) {
	cfg := newTestConfig(t)
	require.NoError(t, database.InitDatabase(cfg.Server.Database, paths.DataDir()))
	t.Cleanup(func() { require.NoError(t, database.Close()) })
	require.NoError(t, database.EnsureAppSecrets(t.Context()))
	token, owner, err := database.IssueOwnerToken(t.Context(), database.GetServerDB(), ownerEncryptionKey(cfg))
	require.NoError(t, err)

	path := APIBasePath(cfg) + "/server/preferences/tokens"
	router := chi.NewRouter()
	router.Get(path, apiOwnerTokensHandler(cfg))
	httpServer := httptest.NewServer(headAwareRouter{Mux: router})
	t.Cleanup(httpServer.Close)

	headRequest, err := http.NewRequest(http.MethodHead, httpServer.URL+path, nil)
	require.NoError(t, err)
	headRequest.Header.Set("Authorization", "Bearer "+token)
	headRequest.Header.Set("Accept-Encoding", "identity")
	headResponse, err := httpServer.Client().Do(headRequest)
	require.NoError(t, err)
	headBody, err := io.ReadAll(headResponse.Body)
	require.NoError(t, err)
	require.Empty(t, headBody)
	require.NoError(t, headResponse.Body.Close())
	require.Equal(t, http.StatusOK, headResponse.StatusCode)

	var before sql.NullInt64
	databaseConn := database.GetServerDB()
	require.NoError(t, databaseConn.QueryRowContext(t.Context(), "SELECT last_used_at FROM api_tokens WHERE COALESCE(public_id, id) = ?", owner.TokenID).Scan(&before))
	require.NoError(t, database.Close())
	require.NoError(t, database.InitDatabase(cfg.Server.Database, paths.DataDir()))
	databaseConn = database.GetServerDB()
	var after sql.NullInt64
	require.NoError(t, databaseConn.QueryRowContext(t.Context(), "SELECT last_used_at FROM api_tokens WHERE COALESCE(public_id, id) = ?", owner.TokenID).Scan(&after))
	require.Equal(t, before, after, "flushing usage after HEAD must not record token activity")

	getRequest, err := http.NewRequest(http.MethodGet, httpServer.URL+path, nil)
	require.NoError(t, err)
	getRequest.Header.Set("Authorization", "Bearer "+token)
	getRequest.Header.Set("Accept-Encoding", "identity")
	getResponse, err := httpServer.Client().Do(getRequest)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, getResponse.Body)
	require.NoError(t, err)
	require.NoError(t, getResponse.Body.Close())
	require.Equal(t, getResponse.StatusCode, headResponse.StatusCode)
	for _, header := range []string{"Content-Type", "Content-Length", "Cache-Control"} {
		require.Equal(t, getResponse.Header.Values(header), headResponse.Header.Values(header), "HEAD must preserve GET metadata for %s", header)
	}
}
