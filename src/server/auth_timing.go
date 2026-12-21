package server

import (
	"bytes"
	"net/http"
	"strings"
	"time"

	"github.com/apimgr/api/src/paths"
)

const credentialResponseTimeFloor = 100 * time.Millisecond

type credentialResponseBuffer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newCredentialResponseBuffer() *credentialResponseBuffer {
	return &credentialResponseBuffer{header: make(http.Header)}
}

func (w *credentialResponseBuffer) Header() http.Header {
	return w.header
}

func (w *credentialResponseBuffer) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *credentialResponseBuffer) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(body)
}

func authResponseTimeFloorMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isCredentialResponseFloorRequest(r) {
			next.ServeHTTP(w, r)
			return
		}

		started := time.Now()
		buffered := newCredentialResponseBuffer()
		next.ServeHTTP(buffered, r)
		if buffered.status != http.StatusTooManyRequests {
			if remaining := credentialResponseTimeFloor - time.Since(started); remaining > 0 {
				time.Sleep(remaining)
			}
		}
		for name, values := range buffered.header {
			for _, value := range values {
				w.Header().Add(name, value)
			}
		}
		status := buffered.status
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		_, _ = w.Write(buffered.body.Bytes())
	})
}

func isCredentialResponseFloorRequest(r *http.Request) bool {
	path := strings.TrimSuffix(r.URL.Path, "/")
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return false
	}
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" &&
		(strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "/debug/") || path == "/mcp") &&
		!strings.Contains(path, "/cli/binaries/") {
		return true
	}
	if strings.HasSuffix(path, "/server/auth/check") ||
		strings.HasSuffix(path, "/server/preferences/tokens") ||
		strings.Contains(path, "/server/preferences/tokens/") ||
		strings.HasPrefix(path, "/debug/") ||
		strings.HasSuffix(path, "/mcp") {
		return true
	}
	ownerCookiePrefix := paths.ProjectName + "_owner_token_"
	for _, cookie := range r.Cookies() {
		if strings.HasPrefix(cookie.Name, ownerCookiePrefix) &&
			(strings.Contains(path, "/server/preferences/") || strings.Contains(path, "/server/backup/")) {
			return true
		}
	}
	return false
}
