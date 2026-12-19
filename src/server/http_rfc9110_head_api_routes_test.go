package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

func TestRFC9110Section932HEADMatchesEveryEnabledAPIGetRoute(t *testing.T) {
	handler := newRFCProtocolTestHandler(t)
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
			getResponse, err := client.Do(getRequest)
			require.NoError(t, err)
			getBodyLength, err := io.Copy(io.Discard, getResponse.Body)
			require.NoError(t, err)
			require.NoError(t, getResponse.Body.Close())

			headRequest, err := http.NewRequest(http.MethodHead, httpServer.URL+requestPath, nil)
			require.NoError(t, err)
			headRequest.Header.Set("Accept", "application/json")
			headRequest.Header.Set("Accept-Encoding", "identity")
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
			if headLength := headResponse.Header.Get("Content-Length"); headLength != "" {
				if getLength := getResponse.Header.Get("Content-Length"); getLength != "" {
					require.Equal(t, getLength, headLength)
				} else {
					require.Equal(t, strconv.FormatInt(getBodyLength, 10), headLength)
				}
			}
			require.Empty(t, headResponse.Header.Values("Set-Cookie"))
			body, err := io.ReadAll(headResponse.Body)
			require.NoError(t, err)
			require.Empty(t, body)
		})
	}
}
