package server

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/database"
	"github.com/apimgr/api/src/paths"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

func TestRFC9113Section32TLSALPNSelectsHTTP2(t *testing.T) {
	appHandler := newRFCProtocolTestHandler(t)
	httpServer := httptest.NewUnstartedServer(appHandler)
	configureRFC9113TestServer(t, httpServer)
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
	httpServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "keep-alive, X-Hop")
		w.Header().Set("Keep-Alive", "timeout=5")
		w.Header().Set("Proxy-Connection", "keep-alive")
		w.Header().Set("Transfer-Encoding", "chunked")
		w.Header().Set("Upgrade", "websocket")
		w.Header().Set("X-Hop", "remove")
		w.WriteHeader(http.StatusOK)
	}))
	configureRFC9113TestServer(t, httpServer)
	t.Cleanup(httpServer.Close)

	response, err := httpServer.Client().Get(httpServer.URL)
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, 2, response.ProtoMajor)
	for _, header := range []string{"Connection", "Keep-Alive", "Proxy-Connection", "Transfer-Encoding", "Upgrade"} {
		require.Empty(t, response.Header.Get(header), "HTTP/2 must not carry connection-specific field %s", header)
	}
}

func TestRFC9113Section822TEAllowsTrailers(t *testing.T) {
	requestTE := make(chan string, 1)
	httpServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestTE <- r.Header.Get("Te")
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, httpServer)
	t.Cleanup(httpServer.Close)

	request, err := http.NewRequest(http.MethodGet, httpServer.URL, nil)
	require.NoError(t, err)
	request.Header.Set("Te", "trailers")
	response, err := httpServer.Client().Do(request)
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusNoContent, response.StatusCode)
	require.Equal(t, 2, response.ProtoMajor)
	require.Equal(t, "trailers", <-requestTE)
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

func TestRFC9112Section32MalformedRequestTargetsRejected(t *testing.T) {
	httpServer := httptest.NewServer(newRFCProtocolTestHandler(t))
	t.Cleanup(httpServer.Close)
	tests := []struct {
		name   string
		target string
	}{
		{name: "relative target", target: "api/v1/server/healthz"},
		{name: "malformed percent escape", target: "/api/v1/server/%2"},
		{name: "space in target", target: "/api/v1/server/health z"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			connection, err := net.DialTimeout("tcp", httpServer.Listener.Addr().String(), 5*time.Second)
			require.NoError(t, err)
			defer func() { require.NoError(t, connection.Close()) }()

			request := "GET " + test.target + " HTTP/1.1\r\nHost: example.test\r\n\r\n"
			_, err = io.WriteString(connection, request)
			require.NoError(t, err)
			response, err := http.ReadResponse(bufio.NewReader(connection), &http.Request{Method: http.MethodGet})
			require.NoError(t, err)
			defer func() { require.NoError(t, response.Body.Close()) }()
			require.Equal(t, http.StatusBadRequest, response.StatusCode)
		})
	}
}

func TestRFC9112Section32OverlongRequestTargetReturnsURIToolong(t *testing.T) {
	handlerCalled := make(chan struct{}, 1)
	mux := chi.NewRouter()
	mux.Get("/*", func(w http.ResponseWriter, _ *http.Request) {
		handlerCalled <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	})
	httpServer := httptest.NewServer(headAwareRouter{Mux: mux})
	t.Cleanup(httpServer.Close)

	connection, err := net.DialTimeout("tcp", httpServer.Listener.Addr().String(), 5*time.Second)
	require.NoError(t, err)
	defer func() { require.NoError(t, connection.Close()) }()

	request := "GET /" + strings.Repeat("a", (1<<20)+1) + " HTTP/1.1\r\nHost: example.test\r\n\r\n"
	_, err = io.WriteString(connection, request)
	require.NoError(t, err)
	response, err := http.ReadResponse(bufio.NewReader(connection), &http.Request{Method: http.MethodGet})
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusRequestURITooLong, response.StatusCode)
	select {
	case <-handlerCalled:
		t.Fatal("handler was called for an overlong request target")
	default:
	}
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

