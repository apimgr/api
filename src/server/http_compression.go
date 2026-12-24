package server

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/go-chi/chi/v5/middleware"
)
func responseCompressionMiddleware(level int, contentTypes ...string) func(http.Handler) http.Handler {
	compressor := middleware.NewCompressor(level, contentTypes...)
	compressor.SetEncoder("br", func(writer io.Writer, compressionLevel int) io.Writer {
		return brotli.NewWriterLevel(writer, compressionLevel)
	})
	compress := compressor.Handler

	return func(next http.Handler) http.Handler {
		compressedHandler := compress(next)
		return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			compressionWriter := &sensitiveContentCompressionResponseWriter{ResponseWriter: writer}
			encoding, identityAllowed := preferredResponseContentEncoding(request.Header.Values("Accept-Encoding"))
			forwardedRequest := request.Clone(request.Context())
			forwardedRequest.Header = request.Header.Clone()
			if encoding == "" {
				forwardedRequest.Header.Del("Accept-Encoding")
				addAcceptEncodingVary(writer.Header())
				if !identityAllowed {
					writer.WriteHeader(http.StatusNotAcceptable)
					return
				}
			} else {
				forwardedRequest.Header.Set("Accept-Encoding", encoding)
			}
			if !identityAllowed {
				compressedHandler.ServeHTTP(&identityForbiddenResponseWriter{ResponseWriter: compressionWriter}, forwardedRequest)
				return
			}
			compressedHandler.ServeHTTP(compressionWriter, forwardedRequest)
		})
	}
}

type sensitiveContentCompressionResponseWriter struct {
	http.ResponseWriter
	originalContentType string
	maskedContentType   bool
	sensitive           bool
	wroteHeader         bool
}

func (w *sensitiveContentCompressionResponseWriter) Header() http.Header {
	header := w.ResponseWriter.Header()
	if w.wroteHeader || w.maskedContentType || !w.sensitive {
		return header
	}
	contentType := header.Get("Content-Type")
	if contentType == "" {
		return header
	}
	w.originalContentType = contentType
	header.Set("Content-Type", "application/x-no-response-compression")
	w.maskedContentType = true
	return header
}

func (w *sensitiveContentCompressionResponseWriter) WriteHeader(status int) {
	if w.maskedContentType {
		w.ResponseWriter.Header().Set("Content-Type", w.originalContentType)
		w.maskedContentType = false
	}
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *sensitiveContentCompressionResponseWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *sensitiveContentCompressionResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hijacker, ok := w.ResponseWriter.(http.Hijacker); ok {
		return hijacker.Hijack()
	}
	return nil, nil, errors.New("http response writer does not support hijacking")
}

func (w *sensitiveContentCompressionResponseWriter) Push(target string, options *http.PushOptions) error {
	if pusher, ok := w.ResponseWriter.(http.Pusher); ok {
		return pusher.Push(target, options)
	}
	return http.ErrNotSupported
}

func (w *sensitiveContentCompressionResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *sensitiveContentCompressionResponseWriter) markSensitive() {
	w.sensitive = true
}

func markResponseSensitiveForCompression(writer http.ResponseWriter) {
	for writer != nil {
		if marker, ok := writer.(interface{ markSensitive() }); ok {
			marker.markSensitive()
			return
		}
		unwrapper, ok := writer.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		writer = unwrapper.Unwrap()
	}
}

func preferredResponseContentEncoding(headerValues []string) (string, bool) {
	if len(headerValues) == 0 {
		return "", true
	}
	preferences := make(map[string]int)
	wildcardQuality := -1
	for _, headerValue := range headerValues {
		for _, member := range strings.Split(headerValue, ",") {
			coding, quality, valid := parseAcceptEncodingMember(member)
			if !valid {
				continue
			}
			if coding == "*" {
				if quality > wildcardQuality {
					wildcardQuality = quality
				}
				continue
			}
			if current, exists := preferences[coding]; !exists || quality > current {
				preferences[coding] = quality
			}
		}
	}

	qualityFor := func(coding string) int {
		if quality, exists := preferences[coding]; exists {
			return quality
		}
		if wildcardQuality >= 0 {
			return wildcardQuality
		}
		return 0
	}
	brQuality := qualityFor("br")
	gzipQuality := qualityFor("gzip")
	identityQuality, identityExplicit := preferences["identity"]
	identityAllowed := !identityExplicit || identityQuality > 0
	if !identityExplicit && wildcardQuality == 0 {
		identityAllowed = false
	}
	if brQuality > 0 && brQuality >= gzipQuality {
		return "br", identityAllowed
	}
	if gzipQuality > 0 {
		return "gzip", identityAllowed
	}
	return "", identityAllowed
}

