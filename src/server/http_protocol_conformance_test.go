package server

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/apimgr/api/src/database"
	"github.com/apimgr/api/src/paths"
	"github.com/stretchr/testify/require"
)

func TestRFC9113Section32TLSALPNSelectsHTTP2(t *testing.T) {
	appHandler := newRFCProtocolTestHandler(t)
	httpServer := httptest.NewUnstartedServer(appHandler)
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

func TestRFC9113Section822HTTP2ResponseOmitsConnectionSpecificFields(t *testing.T) {
	httpServer := httptest.NewUnstartedServer(newRFCProtocolTestHandler(t))
	httpServer.EnableHTTP2 = true
	httpServer.StartTLS()
	t.Cleanup(httpServer.Close)

	response, err := httpServer.Client().Get(httpServer.URL + "/api/v1/server/healthz")
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, 2, response.ProtoMajor)
	for _, header := range []string{"Connection", "Keep-Alive", "Proxy-Connection", "Transfer-Encoding", "Upgrade"} {
		require.Empty(t, response.Header.Get(header), "HTTP/2 must not carry connection-specific field %s", header)
	}
}

func TestRFC9112Section21ListenerUsesHTTP11(t *testing.T) {
	appHandler := newRFCProtocolTestHandler(t)
	httpServer := httptest.NewServer(appHandler)
	t.Cleanup(httpServer.Close)

	response, err := httpServer.Client().Get(httpServer.URL + "/api/v1/server/healthz")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, response.Body.Close()) })
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, 1, response.ProtoMajor)
	require.Equal(t, 1, response.ProtoMinor)
	require.Equal(t, "HTTP/1.1", response.Proto)
	_, err = io.Copy(io.Discard, response.Body)
	require.NoError(t, err)
}

func TestRFC9112Section63ConflictingContentLengthRejected(t *testing.T) {
	httpServer := httptest.NewServer(newRFCProtocolTestHandler(t))
	t.Cleanup(httpServer.Close)

	connection, err := net.DialTimeout("tcp", httpServer.Listener.Addr().String(), 5*time.Second)
	require.NoError(t, err)
	defer func() { require.NoError(t, connection.Close()) }()

	request := "POST /api/v1/server/healthz HTTP/1.1\r\nHost: example.test\r\nContent-Length: 0\r\nContent-Length: 1\r\n\r\nx"
	_, err = io.WriteString(connection, request)
	require.NoError(t, err)
	response, err := http.ReadResponse(bufio.NewReader(connection), &http.Request{Method: http.MethodPost})
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()

	require.Equal(t, http.StatusBadRequest, response.StatusCode)
}

func TestRFC9110Section72HTTP11RequestRequiresOneHost(t *testing.T) {
	httpServer := httptest.NewServer(newRFCProtocolTestHandler(t))
	t.Cleanup(httpServer.Close)

	for _, test := range []struct {
		name    string
		request string
	}{
		{name: "missing Host", request: "GET /api/v1/server/healthz HTTP/1.1\r\n\r\n"},
		{name: "duplicate Host", request: "GET /api/v1/server/healthz HTTP/1.1\r\nHost: example.test\r\nHost: example.test\r\n\r\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			connection, err := net.DialTimeout("tcp", httpServer.Listener.Addr().String(), 5*time.Second)
			require.NoError(t, err)
			defer func() { require.NoError(t, connection.Close()) }()

			_, err = io.WriteString(connection, test.request)
			require.NoError(t, err)
			response, err := http.ReadResponse(bufio.NewReader(connection), &http.Request{Method: http.MethodGet})
			require.NoError(t, err)
			defer func() { require.NoError(t, response.Body.Close()) }()

			require.Equal(t, http.StatusBadRequest, response.StatusCode)
		})
	}
}

