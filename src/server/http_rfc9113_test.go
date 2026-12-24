package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/apimgr/api/src/ssl"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

func TestRFC9113Section821InvalidFieldNamesAreRejected(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		fieldName string
	}{
		{name: "uppercase", fieldName: "X-Uppercase"},
		{name: "space is not a token", fieldName: "x bad"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			called := make(chan struct{}, 1)
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				called <- struct{}{}
				w.WriteHeader(http.StatusNoContent)
			}))
			configureRFC9113TestServer(t, server)
			t.Cleanup(server.Close)
			_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
			writeRFC9113RequestHeaders(t, framer, 1, true, []hpack.HeaderField{{Name: testCase.fieldName, Value: "invalid"}})

			for {
				frame, err := framer.ReadFrame()
				require.NoError(t, err)
				if goAway, ok := frame.(*http2.GoAwayFrame); ok {
					t.Fatalf("invalid field name closed the HTTP/2 connection with %v", goAway.ErrCode)
				}
				if headers, ok := frame.(*http2.MetaHeadersFrame); ok && headers.StreamID == 1 {
					t.Fatal("request with an invalid field name reached the handler")
				}
				if reset, ok := frame.(*http2.RSTStreamFrame); ok && reset.StreamID == 1 {
					require.Equal(t, http2.ErrCodeProtocol, reset.ErrCode)
					break
				}
			}

			writeRFC9113RequestHeaders(t, framer, 3, true, nil)
			readRFC9113Response(t, framer, 3)
			select {
			case <-called:
			case <-time.After(5 * time.Second):
				t.Fatal("valid request after invalid field name did not reach the handler")
			}
		})
	}
}

func TestRFC9113Section821FieldValuesRejectWhitespaceAndControlCharacters(t *testing.T) {
	for _, testCase := range []struct {
		name  string
		value string
	}{
		{name: "leading space", value: " value"},
		{name: "leading tab", value: "\tvalue"},
		{name: "trailing space", value: "value "},
		{name: "trailing tab", value: "value\t"},
		{name: "carriage return", value: "value\rvalue"},
		{name: "line feed", value: "value\nvalue"},
		{name: "NUL", value: "value\x00value"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			called := make(chan struct{}, 1)
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				called <- struct{}{}
				w.WriteHeader(http.StatusNoContent)
			}))
			configureRFC9113TestServer(t, server)
			t.Cleanup(server.Close)
			_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
			writeRFC9113RequestHeaders(t, framer, 1, true, []hpack.HeaderField{{Name: "x-test", Value: testCase.value}})

			for {
				frame, err := framer.ReadFrame()
				require.NoError(t, err)
				if goAway, ok := frame.(*http2.GoAwayFrame); ok {
					t.Fatalf("invalid field value closed the HTTP/2 connection with %v", goAway.ErrCode)
				}
				if headers, ok := frame.(*http2.MetaHeadersFrame); ok && headers.StreamID == 1 {
					t.Fatal("request with an invalid field value reached the handler")
				}
				if reset, ok := frame.(*http2.RSTStreamFrame); ok && reset.StreamID == 1 {
					require.Equal(t, http2.ErrCodeProtocol, reset.ErrCode)
					break
				}
			}

			writeRFC9113RequestHeaders(t, framer, 3, true, nil)
			readRFC9113Response(t, framer, 3)
			select {
			case <-called:
			case <-time.After(5 * time.Second):
				t.Fatal("valid request after invalid field value did not reach the handler")
			}
		})
	}
}

func TestRFC9113Section34InvalidConnectionPrefaceIsRejected(t *testing.T) {
	called := false
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		called = true
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)

	connection, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", server.Listener.Addr().String(), &tls.Config{
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS12,
		NextProtos:         []string{"h2"},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	require.Equal(t, "h2", connection.ConnectionState().NegotiatedProtocol)
	require.NoError(t, connection.SetDeadline(time.Now().Add(5*time.Second)))

	_, err = io.WriteString(connection, "INVALID HTTP/2 PREFACE\r\n")
	require.NoError(t, err)

	framer := http2.NewFramer(connection, connection)
	connectionError := false
	for {
		frame, readErr := framer.ReadFrame()
		if readErr != nil {
			if networkErr, ok := readErr.(net.Error); ok {
				require.False(t, networkErr.Timeout(), "invalid connection preface must be rejected before the deadline")
			}
			require.True(t, errors.Is(readErr, io.EOF) || errors.Is(readErr, net.ErrClosed), "invalid connection preface must close the connection cleanly")
			connectionError = true
			break
		}
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			connectionError = true
			break
		}
	}
	require.True(t, connectionError, "invalid connection preface must terminate the HTTP/2 connection")
	require.False(t, called, "invalid connection preface must not reach the handler")
}

func TestRFC9113Section34FirstFrameAfterPrefaceMustBeSettings(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)

	connection, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", server.Listener.Addr().String(), &tls.Config{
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
	require.NoError(t, framer.WritePing(false, [8]byte{1, 2, 3, 4, 5, 6, 7, 8}))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section87GoAwayIncludesProcessedRequestStream(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	writeRFC9113RequestHeaders(t, framer, 1, true, nil)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach the application")
	}

	shutdownDone := make(chan error, 1)
	shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { shutdownDone <- server.Config.Shutdown(shutdownContext) }()

	goAwayReceived := false
	for !goAwayReceived {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if reset, ok := frame.(*http2.RSTStreamFrame); ok && reset.StreamID == 1 {
			require.NotEqual(t, http2.ErrCodeRefusedStream, reset.ErrCode, "a processed stream cannot be marked unprocessed")
		}
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.GreaterOrEqual(t, goAway.LastStreamID, uint32(1), "GOAWAY must include the processed stream")
			goAwayReceived = true
		}
	}

	close(release)
	readRFC9113Response(t, framer, 1)
	require.NoError(t, <-shutdownDone)
}

func TestRFC9113Section42FrameExceedingMaximumCausesFrameSizeError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	connection, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", server.Listener.Addr().String(), &tls.Config{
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
	frame, err := framer.ReadFrame()
	require.NoError(t, err)
	serverSettings, ok := frame.(*http2.SettingsFrame)
	require.True(t, ok, "server must send its initial SETTINGS frame")
	maxFrameSize := uint32(1 << 14)
	require.NoError(t, serverSettings.ForeachSetting(func(setting http2.Setting) error {
		if setting.ID == http2.SettingMaxFrameSize {
			maxFrameSize = setting.Val
		}
		return nil
	}))
	require.GreaterOrEqual(t, maxFrameSize, uint32(1<<14))
	require.LessOrEqual(t, maxFrameSize, uint32((1<<24)-1))
	require.NoError(t, framer.WriteSettingsAck())
	readRFC9113SettingsAck(t, framer)
	require.NoError(t, framer.WriteRawFrame(http2.FrameData, 0, 1, make([]byte, int(maxFrameSize)+1)))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeFrameSize, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section41UnknownFrameTypesAreIgnored(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	require.NoError(t, framer.WriteSettingsAck())
	readRFC9113SettingsAck(t, framer)
	require.NoError(t, framer.WriteRawFrame(http2.FrameType(0xf0), 0, 0, []byte("unknown")))

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))
	readRFC9113Response(t, framer, 1)
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("valid request after an unknown frame did not reach the handler")
	}
}

func TestRFC9113Section41ReservedBitsAndUnknownFlagsAreIgnored(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	connection, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	require.NoError(t, framer.WriteSettingsAck())
	readRFC9113SettingsAck(t, framer)
	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	frameHeader := []byte{
		byte(len(block.Bytes()) >> 16), byte(len(block.Bytes()) >> 8), byte(len(block.Bytes())),
		byte(http2.FrameHeaders), 0x85, 0x80, 0, 0, 1,
	}
	frame := append(frameHeader, block.Bytes()...)
	written, err := connection.Write(frame)
	require.NoError(t, err)
	require.Equal(t, len(frame), written)
	readRFC9113Response(t, framer, 1)
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("valid request with reserved stream bit and unknown flag did not reach the handler")
	}
}

func TestRFC9113Section811MalformedRequestUsesStreamErrorAndConnectionSurvives(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	writeHeaders := func(streamID uint32, fields []hpack.HeaderField) {
		block.Reset()
		for _, field := range fields {
			require.NoError(t, encoder.WriteField(field))
		}
		require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
			StreamID: streamID, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
		}))
	}
	baseFields := []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	}
	invalidFields := append(append([]hpack.HeaderField(nil), baseFields...), hpack.HeaderField{Name: "x-invalid", Value: "ok"})
	invalidFields[len(invalidFields)-1].Name = "X-Uppercase"
	writeHeaders(1, invalidFields)

	streamReset := false
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			t.Fatalf("malformed request closed the HTTP/2 connection with %v", goAway.ErrCode)
		}
		if reset, ok := frame.(*http2.RSTStreamFrame); ok && reset.StreamID == 1 {
			require.Equal(t, http2.ErrCodeProtocol, reset.ErrCode)
			streamReset = true
			break
		}
	}
	require.True(t, streamReset, "malformed requests require a stream-level PROTOCOL_ERROR")

	writeHeaders(3, baseFields)
	responseReceived := false
	for !responseReceived {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			t.Fatalf("connection closed after resetting the malformed stream with %v", goAway.ErrCode)
		}
		if headers, ok := frame.(*http2.MetaHeadersFrame); ok && headers.StreamID == 3 {
			for _, field := range headers.Fields {
				if field.Name == ":status" {
					require.Equal(t, "204", field.Value)
					responseReceived = true
				}
			}
		}
	}
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("valid request on stream 3 did not reach the handler")
	}
}

func TestRFC9113Section81PseudoHeaderFieldsInTrailersAreMalformed(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	writeHeaderBlock := func(streamID uint32, fields []hpack.HeaderField, endStream bool) {
		block.Reset()
		for _, field := range fields {
			require.NoError(t, encoder.WriteField(field))
		}
		require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
			StreamID: streamID, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: endStream,
		}))
	}
	baseFields := []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	}
	writeHeaderBlock(1, baseFields, false)
	writeHeaderBlock(1, []hpack.HeaderField{{Name: ":path", Value: "/trailer"}}, true)

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			t.Fatalf("malformed trailer closed the HTTP/2 connection with %v", goAway.ErrCode)
		}
		if reset, ok := frame.(*http2.RSTStreamFrame); ok && reset.StreamID == 1 {
			require.Equal(t, http2.ErrCodeProtocol, reset.ErrCode)
			break
		}
	}
}

func TestRFC9113Section822InvalidTEValueUsesStreamErrorAndConnectionSurvives(t *testing.T) {
	requestHandled := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requestHandled <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	writeRFC9113RequestHeaders(t, framer, 1, true, []hpack.HeaderField{{Name: "te", Value: "gzip"}})
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			t.Fatalf("invalid TE value closed the HTTP/2 connection with %v", goAway.ErrCode)
		}
		if reset, ok := frame.(*http2.RSTStreamFrame); ok && reset.StreamID == 1 {
			require.Equal(t, http2.ErrCodeProtocol, reset.ErrCode)
			break
		}
	}

	writeRFC9113RequestHeaders(t, framer, 3, true, nil)
	readRFC9113Response(t, framer, 3)
	select {
	case <-requestHandled:
	default:
		t.Fatal("valid request after invalid TE value did not reach the handler")
	}
}

func TestRFC9113Section8126ContentLengthMismatchResetsStream(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodPost},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
		{Name: "content-length", Value: "2"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true,
	}))
	require.NoError(t, framer.WriteData(1, true, []byte("x")))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if reset, ok := frame.(*http2.RSTStreamFrame); ok && reset.StreamID == 1 {
			require.Equal(t, http2.ErrCodeProtocol, reset.ErrCode)
			return
		}
	}
}

func TestRFC9113Section8126ResponseContentLengthMismatchResetsStream(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "2")
		_, _ = io.WriteString(w, "x")
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	writeRFC9113RequestHeaders(t, framer, 1, true, nil)

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		switch frame := frame.(type) {
		case *http2.RSTStreamFrame:
			if frame.StreamID == 1 {
				require.Equal(t, http2.ErrCodeProtocol, frame.ErrCode)
				return
			}
		case *http2.MetaHeadersFrame:
			if frame.StreamID == 1 && frame.StreamEnded() {
				t.Fatal("response with a short Content-Length ended normally")
			}
		case *http2.DataFrame:
			if frame.StreamID == 1 && frame.StreamEnded() {
				t.Fatal("response with a short Content-Length ended normally")
			}
		}
	}
}

