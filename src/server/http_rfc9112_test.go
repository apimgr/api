package server

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRFC9112Sections22And31MalformedRequestLinesRejected(t *testing.T) {
	tests := []struct {
		name    string
		request string
	}{
		{
			name:    "invalid method token",
			request: "GE@T / HTTP/1.1\r\nHost: example.test\r\n\r\n",
		},
		{
			name:    "missing request-line separator",
			request: "GET/ HTTP/1.1\r\nHost: example.test\r\n\r\n",
		},
		{
			name:    "invalid HTTP version",
			request: "GET / HTTP/1.x\r\nHost: example.test\r\n\r\n",
		},
		{
			name:    "bare CR in request target",
			request: "GET /bad\rX HTTP/1.1\r\nHost: example.test\r\n\r\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(server.Close)

			response := sendRFC9112RawRequest(t, server, test.request, false)
			require.Equal(t, http.StatusBadRequest, response.StatusCode)
			require.NoError(t, response.Body.Close())
		})
	}
}

func TestRFC9110Section1011ExpectHandling(t *testing.T) {
	t.Run("100-continue is sent before the request body is read", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "invalid body", http.StatusBadRequest)
				return
			}
			_, _ = w.Write(body)
		}))
		t.Cleanup(server.Close)

		connection, err := net.DialTimeout("tcp", server.Listener.Addr().String(), 5*time.Second)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, connection.Close()) })
		require.NoError(t, connection.SetReadDeadline(time.Now().Add(5*time.Second)))
		_, err = io.WriteString(connection, "POST / HTTP/1.1\r\nHost: example.test\r\nExpect: 100-continue\r\nContent-Length: 4\r\n\r\n")
		require.NoError(t, err)

		reader := bufio.NewReader(connection)
		interim, err := http.ReadResponse(reader, &http.Request{Method: http.MethodPost})
		require.NoError(t, err)
		require.Equal(t, http.StatusContinue, interim.StatusCode)
		require.NoError(t, interim.Body.Close())
		_, err = io.WriteString(connection, "test")
		require.NoError(t, err)

		response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodPost})
		require.NoError(t, err)
		defer func() { require.NoError(t, response.Body.Close()) }()
		require.Equal(t, http.StatusOK, response.StatusCode)
		body, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		require.Equal(t, "test", string(body))
	})

	t.Run("unsupported expectation is rejected before the handler", func(t *testing.T) {
		handlerCalled := false
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			handlerCalled = true
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(server.Close)

		response := sendRFC9112RawRequest(t, server, "GET / HTTP/1.1\r\nHost: example.test\r\nExpect: example-extension\r\n\r\n", false)
		defer func() { require.NoError(t, response.Body.Close()) }()
		require.Equal(t, http.StatusExpectationFailed, response.StatusCode)
		require.False(t, handlerCalled)
	})
}

func TestRFC9112Section324AsteriskFormIsAcceptedForServerOptions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	response := sendRFC9112RawRequest(t, server, "OPTIONS * HTTP/1.1\r\nHost: example.test\r\n\r\n", false)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Empty(t, body)
}

func TestRFC9112Section51InvalidFieldValueControlRejected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	request := "GET / HTTP/1.1\r\nHost: example.test\r\nX-Control: safe\x01value\r\n\r\n"
	response := sendRFC9112RawRequest(t, server, request, false)
	require.Equal(t, http.StatusBadRequest, response.StatusCode)
	require.NoError(t, response.Body.Close())
}

func TestRFC9112Section51WhitespaceBeforeHeaderColonRejected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	response := sendRFC9112RawRequest(t, server, "GET / HTTP/1.1\r\nHost: example.test\r\nX-Bad : value\r\n\r\n", false)
	require.Equal(t, http.StatusBadRequest, response.StatusCode)
	require.NoError(t, response.Body.Close())
}

func TestRFC9112Section51InvalidFieldNamesAreRejectedBeforeHandler(t *testing.T) {
	tests := []struct {
		name  string
		field string
	}{
		{name: "space", field: "X-Bad Name"},
		{name: "tab", field: "X-Bad\tName"},
		{name: "parentheses", field: "X-(Bad)"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handlerCalled := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				handlerCalled = true
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(server.Close)

			request := "GET / HTTP/1.1\r\nHost: example.test\r\n" + test.field + ": value\r\n\r\n"
			response := sendRFC9112RawRequest(t, server, request, false)
			require.Equal(t, http.StatusBadRequest, response.StatusCode)
			require.NoError(t, response.Body.Close())
			require.False(t, handlerCalled)
		})
	}
}

func TestRFC9112Section51FieldValueWhitespaceIsNormalized(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Header.Get("X-Value"))
	}))
	t.Cleanup(server.Close)

	response := sendRFC9112RawRequest(t, server, "GET / HTTP/1.1\r\nHost: example.test\r\nX-Value:\t value \t\r\n\r\n", false)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "value", string(body))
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

