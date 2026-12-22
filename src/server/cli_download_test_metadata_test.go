package server

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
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

func TestRFC9110Sections932And1315IfRangeDateRequiresStrongValidator(t *testing.T) {
	dir, filename := writeCLIDownloadFixture(t)
	httpServer := newCLIDownloadHTTPServer(t, dir, false)
	url := httpServer.URL + "/api/v9/cli/binaries/" + filename
	client := httpServer.Client()

	initialResponse, err := client.Get(url)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, initialResponse.Body)
	require.NoError(t, err)
	require.NoError(t, initialResponse.Body.Close())
	require.Equal(t, http.StatusOK, initialResponse.StatusCode)
	lastModified := initialResponse.Header.Get("Last-Modified")
	require.NotEmpty(t, lastModified)

	artifactPath := filepath.Join(dir, filename)
	info, err := os.Stat(artifactPath)
	require.NoError(t, err)
	updatedBody := []byte("updated CLI release")
	require.NoError(t, os.WriteFile(artifactPath, updatedBody, 0o600))
	require.NoError(t, os.Chtimes(artifactPath, info.ModTime(), info.ModTime()))
	checksum := sha256.Sum256(updatedBody)
	checksumsPath := filepath.Join(dir, "sha256.txt")
	checksums := hex.EncodeToString(checksum[:]) + "  " + filename + "\n"
	require.NoError(t, os.WriteFile(checksumsPath, []byte(checksums), 0o600))

	request, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	request.Header.Set("Range", "bytes=0-1")
	request.Header.Set("If-Range", lastModified)
	response, err := client.Do(request)
	require.NoError(t, err)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())

	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Empty(t, response.Header.Get("Content-Range"))
	require.Equal(t, string(updatedBody), string(body))
}
