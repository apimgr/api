package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/database"
	"github.com/apimgr/api/src/paths"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

func TestCLIBinaryDownloadServesOnlyChecksumVerifiedArtifact(t *testing.T) {
	dir := t.TempDir()
	artifact := []byte("cli release")
	filename := "api-cli-linux-amd64"
	require.NoError(t, os.WriteFile(filepath.Join(dir, filename), artifact, 0600))
	sum := sha256.Sum256(artifact)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "version.txt"), []byte("1.2.3\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sha256.txt"), []byte(hex.EncodeToString(sum[:])+"  "+filename+"\n"), 0600))
	cfg := &config.ServerConfig{}
	cfg.CLI.BinaryDownload.Dir = dir
	router := chi.NewRouter()
	router.Get("/api/v9/cli/binaries/{artifact}", cliBinaryDownloadHandler(cfg))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v9/cli/binaries/"+filename, nil))
	require.Equal(t, 200, rec.Code)
	require.Equal(t, "application/octet-stream", rec.Header().Get("Content-Type"))
	require.Equal(t, string(artifact), rec.Body.String())
}

func TestRFC9110Section8821LastModifiedDoesNotExceedDate(t *testing.T) {
	dir, filename := writeCLIDownloadFixture(t)
	artifactPath := filepath.Join(dir, filename)
	future := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	require.NoError(t, os.Chtimes(artifactPath, future, future))
	httpServer := newCLIDownloadHTTPServer(t, dir, false)
	response, err := httpServer.Client().Get(httpServer.URL + "/api/v9/cli/binaries/" + filename)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, response.Body)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusOK, response.StatusCode)

	date, err := http.ParseTime(response.Header.Get("Date"))
	require.NoError(t, err)
	lastModified, err := http.ParseTime(response.Header.Get("Last-Modified"))
	require.NoError(t, err)
	require.False(t, lastModified.After(date), "Last-Modified must not be later than Date")
}

func TestCLIBinaryDownloadRequiresBearerWhenConfigured(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.CLI.BinaryDownload.RequireAuth = true
	router := chi.NewRouter()
	router.Get("/api/v9/cli/binaries/{artifact}", cliBinaryDownloadHandler(cfg))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v9/cli/binaries/api-cli-linux-amd64", nil))
	require.Equal(t, 401, rec.Code)
	require.Contains(t, rec.Body.String(), "TOKEN_REVOKED")
}

func TestRFC9110Sections932And141And142And1537CLIBinaryRangeRequests(t *testing.T) {
	dir, filename := writeCLIDownloadFixture(t)
	httpServer := newCLIDownloadHTTPServer(t, dir, false)
	url := httpServer.URL + "/api/v9/cli/binaries/" + filename
	client := httpServer.Client()
	databaseConn := database.GetServerDB()
	countUpdateEvents := func() int {
		var count int
		require.NoError(t, databaseConn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM audit_log WHERE event = ?", "cli.update_started").Scan(&count))
		return count
	}
	initialUpdateEvents := countUpdateEvents()

	getResponse, err := client.Get(url)
	require.NoError(t, err)
	getBody, err := io.ReadAll(getResponse.Body)
	require.NoError(t, err)
	require.NoError(t, getResponse.Body.Close())
	require.Equal(t, http.StatusOK, getResponse.StatusCode)
	require.Equal(t, "cli release", string(getBody))

	require.Equal(t, initialUpdateEvents+1, countUpdateEvents(), "GET must record one binary download event")
	headUpdateEvents := countUpdateEvents()
	headRequest, err := http.NewRequest(http.MethodHead, url, nil)
	require.NoError(t, err)
	headResponse, err := client.Do(headRequest)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, headResponse.Body)
	require.NoError(t, err)
	require.NoError(t, headResponse.Body.Close())
	require.Equal(t, getResponse.StatusCode, headResponse.StatusCode)
	require.Equal(t, getResponse.Header.Get("Content-Length"), headResponse.Header.Get("Content-Length"))
	require.Equal(t, getResponse.Header.Get("Content-Disposition"), headResponse.Header.Get("Content-Disposition"))
	require.Empty(t, headResponse.Header.Get("Set-Cookie"))
	require.Equal(t, headUpdateEvents, countUpdateEvents(), "HEAD must not record a binary download event")

	rangedRequest, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	rangedRequest.Header.Set("Range", "bytes=1-3")
	rangedResponse, err := client.Do(rangedRequest)
	require.NoError(t, err)
	rangedBody, err := io.ReadAll(rangedResponse.Body)
	require.NoError(t, err)
	require.NoError(t, rangedResponse.Body.Close())
	require.Equal(t, http.StatusPartialContent, rangedResponse.StatusCode)
	require.Equal(t, "bytes 1-3/11", rangedResponse.Header.Get("Content-Range"))
	require.Equal(t, "li ", string(rangedBody))

	headRangeRequest, err := http.NewRequest(http.MethodHead, url, nil)
	require.NoError(t, err)
	headRangeRequest.Header.Set("Range", "bytes=1-3")
	headRangeResponse, err := client.Do(headRangeRequest)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, headRangeResponse.Body)
	require.NoError(t, err)
	require.NoError(t, headRangeResponse.Body.Close())
	require.Equal(t, http.StatusOK, headRangeResponse.StatusCode)
	require.Empty(t, headRangeResponse.Header.Get("Content-Range"))
	require.Equal(t, getResponse.Header.Get("Content-Length"), headRangeResponse.Header.Get("Content-Length"))

	require.Equal(t, initialUpdateEvents+2, countUpdateEvents(), "only GET requests may record binary download events")
}

