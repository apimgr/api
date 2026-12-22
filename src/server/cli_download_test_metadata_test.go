package server

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRFC9110Sections932And15372PartialResponseRetainsRepresentationMetadata(t *testing.T) {
	dir, filename := writeCLIDownloadFixture(t)
	httpServer := newCLIDownloadHTTPServer(t, dir, false)
	url := httpServer.URL + "/api/v9/cli/binaries/" + filename

	fullResponse, err := httpServer.Client().Get(url)
	require.NoError(t, err)
	require.NoError(t, fullResponse.Body.Close())
	require.Equal(t, http.StatusOK, fullResponse.StatusCode)
	require.NotEmpty(t, fullResponse.Header.Get("Date"))
	require.NotEmpty(t, fullResponse.Header.Get("ETag"))

	request, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	request.Header.Set("Range", "bytes=0-1")
	partialResponse, err := httpServer.Client().Do(request)
	require.NoError(t, err)
	require.NoError(t, partialResponse.Body.Close())
	require.Equal(t, http.StatusPartialContent, partialResponse.StatusCode)
	require.NotEmpty(t, partialResponse.Header.Get("Date"))

	for _, field := range []string{"Cache-Control", "ETag", "Expires", "Content-Location", "Vary"} {
		if values := fullResponse.Header.Values(field); len(values) > 0 {
			require.Equal(t, values, partialResponse.Header.Values(field), field)
		}
	}
}
