package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/apimgr/api/src/config"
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
			name: "If-Unmodified-Since failure takes precedence over If-None-Match",
			headers: http.Header{
				"If-Unmodified-Since": {modified.Add(-time.Hour).Format(http.TimeFormat)},
				"If-None-Match":       {etag},
			},
			status: http.StatusPreconditionFailed,
		},
		{
			name: "successful If-Match still evaluates matching If-None-Match",
			headers: http.Header{
				"If-Match":      {etag},
				"If-None-Match": {etag},
			},
			status: http.StatusNotModified,
		},
		{
			name: "If-None-Match uses weak comparison and scans lists",
			headers: http.Header{
				"If-None-Match": {`"other", W/` + etag},
			},
			status: http.StatusNotModified,
		},
		{
			name: "If-None-Match wildcard matches the existing representation",
			headers: http.Header{
				"If-None-Match": {"*"},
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
		{
			name: "stale If-Modified-Since returns the representation",
			headers: http.Header{
				"If-Modified-Since": {modified.Add(-time.Hour).Format(http.TimeFormat)},
			},
			status: http.StatusOK,
		},
		{
			name: "invalid If-Modified-Since is ignored",
			headers: http.Header{
				"If-Modified-Since": {"not an HTTP date"},
			},
			status: http.StatusOK,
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

func TestRFC9110Section1313IfModifiedSinceIgnoredForMethodsOtherThanGetAndHead(t *testing.T) {
	modified := time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	document := atomDocument{
		XMLNS:   "http://www.w3.org/2005/Atom",
		Title:   "fixed feed",
		ID:      "https://example.test/feed.xml",
		Updated: modified.Format(time.RFC3339),
	}
	tests := []struct {
		method string
		status int
	}{
		{method: http.MethodGet, status: http.StatusNotModified},
		{method: http.MethodHead, status: http.StatusNotModified},
		{method: http.MethodPost, status: http.StatusOK},
		{method: http.MethodPut, status: http.StatusOK},
		{method: http.MethodPatch, status: http.StatusOK},
		{method: http.MethodDelete, status: http.StatusOK},
		{method: http.MethodOptions, status: http.StatusOK},
	}

	for _, test := range tests {
		t.Run(test.method, func(t *testing.T) {
			request := httptest.NewRequest(test.method, "/feed.xml", nil)
			request.Header.Set("If-Modified-Since", modified.Add(time.Hour).Format(http.TimeFormat))
			response := httptest.NewRecorder()
			writeXMLDocument(response, request, document, modified, "application/atom+xml")
			require.Equal(t, test.status, response.Code)
		})
	}
}

func TestRFC9110Section1315IfRangeIgnoredForResourceWithoutRangeSupport(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := config.DefaultConfig()
	cfg.Server.Port = ""
	handler := feedHandler(cfg, false)
	request := httptest.NewRequest(http.MethodGet, "/feed.xml", nil)
	request.Host = "site.example"
	request.Header.Set("Range", "bytes=0-1")
	request.Header.Set("If-Range", `"stale"`)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code)
	require.Empty(t, response.Header().Get("Content-Range"))
	require.Greater(t, response.Body.Len(), 2, "the complete feed representation is returned")
}

func TestRFC9110Section1312IfNoneMatchUsesPreconditionFailedForUnsafeMethods(t *testing.T) {
	modified := time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	entityTag := `"current"`
	tests := []struct {
		name   string
		method string
		value  string
		status int
	}{
		{name: "GET returns not modified", method: http.MethodGet, value: entityTag, status: http.StatusNotModified},
		{name: "HEAD returns not modified", method: http.MethodHead, value: `W/"current"`, status: http.StatusNotModified},
		{name: "POST returns precondition failed", method: http.MethodPost, value: entityTag, status: http.StatusPreconditionFailed},
		{name: "POST wildcard returns precondition failed for existing resource", method: http.MethodPost, value: "*", status: http.StatusPreconditionFailed},
		{name: "PUT weakly matches and returns precondition failed", method: http.MethodPut, value: `W/"current"`, status: http.StatusPreconditionFailed},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, "/resource", nil)
			request.Header.Set("If-None-Match", test.value)
			require.Equal(t, test.status, httpConditionalStatus(request, entityTag, modified))
		})
	}
}

