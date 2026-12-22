package api

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRetryableStatusSet(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   bool
	}{
		{http.StatusRequestTimeout, true},
		{http.StatusTooManyRequests, true},
		{http.StatusBadGateway, true},
		{http.StatusServiceUnavailable, true},
		{http.StatusGatewayTimeout, true},
		{http.StatusBadRequest, false},
		{http.StatusInternalServerError, false},
		{http.StatusNotImplemented, false},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			got, _ := isRetryable(&HTTPStatusError{Status: tc.status})
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestRetryDelayUsesExponentialJitterAndCap(t *testing.T) {
	for _, tc := range []struct {
		name string
		base time.Duration
		n    int
		min  time.Duration
		max  time.Duration
	}{
		{"first retry", time.Second, 0, 500 * time.Millisecond, time.Second},
		{"second retry", time.Second, 1, time.Second, 2 * time.Second},
		{"capped retry", 20 * time.Second, 1, 15 * time.Second, 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 100 {
				got := retryDelay(tc.base, tc.n)
				assert.GreaterOrEqual(t, got, tc.min)
				assert.LessOrEqual(t, got, tc.max)
			}
		})
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, time.December, 21, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		value string
		wait  time.Duration
		found bool
	}{
		{"seconds", "7", 7 * time.Second, true},
		{"zero seconds", "0", 0, true},
		{"HTTP date", now.Add(9 * time.Second).Format(http.TimeFormat), 9 * time.Second, true},
		{"past date", now.Add(-time.Second).Format(http.TimeFormat), 0, true},
		{"invalid", "later", 0, false},
		{"missing", "", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, found := parseRetryAfter(tc.value, now)
			assert.Equal(t, tc.wait, got)
			assert.Equal(t, tc.found, found)
		})
	}
}

func TestRetryPostDoesNotRepeatAfterServerResponse(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	client := NewWithOptions(server.URL, "", DefaultTimeout, 3, 0)
	_, err := client.PostJSON("/api/v1/email/send", map[string]string{"to": "owner@example.test"})
	var statusErr *HTTPStatusError
	require.ErrorAs(t, err, &statusErr)
	assert.Equal(t, http.StatusServiceUnavailable, statusErr.Status)
	assert.Equal(t, int32(1), calls.Load())
}

func TestRetryPostDoesNotRepeatAfterWrittenRequestFails(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack connection: %v", err)
			return
		}
		_ = conn.Close()
	}))
	defer server.Close()

	client := NewWithOptions(server.URL, "", DefaultTimeout, 3, 0)
	_, err := client.PostJSON("/api/v1/email/send", map[string]string{"to": "owner@example.test"})
	require.Error(t, err)
	assert.Equal(t, int32(1), calls.Load())
}

func TestRetryPostRetriesWhenDialFailsBeforeRequestIsWritten(t *testing.T) {
	var requests, dials atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()
	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		if dials.Add(1) == 1 {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}}
	client := NewWithOptions(server.URL, "", DefaultTimeout, 1, 0)
	client.HTTP = &http.Client{Transport: transport}
	t.Cleanup(transport.CloseIdleConnections)

	body, err := client.PostJSON("/api/v1/email/send", map[string]string{"to": "owner@example.test"})
	require.NoError(t, err)
	assert.Equal(t, "ok", string(body))
	assert.Equal(t, int32(2), dials.Load())
	assert.Equal(t, int32(1), requests.Load())
}

func TestRetryWaitBeyondContextDeadlineReturnsLastError(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	client := NewWithOptions(server.URL, "", DefaultTimeout, 3, 0)
	_, err := client.GetContext(ctx, "/api/v1/things", nil)
	var statusErr *HTTPStatusError
	require.ErrorAs(t, err, &statusErr)
	assert.Equal(t, http.StatusServiceUnavailable, statusErr.Status)
	assert.Equal(t, int32(1), calls.Load())
}

func TestRetryStatusErrorCarriesRetryAfter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	client := NewWithOptions(server.URL, "", DefaultTimeout, 0, 0)
	_, err := client.Get("/api/v1/things", nil)
	var statusErr *HTTPStatusError
	require.ErrorAs(t, err, &statusErr)
	assert.Equal(t, 5*time.Second, statusErr.RetryAfter)
	assert.True(t, statusErr.RetryAfterFound)
}
