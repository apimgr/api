package server

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/stretchr/testify/require"
)

func TestRFC9110Sections84And1253ResponseContentCodingNegotiation(t *testing.T) {
	httpServer := httptest.NewServer(newRFCProtocolTestHandler(t))
	t.Cleanup(httpServer.Close)
	tests := []struct {
		name            string
		acceptEncodings []string
		wantEncoding    string
		wantStatus      int
	}{
		{name: "gzip explicitly unacceptable", acceptEncodings: []string{"gzip;q=0"}},
		{name: "Brotli accepted", acceptEncodings: []string{"br"}, wantEncoding: "br"},
		{name: "gzip accepted", acceptEncodings: []string{"gzip"}, wantEncoding: "gzip"},
		{name: "identity selected", acceptEncodings: []string{"identity"}},
		{name: "unsupported coding falls back to identity", acceptEncodings: []string{"zstd"}},
		{name: "unsupported coding with identity forbidden returns not acceptable", acceptEncodings: []string{"zstd, identity;q=0"}, wantStatus: http.StatusNotAcceptable},
		{name: "malformed coding parameter does not block Brotli", acceptEncodings: []string{"gzip;level=9, br"}, wantEncoding: "br"},
		{name: "malformed member does not block gzip", acceptEncodings: []string{"not a coding, gzip"}, wantEncoding: "gzip"},
		{name: "duplicate quality parameter invalidates a coding", acceptEncodings: []string{"gzip;q=0.8;q=0.1"}},
		{name: "negative quality invalidates a coding", acceptEncodings: []string{"gzip;q=-0.1"}},
		{name: "exponent quality invalidates a coding", acceptEncodings: []string{"gzip;q=0.5e0"}},
		{name: "non-numeric quality does not block Brotli", acceptEncodings: []string{"gzip;q=high, br"}, wantEncoding: "br"},
		{name: "invalid quality member does not block later coding", acceptEncodings: []string{"gzip;q=2, br;q=0.5"}, wantEncoding: "br"},
		{name: "empty list member does not block Brotli", acceptEncodings: []string{"gzip,,br"}, wantEncoding: "br"},
		{name: "higher Brotli quality wins across fields", acceptEncodings: []string{"gzip;q=0.5", "br;q=0.8"}, wantEncoding: "br"},
		{name: "higher gzip quality wins", acceptEncodings: []string{"br;q=0.5, gzip;q=0.8"}, wantEncoding: "gzip"},
		{name: "wildcard does not override explicit gzip rejection", acceptEncodings: []string{"gzip;q=0, *;q=1"}, wantEncoding: "br"},
		{name: "malformed quality value is ignored", acceptEncodings: []string{"gzip;q=1.0000"}},
		{name: "identity and all supported codings unacceptable", acceptEncodings: []string{"identity;q=0, gzip;q=0, br;q=0"}, wantStatus: http.StatusNotAcceptable},
		{name: "zero wildcard excludes identity and supported codings", acceptEncodings: []string{"*;q=0"}, wantStatus: http.StatusNotAcceptable},
		{name: "identity forbidden with Brotli accepted", acceptEncodings: []string{"identity;q=0, br"}, wantEncoding: "br"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequest(http.MethodGet, httpServer.URL+"/api/v1/server/healthz", nil)
			require.NoError(t, err)
			request.Header.Set("Accept", "application/json")
			for _, encoding := range test.acceptEncodings {
				request.Header.Add("Accept-Encoding", encoding)
			}
			response, err := httpServer.Client().Do(request)
			require.NoError(t, err)
			defer func() { require.NoError(t, response.Body.Close()) }()

			wantStatus := test.wantStatus
			if wantStatus == 0 {
				wantStatus = http.StatusOK
			}
			require.Equal(t, wantStatus, response.StatusCode)
			require.Equal(t, test.wantEncoding, response.Header.Get("Content-Encoding"))
			vary := strings.ToLower(strings.Join(response.Header.Values("Vary"), ","))
			require.Contains(t, vary, "accept-encoding")
			body, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			if response.StatusCode == http.StatusNotAcceptable {
				require.Empty(t, body)
				return
			}
			var decodedBody []byte
			switch test.wantEncoding {
			case "gzip":
				reader, err := gzip.NewReader(bytes.NewReader(body))
				require.NoError(t, err)
				decodedBody, err = io.ReadAll(reader)
				require.NoError(t, err)
				require.NoError(t, reader.Close())
			case "br":
				decodedBody, err = io.ReadAll(brotli.NewReader(bytes.NewReader(body)))
				require.NoError(t, err)
			default:
				decodedBody = body
			}
			require.True(t, json.Valid(decodedBody), "decoded API health response must remain valid JSON")
		})
	}
}

func TestRFC9110Section1253IdentityForbiddenRejectsUncompressibleResponse(t *testing.T) {
	handler := responseCompressionMiddleware(5, "text/plain")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)

	request, err := http.NewRequest(http.MethodGet, httpServer.URL, nil)
	require.NoError(t, err)
	request.Header.Set("Accept-Encoding", "identity;q=0, gzip")
	response, err := httpServer.Client().Do(request)
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusNotAcceptable, response.StatusCode)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Empty(t, body)
}

func TestRFC9110Section1253AcceptEncodingQValueParsing(t *testing.T) {
	tests := []struct {
		value       string
		wantQuality int
		wantValid   bool
	}{
		{value: "0", wantQuality: 0, wantValid: true},
		{value: "0.5", wantQuality: 500, wantValid: true},
		{value: "0.55", wantQuality: 550, wantValid: true},
		{value: "0.555", wantQuality: 555, wantValid: true},
		{value: "1", wantQuality: 1000, wantValid: true},
		{value: "1.", wantQuality: 1000, wantValid: true},
		{value: "1.0", wantQuality: 1000, wantValid: true},
		{value: "1.000", wantQuality: 1000, wantValid: true},
		{value: "2", wantValid: false},
		{value: "1.001", wantValid: false},
		{value: "1.0000", wantValid: false},
		{value: "0.0000", wantValid: false},
		{value: ".5", wantValid: false},
		{value: "-0.1", wantValid: false},
		{value: "0.5e0", wantValid: false},
		{value: "high", wantValid: false},
		{value: "0.", wantQuality: 0, wantValid: true},
	}
	for _, test := range tests {
		t.Run(test.value, func(t *testing.T) {
			quality, valid := parseAcceptEncodingQuality(test.value)
			require.Equal(t, test.wantValid, valid)
			if valid {
				require.Equal(t, test.wantQuality, quality)
			}
		})
	}
}
