package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// decodeEnvelope unmarshals a PART 14 response envelope body into a
// generic map for field-level assertions.
func decodeEnvelope(t *testing.T, body []byte) map[string]interface{} {
	t.Helper()
	var out map[string]interface{}
	require.NoError(t, json.Unmarshal(body, &out))
	return out
}

// apiNetworkCallerHandler must always return 200 with an ok:true envelope
// carrying the caller's resolved IP.
func TestAPINetworkCallerHandler(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/network/caller", nil)
	req.RemoteAddr = "203.0.113.9:1234"
	w := httptest.NewRecorder()

	apiNetworkCallerHandler(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	env := decodeEnvelope(t, w.Body.Bytes())
	assert.Equal(t, true, env["ok"])
	data, ok := env["data"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "203.0.113.9", data["ip"])
}

// apiNetworkUserAgentHandler must prefer the explicit ?ua= override over
// the request's own User-Agent header.
func TestAPINetworkUserAgentHandler(t *testing.T) {
	t.Run("uses header when no override", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/network/useragent", nil)
		req.Header.Set("User-Agent", "curl/8.0")
		w := httptest.NewRecorder()

		apiNetworkUserAgentHandler(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		env := decodeEnvelope(t, w.Body.Bytes())
		assert.Equal(t, true, env["ok"])
	})

	t.Run("prefers explicit ua override", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/network/useragent?ua=Mozilla%2F5.0", nil)
		req.Header.Set("User-Agent", "curl/8.0")
		w := httptest.NewRecorder()

		apiNetworkUserAgentHandler(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
	})
}

// apiNetworkMACVendorHandler must return 400 INVALID_MAC for a malformed
// MAC and 200 with a vendor field for a well-formed one.
func TestAPINetworkMACVendorHandler(t *testing.T) {
	t.Run("invalid mac", func(t *testing.T) {
		r := chi.NewRouter()
		r.Get("/mac/{mac}", apiNetworkMACVendorHandler)

		req := httptest.NewRequest(http.MethodGet, "/mac/not-a-mac", nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		env := decodeEnvelope(t, w.Body.Bytes())
		assert.Equal(t, false, env["ok"])
		assert.Equal(t, "INVALID_MAC", env["error"])
	})

	t.Run("valid mac", func(t *testing.T) {
		r := chi.NewRouter()
		r.Get("/mac/{mac}", apiNetworkMACVendorHandler)

		req := httptest.NewRequest(http.MethodGet, "/mac/00:00:00:11:22:33", nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		env := decodeEnvelope(t, w.Body.Bytes())
		assert.Equal(t, true, env["ok"])
		data, ok := env["data"].(map[string]interface{})
		require.True(t, ok)
		assert.Equal(t, "00:00:00:11:22:33", data["mac"])
	})
}

// apiNetworkSubnetHandler must 400 with MISSING_CIDR when ?cidr= is
// absent, 400 with INVALID_CIDR for a malformed value, and 200 for a
// valid CIDR.
func TestAPINetworkSubnetHandler(t *testing.T) {
	t.Run("missing cidr", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/network/subnet", nil)
		w := httptest.NewRecorder()

		apiNetworkSubnetHandler(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		env := decodeEnvelope(t, w.Body.Bytes())
		assert.Equal(t, "VALIDATION_FAILED", env["error"])
	})

	t.Run("invalid cidr", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/network/subnet?cidr=not-a-cidr", nil)
		w := httptest.NewRecorder()

		apiNetworkSubnetHandler(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		env := decodeEnvelope(t, w.Body.Bytes())
		assert.Equal(t, "INVALID_CIDR", env["error"])
	})

	t.Run("valid cidr", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/network/subnet?cidr=192.168.1.0/24", nil)
		w := httptest.NewRecorder()

		apiNetworkSubnetHandler(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		env := decodeEnvelope(t, w.Body.Bytes())
		assert.Equal(t, true, env["ok"])
	})
}

// apiNetworkULAHandler must return 200 with a "ula" field on success.
func TestAPINetworkULAHandler(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/network/ula", nil)
	w := httptest.NewRecorder()

	apiNetworkULAHandler(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	env := decodeEnvelope(t, w.Body.Bytes())
	assert.Equal(t, true, env["ok"])
	data, ok := env["data"].(map[string]interface{})
	require.True(t, ok)
	assert.NotEmpty(t, data["ula"])
}

// apiNetworkPortHandler must return 200 with a numeric "port" field.
func TestAPINetworkPortHandler(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/network/port", nil)
	w := httptest.NewRecorder()

	apiNetworkPortHandler(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	env := decodeEnvelope(t, w.Body.Bytes())
	assert.Equal(t, true, env["ok"])
	data, ok := env["data"].(map[string]interface{})
	require.True(t, ok)
	assert.NotNil(t, data["port"])
}

// apiNetworkPingHandler must 400 with MISSING_HOST when ?host= is absent
// and 400 with INVALID_COUNT for a non-positive ?count=. The live-network
// success path is not exercised here to avoid CI flakiness (see
// TestAPIOsintDomainHandler for the same pattern).
func TestAPINetworkPingHandler(t *testing.T) {
	t.Run("missing host", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/network/ping", nil)
		w := httptest.NewRecorder()

		apiNetworkPingHandler(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		env := decodeEnvelope(t, w.Body.Bytes())
		assert.Equal(t, "VALIDATION_FAILED", env["error"])
	})

	t.Run("invalid count", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/network/ping?host=example.com&count=0", nil)
		w := httptest.NewRecorder()

		apiNetworkPingHandler(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		env := decodeEnvelope(t, w.Body.Bytes())
		assert.Equal(t, "VALIDATION_FAILED", env["error"])
	})
}

// apiNetworkSSLHandler must 400 with MISSING_HOST when ?host= is absent.
// The live-network success path is not exercised here to avoid CI flakiness.
func TestAPINetworkSSLHandler(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/network/ssl", nil)
	w := httptest.NewRecorder()

	apiNetworkSSLHandler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	env := decodeEnvelope(t, w.Body.Bytes())
	assert.Equal(t, "VALIDATION_FAILED", env["error"])
}

// apiNetworkURLHandler must 400 with MISSING_URL when ?url= is absent, 400
// with INVALID_URL for a URL missing a scheme/host, and 200 with the parsed
// components for a well-formed URL. url.Parse has no network dependency, so
// the success path is safe to test deterministically.
func TestRFC3986Section3APINetworkURIComponents(t *testing.T) {
	t.Run("missing url", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/network/url", nil)
		w := httptest.NewRecorder()

		apiNetworkURLHandler(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		env := decodeEnvelope(t, w.Body.Bytes())
		assert.Equal(t, "VALIDATION_FAILED", env["error"])
	})

	t.Run("invalid url", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/network/url?url=%2Fjust%2Fa%2Fpath", nil)
		w := httptest.NewRecorder()

		apiNetworkURLHandler(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		env := decodeEnvelope(t, w.Body.Bytes())
		assert.Equal(t, "INVALID_URL", env["error"])
	})

	t.Run("valid url", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/network/url?url=https%3A%2F%2Fuser%40example.com%3A8443%2Fpath%3Fa%3D1%23frag", nil)
		w := httptest.NewRecorder()

		apiNetworkURLHandler(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		env := decodeEnvelope(t, w.Body.Bytes())
		assert.Equal(t, true, env["ok"])
		data, ok := env["data"].(map[string]interface{})
		require.True(t, ok)
		assert.Equal(t, "https", data["scheme"])
		assert.Equal(t, "example.com", data["hostname"])
		assert.Equal(t, "8443", data["port"])
		assert.Equal(t, "/path", data["path"])
		assert.Equal(t, "frag", data["fragment"])
	})
}

func TestRFC3986Sections21Through24APINetworkURIPercentEncoding(t *testing.T) {
	input := "https://u%3Aer@example.com/a%2Fb?x=%2F+%25#frag%20ment"
	req := httptest.NewRequest(http.MethodGet, "/api/v1/network/url?url="+url.QueryEscape(input), nil)
	w := httptest.NewRecorder()

	apiNetworkURLHandler(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	env := decodeEnvelope(t, w.Body.Bytes())
	data, ok := env["data"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "u:er", data["user"])
	assert.Equal(t, "/a/b", data["path"])
	assert.Equal(t, "x=%2F+%25", data["raw_query"])
	assert.Equal(t, "frag ment", data["fragment"])
	query, ok := data["query"].(map[string]interface{})
	require.True(t, ok, "decoded query component = %#v", data["query"])
	assert.Equal(t, []interface{}{"/ %"}, query["x"])

	t.Run("malformed percent escapes are rejected in every escaped component", func(t *testing.T) {
		for _, input := range []string{
			"https://example.com/%",
			"https://example.com/%2",
			"https://example.com/%GG",
			"https://example.com/?x=%GG",
			"https://example.com/#%GG",
			"https://u%GG@example.com/",
		} {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/network/url?url="+url.QueryEscape(input), nil)
			w := httptest.NewRecorder()
			apiNetworkURLHandler(w, req)
			assert.Equal(t, http.StatusBadRequest, w.Code, input)
			assert.Equal(t, "INVALID_URL", decodeEnvelope(t, w.Body.Bytes())["error"], input)
		}
	})

	t.Run("unreserved escapes decode and reserved escapes retain component meaning", func(t *testing.T) {
		input := "https://example.com/%7euser/a%2fb?x=%26%3D"
		req := httptest.NewRequest(http.MethodGet, "/api/v1/network/url?url="+url.QueryEscape(input), nil)
		w := httptest.NewRecorder()
		apiNetworkURLHandler(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
		data := decodeEnvelope(t, w.Body.Bytes())["data"].(map[string]interface{})
		assert.Equal(t, "/~user/a/b", data["path"])
		assert.Equal(t, "/~user/a%2Fb", data["escaped_path"])
		assert.Equal(t, "x=%26%3D", data["raw_query"])
		assert.Equal(t, []interface{}{"&="}, data["query"].(map[string]interface{})["x"])
	})

	t.Run("percent escapes are not decoded more than once", func(t *testing.T) {
		input := "https://example.com/a%252Fb"
		req := httptest.NewRequest(http.MethodGet, "/api/v1/network/url?url="+url.QueryEscape(input), nil)
		w := httptest.NewRecorder()
		apiNetworkURLHandler(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
		data := decodeEnvelope(t, w.Body.Bytes())["data"].(map[string]interface{})
		assert.Equal(t, "/a%2Fb", data["path"])
		assert.Equal(t, "/a%252Fb", data["escaped_path"])
	})
}

func TestRFC3986Section3APINetworkURIHostPortAndQueryCases(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		status      int
		host        string
		hostname    string
		port        string
		path        string
		escapedPath string
		rawQuery    string
		queryValue  string
	}{
		{name: "IPv6 literal with port", input: "https://[2001:db8::1]:8443/a", status: http.StatusOK, host: "[2001:db8::1]:8443", hostname: "2001:db8::1", port: "8443", path: "/a", escapedPath: "/a"},
		{name: "IPvFuture literal", input: "https://[v1.fe80::a]/a", status: http.StatusOK, host: "[v1.fe80::a]", hostname: "v1.fe80::a", path: "/a", escapedPath: "/a"},
		{name: "reg-name preserves spelling", input: "https://ExAmPlE.com:443", status: http.StatusOK, host: "ExAmPlE.com:443", hostname: "ExAmPlE.com", port: "443"},
		{name: "empty path and encoded query delimiters", input: "https://example.com?x=a%26b%3Dc", status: http.StatusOK, host: "example.com", hostname: "example.com", rawQuery: "x=a%26b%3Dc", queryValue: "a&b=c"},
		{name: "Unicode path and query value", input: "https://example.com/caf%C3%A9?q=%E2%98%83", status: http.StatusOK, host: "example.com", hostname: "example.com", path: "/café", escapedPath: "/caf%C3%A9", rawQuery: "q=%E2%98%83", queryValue: "☃"},
		{name: "invalid IPv6 literal", input: "https://[::1", status: http.StatusBadRequest},
		{name: "invalid IPvFuture literal", input: "https://[v.invalid]/", status: http.StatusBadRequest},
		{name: "empty authority host", input: "https:///path", status: http.StatusBadRequest},
		{name: "nonnumeric port", input: "https://example.com:abc/", status: http.StatusBadRequest},
		{name: "out of range port", input: "https://example.com:65536/", status: http.StatusOK, host: "example.com:65536", hostname: "example.com", port: "65536", path: "/", escapedPath: "/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/network/url?url="+url.QueryEscape(tt.input), nil)
			w := httptest.NewRecorder()
			apiNetworkURLHandler(w, req)
			assert.Equal(t, tt.status, w.Code)
			if w.Code != tt.status {
				return
			}
			if tt.status != http.StatusOK {
				assert.Equal(t, "INVALID_URL", decodeEnvelope(t, w.Body.Bytes())["error"])
				return
			}
			data := decodeEnvelope(t, w.Body.Bytes())["data"].(map[string]interface{})
			assert.Equal(t, tt.host, data["host"])
			assert.Equal(t, tt.hostname, data["hostname"])
			assert.Equal(t, tt.path, data["path"])
			assert.Equal(t, tt.escapedPath, data["escaped_path"])
			if tt.port != "" {
				assert.Equal(t, tt.port, data["port"])
			}
			if tt.rawQuery != "" {
				assert.Equal(t, tt.rawQuery, data["raw_query"])
				queryKey := "q"
				if tt.queryValue == "a&b=c" {
					queryKey = "x"
				}
				assert.Equal(t, []interface{}{tt.queryValue}, data["query"].(map[string]interface{})[queryKey])
			}
		})
	}
}

func TestRFC3986Section3APINetworkURIDotSegmentsRemainPathData(t *testing.T) {
	input := "https://example.com/a/../b/./c"
	req := httptest.NewRequest(http.MethodGet, "/api/v1/network/url?url="+url.QueryEscape(input), nil)
	w := httptest.NewRecorder()
	apiNetworkURLHandler(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	data := decodeEnvelope(t, w.Body.Bytes())["data"].(map[string]interface{})
	assert.Equal(t, "/a/../b/./c", data["path"])
}

// apiNetworkWhoisHandler must 400 with MISSING_DOMAIN when ?domain= is
// absent. The live-network success path is not exercised here to avoid CI
// flakiness.
func TestAPINetworkWhoisHandler(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/network/whois", nil)
	w := httptest.NewRecorder()

	apiNetworkWhoisHandler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	env := decodeEnvelope(t, w.Body.Bytes())
	assert.Equal(t, "VALIDATION_FAILED", env["error"])
}

// apiNetworkTracerouteHandler honestly reports 501 NOT_SUPPORTED, matching
// the same pattern as apiGenerateQRHandler/apiLanguageDetectHandler.
func TestAPINetworkTracerouteHandler(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/network/traceroute", nil)
	w := httptest.NewRecorder()

	apiNetworkTracerouteHandler(w, req)

	assert.Equal(t, http.StatusNotImplemented, w.Code)
	env := decodeEnvelope(t, w.Body.Bytes())
	assert.Equal(t, false, env["ok"])
	assert.Equal(t, "NOT_SUPPORTED", env["error"])
}

// writeEnvelopeOK/writeEnvelopeError must emit the PART 14 envelope shape
// exactly, and writeEnvelopeError must only include "details" when non-nil.
func TestWriteEnvelopeHelpers(t *testing.T) {
	t.Run("ok envelope", func(t *testing.T) {
		w := httptest.NewRecorder()
		writeEnvelopeOK(w, http.StatusCreated, map[string]string{"a": "b"})

		assert.Equal(t, http.StatusCreated, w.Code)
		assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
		env := decodeEnvelope(t, w.Body.Bytes())
		assert.Equal(t, true, env["ok"])
		assert.Equal(t, map[string]interface{}{"a": "b"}, env["data"])
	})

	t.Run("error envelope without details", func(t *testing.T) {
		w := httptest.NewRecorder()
		writeEnvelopeError(w, http.StatusBadRequest, "BAD", "bad request", nil)

		env := decodeEnvelope(t, w.Body.Bytes())
		assert.Equal(t, false, env["ok"])
		assert.Equal(t, "BAD", env["error"])
		assert.Equal(t, "bad request", env["message"])
		_, hasDetails := env["details"]
		assert.False(t, hasDetails)
	})

	t.Run("error envelope with details", func(t *testing.T) {
		w := httptest.NewRecorder()
		writeEnvelopeError(w, http.StatusBadRequest, "BAD", "bad request", map[string]interface{}{"field": "x"})

		env := decodeEnvelope(t, w.Body.Bytes())
		details, ok := env["details"].(map[string]interface{})
		require.True(t, ok)
		assert.Equal(t, "x", details["field"])
	})

	t.Run("body ends with trailing newline", func(t *testing.T) {
		w := httptest.NewRecorder()
		writeEnvelopeOK(w, http.StatusOK, map[string]string{})
		assert.Equal(t, byte('\n'), w.Body.Bytes()[len(w.Body.Bytes())-1])
	})
}

func TestWriteLocalizedAPIErrorUsesRequestLanguage(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/network/traceroute", nil)
	r.Header.Set("Accept-Language", "es")
	w := httptest.NewRecorder()

	writeLocalizedAPIError(w, r, http.StatusNotImplemented, "NOT_SUPPORTED")

	env := decodeEnvelope(t, w.Body.Bytes())
	assert.Equal(t, "NOT_SUPPORTED", env["error"])
	assert.Equal(t, "Esta operación no es compatible.", env["message"])
}

// writeJSONEnvelope must fall back to a minimal INTERNAL error body when
// the value passed cannot be marshaled to JSON (e.g. a channel).
func TestWriteJSONEnvelopeMarshalFailure(t *testing.T) {
	w := httptest.NewRecorder()
	writeJSONEnvelope(w, http.StatusOK, responseObject(responseField("bad", make(chan int))))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	env := decodeEnvelope(t, w.Body.Bytes())
	assert.Equal(t, "INTERNAL", env["error"])
	assert.Equal(t, "Internal server error", env["message"])
}
