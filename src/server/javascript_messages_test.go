package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/api/src/common/i18n"
	"github.com/stretchr/testify/require"
	nethtml "golang.org/x/net/html"
)

func TestPageRendersJavaScriptMessagesWithoutLocaleFetch(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Server.RateLimit.Read.Requests = 10000
	srv := newTestServer(t, cfg)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept", "text/html")
	srv.Handler.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.NotContains(t, recorder.Body.String(), "data-install-action")

	document, err := nethtml.Parse(strings.NewReader(recorder.Body.String()))
	require.NoError(t, err)
	var messagesJSON string
	var findBody func(*nethtml.Node)
	findBody = func(node *nethtml.Node) {
		if node.Type == nethtml.ElementNode && node.Data == "body" {
			for _, attribute := range node.Attr {
				if attribute.Key == "data-js-labels" {
					messagesJSON = attribute.Val
					return
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			findBody(child)
			if messagesJSON != "" {
				return
			}
		}
	}
	findBody(document)
	require.NotEmpty(t, messagesJSON)
	var messages map[string]string
	require.NoError(t, json.Unmarshal([]byte(messagesJSON), &messages), "%q", messagesJSON)
	require.Equal(t, i18n.Translate("en", "javascript.processing"), messages["javascript.processing"])
	require.Equal(t, i18n.Translate("en", "javascript.error"), messages["javascript.error"])

	appJS, err := staticFS.ReadFile("static/js/app.js")
	require.NoError(t, err)
	require.NotContains(t, string(appJS), "/locales/")
	require.NotContains(t, string(appJS), "innerHTML")
	require.NotContains(t, string(appJS), "createElement(")
	require.NotContains(t, string(appJS), ".style.")
	require.NotContains(t, string(appJS), "pwa-install-btn")
	appSource := string(appJS)
	require.Contains(t, appSource, "document.querySelector('[data-install-action]')")
	require.Contains(t, appSource, "deferredInstallPrompt = null;\n    installAction.hidden = true;\n    prompt.prompt();")
}