func TestRFC9110Section141RFC2046Section51CLIBinaryRangeVariants(t *testing.T) {
	dir, filename := writeCLIDownloadFixture(t)
	httpServer := newCLIDownloadHTTPServer(t, dir, false)
	url := httpServer.URL + "/api/v9/cli/binaries/" + filename

	tests := []struct {
		name           string
		rangeValue     string
		status         int
		contentRange   string
		body           string
		multipartParts []struct {
			contentRange string
			body         string
		}
	}{
		{
			name:         "suffix range",
			rangeValue:   "bytes=-3",
			status:       http.StatusPartialContent,
			contentRange: "bytes 8-10/11",
			body:         "ase",
		},
		{
			name:         "open-ended range",
			rangeValue:   "bytes=8-",
			status:       http.StatusPartialContent,
			contentRange: "bytes 8-10/11",
			body:         "ase",
		},
		{
			name:         "range unit is case-insensitive",
			rangeValue:   "ByTeS=1-3",
			status:       http.StatusPartialContent,
			contentRange: "bytes 1-3/11",
			body:         "li ",
		},
		{
			name:         "oversized first position is safely unsatisfiable",
			rangeValue:   "bytes=9223372036854775808-18446744073709551616",
			status:       http.StatusRequestedRangeNotSatisfiable,
			contentRange: "bytes */11",
		},
		{
			name:         "satisfiable member survives an oversized position",
			rangeValue:   "bytes=9223372036854775808-,1-2",
			status:       http.StatusPartialContent,
			contentRange: "bytes 1-2/11",
			body:         "li",
		},
		{
			name:         "oversized end position is clipped",
			rangeValue:   "bytes=1-18446744073709551616",
			status:       http.StatusPartialContent,
			contentRange: "bytes 1-10/11",
			body:         "li release",
		},
		{
			name:         "oversized suffix length covers the representation",
			rangeValue:   "bytes=-18446744073709551616",
			status:       http.StatusPartialContent,
			contentRange: "bytes 0-10/11",
			body:         "cli release",
		},
		{
			name:         "zero-length suffix is unsatisfiable",
			rangeValue:   "bytes=-0",
			status:       http.StatusRequestedRangeNotSatisfiable,
			contentRange: "bytes */11",
		},
		{
			name:       "multiple ranges",
			rangeValue: "bytes=0-1,8-9",
			status:     http.StatusPartialContent,
			multipartParts: []struct {
				contentRange string
				body         string
			}{
				{contentRange: "bytes 0-1/11", body: "cl"},
				{contentRange: "bytes 8-9/11", body: "as"},
			},
		},
		{
			name:       "malformed range is ignored",
			rangeValue: "bytes=1--3",
			status:     http.StatusOK,
			body:       "cli release",
		},
		{
			name:       "whitespace before the range separator is malformed",
			rangeValue: "bytes =1-2",
			status:     http.StatusOK,
			body:       "cli release",
		},
		{
			name:       "unknown range unit is ignored",
			rangeValue: "widgets=0-1",
			status:     http.StatusOK,
			body:       "cli release",
		},
		{
			name:         "satisfiable member is served when another member is unsatisfiable",
			rangeValue:   "bytes=0-1,20-",
			status:       http.StatusPartialContent,
			contentRange: "bytes 0-1/11",
			body:         "cl",
		},
		{
			name:         "end position is clipped to representation length",
			rangeValue:   "bytes=9-99",
			status:       http.StatusPartialContent,
			contentRange: "bytes 9-10/11",
			body:         "se",
		},
		{
			name:         "unsatisfiable range",
			rangeValue:   "bytes=20-",
			status:       http.StatusRequestedRangeNotSatisfiable,
			contentRange: "bytes */11",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequest(http.MethodGet, url, nil)
			require.NoError(t, err)
			request.Header.Set("Range", test.rangeValue)
			response, err := httpServer.Client().Do(request)
			require.NoError(t, err)
			body, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())

			require.Equal(t, test.status, response.StatusCode)
			if test.contentRange != "" {
				require.Equal(t, test.contentRange, response.Header.Get("Content-Range"))
			}
			if test.body != "" {
				require.Equal(t, test.body, string(body))
			}
			if len(test.multipartParts) > 0 {
				require.Empty(t, response.Header.Get("Content-Range"), "multipart 206 carries Content-Range only within each body part")
				mediaType, parameters, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
				require.NoError(t, err)
				require.Equal(t, "multipart/byteranges", mediaType)
				require.NotEmpty(t, parameters["boundary"])
				reader := multipart.NewReader(bytes.NewReader(body), parameters["boundary"])
				for _, expected := range test.multipartParts {
					part, err := reader.NextPart()
					require.NoError(t, err)
					require.Equal(t, expected.contentRange, part.Header.Get("Content-Range"))
					partBody, err := io.ReadAll(part)
					require.NoError(t, err)
					require.NoError(t, part.Close())
					require.Equal(t, expected.body, string(partBody))
				}
				_, err = reader.NextPart()
				require.ErrorIs(t, err, io.EOF, "multipart response must have a valid closing boundary")
			}
		})
	}
}

