package server

import (
	"context"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
)

// Match net/http's automatic Content-Length behavior for unflushed responses.
const headResponseContentLengthLimit = 2 * 1024

// Reject request targets larger than one mebibyte before route matching.
const maxRequestTargetBytes = 1 << 20

type headAwareRouter struct {
	*chi.Mux
}

func (router headAwareRouter) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	if len(request.RequestURI) > maxRequestTargetBytes {
		http.Error(w, http.StatusText(http.StatusRequestURITooLong), http.StatusRequestURITooLong)
		return
	}
	if request.Method != http.MethodHead {
		router.Mux.ServeHTTP(w, request)
		return
	}

	routeContext := chi.NewRouteContext()
	routeContext.RouteMethod = http.MethodGet
	request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
	headWriter := &headResponseWriter{ResponseWriter: w}
	router.Mux.ServeHTTP(headWriter, request)
	headWriter.finish()
}

type headResponseWriter struct {
	http.ResponseWriter
	status     int
	bodyLength int64
	flushed    bool
}

func (writer *headResponseWriter) WriteHeader(status int) {
	if status >= http.StatusOK && writer.status == 0 {
		writer.status = status
	}
}

func (writer *headResponseWriter) Write(body []byte) (int, error) {
	if writer.status == 0 {
		writer.status = http.StatusOK
	}
	writer.bodyLength += int64(len(body))
	return len(body), nil
}

func (writer *headResponseWriter) Flush() {
	writer.flushed = true
}

func (writer *headResponseWriter) finish() {
	if writer.status == 0 {
		writer.status = http.StatusOK
	}
	canInferLength := writer.bodyLength > 0 && writer.bodyLength < headResponseContentLengthLimit
	statusAllowsLength := writer.status != http.StatusNoContent && writer.status != http.StatusNotModified
	if canInferLength && !writer.flushed && statusAllowsLength && writer.Header().Get("Content-Encoding") == "" && writer.Header().Get("Content-Length") == "" {
		writer.Header().Set("Content-Length", strconv.FormatInt(writer.bodyLength, 10))
	}
	writer.ResponseWriter.WriteHeader(writer.status)
}