func TestRFC9112Section63InvalidContentLengthRejected(t *testing.T) {
	handlerCalled := make(chan struct{}, 1)
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalled <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(httpServer.Close)

	connection, err := net.DialTimeout("tcp", httpServer.Listener.Addr().String(), 5*time.Second)
	require.NoError(t, err)
	defer func() { require.NoError(t, connection.Close()) }()

	request := "POST / HTTP/1.1\r\nHost: example.test\r\nContent-Length: invalid\r\n\r\n"
	_, err = io.WriteString(connection, request)
	require.NoError(t, err)
	response, err := http.ReadResponse(bufio.NewReader(connection), &http.Request{Method: http.MethodPost})
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()

	require.Equal(t, http.StatusBadRequest, response.StatusCode)
	select {
	case <-handlerCalled:
		t.Fatal("handler was called for an invalid Content-Length")
	default:
	}
}

func TestRFC9110Section72HTTP11RequestRequiresOneHost(t *testing.T) {
	httpServer := httptest.NewServer(newRFCProtocolTestHandler(t))
	t.Cleanup(httpServer.Close)

	for _, test := range []struct {
		name    string
		request string
		status  int
	}{
		{name: "missing Host", request: "GET /api/v1/server/healthz HTTP/1.1\r\n\r\n", status: http.StatusBadRequest},
		{name: "duplicate Host", request: "GET /api/v1/server/healthz HTTP/1.1\r\nHost: example.test\r\nHost: example.test\r\n\r\n", status: http.StatusBadRequest},
		{name: "empty Host", request: "GET /api/v1/server/healthz HTTP/1.1\r\nHost:\r\n\r\n", status: http.StatusBadRequest},
		{name: "malformed Host port", request: "GET /api/v1/server/healthz HTTP/1.1\r\nHost: example.test:invalid\r\n\r\n", status: http.StatusBadRequest},
		{name: "conflicting duplicate Host", request: "GET /api/v1/server/healthz HTTP/1.1\r\nHost: example.test\r\nHost: other.example.test\r\n\r\n", status: http.StatusBadRequest},
		{name: "valid DNS Host", request: "GET /api/v1/server/healthz HTTP/1.1\r\nHost: example.test\r\n\r\n", status: http.StatusOK},
		{name: "valid IPv4 Host", request: "GET /api/v1/server/healthz HTTP/1.1\r\nHost: 192.0.2.10:8080\r\n\r\n", status: http.StatusOK},
		{name: "valid bracketed IPv6 Host", request: "GET /api/v1/server/healthz HTTP/1.1\r\nHost: [2001:db8::1]:443\r\n\r\n", status: http.StatusOK},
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

			require.Equal(t, test.status, response.StatusCode)
		})
	}
}

