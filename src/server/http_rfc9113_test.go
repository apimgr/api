package server

import (
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

func TestRFC9113Section821UppercaseFieldNameIsRejected(t *testing.T) {
	called := false
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)

	address := server.Listener.Addr().String()
	connection, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", address, &tls.Config{
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS12,
		NextProtos:         []string{"h2"},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	require.Equal(t, "h2", connection.ConnectionState().NegotiatedProtocol)
	require.NoError(t, connection.SetDeadline(time.Now().Add(5*time.Second)))

	_, err = io.WriteString(connection, "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n")
	require.NoError(t, err)
	framer := http2.NewFramer(connection, connection)
	require.NoError(t, framer.WriteSettings())
	_, err = framer.ReadFrame()
	require.NoError(t, err)

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
		{Name: "X-Uppercase", Value: "invalid"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID:      1,
		BlockFragment: block.Bytes(),
		EndHeaders:    true,
		EndStream:     true,
	}))

	protocolError := false
	for {
		frame, readErr := framer.ReadFrame()
		if readErr != nil {
			break
		}
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			protocolError = true
			break
		}
		if reset, ok := frame.(*http2.RSTStreamFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, reset.ErrCode)
			protocolError = true
			break
		}
	}
	require.True(t, protocolError, "uppercase HTTP/2 field names require a PROTOCOL_ERROR")
	require.False(t, called, "invalid HTTP/2 fields must not reach the handler")
}
