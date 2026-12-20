package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

func TestRFC9110Section932HEADMatchesEveryEnabledAPIGetRoute(t *testing.T) {
	handler := newRFCProtocolTestHandler(t)
	initialInMemoryState := snapshotRFC9110InMemoryProductState()
	t.Cleanup(func() { restoreRFC9110InMemoryProductState(initialInMemoryState) })
	learnedOriginStore.addAt("https://"+rfc9110HEADProxyHost, 3, 5*time.Minute, false, time.Now().Add(-2*time.Second))
	learnedOriginStore.addAt("https://"+rfc9110HEADProxyHost, 3, 5*time.Minute, false, time.Now().Add(-time.Second))
	router, ok := handler.(chi.Router)
	require.True(t, ok, "server handler should be a chi router")

	paths := make(map[string]struct{})
	err := chi.Walk(router, func(method, path string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == http.MethodGet && isAPIContractPath(path) {
			requestPath := routeParameterPattern.ReplaceAllString(path, "test-value")
			requestPath = strings.ReplaceAll(requestPath, "*", "test-value")
			paths[requestPath] = struct{}{}
		}
		return nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, paths, "the API router should expose GET routes")

	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)
	client := httpServer.Client()
	for requestPath := range paths {
		t.Run(requestPath, func(t *testing.T) {
			getRequest, err := http.NewRequest(http.MethodGet, httpServer.URL+requestPath, nil)
			require.NoError(t, err)
			getRequest.Header.Set("Accept", "application/json")
			getRequest.Header.Set("Accept-Encoding", "identity")
			setRFC9110TrustedProxyHeaders(getRequest)
			getResponse, err := client.Do(getRequest)
			require.NoError(t, err)
			getBodyLength, err := io.Copy(io.Discard, getResponse.Body)
			require.NoError(t, err)
			require.NoError(t, getResponse.Body.Close())
			productStateBeforeHEAD := snapshotRFC9110ProductDatabaseState(t)
			inMemoryStateBeforeHEAD := snapshotRFC9110InMemoryProductState()
			require.GreaterOrEqual(t, len(inMemoryStateBeforeHEAD.Samples[rfc9110HEADProxyHost]), 3, "GET middleware must exercise trusted-proxy origin learning")
			require.Equal(t, "https", inMemoryStateBeforeHEAD.ProxyScheme, "GET must persist the trusted-proxy scheme before HEAD")

			headRequest, err := http.NewRequest(http.MethodHead, httpServer.URL+requestPath, nil)
			require.NoError(t, err)
			headRequest.Header.Set("Accept", "application/json")
			headRequest.Header.Set("Accept-Encoding", "identity")
			setRFC9110TrustedProxyHeaders(headRequest)
			headResponse, err := client.Do(headRequest)
			require.NoError(t, err)
			defer func() { require.NoError(t, headResponse.Body.Close()) }()

			require.Equal(t, getResponse.StatusCode, headResponse.StatusCode)
			for _, header := range []string{
				"Content-Type", "Content-Language", "Content-Encoding", "Cache-Control",
				"ETag", "Last-Modified", "Vary", "Location", "Content-Disposition",
			} {
				require.Equal(t, getResponse.Header.Values(header), headResponse.Header.Values(header), "HEAD must preserve GET representation metadata for %s", header)
			}
			if getBodyLength > 0 && getResponse.StatusCode != http.StatusNoContent && getResponse.StatusCode != http.StatusNotModified {
				require.Equal(t, getResponse.Header.Get("Content-Length") != "", headResponse.Header.Get("Content-Length") != "", "HEAD must preserve Content-Length presence")
			}
			require.Empty(t, headResponse.Header.Values("Set-Cookie"))
			body, err := io.ReadAll(headResponse.Body)
			require.NoError(t, err)
			require.Empty(t, body)
			require.Equal(t, productStateBeforeHEAD, snapshotRFC9110ProductDatabaseState(t), "HEAD must not mutate persistent product state")
			require.Equal(t, inMemoryStateBeforeHEAD, snapshotRFC9110InMemoryProductState(), "HEAD must not mutate in-memory product state")
		})
	}
}

func TestRFC9110Section932HEADSanitizedContentLengthMatchesGET(t *testing.T) {
	router := chi.NewRouter()
	router.Method(http.MethodGet, "/api/v1/test/stable", outputSanitizationMiddleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"data":{"value":"stable"}}`)
	})))
	httpServer := httptest.NewServer(headAwareRouter{Mux: router})
	t.Cleanup(httpServer.Close)
	url := httpServer.URL + "/api/v1/test/stable"

	getResponse, err := http.Get(url)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, getResponse.Body)
	require.NoError(t, err)
	require.NoError(t, getResponse.Body.Close())

	headRequest, err := http.NewRequest(http.MethodHead, url, nil)
	require.NoError(t, err)
	headResponse, err := http.DefaultClient.Do(headRequest)
	require.NoError(t, err)
	defer func() { require.NoError(t, headResponse.Body.Close()) }()

	require.Equal(t, http.StatusOK, getResponse.StatusCode)
	require.Equal(t, http.StatusOK, headResponse.StatusCode)
	require.Equal(t, getResponse.Header.Get("Content-Length"), headResponse.Header.Get("Content-Length"))
	body, err := io.ReadAll(headResponse.Body)
	require.NoError(t, err)
	require.Empty(t, body)
}