func TestRFC9110Section932HEADHealthResponseMatchesGET(t *testing.T) {
	httpServer := httptest.NewServer(newRFCProtocolTestHandler(t))
	t.Cleanup(httpServer.Close)
	client := httpServer.Client()
	url := httpServer.URL + "/api/v1/server/healthz"

	getRequest, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	getRequest.Header.Set("Accept-Encoding", "identity")
	getResponse, err := client.Do(getRequest)
	require.NoError(t, err)
	getBody, err := io.ReadAll(getResponse.Body)
	require.NoError(t, err)
	require.NoError(t, getResponse.Body.Close())
	require.NotEmpty(t, getBody)

	headRequest, err := http.NewRequest(http.MethodHead, url, nil)
	require.NoError(t, err)
	headRequest.Header.Set("Accept-Encoding", "identity")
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

func TestRFC9110Section932HEADMatchesEveryGETPage(t *testing.T) {
	httpServer := httptest.NewServer(newRFCProtocolTestHandler(t))
	t.Cleanup(httpServer.Close)
	initialInMemoryState := snapshotRFC9110InMemoryProductState()
	t.Cleanup(func() { restoreRFC9110InMemoryProductState(initialInMemoryState) })
	learnedOriginStore.addAt("https://"+rfc9110HEADProxyHost, 3, 5*time.Minute, false, time.Now().Add(-2*time.Second))
	learnedOriginStore.addAt("https://"+rfc9110HEADProxyHost, 3, 5*time.Minute, false, time.Now().Add(-time.Second))

	paths := []string{"/", "/categories"}
	for _, category := range allCategories() {
		paths = append(paths, category.Path)
	}
	for _, page := range toolPages() {
		paths = append(paths, "/"+page.category+"/"+page.tool)
	}
	for _, page := range registeredServerPages("en").Help {
		paths = append(paths, page.Path)
	}
	for _, page := range registeredServerPages("en").Preferences {
		paths = append(paths, page.Path)
	}
	paths = append(paths,
		"/server/about",
		"/server/contact",
		"/server/dpo",
		"/server/docs/graphql",
		"/server/docs/swagger",
		"/server/healthz",
		"/server/privacy",
		"/server/security",
		"/server/security/policy",
		"/server/security/report/invalid?token=invalid",
		"/server/security/thanks",
		"/server/terms",
		"/server/preferences/sync/import",
	)
	paths = uniquePagePaths(paths)

	for _, pagePath := range paths {
		pagePath := pagePath
		t.Run(pagePath, func(t *testing.T) {
			getRequest, err := http.NewRequest(http.MethodGet, httpServer.URL+pagePath, nil)
			require.NoError(t, err)
			getRequest.Header.Set("Accept", "text/html")
			getRequest.Header.Set("Accept-Encoding", "identity")
			setRFC9110TrustedProxyHeaders(getRequest)
			getResponse, err := httpServer.Client().Do(getRequest)
			require.NoError(t, err)
			_, err = io.Copy(io.Discard, getResponse.Body)
			require.NoError(t, err)
			require.NoError(t, getResponse.Body.Close())
			productStateBeforeHEAD := snapshotRFC9110ProductDatabaseState(t)
			inMemoryStateBeforeHEAD := snapshotRFC9110InMemoryProductState()
			require.GreaterOrEqual(t, len(inMemoryStateBeforeHEAD.Samples[rfc9110HEADProxyHost]), 3, "GET middleware must exercise trusted-proxy origin learning")

			headRequest, err := http.NewRequest(http.MethodHead, httpServer.URL+pagePath, nil)
			require.NoError(t, err)
			headRequest.Header.Set("Accept", "text/html")
			headRequest.Header.Set("Accept-Encoding", "identity")
			setRFC9110TrustedProxyHeaders(headRequest)
			headResponse, err := httpServer.Client().Do(headRequest)
			require.NoError(t, err)
			defer func() { require.NoError(t, headResponse.Body.Close()) }()

			require.Equal(t, getResponse.StatusCode, headResponse.StatusCode)
			for _, header := range []string{
				"Content-Type", "Content-Language", "Content-Encoding",
				"Cache-Control", "ETag", "Last-Modified", "Vary", "Location", "Content-Disposition",
			} {
				require.Equal(t, getResponse.Header.Values(header), headResponse.Header.Values(header), "HEAD must preserve GET representation metadata for %s", header)
			}
			if headLength := headResponse.Header.Get("Content-Length"); headLength != "" {
				require.Equal(t, getResponse.Header.Get("Content-Length"), headLength)
			}
			require.Empty(t, headResponse.Header.Values("Set-Cookie"))
			require.Empty(t, headResponse.Header.Get("Clear-Site-Data"))
			headBody, err := io.ReadAll(headResponse.Body)
			require.NoError(t, err)
			require.Empty(t, headBody)
			require.Equal(t, productStateBeforeHEAD, snapshotRFC9110ProductDatabaseState(t), "HEAD must not mutate persistent product state")
			require.Equal(t, inMemoryStateBeforeHEAD, snapshotRFC9110InMemoryProductState(), "HEAD must not mutate in-memory product state")
		})
	}
}

func TestRFC9110Section932HEADContactFormDoesNotStoreCaptcha(t *testing.T) {
	httpServer := httptest.NewServer(newRFCProtocolTestHandler(t))
	t.Cleanup(httpServer.Close)
	client := httpServer.Client()
	databaseConn := database.GetServerDB()
	require.NotNil(t, databaseConn)
	for _, path := range []string{"/server/contact?type=abuse", "/api/v1/server/contact"} {
		t.Run(path, func(t *testing.T) {
			url := httpServer.URL + path
			getResponse, err := client.Get(url)
			require.NoError(t, err)
			_, err = io.Copy(io.Discard, getResponse.Body)
			require.NoError(t, err)
			require.NoError(t, getResponse.Body.Close())
			require.Equal(t, http.StatusOK, getResponse.StatusCode)

			var before int
			require.NoError(t, databaseConn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM captcha_challenges").Scan(&before))
			headRequest, err := http.NewRequest(http.MethodHead, url, nil)
			require.NoError(t, err)
			headResponse, err := client.Do(headRequest)
			require.NoError(t, err)
			defer func() { require.NoError(t, headResponse.Body.Close()) }()
			require.Equal(t, getResponse.StatusCode, headResponse.StatusCode)
			require.Empty(t, headResponse.Header.Values("Set-Cookie"))
			headBody, err := io.ReadAll(headResponse.Body)
			require.NoError(t, err)
			require.Empty(t, headBody)

			var after int
			require.NoError(t, databaseConn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM captcha_challenges").Scan(&after))
			require.Equal(t, before, after, "HEAD must not create a contact-form CAPTCHA challenge")
		})
	}
}

func TestRFC9110Section932HEADSecurityStatusDoesNotConsumeToken(t *testing.T) {
	httpServer := httptest.NewServer(newRFCProtocolTestHandler(t))
	t.Cleanup(httpServer.Close)
	token := "head-security-status-token"
	tokenHash := sha256.Sum256([]byte(token))
	trackingHash := sha256.Sum256([]byte(t.Name()))
	trackingID := "sec_" + hex.EncodeToString(trackingHash[:8])
	report := database.SecurityReportInput{
		TrackingID: trackingID,
		IDWindow:   time.Now().UTC().Unix() / (48 * 60 * 60),
		Severity:   "low",
		Body:       []byte("encrypted-body-fixture"),
		BodyAlg:    "pgp",
		Contact:    []byte("encrypted-contact-fixture"),
		CreditPref: "anon",
		TokenHash:  hex.EncodeToString(tokenHash[:]),
	}
	require.NoError(t, database.StoreSecurityReport(t.Context(), report))
	url := httpServer.URL + "/server/security/report/" + trackingID + "?token=" + token

	headRequest, err := http.NewRequest(http.MethodHead, url, nil)
	require.NoError(t, err)
	headResponse, err := httpServer.Client().Do(headRequest)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, headResponse.Body)
	require.NoError(t, err)
	require.NoError(t, headResponse.Body.Close())
	require.Equal(t, http.StatusOK, headResponse.StatusCode)

	getResponse, err := httpServer.Client().Get(url)
	require.NoError(t, err)
	defer func() { require.NoError(t, getResponse.Body.Close()) }()
	require.Equal(t, http.StatusOK, getResponse.StatusCode, "HEAD must leave the one-time status token available to GET")
}

func TestRFC9110Section932HEADDoesNotTriggerBuildStampPurge(t *testing.T) {
	httpServer := httptest.NewServer(newRFCProtocolTestHandler(t))
	t.Cleanup(httpServer.Close)
	client := httpServer.Client()
	url := httpServer.URL + "/server/about"

	getRequest, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	getRequest.Header.Set("Accept-Encoding", "identity")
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
	headRequest.Header.Set("Accept-Encoding", "identity")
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
		{path: "/api/v1/server/preferences/tokens/client-id", method: http.MethodGet, allow: "PATCH, DELETE"},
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

func TestRFC9110Sections1021And1556EveryFixedMethodAPIRoute405IncludesAllow(t *testing.T) {
	appHandler := newRFCProtocolTestHandler(t)
	router, ok := appHandler.(headAwareRouter)
	require.True(t, ok, "configured HTTP handler must expose the route mux for conformance checks")

	paths := make(map[string]struct{})
	anyMethodPaths := make(map[string]struct{})
	err := chi.Walk(router.Mux, func(method, path string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !isAPIContractPath(path) && path != "/mcp" {
			return nil
		}
		requestPath := routeParameterPattern.ReplaceAllString(path, "test-value")
		if strings.HasPrefix(path, "/api/") && strings.Contains(path, "/server/reports/") {
			requestPath = strings.ReplaceAll(requestPath, "test-value", "default")
		}
		requestPath = strings.ReplaceAll(requestPath, "*", "test-value")
		if method == "*" {
			anyMethodPaths[requestPath] = struct{}{}
			return nil
		}
		paths[requestPath] = struct{}{}
		return nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, paths, "the API router should expose registered routes")

	requestPaths := make([]string, 0, len(paths))
	for path := range paths {
		if _, anyMethod := anyMethodPaths[path]; anyMethod {
			continue
		}
		requestPaths = append(requestPaths, path)
	}
	sort.Strings(requestPaths)
	for index, path := range requestPaths {
		path := path
		remoteAddr := fmt.Sprintf("[2001:db8:1::%x]:1234", index+1)
		t.Run(path, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodTrace, path, nil)
			request.RemoteAddr = remoteAddr
			wantAllow, matched := routeMethods(router.Mux, request, false)
			require.True(t, matched, "registered API route must match its supported methods")

			recorder := httptest.NewRecorder()
			appHandler.ServeHTTP(recorder, request)
			require.Equal(t, http.StatusMethodNotAllowed, recorder.Code)
			require.Equal(t, wantAllow, recorder.Header().Get("Allow"))
		})
	}
}

func TestRFC9110Sections1021And1556EveryRegisteredPublicPage405IncludesAllow(t *testing.T) {
	appHandler := newRFCProtocolTestHandler(t)
	router, ok := appHandler.(headAwareRouter)
	require.True(t, ok, "configured HTTP handler must expose the route mux for conformance checks")

	paths := []string{
		"/",
		"/categories",
		"/server/about",
		"/server/privacy",
		"/server/contact",
		"/server/help",
		"/server/terms",
		"/server/dpo",
		"/server/security",
		"/server/security/policy",
		"/server/security/thanks",
		"/server/healthz",
		"/server/docs/swagger",
		"/server/docs/graphql",
		"/server/preferences",
		"/server/preferences/sync/import",
		"/server/security/report/invalid?token=invalid",
	}
	for _, category := range allCategories() {
		paths = append(paths, category.Path)
	}
	for _, page := range toolPages() {
		paths = append(paths, "/"+page.category+"/"+page.tool)
	}
	registry := registeredServerPages("en")
	for _, page := range append(registry.Help, registry.Preferences...) {
		paths = append(paths, page.Path)
	}
	paths = uniquePagePaths(paths)

	for index, path := range paths {
		path := path
		remoteAddr := fmt.Sprintf("[2001:db8::%x]:1234", index+1)
		t.Run(path, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodTrace, path, nil)
			request.RemoteAddr = remoteAddr
			wantAllow, matched := routeMethods(router.Mux, request, false)
			require.True(t, matched, "registered page must match its supported methods")

			recorder := httptest.NewRecorder()
			appHandler.ServeHTTP(recorder, request)
			require.Equal(t, http.StatusMethodNotAllowed, recorder.Code)
			require.Equal(t, wantAllow, recorder.Header().Get("Allow"))
		})
	}
}

