package server

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/api/src/common/i18n"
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
