package server

import (
	"bytes"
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
			Title         string            `json:"title"`
			Description   string            `json:"description"`
			Badge         json.RawMessage   `json:"badge"`
			LeadComponent json.RawMessage   `json:"lead_component"`
			Actions       []any             `json:"actions"`
			Stats         []any             `json:"stats"`
			Sections      []homepageSection `json:"sections"`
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
	require.Len(t, response.Data.Sections, 1)
	require.Equal(t, "tool-categories", response.Data.Sections[0].ID)
	require.Equal(t, i18n.Translate("en", "homepage.sections.tool-categories.title"), response.Data.Sections[0].Title)
	require.Len(t, response.Data.Sections[0].Items, 5)
	require.Equal(t, "/text", *response.Data.Sections[0].Items[0].URL)
}

func TestHomepageCategoriesAreTranslatedForEveryShippedLanguage(t *testing.T) {
	for _, lang := range i18n.SupportedLanguageCodes() {
		homepage, err := resolveHomepageData(lang)
		require.NoError(t, err, lang)
		require.Len(t, homepage.Sections, 1, lang)
		require.NotEmpty(t, homepage.Sections[0].Title, lang)
		require.NotContains(t, homepage.Sections[0].Title, "homepage.", lang)
		require.Len(t, homepage.Sections[0].Items, 5, lang)
		for _, item := range homepage.Sections[0].Items {
			require.NotEmpty(t, item.Label, lang)
			require.NotEmpty(t, item.Description, lang)
			require.NotNil(t, item.URL, lang)
		}
	}
}

func TestValidateHomepageDataRejectsInvalidIDsAndURLs(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		change func(*homepageAPIData)
	}{
		{name: "section id", change: func(data *homepageAPIData) { data.Sections[0].ID = "Tool-Categories" }},
		{name: "item id", change: func(data *homepageAPIData) { data.Sections[0].Items[0].ID = "../text" }},
		{name: "item URL", change: func(data *homepageAPIData) { data.Sections[0].Items[0].URL = homepagePath("javascript:alert(1)") }},
		{name: "action URL", change: func(data *homepageAPIData) {
			data.Actions = []homepageAPIAction{{ID: "docs", URL: "http://docs.example.test"}}
		}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			data, err := resolveHomepageData("en")
			require.NoError(t, err)
			testCase.change(&data)
			require.Error(t, validateHomepageData(data))
		})
	}
}

func TestHomepageHTMLUsesTheSameLocalizedModelAsAPI(t *testing.T) {
	require.NoError(t, initTemplates())
	request := httptest.NewRequest("GET", "/?lang=de", nil)
	apiRecorder := httptest.NewRecorder()
	apiRequest := httptest.NewRequest("GET", "/api/v1/homepage?lang=de", nil)
	homepageAPIHandler(apiRecorder, apiRequest)

	var response struct {
		Data homepageAPIData `json:"data"`
	}
	require.NoError(t, json.Unmarshal(apiRecorder.Body.Bytes(), &response))

	htmlRecorder := httptest.NewRecorder()
	pageData := newPageData(config.DefaultConfig(), request, "home")
	pageData.Homepage = response.Data
	var rendered bytes.Buffer
	require.NoError(t, pageTemplates["index"].ExecuteTemplate(&rendered, "public.tmpl", pageData))
	homeHandler(config.DefaultConfig())(htmlRecorder, request)
	require.Equal(t, 200, htmlRecorder.Code)
	require.Contains(t, htmlRecorder.Body.String(), "<h1 class=\"page-title\">"+response.Data.Title+"</h1>")
	require.Contains(t, htmlRecorder.Body.String(), "<p class=\"page-lead\">"+response.Data.Description+"</p>")
	require.Contains(t, htmlRecorder.Body.String(), "id=\"homepage-section-tool-categories\"")
	require.Contains(t, htmlRecorder.Body.String(), "href=\"/text\"")
	require.NotContains(t, htmlRecorder.Body.String(), "category-card")
	require.True(t, strings.Contains(htmlRecorder.Body.String(), "class=\"site-main page-home\""))
}

func TestHomepageURLPreservesHTTPSAndScopesLocalPaths(t *testing.T) {
	require.Equal(t, "https://docs.example/start", homepageURL("https://app.example/edge", "https://docs.example/start"))
	require.Equal(t, "/edge/about", homepageURL("https://app.example/edge", "/about"))
	require.Equal(t, "#", homepageURL("https://app.example/edge", "javascript:alert(1)"))
	require.Equal(t, "/edge/text", homepageURL("https://app.example/edge", homepagePath("/text")))
}
