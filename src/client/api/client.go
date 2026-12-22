// Package api implements the HTTP client the CLI uses to talk to a
// running api server's REST endpoints, per AI.md PART 32.
package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/apimgr/api/src/common/requestid"
)

// UserAgent is the fixed User-Agent the client sends regardless of the
// installed binary's filename. Set from build info in cmd.
var UserAgent = "api-cli/dev"

// DefaultTimeout matches the cli.yml server.timeout default.
const DefaultTimeout = 30 * time.Second

// DefaultRetry and DefaultRetryDelay match the cli.yml server.retry and
// server.retry_delay defaults.
const (
	DefaultRetry      = 3
	DefaultRetryDelay = time.Second
)

// Client talks to a single api server.
type Client struct {
	BaseURL    string
	APIVersion string
	Token      string
	Lang       string
	HTTP       *http.Client
	Debug      bool
	// Retry is the number of attempts after the first request.
	Retry int
	// RetryDelay is the base delay before the first retry.
	RetryDelay time.Duration
}

// New creates a client for the given base URL (scheme + host, no
// trailing slash required), using the documented cli.yml defaults.
func New(baseURL, token string) *Client {
	return NewWithOptions(baseURL, token, DefaultTimeout, DefaultRetry, DefaultRetryDelay)
}

// NewWithOptions creates a client with the connection settings resolved
// from cli.yml (server.timeout, server.retry, server.retry_delay).
func NewWithOptions(baseURL, token string, timeout time.Duration, retry int, retryDelay time.Duration) *Client {
	return NewWithAPIVersion(baseURL, token, timeout, retry, retryDelay, "v1")
}

// NewWithAPIVersion creates a client using the server's configured API version.
func NewWithAPIVersion(baseURL, token string, timeout time.Duration, retry int, retryDelay time.Duration, apiVersion string) *Client {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if retry < 0 {
		retry = 0
	}
	if retryDelay < 0 {
		retryDelay = 0
	}
	apiVersion = strings.Trim(strings.TrimSpace(apiVersion), "/")
	if apiVersion == "" {
		apiVersion = "v1"
	}
	return &Client{
		BaseURL:    strings.TrimRight(baseURL, "/"),
		APIVersion: apiVersion,
		Token:      token,
		HTTP:       &http.Client{Timeout: timeout},
		Retry:      retry,
		RetryDelay: retryDelay,
	}
}

// HTTPStatusError represents a non-2xx API response and its parsed retry hint.
type HTTPStatusError struct {
	Status          int
	StatusCode      int
	RetryAfter      time.Duration
	RetryAfterFound bool
	Body            string
}

// Error preserves the existing client error name for callers.
type Error = HTTPStatusError

func (e *HTTPStatusError) Error() string {
	status := e.Status
	if status == 0 {
		status = e.StatusCode
	}
	return fmt.Sprintf("server returned %d: %s", status, e.Body)
}

// Get issues a GET request against path with the given query parameters
// and returns the raw response body.
func (c *Client) Get(path string, query map[string]string) ([]byte, error) {
	return c.GetContext(context.Background(), path, query)
}

// GetContext issues a GET request and observes ctx across requests and retries.
func (c *Client) GetContext(ctx context.Context, path string, query map[string]string) ([]byte, error) {
	return c.do(ctx, http.MethodGet, path, query, nil)
}

// PostJSON issues a POST request with a JSON body and returns the raw
// response body.
func (c *Client) PostJSON(path string, body any) ([]byte, error) {
	return c.PostJSONContext(context.Background(), path, body)
}

// PostJSONContext issues a POST request and observes ctx across requests and retries.
func (c *Client) PostJSONContext(ctx context.Context, path string, body any) ([]byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode request body: %w", err)
	}
	return c.do(ctx, http.MethodPost, path, nil, payload)
}

// RequestJSON issues a supported REST method and encodes an optional JSON body.
func (c *Client) RequestJSON(method, path string, query map[string]string, body any) ([]byte, error) {
	return c.RequestJSONContext(context.Background(), method, path, query, body)
}

// RequestJSONContext issues a supported REST method and observes ctx across retries.
func (c *Client) RequestJSONContext(ctx context.Context, method, path string, query map[string]string, body any) ([]byte, error) {
	method = strings.ToUpper(strings.TrimSpace(method))
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return nil, fmt.Errorf("unsupported HTTP method: %s", method)
	}
	if body == nil {
		return c.do(ctx, method, path, query, nil)
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode request body: %w", err)
	}
	return c.do(ctx, method, path, query, payload)
}

