package i18n

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRFC9110Section932HeadLanguageNegotiationDoesNotSetCookie(t *testing.T) {
	var selected string
	handler := LanguageMiddlewareForConsent([]string{"en", "fr"}, func(*http.Request) bool {
		return true
	})(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		selected = LangFromRequest(request)
	}))
	request := httptest.NewRequest(http.MethodHead, "/?lang=fr", nil)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	require.Equal(t, "fr", selected)
	require.Empty(t, response.Result().Cookies(), "HEAD must not persist the query-selected language")
}