func TestRFC9110Sections52And142RepeatedRangeFieldLinesAreCombinedBeforeValidation(t *testing.T) {
	dir, filename := writeCLIDownloadFixture(t)
	httpServer := newCLIDownloadHTTPServer(t, dir, false)
	request, err := http.NewRequest(http.MethodGet, httpServer.URL+"/api/v9/cli/binaries/"+filename, nil)
	require.NoError(t, err)
	request.Header.Add("Range", "bytes=0-1")
	request.Header.Add("Range", "bytes=8-9")

	response, err := httpServer.Client().Do(request)
	require.NoError(t, err)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, "application/octet-stream", response.Header.Get("Content-Type"))
	require.Equal(t, "cli release", string(body), "the combined value repeats the range unit and is invalid, so Range is ignored")
}

func TestRFC9110Sections1315And142CLIBinaryIfRange(t *testing.T) {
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
	etag := initialResponse.Header.Get("ETag")
	require.NotEmpty(t, etag)

	tests := []struct {
		name         string
		rangeValue   string
		ifRange      string
		status       int
		contentRange string
		body         string
	}{
		{
			name:       "date validator ignores range when it cannot be proven strong",
			rangeValue: "bytes=0-1",
			ifRange:    lastModified,
			status:     http.StatusOK,
			body:       "cli release",
		},
		{
			name:         "matching strong entity tag applies range",
			rangeValue:   "bytes=0-1",
			ifRange:      etag,
			status:       http.StatusPartialContent,
			contentRange: "bytes 0-1/11",
			body:         "cl",
		},
		{
			name:       "weak entity tag ignores range",
			rangeValue: "bytes=0-1",
			ifRange:    "W/" + etag,
			status:     http.StatusOK,
			body:       "cli release",
		},
		{
			name:       "mismatching date ignores range",
			rangeValue: "bytes=0-1",
			ifRange:    "Sun, 06 Nov 1994 08:49:37 GMT",
			status:     http.StatusOK,
			body:       "cli release",
		},
		{
			name:    "If-Range without Range is ignored",
			ifRange: lastModified,
			status:  http.StatusOK,
			body:    "cli release",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequest(http.MethodGet, url, nil)
			require.NoError(t, err)
			if test.rangeValue != "" {
				request.Header.Set("Range", test.rangeValue)
			}
			request.Header.Set("If-Range", test.ifRange)
			response, err := client.Do(request)
			require.NoError(t, err)
			body, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())

			require.Equal(t, test.status, response.StatusCode)
			if test.contentRange != "" {
				require.Equal(t, test.contentRange, response.Header.Get("Content-Range"))
			}
			require.Equal(t, test.body, string(body))
		})
	}
}

