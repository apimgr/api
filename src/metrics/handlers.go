package metrics

import (
	"log"
	"net/http"

	"github.com/apimgr/api/src/common/sanitize"
)

// PrometheusHandler returns the Prometheus text-exposition-format handler
// bound to this Metrics instance's registry.
func (m *Metrics) PrometheusHandler() http.Handler {
	return http.HandlerFunc(m.ServePrometheus)
}

// GrafanaHandler returns the importable V2 dashboard document for projectName
// as JSON.
func (m *Metrics) GrafanaHandler(projectName string) http.Handler {
	dashboard := buildGrafanaDashboard(projectName)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if err := sanitize.WriteTaggedJSON(w, dashboard, true); err != nil {
			log.Printf("Metrics: failed to encode Grafana dashboard: %s", sanitize.SanitizeLogText(err.Error()))
		}
	})
}
