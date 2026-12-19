package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRFC9110Section1322ConditionalDateUsesHTTPSecondPrecision(t *testing.T) {
	modified := time.Date(2026, time.December, 19, 12, 0, 0, 500_000_000, time.UTC)
	emittedDate := modified.Truncate(time.Second).Format(http.TimeFormat)

	unmodified := httptest.NewRequest(http.MethodGet, "/feed.xml", nil)
	unmodified.Header.Set("If-Unmodified-Since", emittedDate)
	require.Zero(t, httpConditionalStatus(unmodified, `"tag"`, modified), "HTTP dates do not carry subsecond precision")

	modifiedSince := httptest.NewRequest(http.MethodGet, "/feed.xml", nil)
	modifiedSince.Header.Set("If-Modified-Since", emittedDate)
	require.Equal(t, http.StatusNotModified, httpConditionalStatus(modifiedSince, `"tag"`, modified))
}
