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

	health := run(http.MethodGet, "/healthz", "", http.StatusOK, "application/json", "")
	require.Equal(t, privateAPICacheControl, health.Header().Get("Cache-Control"))

	withCookie := httptest.NewRequest(http.MethodGet, "/api/v1/items/123", nil)
	withCookie.Header.Set("Cookie", "owner=session")
	cookieResponse := httptest.NewRecorder()
	apiCachePolicyMiddleware(func() []swagger.Route { return routes })(respond(http.StatusOK, "application/json", "")).ServeHTTP(cookieResponse, withCookie)
	require.Equal(t, privateAPICacheControl, cookieResponse.Header().Get("Cache-Control"))

	setCookieResponse := httptest.NewRecorder()
	setCookieHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		http.SetCookie(w, &http.Cookie{Name: "owner", Value: "session"})
	})
	apiCachePolicyMiddleware(func() []swagger.Route { return routes })(setCookieHandler).ServeHTTP(setCookieResponse,
		httptest.NewRequest(http.MethodGet, "/api/v1/items/123", nil))
	require.Equal(t, privateAPICacheControl, setCookieResponse.Header().Get("Cache-Control"))

	healthHTML := run(http.MethodGet, "/healthz", "", http.StatusOK, "text/html; charset=utf-8", "")
	require.Equal(t, privateAPICacheControl, healthHTML.Header().Get("Cache-Control"))

	textResponse := run(http.MethodGet, "/api/v1/items/123", "", http.StatusOK, "text/plain; charset=utf-8", "")
	require.Equal(t, privateAPICacheControl, textResponse.Header().Get("Cache-Control"))

	missingContentType := run(http.MethodGet, "/api/v1/items/123", "", http.StatusOK, "", "")
	require.Equal(t, privateAPICacheControl, missingContentType.Header().Get("Cache-Control"))

	flushedTextResponse := httptest.NewRecorder()
	flushedTextHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.(http.Flusher).Flush()
	})
	apiCachePolicyMiddleware(func() []swagger.Route { return routes })(flushedTextHandler).ServeHTTP(
		flushedTextResponse, httptest.NewRequest(http.MethodGet, "/api/v1/items/123", nil))
	require.Equal(t, http.StatusOK, flushedTextResponse.Code)
	require.Equal(t, privateAPICacheControl, flushedTextResponse.Header().Get("Cache-Control"))

	for _, path := range []string{
		"/api/v1/dev/echo",
		"/api/v1/dev/jwt/token",
		"/api/v1/network/ip",
		"/api/v1/network/headers",
		"/api/v1/network/user-agent",
		"/api/v1/network/port",
		"/api/v1/network/ping",
		"/api/v1/text/uuid",
		"/api/v1/crypto/password",
		"/api/v1/geo/ip/8.8.8.8",
		"/api/v1/osint/email/user@example.test",
		"/api/v1/fun/joke",
		"/api/v1/lorem/person",
		"/api/v1/math/random/1/10",
		"/api/v1/convert/fake-data",
		"/api/v1/testing/request-inspector",
		"/api/v1/server/contact",
		"/api/v1/server/preferences/tokens",
		"/api/v1/datetime/now",
		"/api/v1/datetime/timestamp.txt",
		"/api/v1/datetime/timezone",
		"/api/v1/datetime/timezones",
		"/api/v1/datetime/moon",
		"/api/v1/test/http",
		"/api/v1/test/fake-data",
		"/api/v1/test/status-codes",
		"/api/v1/test/response-generator",
		"/api/v1/test/fixture/test-value",
		"/api/v1/generate/ssh-key",
	} {
		t.Run(path, func(t *testing.T) {
			pathRoutes := []swagger.Route{{Method: http.MethodGet, Path: path}}
			response := httptest.NewRecorder()
			apiCachePolicyMiddleware(func() []swagger.Route { return pathRoutes })(respond(http.StatusOK, "application/json", "")).ServeHTTP(
				response, httptest.NewRequest(http.MethodGet, path, nil))
			require.Equal(t, privateAPICacheControl, response.Header().Get("Cache-Control"))
		})
	}
}

func TestRFC9111Sections5224And5225And5227RecognizeExactCacheControlDirectives(t *testing.T) {
	routes := []swagger.Route{{Method: http.MethodGet, Path: "/api/v1/items/{id}"}}
	cacheControls := []struct {
		name       string
		values     []string
		wantValues []string
	}{
		{name: "no cache", values: []string{"no-cache"}, wantValues: []string{"no-cache"}},
		{name: "no store", values: []string{"no-store"}, wantValues: []string{"no-store"}},
		{name: "private", values: []string{"private, max-age=60"}, wantValues: []string{"private, max-age=60"}},
		{name: "mixed-case no cache", values: []string{"nO-cAcHe"}, wantValues: []string{"nO-cAcHe"}},
		{name: "mixed-case no store", values: []string{"No-StOrE"}, wantValues: []string{"No-StOrE"}},
		{name: "mixed-case private", values: []string{"PrIvAtE"}, wantValues: []string{"PrIvAtE"}},
		{name: "private in later field", values: []string{"max-age=60", "private"}, wantValues: []string{"max-age=60", "private"}},
		{name: "private inside quoted extension", values: []string{`example="x, private, y"`}, wantValues: []string{publicAPICacheControl}},
		{name: "no store inside escaped quoted extension", values: []string{`example="x\\\", no-store, y"`}, wantValues: []string{publicAPICacheControl}},
		{name: "directive after quoted comma", values: []string{`example="x, y", private`}, wantValues: []string{`example="x, y", private`}},
		{name: "private substring is not a directive", values: []string{"x-private"}, wantValues: []string{publicAPICacheControl}},
		{name: "no store substring is not a directive", values: []string{"x-no-store"}, wantValues: []string{publicAPICacheControl}},
		{name: "no cache substring is not a directive", values: []string{"x-no-cache"}, wantValues: []string{publicAPICacheControl}},
	}
	for _, test := range cacheControls {
		t.Run(test.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				for _, value := range test.values {
					w.Header().Add("Cache-Control", value)
				}
				w.WriteHeader(http.StatusOK)
			})
			recorder := httptest.NewRecorder()
			apiCachePolicyMiddleware(func() []swagger.Route { return routes })(handler).ServeHTTP(
				recorder, httptest.NewRequest(http.MethodGet, "/api/v1/items/123", nil))
			require.Equal(t, test.wantValues, recorder.Header().Values("Cache-Control"))
		})
	}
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
