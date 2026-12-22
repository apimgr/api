package server

import (
	"net/http"

	"golang.org/x/net/http2"
)

// ConfigureHTTP2Server installs the RFC-tested HTTP/2 server for a TLS listener.
func ConfigureHTTP2Server(server *http.Server) error {
	return http2.ConfigureServer(server, &http2.Server{})
}