func TestRFC9112Section61TransferEncodingOverridesContentLengthAndClosesConnection(t *testing.T) {
	var handledRequests atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handledRequests.Add(1)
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
	})
	server := httptest.NewServer(http11TransferEncodingCloseMiddleware(handler))
	t.Cleanup(server.Close)

	connection, err := net.DialTimeout("tcp", server.Listener.Addr().String(), 5*time.Second)
	require.NoError(t, err)
	defer func() { require.NoError(t, connection.Close()) }()
	request := "POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\nContent-Length: 100\r\n\r\n4\r\ntest\r\n0\r\n\r\nGET /second HTTP/1.1\r\nHost: example.test\r\n\r\n"
	_, err = io.WriteString(connection, request)
	require.NoError(t, err)
	require.NoError(t, connection.SetReadDeadline(time.Now().Add(5*time.Second)))
	reader := bufio.NewReader(connection)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodPost})
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.True(t, response.Close, "the response must close the connection after chunked framing")
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "test", string(body))
	_, err = reader.ReadByte()
	require.ErrorIs(t, err, io.EOF, "the pipelined request must not be processed")
	require.EqualValues(t, 1, handledRequests.Load())
}

func TestRFC9112Section61NoTransferEncodingOnInformationalOr204Response(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Transfer-Encoding", "chunked")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Set("Transfer-Encoding", "chunked")
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	connection, err := net.DialTimeout("tcp", server.Listener.Addr().String(), 5*time.Second)
	require.NoError(t, err)
	defer func() { require.NoError(t, connection.Close()) }()
	_, err = io.WriteString(connection, "GET / HTTP/1.1\r\nHost: example.test\r\n\r\n")
	require.NoError(t, err)
	require.NoError(t, connection.SetReadDeadline(time.Now().Add(5*time.Second)))
	reader := bufio.NewReader(connection)
	informational, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	require.NoError(t, err)
	require.Equal(t, http.StatusEarlyHints, informational.StatusCode)
	require.Empty(t, informational.Header.Get("Transfer-Encoding"))
	require.NoError(t, informational.Body.Close())
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusNoContent, response.StatusCode)
	require.Empty(t, response.Header.Get("Transfer-Encoding"))
}

func TestRFC9112Section63IdenticalContentLengthValuesAreHandledSafely(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)

	request := "POST / HTTP/1.1\r\nHost: example.test\r\nContent-Length: 4\r\nContent-Length: 4\r\n\r\ntest"
	response := sendRFC9112RawRequest(t, server, request, false)
	defer func() { require.NoError(t, response.Body.Close()) }()
	if response.StatusCode == http.StatusBadRequest {
		return
	}
	require.Equal(t, http.StatusOK, response.StatusCode)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "test", string(body))
}

func TestRFC9112Section63CommaSeparatedIdenticalContentLengthValuesAreRejectedByGoParser(t *testing.T) {
	handlerCalled := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalled = true
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	request := "POST / HTTP/1.1\r\nHost: example.test\r\nContent-Length: 4, 4\r\n\r\ntest"
	response := sendRFC9112RawRequest(t, server, request, false)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusBadRequest, response.StatusCode)
	require.False(t, handlerCalled)
}

func TestRFC9112Section63ConflictingContentLengthValuesAreRejected(t *testing.T) {
	handlerCalled := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handlerCalled = true
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	request := "POST / HTTP/1.1\r\nHost: example.test\r\nContent-Length: 4\r\nContent-Length: 5\r\n\r\ntest"
	response := sendRFC9112RawRequest(t, server, request, false)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusBadRequest, response.StatusCode)
	require.False(t, handlerCalled)
}

