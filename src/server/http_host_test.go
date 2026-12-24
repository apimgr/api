package server

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/api/src/ssl"
	"github.com/stretchr/testify/require"
)

func TestRFC9110Section74HTTPSAuthorityMustMatchTLSName(t *testing.T) {
	certPath, keyPath, err := ssl.GenerateSelfSigned(t.TempDir(), "localhost")
	require.NoError(t, err)
	certificate, err := tls.LoadX509KeyPair(certPath, keyPath)
	require.NoError(t, err)

	handlerCalls := 0
	handler := requestHostValidationMiddlewareWithDefaultTLSHost("localhost")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalls++
		w.WriteHeader(http.StatusNoContent)
	}))
	server := httptest.NewUnstartedServer(handler)
	server.TLS = ssl.RequireCertificateNameMatch(&tls.Config{
		Certificates: []tls.Certificate{certificate},
		MinVersion:   tls.VersionTLS12,
	}, "localhost")
	server.StartTLS()
	defer server.Close()

	transport := &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}

	validRequest, err := http.NewRequest(http.MethodGet, "https://localhost/", nil)
	require.NoError(t, err)
	validResponse, err := client.Do(validRequest)
	require.NoError(t, err)
	require.NoError(t, validResponse.Body.Close())
	require.Equal(t, http.StatusNoContent, validResponse.StatusCode)
	require.Equal(t, 1, handlerCalls)

	misdirectedRequest, err := http.NewRequest(http.MethodGet, "https://localhost/", nil)
	require.NoError(t, err)
	misdirectedRequest.Host = "other.example.test"
	misdirectedResponse, err := client.Do(misdirectedRequest)
	require.NoError(t, err)
	require.NoError(t, misdirectedResponse.Body.Close())
	require.Equal(t, http.StatusMisdirectedRequest, misdirectedResponse.StatusCode)
	require.Equal(t, 1, handlerCalls)

	noSNIRequest, err := http.NewRequest(http.MethodGet, "https://127.0.0.1/", nil)
	require.NoError(t, err)
	noSNIRequest.Host = "localhost"
	noSNIResponse, err := client.Do(noSNIRequest)
	require.NoError(t, err)
	require.NoError(t, noSNIResponse.Body.Close())
	require.Equal(t, http.StatusNoContent, noSNIResponse.StatusCode)
	require.Equal(t, 2, handlerCalls)

	noSNIMisdirectedRequest, err := http.NewRequest(http.MethodGet, "https://127.0.0.1/", nil)
	require.NoError(t, err)
	noSNIMisdirectedRequest.Host = "other.example.test"
	noSNIMisdirectedResponse, err := client.Do(noSNIMisdirectedRequest)
	require.NoError(t, err)
	require.NoError(t, noSNIMisdirectedResponse.Body.Close())
	require.Equal(t, http.StatusMisdirectedRequest, noSNIMisdirectedResponse.StatusCode)
	require.Equal(t, 2, handlerCalls)

	invalidCertificateRequest, err := http.NewRequest(http.MethodGet, "https://other.example.test/", nil)
	require.NoError(t, err)
	_, err = client.Do(invalidCertificateRequest)
	require.Error(t, err)
	require.Equal(t, 2, handlerCalls)
}

func TestRFC9110Section72RequestAuthoritySyntax(t *testing.T) {
	for _, authority := range []string{"example.test", "example.test:8080", "localhost", "192.0.2.10", "[2001:db8::1]:443", "[v1.example]", "ex%61mple.test"} {
		t.Run("valid/"+authority, func(t *testing.T) {
			if !validRequestAuthority(authority) {
				t.Fatalf("validRequestAuthority(%q) = false", authority)
			}
		})
	}
	for _, authority := range []string{"", "example.test:invalid", "user@example.test", "example.test/path", "example.test?query", "example.test#fragment", "example test", "bad%escape", "[v.example]"} {
		t.Run("invalid/"+authority, func(t *testing.T) {
			if validRequestAuthority(authority) {
				t.Fatalf("validRequestAuthority(%q) = true", authority)
			}
		})
	}
}
