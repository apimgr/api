package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRFC9112Section32AbsoluteFormUsesTargetAuthority(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.URL.Host+"|"+r.Host)
	}))
	t.Cleanup(server.Close)

	request := "GET http://target.example.test/resource HTTP/1.1\r\nHost: conflicting.example.test\r\n\r\n"
	response := sendRFC9112RawRequest(t, server, request, false)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "target.example.test|target.example.test", string(body))
}
