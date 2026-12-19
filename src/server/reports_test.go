package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

func TestReportsHandlerEnforcesRoutesAndMediaTypes(t *testing.T) {
	tests := []struct {
		name        string
		method      string
		contentType string
		body        string
		wantStatus  int
		wantBody    string
	}{
		{name: "csp", contentType: "application/csp-report", body: "malformed", wantStatus: http.StatusNoContent},
		{name: "nel", contentType: "application/reports+json", body: "[]", wantStatus: http.StatusNoContent},
		{name: "default", contentType: "application/reports+json; charset=utf-8", body: "{}", wantStatus: http.StatusNoContent},
		{name: "csp", contentType: "application/json", body: "{}", wantStatus: http.StatusUnsupportedMediaType, wantBody: "\"ok\": false"},
		{name: "unknown", contentType: "application/reports+json", body: "[]", wantStatus: http.StatusNotFound, wantBody: "\"ok\": false"},
		{name: "default", method: http.MethodGet, contentType: "application/reports+json", body: "[]", wantStatus: http.StatusMethodNotAllowed, wantBody: "\"ok\": false"},
	}
	for _, test := range tests {
		t.Run(test.name+"/"+test.contentType, func(t *testing.T) {
			method := test.method
			if method == "" {
				method = http.MethodPost
			}
			req := httptest.NewRequest(method, "/api/v1/server/reports/"+test.name, strings.NewReader(test.body))
			req.Header.Set("Content-Type", test.contentType)
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("name", test.name)
			req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
			response := httptest.NewRecorder()
			reportsHandler()(response, req)
			require.Equal(t, test.wantStatus, response.Code)
			if test.wantStatus == http.StatusMethodNotAllowed {
				require.Equal(t, http.MethodPost, response.Header().Get("Allow"))
			}
			if test.wantBody != "" {
				require.Contains(t, response.Body.String(), test.wantBody)
			} else {
				require.Empty(t, response.Body.String())
			}
		})
	}
}