func TestRFC9110Section1021CORSMethodMatrixMatchesRegisteredRoutes(t *testing.T) {
	httpServer := httptest.NewServer(newRFCProtocolTestHandler(t))
	t.Cleanup(httpServer.Close)
	tests := []struct {
		path    string
		methods string
	}{
		{path: "/api/v1/server/healthz", methods: "GET, HEAD, OPTIONS"},
		{path: "/api/v1/server/graphql", methods: "GET, HEAD, POST, OPTIONS"},
		{path: "/api/v1/server/preferences/tokens/client-id", methods: "PATCH, DELETE, OPTIONS"},
		{path: "/api/v1/server/mcp", methods: "POST, OPTIONS"},
	}
	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			request, err := http.NewRequest(http.MethodOptions, httpServer.URL+test.path, nil)
			require.NoError(t, err)
			request.Header.Set("Origin", "https://allowed.example.test")
			request.Header.Set("Access-Control-Request-Method", http.MethodPost)
			response, err := httpServer.Client().Do(request)
			require.NoError(t, err)
			defer func() { require.NoError(t, response.Body.Close()) }()
			require.Equal(t, http.StatusNoContent, response.StatusCode)
			require.Equal(t, test.methods, response.Header.Get("Access-Control-Allow-Methods"))
		})
	}
}