func (c *Client) do(ctx context.Context, method, path string, query map[string]string, body []byte) ([]byte, error) {
	if ctx == nil {
		return nil, errors.New("request context is nil")
	}
	if c.BaseURL == "" {
		return nil, fmt.Errorf("no server configured; use --server or set server.primary in cli.yml")
	}
	if strings.HasPrefix(path, "/api/v1/") {
		version := c.APIVersion
		if version == "" {
			version = "v1"
		}
		path = "/api/" + version + strings.TrimPrefix(path, "/api/v1")
	}

	u, err := url.Parse(c.BaseURL + path)
	if err != nil {
		return nil, fmt.Errorf("invalid server URL: %w", err)
	}

	if len(query) > 0 {
		q := u.Query()
		for k, v := range query {
			q.Set(k, v)
		}
		u.RawQuery = q.Encode()
	}

	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}

	retries := c.Retry
	if retries < 0 {
		retries = 0
	}

	for retryNumber := 0; ; retryNumber++ {
		lastBody, err, written := c.attempt(ctx, client, method, u.String(), body)
		if err == nil || retryNumber >= retries {
			return lastBody, err
		}

		retryable, retryAfter := isRetryable(err)
		if !retryable || (!isIdempotent(method) && written) {
			return lastBody, err
		}

		wait := retryDelay(c.RetryDelay, retryNumber)
		var statusErr *HTTPStatusError
		if errors.As(err, &statusErr) && statusErr.RetryAfterFound {
			wait = statusErr.RetryAfter
		} else if retryAfter > 0 {
			wait = retryAfter
		}
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait {
			return lastBody, err
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return lastBody, ctx.Err()
		case <-timer.C:
		}
	}
}

// attempt performs a single request/response cycle.
func (c *Client) attempt(ctx context.Context, client *http.Client, method, rawURL string, body []byte) ([]byte, error, bool) {
	var reqBody io.Reader
	if body != nil {
		reqBody = strings.NewReader(string(body))
	}

	req, err := http.NewRequestWithContext(ctx, method, rawURL, reqBody)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err), false
	}
	var requestWritten atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) { requestWritten.Store(true) },
	}))
	if client.Transport != nil {
		if _, tracksWrites := client.Transport.(*http.Transport); !tracksWrites {
			requestWritten.Store(true)
		}
	}

	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	if c.Lang != "" {
		req.Header.Set("Accept-Language", c.Lang)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}

	resp, err := requestid.DoOutboundRequestWithID(client, req)
	if err != nil {
		return nil, fmt.Errorf("cannot connect to server at %s: %w", c.BaseURL, err), requestWritten.Load()
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err), requestWritten.Load()
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		retryAfter, found := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		return respBody, &HTTPStatusError{
			Status:          resp.StatusCode,
			StatusCode:      resp.StatusCode,
			RetryAfter:      retryAfter,
			RetryAfterFound: found,
			Body:            string(respBody),
		}, requestWritten.Load()
	}

	return respBody, nil, requestWritten.Load()
}

// isIdempotent reports whether repeating method is safe after an ambiguous response.
func isIdempotent(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete:
		return true
	default:
		return false
	}
}

// isRetryable returns whether err belongs to the shared retry set and its retry hint.
func isRetryable(err error) (bool, time.Duration) {
	if err == nil {
		return false, 0
	}

	var statusErr *HTTPStatusError
	if errors.As(err, &statusErr) {
		status := statusErr.Status
		if status == 0 {
			status = statusErr.StatusCode
		}
		switch status {
		case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusBadGateway,
			http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true, statusErr.RetryAfter
		default:
			return false, 0
		}
	}

	var netErr net.Error
	if errors.As(err, &netErr) || isKnownNetworkError(err) {
		return true, 0
	}
	return false, 0
}

func isKnownNetworkError(err error) bool {
	var tlsAlert tls.AlertError
	var tlsRecord tls.RecordHeaderError
	var tlsVerification *tls.CertificateVerificationError
	return errors.As(err, &tlsAlert) || errors.As(err, &tlsRecord) || errors.As(err, &tlsVerification) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.ErrUnexpectedEOF)
}

func parseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		if seconds > uint64((time.Duration(1<<63-1))/time.Second) {
			return time.Duration(1<<63 - 1), true
		}
		return time.Duration(seconds) * time.Second, true
	}
	date, err := http.ParseTime(value)
	if err != nil {
		return 0, false
	}
	wait := date.Sub(now)
	if wait < 0 {
		wait = 0
	}
	return wait, true
}

func retryDelay(base time.Duration, retryNumber int) time.Duration {
	const maxBackoff = 30 * time.Second
	if base <= 0 {
		return 0
	}
	wait := base
	for range retryNumber {
		if wait >= maxBackoff/2 {
			wait = maxBackoff
			break
		}
		wait *= 2
	}
	if wait > maxBackoff {
		wait = maxBackoff
	}
	half := wait / 2
	return half + time.Duration(rand.Int64N(int64(wait-half)+1))
}

// EncodePathSegment percent-encodes a single path segment (not a full
// path) so user input can never smuggle extra path components into a
// request URL, per PART 32 URL encoding rules.
func EncodePathSegment(s string) string {
	return url.PathEscape(s)
}