func TestRFC9113Section8126ResponseContentLengthOverflowResetsStream(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1")
		_, _ = io.WriteString(w, "xx")
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	writeRFC9113RequestHeaders(t, framer, 1, true, nil)

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		switch frame := frame.(type) {
		case *http2.RSTStreamFrame:
			if frame.StreamID == 1 {
				require.Equal(t, http2.ErrCodeProtocol, frame.ErrCode)
				return
			}
		case *http2.MetaHeadersFrame:
			if frame.StreamID == 1 && frame.StreamEnded() {
				t.Fatal("response exceeding Content-Length ended normally")
			}
		case *http2.DataFrame:
			if frame.StreamID == 1 && frame.StreamEnded() {
				t.Fatal("response exceeding Content-Length ended normally")
			}
		}
	}
}

func TestRFC9113Sections65And652UnknownSettingsAreAcknowledgedAndIgnored(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	require.NoError(t, framer.WriteSettingsAck())
	readRFC9113SettingsAck(t, framer)
	require.NoError(t, framer.WriteSettings(http2.Setting{ID: http2.SettingID(0xf001), Val: 1}))
	readRFC9113SettingsAck(t, framer)

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))
	readRFC9113Response(t, framer, 1)
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("valid request after unknown SETTINGS did not reach the handler")
	}
}

func TestRFC9113Section65DuplicateSettingsAreProcessedInOrder(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	framer.ReadMetaHeaders = nil

	require.NoError(t, framer.WriteSettings(
		http2.Setting{ID: http2.SettingHeaderTableSize, Val: 0},
		http2.Setting{ID: http2.SettingHeaderTableSize, Val: 64},
	))
	readRFC9113SettingsAck(t, framer)

	var requestBlock bytes.Buffer
	encoder := hpack.NewEncoder(&requestBlock)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: requestBlock.Bytes(), EndHeaders: true, EndStream: true,
	}))

	var responseBlock []byte
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		switch frame := frame.(type) {
		case *http2.HeadersFrame:
			if frame.StreamID != 1 {
				continue
			}
			responseBlock = append(responseBlock, frame.HeaderBlockFragment()...)
			if frame.HeadersEnded() {
				require.GreaterOrEqual(t, len(responseBlock), 3)
				require.Equal(t, []byte{0x20, 0x3f, 0x21}, responseBlock[:3], "the last duplicate setting value must control the table size")
				return
			}
		case *http2.ContinuationFrame:
			if frame.StreamID != 1 {
				continue
			}
			responseBlock = append(responseBlock, frame.HeaderBlockFragment()...)
			if frame.HeadersEnded() {
				require.GreaterOrEqual(t, len(responseBlock), 3)
				require.Equal(t, []byte{0x20, 0x3f, 0x21}, responseBlock[:3], "the last duplicate setting value must control the table size")
				return
			}
		}
	}
}

func TestRFC9113Section653EachSettingsFrameIsAcknowledged(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	readRFC9113SettingsAck(t, framer)

	require.NoError(t, framer.WriteSettings(http2.Setting{ID: http2.SettingHeaderTableSize, Val: 0}))
	require.NoError(t, framer.WriteSettings(http2.Setting{ID: http2.SettingMaxConcurrentStreams, Val: 1}))
	readRFC9113SettingsAck(t, framer)
	readRFC9113SettingsAck(t, framer)
}

func TestRFC9113Section652MaximumHeaderTableSizeIsAccepted(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	require.NoError(t, framer.WriteSettings(http2.Setting{
		ID:  http2.SettingHeaderTableSize,
		Val: ^uint32(0),
	}))
	readRFC9113SettingsAck(t, framer)
	writeRFC9113RequestHeaders(t, framer, 1, true, nil)
	readRFC9113Response(t, framer, 1)
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("request after maximum SETTINGS_HEADER_TABLE_SIZE was not handled")
	}
}

func TestRFC9113Section652ClientConcurrentStreamLimitIsDirectional(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	require.NoError(t, framer.WriteSettings(http2.Setting{
		ID:  http2.SettingMaxConcurrentStreams,
		Val: 0,
	}))
	readRFC9113SettingsAck(t, framer)
	writeRFC9113RequestHeaders(t, framer, 1, true, nil)
	readRFC9113Response(t, framer, 1)
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("client SETTINGS_MAX_CONCURRENT_STREAMS=0 blocked the client request")
	}
}

func TestRFC9113Section65MoreThan100SettingsAreAcknowledged(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	settings := make([]http2.Setting, 101)
	for index := range settings {
		settings[index] = http2.Setting{ID: http2.SettingID(0xf000 + index), Val: 1}
	}
	require.NoError(t, framer.WriteSettings(settings...))
	readRFC9113SettingsAck(t, framer)
}

func TestRFC9113Section65SettingsOnNonzeroStreamCausesConnectionError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteRawFrame(http2.FrameSettings, 0, 1, nil))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section652ServerNeverEnablesPush(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)

	connection, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", server.Listener.Addr().String(), &tls.Config{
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

	receivedSettings := false
	for {
		frame, readErr := framer.ReadFrame()
		require.NoError(t, readErr)
		settings, ok := frame.(*http2.SettingsFrame)
		if !ok {
			continue
		}
		if settings.IsAck() {
			require.True(t, receivedSettings, "server must send its initial SETTINGS before acknowledging the client's SETTINGS")
			return
		}
		receivedSettings = true
		require.NoError(t, settings.ForeachSetting(func(setting http2.Setting) error {
			if setting.ID == http2.SettingEnablePush {
				require.Zero(t, setting.Val, "a server may only advertise SETTINGS_ENABLE_PUSH with value 0")
			}
			return nil
		}))
	}
}

func TestRFC9113Section652InvalidEnablePushValueCausesProtocolError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	require.NoError(t, framer.WriteSettingsAck())
	readRFC9113SettingsAck(t, framer)
	require.NoError(t, framer.WriteSettings(http2.Setting{
		ID:  http2.SettingEnablePush,
		Val: 2,
	}))
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section652ClientCanDisableServerPush(t *testing.T) {
	testRFC9113ClientEnablePushSetting(t, 0, true)
}

func TestRFC9113Section652ClientCanEnableServerPush(t *testing.T) {
	testRFC9113ClientEnablePushSetting(t, 1, false)
}

func testRFC9113ClientEnablePushSetting(t *testing.T, value uint32, expectNoPush bool) {
	t.Helper()
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	require.NoError(t, framer.WriteSettingsAck())
	readRFC9113SettingsAck(t, framer)
	require.NoError(t, framer.WriteSettings(http2.Setting{
		ID:  http2.SettingEnablePush,
		Val: value,
	}))
	readRFC9113SettingsAck(t, framer)

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))
	responseReceived := false
	for !responseReceived {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if _, ok := frame.(*http2.PushPromiseFrame); ok && expectNoPush {
			t.Fatal("server sent PUSH_PROMISE after the client disabled push")
		}
		if headers, ok := frame.(*http2.MetaHeadersFrame); ok && headers.StreamID == 1 {
			for _, field := range headers.Fields {
				if field.Name == ":status" {
					require.Equal(t, "204", field.Value)
					responseReceived = true
				}
			}
		}
	}
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatalf("request after SETTINGS_ENABLE_PUSH=%d was not handled", value)
	}
}

func TestRFC9113Section84ClientPushPromiseCausesConnectionProtocolError(t *testing.T) {
	handlerStarted := make(chan struct{})
	releaseHandler := make(chan struct{})
	server := newConfiguredRFC9113Server(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(handlerStarted)
		<-releaseHandler
	}), nil)
	t.Cleanup(func() { close(releaseHandler) })
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	writeRFC9113RequestHeaders(t, framer, 1, true, nil)
	select {
	case <-handlerStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("request handler did not start")
	}
	var promisedRequest bytes.Buffer
	encoder := hpack.NewEncoder(&promisedRequest)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WritePushPromise(http2.PushPromiseParam{
		StreamID:      1,
		PromiseID:     2,
		BlockFragment: promisedRequest.Bytes(),
		EndHeaders:    true,
	}))
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
		if reset, ok := frame.(*http2.RSTStreamFrame); ok && reset.StreamID == 1 {
			t.Fatalf("client PUSH_PROMISE caused stream reset %v instead of a connection error", reset.ErrCode)
		}
	}
}

func TestRFC9113Section65SettingsAckWithPayloadCausesFrameSizeError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteRawFrame(http2.FrameSettings, http2.FlagSettingsAck, 0, make([]byte, 6)))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeFrameSize, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section65SettingsPayloadMustContainCompleteEntries(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteRawFrame(http2.FrameSettings, 0, 0, make([]byte, 5)))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeFrameSize, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section68GoAwayOnNonzeroStreamCausesConnectionError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteRawFrame(http2.FrameGoAway, 0, 1, make([]byte, 8)))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section68ValidGoAwayAllowsActiveStreamToFinish(t *testing.T) {
	requestStarted := make(chan struct{})
	releaseResponse := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(requestStarted)
		<-releaseResponse
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	writeRFC9113RequestHeaders(t, framer, 1, true, nil)
	select {
	case <-requestStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach the handler")
	}

	require.NoError(t, framer.WriteGoAway(0, http2.ErrCodeNo, nil))
	goAwayReceived := false
	for !goAwayReceived {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeNo, goAway.ErrCode)
			goAwayReceived = true
		}
	}

	close(releaseResponse)
	readRFC9113Response(t, framer, 1)
}

func TestRFC9113Section68GoAwayKeepsHPACKSynchronizedForDiscardedStreams(t *testing.T) {
	requestStarted := make(chan struct{})
	observedTrailer := make(chan string, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(requestStarted)
		_, _ = io.Copy(io.Discard, r.Body)
		observedTrailer <- r.Trailer.Get("x-dynamic")
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	writeHeaders := func(streamID uint32, endStream bool, fields ...hpack.HeaderField) {
		block.Reset()
		for _, field := range fields {
			require.NoError(t, encoder.WriteField(field))
		}
		require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
			StreamID: streamID, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: endStream,
		}))
	}
	writeHeaders(1, false,
		hpack.HeaderField{Name: ":method", Value: http.MethodPost},
		hpack.HeaderField{Name: ":scheme", Value: "https"},
		hpack.HeaderField{Name: ":authority", Value: "example.test"},
		hpack.HeaderField{Name: ":path", Value: "/"},
		hpack.HeaderField{Name: "trailer", Value: "x-dynamic"},
	)
	select {
	case <-requestStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach the handler")
	}

	require.NoError(t, framer.WriteGoAway(0, http2.ErrCodeNo, nil))
	goAwayReceived := false
	for !goAwayReceived {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeNo, goAway.ErrCode)
			goAwayReceived = true
		}
	}

	writeHeaders(3, true,
		hpack.HeaderField{Name: ":method", Value: http.MethodGet},
		hpack.HeaderField{Name: ":scheme", Value: "https"},
		hpack.HeaderField{Name: ":authority", Value: "example.test"},
		hpack.HeaderField{Name: ":path", Value: "/discarded"},
		hpack.HeaderField{Name: "x-dynamic", Value: "synchronized"},
	)
	writeHeaders(1, true, hpack.HeaderField{Name: "x-dynamic", Value: "synchronized"})
	readRFC9113Response(t, framer, 1)
	select {
	case value := <-observedTrailer:
		require.Equal(t, "synchronized", value)
	case <-time.After(5 * time.Second):
		t.Fatal("active stream did not observe the trailer decoded after the discarded stream")
	}
}

func TestRFC9113Section68GoAwayMustContainFixedFields(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteRawFrame(http2.FrameGoAway, 0, 0, make([]byte, 7)))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeFrameSize, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section68GoAwayReservedLastStreamIDBitIsIgnored(t *testing.T) {
	frameBytes := []byte{
		0, 0, 8, byte(http2.FrameGoAway), 0, 0, 0, 0, 0,
		0x80, 0, 0, 1, 0, 0, 0, 0,
	}
	framer := http2.NewFramer(nil, bytes.NewReader(frameBytes))
	frame, err := framer.ReadFrame()
	require.NoError(t, err)
	goAway, ok := frame.(*http2.GoAwayFrame)
	require.True(t, ok)
	require.Equal(t, uint32(1), goAway.LastStreamID)
}

