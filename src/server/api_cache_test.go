package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/api/src/swagger"
	"github.com/stretchr/testify/require"
)

func TestRFC9111Section52CacheControlUsesRouteMetadata(t *testing.T) {
	routes := []swagger.Route{
		{Method: http.MethodGet, Path: "/api/v1/items/{id}"},
		{Method: http.MethodPost, Path: "/api/v1/items/{id}"},
		{Method: http.MethodGet, Path: "/api/v1/internal", Internal: true},
		{Method: http.MethodGet, Path: "/healthz"},
		{Method: "*", Path: "/mcp"},
	}
	respond := func(status int, contentType, cacheControl string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if contentType != "" {
				w.Header().Set("Content-Type", contentType)
			}
			if cacheControl != "" {
				w.Header().Set("Cache-Control", cacheControl)
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"ok":true}`))
		})
	}
	run := func(method, target, authorization string, status int, contentType, cacheControl string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		recorder := httptest.NewRecorder()
		apiCachePolicyMiddleware(func() []swagger.Route { return routes })(respond(status, contentType, cacheControl)).ServeHTTP(recorder, req)
		return recorder
	}

	public := run(http.MethodGet, "/api/v1/items/123", "", http.StatusOK, "application/json", "")
	require.Equal(t, publicAPICacheControl, public.Header().Get("Cache-Control"))

	private := run(http.MethodGet, "/api/v1/items/123", "Bearer token", http.StatusOK, "application/json", "")
	require.Equal(t, privateAPICacheControl, private.Header().Get("Cache-Control"))

	internal := run(http.MethodGet, "/api/v1/internal", "", http.StatusOK, "text/plain", "")
	require.Equal(t, privateAPICacheControl, internal.Header().Get("Cache-Control"))

	write := run(http.MethodPost, "/api/v1/items/123", "", http.StatusOK, "application/json", "")
	require.Equal(t, privateAPICacheControl, write.Header().Get("Cache-Control"))

	errorResponse := run(http.MethodGet, "/api/v1/items/123", "", http.StatusInternalServerError, "text/plain; charset=utf-8", "")
	require.Equal(t, apiErrorCacheControl, errorResponse.Header().Get("Cache-Control"))

	explicitPrivate := run(http.MethodGet, "/api/v1/items/123", "", http.StatusOK, "application/json", "no-store")
	require.Equal(t, "no-store", explicitPrivate.Header().Get("Cache-Control"))

	rootAlias := run(http.MethodPost, "/mcp", "Bearer token", http.StatusOK, "application/json", "")
	require.Equal(t, privateAPICacheControl, rootAlias.Header().Get("Cache-Control"))

	rootHealthHTML := run(http.MethodGet, "/healthz", "", http.StatusOK, "text/html; charset=utf-8", "")
	require.Empty(t, rootHealthHTML.Header().Get("Cache-Control"))
}

func TestRFC9110Section1545APINotModifiedKeepsCacheMetadata(t *testing.T) {
	routes := []swagger.Route{{Method: http.MethodGet, Path: "/api/v1/items/{id}"}}
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"items-v1"`)
		w.WriteHeader(http.StatusNotModified)
	})
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		t.Run(method, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(method, "/api/v1/items/123", nil)
			apiCachePolicyMiddleware(func() []swagger.Route { return routes })(handler).ServeHTTP(recorder, request)

			require.Equal(t, http.StatusNotModified, recorder.Code)
			require.Equal(t, publicAPICacheControl, recorder.Header().Get("Cache-Control"))
			require.Equal(t, `"items-v1"`, recorder.Header().Get("ETag"))
			require.Empty(t, recorder.Body.String())
		})
	}
}
