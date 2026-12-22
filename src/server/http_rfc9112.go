package server

import "net/http"

// http11TransferEncodingCloseMiddleware closes HTTP/1.1 connections after chunked requests.
func http11TransferEncodingCloseMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor == 1 && len(r.TransferEncoding) > 0 {
			w.Header().Set("Connection", "close")
		}
		next.ServeHTTP(w, r)
	})
}
