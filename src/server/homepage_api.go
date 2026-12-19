package server

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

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

func resolveHomepageData(lang string) (homepageAPIData, error) {
	categoryItems := []homepageItem{
		{ID: "text", Label: i18n.Translate(lang, "homepage.sections.tool-categories.items.text.label"), Description: i18n.Translate(lang, "homepage.sections.tool-categories.items.text.description"), URL: homepagePath("/text")},
		{ID: "convert", Label: i18n.Translate(lang, "homepage.sections.tool-categories.items.convert.label"), Description: i18n.Translate(lang, "homepage.sections.tool-categories.items.convert.description"), URL: homepagePath("/convert")},
		{ID: "datetime", Label: i18n.Translate(lang, "homepage.sections.tool-categories.items.datetime.label"), Description: i18n.Translate(lang, "homepage.sections.tool-categories.items.datetime.description"), URL: homepagePath("/datetime")},
		{ID: "network", Label: i18n.Translate(lang, "homepage.sections.tool-categories.items.network.label"), Description: i18n.Translate(lang, "homepage.sections.tool-categories.items.network.description"), URL: homepagePath("/network")},
		{ID: "developer", Label: i18n.Translate(lang, "homepage.sections.tool-categories.items.developer.label"), Description: i18n.Translate(lang, "homepage.sections.tool-categories.items.developer.description"), URL: homepagePath("/dev")},
	}
	data := homepageAPIData{
		Title:       i18n.TranslateFormat(lang, "homepage.title", map[string]string{"project_name": paths.ProjectName}),
		Description: i18n.Translate(lang, "homepage.description"),
		Actions:     []homepageAPIAction{},
		Stats:       []homepageAPIStat{},
		Sections: []homepageSection{{
			ID:          "tool-categories",
			Title:       i18n.Translate(lang, "homepage.sections.tool-categories.title"),
			Description: i18n.Translate(lang, "homepage.sections.tool-categories.description"),
			Items:       categoryItems,
		}},
	}
	if err := validateHomepageData(data); err != nil {
		return homepageAPIData{}, err
	}
	return data, nil
}

func homepagePath(path string) *string {
	return &path
}

func validateHomepageData(data homepageAPIData) error {
	sectionIDs := make(map[string]struct{}, len(data.Sections))
	for _, section := range data.Sections {
		if !validHomepageSlug(section.ID) {
			return fmt.Errorf("invalid homepage section id %q", section.ID)
		}
		if _, exists := sectionIDs[section.ID]; exists {
			return fmt.Errorf("duplicate homepage section id %q", section.ID)
		}
		sectionIDs[section.ID] = struct{}{}
		itemIDs := make(map[string]struct{}, len(section.Items))
		for _, item := range section.Items {
			if !validHomepageSlug(item.ID) {
				return fmt.Errorf("invalid homepage item id %q", item.ID)
			}
			if _, exists := itemIDs[item.ID]; exists {
				return fmt.Errorf("duplicate homepage item id %q in section %q", item.ID, section.ID)
			}
			itemIDs[item.ID] = struct{}{}
			if item.URL != nil {
				if err := validateHomepageURL(*item.URL); err != nil {
					return fmt.Errorf("invalid homepage item URL for %q: %w", item.ID, err)
				}
			}
		}
		for _, command := range section.Commands {
			if !validHomepageSlug(command.ID) {
				return fmt.Errorf("invalid homepage command id %q", command.ID)
			}
		}
	}
	for _, action := range data.Actions {
		if !validHomepageSlug(action.ID) {
			return fmt.Errorf("invalid homepage action id %q", action.ID)
		}
		if err := validateHomepageURL(action.URL); err != nil {
			return fmt.Errorf("invalid homepage action URL for %q: %w", action.ID, err)
		}
	}
	for _, stat := range data.Stats {
		if !validHomepageSlug(stat.ID) {
			return fmt.Errorf("invalid homepage stat id %q", stat.ID)
		}
	}
	if data.Badge != nil {
		switch data.Badge.Status {
		case "ok", "info", "warning", "neutral":
		default:
			return fmt.Errorf("invalid homepage badge status %q", data.Badge.Status)
		}
	}
	return nil
}

func validHomepageSlug(value string) bool {
	if value == "" || value[0] == '-' || value[len(value)-1] == '-' {
		return false
	}
	previousHyphen := false
	for _, char := range value {
		if char == '-' {
			if previousHyphen {
				return false
			}
			previousHyphen = true
			continue
		}
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') {
			return false
		}
		previousHyphen = false
	}
	return true
}

func validateHomepageURL(value string) error {
	parsed, err := url.Parse(value)
	if err != nil || parsed.User != nil {
		return fmt.Errorf("malformed or credential-bearing URL")
	}
	if parsed.IsAbs() {
		if parsed.Scheme == "https" && parsed.Host != "" {
			return nil
		}
		return fmt.Errorf("absolute URL must use HTTPS")
	}
	if parsed.Scheme != "" || parsed.Host != "" || !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") {
		return fmt.Errorf("URL must be a same-origin absolute path")
	}
	return nil
}

func homepageAPIHandler(w http.ResponseWriter, r *http.Request) {
	lang := i18n.LangFromRequest(r)
	data, err := resolveHomepageData(lang)
	if err != nil {
		writeLocalizedAPIError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR")
		return
	}
	writeEnvelopeOK(w, http.StatusOK, data)
}
