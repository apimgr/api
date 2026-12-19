package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/api/src/database"
	"github.com/apimgr/api/src/paths"
	"github.com/stretchr/testify/require"
)

func TestRFC9113Section32TLSALPNSelectsHTTP2(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Server.RateLimit.Read.Requests = 10000
	cfg.Server.RateLimit.GlobalBurst = 10000
	require.NoError(t, database.InitDatabase(cfg.Server.Database, paths.DataDir()))
	t.Cleanup(func() { require.NoError(t, database.Close()) })
	require.NoError(t, database.EnsureAppSecrets(t.Context()))
	require.NoError(t, database.EnsureCaptchaSchema(t.Context()))
	require.NoError(t, database.EnsureRateLimitSchema(t.Context()))

	appServer := newTestServer(t, cfg)
	httpServer := httptest.NewUnstartedServer(appServer.Handler)
	httpServer.EnableHTTP2 = true
	httpServer.StartTLS()
	t.Cleanup(httpServer.Close)

	response, err := httpServer.Client().Get(httpServer.URL + "/api/v1/server/healthz")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, response.Body.Close()) })
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, 2, response.ProtoMajor)
	require.Equal(t, "HTTP/2.0", response.Proto)
	require.NotNil(t, response.TLS)
	require.Equal(t, "h2", response.TLS.NegotiatedProtocol)
	_, err = io.Copy(io.Discard, response.Body)
	require.NoError(t, err)
}
