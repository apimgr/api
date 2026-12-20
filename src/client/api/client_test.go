package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNew verifies New trims a trailing slash from the base URL and
// wires up the token and a non-nil HTTP client with the documented
// timeout behavior (a client must exist so callers never nil-deref).
func TestNew(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
		want    string
	}{
		{"no trailing slash", "https://api.example.com", "https://api.example.com"},
		{"single trailing slash", "https://api.example.com/", "https://api.example.com"},
		{"multiple trailing slashes", "https://api.example.com///", "https://api.example.com"},
		{"empty", "", ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := New(tc.baseURL, "tok")
			assert.Equal(t, tc.want, c.BaseURL)
			assert.Equal(t, "tok", c.Token)
			require.NotNil(t, c.HTTP)
		})
	}
}

// TestErrorError verifies the Error type's message includes both the
// status code and body, since callers match on this string in places.
func TestErrorError(t *testing.T) {
	err := &Error{StatusCode: 404, Body: "not found"}
	assert.Equal(t, "server returned 404: not found", err.Error())
}

// TestGetSuccess exercises a full round trip against an httptest server:
// query params, headers (User-Agent, Accept, Authorization), and a 2xx
// body being returned verbatim.
func TestGetSuccess(t *testing.T) {
	var gotPath, gotQuery, gotAuth, gotUA, gotAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotAuth = r.Header.Get("Authorization")
		gotUA = r.Header.Get("User-Agent")
		gotAccept = r.Header.Get("Accept")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	UserAgent = "api-cli/test"
	c := New(srv.URL, "abc123")
	body, err := c.Get("/api/v1/things", map[string]string{"limit": "10"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"ok":true}`, string(body))
	assert.Equal(t, "/api/v1/things", gotPath)
	assert.Equal(t, "limit=10", gotQuery)
	assert.Equal(t, "Bearer abc123", gotAuth)
	assert.Equal(t, "api-cli/test", gotUA)
	assert.Equal(t, "application/json", gotAccept)
}

func TestConfiguredAPIVersion(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := NewWithAPIVersion(srv.URL, "", DefaultTimeout, 1, 0, "v2")
	_, err := c.Get("/api/v1/text/uuid", nil)
	require.NoError(t, err)
	assert.Equal(t, "/api/v2/text/uuid", gotPath)
}

func TestAcceptLanguageHeader(t *testing.T) {
	var gotLanguage string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotLanguage = r.Header.Get("Accept-Language")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	c.Lang = "es"
	_, err := c.Get("/api/v1/things", nil)
	require.NoError(t, err)
	assert.Equal(t, "es", gotLanguage)
}

// TestGetNoToken verifies no Authorization header is sent when the
// client has no token, matching the CLI's "open API, tokens only for
// ownership" model from PART 32.
func TestGetNoToken(t *testing.T) {
	var gotAuth string
	sawHeader := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, sawHeader = r.Header.Get("Authorization"), r.Header.Get("Authorization") != ""
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	_, err := c.Get("/api/v1/things", nil)
	require.NoError(t, err)
	assert.False(t, sawHeader)
	assert.Empty(t, gotAuth)
}

// TestPostJSON verifies the request body is marshaled to JSON and the
// Content-Type header is set only when a body is present.
func TestPostJSON(t *testing.T) {
	var gotBody map[string]any
	var gotContentType, gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotContentType = r.Header.Get("Content-Type")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"123"}`))
	}))
	defer srv.Close()

	c := New(srv.URL, "")
	body, err := c.PostJSON("/api/v1/things", map[string]string{"name": "widget"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"123"}`, string(body))
	assert.Equal(t, http.MethodPost, gotMethod)
	assert.Equal(t, "application/json", gotContentType)
	assert.Equal(t, "widget", gotBody["name"])
}

func TestRequestJSONSupportsMutationMethods(t *testing.T) {
	for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			var gotMethod string
			var gotBody map[string]string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				require.NoError(t, json.NewDecoder(r.Body).Decode(&gotBody))
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			client := New(srv.URL, "")
			_, err := client.RequestJSON(method, "/api/v1/server/preferences/tokens/abc", nil, map[string]string{"name": "renamed"})
			require.NoError(t, err)
			assert.Equal(t, method, gotMethod)
			assert.Equal(t, "renamed", gotBody["name"])
		})
	}
}

func TestRequestJSONRejectsUnsupportedMethod(t *testing.T) {
	_, err := New("https://example.test", "").RequestJSON(http.MethodTrace, "/server/healthz", nil, nil)
	require.EqualError(t, err, "unsupported HTTP method: TRACE")
}

// TestErrorStatusCodes verifies 401, 404, and other non-2xx statuses all
// surface as *Error with the response body preserved, per the do()
// status handling branches.
func TestErrorStatusCodes(t *testing.T) {
	tests := []struct {
		name   string
		status int
	}{
		{"unauthorized", http.StatusUnauthorized},
		{"not found", http.StatusNotFound},
		{"server error", http.StatusInternalServerError},
		{"bad request", http.StatusBadRequest},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"error":"boom"}`))
			}))
			defer srv.Close()

			c := New(srv.URL, "")
			body, err := c.Get("/x", nil)
			require.Error(t, err)
			apiErr, ok := err.(*Error)
			require.True(t, ok)
			assert.Equal(t, tc.status, apiErr.StatusCode)
			assert.JSONEq(t, `{"error":"boom"}`, string(body))
			assert.Contains(t, apiErr.Error(), `{"error":"boom"}`)
		})
	}
}