func TestRFC9110Section1311IfMatchUsesStrongComparisonAndTagLists(t *testing.T) {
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
	require.NotEmpty(t, etag)

	tests := []struct {
		name   string
		values []string
		status int
	}{
		{name: "strong exact match", values: []string{etag}, status: http.StatusOK},
		{name: "match in comma-separated list", values: []string{`"stale", ` + etag}, status: http.StatusOK},
		{name: "match across repeated fields", values: []string{`"stale"`, etag}, status: http.StatusOK},
		{name: "weak tag does not match strongly", values: []string{"W/" + etag}, status: http.StatusPreconditionFailed},
		{name: "wildcard matches an existing representation", values: []string{"*"}, status: http.StatusOK},
		{name: "wildcard cannot be combined with an entity-tag list", values: []string{"*, " + etag}, status: http.StatusPreconditionFailed},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/feed.xml", nil)
			for _, value := range test.values {
				request.Header.Add("If-Match", value)
			}
			response := httptest.NewRecorder()
			writeXMLDocument(response, request, document, modified, "application/atom+xml")
			require.Equal(t, test.status, response.Code)
			if test.status == http.StatusPreconditionFailed {
				require.Empty(t, response.Body.String())
			}
		})
	}
}

func TestRFC9110Sections5612And8832And1311And1312EntityTagsAllowOpaqueCommas(t *testing.T) {
	modified := time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	entityTag := `"opaque,tag"`
	tests := []struct {
		name   string
		method string
		header string
		value  string
		status int
	}{
		{name: "If-Match compares comma in opaque tag strongly", method: http.MethodGet, header: "If-Match", value: entityTag, status: 0},
		{name: "If-Match finds comma tag inside list", method: http.MethodGet, header: "If-Match", value: `"other",` + entityTag, status: 0},
		{name: "If-Match tolerates empty list members", method: http.MethodGet, header: "If-Match", value: `,,` + entityTag + `,,,`, status: 0},
		{name: "If-Match retains strong comparison", method: http.MethodGet, header: "If-Match", value: `W/` + entityTag, status: http.StatusPreconditionFailed},
		{name: "If-None-Match compares comma tag weakly", method: http.MethodGet, header: "If-None-Match", value: `W/` + entityTag, status: http.StatusNotModified},
		{name: "If-None-Match finds comma tag inside list", method: http.MethodGet, header: "If-None-Match", value: `"other",` + entityTag, status: http.StatusNotModified},
		{name: "If-None-Match tolerates empty list members", method: http.MethodGet, header: "If-None-Match", value: `,,` + entityTag + `,,,`, status: http.StatusNotModified},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, "/resource", nil)
			request.Header.Set(test.header, test.value)
			require.Equal(t, test.status, httpConditionalStatus(request, entityTag, modified))
		})
	}
}

func TestRFC9110Section1314IfUnmodifiedSincePreconditionFailure(t *testing.T) {
	modified := time.Date(2026, time.December, 19, 12, 0, 0, 500_000_000, time.UTC)
	document := atomDocument{
		XMLNS:   "http://www.w3.org/2005/Atom",
		Title:   "fixed feed",
		ID:      "https://example.test/feed.xml",
		Updated: modified.Format(time.RFC3339),
	}
	tests := []struct {
		name   string
		value  string
		status int
	}{
		{name: "older date fails", value: modified.Add(-time.Second).Format(http.TimeFormat), status: http.StatusPreconditionFailed},
		{name: "equal HTTP second succeeds", value: modified.Truncate(time.Second).Format(http.TimeFormat), status: http.StatusOK},
		{name: "future date succeeds", value: modified.Add(time.Hour).Format(http.TimeFormat), status: http.StatusOK},
		{name: "invalid date is ignored", value: "not an HTTP date", status: http.StatusOK},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/feed.xml", nil)
			request.Header.Set("If-Unmodified-Since", test.value)
			response := httptest.NewRecorder()
			writeXMLDocument(response, request, document, modified, "application/atom+xml")
			require.Equal(t, test.status, response.Code)
			if test.status == http.StatusPreconditionFailed {
				require.Empty(t, response.Body.String())
			}
		})
	}
}

func TestRFC9110Section1314IfUnmodifiedSinceAppliesToMutationMethods(t *testing.T) {
	modified := time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		for _, test := range []struct {
			name   string
			value  time.Time
			status int
		}{
			{name: "stale date rejects mutation", value: modified.Add(-time.Second), status: http.StatusPreconditionFailed},
			{name: "future date allows mutation", value: modified.Add(time.Hour), status: 0},
		} {
			t.Run(method+"/"+test.name, func(t *testing.T) {
				request := httptest.NewRequest(method, "/resource", nil)
				request.Header.Set("If-Unmodified-Since", test.value.Format(http.TimeFormat))
				require.Equal(t, test.status, httpConditionalStatus(request, `"resource-v1"`, modified))
			})
		}
	}
}
