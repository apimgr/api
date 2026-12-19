package server

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRFC9112Section51WhitespaceBeforeHeaderColonRejected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	response := sendRFC9112RawRequest(t, server, "GET / HTTP/1.1\r\nHost: example.test\r\nX-Bad : value\r\n\r\n", false)
	require.Equal(t, http.StatusBadRequest, response.StatusCode)
	require.NoError(t, response.Body.Close())
}

func TestRFC9112Section52ObsFoldIsRejectedOrNormalized(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Header.Get("X-Fold"))
	}))
	t.Cleanup(server.Close)

	response := sendRFC9112RawRequest(t, server, "GET / HTTP/1.1\r\nHost: example.test\r\nX-Fold: first\r\n second\r\n\r\n", false)
	defer func() { require.NoError(t, response.Body.Close()) }()
	if response.StatusCode == http.StatusBadRequest {
		return
	}
	require.Equal(t, http.StatusOK, response.StatusCode)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "first second", string(body))
}

func TestRFC9112Section61TransferEncodingOverridesContentLength(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		if r.ContentLength != -1 {
			http.Error(w, "content length was not removed", http.StatusBadRequest)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)

	request := "POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\nContent-Length: 100\r\n\r\n4\r\ntest\r\n0\r\n\r\n"
	response := sendRFC9112RawRequest(t, server, request, false)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "test", string(body))
}

func TestRFC9112Section71ChunkedBodyAndTrailer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		_, _ = w.Write(body)
		_, _ = io.WriteString(w, "|"+r.Trailer.Get("X-Result"))
	}))
	t.Cleanup(server.Close)

	request := "POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\nTrailer: X-Result\r\n\r\n4\r\ntest\r\n0\r\nX-Result: complete\r\n\r\n"
	response := sendRFC9112RawRequest(t, server, request, false)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "test|complete", string(body))
}

func TestRFC9112Section63IncompleteRequestBodyIsRejected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, "incomplete body", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	response := sendRFC9112RawRequest(t, server, "POST / HTTP/1.1\r\nHost: example.test\r\nContent-Length: 4\r\n\r\nxy", true)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusBadRequest, response.StatusCode)
}

func sendRFC9112RawRequest(t *testing.T, server *httptest.Server, request string, closeWrite bool) *http.Response {
	t.Helper()
	connection, err := net.DialTimeout("tcp", server.Listener.Addr().String(), 5*time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	_, err = io.WriteString(connection, request)
	require.NoError(t, err)
	if closeWrite {
		tcpConnection, ok := connection.(*net.TCPConn)
		require.True(t, ok)
		require.NoError(t, tcpConnection.CloseWrite())
	}
	require.NoError(t, connection.SetReadDeadline(time.Now().Add(5*time.Second)))
	response, err := http.ReadResponse(bufio.NewReader(connection), &http.Request{Method: strings.Fields(request)[0]})
	require.NoError(t, err)
	return response
}