// TestGetNoServerConfigured verifies the friendly guidance error is
// returned when BaseURL is empty, rather than attempting (and failing)
// a request to an invalid URL.
func TestGetNoServerConfigured(t *testing.T) {
	c := New("", "")
	_, err := c.Get("/x", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no server configured")
}

// TestConnectionRefused verifies a network-level failure (nothing
// listening) is wrapped with a "cannot connect" message rather than
// leaking the raw net/http error unadorned.
func TestConnectionRefused(t *testing.T) {
	c := New("http://127.0.0.1:1", "")
	_, err := c.Get("/x", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot connect to server")
}

// TestEncodePathSegment verifies user input cannot smuggle extra path
// segments (e.g. "../" or "/") into a request URL, per the PART 32 URL
// encoding rules referenced in the doc comment.
func TestEncodePathSegment(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"simple", "simple"},
		{"with/slash", "with%2Fslash"},
		{"with space", "with%20space"},
		{"../traversal", "..%2Ftraversal"},
		{"", ""},
		{"unicode-café", "unicode-caf%C3%A9"},
	}

	for _, tc := range tests {
		t.Run(tc.in, func(t *testing.T) {
			assert.Equal(t, tc.want, EncodePathSegment(tc.in))
		})
	}
}

// TestRetry_RetriesServerErrors verifies a 5xx response is retried up to
// the configured attempt count, per the cli.yml server.retry setting.
func TestRetry_RetriesServerErrors(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	c := NewWithOptions(srv.URL, "", DefaultTimeout, 3, 0)
	body, err := c.Get("/api/v1/things", nil)
	require.NoError(t, err)
	assert.Equal(t, 3, calls)
	assert.JSONEq(t, `{"ok":true}`, string(body))
}

// TestRetry_DoesNotRetryClientErrors verifies a 4xx response other than
// 429 is returned on the first attempt, per PART 9's "4xx errors are
// never retried" rule.
func TestRetry_DoesNotRetryClientErrors(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	c := NewWithOptions(srv.URL, "", DefaultTimeout, 3, 0)
	_, err := c.Get("/api/v1/things", nil)
	require.Error(t, err)
	assert.Equal(t, 1, calls)
}

// TestRetry_RetriesRateLimited verifies 429 is treated as retryable.
func TestRetry_RetriesRateLimited(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	c := NewWithOptions(srv.URL, "", DefaultTimeout, 2, 0)
	_, err := c.Get("/api/v1/things", nil)
	require.Error(t, err)
	assert.Equal(t, 2, calls)
}

type rfc9112ClientConnectionIDKey struct{}

func TestRFC9112Section96ClientDoesNotReuseConnectionAfterCloseResponse(t *testing.T) {
	var nextConnectionID atomic.Uint64
	var requests atomic.Uint64
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Connection", "close")
		}
		_, _ = fmt.Fprint(w, r.Context().Value(rfc9112ClientConnectionIDKey{}))
	}))
	server.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, rfc9112ClientConnectionIDKey{}, nextConnectionID.Add(1))
	}
	server.Start()
	t.Cleanup(server.Close)

	client := NewWithOptions(server.URL, "", DefaultTimeout, 1, 0)
	t.Cleanup(client.HTTP.CloseIdleConnections)

	first, err := client.Get("/api/v1/things", nil)
	require.NoError(t, err)
	second, err := client.Get("/api/v1/things", nil)
	require.NoError(t, err)

	assert.NotEmpty(t, first)
	assert.NotEmpty(t, second)
	assert.NotEqual(t, string(first), string(second), "the client must not reuse a connection after the server sends Connection: close")
	assert.Equal(t, uint64(2), requests.Load())
}