func TestRFC9113Section652InitialWindowSizeOverflowCausesFlowControlError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	require.NoError(t, framer.WriteSettingsAck())
	readRFC9113SettingsAck(t, framer)
	require.NoError(t, framer.WriteSettings(http2.Setting{
		ID:  http2.SettingInitialWindowSize,
		Val: 1 << 31,
	}))
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeFlowControl, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section652ValidInitialWindowSizeBoundariesAreAccepted(t *testing.T) {
	for _, testCase := range []struct {
		name  string
		value uint32
	}{
		{name: "minimum", value: 0},
		{name: "maximum", value: (1 << 31) - 1},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			called := make(chan struct{}, 1)
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				called <- struct{}{}
				w.WriteHeader(http.StatusNoContent)
			}))
			configureRFC9113TestServer(t, server)
			t.Cleanup(server.Close)
			_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

			require.NoError(t, framer.WriteSettings(http2.Setting{
				ID:  http2.SettingInitialWindowSize,
				Val: testCase.value,
			}))
			readRFC9113SettingsAck(t, framer)
			writeRFC9113RequestHeaders(t, framer, 1, true, nil)
			readRFC9113Response(t, framer, 1)
			select {
			case <-called:
			case <-time.After(5 * time.Second):
				t.Fatalf("request after valid SETTINGS_INITIAL_WINDOW_SIZE=%d was not handled", testCase.value)
			}
		})
	}
}

func TestRFC9113Section652SmallMaxFrameSizeCausesProtocolError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	require.NoError(t, framer.WriteSettingsAck())
	readRFC9113SettingsAck(t, framer)
	require.NoError(t, framer.WriteSettings(http2.Setting{
		ID:  http2.SettingMaxFrameSize,
		Val: 16383,
	}))
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section652LargeMaxFrameSizeCausesProtocolError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	require.NoError(t, framer.WriteSettings(http2.Setting{
		ID:  http2.SettingMaxFrameSize,
		Val: 1 << 24,
	}))
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section652ValidMaxFrameSizeBoundariesAreAccepted(t *testing.T) {
	for _, testCase := range []struct {
		name  string
		value uint32
	}{
		{name: "minimum", value: 1 << 14},
		{name: "maximum", value: (1 << 24) - 1},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			called := make(chan struct{}, 1)
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				called <- struct{}{}
				w.WriteHeader(http.StatusNoContent)
			}))
			configureRFC9113TestServer(t, server)
			t.Cleanup(server.Close)
			_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

			require.NoError(t, framer.WriteSettings(http2.Setting{
				ID:  http2.SettingMaxFrameSize,
				Val: testCase.value,
			}))
			readRFC9113SettingsAck(t, framer)
			writeRFC9113RequestHeaders(t, framer, 1, true, nil)
			readRFC9113Response(t, framer, 1)
			select {
			case <-called:
			case <-time.After(5 * time.Second):
				t.Fatalf("request after valid SETTINGS_MAX_FRAME_SIZE=%d was not handled", testCase.value)
			}
		})
	}
}

func TestRFC9113Section64ResetOnStreamZeroCausesConnectionError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	framer.AllowIllegalWrites = true
	require.NoError(t, framer.WriteRSTStream(0, http2.ErrCodeCancel))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section64ResetOnIdleStreamCausesConnectionError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteRSTStream(1, http2.ErrCodeCancel))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section64ResetMustBeFourBytes(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteRawFrame(http2.FrameRSTStream, 0, 1, make([]byte, 3)))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeFrameSize, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section7UnknownResetErrorCodeKeepsConnectionUsable(t *testing.T) {
	requestCount := atomic.Int32{}
	activeRequestStarted := make(chan struct{})
	activeRequestCanceled := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requestCount.Add(1) == 1 {
			close(activeRequestStarted)
			<-r.Context().Done()
			close(activeRequestCanceled)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	writeRFC9113RequestHeaders(t, framer, 1, true, nil)
	select {
	case <-activeRequestStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("active request did not reach the handler")
	}
	require.NoError(t, framer.WriteRSTStream(1, http2.ErrCode(0xdeadbeef)))
	select {
	case <-activeRequestCanceled:
	case <-time.After(5 * time.Second):
		t.Fatal("unknown RST_STREAM error code did not cancel the active request")
	}

	writeRFC9113RequestHeaders(t, framer, 3, true, nil)
	readRFC9113Response(t, framer, 3)
}

func TestRFC9113Section67PingIsAcknowledgedWithMatchingPayload(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	payload := [8]byte{0x61, 0x70, 0x69, 0x2d, 0x70, 0x69, 0x6e, 0x67}
	require.NoError(t, framer.WritePing(false, payload))
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			t.Fatalf("HTTP/2 connection closed after PING with %v", goAway.ErrCode)
		}
		ping, ok := frame.(*http2.PingFrame)
		if !ok {
			continue
		}
		require.True(t, ping.IsAck(), "PING response must set ACK")
		require.Equal(t, payload, ping.Data)
		return
	}
}

func TestRFC9113Section610InterleavedFrameDuringHeaderBlockCausesProtocolError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: []byte{0x82}, EndStream: false,
	}))
	require.NoError(t, framer.WritePing(false, [8]byte{1, 2, 3, 4, 5, 6, 7, 8}))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section610ContinuationOnDifferentStreamCausesProtocolError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: []byte{0x82},
	}))
	require.NoError(t, framer.WriteRawFrame(http2.FrameContinuation,
		http2.FlagContinuationEndHeaders, 3, []byte{0x82}))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section610ContinuationOnStreamZeroCausesConnectionError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteRawFrame(http2.FrameContinuation, http2.FlagContinuationEndHeaders, 0, nil))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Sections541And67PingOnNonzeroStreamCausesConnectionError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteRawFrame(http2.FramePing, 0, 1, make([]byte, 8)))

	goAwayReceived := false
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			if networkErr, ok := err.(net.Error); ok {
				require.False(t, networkErr.Timeout(), "a reported connection error must close before the deadline")
			}
			require.True(t, errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed), "a reported connection error must close the connection")
			break
		}
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			goAwayReceived = true
		}
	}
	require.True(t, goAwayReceived, "invalid PING stream identifier must cause GOAWAY before closure")
}

func TestRFC9113Section67PingMustBeEightBytes(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteRawFrame(http2.FramePing, 0, 0, make([]byte, 7)))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeFrameSize, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section691ZeroWindowUpdateErrorsHaveCorrectScope(t *testing.T) {
	t.Run("idle-stream WINDOW_UPDATE causes GOAWAY", func(t *testing.T) {
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		configureRFC9113TestServer(t, server)
		t.Cleanup(server.Close)
		_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
		require.NoError(t, framer.WriteWindowUpdate(1, 1))

		for {
			frame, err := framer.ReadFrame()
			require.NoError(t, err)
			if goAway, ok := frame.(*http2.GoAwayFrame); ok {
				require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
				return
			}
		}
	})

	t.Run("connection-level WINDOW_UPDATE causes GOAWAY", func(t *testing.T) {
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		configureRFC9113TestServer(t, server)
		t.Cleanup(server.Close)
		_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
		framer.AllowIllegalWrites = true
		require.NoError(t, framer.WriteWindowUpdate(0, 0))

		for {
			frame, err := framer.ReadFrame()
			require.NoError(t, err)
			if goAway, ok := frame.(*http2.GoAwayFrame); ok {
				require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
				return
			}
		}
	})

	t.Run("connection-level WINDOW_UPDATE overflow causes FLOW_CONTROL_ERROR", func(t *testing.T) {
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		configureRFC9113TestServer(t, server)
		t.Cleanup(server.Close)
		_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
		require.NoError(t, framer.WriteWindowUpdate(0, 1<<31-1))

		for {
			frame, err := framer.ReadFrame()
			require.NoError(t, err)
			if goAway, ok := frame.(*http2.GoAwayFrame); ok {
				require.Equal(t, http2.ErrCodeFlowControl, goAway.ErrCode)
				return
			}
		}
	})

	t.Run("stream-level WINDOW_UPDATE causes RST_STREAM", func(t *testing.T) {
		handlerStarted := make(chan struct{}, 1)
		releaseHandler := make(chan struct{})
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			handlerStarted <- struct{}{}
			<-releaseHandler
			w.WriteHeader(http.StatusNoContent)
		}))
		configureRFC9113TestServer(t, server)
		t.Cleanup(server.Close)
		defer close(releaseHandler)
		_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

		var block bytes.Buffer
		encoder := hpack.NewEncoder(&block)
		for _, field := range []hpack.HeaderField{
			{Name: ":method", Value: http.MethodGet},
			{Name: ":scheme", Value: "https"},
			{Name: ":authority", Value: "example.test"},
			{Name: ":path", Value: "/"},
		} {
			require.NoError(t, encoder.WriteField(field))
		}
		require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
			StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
		}))
		select {
		case <-handlerStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("request did not reach the handler before WINDOW_UPDATE")
		}

		framer.AllowIllegalWrites = true
		require.NoError(t, framer.WriteWindowUpdate(1, 0))
		for {
			frame, err := framer.ReadFrame()
			require.NoError(t, err)
			if goAway, ok := frame.(*http2.GoAwayFrame); ok {
				t.Fatalf("stream-level WINDOW_UPDATE closed the connection with %v", goAway.ErrCode)
			}
			if reset, ok := frame.(*http2.RSTStreamFrame); ok && reset.StreamID == 1 {
				require.Equal(t, http2.ErrCodeProtocol, reset.ErrCode)
				return
			}
		}
	})

	t.Run("stream-level WINDOW_UPDATE overflow causes FLOW_CONTROL_ERROR", func(t *testing.T) {
		handlerStarted := make(chan struct{}, 1)
		releaseHandler := make(chan struct{})
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			handlerStarted <- struct{}{}
			<-releaseHandler
			w.WriteHeader(http.StatusNoContent)
		}))
		configureRFC9113TestServer(t, server)
		t.Cleanup(server.Close)
		defer close(releaseHandler)
		_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

		var block bytes.Buffer
		encoder := hpack.NewEncoder(&block)
		for _, field := range []hpack.HeaderField{
			{Name: ":method", Value: http.MethodGet},
			{Name: ":scheme", Value: "https"},
			{Name: ":authority", Value: "example.test"},
			{Name: ":path", Value: "/"},
		} {
			require.NoError(t, encoder.WriteField(field))
		}
		require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
			StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
		}))
		select {
		case <-handlerStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("request did not reach the handler before WINDOW_UPDATE")
		}

		require.NoError(t, framer.WriteWindowUpdate(1, 1<<31-1))
		for {
			frame, err := framer.ReadFrame()
			require.NoError(t, err)
			if goAway, ok := frame.(*http2.GoAwayFrame); ok {
				t.Fatalf("stream-level WINDOW_UPDATE closed the connection with %v", goAway.ErrCode)
			}
			if reset, ok := frame.(*http2.RSTStreamFrame); ok && reset.StreamID == 1 {
				require.Equal(t, http2.ErrCodeFlowControl, reset.ErrCode)
				return
			}
		}
	})
}

func TestRFC9113Section61DataOnStreamZeroCausesConnectionError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	framer.AllowIllegalWrites = true
	require.NoError(t, framer.WriteData(0, true, []byte("invalid")))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section61DataOnIdleStreamCausesConnectionError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	framer.AllowIllegalWrites = true
	require.NoError(t, framer.WriteData(1, true, []byte("invalid")))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section51DataOnHalfClosedRemoteStreamCausesStreamClosed(t *testing.T) {
	assertRFC9113HalfClosedRemoteStreamError(t, func(framer *http2.Framer) error {
		return framer.WriteData(1, true, []byte("late data"))
	})
}

func TestRFC9113Section51HeadersOnHalfClosedRemoteStreamCausesStreamClosed(t *testing.T) {
	assertRFC9113HalfClosedRemoteStreamError(t, func(framer *http2.Framer) error {
		return framer.WriteHeaders(http2.HeadersFrameParam{
			StreamID: 1, BlockFragment: []byte{0x82}, EndHeaders: true,
		})
	})
}

