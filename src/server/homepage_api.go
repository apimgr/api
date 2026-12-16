package server

import (
	"net/http"

	"github.com/apimgr/api/src/common/i18n"
	"github.com/apimgr/api/src/paths"
)

type homepageAPIData struct {
	Title         string              `json:"title"`
	Description   string              `json:"description"`
	Badge         *homepageAPIBadge   `json:"badge"`
	LeadComponent *string             `json:"lead_component"`
	Actions       []homepageAPIAction `json:"actions"`
	Stats         []homepageAPIStat   `json:"stats"`
	Sections      []any               `json:"sections"`
}

type homepageAPIBadge struct {
	Label  string `json:"label"`
	Status string `json:"status"`
}

type homepageAPIAction struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	URL     string `json:"url"`
	Primary bool   `json:"primary"`
}

type homepageAPIStat struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Value string `json:"value"`
}

func homepageAPIHandler(w http.ResponseWriter, r *http.Request) {
	lang := i18n.LangFromRequest(r)
	data := homepageAPIData{
		Title:       i18n.TranslateFormat(lang, "homepage.title", map[string]string{"project_name": paths.ProjectName}),
		Description: i18n.Translate(lang, "homepage.description"),
		Actions:     []homepageAPIAction{},
		Stats:       []homepageAPIStat{},
		Sections:    []any{},
	}
	writeEnvelopeOK(w, http.StatusOK, data)
}
