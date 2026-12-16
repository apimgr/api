package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/api/src/common/i18n"
	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/paths"
	"github.com/stretchr/testify/require"
)

func TestHomepageAPIUsesLocalizedFallbackSchema(t *testing.T) {
	request := httptest.NewRequest("GET", "/api/v1/homepage", nil)
	recorder := httptest.NewRecorder()
	homepageAPIHandler(recorder, request)

	require.Equal(t, 200, recorder.Code)
	var response struct {
		OK   bool `json:"ok"`
		Data struct {
			Title         string          `json:"title"`
			Description   string          `json:"description"`
			Badge         json.RawMessage `json:"badge"`
			LeadComponent json.RawMessage `json:"lead_component"`
			Actions       []any           `json:"actions"`
			Stats         []any           `json:"stats"`
			Sections      []any           `json:"sections"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.True(t, response.OK)
	require.Equal(t, i18n.TranslateFormat("en", "homepage.title", map[string]string{"project_name": paths.ProjectName}), response.Data.Title)
	require.Equal(t, i18n.Translate("en", "homepage.description"), response.Data.Description)
	require.JSONEq(t, "null", string(response.Data.Badge))
	require.JSONEq(t, "null", string(response.Data.LeadComponent))
	require.Empty(t, response.Data.Actions)
	require.Empty(t, response.Data.Stats)
	require.Empty(t, response.Data.Sections)
}

func TestHomepageHTMLUsesTheSameLocalizedModelAsAPI(t *testing.T) {
	request := httptest.NewRequest("GET", "/?lang=de", nil)
	apiRecorder := httptest.NewRecorder()
	apiRequest := httptest.NewRequest("GET", "/api/v1/homepage?lang=de", nil)
	homepageAPIHandler(apiRecorder, apiRequest)

	var response struct {
		Data homepageAPIData `json:"data"`
	}
	require.NoError(t, json.Unmarshal(apiRecorder.Body.Bytes(), &response))

	htmlRecorder := httptest.NewRecorder()
	homeHandler(config.DefaultConfig())(htmlRecorder, request)
	require.Equal(t, 200, htmlRecorder.Code)
	require.Contains(t, htmlRecorder.Body.String(), "<h1 class=\"page-title\">"+response.Data.Title+"</h1>")
	require.Contains(t, htmlRecorder.Body.String(), "<p class=\"page-lead\">"+response.Data.Description+"</p>")
	require.NotContains(t, htmlRecorder.Body.String(), "category-card")
	require.True(t, strings.Contains(htmlRecorder.Body.String(), "class=\"site-main page-home\""))
}

func TestHomepageURLPreservesHTTPSAndScopesLocalPaths(t *testing.T) {
	require.Equal(t, "https://docs.example/start", homepageURL("https://app.example/edge", "https://docs.example/start"))
	require.Equal(t, "/edge/about", homepageURL("https://app.example/edge", "/about"))
	require.Equal(t, "#", homepageURL("https://app.example/edge", "javascript:alert(1)"))
}
