package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type rfc9112ConnectionIDKey struct{}

func TestRFC9112Section93HTTP11PersistentConnectionsAndClose(t *testing.T) {
	var nextConnectionID atomic.Uint64
	httpServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, r.Context().Value(rfc9112ConnectionIDKey{}))
	}))
	httpServer.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, rfc9112ConnectionIDKey{}, nextConnectionID.Add(1))
	}
	httpServer.Start()
	t.Cleanup(httpServer.Close)

	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	requestConnectionID := func(closeConnection bool) string {
		request, err := http.NewRequest(http.MethodGet, httpServer.URL, nil)
		require.NoError(t, err)
		if closeConnection {
			request.Header.Set("Connection", "close")
		}
		response, err := client.Do(request)
		require.NoError(t, err)
		defer func() { require.NoError(t, response.Body.Close()) }()
		require.Equal(t, http.StatusOK, response.StatusCode)
		require.Equal(t, 1, response.ProtoMajor)
		connectionID, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		return string(connectionID)
	}

	firstConnectionID := requestConnectionID(false)
	secondConnectionID := requestConnectionID(false)
	require.Equal(t, firstConnectionID, secondConnectionID, "HTTP/1.1 requests should reuse a persistent connection")

	closingConnectionID := requestConnectionID(true)
	require.Equal(t, firstConnectionID, closingConnectionID, "Connection: close should finish the current persistent connection")
	reopenedConnectionID := requestConnectionID(false)
	require.NotEqual(t, closingConnectionID, reopenedConnectionID, "the client should open a new connection after Connection: close")
}

func TestRFC9112Section96ServerStopsAfterInboundConnectionClose(t *testing.T) {
	var handledRequests atomic.Uint64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handledRequests.Add(1)
		_, _ = fmt.Fprint(w, r.URL.Path)
	}))
	t.Cleanup(server.Close)

	connection, err := net.DialTimeout("tcp", server.Listener.Addr().String(), 5*time.Second)
	require.NoError(t, err)
	defer func() { require.NoError(t, connection.Close()) }()
	request := "GET /first HTTP/1.1\r\nHost: example.test\r\nConnection: close\r\n\r\nGET /second HTTP/1.1\r\nHost: example.test\r\n\r\n"
	_, err = io.WriteString(connection, request)
	require.NoError(t, err)
	require.NoError(t, connection.SetReadDeadline(time.Now().Add(5*time.Second)))
	reader := bufio.NewReader(connection)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.True(t, response.Close)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "/first", string(body))
	require.EqualValues(t, 1, handledRequests.Load())
}

func TestRFC9112Section98ServerSendsTLSCloseNotify(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "complete response")
	}))
	server.EnableHTTP2 = false
	server.StartTLS()
	t.Cleanup(server.Close)

	connection, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", server.Listener.Addr().String(), &tls.Config{
		InsecureSkipVerify: true,
		NextProtos:         []string{"http/1.1"},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	require.NoError(t, connection.SetDeadline(time.Now().Add(5*time.Second)))
	_, err = io.WriteString(connection, "GET / HTTP/1.1\r\nHost: example.test\r\nConnection: close\r\n\r\n")
	require.NoError(t, err)

	reader := bufio.NewReader(connection)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	require.NoError(t, err)
	require.True(t, response.Close)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "complete response", string(body))
	require.NoError(t, response.Body.Close())

	var trailing [1]byte
	_, err = connection.Read(trailing[:])
	require.ErrorIs(t, err, io.EOF, "a clean TLS close_notify must precede server connection closure")
}
