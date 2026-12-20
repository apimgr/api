package server

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/api/src/database"
	"github.com/apimgr/api/src/paths"
	"github.com/stretchr/testify/require"
)

func TestRFC9110Section932HEADFullMiddlewareDoesNotQueueOwnerUsage(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Server.RateLimit.Read.Requests = 10000
	cfg.Server.RateLimit.GlobalBurst = 10000
	require.NoError(t, database.InitDatabase(cfg.Server.Database, paths.DataDir()))
	t.Cleanup(func() { require.NoError(t, database.Close()) })
	require.NoError(t, database.EnsureAppSecrets(t.Context()))
	token, owner, err := database.IssueOwnerToken(t.Context(), database.GetServerDB(), ownerEncryptionKey(cfg))
	require.NoError(t, err)

	server := newTestServer(t, cfg)
	httpServer := httptest.NewServer(server.Handler)
	t.Cleanup(httpServer.Close)
	requests := []struct {
		name string
		path string
		auth func(*http.Request)
	}{
		{
			name: "bearer API middleware",
			path: APIBasePath(cfg) + "/server/preferences/tokens",
			auth: func(request *http.Request) { request.Header.Set("Authorization", "Bearer "+token) },
		},
		{
			name: "owner cookie page handler",
			path: "/server/preferences/tokens",
			auth: func(request *http.Request) {
				request.AddCookie(&http.Cookie{Name: paths.OwnerTokenCookieName, Value: token})
			},
		},
	}
	for _, test := range requests {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequest(http.MethodHead, httpServer.URL+test.path, nil)
			require.NoError(t, err)
			request.Header.Set("Accept-Encoding", "identity")
			test.auth(request)
			response, err := httpServer.Client().Do(request)
			require.NoError(t, err)
			body, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.Empty(t, body)
			require.NoError(t, response.Body.Close())
			require.Equal(t, http.StatusOK, response.StatusCode)
			require.Empty(t, response.Header.Values("Set-Cookie"))
		})
	}

	var before sql.NullInt64
	databaseConn := database.GetServerDB()
	require.NoError(t, databaseConn.QueryRowContext(t.Context(), "SELECT last_used_at FROM api_tokens WHERE COALESCE(public_id, id) = ?", owner.TokenID).Scan(&before))
	require.NoError(t, database.Close())
	require.NoError(t, database.InitDatabase(cfg.Server.Database, paths.DataDir()))
	databaseConn = database.GetServerDB()
	var after sql.NullInt64
	require.NoError(t, databaseConn.QueryRowContext(t.Context(), "SELECT last_used_at FROM api_tokens WHERE COALESCE(public_id, id) = ?", owner.TokenID).Scan(&after))
	require.Equal(t, before, after, "HEAD through the server middleware and page handler must not record token usage")
}