func assertRFC9113HalfClosedRemoteStreamError(t *testing.T, sendFrame func(*http2.Framer) error) {
	t.Helper()
	handlerStarted := make(chan struct{}, 1)
	finishResponse := make(chan struct{})
	defer close(finishResponse)
	server := newConfiguredRFC9113Server(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerStarted <- struct{}{}
		<-finishResponse
		w.WriteHeader(http.StatusNoContent)
	}), nil)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	writeRFC9113RequestHeaders(t, framer, 1, true, nil)
	select {
	case <-handlerStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("request handler did not start")
	}
	require.NoError(t, sendFrame(framer))

	streamClosed := false
	for !streamClosed {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		switch frame := frame.(type) {
		case *http2.GoAwayFrame:
			t.Fatalf("frame on a half-closed remote stream closed the connection with %v", frame.ErrCode)
		case *http2.RSTStreamFrame:
			if frame.StreamID == 1 {
				require.Equal(t, http2.ErrCodeStreamClosed, frame.ErrCode)
				streamClosed = true
			}
		}
	}

	ping := [8]byte{'p', 'i', 'n', 'g', 'p', 'i', 'n', 'g'}
	require.NoError(t, framer.WritePing(false, ping))
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		switch frame := frame.(type) {
		case *http2.GoAwayFrame:
			t.Fatalf("connection did not survive the stream error: %v", frame.ErrCode)
		case *http2.PingFrame:
			if frame.IsAck() {
				require.Equal(t, ping, frame.Data)
				return
			}
		}
	}
}

func TestRFC9113Section61DataPaddingCannotExceedPayload(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true,
	}))
	require.NoError(t, framer.WriteRawFrame(http2.FrameData, http2.FlagDataPadded, 1, []byte{1}))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section69WindowUpdateMustBeFourBytes(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteRawFrame(http2.FrameWindowUpdate, 0, 0, make([]byte, 3)))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeFrameSize, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section69DataExceedingStreamWindowCausesFlowControlError(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-release
	}))
	configureRFC9113TestServer(t, server, &http.HTTP2Config{
		MaxReceiveBufferPerConnection: 1 << 20,
		MaxReceiveBufferPerStream:     65536,
	})
	t.Cleanup(func() {
		close(release)
	})
	t.Cleanup(server.Close)

	_, framer, settings := openRFC9113ConnectionWithSettings(t, server.Listener.Addr().String())
	streamWindow := uint32(0)
	require.NoError(t, settings.ForeachSetting(func(setting http2.Setting) error {
		if setting.ID == http2.SettingInitialWindowSize {
			streamWindow = setting.Val
		}
		return nil
	}))
	require.Equal(t, uint32(65536), streamWindow)

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodPost},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true,
	}))
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("request handler did not start")
	}

	remaining := streamWindow + 1
	for remaining > 0 {
		payloadSize := remaining
		if payloadSize > 1<<14 {
			payloadSize = 1 << 14
		}
		require.NoError(t, framer.WriteData(1, false, make([]byte, payloadSize)))
		remaining -= payloadSize
	}
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		rst, ok := frame.(*http2.RSTStreamFrame)
		if ok && rst.StreamID == 1 {
			require.Equal(t, http2.ErrCodeFlowControl, rst.ErrCode)
			return
		}
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			t.Fatalf("expected stream FLOW_CONTROL_ERROR, got connection error %v", goAway.ErrCode)
		}
	}
}

func TestRFC9113Section692PaddedDataCountsTowardStreamWindow(t *testing.T) {
	const (
		framePayloadLen = 1 << 14
		paddingLen      = 255
		streamWindow    = framePayloadLen - paddingLen - 1
	)
	started := make(chan struct{})
	release := make(chan struct{})
	server := newConfiguredRFC9113Server(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-release
	}), &http.HTTP2Config{
		MaxReceiveBufferPerConnection: 1 << 20,
		MaxReceiveBufferPerStream:     streamWindow,
	})
	t.Cleanup(func() { close(release) })

	_, framer, settings := openRFC9113ConnectionWithSettings(t, server.Listener.Addr().String())
	var advertisedWindow uint32
	require.NoError(t, settings.ForeachSetting(func(setting http2.Setting) error {
		if setting.ID == http2.SettingInitialWindowSize {
			advertisedWindow = setting.Val
		}
		return nil
	}))
	require.Equal(t, uint32(streamWindow), advertisedWindow)
	writeRFC9113RequestHeaders(t, framer, 1, false, nil)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("request handler did not start")
	}

	payload := make([]byte, framePayloadLen)
	payload[0] = paddingLen
	require.Equal(t, streamWindow, len(payload)-int(payload[0])-1)
	require.Greater(t, len(payload), streamWindow)
	require.NoError(t, framer.WriteRawFrame(http2.FrameData, http2.FlagDataPadded, 1, payload))
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		switch frame := frame.(type) {
		case *http2.GoAwayFrame:
			t.Fatalf("padded DATA exceeding the stream window caused connection error %v", frame.ErrCode)
		case *http2.RSTStreamFrame:
			if frame.StreamID == 1 {
				require.Equal(t, http2.ErrCodeFlowControl, frame.ErrCode)
				return
			}
		}
	}
}

func TestRFC9113Sections521And522And692ClientWindowReductionPausesServerData(t *testing.T) {
	const responseBody = "flow-ok"
	handlerStarted := make(chan struct{})
	releaseResponse := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseResponse) }) }
	writeDone := make(chan error, 1)
	server := newConfiguredRFC9113Server(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(handlerStarted)
		<-releaseResponse
		flusher := w.(http.Flusher)
		w.WriteHeader(http.StatusOK)
		flusher.Flush()
		_, err := io.WriteString(w, responseBody)
		if err == nil {
			flusher.Flush()
		}
		writeDone <- err
	}), &http.HTTP2Config{
		MaxReceiveBufferPerConnection: 1 << 20,
		MaxReceiveBufferPerStream:     65536,
	})
	t.Cleanup(release)

	_, framer, _ := openRFC9113ConnectionWithSettings(t, server.Listener.Addr().String())
	readRFC9113SettingsAck(t, framer)
	writeRFC9113RequestHeaders(t, framer, 1, true, nil)
	select {
	case <-handlerStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("request handler did not start")
	}
	require.NoError(t, framer.WriteSettings(http2.Setting{
		ID:  http2.SettingInitialWindowSize,
		Val: 0,
	}))
	readRFC9113SettingsAck(t, framer)
	release()

	ping := [8]byte{'p', 'i', 'n', 'g', 'p', 'i', 'n', 'g'}
	require.NoError(t, framer.WritePing(false, ping))
	responseHeaders := false
	pingAck := false
	for !pingAck || !responseHeaders {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		switch frame := frame.(type) {
		case *http2.GoAwayFrame:
			t.Fatalf("window reduction caused connection error %v", frame.ErrCode)
		case *http2.RSTStreamFrame:
			if frame.StreamID == 1 {
				t.Fatalf("window reduction reset the active response stream with %v", frame.ErrCode)
			}
		case *http2.MetaHeadersFrame:
			if frame.StreamID == 1 {
				responseHeaders = true
			}
		case *http2.DataFrame:
			if frame.StreamID == 1 && len(frame.Data()) > 0 {
				t.Fatal("server sent response DATA while the stream window was zero")
			}
		case *http2.PingFrame:
			if frame.IsAck() {
				require.Equal(t, ping, frame.Data)
				pingAck = true
			}
		}
	}
	require.NoError(t, framer.WriteWindowUpdate(1, uint32(len(responseBody))))

	var responseData []byte
	responseEnded := false
	for !responseEnded {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		switch frame := frame.(type) {
		case *http2.GoAwayFrame:
			t.Fatalf("window update caused connection error %v", frame.ErrCode)
		case *http2.RSTStreamFrame:
			if frame.StreamID == 1 {
				t.Fatalf("window update failed to resume the response: %v", frame.ErrCode)
			}
		case *http2.DataFrame:
			if frame.StreamID == 1 {
				responseData = append(responseData, frame.Data()...)
				responseEnded = frame.StreamEnded()
			}
		}
	}
	require.Equal(t, responseBody, string(responseData))
	select {
	case err := <-writeDone:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not finish after the response window reopened")
	}
}

func TestRFC9113Section693InFlightDataAfterInitialWindowReductionUsesValidOutcome(t *testing.T) {
	const bodySize = 60 * 1024
	received := make(chan []byte, 1)
	server := newConfiguredRFC9113Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err == nil {
			received <- body
		}
		w.WriteHeader(http.StatusNoContent)
	}), &http.HTTP2Config{
		MaxReceiveBufferPerConnection: 1 << 20,
		MaxReceiveBufferPerStream:     16 << 10,
	})

	connection, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", server.Listener.Addr().String(), &tls.Config{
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
	framer.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	require.NoError(t, framer.WriteSettings())
	writeRFC9113RequestHeaders(t, framer, 1, false, nil)
	remaining := bodySize
	for remaining > 0 {
		chunkSize := remaining
		if chunkSize > 1<<14 {
			chunkSize = 1 << 14
		}
		remaining -= chunkSize
		require.NoError(t, framer.WriteData(1, remaining == 0, make([]byte, chunkSize)))
	}

	var initialWindow uint32
	streamReset := false
	for initialWindow == 0 {
		frame, readErr := framer.ReadFrame()
		require.NoError(t, readErr)
		switch frame := frame.(type) {
		case *http2.GoAwayFrame:
			t.Fatalf("in-flight DATA caused connection error %v", frame.ErrCode)
		case *http2.RSTStreamFrame:
			if frame.StreamID == 1 {
				require.Equal(t, http2.ErrCodeFlowControl, frame.ErrCode)
				streamReset = true
			}
		case *http2.SettingsFrame:
			if frame.IsAck() {
				continue
			}
			require.NoError(t, frame.ForeachSetting(func(setting http2.Setting) error {
				if setting.ID == http2.SettingInitialWindowSize {
					initialWindow = setting.Val
				}
				return nil
			}))
		}
	}
	require.Equal(t, uint32(16<<10), initialWindow)
	if !streamReset {
		responseReceived := false
		for !responseReceived {
			frame, readErr := framer.ReadFrame()
			require.NoError(t, readErr)
			switch frame := frame.(type) {
			case *http2.GoAwayFrame:
				t.Fatalf("in-flight DATA caused connection error %v", frame.ErrCode)
			case *http2.RSTStreamFrame:
				if frame.StreamID == 1 {
					require.Equal(t, http2.ErrCodeFlowControl, frame.ErrCode)
					streamReset = true
					responseReceived = true
				}
			case *http2.MetaHeadersFrame:
				if frame.StreamID == 1 {
					for _, field := range frame.Fields {
						if field.Name == ":status" {
							require.Equal(t, "204", field.Value)
							responseReceived = true
						}
					}
				}
			}
		}
	}
	if !streamReset {
		select {
		case body := <-received:
			require.Len(t, body, bodySize)
		case <-time.After(5 * time.Second):
			t.Fatal("server response arrived before it finished reading in-flight DATA")
		}
	}

	ping := [8]byte{'p', 'i', 'n', 'g', 'p', 'i', 'n', 'g'}
	require.NoError(t, framer.WritePing(false, ping))
	for {
		frame, readErr := framer.ReadFrame()
		require.NoError(t, readErr)
		switch frame := frame.(type) {
		case *http2.GoAwayFrame:
			t.Fatalf("connection did not survive the in-flight DATA outcome: %v", frame.ErrCode)
		case *http2.PingFrame:
			if frame.IsAck() {
				require.Equal(t, ping, frame.Data)
				return
			}
		}
	}
}

func TestRFC9113Section691ConnectionWindowViolationCausesConnectionError(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	server := newConfiguredRFC9113Server(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		started <- struct{}{}
		<-release
	}), &http.HTTP2Config{
		MaxReceiveBufferPerConnection: 65536,
		MaxReceiveBufferPerStream:     1 << 20,
	})
	t.Cleanup(func() {
		close(release)
	})

	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	for _, streamID := range []uint32{1, 3} {
		writeRFC9113RequestHeaders(t, framer, streamID, false, nil)
	}
	for range 2 {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("request handler did not start")
		}
	}
	for _, data := range []struct {
		streamID uint32
		size     uint32
	}{{streamID: 1, size: 32768}, {streamID: 3, size: 32769}} {
		remaining := data.size
		for remaining > 0 {
			chunkSize := remaining
			if chunkSize > 1<<14 {
				chunkSize = 1 << 14
			}
			require.NoError(t, framer.WriteData(data.streamID, false, make([]byte, chunkSize)))
			remaining -= chunkSize
		}
	}
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		switch frame := frame.(type) {
		case *http2.GoAwayFrame:
			require.Equal(t, http2.ErrCodeFlowControl, frame.ErrCode)
			return
		case *http2.RSTStreamFrame:
			t.Fatalf("stream %d reset with %v instead of connection GOAWAY", frame.StreamID, frame.ErrCode)
		}
	}
}