type identityForbiddenResponseWriter struct {
	http.ResponseWriter
	wroteHeader bool
	rejected    bool
}

func (w *identityForbiddenResponseWriter) WriteHeader(status int) {
	if status >= http.StatusContinue && status < http.StatusOK && status != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if w.wroteHeader {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.wroteHeader = true
	if status >= http.StatusOK && status != http.StatusNoContent && status != http.StatusResetContent && status != http.StatusNotModified && w.Header().Get("Content-Encoding") == "" {
		w.Header().Del("Content-Length")
		w.rejected = true
		w.ResponseWriter.WriteHeader(http.StatusNotAcceptable)
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *identityForbiddenResponseWriter) Write(body []byte) (int, error) {
	if w.rejected {
		return len(body), nil
	}
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.rejected {
		return len(body), nil
	}
	return w.ResponseWriter.Write(body)
}

func (w *identityForbiddenResponseWriter) Flush() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok && !w.rejected {
		flusher.Flush()
	}
}

func (w *identityForbiddenResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hijacker, ok := w.ResponseWriter.(http.Hijacker); ok {
		return hijacker.Hijack()
	}
	return nil, nil, errors.New("http response writer does not support hijacking")
}

func (w *identityForbiddenResponseWriter) Push(target string, options *http.PushOptions) error {
	if pusher, ok := w.ResponseWriter.(http.Pusher); ok {
		return pusher.Push(target, options)
	}
	return http.ErrNotSupported
}

func (w *identityForbiddenResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func parseAcceptEncodingMember(member string) (string, int, bool) {
	parts := strings.Split(member, ";")
	coding := strings.ToLower(strings.TrimSpace(parts[0]))
	if coding == "" || (coding != "*" && !isHTTPToken(coding)) || len(parts) > 2 {
		return "", 0, false
	}
	if len(parts) == 1 {
		return coding, 1000, true
	}
	parameter, value, found := strings.Cut(parts[1], "=")
	if !found || !strings.EqualFold(strings.TrimSpace(parameter), "q") {
		return "", 0, false
	}
	quality, valid := parseAcceptEncodingQuality(strings.TrimSpace(value))
	return coding, quality, valid
}

func parseAcceptEncodingQuality(value string) (int, bool) {
	if len(value) == 0 || len(value) > 5 {
		return 0, false
	}
	if value[0] != '0' && value[0] != '1' {
		return 0, false
	}
	if len(value) == 1 {
		if value == "1" {
			return 1000, true
		}
		return 0, true
	}
	if value[1] != '.' || len(value) > 5 {
		return 0, false
	}
	quality := 0
	for index, digit := range value[2:] {
		if digit < '0' || digit > '9' {
			return 0, false
		}
		if value[0] == '1' && digit != '0' {
			return 0, false
		}
		if index < 3 {
			quality = quality*10 + int(digit-'0')
		}
	}
	for index := len(value[2:]); index < 3; index++ {
		quality *= 10
	}
	if value[0] == '1' {
		return 1000, true
	}
	return quality, true
}

func isHTTPToken(value string) bool {
	for _, character := range value {
		if (character >= 'a' && character <= 'z') ||
			(character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') || strings.ContainsRune("!#$%&'*+-.^_`|~", character) {
			continue
		}
		return false
	}
	return value != ""
}

func addAcceptEncodingVary(header http.Header) {
	values := header.Values("Vary")
	if headerHasToken(values, "Accept-Encoding") || headerHasToken(values, "*") {
		return
	}
	header.Add("Vary", "Accept-Encoding")
}