func TestRFC9110Sections52And1315RepeatedIfRangeFieldLinesAreCombined(t *testing.T) {
	dir, filename := writeCLIDownloadFixture(t)
	httpServer := newCLIDownloadHTTPServer(t, dir, false)
	url := httpServer.URL + "/api/v9/cli/binaries/" + filename
	client := httpServer.Client()

	initialResponse, err := client.Get(url)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, initialResponse.Body)
	require.NoError(t, err)
	require.NoError(t, initialResponse.Body.Close())
	etag := initialResponse.Header.Get("ETag")
	require.NotEmpty(t, etag)

	request, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	request.Header.Set("Range", "bytes=0-1")
	request.Header.Add("If-Range", etag)
	request.Header.Add("If-Range", etag)
	response, err := client.Do(request)
	require.NoError(t, err)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, "cli release", string(body), "a combined If-Range value is not a single validator, so Range is ignored")
}

func TestRFC9110Sections52And1311Through1314RepeatedConditionalFieldsAreCombined(t *testing.T) {
	dir, filename := writeCLIDownloadFixture(t)
	httpServer := newCLIDownloadHTTPServer(t, dir, false)
	url := httpServer.URL + "/api/v9/cli/binaries/" + filename
	client := httpServer.Client()

	initialResponse, err := client.Get(url)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, initialResponse.Body)
	require.NoError(t, err)
	require.NoError(t, initialResponse.Body.Close())
	etag := initialResponse.Header.Get("ETag")
	require.NotEmpty(t, etag)
	lastModified, err := time.Parse(http.TimeFormat, initialResponse.Header.Get("Last-Modified"))
	require.NoError(t, err)

	tests := []struct {
		name   string
		fields [][2]string
		status int
		body   string
	}{
		{
			name:   "If-Match values are combined as a list",
			fields: [][2]string{{"If-Match", `"stale"`}, {"If-Match", etag}},
			status: http.StatusPartialContent,
			body:   "cl",
		},
		{
			name:   "If-None-Match values are combined as a list",
			fields: [][2]string{{"If-None-Match", `"stale"`}, {"If-None-Match", etag}},
			status: http.StatusNotModified,
		},
		{
			name: "If-Unmodified-Since values combine to an invalid date",
			fields: [][2]string{
				{"If-Unmodified-Since", lastModified.Add(-time.Hour).Format(http.TimeFormat)},
				{"If-Unmodified-Since", lastModified.Add(time.Hour).Format(http.TimeFormat)},
			},
			status: http.StatusPartialContent,
			body:   "cl",
		},
		{
			name: "If-Modified-Since values combine to an invalid date",
			fields: [][2]string{
				{"If-Modified-Since", lastModified.Add(time.Hour).Format(http.TimeFormat)},
				{"If-Modified-Since", lastModified.Add(-time.Hour).Format(http.TimeFormat)},
			},
			status: http.StatusPartialContent,
			body:   "cl",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequest(http.MethodGet, url, nil)
			require.NoError(t, err)
			request.Header.Set("Range", "bytes=0-1")
			for _, field := range test.fields {
				request.Header.Add(field[0], field[1])
			}
			response, err := client.Do(request)
			require.NoError(t, err)
			body, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			require.Equal(t, test.status, response.StatusCode)
			require.Equal(t, test.body, string(body))
		})
	}
}