func TestRFC9113Sections512And64LateResetKeepsConnectionUsable(t *testing.T) {
	server := newConfiguredRFC9113Server(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), nil)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	writeRFC9113RequestHeaders(t, framer, 1, true, []hpack.HeaderField{{Name: "X-Uppercase", Value: "invalid"}})
	require.NoError(t, framer.WriteRSTStream(1, http2.ErrCodeCancel))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		switch frame := frame.(type) {
		case *http2.GoAwayFrame:
			t.Fatalf("late reset closed the connection with %v", frame.ErrCode)
		case *http2.RSTStreamFrame:
			if frame.StreamID == 1 {
				require.Equal(t, http2.ErrCodeProtocol, frame.ErrCode)
				writeRFC9113RequestHeaders(t, framer, 3, true, nil)
				readRFC9113Response(t, framer, 3)
				return
			}
		}
	}
}

func TestRFC9113Section542ServerDoesNotRespondToReset(t *testing.T) {
	requestStarted := make(chan struct{}, 1)
	server := newConfiguredRFC9113Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-cancel") == "yes" {
			requestStarted <- struct{}{}
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}), nil)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	writeRFC9113RequestHeaders(t, framer, 1, true, []hpack.HeaderField{{Name: "x-cancel", Value: "yes"}})
	select {
	case <-requestStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("request on stream 1 did not reach the handler")
	}
	require.NoError(t, framer.WriteRSTStream(1, http2.ErrCodeCancel))
	writeRFC9113RequestHeaders(t, framer, 3, true, nil)

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		switch frame := frame.(type) {
		case *http2.GoAwayFrame:
			t.Fatalf("client reset closed the connection with %v", frame.ErrCode)
		case *http2.RSTStreamFrame:
			if frame.StreamID == 1 {
				t.Fatalf("server responded to client RST_STREAM with RST_STREAM %v", frame.ErrCode)
			}
		case *http2.MetaHeadersFrame:
			if frame.StreamID == 3 {
				for _, field := range frame.Fields {
					if field.Name == ":status" {
						require.Equal(t, "204", field.Value)
						return
					}
				}
				t.Fatal("stream 3 response omitted :status")
			}
		}
	}
}

func TestRFC9113Section62HeadersOnStreamZeroCausesConnectionError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	framer.AllowIllegalWrites = true
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 0, BlockFragment: []byte{0x82}, EndHeaders: true, EndStream: true,
	}))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section62HeadersPaddingCannotExceedPayload(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteRawFrame(http2.FrameHeaders,
		http2.FlagHeadersPadded|http2.FlagHeadersEndHeaders, 1, []byte{1}))

	var reset *http2.RSTStreamFrame
	for reset == nil {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		reset, _ = frame.(*http2.RSTStreamFrame)
	}
	require.Equal(t, uint32(1), reset.StreamID)
	require.Equal(t, http2.ErrCodeProtocol, reset.ErrCode)

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 3, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))
	readRFC9113Response(t, framer, 3)
}

func TestRFC9113Sections42And62HeadersTruncatedMandatoryFieldsCauseFrameSizeError(t *testing.T) {
	tests := []struct {
		name    string
		flags   http2.Flags
		payload []byte
	}{
		{name: "missing Pad Length", flags: http2.FlagHeadersPadded | http2.FlagHeadersEndHeaders},
		{name: "truncated priority dependency", flags: http2.FlagHeadersPriority | http2.FlagHeadersEndHeaders, payload: []byte{0, 0, 0}},
		{name: "missing priority weight", flags: http2.FlagHeadersPriority | http2.FlagHeadersEndHeaders, payload: []byte{0, 0, 0, 0}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			configureRFC9113TestServer(t, server)
			t.Cleanup(server.Close)
			_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
			require.NoError(t, framer.WriteRawFrame(http2.FrameHeaders, tt.flags, 1, tt.payload))

			for {
				frame, err := framer.ReadFrame()
				require.NoError(t, err)
				if goAway, ok := frame.(*http2.GoAwayFrame); ok {
					require.Equal(t, http2.ErrCodeFrameSize, goAway.ErrCode)
					return
				}
			}
		})
	}
}

func TestRFC9113Section63PriorityOnStreamZeroCausesConnectionError(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	framer.AllowIllegalWrites = true
	require.NoError(t, framer.WritePriority(0, http2.PriorityParam{Weight: 16}))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
	}
}

func TestRFC9113Section63PriorityMustBeFiveBytes(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteRawFrame(http2.FramePriority, 0, 1, make([]byte, 4)))

	streamReset := false
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			t.Fatalf("malformed PRIORITY closed the connection with %v", goAway.ErrCode)
		}
		if reset, ok := frame.(*http2.RSTStreamFrame); ok && reset.StreamID == 1 {
			require.Equal(t, http2.ErrCodeFrameSize, reset.ErrCode)
			streamReset = true
			break
		}
	}
	require.True(t, streamReset, "a malformed PRIORITY payload on a nonzero stream requires a stream-level FRAME_SIZE_ERROR")

	writeRFC9113RequestHeaders(t, framer, 3, true, nil)
	responseReceived := false
	for !responseReceived {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			t.Fatalf("connection closed after resetting the malformed PRIORITY stream with %v", goAway.ErrCode)
		}
		if headers, ok := frame.(*http2.MetaHeadersFrame); ok && headers.StreamID == 3 {
			for _, field := range headers.Fields {
				if field.Name == ":status" {
					require.Equal(t, "204", field.Value)
					responseReceived = true
				}
			}
		}
	}
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("valid request on stream 3 did not reach the handler after PRIORITY reset")
	}
}

func TestRFC9113Section63PriorityDoesNotChangeStreamState(t *testing.T) {
	for _, streamState := range []string{"idle", "closed"} {
		t.Run(streamState, func(t *testing.T) {
			var handled atomic.Int32
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				handled.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			configureRFC9113TestServer(t, server)
			t.Cleanup(server.Close)
			_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

			var block bytes.Buffer
			encoder := hpack.NewEncoder(&block)
			writeRequest := func(streamID uint32) {
				block.Reset()
				for _, field := range []hpack.HeaderField{
					{Name: ":method", Value: http.MethodGet},
					{Name: ":scheme", Value: "https"},
					{Name: ":authority", Value: "example.test"},
					{Name: ":path", Value: "/"},
				} {
					require.NoError(t, encoder.WriteField(field))
				}
				require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
					StreamID: streamID, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
				}))
			}

			if streamState == "closed" {
				writeRequest(1)
				readRFC9113Response(t, framer, 1)
			}
			require.NoError(t, framer.WritePriority(1, http2.PriorityParam{Weight: 16}))
			if streamState == "idle" {
				writeRequest(1)
				readRFC9113Response(t, framer, 1)
			} else {
				writeRequest(1)
				protocolError := false
				for !protocolError {
					frame, err := framer.ReadFrame()
					require.NoError(t, err)
					if goAway, ok := frame.(*http2.GoAwayFrame); ok {
						require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
						protocolError = true
					}
				}
				require.EqualValues(t, 1, handled.Load(), "reusing a closed client stream ID must not reach the handler")
			}

			require.EqualValues(t, 1, handled.Load(), "PRIORITY on an idle or closed stream must not change the handler-visible state")
		})
	}
}

func TestRFC9113Section511ClientStreamIDsMustIncrease(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	writeRequest := func(streamID uint32) {
		block.Reset()
		for _, field := range []hpack.HeaderField{
			{Name: ":method", Value: http.MethodGet},
			{Name: ":scheme", Value: "https"},
			{Name: ":authority", Value: "example.test"},
			{Name: ":path", Value: "/"},
		} {
			require.NoError(t, encoder.WriteField(field))
		}
		require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
			StreamID: streamID, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
		}))
	}
	writeRequest(3)
	readRFC9113Response(t, framer, 3)
	writeRequest(1)

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			return
		}
		if reset, ok := frame.(*http2.RSTStreamFrame); ok && reset.StreamID == 1 {
			t.Fatalf("lower client stream ID was reset with %v instead of causing GOAWAY", reset.ErrCode)
		}
	}
}

func TestRFC9113Section511ClientStreamIDsMustBeOdd(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	framer.AllowIllegalWrites = true

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 2, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))

	gotGoAway := false
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeProtocol, goAway.ErrCode)
			gotGoAway = true
			break
		}
	}
	require.True(t, gotGoAway, "an even client stream identifier must cause GOAWAY")
	select {
	case <-called:
		t.Fatal("a request on a server-initiated stream ID must not reach the handler")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestRFC9113Section512ConcurrentStreamLimitIsEnforced(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		started <- struct{}{}
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server, &http.HTTP2Config{MaxConcurrentStreams: 1})
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })

	_, framer, settings := openRFC9113ConnectionWithSettings(t, server.Listener.Addr().String())
	concurrentStreams := uint32(0)
	require.NoError(t, settings.ForeachSetting(func(setting http2.Setting) error {
		if setting.ID == http2.SettingMaxConcurrentStreams {
			concurrentStreams = setting.Val
		}
		return nil
	}))
	require.Equal(t, uint32(1), concurrentStreams)

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	writeRequest := func(streamID uint32) {
		block.Reset()
		for _, field := range []hpack.HeaderField{
			{Name: ":method", Value: http.MethodGet},
			{Name: ":scheme", Value: "https"},
			{Name: ":authority", Value: "example.test"},
			{Name: ":path", Value: "/"},
		} {
			require.NoError(t, encoder.WriteField(field))
		}
		require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
			StreamID: streamID, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
		}))
	}
	writeRequest(1)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first request did not reach the handler")
	}
	writeRequest(3)

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		reset, ok := frame.(*http2.RSTStreamFrame)
		if !ok || reset.StreamID != 3 {
			continue
		}
		require.Contains(t, []http2.ErrCode{http2.ErrCodeProtocol, http2.ErrCodeRefusedStream}, reset.ErrCode)
		break
	}
	require.Empty(t, started, "stream over the advertised limit must not reach the handler")
}

func TestRFC9113Sections32And921ConfiguredTLSListenerServesHTTP2(t *testing.T) {
	handler := newRFCProtocolTestHandler(t)
	manager := ssl.NewManager(ssl.SSLConfig{Enabled: true, CertPath: t.TempDir()})
	tlsConfig, err := manager.GetTLSConfig([]string{"localhost"})
	require.NoError(t, err)
	require.NotNil(t, tlsConfig)
	require.GreaterOrEqual(t, tlsConfig.MinVersion, uint16(tls.VersionTLS12))
	require.Equal(t, tls.RenegotiateNever, tlsConfig.Renegotiation)
	require.Nil(t, tlsConfig.CipherSuites, "production TLS must use Go's supported cipher-suite defaults")
	supportsRequiredSuite := false
	for _, suite := range tls.CipherSuites() {
		if suite.ID == tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256 {
			supportsRequiredSuite = true
			break
		}
	}
	require.True(t, supportsRequiredSuite, "RFC 9113 requires TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256 support")
	finiteFieldDHESupported := false
	for _, suite := range tls.CipherSuites() {
		if strings.Contains(suite.Name, "DHE") && !strings.Contains(suite.Name, "ECDHE") {
			finiteFieldDHESupported = true
			break
		}
	}
	require.False(t, finiteFieldDHESupported, "Go's secure default suites must not enable finite-field DHE without RFC-sized groups")

	server := &http.Server{Handler: handler, TLSConfig: tlsConfig}
	require.NoError(t, ConfigureHTTP2Server(server))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.ServeTLS(listener, "", "") }()
	t.Cleanup(func() { require.NoError(t, server.Close()) })

	port := listener.Addr().(*net.TCPAddr).Port
	client := &http.Client{Transport: &http.Transport{
		ForceAttemptHTTP2: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, listener.Addr().String())
		},
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true,
			MinVersion:         tls.VersionTLS12,
			MaxVersion:         tls.VersionTLS12,
			CurvePreferences:   []tls.CurveID{tls.CurveP256},
		},
	}}
	response, err := client.Get("https://localhost:" + strconv.Itoa(port) + "/api/v1/server/healthz")
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, 2, response.ProtoMajor)
	require.NotNil(t, response.TLS)
	require.Equal(t, "h2", response.TLS.NegotiatedProtocol)
	require.Equal(t, uint16(tls.VersionTLS12), response.TLS.Version)
	require.Contains(t, []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256, tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256}, response.TLS.CipherSuite)
	require.Equal(t, tls.CurveP256, response.TLS.CurveID, "the negotiated ECDHE group must meet RFC 9113's 224-bit minimum")
}

