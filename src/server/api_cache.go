package server

import (
	"net/http"
	"strings"

	"github.com/apimgr/api/src/swagger"
)

const (
	publicAPICacheControl  = "public, max-age=30"
	privateAPICacheControl = "private, no-store"
	apiErrorCacheControl   = privateAPICacheControl
)

// apiCachePolicyMiddleware applies PART 9's cache defaults to routes in the
// server's route metadata. Handler-level no-store policies remain in force for
// sensitive public operations such as contact forms and guest preferences.
func apiCachePolicyMiddleware(routes func() []swagger.Route) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			route, found := apiCacheRouteForRequest(routes(), r.Method, r.URL.Path)
			if !found {
				next.ServeHTTP(w, r)
				return
			}

			private := route.Internal || r.Method != http.MethodGet && r.Method != http.MethodHead ||
				strings.TrimSpace(r.Header.Get("Authorization")) != "" || len(r.Header.Values("Cookie")) > 0 ||
				!apiCachePathIsVisitorIndependent(r.URL.Path)
			if private {
				w.Header().Set("Cache-Control", privateAPICacheControl)
			}

			capture := &apiCachePolicyWriter{ResponseWriter: w, private: private}
			next.ServeHTTP(capture, r)
			if capture.status == 0 {
				capture.WriteHeader(http.StatusOK)
			}
		})
	}
}

func apiCachePathIsVisitorIndependent(path string) bool {
	path = strings.TrimRight(path, "/")
	if strings.HasSuffix(path, "/datetime/timestamp.txt") {
		return false
	}
	for _, suffix := range []string{
		"/healthz", "/server/contact", "/dev", "/network", "/text", "/crypto", "/geo", "/osint", "/fun", "/lorem",
		"/math/random", "/convert/fake-data", "/testing/request-inspector", "/datetime/now", "/datetime/timestamp",
		"/datetime/timezone", "/datetime/timezones", "/datetime/moon", "/test/http", "/test/fake-data",
		"/test/request-inspector", "/test/status-codes", "/test/response-generator", "/test/fixture", "/generate/ssh-key",
		"/server", "/homepage", "/docker", "/swagger", "/autodiscover", "/generate",
	} {
		if path == suffix || strings.HasSuffix(path, suffix) || strings.Contains(path, suffix+"/") {
			return false
		}
	}
	if strings.Contains(path, "/server/preferences/") || strings.HasSuffix(path, "/server/preferences") {
		return false
	}
	return true
}

type apiCachePolicyWriter struct {
	http.ResponseWriter
	status  int
	private bool
}

func (w *apiCachePolicyWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	if w.private {
		w.Header().Set("Cache-Control", privateAPICacheControl)
	} else if status != http.StatusOK && status != http.StatusNotModified {
		w.Header().Set("Cache-Control", apiErrorCacheControl)
	} else if status == http.StatusOK && (len(w.Header().Values("Set-Cookie")) > 0 || !isJSONContentType(w.Header().Get("Content-Type"))) {
		w.Header().Set("Cache-Control", privateAPICacheControl)
	} else {
		cacheControl := w.Header().Values("Cache-Control")
		if !cacheControlHasDirective(cacheControl, "private") && !cacheControlHasDirective(cacheControl, "no-store") && !cacheControlHasDirective(cacheControl, "no-cache") {
			w.Header().Set("Cache-Control", publicAPICacheControl)
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func cacheControlHasDirective(values []string, wanted string) bool {
	for _, value := range values {
		for _, member := range splitCacheControlDirectives(value) {
			name, _, _ := strings.Cut(strings.TrimSpace(member), "=")
			if strings.EqualFold(strings.TrimSpace(name), wanted) {
				return true
			}
		}
	}
	return false
}

func splitCacheControlDirectives(value string) []string {
	var directives []string
	start := 0
	inQuotedString := false
	escaped := false
	for index := 0; index < len(value); index++ {
		character := value[index]
		if escaped {
			escaped = false
			continue
		}
		if inQuotedString && character == '\\' {
			escaped = true
			continue
		}
		if character == '"' {
			inQuotedString = !inQuotedString
			continue
		}
		if character == ',' && !inQuotedString {
			directives = append(directives, value[start:index])
			start = index + 1
		}
	}
	return append(directives, value[start:])
}

func isJSONContentType(contentType string) bool {
	contentType = strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	return contentType == "application/json" || strings.HasSuffix(contentType, "+json")
}

func (w *apiCachePolicyWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(body)
}

func (w *apiCachePolicyWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *apiCachePolicyWriter) Flush() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func apiCacheRouteForRequest(routes []swagger.Route, method, path string) (swagger.Route, bool) {
	for _, route := range routes {
		methodMatches := route.Method == "*" || strings.EqualFold(route.Method, method) ||
			method == http.MethodHead && strings.EqualFold(route.Method, http.MethodGet)
		if !methodMatches {
			continue
		}
		if apiRoutePatternMatches(route.Path, path) {
			return route, true
		}
	}
	return swagger.Route{}, false
}

func apiRoutePatternMatches(pattern, path string) bool {
	pattern = strings.Trim(pattern, "/")
	path = strings.Trim(path, "/")
	if pattern == "" || path == "" {
		return pattern == path
	}
	patternParts := strings.Split(pattern, "/")
	pathParts := strings.Split(path, "/")
	for index, patternPart := range patternParts {
		if patternPart == "*" || strings.HasPrefix(patternPart, "*") {
			return index < len(pathParts)
		}
		if index >= len(pathParts) {
			return false
		}
		if strings.HasPrefix(patternPart, "{") && strings.HasSuffix(patternPart, "}") {
			continue
		}
		if patternPart != pathParts[index] {
			return false
		}
	}
	return len(patternParts) == len(pathParts)
}