func TestRFC9112Sections61And71MalformedTransferAndChunkCodingRejected(t *testing.T) {
	tests := []struct {
		name            string
		request         string
		status          int
		handlerCalled   bool
		bodyReadErrored bool
	}{
		{
			name:            "invalid chunk size",
			request:         "POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\n\r\nZ\r\ntest\r\n0\r\n\r\n",
			status:          http.StatusBadRequest,
			handlerCalled:   true,
			bodyReadErrored: true,
		},
		{
			name:          "repeated chunked transfer coding",
			request:       "POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked, chunked\r\n\r\n0\r\n\r\n",
			status:        http.StatusNotImplemented,
			handlerCalled: false,
		},
		{
			name:          "unsupported transfer coding",
			request:       "POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: example, chunked\r\n\r\n0\r\n\r\n",
			status:        http.StatusNotImplemented,
			handlerCalled: false,
		},
		{
			name:          "unsupported final transfer coding",
			request:       "POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: example\r\n\r\n",
			status:        http.StatusNotImplemented,
			handlerCalled: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handlerCalled := false
			bodyReadErrored := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handlerCalled = true
				if _, err := io.ReadAll(r.Body); err != nil {
					bodyReadErrored = true
					http.Error(w, "invalid body", http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(server.Close)

			response := sendRFC9112RawRequest(t, server, test.request, false)
			defer func() { require.NoError(t, response.Body.Close()) }()
			require.Equal(t, test.status, response.StatusCode)
			require.Equal(t, test.handlerCalled, handlerCalled)
			require.Equal(t, test.bodyReadErrored, bodyReadErrored)
		})
	}
}

func TestRFC9112Section63UnsupportedFinalTransferCodingClosesConnection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	connection, err := net.DialTimeout("tcp", server.Listener.Addr().String(), 5*time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, connection.Close()) })
	require.NoError(t, connection.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, err = io.WriteString(connection, "POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: example\r\n\r\n")
	require.NoError(t, err)

	reader := bufio.NewReader(connection)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodPost})
	require.NoError(t, err)
	require.Equal(t, http.StatusNotImplemented, response.StatusCode)
	_, err = io.Copy(io.Discard, response.Body)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())

	_, err = reader.ReadByte()
	require.ErrorIs(t, err, io.EOF, "Go's parser error response must close the connection")
}

func TestRFC9112Section71ChunkExtensionsAndTrailer(t *testing.T) {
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

	request := "POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\nTrailer: X-Result\r\n\r\n4;unknown=opaque\r\ntest\r\n0\r\nX-Result: complete\r\n\r\n"
	response := sendRFC9112RawRequest(t, server, request, false)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "test|complete", string(body))
}

func TestRFC9112Section711ChunkExtensionValuesAreIgnored(t *testing.T) {
	tests := []struct {
		name       string
		extensions string
	}{
		{name: "bare extension", extensions: ";marker"},
		{name: "token value", extensions: ";marker=opaque"},
		{name: "quoted value", extensions: `;marker="opaque value;with delimiter"`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, "invalid body", http.StatusBadRequest)
					return
				}
				_, _ = w.Write(body)
			}))
			t.Cleanup(server.Close)

			request := "POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\n\r\n4" + test.extensions + "\r\ntest\r\n0\r\n\r\n"
			response := sendRFC9112RawRequest(t, server, request, false)
			defer func() { require.NoError(t, response.Body.Close()) }()
			require.Equal(t, http.StatusOK, response.StatusCode)
			body, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.Equal(t, "test", string(body))
		})
	}
}

func TestRFC9112Section711MalformedChunkExtensionIsAcceptedByGoParser(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)

	request := "POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\n\r\n4;=opaque\r\ntest\r\n0\r\n\r\n"
	response := sendRFC9112RawRequest(t, server, request, false)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "test", string(body))
}

func TestRFC9112Section71ForbiddenTrailerFieldsAreNotMerged(t *testing.T) {
	forbiddenFields := []struct {
		name  string
		value string
	}{
		{name: "Transfer-Encoding", value: "chunked"},
		{name: "Content-Length", value: "99"},
		{name: "Host", value: "attacker.example"},
		{name: "Authorization", value: "Bearer invalid"},
		{name: "Cache-Control", value: "no-store"},
		{name: "Content-Type", value: "application/octet-stream"},
	}
	for _, field := range forbiddenFields {
		t.Run(field.name, func(t *testing.T) {
			handlerResult := make(chan string, 1)
			app := inputNormalizationMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, err := io.Copy(io.Discard, r.Body)
				if err != nil {
					http.Error(w, "invalid body", http.StatusBadRequest)
					return
				}
				handlerResult <- r.Header.Get(field.name) + "|" + r.Trailer.Get(field.name)
				w.WriteHeader(http.StatusNoContent)
			}))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, "invalid body", http.StatusBadRequest)
					return
				}
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				app.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)

			request := "POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\nTrailer: " + field.name + "\r\n\r\n0\r\n" + field.name + ": " + field.value + "\r\n\r\n"
			response := sendRFC9112RawRequest(t, server, request, false)
			defer func() { require.NoError(t, response.Body.Close()) }()
			if response.StatusCode == http.StatusBadRequest {
				select {
				case <-handlerResult:
					t.Fatal("handler ran for a rejected forbidden trailer")
				default:
				}
				return
			}
			require.Equal(t, http.StatusNoContent, response.StatusCode)
			require.Equal(t, "|", <-handlerResult, "forbidden trailer must not be merged into headers or exposed as a trailer")
		})
	}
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

func TestRFC9112Section63ChunkedBodyRequiresTerminalChunk(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, "incomplete body", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	request := "POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\n\r\n4\r\ntest\r\n"
	response := sendRFC9112RawRequest(t, server, request, true)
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