func TestRFC9113Section923ServerDoesNotRequestPostHandshakeClientCertificate(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	require.Equal(t, tls.NoClientCert, server.Config.TLSConfig.ClientAuth)

	var certificateRequests atomic.Uint64
	connection, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", server.Listener.Addr().String(), &tls.Config{
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS13,
		ServerName:         "example.test",
		NextProtos:         []string{"h2"},
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			certificateRequests.Add(1)
			return &tls.Certificate{}, nil
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	require.Equal(t, "h2", connection.ConnectionState().NegotiatedProtocol)
	_, err = io.WriteString(connection, "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n")
	require.NoError(t, err)
	framer := http2.NewFramer(connection, connection)
	framer.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	require.NoError(t, framer.WriteSettings())
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if _, ok := frame.(*http2.SettingsFrame); ok {
			break
		}
	}
	writeRFC9113RequestHeaders(t, framer, 1, true, nil)
	readRFC9113Response(t, framer, 1)
	require.Zero(t, certificateRequests.Load(), "the HTTP/2 server must not request post-handshake client certificates")
}

func TestAITLSPostQuantumReadinessNegotiatesHybridAndClassicalGroups(t *testing.T) {
	handler := newRFCProtocolTestHandler(t)
	manager := ssl.NewManager(ssl.SSLConfig{Enabled: true, CertPath: t.TempDir()})
	serverTLSConfig, err := manager.GetTLSConfig([]string{"localhost"})
	require.NoError(t, err)
	require.NotNil(t, serverTLSConfig)
	require.Nil(t, serverTLSConfig.CurvePreferences, "production TLS must retain Go's default supported groups")

	server := &http.Server{Handler: handler, TLSConfig: serverTLSConfig}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.ServeTLS(listener, "", "") }()
	t.Cleanup(func() { require.NoError(t, server.Close()) })

	for _, test := range []struct {
		name  string
		group tls.CurveID
	}{
		{name: "hybrid", group: tls.X25519MLKEM768},
		{name: "classical", group: tls.X25519},
	} {
		t.Run(test.name, func(t *testing.T) {
			connection, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", listener.Addr().String(), &tls.Config{
				InsecureSkipVerify: true,
				MinVersion:         tls.VersionTLS13,
				CurvePreferences:   []tls.CurveID{test.group},
			})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, connection.Close()) })
			require.Equal(t, test.group, connection.ConnectionState().CurveID)
		})
	}
}

func TestRFC9113Section823CookieFieldCrumbsAreReassembled(t *testing.T) {
	type cookiePair struct {
		first  string
		second string
	}
	gotCookies := make(chan cookiePair, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first, firstErr := r.Cookie("first")
		second, secondErr := r.Cookie("second")
		if firstErr != nil || secondErr != nil {
			gotCookies <- cookiePair{}
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		gotCookies <- cookiePair{first: first.Value, second: second.Value}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
		{Name: "cookie", Value: "first=one"},
		{Name: "cookie", Value: "second=two"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))

	select {
	case got := <-gotCookies:
		require.Equal(t, cookiePair{first: "one", second: "two"}, got)
	case <-time.After(5 * time.Second):
		t.Fatal("HTTP/2 server did not deliver the request")
	}
}

func TestRFC5280AndRFC6125ConfiguredTLSListenerVerifiesCertificateIdentity(t *testing.T) {
	root := t.TempDir()
	certPath, _, err := ssl.GenerateSelfSigned(root, "localhost")
	require.NoError(t, err)
	certificatePEM, err := os.ReadFile(certPath)
	require.NoError(t, err)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(certificatePEM))

	manager := ssl.NewManager(ssl.SSLConfig{Enabled: true, CertPath: root})
	tlsConfig, err := manager.GetTLSConfig([]string{"localhost"})
	require.NoError(t, err)
	require.NotNil(t, tlsConfig)
	server := &http.Server{Handler: newRFCProtocolTestHandler(t), TLSConfig: tlsConfig}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.ServeTLS(listener, "", "") }()
	t.Cleanup(func() { require.NoError(t, server.Close()) })
	port := listener.Addr().(*net.TCPAddr).Port
	address := "https://localhost:" + strconv.Itoa(port) + "/api/v1/server/healthz"

	client := &http.Client{Transport: &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
	}}
	response, err := client.Get(address)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, 2, response.ProtoMajor)

	wrongNameClient := &http.Client{Transport: &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: "wrong.example.test"},
	}}
	_, err = wrongNameClient.Get(address)
	require.Error(t, err)
}

func TestRFC9113Section822RequestConnectionFieldsAreRejected(t *testing.T) {
	for _, test := range []struct {
		name   string
		fields []hpack.HeaderField
	}{
		{
			name:   "connection field",
			fields: []hpack.HeaderField{{Name: "connection", Value: "keep-alive"}},
		},
		{
			name:   "te field with unsupported value",
			fields: []hpack.HeaderField{{Name: "te", Value: "gzip"}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			called := false
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				called = true
				w.WriteHeader(http.StatusNoContent)
			}))
			configureRFC9113TestServer(t, server)
			t.Cleanup(server.Close)

			_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
			var block bytes.Buffer
			encoder := hpack.NewEncoder(&block)
			for _, field := range append([]hpack.HeaderField{
				{Name: ":method", Value: http.MethodGet},
				{Name: ":scheme", Value: "https"},
				{Name: ":authority", Value: "example.test"},
				{Name: ":path", Value: "/"},
			}, test.fields...) {
				require.NoError(t, encoder.WriteField(field))
			}
			require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
				StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
			}))
			require.True(t, readRFC9113MalformedRequest(t, framer), "invalid request fields must be rejected")
			require.False(t, called, "invalid HTTP/2 fields must not reach the handler")
		})
	}
}

func TestRFC9113Section822ResponseConnectionFieldsAreOmittedOnWire(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "keep-alive, X-Hop, Content-Length")
		w.Header().Set("Keep-Alive", "timeout=5")
		w.Header().Set("Proxy-Connection", "keep-alive")
		w.Header().Set("Transfer-Encoding", "chunked")
		w.Header().Set("Upgrade", "websocket")
		w.Header().Set("Te", "trailers")
		w.Header().Set("Content-Length", "2")
		w.Header().Set("X-Hop", "remove")
		_, _ = io.WriteString(w, "ok")
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	writeRFC9113RequestHeaders(t, framer, 1, true, nil)

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		response, ok := frame.(*http2.MetaHeadersFrame)
		if !ok || response.StreamID != 1 {
			continue
		}
		fields := make(map[string][]string, len(response.Fields))
		for _, field := range response.Fields {
			fields[field.Name] = append(fields[field.Name], field.Value)
		}
		require.Equal(t, []string{"200"}, fields[":status"])
		for _, name := range []string{"connection", "keep-alive", "proxy-connection", "transfer-encoding", "upgrade", "te", "content-length", "x-hop"} {
			require.Empty(t, fields[name], "HTTP/2 response must omit connection-specific field %s", name)
		}
		return
	}
}

func TestRFC9113Section822ConnectionNominatedContentLengthDoesNotConstrainResponse(t *testing.T) {
	for _, test := range []struct {
		name          string
		contentLength string
		body          string
	}{
		{name: "short", contentLength: "2", body: "x"},
		{name: "oversized", contentLength: "1", body: "xx"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Connection", "Content-Length")
				w.Header().Set("Content-Length", test.contentLength)
				_, _ = io.WriteString(w, test.body)
			}))
			configureRFC9113TestServer(t, server)
			t.Cleanup(server.Close)
			_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
			writeRFC9113RequestHeaders(t, framer, 1, true, nil)

			var body strings.Builder
			for {
				frame, err := framer.ReadFrame()
				require.NoError(t, err)
				switch frame := frame.(type) {
				case *http2.RSTStreamFrame:
					if frame.StreamID == 1 {
						t.Fatalf("connection-nominated Content-Length reset the response: %v", frame.ErrCode)
					}
				case *http2.MetaHeadersFrame:
					if frame.StreamID != 1 {
						continue
					}
					fields := make(map[string][]string, len(frame.Fields))
					for _, field := range frame.Fields {
						fields[field.Name] = append(fields[field.Name], field.Value)
					}
					require.Equal(t, []string{"200"}, fields[":status"])
					require.Empty(t, fields["content-length"])
					if frame.StreamEnded() {
						require.Equal(t, test.body, body.String())
						return
					}
				case *http2.DataFrame:
					if frame.StreamID != 1 {
						continue
					}
					body.Write(frame.Data())
					if frame.StreamEnded() {
						require.Equal(t, test.body, body.String())
						return
					}
				}
			}
		})
	}
}

func TestRFC9113Section832EveryResponseHasOneStatusPseudoHeader(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	writeRFC9113RequestHeaders(t, framer, 1, true, nil)

	statuses := make([]string, 0, 2)
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		response, ok := frame.(*http2.MetaHeadersFrame)
		if !ok || response.StreamID != 1 {
			continue
		}
		statusFields := make([]string, 0, 1)
		for _, field := range response.Fields {
			if field.Name == ":status" {
				statusFields = append(statusFields, field.Value)
			}
		}
		require.Len(t, statusFields, 1, "every HTTP/2 response, including interim responses, must contain exactly one :status")
		statuses = append(statuses, statusFields[0])
		if response.StreamEnded() {
			break
		}
	}
	require.Equal(t, []string{"103", "204"}, statuses)
}

func TestRFC9113Section831PseudoFieldsMustPrecedeRegularFields(t *testing.T) {
	called := false
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)

	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: "x-before-pseudo", Value: "invalid-order"},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))
	require.True(t, readRFC9113MalformedRequest(t, framer), "pseudo-fields after regular fields must be rejected")
	require.False(t, called, "invalid pseudo-field order must not reach the handler")
}

func TestRFC9113Section831PseudoFieldsAreRequiredUniqueAndKnown(t *testing.T) {
	for _, test := range []struct {
		name   string
		fields []hpack.HeaderField
	}{
		{
			name: "duplicate scheme",
			fields: []hpack.HeaderField{
				{Name: ":method", Value: http.MethodGet},
				{Name: ":scheme", Value: "https"},
				{Name: ":scheme", Value: "http"},
				{Name: ":authority", Value: "example.test"},
				{Name: ":path", Value: "/"},
			},
		},
		{
			name: "duplicate method",
			fields: []hpack.HeaderField{
				{Name: ":method", Value: http.MethodGet},
				{Name: ":method", Value: http.MethodPost},
				{Name: ":scheme", Value: "https"},
				{Name: ":authority", Value: "example.test"},
				{Name: ":path", Value: "/"},
			},
		},
		{
			name: "missing scheme",
			fields: []hpack.HeaderField{
				{Name: ":method", Value: http.MethodGet},
				{Name: ":authority", Value: "example.test"},
				{Name: ":path", Value: "/"},
			},
		},
		{
			name: "missing method",
			fields: []hpack.HeaderField{
				{Name: ":scheme", Value: "https"},
				{Name: ":authority", Value: "example.test"},
				{Name: ":path", Value: "/"},
			},
		},
		{
			name: "missing path",
			fields: []hpack.HeaderField{
				{Name: ":method", Value: http.MethodGet},
				{Name: ":scheme", Value: "https"},
				{Name: ":authority", Value: "example.test"},
			},
		},
		{
			name: "empty path",
			fields: []hpack.HeaderField{
				{Name: ":method", Value: http.MethodGet},
				{Name: ":scheme", Value: "https"},
				{Name: ":authority", Value: "example.test"},
				{Name: ":path", Value: ""},
			},
		},
		{
			name: "unknown pseudo-field",
			fields: []hpack.HeaderField{
				{Name: ":method", Value: http.MethodGet},
				{Name: ":scheme", Value: "https"},
				{Name: ":authority", Value: "example.test"},
				{Name: ":path", Value: "/"},
				{Name: ":unknown", Value: "value"},
			},
		},
		{
			name: "duplicate path",
			fields: []hpack.HeaderField{
				{Name: ":method", Value: http.MethodGet},
				{Name: ":scheme", Value: "https"},
				{Name: ":authority", Value: "example.test"},
				{Name: ":path", Value: "/"},
				{Name: ":path", Value: "/healthz"},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			called := false
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				called = true
				w.WriteHeader(http.StatusNoContent)
			}))
			configureRFC9113TestServer(t, server)
			t.Cleanup(server.Close)

			_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
			var block bytes.Buffer
			encoder := hpack.NewEncoder(&block)
			for _, field := range test.fields {
				require.NoError(t, encoder.WriteField(field))
			}
			require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
				StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
			}))
			require.True(t, readRFC9113MalformedRequest(t, framer), "invalid pseudo-fields must be rejected")
			require.False(t, called, "invalid pseudo-fields must not reach the handler")
		})
	}
}