func TestRFC9110Section661OriginResponsesIncludeValidDate(t *testing.T) {
	setDebugModeForTest(t, true)
	appHandler := newRFCProtocolTestHandlerWithConfig(t, func(cfg *config.ServerConfig) {
		cfg.Server.Token = "operator-secret"
		cfg.Debug.RuntimeEndpoints = true
	})
	httpServer := httptest.NewServer(appHandler)
	t.Cleanup(httpServer.Close)
	client := httpServer.Client()
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }

	for _, test := range []struct {
		name   string
		method string
		path   string
		status int
		token  string
	}{
		{name: "success", method: http.MethodGet, path: "/api/v1/server/healthz", status: http.StatusOK},
		{name: "redirect", method: http.MethodGet, path: "/api/v1/server/healthz/", status: http.StatusMovedPermanently},
		{name: "not found", method: http.MethodGet, path: "/missing", status: http.StatusNotFound},
		{name: "method not allowed", method: http.MethodPost, path: "/api/v1/server/healthz", status: http.StatusMethodNotAllowed},
		{name: "internal error", method: http.MethodGet, path: "/debug/error500", status: http.StatusInternalServerError, token: "operator-secret"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequest(test.method, httpServer.URL+test.path, nil)
			require.NoError(t, err)
			if test.token != "" {
				request.Header.Set("Authorization", "Bearer "+test.token)
			}
			response, err := client.Do(request)
			require.NoError(t, err)
			defer func() { require.NoError(t, response.Body.Close()) }()

			require.Equal(t, test.status, response.StatusCode)
			date := response.Header.Get("Date")
			require.NotEmpty(t, date, "application origin responses with an available clock must include Date")
			_, err = time.Parse(http.TimeFormat, date)
			require.NoError(t, err, "Date must use the HTTP-date format")
		})
	}
}

func newRFCProtocolTestHandler(t *testing.T) http.Handler {
	return newRFCProtocolTestHandlerWithConfig(t, nil)
}

func newRFCProtocolTestHandlerWithConfig(t *testing.T, configure func(*config.ServerConfig)) http.Handler {
	t.Helper()
	cfg := newTestConfig(t)
	cfg.Server.RateLimit.Read.Requests = 10000
	cfg.Server.RateLimit.GlobalBurst = 10000
	if configure != nil {
		configure(cfg)
	}
	require.NoError(t, database.InitDatabase(cfg.Server.Database, paths.DataDir()))
	t.Cleanup(func() { require.NoError(t, database.Close()) })
	require.NoError(t, database.EnsureAppSecrets(t.Context()))
	require.NoError(t, database.EnsureCaptchaSchema(t.Context()))
	require.NoError(t, database.EnsureRateLimitSchema(t.Context()))

	return newTestServer(t, cfg).Handler
}
