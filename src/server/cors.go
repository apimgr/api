package server

import (
	"net/http"
	"strings"

	"github.com/apimgr/api/src/config"
	"github.com/go-chi/chi/v5"
)

// corsAllowedHeaders is the full set of headers this server accepts in a
// CORS preflight, per AI.md PART 16 → "CORS Headers" → Access-Control-
// Allow-Headers. Every supported auth header is listed by name, in sync
// with PART 8 → "Auth Token Headers (All Headers Supported)" — a wildcard
// is invalid here because Authorization is never covered by "*" and
// wildcards can't be combined with credentials.
const corsAllowedHeaders = "Content-Type, Accept, X-Requested-With, Authorization, X-API-Key, X-Api-Key, API-Key, ApiKey, X-Auth-Token, X-Access-Token, X-Token, Token, X-CSRF-Token, X-XSRF-Token, X-Session-ID, X-Service-Token, X-Internal-Token, MCP-Protocol-Version, Mcp-Method, Mcp-Name"

// corsMiddleware implements the CORS Allow-list Resolution Order from
// AI.md PART 16, replacing the previously static go-chi/cors handler. A
// hand-rolled implementation is required because the resolved allow-list
// is dynamic per-request (DOMAIN env + trusted-proxy-learned hosts), and
// the exact literal "*" vs. reflected-origin header semantics in the
// Behavior table aren't reproducible through go-chi/cors's dynamic
// AllowOriginFunc mode, which always reflects the request Origin rather
// than emitting a literal "*".
func corsMiddleware(cfg *config.ServerConfig, router *chi.Mux) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origins, disabled := resolveCORSOrigins(cfg, r)
			if disabled {
				next.ServeHTTP(w, r)
				return
			}

			reqOrigin := r.Header.Get("Origin")
			isWildcard := len(origins) == 1 && origins[0] == "*"
			allowed := isWildcard || originInList(origins, reqOrigin)

			if r.Method == http.MethodOptions && reqOrigin != "" {
				methods, routeExists := routeMethods(router, r, true)
				if !routeExists {
					next.ServeHTTP(w, r)
					return
				}
				if allowed {
					setCORSOriginHeaders(w, reqOrigin, isWildcard)
					w.Header().Set("Access-Control-Allow-Methods", methods)
					w.Header().Set("Access-Control-Allow-Headers", corsAllowedHeaders)
					w.Header().Set("Access-Control-Max-Age", "86400")
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}

			if reqOrigin != "" && allowed {
				setCORSOriginHeaders(w, reqOrigin, isWildcard)
			}

			next.ServeHTTP(w, r)
		})
	}
}

func setCORSOriginHeaders(w http.ResponseWriter, origin string, wildcard bool) {
	if wildcard {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Add("Vary", "Origin")
	w.Header().Set("Access-Control-Allow-Credentials", "true")
}

func routeMethods(router *chi.Mux, request *http.Request, includeOptions bool) (string, bool) {
	path := request.URL.Path
	if request.URL.RawPath != "" {
		path = request.URL.RawPath
	}
	if path == "" {
		path = "/"
	}

	matched := make(map[string]bool)
	for _, method := range []string{
		http.MethodGet,
		http.MethodHead,
		http.MethodPost,
		http.MethodPut,
		http.MethodPatch,
		http.MethodDelete,
	} {
		routeContext := chi.NewRouteContext()
		matched[method] = router.Match(routeContext, method, path)
	}
	optionsContext := chi.NewRouteContext()
	matched[http.MethodOptions] = router.Match(optionsContext, http.MethodOptions, path)
	if matched[http.MethodGet] {
		matched[http.MethodHead] = true
	}

	methods := make([]string, 0, len(matched)+1)
	for _, method := range []string{
		http.MethodGet,
		http.MethodHead,
		http.MethodPost,
		http.MethodPut,
		http.MethodPatch,
		http.MethodDelete,
	} {
		if matched[method] {
			methods = append(methods, method)
		}
	}
	if len(methods) == 0 && !matched[http.MethodOptions] {
		return "", false
	}
	if includeOptions || matched[http.MethodOptions] {
		methods = append(methods, http.MethodOptions)
	}
	return strings.Join(methods, ", "), true
}

// originInList reports whether origin is present in origins.
func originInList(origins []string, origin string) bool {
	if origin == "" {
		return false
	}
	for _, o := range origins {
		if o == origin {
			return true
		}
	}
	return false
}