func TestRFC9113Section831ConnectPseudoFieldsAreValidated(t *testing.T) {
	for _, test := range []struct {
		name   string
		fields []hpack.HeaderField
	}{
		{
			name: "missing authority",
			fields: []hpack.HeaderField{
				{Name: ":method", Value: http.MethodConnect},
			},
		},
		{
			name: "scheme is forbidden",
			fields: []hpack.HeaderField{
				{Name: ":method", Value: http.MethodConnect},
				{Name: ":scheme", Value: "https"},
				{Name: ":authority", Value: "example.test:443"},
			},
		},
		{
			name: "path is forbidden",
			fields: []hpack.HeaderField{
				{Name: ":method", Value: http.MethodConnect},
				{Name: ":authority", Value: "example.test:443"},
				{Name: ":path", Value: "/"},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			called := make(chan struct{}, 1)
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				called <- struct{}{}
				w.WriteHeader(http.StatusNoContent)
			}))
			configureRFC9113TestServer(t, server)
			t.Cleanup(server.Close)

			_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
			var block bytes.Buffer
			encoder := hpack.NewEncoder(&block)
			for _, field := range test.fields {
				require.NoError(t, encoder.WriteField(field))
			}
			require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
				StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
			}))
			require.True(t, readRFC9113MalformedRequest(t, framer), "invalid CONNECT pseudo-fields must be rejected")
			select {
			case <-called:
				t.Fatal("invalid CONNECT request reached the handler")
			default:
			}

			writeRFC9113RequestHeaders(t, framer, 3, true, nil)
			readRFC9113Response(t, framer, 3)
			select {
			case <-called:
			case <-time.After(5 * time.Second):
				t.Fatal("valid request after CONNECT rejection did not reach the handler")
			}
		})
	}
}

func TestRFC9113Section831PathMustNotContainFragment(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/resource#fragment"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			t.Fatalf("fragment in :path closed the HTTP/2 connection with %v", goAway.ErrCode)
		}
		if headers, ok := frame.(*http2.MetaHeadersFrame); ok && headers.StreamID == 1 {
			t.Fatal("request with a URI fragment in :path reached the handler")
		}
		if reset, ok := frame.(*http2.RSTStreamFrame); ok && reset.StreamID == 1 {
			require.Equal(t, http2.ErrCodeProtocol, reset.ErrCode)
			break
		}
	}

	writeRFC9113RequestHeaders(t, framer, 3, true, nil)
	readRFC9113Response(t, framer, 3)
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("valid request after fragment rejection did not reach the handler")
	}
}

func TestRFC9113Section831ConflictingHostAndAuthorityIsMalformed(t *testing.T) {
	called := false
	server := httptest.NewUnstartedServer(requestHostValidationMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	})))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)

	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
		{Name: "host", Value: "other.example.test"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))
	require.True(t, readRFC9113MalformedRequest(t, framer), "a Host field conflicting with :authority must be treated as malformed")
	require.False(t, called, "a request with conflicting authority fields must not reach the handler")
}

func TestRFC9113Section831AuthorityRejectsUserinfo(t *testing.T) {
	called := false
	server := httptest.NewUnstartedServer(requestHostValidationMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	})))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)

	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "user@example.test"},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))
	require.True(t, readRFC9113MalformedRequest(t, framer), "HTTP(S) authority userinfo must be rejected")
	require.False(t, called, "authority userinfo must not reach the handler")
}

func TestRFC7541Sections43And61And63HTTP2DynamicTableRoundTrip(t *testing.T) {
	values := make(chan string, 2)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values <- r.Header.Get("x-dynamic-value")
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	encoder.SetMaxDynamicTableSize(64)
	sendRequest := func(streamID uint32) {
		block.Reset()
		for _, field := range []hpack.HeaderField{
			{Name: ":method", Value: http.MethodGet},
			{Name: ":scheme", Value: "https"},
			{Name: ":authority", Value: "example.test"},
			{Name: ":path", Value: "/"},
			{Name: "x-dynamic-value", Value: "reused-value"},
		} {
			require.NoError(t, encoder.WriteField(field))
		}
		require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
			StreamID: streamID, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
		}))
		readRFC9113Response(t, framer, streamID)
	}
	sendRequest(1)
	sendRequest(3)
	require.Equal(t, "reused-value", <-values)
	require.Equal(t, "reused-value", <-values)
}

func TestRFC7541Section44OversizedEntryEmptiesDynamicTable(t *testing.T) {
	largeValue := string(bytes.Repeat([]byte("x"), 5000))
	observedLength := make(chan int, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		observedLength <- len(r.Header.Get("x-large"))
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
		{Name: "x-before-large", Value: "must-be-evicted"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	block.Write([]byte{0x40, 0x07})
	block.WriteString("x-large")
	block.Write([]byte{0x7f, 0x89, 0x26})
	block.WriteString(largeValue)
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))
	readRFC9113Response(t, framer, 1)
	select {
	case length := <-observedLength:
		require.Equal(t, len(largeValue), length)
	case <-time.After(5 * time.Second):
		t.Fatal("an oversized incrementally indexed field should not prevent the request from being processed")
	}

	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 3, BlockFragment: []byte{0xbe}, EndHeaders: true, EndStream: true,
	}))
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			break
		}
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeCompression, goAway.ErrCode)
			return
		}
	}
	t.Fatal("an index into the emptied dynamic table must cause COMPRESSION_ERROR")
}

func TestRFC7541Section232DuplicateDynamicTableEntriesAreAccepted(t *testing.T) {
	values := make(chan []string, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values <- r.Header.Values("x-duplicate")
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
		{Name: "x-duplicate", Value: "same"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	block.Write([]byte{0x7e, 0x04, 's', 'a', 'm', 'e'})
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))
	readRFC9113Response(t, framer, 1)
	require.Equal(t, []string{"same", "same"}, <-values)
}

func TestRFC7541Section623NeverIndexedFieldsAreDecoded(t *testing.T) {
	values := make(chan string, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values <- r.Header.Get("x-sensitive")
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test", Sensitive: true},
		{Name: ":path", Value: "/"},
		{Name: "x-sensitive", Value: "private-value", Sensitive: true},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))
	readRFC9113Response(t, framer, 1)
	require.Equal(t, "private-value", <-values)

	block.Reset()
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test", Sensitive: true},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, block.WriteByte(0xbe))
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 3, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))

	requireRFC7541Index62Absent(t, framer, values, "never-indexed")
}

func TestRFC7541Section621IncrementalIndexingAddsDynamicEntry(t *testing.T) {
	values := make(chan string, 2)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values <- r.Header.Get("x-indexed")
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test", Sensitive: true},
		{Name: ":path", Value: "/"},
		{Name: "x-indexed", Value: "incremented"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))
	readRFC9113Response(t, framer, 1)
	require.Equal(t, "incremented", <-values)

	block.Reset()
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test", Sensitive: true},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, block.WriteByte(0xbe))
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 3, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))
	readRFC9113Response(t, framer, 3)
	require.Equal(t, "incremented", <-values)
}

func TestRFC7541Section622WithoutIndexingDoesNotAddDynamicEntry(t *testing.T) {
	values := make(chan string, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values <- r.Header.Get("x-noindex")
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test", Sensitive: true},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	_, err := block.Write([]byte{
		0x00, 0x09, 'x', '-', 'n', 'o', 'i', 'n', 'd', 'e', 'x',
		0x09, 'n', 'o', 't', 's', 't', 'o', 'r', 'e', 'd',
	})
	require.NoError(t, err)
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))
	readRFC9113Response(t, framer, 1)
	require.Equal(t, "notstored", <-values)

	block.Reset()
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test", Sensitive: true},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, block.WriteByte(0xbe))
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 3, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))
	requireRFC7541Index62Absent(t, framer, values, "without-indexing")
}

func requireRFC7541Index62Absent(t *testing.T, framer *http2.Framer, values <-chan string, representation string) {
	t.Helper()
	compressionError := false
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			break
		}
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			compressionError = goAway.ErrCode == http2.ErrCodeCompression
			break
		}
		switch headers := frame.(type) {
		case *http2.HeadersFrame:
			if headers.StreamID == 3 {
				t.Fatalf("the %s field was incorrectly inserted into the dynamic table", representation)
			}
		case *http2.MetaHeadersFrame:
			if headers.StreamID == 3 {
				t.Fatalf("the %s field was incorrectly inserted into the dynamic table", representation)
			}
		}
	}
	require.True(t, compressionError, "index 62 must be absent after a %s field", representation)
	select {
	case value := <-values:
		t.Fatalf("invalid dynamic-table reference reached the handler with value %q", value)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestRFC7541Section21EncodedResponseHeaderFieldOrderIsPreserved(t *testing.T) {
	server := newConfiguredRFC9113Server(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("x-sequence", "first")
		w.Header().Add("x-sequence", "second")
		w.WriteHeader(http.StatusNoContent)
	}), nil)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	writeRFC9113RequestHeaders(t, framer, 1, true, nil)

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		response, ok := frame.(*http2.MetaHeadersFrame)
		if !ok || response.StreamID != 1 {
			continue
		}
		var values []string
		for _, field := range response.Fields {
			if field.Name == "x-sequence" {
				values = append(values, field.Value)
			}
		}
		require.Equal(t, []string{"first", "second"}, values)
		return
	}
}

func TestRFC7541Sections21And32DecodedHeaderFieldOrderIsPreserved(t *testing.T) {
	values := make(chan []string, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values <- r.Header.Values("x-sequence")
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
		{Name: "x-sequence", Value: "first"},
		{Name: "x-sequence", Value: "second"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))
	readRFC9113Response(t, framer, 1)
	require.Equal(t, []string{"first", "second"}, <-values)
}

func TestRFC7541Sections233And61IndexZeroCausesCompressionError(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: []byte{0x80}, EndHeaders: true, EndStream: true,
	}))

	compressionError := false
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			break
		}
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			compressionError = goAway.ErrCode == http2.ErrCodeCompression
			break
		}
	}
	require.True(t, compressionError, "HPACK index zero must terminate the connection with COMPRESSION_ERROR")
	select {
	case <-called:
		t.Fatal("an invalid HPACK field block must not reach the handler")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestRFC7541Sections233And61OutOfRangeIndexCausesCompressionError(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: []byte{0xff, 0x01}, EndHeaders: true, EndStream: true,
	}))

	compressionError := false
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			break
		}
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			compressionError = goAway.ErrCode == http2.ErrCodeCompression
			break
		}
	}
	require.True(t, compressionError, "an out-of-range HPACK index must terminate the connection with COMPRESSION_ERROR")
	select {
	case <-called:
		t.Fatal("an invalid HPACK field block must not reach the handler")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestRFC7541Section51IntegerExceedingLimitsCausesCompressionError(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	block := []byte{0xff}
	for range 10 {
		block = append(block, 0xff)
	}
	block = append(block, 0x7f)
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block, EndHeaders: true, EndStream: true,
	}))

	compressionError := false
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			break
		}
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			compressionError = goAway.ErrCode == http2.ErrCodeCompression
			break
		}
	}
	require.True(t, compressionError, "an HPACK integer exceeding decoder limits must terminate the connection with COMPRESSION_ERROR")
	select {
	case <-called:
		t.Fatal("an invalid HPACK field block must not reach the handler")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestRFC7541Section52InvalidHuffmanCodeCausesCompressionError(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	block := []byte{
		0x82, 0x87,
		0x01, 0x01, 'a',
		0x84,
		0x00, 0x01, 'x', 0x81, 0xff,
	}
	require.NoError(t, framer.WriteRawFrame(
		http2.FrameHeaders,
		http2.FlagHeadersEndHeaders|http2.FlagHeadersEndStream,
		1,
		block,
	))

	compressionError := false
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			break
		}
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			compressionError = goAway.ErrCode == http2.ErrCodeCompression
			break
		}
	}
	require.True(t, compressionError, "an invalid HPACK Huffman code must terminate the connection with COMPRESSION_ERROR")
	select {
	case <-called:
		t.Fatal("an invalid HPACK field block must not reach the handler")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestRFC7541Section52ValidHuffmanStringsAreDecoded(t *testing.T) {
	values := make(chan string, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values <- r.Header.Get("x-huffman")
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, block.WriteByte(0x00))
	for _, value := range []string{"x-huffman", "decoded-value"} {
		encoded := hpack.AppendHuffmanString(nil, value)
		require.LessOrEqual(t, len(encoded), 127)
		require.NoError(t, block.WriteByte(0x80|byte(len(encoded))))
		_, err := block.Write(encoded)
		require.NoError(t, err)
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))
	readRFC9113Response(t, framer, 1)
	require.Equal(t, "decoded-value", <-values)
}

