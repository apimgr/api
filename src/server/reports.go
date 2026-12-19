package server

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
)

// maxReportBodyBytes caps the body accepted by the browser reporting
// endpoints, per AI.md PART 11 "Reporting API (Modern + Legacy)" — reports
// are small JSON documents; anything larger is rejected before parsing to
// avoid the endpoint being used as an amplification/flooding vector.
const maxReportBodyBytes = 64 * 1024

var reportContentTypes = map[string]string{
	"csp":     "application/csp-report",
	"nel":     "application/reports+json",
	"default": "application/reports+json",
}

func reportsMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	if _, ok := reportContentTypes[name]; !ok {
		writeLocalizedAPIError(w, r, http.StatusNotFound, "NOT_FOUND")
		return
	}
	w.Header().Set("Allow", http.MethodPost)
	writeLocalizedAPIError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED")
}

// reportsHandler accepts browser reports at the three configured Reporting
// API destinations. Report types such as deprecation and crash are payload
// values sent to the default destination, not route names.
func reportsHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := chi.URLParam(r, "name")
		expectedType, knownRoute := reportContentTypes[name]
		if !knownRoute {
			writeLocalizedAPIError(w, r, http.StatusNotFound, "NOT_FOUND")
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeLocalizedAPIError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED")
			return
		}

		baseType, _, parseErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
		baseType = strings.ToLower(baseType)
		if parseErr != nil || baseType != expectedType {
			writeLocalizedAPIError(w, r, http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE")
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, maxReportBodyBytes)
		body, err := io.ReadAll(r.Body)

		count := 0

		switch {
		case err == nil && len(body) != 0:
			var payload interface{}
			if json.Unmarshal(body, &payload) == nil {
				switch value := payload.(type) {
				case []interface{}:
					count = len(value)
				case map[string]interface{}:
					count = 1
				}
			}
		}

		event := "security.browser_report"
		if name == "csp" {
			event = "security.csp_violation"
		}

		if logger := GetLogger(); logger != nil {
			logger.LogSecurity(event, getClientIP(r), map[string]interface{}{
				"route": name, "media_type": baseType, "count": count,
			})
		}

		// Per AI.md PART 11: reports are fire-and-forget from the
		// browser's perspective. The raw report body and its URLs are
		// neither logged nor echoed.
		w.WriteHeader(http.StatusNoContent)
	}
}
