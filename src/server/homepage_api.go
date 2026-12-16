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
	Sections      []homepageSection   `json:"sections"`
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

type homepageSection struct {
	ID          string            `json:"id"`
	Title       string            `json:"title"`
	Description string            `json:"description"`
	Items       []homepageItem    `json:"items,omitempty"`
	Commands    []homepageCommand `json:"commands,omitempty"`
	Component   string            `json:"component,omitempty"`
}

type homepageItem struct {
	ID          string  `json:"id"`
	Label       string  `json:"label"`
	Description string  `json:"description"`
	URL         *string `json:"url"`
}

type homepageCommand struct {
	ID      string `json:"id"`
	Lang    string `json:"lang"`
	Command string `json:"command"`
}

func resolveHomepageData(lang string) homepageAPIData {
	return homepageAPIData{
		Title:       i18n.TranslateFormat(lang, "homepage.title", map[string]string{"project_name": paths.ProjectName}),
		Description: i18n.Translate(lang, "homepage.description"),
		Actions:     []homepageAPIAction{},
		Stats:       []homepageAPIStat{},
		Sections:    []homepageSection{},
	}
}

func homepageAPIHandler(w http.ResponseWriter, r *http.Request) {
	lang := i18n.LangFromRequest(r)
	writeEnvelopeOK(w, http.StatusOK, resolveHomepageData(lang))
}