func TestRFC9113Section1051OversizedFieldBlockPreservesHPACKState(t *testing.T) {
	values := make(chan string, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values <- r.Header.Get("x-preserved")
		w.WriteHeader(http.StatusNoContent)
	}))
	server.Config.MaxHeaderBytes = 256
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test", Sensitive: true},
		{Name: ":path", Value: "/"},
		{Name: "x-preserved", Value: "dynamic-value"},
		{Name: "x-oversized", Value: strings.Repeat("x", 512), Sensitive: true},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))

	block.Reset()
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test", Sensitive: true},
		{Name: ":path", Value: "/"},
		{Name: "x-preserved", Value: "dynamic-value"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 3, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: true,
	}))

	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			if networkErr, ok := err.(net.Error); ok {
				require.False(t, networkErr.Timeout(), "oversized field block must be processed or close the connection")
			}
			require.True(t, errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrUnexpectedEOF), "oversized field block may close the connection")
			return
		}
		if _, ok := frame.(*http2.GoAwayFrame); ok {
			continue
		}
		if response, ok := frame.(*http2.MetaHeadersFrame); ok && response.StreamID == 3 {
			for _, field := range response.Fields {
				if field.Name == ":status" {
					require.Equal(t, "204", field.Value)
					require.Equal(t, "dynamic-value", <-values)
					return
				}
			}
			t.Fatal("stream 3 response omitted :status")
		}
	}
}

func TestRFC7541Section52InvalidHuffmanPaddingCausesCompressionError(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	block := []byte{
		0x82, 0x87,
		0x01, 0x01, 'a',
		0x84,
		0x00, 0x01, 'x', 0x81, 0x00,
	}
	require.NoError(t, framer.WriteRawFrame(
		http2.FrameHeaders,
		http2.FlagHeadersEndHeaders|http2.FlagHeadersEndStream,
		1,
		block,
	))

	compressionError := false
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			break
		}
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			compressionError = goAway.ErrCode == http2.ErrCodeCompression
			break
		}
	}
	require.True(t, compressionError, "invalid HPACK Huffman padding must terminate the connection with COMPRESSION_ERROR")
	select {
	case <-called:
		t.Fatal("a header block with invalid Huffman padding must not reach the handler")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestRFC7541Section52HuffmanEOSCausesCompressionError(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	block := []byte{
		0x82, 0x87,
		0x01, 0x01, 'a',
		0x84,
		0x00, 0x01, 'x', 0x84, 0xff, 0xff, 0xff, 0xfc,
	}
	require.NoError(t, framer.WriteRawFrame(
		http2.FrameHeaders,
		http2.FlagHeadersEndHeaders|http2.FlagHeadersEndStream,
		1,
		block,
	))

	compressionError := false
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			break
		}
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			compressionError = goAway.ErrCode == http2.ErrCodeCompression
			break
		}
	}
	require.True(t, compressionError, "an HPACK EOS symbol in a string must terminate the connection with COMPRESSION_ERROR")
	select {
	case <-called:
		t.Fatal("a header block containing the HPACK EOS symbol must not reach the handler")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestRFC7541Section42HeaderTableSizeChangeIsSignaledAfterSettingsAck(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	framer.ReadMetaHeaders = nil

	require.NoError(t, framer.WriteSettingsAck())
	readRFC9113SettingsAck(t, framer)
	require.NoError(t, framer.WriteSettings(http2.Setting{
		ID:  http2.SettingHeaderTableSize,
		Val: 0,
	}))
	readRFC9113SettingsAck(t, framer)

	var requestBlock bytes.Buffer
	encoder := hpack.NewEncoder(&requestBlock)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: requestBlock.Bytes(), EndHeaders: true, EndStream: true,
	}))

	var responseBlock []byte
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		switch frame := frame.(type) {
		case *http2.HeadersFrame:
			if frame.StreamID != 1 {
				continue
			}
			responseBlock = append(responseBlock, frame.HeaderBlockFragment()...)
			if frame.HeadersEnded() {
				require.NotEmpty(t, responseBlock)
				require.Equal(t, byte(0x20), responseBlock[0], "the first response header block must begin with a dynamic table size update to zero")
				return
			}
		case *http2.ContinuationFrame:
			if frame.StreamID != 1 {
				continue
			}
			responseBlock = append(responseBlock, frame.HeaderBlockFragment()...)
			if frame.HeadersEnded() {
				require.NotEmpty(t, responseBlock)
				require.Equal(t, byte(0x20), responseBlock[0], "the first response header block must begin with a dynamic table size update to zero")
				return
			}
		}
	}
}

func TestRFC7541Section42MultipleHeaderTableSizeChangesSignalMinimumAndFinal(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	framer.ReadMetaHeaders = nil

	require.NoError(t, framer.WriteSettingsAck())
	readRFC9113SettingsAck(t, framer)
	for _, tableSize := range []uint32{0, 64} {
		require.NoError(t, framer.WriteSettings(http2.Setting{
			ID:  http2.SettingHeaderTableSize,
			Val: tableSize,
		}))
		readRFC9113SettingsAck(t, framer)
	}

	var requestBlock bytes.Buffer
	encoder := hpack.NewEncoder(&requestBlock)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: requestBlock.Bytes(), EndHeaders: true, EndStream: true,
	}))

	var responseBlock []byte
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		switch frame := frame.(type) {
		case *http2.HeadersFrame:
			if frame.StreamID != 1 {
				continue
			}
			responseBlock = append(responseBlock, frame.HeaderBlockFragment()...)
			if frame.HeadersEnded() {
				require.GreaterOrEqual(t, len(responseBlock), 3)
				require.Equal(t, []byte{0x20, 0x3f, 0x21}, responseBlock[:3], "the first response header block must signal the smallest and final table sizes")
				return
			}
		case *http2.ContinuationFrame:
			if frame.StreamID != 1 {
				continue
			}
			responseBlock = append(responseBlock, frame.HeaderBlockFragment()...)
			if frame.HeadersEnded() {
				require.GreaterOrEqual(t, len(responseBlock), 3)
				require.Equal(t, []byte{0x20, 0x3f, 0x21}, responseBlock[:3], "the first response header block must signal the smallest and final table sizes")
				return
			}
		}
	}
}

func TestRFC7541Section42DynamicTableSizeAboveMaximumCausesCompressionError(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: []byte{0x3f, 0xe2, 0x1f}, EndHeaders: true, EndStream: true,
	}))

	compressionError := false
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			break
		}
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			compressionError = goAway.ErrCode == http2.ErrCodeCompression
			break
		}
	}
	require.True(t, compressionError, "an oversized dynamic table update must terminate the connection with COMPRESSION_ERROR")
	select {
	case <-called:
		t.Fatal("an invalid dynamic table update must not reach the handler")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestRFC7541Section42LateDynamicTableSizeUpdateAfterZeroCausesCompressionError(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	configureRFC9113TestServer(t, server)
	t.Cleanup(server.Close)
	_, framer := openRFC9113Connection(t, server.Listener.Addr().String())
	headerBlock := []byte{0x20, 0x82, 0x87, 0x01, 0x0c}
	headerBlock = append(headerBlock, []byte("example.test")...)
	headerBlock = append(headerBlock, 0x84)
	headerBlock = append(headerBlock, 0x21)
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: headerBlock, EndHeaders: true, EndStream: true,
	}))

	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if headers, ok := frame.(*http2.MetaHeadersFrame); ok && headers.StreamID == 1 {
			t.Fatal("a header block with a late dynamic table size update was accepted")
		}
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			require.Equal(t, http2.ErrCodeCompression, goAway.ErrCode)
			break
		}
	}
	select {
	case <-called:
		t.Fatal("a header block with a late dynamic table size update reached the handler")
	case <-time.After(100 * time.Millisecond):
	}
}

func openRFC9113Connection(t *testing.T, address string) (*tls.Conn, *http2.Framer) {
	connection, framer, _ := openRFC9113ConnectionWithSettings(t, address)
	return connection, framer
}

func newConfiguredRFC9113Server(t *testing.T, handler http.Handler, config *http.HTTP2Config) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	configureRFC9113TestServer(t, server, config)
	t.Cleanup(server.Close)
	return server
}

func configureRFC9113TestServer(t *testing.T, server *httptest.Server, configs ...*http.HTTP2Config) {
	t.Helper()
	server.EnableHTTP2 = true
	if len(configs) > 0 {
		server.Config.HTTP2 = configs[0]
	}
	certificatePath, keyPath, err := ssl.GenerateSelfSigned(t.TempDir(), "example.test")
	require.NoError(t, err)
	certificate, err := tls.LoadX509KeyPair(certificatePath, keyPath)
	require.NoError(t, err)
	server.Config.TLSConfig = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	require.NoError(t, ConfigureHTTP2Server(server.Config))
	server.TLS = server.Config.TLSConfig
	server.StartTLS()
	_, port, err := net.SplitHostPort(server.Listener.Addr().String())
	require.NoError(t, err)
	server.URL = "https://example.test:" + port
	client := server.Client()
	transport, ok := client.Transport.(*http.Transport)
	require.True(t, ok)
	transport = transport.Clone()
	dialer := &net.Dialer{}
	listenerAddress := server.Listener.Addr().String()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, listenerAddress)
	}
	client.Transport = transport
}

func writeRFC9113RequestHeaders(t *testing.T, framer *http2.Framer, streamID uint32, endStream bool, additional []hpack.HeaderField) {
	t.Helper()
	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	fields := append([]hpack.HeaderField{
		{Name: ":method", Value: http.MethodPost},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/"},
	}, additional...)
	for _, field := range fields {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: streamID, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: endStream,
	}))
}

func openRFC9113ConnectionWithSettings(t *testing.T, address string) (*tls.Conn, *http2.Framer, *http2.SettingsFrame) {
	t.Helper()
	connection, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", address, &tls.Config{
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS12,
		ServerName:         "example.test",
		NextProtos:         []string{"h2"},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	require.Equal(t, "h2", connection.ConnectionState().NegotiatedProtocol)
	require.NoError(t, connection.SetDeadline(time.Now().Add(5*time.Second)))
	_, err = io.WriteString(connection, "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n")
	require.NoError(t, err)
	framer := http2.NewFramer(connection, connection)
	framer.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	require.NoError(t, framer.WriteSettings())
	frame, err := framer.ReadFrame()
	require.NoError(t, err)
	settings, ok := frame.(*http2.SettingsFrame)
	require.True(t, ok, "server must send its initial SETTINGS frame")
	return connection, framer, settings
}

func readRFC9113Response(t *testing.T, framer *http2.Framer, streamID uint32) {
	t.Helper()
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if headers, ok := frame.(*http2.MetaHeadersFrame); ok && headers.StreamID == streamID {
			for _, field := range headers.Fields {
				if field.Name == ":status" {
					require.Equal(t, "204", field.Value)
					return
				}
			}
			t.Fatal("HTTP/2 response has no :status field")
		}
	}
}

func readRFC9113SettingsAck(t *testing.T, framer *http2.Framer) {
	t.Helper()
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if settings, ok := frame.(*http2.SettingsFrame); ok && settings.IsAck() {
			return
		}
	}
}

func readRFC9113MalformedRequest(t *testing.T, framer *http2.Framer) bool {
	t.Helper()
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			return false
		}
		switch frame := frame.(type) {
		case *http2.GoAwayFrame:
			return frame.ErrCode == http2.ErrCodeProtocol
		case *http2.RSTStreamFrame:
			return frame.ErrCode == http2.ErrCodeProtocol
		case *http2.MetaHeadersFrame:
			if frame.StreamID != 1 {
				continue
			}
			for _, field := range frame.Fields {
				if field.Name == ":status" {
					return field.Value == "400"
				}
			}
			return false
		}
	}
}