func TestRFC9110Sections1322And142PreconditionsTakePrecedenceOverRange(t *testing.T) {
	dir, filename := writeCLIDownloadFixture(t)
	httpServer := newCLIDownloadHTTPServer(t, dir, false)
	url := httpServer.URL + "/api/v9/cli/binaries/" + filename
	client := httpServer.Client()

	initialResponse, err := client.Get(url)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, initialResponse.Body)
	require.NoError(t, err)
	require.NoError(t, initialResponse.Body.Close())
	etag := initialResponse.Header.Get("ETag")
	require.NotEmpty(t, etag)

	tests := []struct {
		name         string
		header       string
		value        string
		status       int
		contentRange string
		body         string
	}{
		{name: "matching If-None-Match returns not modified before range", header: "If-None-Match", value: etag, status: http.StatusNotModified},
		{name: "failed If-Match returns precondition failed before range", header: "If-Match", value: `"stale"`, status: http.StatusPreconditionFailed},
		{name: "failed If-Unmodified-Since returns precondition failed before range", header: "If-Unmodified-Since", value: time.Now().Add(-24 * time.Hour).Format(http.TimeFormat), status: http.StatusPreconditionFailed},
		{name: "matching If-Modified-Since returns not modified before range", header: "If-Modified-Since", value: time.Now().Add(24 * time.Hour).Format(http.TimeFormat), status: http.StatusNotModified},
		{name: "matching If-Match allows range", header: "If-Match", value: etag, status: http.StatusPartialContent, contentRange: "bytes 0-1/11", body: "cl"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequest(http.MethodGet, url, nil)
			require.NoError(t, err)
			request.Header.Set("Range", "bytes=0-1")
			request.Header.Set(test.header, test.value)
			response, err := client.Do(request)
			require.NoError(t, err)
			body, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())

			require.Equal(t, test.status, response.StatusCode)
			require.Equal(t, test.contentRange, response.Header.Get("Content-Range"))
			require.Equal(t, test.body, string(body))
			if test.status == http.StatusNotModified {
				date := response.Header.Get("Date")
				require.NotEmpty(t, date, "304 origin responses with an available clock must include Date")
				_, err = time.Parse(http.TimeFormat, date)
				require.NoError(t, err, "Date must use the HTTP-date format")
			}
		})
	}
}

func TestRFC9110Section932HEADInvalidCLITokenDoesNotAudit(t *testing.T) {
	dir, filename := writeCLIDownloadFixture(t)
	httpServer := newCLIDownloadHTTPServer(t, dir, true)
	client := httpServer.Client()
	url := httpServer.URL + "/api/v9/cli/binaries/" + filename

	getRequest, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	getRequest.Header.Set("Authorization", "Bearer invalid-token")
	getRequest.Header.Set("User-Agent", paths.ProjectName+"-cli/1.0")
	getResponse, err := client.Do(getRequest)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, getResponse.Body)
	require.NoError(t, err)
	require.NoError(t, getResponse.Body.Close())
	require.Equal(t, http.StatusUnauthorized, getResponse.StatusCode)
	require.Equal(t, `Bearer realm="`+paths.ProjectName+`", error="invalid_token"`, getResponse.Header.Get("WWW-Authenticate"))

	databaseConn := database.GetServerDB()
	var eventsBefore int
	require.NoError(t, databaseConn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM audit_log WHERE event = ?", "cli.token_revoked_detected").Scan(&eventsBefore))
	require.Equal(t, 1, eventsBefore)

	headRequest, err := http.NewRequest(http.MethodHead, url, nil)
	require.NoError(t, err)
	headRequest.Header = getRequest.Header.Clone()
	headResponse, err := client.Do(headRequest)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, headResponse.Body)
	require.NoError(t, err)
	require.NoError(t, headResponse.Body.Close())
	require.Equal(t, getResponse.StatusCode, headResponse.StatusCode)

	var eventsAfter int
	require.NoError(t, databaseConn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM audit_log WHERE event = ?", "cli.token_revoked_detected").Scan(&eventsAfter))
	require.Equal(t, eventsBefore, eventsAfter, "HEAD must not create a revoked-token audit event")
}