func TestRFC9110Section932HEADHealthResponseMatchesGET(t *testing.T) {
	httpServer := httptest.NewServer(newRFCProtocolTestHandler(t))
	t.Cleanup(httpServer.Close)
	client := httpServer.Client()
	url := httpServer.URL + "/api/v1/server/healthz"

	getResponse, err := client.Get(url)
	require.NoError(t, err)
	getBody, err := io.ReadAll(getResponse.Body)
	require.NoError(t, err)
	require.NoError(t, getResponse.Body.Close())
	require.NotEmpty(t, getBody)

	headRequest, err := http.NewRequest(http.MethodHead, url, nil)
	require.NoError(t, err)
	headResponse, err := client.Do(headRequest)
	require.NoError(t, err)
	defer func() { require.NoError(t, headResponse.Body.Close()) }()

	require.Equal(t, getResponse.StatusCode, headResponse.StatusCode)
	for _, header := range []string{"Content-Type", "Cache-Control", "ETag", "Last-Modified", "Vary"} {
		require.Equal(t, getResponse.Header.Values(header), headResponse.Header.Values(header), "HEAD must preserve GET representation metadata for %s", header)
	}
	headBody, err := io.ReadAll(headResponse.Body)
	require.NoError(t, err)
	require.Empty(t, headBody)
}

func TestRFC9110Section932HEADDoesNotTriggerBuildStampPurge(t *testing.T) {
	httpServer := httptest.NewServer(newRFCProtocolTestHandler(t))
	t.Cleanup(httpServer.Close)
	client := httpServer.Client()
	url := httpServer.URL + "/server/about"

	getRequest, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	getRequest.AddCookie(&http.Cookie{Name: buildCookieName, Value: "stale-build"})
	getResponse, err := client.Do(getRequest)
	require.NoError(t, err)
	getBody, err := io.ReadAll(getResponse.Body)
	require.NoError(t, err)
	require.NoError(t, getResponse.Body.Close())
	require.NotEmpty(t, getBody)
	require.NotEmpty(t, getResponse.Header.Values("Set-Cookie"))
	require.Equal(t, `"cache", "storage"`, getResponse.Header.Get("Clear-Site-Data"))

	headRequest, err := http.NewRequest(http.MethodHead, url, nil)
	require.NoError(t, err)
	headRequest.AddCookie(&http.Cookie{Name: buildCookieName, Value: "stale-build"})
	headResponse, err := client.Do(headRequest)
	require.NoError(t, err)
	defer func() { require.NoError(t, headResponse.Body.Close()) }()

	require.Equal(t, getResponse.StatusCode, headResponse.StatusCode)
	for _, header := range []string{"Content-Type", "Cache-Control", "ETag", "Last-Modified", "Vary"} {
		require.Equal(t, getResponse.Header.Values(header), headResponse.Header.Values(header), "HEAD must preserve GET representation metadata for %s", header)
	}
	require.Empty(t, headResponse.Header.Values("Set-Cookie"))
	require.Empty(t, headResponse.Header.Get("Clear-Site-Data"))
	headBody, err := io.ReadAll(headResponse.Body)
	require.NoError(t, err)
	require.Empty(t, headBody)
}

func TestRFC9110Section1021AllowHeaderIncludesHEADAndSupportedMethods(t *testing.T) {
	httpServer := httptest.NewServer(newRFCProtocolTestHandler(t))
	t.Cleanup(httpServer.Close)

	for _, test := range []struct {
		path   string
		method string
		allow  string
	}{
		{path: "/api/v1/server/healthz", method: http.MethodPatch, allow: "GET, HEAD"},
		{path: "/api/v1/server/reports/default", method: http.MethodGet, allow: http.MethodPost},
		{path: "/api/v1/server/mcp", method: http.MethodGet, allow: http.MethodPost},
	} {
		t.Run(test.path, func(t *testing.T) {
			request, err := http.NewRequest(test.method, httpServer.URL+test.path, nil)
			require.NoError(t, err)
			response, err := httpServer.Client().Do(request)
			require.NoError(t, err)
			defer func() { require.NoError(t, response.Body.Close()) }()

			require.Equal(t, http.StatusMethodNotAllowed, response.StatusCode)
			require.Equal(t, test.allow, response.Header.Get("Allow"))
		})
	}
}

func newRFCProtocolTestHandler(t *testing.T) http.Handler {
	t.Helper()
	cfg := newTestConfig(t)
	cfg.Server.RateLimit.Read.Requests = 10000
	cfg.Server.RateLimit.GlobalBurst = 10000
	require.NoError(t, database.InitDatabase(cfg.Server.Database, paths.DataDir()))
	t.Cleanup(func() { require.NoError(t, database.Close()) })
	require.NoError(t, database.EnsureAppSecrets(t.Context()))
	require.NoError(t, database.EnsureCaptchaSchema(t.Context()))
	require.NoError(t, database.EnsureRateLimitSchema(t.Context()))

	return newTestServer(t, cfg).Handler
}
