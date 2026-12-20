package server

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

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