func TestRFC9110Section932HEADCLIDownloadDoesNotRecordOwnerUsage(t *testing.T) {
	dir, filename := writeCLIDownloadFixture(t)
	cfg := newTestConfig(t)
	httpServer := newCLIDownloadHTTPServerWithConfig(t, cfg, dir, true)
	client := httpServer.Client()
	url := httpServer.URL + "/api/v9/cli/binaries/" + filename
	token, credential, err := database.IssueOwnerToken(t.Context(), database.GetServerDB(), make([]byte, 32))
	require.NoError(t, err)

	headRequest, err := http.NewRequest(http.MethodHead, url, nil)
	require.NoError(t, err)
	headRequest.Header.Set("Authorization", "Bearer "+token)
	headResponse, err := client.Do(headRequest)
	require.NoError(t, err)
	bodyLength, err := io.Copy(io.Discard, headResponse.Body)
	require.NoError(t, err)
	require.NoError(t, headResponse.Body.Close())
	require.Zero(t, bodyLength)
	require.Equal(t, http.StatusOK, headResponse.StatusCode)

	require.NoError(t, database.Close())
	require.NoError(t, database.InitDatabase(cfg.Server.Database, paths.DataDir()))
	tokensAfterHead, err := database.ListOwnerTokens(t.Context(), database.GetServerDB(), credential.OwnerID)
	require.NoError(t, err)
	require.Len(t, tokensAfterHead, 1)
	require.Nil(t, tokensAfterHead[0].LastUsed, "HEAD must not update authenticated CLI owner-token usage")

	getRequest, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	getRequest.Header.Set("Authorization", "Bearer "+token)
	getResponse, err := client.Do(getRequest)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, getResponse.Body)
	require.NoError(t, err)
	require.NoError(t, getResponse.Body.Close())
	require.Equal(t, headResponse.StatusCode, getResponse.StatusCode)
	for _, header := range []string{"Content-Type", "Content-Length", "Content-Disposition"} {
		require.Equal(t, getResponse.Header.Get(header), headResponse.Header.Get(header), header)
	}
}

func writeCLIDownloadFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	filename := paths.ProjectName + "-cli-linux-amd64"
	artifact := []byte("cli release")
	sum := sha256.Sum256(artifact)
	require.NoError(t, os.WriteFile(filepath.Join(dir, filename), artifact, 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "version.txt"), []byte("1.2.3\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sha256.txt"), []byte(hex.EncodeToString(sum[:])+"  "+filename+"\n"), 0600))
	return dir, filename
}

func newCLIDownloadHTTPServer(t *testing.T, dir string, requireAuth bool) *httptest.Server {
	t.Helper()
	cfg := newTestConfig(t)
	return newCLIDownloadHTTPServerWithConfig(t, cfg, dir, requireAuth)
}

func newCLIDownloadHTTPServerWithConfig(t *testing.T, cfg *config.ServerConfig, dir string, requireAuth bool) *httptest.Server {
	t.Helper()
	cfg.CLI.BinaryDownload.Dir = dir
	cfg.CLI.BinaryDownload.RequireAuth = requireAuth
	require.NoError(t, database.InitDatabase(cfg.Server.Database, paths.DataDir()))
	t.Cleanup(func() { require.NoError(t, database.Close()) })
	require.NoError(t, database.EnsureAppSecrets(t.Context()))
	router := chi.NewRouter()
	router.Get("/api/v9/cli/binaries/{artifact}", cliBinaryDownloadHandler(cfg))
	httpServer := httptest.NewServer(headAwareRouter{Mux: router})
	t.Cleanup(httpServer.Close)
	return httpServer
}
