package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/database"
	"github.com/apimgr/api/src/paths"
	"github.com/stretchr/testify/require"
)

func TestOwnerTokenCookieNameRequiresRecordedSuffixShape(t *testing.T) {
	const prefix = "api_owner_token_"
	suffix := strings.TrimPrefix(paths.OwnerTokenCookieName, prefix)
	name, err := ownerTokenCookieName(paths.ProjectName, suffix)
	require.NoError(t, err)
	require.Equal(t, paths.OwnerTokenCookieName, name)
	_, err = ownerTokenCookieName(paths.ProjectName, "qwhzkft1")
	require.Error(t, err)
	_, err = ownerTokenCookieName(paths.ProjectName, "short")
	require.Error(t, err)
}

func TestSetOwnerTokenCookieUsesStrictHttpOnlySecureScope(t *testing.T) {
	cfg := config.DefaultConfig()
	request := httptest.NewRequest("GET", "https://site.example/server/preferences/tokens", nil)
	recorder := httptest.NewRecorder()
	setOwnerTokenCookie(recorder, request, cfg, paths.OwnerTokenCookieName, "own_token-value")
	setCookie := recorder.Header().Get("Set-Cookie")
	require.True(t, strings.Contains(setCookie, "Path=/"))
	require.True(t, strings.Contains(setCookie, "HttpOnly"))
	require.True(t, strings.Contains(setCookie, "Secure"))
	require.True(t, strings.Contains(setCookie, "SameSite=Strict"))
}

func TestOwnerTokensPageHEADDoesNotConsumeRevealOrRefreshCookies(t *testing.T) {
	cfg := newTestConfig(t)
	require.NoError(t, database.InitDatabase(cfg.Server.Database, paths.DataDir()))
	t.Cleanup(func() { require.NoError(t, database.Close()) })
	require.NoError(t, database.EnsureAppSecrets(t.Context()))

	token, _, err := database.IssueOwnerToken(t.Context(), database.GetServerDB(), ownerEncryptionKey(cfg))
	require.NoError(t, err)
	viewCookie := httptest.NewRecorder()
	setOwnerTokenView(viewCookie, httptest.NewRequest(http.MethodGet, "https://example.test/server/preferences/tokens", nil), paths.ProjectName, "primary")
	require.NotEmpty(t, viewCookie.Header().Values("Set-Cookie"))

	headRequest := httptest.NewRequest(http.MethodHead, "https://example.test/server/preferences/tokens", nil)
	headRequest.AddCookie(&http.Cookie{Name: paths.OwnerTokenCookieName, Value: token})
	for _, cookie := range viewCookie.Result().Cookies() {
		headRequest.AddCookie(cookie)
	}
	headResponse := httptest.NewRecorder()
	ownerTokensPageHandler(cfg, paths.OwnerTokenCookieName, paths.ProjectName)(headResponse, headRequest)

	require.Equal(t, http.StatusOK, headResponse.Code)
	require.Empty(t, headResponse.Header().Values("Set-Cookie"))
	require.NotContains(t, headResponse.Body.String(), token)

	getRequest := httptest.NewRequest(http.MethodGet, "https://example.test/server/preferences/tokens", nil)
	getRequest.AddCookie(&http.Cookie{Name: paths.OwnerTokenCookieName, Value: token})
	for _, cookie := range viewCookie.Result().Cookies() {
		getRequest.AddCookie(cookie)
	}
	getResponse := httptest.NewRecorder()
	ownerTokensPageHandler(cfg, paths.OwnerTokenCookieName, paths.ProjectName)(getResponse, getRequest)

	require.Equal(t, http.StatusOK, getResponse.Code)
	require.Contains(t, getResponse.Body.String(), token)
	require.NotEmpty(t, getResponse.Header().Values("Set-Cookie"), "GET consumes the one-time reveal cookie and may refresh owner auth")
}
