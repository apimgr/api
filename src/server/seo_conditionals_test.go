package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRFC9110Section1322PreconditionEvaluationOrder(t *testing.T) {
	modified := time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	document := atomDocument{
		XMLNS:   "http://www.w3.org/2005/Atom",
		Title:   "fixed feed",
		ID:      "https://example.test/feed.xml",
		Updated: modified.Format(time.RFC3339),
	}
	baseline := httptest.NewRecorder()
	writeXMLDocument(baseline, httptest.NewRequest(http.MethodGet, "/feed.xml", nil), document, modified, "application/atom+xml")
	etag := baseline.Header().Get("ETag")
	require.NotEmpty(t, etag, "headers = %#v, body = %s", baseline.Header(), baseline.Body.String())

	tests := []struct {
		name    string
		headers http.Header
		status  int
	}{
		{
			name: "If-Match takes precedence over matching If-None-Match",
			headers: http.Header{
				"If-Match":      {`"stale"`},
				"If-None-Match": {etag},
			},
			status: http.StatusPreconditionFailed,
		},
		{
			name: "If-Match takes precedence over If-Unmodified-Since",
			headers: http.Header{
				"If-Match":            {"*"},
				"If-Unmodified-Since": {modified.Add(-time.Hour).Format(http.TimeFormat)},
			},
			status: http.StatusOK,
		},
		{
			name: "If-None-Match uses weak comparison and scans lists",
			headers: http.Header{
				"If-None-Match": {`"other", W/` + etag},
			},
			status: http.StatusNotModified,
		},
		{
			name: "repeated If-None-Match fields combine as a list",
			headers: http.Header{
				"If-None-Match": {`"other"`, "W/" + etag},
			},
			status: http.StatusNotModified,
		},
		{
			name: "If-Modified-Since is ignored when If-None-Match is present",
			headers: http.Header{
				"If-None-Match":     {`"other"`},
				"If-Modified-Since": {modified.Add(time.Hour).Format(http.TimeFormat)},
			},
			status: http.StatusOK,
		},
		{
			name: "If-Modified-Since matches without If-None-Match",
			headers: http.Header{
				"If-Modified-Since": {modified.Add(time.Hour).Format(http.TimeFormat)},
			},
			status: http.StatusNotModified,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/feed.xml", nil)
			request.Header = test.headers.Clone()
			response := httptest.NewRecorder()
			writeXMLDocument(response, request, document, modified, "application/atom+xml")
			require.Equal(t, test.status, response.Code)
		})
	}
}
