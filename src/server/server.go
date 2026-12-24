package server

import (
	"bytes"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	stdhtml "html"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/api/src/common/i18n"
	"github.com/apimgr/api/src/common/sanitize"
	"github.com/apimgr/api/src/common/theme"
	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/graphql"
	"github.com/apimgr/api/src/i2p"
	"github.com/apimgr/api/src/metrics"
	"github.com/apimgr/api/src/mode"
	"github.com/apimgr/api/src/paths"
	"github.com/apimgr/api/src/server/handler"
	"github.com/apimgr/api/src/service/crypto"
	"github.com/apimgr/api/src/service/datetime"
	"github.com/apimgr/api/src/service/text"
	"github.com/apimgr/api/src/swagger"
	"github.com/apimgr/api/src/tor"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

//go:embed template
var templatesFS embed.FS

//go:embed static/*
var staticFS embed.FS

// Version information
var (
	Version      = "devel"
	CommitID     = "N/A"
	BuildDate    = "N/A"
	OfficialSite = ""
)

// NewHTTPServer creates the configured HTTP server.
func NewHTTPServer(cfg *config.ServerConfig) *http.Server {
	limits, _ := cfg.Server.Limits.Normalized()
	// Initialize page templates
	if err := initTemplates(); err != nil {
		panic(fmt.Sprintf("Failed to parse templates: %v", err))
	}
	LogConfiguredPageContent(cfg)

	r := chi.NewRouter()
	apiRoutes := make([]swagger.Route, 0)
	apiCacheRoutes := make([]swagger.Route, 0)

	// Core middleware
	r.Use(http11TransferEncodingCloseMiddleware)
	// Reject malformed authorities before request accounting. Request counters
	// then include path validation and maintenance rejections.
	r.Use(requestHostValidationMiddlewareWithDefaultTLSHost(GetFQDN(paths.ProjectName)))
	r.Use(healthStatsMiddleware)
	r.Use(urlNormalizationMiddleware)
	r.Use(requestIDMiddleware)
	r.Use(pathSecurityMiddleware)
	r.Use(wellKnownWKDMethodMiddleware)
	r.Use(MaintenanceMiddleware(cfg))
	r.Use(serverConfigMiddleware(cfg))
	r.Use(serverBodyLimitMiddleware(cfg))
	r.Use(serverTimingMiddleware(cfg))
	r.Use(realIPMiddleware(cfg))
	r.Use(loggingMiddleware)
	r.Use(debugMiddleware(cfg))
	r.Use(buildStampMiddleware)
	r.Use(robotsTagMiddleware(cfg))
	// Install one metrics recorder when metrics are enabled, so each request
	// contributes exactly once and disabled metrics incur no request sampling.
	if cfg.Server.Metrics.Enabled {
		r.Use(metrics.GetMetrics().Middleware)
	}
	r.Use(offlinePublicCacheMiddleware)
	// Language resolution runs after logging and before any handler so every
	// handler and template can read the negotiated language from the request
	// context (?lang= -> cookie -> Accept-Language -> configured default).
	r.Use(i18n.LanguageMiddlewareForConsent(cfg.Server.I18N.AvailableLanguages, func(request *http.Request) bool {
		return cfg.Server.Privacy.Cookies.Preferences.Enabled && readCookieConsent(request).Preferences
	}))
	r.Use(middleware.Recoverer)
	if cfg.Server.Compression.Enabled {
		r.Use(responseCompressionMiddleware(cfg.Server.Compression.Level, cfg.Server.Compression.Types...))
	}
	r.Use(outputSanitizationMiddleware(cfg))
	r.Use(apiCachePolicyMiddleware(func() []swagger.Route { return apiCacheRoutes }))
	r.Use(frontendJSONMiddleware(cfg))
	r.Use(frontendTextMiddleware(paths.ProjectName))
	r.Use(apiTextMiddleware(paths.ProjectName, &apiRoutes))
	r.Use(securityHeadersMiddleware(cfg))
	r.Use(secFetchValidationMiddleware(cfg))
	r.Use(csrfMiddleware(cfg))
	r.Use(func(next http.Handler) http.Handler { return inputNormalizationMiddleware(next, cfg) })
	r.Use(func(next http.Handler) http.Handler { return formInputMiddleware(next, cfg) })
	r.Use(allowlistMiddleware(cfg))
	r.Use(abuseDetectionMiddleware(cfg))
	r.Use(blocklistMiddleware(cfg))
	r.Use(authResponseTimeFloorMiddleware)
	r.Use(RateLimitMiddleware(cfg))
	r.Use(geoIPMiddleware(cfg))
	r.Use(corsMiddleware(cfg, r))
	r.Use(versionPurgeMiddleware)

	// Static files
	r.Method(http.MethodGet, "/static/*", staticAssetHandler(cfg))
	r.Method(http.MethodHead, "/static/*", staticAssetHandler(cfg))
	r.Get("/locales/{lang}.json", localeJSONHandler)

	// Web routes
	r.Get("/", homeHandler(cfg))
	r.Get("/text", textPageHandler(cfg))
	r.Get("/crypto", cryptoPageHandler(cfg))
	r.Get("/datetime", datetimePageHandler(cfg))
	r.Get("/network", categoryPageHandler(cfg, "network", "Network Tools", "IP lookup, DNS, WHOIS, SSL, and network utilities"))
	r.Get("/categories", categoriesPageHandler(cfg))
	r.Get("/convert", categoryPageHandler(cfg, "convert", "Unit Conversion", "Length, weight, temperature, currency, and color conversions"))
	r.Get("/dev", categoryPageHandler(cfg, "dev", "Developer Tools", "HTTP echo, formatters, minifiers, and development utilities"))
	r.Get("/docker", categoryPageHandler(cfg, "docker", "Docker Tools", "Docker run/compose conversion, linting, and validation"))
	r.Get("/fun", categoryPageHandler(cfg, "fun", "Fun & Content", "Jokes, quotes, facts, and random entertainment"))
	r.Get("/generate", categoryPageHandler(cfg, "generate", "Generators", "QR codes, barcodes, configs, avatars, and more"))
	r.Get("/geo", categoryPageHandler(cfg, "geo", "Geolocation", "IP lookup, geocoding, distance calculations, and geo encoding"))
	r.Get("/image", categoryPageHandler(cfg, "image", "Images", "Image resize, crop, filters, and manipulation"))
	r.Get("/language", categoryPageHandler(cfg, "language", "Language Tools", "Spell checking, dictionary, thesaurus, and language detection"))
	r.Get("/lorem", categoryPageHandler(cfg, "lorem", "Lorem & Fake Data", "Generate realistic fake data for testing and development"))
	r.Get("/math", categoryPageHandler(cfg, "math", "Math & Numbers", "Calculations, statistics, primes, and matrix operations"))
	r.Get("/osint", categoryPageHandler(cfg, "osint", "OSINT Tools", "Email intelligence, domain research, and username searches"))
	r.Get("/parse", categoryPageHandler(cfg, "parse", "Parsers", "Parsing JSON, YAML, XML, CSV, and format conversions"))
	r.Get("/research", categoryPageHandler(cfg, "research", "Research Tools", "Content extraction, summarization, and citations"))
	r.Get("/system", categoryPageHandler(cfg, "system", "Health & System", "Server health checks, system information, and version details"))
	r.Get("/testing", categoryPageHandler(cfg, "testing", "Testing Tools", "Mocks, fixtures, assertions, and API testing"))
	r.Get("/validate", categoryPageHandler(cfg, "validate", "Validators", "Validating emails, phones, URLs, credit cards, and more"))
	r.Get("/weather", categoryPageHandler(cfg, "weather", "Weather", "Current weather, forecasts, and air quality data"))

	// Per-tool detail pages use the registry-backed server-rendered templates.
	for _, tp := range toolPages() {
		r.Get("/"+tp.category+"/"+tp.tool, toolPageHandler(cfg, tp.category, tp.tool, tp.title, tp.description))
		r.Post("/"+tp.category+"/"+tp.tool, toolFormFallbackHandler(cfg, tp, r))
	}

	// Swagger/GraphQL docs UIs and API routes (PART 14 canonical paths).
	// The old root paths (/openapi, /openapi.json, /openapi.yaml, /swagger,
	// /graphql) are no longer served — do not implement redirects from
	// them. The unversioned /api/swagger and /api/graphql aliases mount
	// the same handlers as their versioned /api/{api_version}/server/* counterparts
	// (no redirect), per PART 14's "Unversioned API aliases" rules. GraphQL is
	// query-only and accepts GET for linkable queries and POST for GraphiQL.
	r.Get("/server/docs/swagger", swaggerUIHandler(cfg))
	r.Get("/server/docs/graphql", graphqlUIHandler(cfg))
	r.Get("/api/swagger", apiSwaggerSpecHandler(cfg))
	r.Get("/api/graphql", graphql.HandleQuery)
	r.Post("/api/graphql", graphql.HandleQuery)
	r.Get(APIBasePath(cfg)+"/server/swagger", apiSwaggerSpecHandler(cfg))
	r.Get(APIBasePath(cfg)+"/server/graphql", graphql.HandleQuery)
	r.Post(APIBasePath(cfg)+"/server/graphql", graphql.HandleQuery)
	r.Get(APIBasePath(cfg)+"/homepage", homepageAPIHandler)

	// Standard pages (/server/*)
	r.Get("/server/about", aboutPageHandler(cfg))
	r.Get("/server/privacy", privacyPageHandler(cfg))
	r.Get("/server/dpo", dpoPageHandler(cfg))
	r.Get("/server/contact", contactWorkflowHandler(cfg, r))
	r.Post("/server/contact", contactWorkflowHandler(cfg, r))
	r.Get(helpHubPath, helpPageHandler(cfg))
	r.Get("/server/terms", termsPageHandler(cfg))
	r.Get("/server/security", securityPageHandler(cfg))
	r.Get("/server/security/policy", securityPolicyPageHandler(cfg))
	r.Get("/server/security/thanks", securityThanksPageHandler(cfg))
	r.Get("/server/security/report/{tracking_id}", securityReportStatusPageHandler(cfg))
	r.Get("/server/tracking.js", trackingScriptHandler(cfg))
	r.Get(APIBasePath(cfg)+"/server/help", helpAPIHandler(cfg))
	r.Get(APIBasePath(cfg)+"/server/help/mcp", mcpHelpAPIHandler(cfg, func() []swagger.Route { return apiRoutes }))
	r.Post("/server/ccpa", ccpaOptOutHandler(cfg))
	r.Post("/server/consent", consentHandler(cfg))
	r.Post("/server/announcements/dismiss", announcementDismissHandler(cfg))

	// Guest preferences (PART 16). Theme and language live in cookies only;
	// export/import carry the same two values to another device without any
	// server-side record.
	r.Get(preferencesHubPath, preferencesPageHandler(cfg))
	r.Post(preferencesHubPath, preferencesSaveHandler(cfg))
	r.Post("/server/preferences/sync", preferencesSyncPostHandler)
	r.Get("/server/preferences/sync/import", preferencesImportHandler)
	r.Get(APIBasePath(cfg)+"/server/preferences", apiPreferencesHandler)
	r.Post(APIBasePath(cfg)+"/server/preferences", apiPreferencesSaveHandler)
	r.Get(APIBasePath(cfg)+"/server/preferences/sync", preferencesSyncAPIHandler(cfg))
	r.Get(APIBasePath(cfg)+"/server/preferences/sync/import", preferencesImportAPIHandler)

	// Owner-token management is public HTML with credential-gated actions. The
	// primary owner cookie is the project-specific identifier recorded in
	// IDEA.md; API routes remain bearer-only.
	ownerCookieSuffix := strings.TrimPrefix(paths.OwnerTokenCookieName, paths.ProjectName+"_owner_token_")
	ownerCookieName, ownerCookieErr := ownerTokenCookieName(paths.ProjectName, ownerCookieSuffix)
	if ownerCookieErr != nil || ownerCookieName != paths.OwnerTokenCookieName {
		panic("invalid owner-token cookie name")
	}
	registerServerPageRoutes(cfg, ownerCookieName, func() []swagger.Route { return apiRoutes }, r.Get)
	r.Post("/server/preferences/token/reveal", ownerTokensActionHandler(cfg, ownerCookieName, paths.ProjectName, "reveal"))
	r.Post("/server/preferences/token/rotate", ownerTokensActionHandler(cfg, ownerCookieName, paths.ProjectName, "rotate"))
	r.Post("/server/preferences/token/revoke", ownerTokensActionHandler(cfg, ownerCookieName, paths.ProjectName, "revoke"))
	r.Post("/server/preferences/token/restore", ownerTokensActionHandler(cfg, ownerCookieName, paths.ProjectName, "restore"))
	r.Post("/server/preferences/token/create", ownerTokensActionHandler(cfg, ownerCookieName, paths.ProjectName, "create"))
	r.Post("/server/preferences/token/forget", ownerTokensActionHandler(cfg, ownerCookieName, paths.ProjectName, "forget"))
	r.Post("/server/preferences/tokens", ownerTokensActionHandler(cfg, ownerCookieName, paths.ProjectName, "linked-create"))
	r.Post("/server/preferences/tokens/{id}/reveal", ownerTokensActionHandler(cfg, ownerCookieName, paths.ProjectName, "linked-reveal"))
	r.Post("/server/preferences/tokens/{id}/rotate", ownerTokensActionHandler(cfg, ownerCookieName, paths.ProjectName, "linked-rotate"))
	r.Post("/server/preferences/tokens/{id}/update", ownerTokensActionHandler(cfg, ownerCookieName, paths.ProjectName, "linked-update"))
	r.Post("/server/preferences/tokens/{id}/revoke", ownerTokensActionHandler(cfg, ownerCookieName, paths.ProjectName, "linked-revoke"))

	// Health check (PART 13: frontend route, optional root alias, API
	// route, and unversioned machine-friendly alias — all mount the same
	// handler so content negotiation behaves identically)
	r.Get("/server/healthz", handler.ServerHealthz(cfg, true, renderHealthPage(cfg)))
	if cfg.Server.Healthz.Root.Enabled {
		r.Get("/healthz", handler.ServerHealthz(cfg, true, renderHealthPage(cfg)))
	}
	r.Get(APIBasePath(cfg)+"/server/healthz", handler.ServerHealthz(cfg, false, renderHealthPage(cfg)))
	r.Get(APIBasePath(cfg)+"/server/healthz.txt", handler.ServerHealthz(cfg, false, renderHealthPage(cfg)))
	r.Get("/api/healthz", handler.ServerHealthz(cfg, false, renderHealthPage(cfg)))

	// Metrics endpoints (PART 20 — INTERNAL only). Paths are fixed, not
	// operator-configurable: /server/metrics[/{service}] plus the versioned
	// API path, the unversioned API alias, and the root alias Prometheus
	// scrapers expect. Every alias mounts the SAME handler — never a
	// redirect. Each service carries its own mandatory bearer token.
	if cfg.Server.Metrics.Enabled {
		mountMetrics(r, cfg)
	}

	// Tor CLI-to-running-server control channel (AI.md PART 31.1) —
	// INTERNAL, loopback-source and operator-token gated, never in OpenAPI/well-known/
	// FeaturesInfo, never under /api/{api_version}. This is how the
	// separately-invoked `{project_name} tor ...` subcommand reaches the
	// Tor process the running server already owns.
	r.Route("/server/tor", func(r chi.Router) {
		r.Use(torControlMiddleware(cfg.Server.Token))
		r.MethodNotAllowed(func(w http.ResponseWriter, req *http.Request) { http.NotFound(w, req) })
		r.Get("/status", torStatusHandler)
		r.Post("/validate", torValidateHandler)
		r.Post("/restart", torRestartHandler)
		r.Post("/regenerate", torRegenerateHandler)
		r.Post("/vanity/start", torVanityStartHandler)
		r.Post("/vanity/stop", torVanityStopHandler)
		r.Post("/vanity/apply", torVanityApplyHandler)
		r.Post("/import-keys", torImportKeysHandler)
	})
	r.Route("/server/i2p", func(r chi.Router) {
		r.Use(loopbackOnlyMiddleware)
		r.Get("/status", i2pStatusHandler)
	})

	// Special files
	r.Get("/robots.txt", robotsHandler(cfg))
	r.Get("/llms.txt", llmsHandler(cfg, r))
	r.Head("/llms.txt", llmsHandler(cfg, r))
	r.Get("/.well-known/llms.txt", llmsHandler(cfg, r))
	r.Head("/.well-known/llms.txt", llmsHandler(cfg, r))
	r.Get("/sitemap.xml", sitemapHandler(cfg))
	r.Head("/sitemap.xml", sitemapHandler(cfg))
	r.Get("/feed.xml", feedHandler(cfg, false))
	r.Head("/feed.xml", feedHandler(cfg, false))
	r.Get("/rss.xml", feedHandler(cfg, true))
	r.Head("/rss.xml", feedHandler(cfg, true))
	r.Get("/.well-known/security.txt", securityHandler(cfg))
	r.Head("/.well-known/security.txt", securityHandler(cfg))
	r.Get("/.well-known/pgp-key.asc", securityPublicKeyHandler(cfg))
	r.Head("/.well-known/pgp-key.asc", securityPublicKeyHandler(cfg))
	r.Get("/.well-known/openpgpkey/hu/{hash}", securityWKDKeyHandler(cfg))
	r.Head("/.well-known/openpgpkey/hu/{hash}", securityWKDKeyHandler(cfg))
	r.Get("/.well-known/openpgpkey/policy", securityWKDPolicyHandler(cfg))
	r.Head("/.well-known/openpgpkey/policy", securityWKDPolicyHandler(cfg))
	r.Get("/manifest.json", manifestHandler(cfg))
	r.Get("/favicon.ico", faviconHandler(cfg))
	r.Get(brandingFaviconRoute, brandingImageHandler(cfg, func(c *config.ServerConfig) string { return c.Server.Branding.Favicon }))
	r.Get(brandingLogoRoute, brandingImageHandler(cfg, func(c *config.ServerConfig) string { return c.Server.Branding.Logo }))
	r.Get(brandingOGImageRoute, brandingImageHandler(cfg, func(c *config.ServerConfig) string { return c.Server.SEO.OGImage }))
	r.Get("/sw.js", serviceWorkerHandler())

	// Unversioned machine discovery endpoint. It is intentionally not an alias
	// under the configured API version.
	r.Get("/api/autodiscover", autodiscoverHandler(cfg))

	// Versioned API routes
	r.Route(APIBasePath(cfg), func(r chi.Router) {
		r.Get("/cli/binaries/{artifact}", cliBinaryDownloadHandler(cfg))

		r.Get("/server/about", aboutAPIHandler(cfg))
		r.Get("/server/privacy", privacyAPIHandler(cfg))
		r.Get("/server/auth/check", authCheckAPIHandler(cfg))
		r.Get("/server/terms", termsAPIHandler(cfg))
		r.Get("/server/dpo", dpoAPIHandler(cfg))
		r.Get("/server/contact", contactAPIHandler(cfg, r))
		r.Post("/server/contact", contactAPIHandler(cfg, r))
		r.Get("/server/security", securityAPIHandler(cfg))
		r.Get("/server/security/policy", securityPolicyAPIHandler(cfg))
		r.Get("/server/security/thanks", securityThanksAPIHandler)
		r.Post("/server/preferences/tokens/primary", apiOwnerPrimaryIssueHandler(cfg))
		r.Get("/server/preferences/tokens", apiOwnerTokensHandler(cfg))
		r.Post("/server/preferences/tokens", apiOwnerTokensHandler(cfg))
		r.Post("/server/preferences/tokens/primary/reveal", apiOwnerPrimaryHandler(cfg, "reveal"))
		r.Post("/server/preferences/tokens/primary/rotate", apiOwnerPrimaryHandler(cfg, "rotate"))
		r.Delete("/server/preferences/tokens/primary", apiOwnerPrimaryHandler(cfg, "revoke"))
		r.Post("/server/preferences/tokens/{id}/reveal", apiOwnerTokensHandler(cfg))
		r.Post("/server/preferences/tokens/{id}/rotate", apiOwnerTokensHandler(cfg))
		r.Patch("/server/preferences/tokens/{id}", apiOwnerTokensHandler(cfg))
		r.Delete("/server/preferences/tokens/{id}", apiOwnerTokensHandler(cfg))

		// Browser-emitted reports (CSP violations, NEL, deprecation,
		// intervention, crash, and the generic "default" group) — see
		// AI.md PART 11 "Reporting API (Modern + Legacy)". One handler
		// serves every {name} since all report endpoints share the same
		// scope, shape, rate limits, and sanitization rules.
		r.Route("/server/reports", func(r chi.Router) {
			r.Post("/{name}", reportsHandler())
		})

		// Text utilities
		r.Route("/text", func(r chi.Router) {
			// UUID
			r.Get("/uuid", apiUUIDHandler)
			r.Get("/uuid.txt", apiUUIDTextHandler)
			r.Get("/uuid/{version}", apiUUIDHandler)
			r.Get("/uuid/{version}.txt", apiUUIDTextHandler)
			r.Get("/uuid/{version}/{count}", apiUUIDBatchHandler)

			// Hash
			r.Get("/hash/{algorithm}/{input}", apiHashHandler)
			r.Get("/hash/{algorithm}/{input}.txt", apiHashTextHandler)
			r.Get("/hash/multi/{input}", apiHashMultiHandler)

			// Encode/Decode
			r.Get("/encode/{encoding}/{input}", apiEncodeHandler)
			r.Get("/encode/{encoding}/{input}.txt", apiEncodeTextHandler)
			r.Get("/decode/{encoding}/{input}", apiDecodeHandler)
			r.Get("/decode/{encoding}/{input}.txt", apiDecodeTextHandler)

			// Case conversion
			r.Get("/case/{style}/{input}", apiCaseHandler)
			r.Get("/case/{style}/{input}.txt", apiCaseTextHandler)

			// Lorem ipsum
			r.Get("/lorem", apiLoremHandler)
			r.Get("/lorem/{type}", apiLoremHandler)
			r.Get("/lorem/{type}/{count}", apiLoremHandler)
			r.Get("/lorem/{type}/{count}.txt", apiLoremTextHandler)

			// Text stats
			r.Post("/stats", apiTextStatsHandler)

			// ROT13
			r.Get("/rot13/{input}", apiROT13Handler)
			r.Get("/rot13/{input}.txt", apiROT13TextHandler)

			// Reverse
			r.Get("/reverse/{input}", apiReverseHandler)
			r.Get("/reverse/{input}.txt", apiReverseTextHandler)

			// Compress/decompress
			r.Post("/compress", apiTextCompressHandler)

			// Diff
			r.Post("/diff", apiTextDiffHandler)

			// Extract
			r.Post("/extract", apiTextExtractHandler)

			// NanoID
			r.Get("/nanoid", apiTextNanoIDHandler)

			// ULID
			r.Get("/ulid", apiTextULIDHandler)

			// Regex
			r.Post("/regex", apiTextRegexHandler)
		})

		// Crypto utilities
		r.Route("/crypto", func(r chi.Router) {
			// Bcrypt
			r.Get("/bcrypt/{password}", apiBcryptHandler)
			r.Get("/bcrypt/{cost}/{password}", apiBcryptHandler)
			r.Get("/bcrypt/hash/{password}", apiBcryptHandler)
			r.Post("/bcrypt/verify", apiBcryptVerifyHandler)
			r.Get("/bcrypt/verify/{password}/{hash}", apiBcryptVerifyGetHandler)

			// Password generation
			r.Get("/password", apiPasswordHandler)
			r.Get("/password/{length}", apiPasswordHandler)
			r.Get("/password.txt", apiPasswordTextHandler)
			r.Get("/password/{length}.txt", apiPasswordTextHandler)

			// PIN generation
			r.Get("/pin", apiPINHandler)
			r.Get("/pin/{length}", apiPINHandler)
			r.Get("/pin.txt", apiPINTextHandler)
			r.Get("/pin/{length}.txt", apiPINTextHandler)

			// TOTP
			r.Get("/totp/secret", apiTOTPGenerateHandler)
			r.Get("/totp/generate", apiTOTPGenerateHandler)
			r.Get("/totp/code/{secret}", apiTOTPCodeHandler)
			r.Get("/totp/code/{secret}.txt", apiTOTPCodeTextHandler)
			r.Get("/totp/verify/{secret}/{code}", apiTOTPVerifyHandler)

			// Random bytes
			r.Get("/random/bytes/{count}", apiRandomBytesHandler)
			r.Get("/random/hex/{count}", apiRandomHexHandler)

			// Password strength
			r.Get("/password/strength/{password}", apiPasswordStrengthHandler)
			r.Post("/password/strength", apiPasswordStrengthPostHandler)

			// Hash (alias of /text/hash for the crypto tool page)
			r.Get("/hash/{algorithm}/{input}", apiHashHandler)
			r.Get("/hash/{algorithm}/{input}.txt", apiHashTextHandler)

			// JWT decode (header/payload only, no signature verification)
			r.Get("/jwt/{token}", apiCryptoJWTDecodeHandler)

			// AES-256-GCM encrypt/decrypt
			r.Post("/encrypt", apiCryptoEncryptHandler)
			r.Post("/decrypt", apiCryptoDecryptHandler)

			// RSA keypair generation / RSA-OAEP encrypt / decrypt
			r.Post("/rsa", apiCryptoRSAHandler)

			// HMAC
			r.Post("/hmac", apiCryptoHMACHandler)

			// X.509 certificate generation (self-signed) / parse
			r.Post("/certificate", apiCryptoCertificateHandler)

			// Ed25519 keypair generation / sign / verify
			r.Post("/ed25519", apiCryptoEd25519Handler)

			// PGP keypair generation / encrypt / decrypt
			r.Post("/pgp", apiCryptoPGPHandler)
		})

		// DateTime utilities
		r.Route("/datetime", func(r chi.Router) {
			// Current time
			r.Get("/now", apiDateTimeNowHandler)
			r.Get("/now.txt", apiDateTimeNowTextHandler)
			r.Get("/now/{timezone}", apiDateTimeNowHandler)

			// Timestamp
			r.Get("/timestamp", apiTimestampHandler)
			r.Get("/timestamp.txt", apiTimestampTextHandler)

			// Convert
			r.Get("/convert/{timestamp}", apiConvertTimestampHandler)
			r.Get("/convert/{timestamp}/{timezone}", apiConvertTimestampHandler)
			r.Get("/to-unix/{datetime}", apiToUnixHandler)

			// Add/Subtract
			r.Get("/add/{timestamp}/{duration}", apiAddDurationHandler)
			r.Get("/diff/{timestamp1}/{timestamp2}", apiDiffHandler)

			// Timezones
			r.Get("/timezones", apiTimezonesHandler)
			r.Get("/timezone/{timezone}", apiTimezoneInfoHandler)
			r.Get("/timezone/convert/{timestamp}/{from}/{to}", apiConvertTimezoneHandler)

			// Format/Parse
			r.Get("/format/{timestamp}/{format}", apiDatetimeFormatHandler)
			r.Get("/parse/{value}", apiDatetimeParseHandler)

			// Cron
			r.Get("/cron", apiDatetimeCronHandler)

			// Calendar
			r.Get("/calendar/{year}/{month}", apiDatetimeCalendarHandler)

			// Workdays
			r.Get("/workdays/{start}/{end}", apiDatetimeWorkdaysHandler)

			// Sun/Moon
			r.Get("/sunrise/{lat}/{lon}", apiDatetimeSunriseHandler)
			r.Get("/sunrise/{lat}/{lon}/{date}", apiDatetimeSunriseHandler)
			r.Get("/moon", apiDatetimeMoonHandler)
			r.Get("/moon/{date}", apiDatetimeMoonHandler)
		})

		// Network utilities
		r.Route("/network", func(r chi.Router) {
			r.Get("/ip", apiNetworkCallerHandler)
			r.Get("/ip/{ip}", apiNetworkIPLookupHandler)
			r.Get("/headers", apiNetworkCallerHandler)
			r.Get("/user-agent", apiNetworkUserAgentHandler)
			r.Get("/mac/{mac}", apiNetworkMACVendorHandler)
			r.Get("/subnet", apiNetworkSubnetHandler)
			r.Get("/ula", apiNetworkULAHandler)
			r.Get("/port", apiNetworkPortHandler)
			r.Get("/dns/{domain}", apiNetworkDNSHandler)
			r.Get("/dns/{domain}/{type}", apiNetworkDNSHandler)
			r.Get("/ping", apiNetworkPingHandler)
			r.Get("/ssl", apiNetworkSSLHandler)
			r.Get("/url", apiNetworkURLHandler)
			r.Get("/whois", apiNetworkWhoisHandler)
		})

		// Docker utilities
		r.Route("/docker", func(r chi.Router) {
			r.Get("/version", apiDockerVersionHandler)
			r.Get("/port-mapping", apiDockerPortMappingHandler)
			r.Get("/volume-helper", apiDockerVolumeHandler)
			r.Post("/dockerfile-generate", apiDockerfileGenerateHandler)
			r.Post("/dockerfile-lint", apiDockerLintHandler)
			r.Get("/best-practices", apiDockerBestPracticesHandler)
			r.Post("/compose-validate", apiDockerComposeValidateHandler)
			r.Post("/compose-to-run", apiDockerComposeToRunHandler)
			r.Post("/run-to-compose", apiDockerRunToComposeHandler)
			r.Post("/env-parser", apiDockerEnvParserHandler)
			r.Get("/network-helper", apiDockerNetworkHelperHandler)
			r.Post("/security-scan", apiDockerSecurityScanHandler)
			r.Post("/size-optimizer", apiDockerSizeOptimizerHandler)
		})

		// Weather
		r.Route("/weather", func(r chi.Router) {
			r.Get("/current/{location}", apiWeatherCurrentHandler)
			r.Get("/forecast/{location}", apiWeatherForecastHandler)
			r.Get("/air-quality/{location}", apiWeatherAirQualityHandler)
			r.Get("/alerts/{location}", apiWeatherAlertsHandler)
			r.Get("/astronomy/{location}", apiWeatherAstronomyHandler)
			r.Get("/historical/{location}", apiWeatherHistoricalHandler)
			r.Get("/hourly/{location}", apiWeatherHourlyHandler)
			r.Get("/marine/{location}", apiWeatherMarineHandler)
			r.Get("/pollen/{location}", apiWeatherPollenHandler)
			r.Get("/uv/{location}", apiWeatherUVHandler)
		})

		// Geolocation
		r.Route("/geo", func(r chi.Router) {
			r.Get("/ip/{ip}", apiGeoIPHandler)
			r.Get("/distance", apiGeoDistanceHandler)
			r.Get("/bearing", apiGeoBearingHandler)
			r.Get("/midpoint", apiGeoMidpointHandler)
			r.Get("/geocode", apiGeoGeocodeHandler)
			r.Get("/reverse", apiGeoReverseHandler)
			r.Get("/timezone", apiGeoTimezoneHandler)
			r.Get("/country", apiGeoCountryHandler)
			r.Get("/geohash", apiGeoGeohashHandler)
			r.Get("/h3", apiGeoH3Handler)
			r.Get("/pluscode", apiGeoPlusCodeHandler)
			r.Get("/bbox", apiGeoBBoxHandler)
		})

		// Math
		r.Route("/math", func(r chi.Router) {
			r.Get("/calculate", apiMathCalculateHandler)
			r.Get("/prime/{n}", apiMathPrimeHandler)
			r.Get("/random/{min}/{max}", apiMathRandomHandler)
			r.Get("/stats", apiMathStatsHandler)
			r.Get("/fibonacci", apiMathFibonacciHandler)
			r.Get("/base", apiMathBaseHandler)
			r.Post("/matrix", apiMathMatrixHandler)
			r.Get("/sequence", apiMathSequenceHandler)
		})

		// Unit Conversion
		r.Route("/convert", func(r chi.Router) {
			r.Get("/length/{value}/{from}/{to}", apiConvertLengthHandler)
			r.Get("/temperature/{value}/{from}/{to}", apiConvertTemperatureHandler)
			r.Get("/weight/{value}/{from}/{to}", apiConvertWeightHandler)
			r.Get("/volume/{value}/{from}/{to}", apiConvertVolumeHandler)
			r.Get("/time/{value}/{from}/{to}", apiConvertTimeHandler)
			r.Get("/area/{value}/{from}/{to}", apiConvertAreaHandler)
			r.Get("/data/{value}/{from}/{to}", apiConvertDataHandler)
			r.Get("/energy/{value}/{from}/{to}", apiConvertEnergyHandler)
			r.Get("/pressure/{value}/{from}/{to}", apiConvertPressureHandler)
			r.Get("/speed/{value}/{from}/{to}", apiConvertSpeedHandler)
			r.Get("/color", apiConvertColorHandler)
			r.Get("/currency", apiConvertCurrencyHandler)
		})

		// Generators
		r.Route("/generate", func(r chi.Router) {
			r.Get("/qr", apiGenerateQRHandler)
			r.Get("/barcode", apiGenerateBarcodeHandler)
			r.Get("/avatar", apiGenerateAvatarHandler)
			r.Get("/identicon", apiGenerateIdenticonHandler)
			r.Get("/dockerfile", apiGenerateDockerfileHandler)
			r.Get("/gitignore", apiGenerateGitignoreHandler)
			r.Get("/license", apiGenerateLicenseHandler)
			r.Get("/config", apiGenerateConfigHandler)
			r.Post("/sql", apiGenerateSQLHandler)
			r.Get("/ssh-key", apiGenerateSSHKeyHandler)
			r.Get("/api-docs", apiGenerateAPIDocsHandler)
			r.Get("/placeholder/{width}/{height}", apiGeneratePlaceholderHandler)
		})

		// Validators
		r.Route("/validate", func(r chi.Router) {
			r.Post("/email", apiValidateEmailHandler)
			r.Post("/credit-card", apiValidateCreditCardHandler)
			r.Post("/domain", apiValidateDomainHandler)
			r.Post("/ip", apiValidateIPHandler)
			r.Post("/json", apiValidateJSONHandler)
			r.Post("/mac", apiValidateMACHandler)
			r.Post("/phone", apiValidatePhoneHandler)
			r.Post("/url", apiValidateURLHandler)
			r.Post("/uuid", apiValidateUUIDHandler)
			r.Post("/iban", apiValidateIBANHandler)
			r.Post("/isbn", apiValidateISBNHandler)
			r.Post("/vat", apiValidateVATHandler)
		})

		// Parsers
		r.Route("/parse", func(r chi.Router) {
			r.Post("/json", apiParseJSONHandler)
			r.Post("/xml", apiParseXMLHandler)
			r.Post("/csv", apiParseCSVHandler)
			r.Get("/jwt/{token}", apiParseJWTHandler)
			r.Post("/env", apiParseEnvHandler)
			r.Post("/html", apiParseHTMLHandler)
			r.Post("/ini", apiParseINIHandler)
			r.Post("/log", apiParseLogHandler)
			r.Post("/markdown", apiParseMarkdownHandler)
			r.Post("/sql", apiParseSQLHandler)
			r.Post("/toml", apiParseTOMLHandler)
			r.Post("/yaml", apiParseYAMLHandler)
		})

		// Language Tools
		r.Route("/language", func(r chi.Router) {
			r.Get("/phonetic", apiLanguagePhoneticHandler)
			r.Post("/word-count", apiLanguageWordCountHandler)
			r.Post("/keywords", apiLanguageKeywordsHandler)
			r.Post("/readability", apiLanguageReadabilityHandler)
			r.Post("/reading-time", apiLanguageReadingTimeHandler)
			r.Post("/sentiment", apiLanguageSentimentHandler)
			r.Post("/dictionary", apiLanguageDictionaryHandler)
			r.Post("/thesaurus", apiLanguageThesaurusHandler)
		})

		// Testing Tools
		r.Route("/test", func(r chi.Router) {
			r.Get("/http", apiTestHTTPHandler)
			r.Post("/assert", apiTestAssertHandler)
			r.Get("/fixture/{type}", apiTestFixtureHandler)
			r.Get("/fake-data", apiTestFakeDataHandler)
			r.Post("/api-client", apiTestAPIClientHandler)
			r.Post("/curl-generator", apiTestCurlGeneratorHandler)
			r.Post("/postman", apiTestPostmanHandler)
			r.Get("/request-inspector", apiTestRequestInspectorHandler)
			r.Post("/request-inspector", apiTestRequestInspectorHandler)
			r.Get("/status-codes", apiTestStatusCodesHandler)
			r.Get("/status-codes/{code}", apiTestStatusCodesHandler)
			r.Get("/response-generator", apiTestResponseGeneratorHandler)
			r.Post("/webhook", apiTestWebhookHandler)
		})

		// OSINT Tools
		r.Route("/osint", func(r chi.Router) {
			r.Get("/email/{email}", apiOsintEmailHandler)
			r.Get("/domain/{domain}", apiOsintDomainHandler)
			r.Get("/ip/{ip}", apiOsintIPHandler)
			r.Get("/cert/{domain}", apiOsintCertHandler)
			r.Get("/subdomain/{domain}", apiOsintSubdomainHandler)
			r.Get("/tech-stack", apiOsintTechStackHandler)
		})

		// Research Tools
		r.Route("/research", func(r chi.Router) {
			r.Post("/citation", apiResearchCitationHandler)
			r.Get("/doi/{path}", apiResearchDOIHandler)
			r.Get("/doi/*", apiResearchDOIHandler)
			r.Post("/arxiv", apiResearchArxivHandler)
			r.Post("/isbn", apiResearchIsbnHandler)
		})

		// Fun & Content
		r.Route("/fun", func(r chi.Router) {
			r.Get("/joke", apiFunJokeHandler)
			r.Get("/fortune", apiFunFortuneHandler)
			r.Get("/dad-joke", apiFunDadJokeHandler)
			r.Get("/programming-joke", apiFunProgrammingJokeHandler)
			r.Get("/quote", apiFunQuoteHandler)
			r.Get("/fact", apiFunFactHandler)
			r.Get("/riddle", apiFunRiddleHandler)
			r.Get("/trivia", apiFunTriviaHandler)
			r.Get("/motivational", apiFunMotivationalHandler)
			r.Get("/insult", apiFunInsultHandler)
			r.Get("/compliment", apiFunComplimentHandler)
			r.Get("/meme", apiFunMemeHandler)
		})

		// Lorem & Fake Data
		r.Route("/lorem", func(r chi.Router) {
			r.Get("/person", apiLoremPersonHandler)
			r.Get("/address", apiLoremAddressHandler)
			r.Get("/company", apiLoremCompanyHandler)
		})

		// Developer Tools
		r.Route("/dev", func(r chi.Router) {
			r.Post("/format/json", apiDevFormatJSONHandler)
			r.Post("/format/css", apiDevFormatCSSHandler)
			r.Post("/format/html", apiDevFormatHTMLHandler)
			r.Post("/format/js", apiDevFormatJSHandler)
			r.Post("/format/sql", apiDevFormatSQLHandler)
			r.Post("/format/xml", apiDevFormatXMLHandler)
			r.Post("/base64", apiDevBase64Handler)
			r.Post("/url-encode", apiDevURLEncodeHandler)
			r.Get("/cron", apiDevCronHandler)
			r.Get("/jwt/{token}", apiDevJWTHandler)
			r.Get("/echo", apiDevEchoHandler)

			// Regex (shared with /text/regex)
			r.Post("/regex", apiTextRegexHandler)
		})

		// Images
		r.Route("/image", func(r chi.Router) {
			r.Get("/placeholder/{width}/{height}", apiImagePlaceholderHandler)
			r.Post("/resize", apiImageResizeHandler)
			r.Post("/crop", apiImageCropHandler)
			r.Post("/metadata", apiImageMetadataHandler)
			r.Post("/convert", apiImageConvertHandler)
			r.Get("/avatar", apiImageAvatarHandler)
			r.Get("/barcode", apiImageBarcodeHandler)
			r.Get("/identicon", apiImageIdenticonHandler)
			r.Get("/qr", apiImageQRHandler)
			r.Post("/filter", apiImageFilterHandler)
			r.Post("/optimize", apiImageOptimizeHandler)
			r.Post("/watermark", apiImageWatermarkHandler)
		})
	})
	r.Get(APIBasePath(cfg), autodiscoverHandler(cfg))

	// Give every parameterised route a parameterless variant so a plain HTML
	// form can drive the same handler with zero JavaScript.
	registerDebugRoutes(r, cfg)
	registerFormFallbacks(r)
	if err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if strings.HasPrefix(route, "/api/") {
			definition := apiRouteDefinition(method, route)
			definition.Internal = isInternalAPIRoute(route)
			apiRoutes = append(apiRoutes, definition)
			apiCacheRoutes = append(apiCacheRoutes, definition)
		} else if route == "/mcp" || route == "/healthz" || route == "/metrics" || route == "/server/metrics" || strings.HasPrefix(route, "/server/metrics/") {
			definition := apiRouteDefinition(method, route)
			if route == "/metrics" || route == "/server/metrics" || strings.HasPrefix(route, "/server/metrics/") {
				definition.Internal = true
			}
			apiCacheRoutes = append(apiCacheRoutes, definition)
		}
		return nil
	}); err != nil {
		panic(fmt.Sprintf("Failed to enumerate API routes: %v", err))
	}
	apiRootRoute := apiRouteDefinition(http.MethodGet, APIBasePath(cfg))
	apiRoutes = append(apiRoutes, apiRootRoute)
	apiCacheRoutes = append(apiCacheRoutes, apiRootRoute)
	mcp := mcpHandler(cfg, r, r, configuredMCPAuthenticator(cfg))
	r.Post("/mcp", mcp)
	r.Post("/api/mcp", mcp)
	r.Post(APIBasePath(cfg)+"/server/mcp", mcp)
	apiRoutes = append(apiRoutes,
		apiRouteDefinition("POST", "/api/mcp"),
		apiRouteDefinition("POST", APIBasePath(cfg)+"/server/mcp"),
	)
	apiCacheRoutes = append(apiCacheRoutes,
		apiRouteDefinition("*", "/mcp"),
		apiRouteDefinition("*", "/api/mcp"),
		apiRouteDefinition("*", APIBasePath(cfg)+"/server/mcp"),
	)
	r.Get("/{sitemapShard:sitemap-[0-9]+\\.xml}", sitemapShardHandler(cfg))
	r.NotFound(frontendNotFoundHandler(cfg))
	r.MethodNotAllowed(func(w http.ResponseWriter, request *http.Request) {
		if methods, matched := routeMethods(r, request, false); matched {
			w.Header().Set("Allow", methods)
		}
		if request.URL.Path == "/mcp" || request.URL.Path == "/api/mcp" || request.URL.Path == APIBasePath(cfg)+"/server/mcp" {
			mcp.ServeHTTP(w, request)
			return
		}
		if strings.HasPrefix(request.URL.Path, APIBasePath(cfg)+"/server/reports/") {
			reportsMethodNotAllowed(w, request)
			return
		}
		frontendMethodNotAllowedHandler(cfg)(w, request)
	})

	SetHTTPTimeouts(limits)
	return &http.Server{
		Addr:      fmt.Sprintf("%s:%s", cfg.Server.Address, cfg.Server.Port),
		Handler:   headAwareRouter{Mux: r},
		ConnState: TimeoutConnState,
	}
}

// NewInternalControlServer exposes only health and Tor control routes on the
// loopback listener used when the public listener has a specific address.
func NewInternalControlServer(cfg *config.ServerConfig) *http.Server {
	r := chi.NewRouter()
	r.Use(http11TransferEncodingCloseMiddleware)
	r.Get("/server/healthz", handler.ServerHealthz(cfg, false, renderHealthPage(cfg)))
	r.Route("/server/tor", func(r chi.Router) {
		r.Use(torControlMiddleware(cfg.Server.Token))
		r.MethodNotAllowed(func(w http.ResponseWriter, req *http.Request) { http.NotFound(w, req) })
		r.Get("/status", torStatusHandler)
		r.Post("/validate", torValidateHandler)
		r.Post("/restart", torRestartHandler)
		r.Post("/regenerate", torRegenerateHandler)
		r.Post("/vanity/start", torVanityStartHandler)
		r.Post("/vanity/stop", torVanityStopHandler)
		r.Post("/vanity/apply", torVanityApplyHandler)
		r.Post("/import-keys", torImportKeysHandler)
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, req *http.Request) { http.NotFound(w, req) })
	return &http.Server{Handler: r, ConnState: TimeoutConnState}
}

// Template data
type PageData struct {
	AppName                string
	SiteTitle              string
	SiteDescription        string
	SiteIcon               string
	BaseURL                string
	RuntimeCSSURL          string
	APIBasePath            string
	Theme                  string
	ThemeClass             string
	OfflineVariant         string
	Lang                   string
	LangDir                string
	Languages              []i18n.LanguageInfo
	PrefExportURL          string
	PrefExportCode         string
	PreferenceLanguage     string
	ConsentPreferences     bool
	ConsentAnalytics       bool
	OwnerTokenCookieExists bool
	ConsentVisible         bool
	ConsentMessage         string
	ConsentPolicyURL       string
	ConsentPolicyText      string
	ConsentShowPreferences bool
	ConsentPreferencesText string
	ConsentDeclineText     string
	ConsentAcceptText      string
	Announcements          []siteAnnouncement
	CurrentPath            string
	CCPAOptOut             bool
	CancelURL              string
	Layout                 string
	ActivePage             string
	PageTitle              string
	DocumentTitle          string
	PageDescription        string
	Homepage               homepageAPIData
	OfflineTitle           string
	OfflineHeading         string
	OfflineMessage         string
	OfflineReload          string
	JavaScriptMessages     string
	SEOKeywords            string
	SEOAuthor              string
	SEOImage               string
	SEOTwitterHandle       string
	SEOCanonical           string
	SEOOpenGraphType       string
	SEOOpenGraphSiteName   string
	SEOTwitterCard         string
	SEOTwitterCreator      string
	SEOTitleSeparator      string
	SEOMetaTags            map[string]string
	SEOVerification        []verificationMetaTag
	SEOJSONLD              template.HTML
	SEOOpenGraphEnabled    bool
	SEOTwitterEnabled      bool
	DocsEndpoint           string
	DocsStylesheets        []string
	DocsScripts            []string
	ToolResult             string
	ToolError              string
	ToolImageURL           template.URL
	ErrorCode              string
	ErrorTitle             string
	ErrorMessage           string
	NoIndex                bool
	Tagline                string
	Version                string
	CommitID               string
	BuildDate              string
	Mode                   string
	SecurityEmail          string
	DPOName                string
	DPOEmail               string
	ContactType            string
	CaptchaID              string
	CaptchaQuestion        string
	SecurityReportURL      string
	SecurityContactURL     string
	SecurityExpires        string
	SecurityPGPURL         string
	SecurityPolicy         template.HTML
	TermsContent           template.HTML
	HeaderExtension        template.HTML
	FooterExtension        template.HTML
	AboutExtension         template.HTML
	PrivacyExtension       template.HTML
	UpdatedAt              string
	RateLimitRequests      int
	RateLimitWindow        int
	Privacy                config.PrivacyConfig
	PrivacyRetentionPeriod string
	PrivacyCollection      template.HTML
	PrivacyUsage           template.HTML
	PrivacySecurity        template.HTML
	TrackingTags           template.HTML
	TrackingNoscript       template.HTML
	Categories             []CategoryInfo
	HelpPages              []helpPageInfo
	PreferencePages        []helpPageInfo
	HelpHubPath            string
	PreferencesHubPath     string
	DocumentationURL       string
	OwnerTokensPath        string
	MCPHelp                *mcpHelpPageData
	TotalTools             int
	TotalCategories        int
	TorEnabled             bool
	TorRunning             bool
	OnionAddress           string
	// I2P fields mirror the Tor trio for the footer's second overlay row
	// (PART 16 fixed row order: Tor -> I2P -> page links). The guarded row
	// drops out until the configured eepsite has a running address.
	I2PEnabled bool
	I2PRunning bool
	I2PAddress string
	// CSRFToken carries the per-request double-submit token so every
	// server-rendered mutating form can emit the hidden input PART 16 requires
	// without any JavaScript.
	CSRFToken string
	// FaviconURL and LogoURL are resolved from server.branding.favicon /
	// server.branding.logo (PART 16 "Image Sources"): the embedded default when
	// unset, the remote URL when one is configured, or the local serving route
	// when the operator pointed at a file on disk. LogoURL is empty when no
	// logo is configured, so the header falls back to the site title text.
	FaviconURL string
	LogoURL    string
}

// CategoryInfo describes one tool category shown on the /categories index page
type CategoryInfo struct {
	Path           string
	Icon           string
	Name           string
	NameKey        string
	Description    string
	DescriptionKey string
	Count          int
}

// newPageData builds the common template data for a page render. Theme is
// resolved per-request from the "theme" cookie (GetTheme/ThemeClass in
// theme.go) so the server-rendered class="theme-dark|theme-light|theme-auto"
// on <html> reflects the visitor's actual saved preference, never a global
// config default.
func newPageData(cfg *config.ServerConfig, r *http.Request, activePage string) PageData {
	r = requestWithServerConfig(r, cfg)
	baseURL := BuildURL(r, "")
	categories := allCategories()
	theme := GetTheme(r)
	lang := i18n.LangFromRequest(r)
	pageRegistry := registeredServerPages(lang)
	data := PageData{
		AppName: paths.ProjectName,
		// Title and description are operator branding (PART 16): the head
		// partial reads them from here so no site identity is hardcoded in a
		// template.
		SiteTitle:              cfg.Server.Branding.Title,
		SiteDescription:        cfg.Server.Branding.Description,
		Tagline:                cfg.Server.Branding.Tagline,
		SiteIcon:               "🛠️",
		BaseURL:                baseURL,
		RuntimeCSSURL:          runtimeCSSURL(cfg),
		APIBasePath:            APIBasePath(cfg),
		Theme:                  string(theme),
		ThemeClass:             ThemeClass(theme),
		OfflineVariant:         offlineVariant(theme, lang, readCookieConsent(r)),
		Lang:                   lang,
		LangDir:                i18n.Dir(lang),
		OfflineTitle:           i18n.Translate(lang, "offline.title"),
		OfflineHeading:         i18n.Translate(lang, "offline.heading"),
		OfflineMessage:         i18n.Translate(lang, "offline.message"),
		OfflineReload:          i18n.Translate(lang, "common.refresh"),
		JavaScriptMessages:     javascriptMessagesJSON(lang),
		NoIndex:                cfg.Server.SEO.NoIndex || !publicIndexableRoute(r.URL.Path),
		SEOKeywords:            strings.Join(cfg.Server.SEO.Keywords, ", "),
		SEOAuthor:              cfg.Server.SEO.Author,
		SEOImage:               absoluteAssetURL(r, brandingAssetURL(cfg.Server.SEO.OGImage, brandingOGImageRoute, "")),
		SEOTwitterHandle:       cfg.Server.SEO.TwitterHandle,
		SEOCanonical:           canonicalPageURL(r, cfg.Server.SEO.Canonical),
		SEOOpenGraphType:       cfg.Server.SEO.OpenGraph.Type,
		SEOOpenGraphSiteName:   cfg.Server.SEO.OpenGraph.SiteName,
		SEOTwitterCard:         cfg.Server.SEO.Twitter.Card,
		SEOTwitterCreator:      cfg.Server.SEO.Twitter.Creator,
		SEOTitleSeparator:      normalizedTitleSeparator(cfg.Server.SEO.TitleSeparator),
		SEOMetaTags:            validSEOMetaTags(cfg.Server.SEO.MetaTags),
		SEOVerification:        validSEOVerification(cfg.Server.SEO.Verification),
		SEOOpenGraphEnabled:    cfg.Server.SEO.OpenGraph.Enabled,
		SEOTwitterEnabled:      cfg.Server.SEO.Twitter.Enabled,
		Languages:              i18n.AvailableLanguagesFor(cfg.Server.I18N.AvailableLanguages),
		Layout:                 "public",
		ActivePage:             activePage,
		Version:                Version,
		CommitID:               CommitID,
		BuildDate:              footerBuildDate(),
		CSRFToken:              CSRFTokenFromContext(r.Context()),
		OwnerTokenCookieExists: requestHasOwnerTokenCookie(r),
		CurrentPath:            r.URL.Path,
		Privacy:                cfg.Server.Privacy,
		ConsentShowPreferences: cfg.Server.Privacy.Consent.ShowPreferences,
		ConsentPreferencesText: cfg.Server.Privacy.Consent.PreferencesText,
		PrivacyRetentionPeriod: cfg.Server.Privacy.Retention.PeriodFor(lang),
		PrivacyCollection:      template.HTML(text.MarkdownToHTML(cfg.Server.Privacy.DataCollectionContent())),
		PrivacyUsage:           template.HTML(text.MarkdownToHTML(cfg.Server.Privacy.DataUsageContent())),
		PrivacySecurity:        template.HTML(text.MarkdownToHTML(cfg.Server.Privacy.DataSecurityContent())),
		HeaderExtension:        operatorHTML(r, "header"),
		FooterExtension:        operatorHTML(r, "footer"),
		Categories:             categories,
		HelpPages:              pageRegistry.Help,
		PreferencePages:        pageRegistry.Preferences,
		HelpHubPath:            pageRegistry.HelpHubPath,
		PreferencesHubPath:     pageRegistry.PreferencesHubPath,
		DocumentationURL:       config.DocumentationURL,
		OwnerTokensPath:        pageRegistry.OwnerTokensPath,
		TotalTools:             len(toolPages()),
		TotalCategories:        len(categories),
		FaviconURL:             brandingAssetURL(cfg.Server.Branding.Favicon, brandingFaviconRoute, brandingDefaultFavicon),
		LogoURL:                brandingAssetURL(cfg.Server.Branding.Logo, brandingLogoRoute, brandingDefaultLogo),
	}
	data.ConsentPreferencesText = localizedConfigText(data.ConsentPreferencesText, config.DefaultPrivacyConsentPreferencesText, lang, "cookie_consent.manage_preferences")
	data.Privacy.Cookies.Essential.Description = localizedConfigText(data.Privacy.Cookies.Essential.Description, config.DefaultPrivacyEssentialCookieDescription, lang, "cookie_consent.essential_description")
	data.Privacy.Cookies.Preferences.Description = localizedConfigText(data.Privacy.Cookies.Preferences.Description, config.DefaultPrivacyPreferencesCookieDescription, lang, "cookie_consent.preference_description")
	data.Privacy.Cookies.Analytics.Description = localizedConfigText(data.Privacy.Cookies.Analytics.Description, config.DefaultPrivacyAnalyticsCookieDescription, lang, "cookie_consent.analytics_description")
	data.Privacy.Cookies.Analytics.DescriptionSuffixNotSold = localizedConfigText(data.Privacy.Cookies.Analytics.DescriptionSuffixNotSold, config.DefaultPrivacyAnalyticsSuffixNotSold, lang, "cookie_consent.analytics_suffix_not_sold")
	data.Privacy.Cookies.Analytics.DescriptionSuffixSold = localizedConfigText(data.Privacy.Cookies.Analytics.DescriptionSuffixSold, config.DefaultPrivacyAnalyticsSuffixSold, lang, "cookie_consent.analytics_suffix_sold")
	data.ConsentVisible, data.ConsentMessage, data.ConsentPolicyURL, data.ConsentPolicyText, data.ConsentDeclineText, data.ConsentAcceptText, data.Announcements = siteBannerData(cfg, r)
	data.ConsentAnalytics = readCookieConsent(r).Analytics
	if trackingAllowed(cfg, r) {
		tracking := buildTrackingOutput(cfg.Server.Tracking)
		markup := tracking.Tags
		if tracking.Body != "" {
			markup += `<script async src="` + stdhtml.EscapeString(sameOriginPath(baseURL, "/server/tracking.js")) + `"></script>`
		}
		data.TrackingTags = template.HTML(markup)
		data.TrackingNoscript = template.HTML(tracking.Noscript)
	}
	description := data.PageDescription
	if description == "" {
		description = data.SiteDescription
	}
	data.SEOJSONLD = websiteJSONLD(data.SiteTitle, description, canonicalPageURL(r, cfg.Server.SEO.Canonical))
	if activePage == "about" {
		data.AboutExtension = cardContentHeadings(operatorHTML(r, "about"))
	}
	if activePage == "privacy" {
		data.PrivacyExtension = cardContentHeadings(operatorHTML(r, "privacy"))
	}
	// The footer's overlay row is published only when Tor is actually
	// running with an address, per PART 16's
	// {{ if and .TorEnabled .TorRunning .OnionAddress }} guard.
	if m := tor.Get(); m != nil {
		data.TorEnabled = true
		data.TorRunning = m.Running()
		data.OnionAddress = m.OnionAddress()
	}
	if m := i2p.Get(); m != nil {
		snapshot := m.Snapshot()
		data.I2PEnabled = snapshot.Enabled
		data.I2PRunning = snapshot.Running
		data.I2PAddress = snapshot.Address
	}
	return data
}

func requestHasOwnerTokenCookie(r *http.Request) bool {
	if r == nil {
		return false
	}
	cookie, err := r.Cookie(paths.OwnerTokenCookieName)
	return err == nil && cookie.Value != ""
}

// APIBasePath returns the configured REST API prefix, defaulting to v1.
func APIBasePath(cfg *config.ServerConfig) string {
	version := "v1"
	if cfg != nil && strings.TrimSpace(cfg.Server.APIVersion) != "" {
		version = strings.Trim(strings.TrimSpace(cfg.Server.APIVersion), "/")
	}
	return "/api/" + version
}

// footerBuildDate renders the compiled-in build timestamp in the footer
// format PART 16 mandates for {build_datetime}: "%B %d, %Y at %H:%M:%S %Z",
// which is zero-padded on the day. An unparseable or unset BuildDate yields
// an empty string so the footer's build row drops out entirely rather than
// showing a broken value.
func footerBuildDate() string {
	if BuildDate == "" {
		return ""
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05Z", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, BuildDate); err == nil {
			return t.Format("January 02, 2006 at 15:04:05 MST")
		}
	}
	return ""
}

// pageTemplates holds pre-parsed templates for each page
var pageTemplates map[string]*template.Template

// templateFuncs exposes the i18n layer to templates so no user-facing string
// has to be hardcoded in a .tmpl file (AI.md PART 30). "t" translates a key,
// "tf" translates with {placeholder} substitution, "tp" selects a CLDR plural
// form, and "dir" yields the text direction for the <html dir> attribute.
func templateFuncs() template.FuncMap {
	return template.FuncMap{
		"repoURL": func() string { return "https://github.com/" + paths.OrgName + "/" + paths.ProjectName },
		// "dict" builds placeholder arguments for tf from key/value pairs.
		// It keeps template translations typed and avoids presentation-only
		// maps on PageData.
		"dict": func(values ...any) (map[string]string, error) {
			if len(values)%2 != 0 {
				return nil, fmt.Errorf("dict requires key/value pairs")
			}
			result := make(map[string]string, len(values)/2)
			for i := 0; i < len(values); i += 2 {
				key, ok := values[i].(string)
				if !ok {
					return nil, fmt.Errorf("dict key %d must be a string", i/2)
				}
				value, ok := values[i+1].(string)
				if !ok {
					return nil, fmt.Errorf("dict value for %q must be a string", key)
				}
				result[key] = value
			}
			return result, nil
		},
		"t": func(lang, key string) string {
			return i18n.Translate(lang, key)
		},
		"tf": func(lang, key string, args map[string]string) string {
			return i18n.TranslateFormat(lang, key, args)
		},
		"tp": func(lang, group string, count int, args map[string]string) string {
			return i18n.TranslatePlural(lang, group, count, args)
		},
		"dir": i18n.Dir,
		// "asset" stamps a static asset path with the running build stamp so
		// no template emits a bare, indefinitely cacheable /static/... URL
		// (AI.md PART 9 "Asset Version-Busting").
		"asset": assetURL,
		// "path" derives the origin-relative prefix from request-aware BaseURL.
		"path":        sameOriginPath,
		"homepageURL": homepageURL,
		// "csrfField" renders the hidden double-submit input every
		// server-rendered mutating form needs (AI.md PART 16).
		"csrfField": csrfFieldHTML,
		// "nextTheme" gives the theme toggle a server-computed target derived
		// from the theme in effect for this request (AI.md PART 16 "Theme
		// Cycle Logic"), so repeated clicks keep cycling.
		"nextTheme": NextTheme,
	}
}

func javascriptMessagesJSON(language string) string {
	keys := []string{
		"common.loading",
		"javascript.copied",
		"javascript.copy_failed",
		"javascript.processing",
		"javascript.error",
		"javascript.request_failed",
		"javascript.generated_image",
		"javascript.loading",
		"javascript.looking_up",
		"javascript.generating",
		"javascript.favorite_added",
		"javascript.favorite_removed",
		"javascript.update_available",
		"javascript.update_now",
		"javascript.later",
	}
	messages := make(map[string]string, len(keys))
	for _, key := range keys {
		messages[key] = i18n.Translate(language, key)
	}
	encoded, err := json.Marshal(messages)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

func homepageURL(baseURL string, rawValue any) string {
	var value string
	switch candidate := rawValue.(type) {
	case string:
		value = candidate
	case *string:
		if candidate == nil {
			return "#"
		}
		value = *candidate
	default:
		return "#"
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.User != nil {
		return "#"
	}
	if parsed.IsAbs() {
		if parsed.Scheme == "https" && parsed.Host != "" {
			return value
		}
		return "#"
	}
	if strings.HasPrefix(value, "//") {
		return "#"
	}
	return sameOriginPath(baseURL, value)
}

func sameOriginPath(baseURL, value string) string {
	base, err := url.Parse(baseURL)
	prefix := ""
	if err == nil {
		prefix = validURLPrefix(base.Path)
	}
	if !strings.HasPrefix(value, "/") {
		value = "/" + value
	}
	return prefix + value
}

// initTemplates initializes all page templates with their dependencies
func initTemplates() error {
	pageTemplates = make(map[string]*template.Template)

	// Public pages use base layout
	publicPages := []string{
		"index", "text", "crypto", "datetime", "network", "docs_swagger", "docs_graphql", "error", "about", "privacy", "dpo", "contact", "help", "help_mcp", "terms", "security", "security_policy", "preferences", "preferences_sync", "healthz",
		"categories", "convert", "dev", "docker", "fun", "generate", "geo", "image", "language", "lorem", "math",
		"osint", "parse", "research", "system", "testing", "validate", "weather",
	}

	for _, page := range publicPages {
		tmpl, err := template.New(page).Funcs(templateFuncs()).ParseFS(templatesFS,
			"template/layout/public.tmpl",
			"template/partial/*.tmpl",
			"template/partial/public/*.tmpl",
			fmt.Sprintf("template/page/%s.tmpl", page),
		)
		if err != nil {
			return fmt.Errorf("failed to parse %s template: %w", page, err)
		}
		pageTemplates[page] = tmpl
	}

	// Per-tool detail pages are nested under template/page/tools/{category}/{tool}.tmpl.
	for _, tp := range toolPages() {
		key := tp.category + "/" + tp.tool
		contentTemplate := fmt.Sprintf("template/page/tools/%s.tmpl", key)
		tmpl, err := template.New(key).Funcs(templateFuncs()).ParseFS(templatesFS,
			"template/layout/public.tmpl",
			"template/partial/*.tmpl",
			"template/partial/public/*.tmpl",
			contentTemplate,
		)
		if err != nil {
			return fmt.Errorf("failed to parse %s tool template: %w", key, err)
		}
		pageTemplates[key] = tmpl
	}

	return nil
}

// toolPage describes one per-tool detail page nested under a category
type toolPage struct {
	category    string
	tool        string
	title       string
	description string
}

var toolMetadataKeyCache sync.Map
var toolMetadataPattern = regexp.MustCompile(`(?s)<h1 class="tool-title">\s*\{\{t \.Lang "([^"]+)"\}\}.*?</h1>.*?<p class="tool-description">\s*\{\{tf? \.Lang "([^"]+)"`)

func toolMetadataKeys(category, tool string) (string, string) {
	cacheKey := category + "/" + tool
	if cached, ok := toolMetadataKeyCache.Load(cacheKey); ok {
		keys := cached.([2]string)
		return keys[0], keys[1]
	}
	var keys [2]string
	if contents, err := templatesFS.ReadFile("template/page/tools/" + category + "/" + tool + ".tmpl"); err == nil {
		if matches := toolMetadataPattern.FindSubmatch(contents); len(matches) == 3 {
			keys = [2]string{string(matches[1]), string(matches[2])}
		}
	}
	toolMetadataKeyCache.Store(cacheKey, keys)
	return keys[0], keys[1]
}

func categoryMetadata(lang, category string) (string, string) {
	for _, item := range allCategories() {
		if strings.TrimPrefix(item.Path, "/") == category {
			return i18n.Translate(lang, item.NameKey), i18n.Translate(lang, item.DescriptionKey)
		}
	}
	return "", ""
}

// toolPages lists the implemented tool pages and their category routes.
func toolPages() []toolPage {
	return []toolPage{
		{category: "crypto", tool: "hash", title: "Hash Generator", description: "Generate cryptographic hashes using SHA-256, SHA-384, and SHA-512"},
		{category: "crypto", tool: "jwt", title: "JWT Decoder", description: "Decode and inspect JSON Web Tokens (JWT). View header, payload, and signature details"},
		{category: "crypto", tool: "totp", title: "TOTP Generator", description: "Generate a time-based one-time password secret, provisioning URI, and current code"},
		{category: "crypto", tool: "random", title: "Random Bytes", description: "Generate cryptographically secure random bytes as raw values and hex encoding"},
		{category: "crypto", tool: "password", title: "Password Generator", description: "Generate secure random passwords with customizable length and character sets"},
		{category: "crypto", tool: "encrypt", title: "AES Encrypt", description: "Encrypt text with AES-256-GCM using a passphrase-derived key"},
		{category: "crypto", tool: "decrypt", title: "AES Decrypt", description: "Decrypt AES-256-GCM ciphertext using the original passphrase"},
		{category: "crypto", tool: "rsa", title: "RSA Encrypt/Decrypt", description: "Generate an RSA keypair, or encrypt/decrypt text with RSA-OAEP (SHA-256)"},
		{category: "crypto", tool: "hmac", title: "HMAC Generator", description: "Compute an HMAC-SHA-256 of a message using a secret key"},
		{category: "crypto", tool: "certificate", title: "X.509 Certificate", description: "Generate a self-signed X.509 certificate, or parse an existing PEM certificate's details"},
		{category: "crypto", tool: "ed25519", title: "Ed25519 Sign/Verify", description: "Generate an Ed25519 keypair, sign a message, or verify a signature"},
		{category: "crypto", tool: "pgp", title: "PGP Encrypt/Decrypt", description: "Generate a PGP keypair, or encrypt/decrypt a message with PGP"},
		{category: "datetime", tool: "now", title: "Current Time", description: "Get the current timestamp in multiple formats including Unix, ISO 8601, and human-readable"},
		{category: "network", tool: "ip", title: "IP Address Lookup", description: "Get detailed information about any IP address including location, ISP, and network details"},
		{category: "network", tool: "headers", title: "Request Headers", description: "Inspect the caller-identifying headers sent with the request"},
		{category: "network", tool: "dns", title: "DNS Lookup", description: "Query DNS records for any domain. Supports A, AAAA, CNAME, MX, TXT, and NS"},
		{category: "text", tool: "uuid", title: "UUID Generator", description: "Generate UUIDs (v1, v3, v4, v5, v6, v7) for use in applications and databases"},
		{category: "text", tool: "hash", title: "Hash Generator", description: "Generate cryptographic hashes using SHA-256, SHA-384, and SHA-512"},
		{category: "crypto", tool: "bcrypt", title: "Bcrypt Hash", description: "Hash a password using bcrypt with a configurable cost factor"},
		{category: "crypto", tool: "pin", title: "PIN Generator", description: "Generate a random numeric PIN of a given length"},
		{category: "crypto", tool: "password-strength", title: "Password Strength Checker", description: "Check the estimated strength of a password"},
		{category: "datetime", tool: "timestamp", title: "Unix Timestamp", description: "Get the current Unix timestamp"},
		{category: "network", tool: "user-agent", title: "User-Agent Lookup", description: "Inspect the User-Agent header sent with the request"},
		{category: "network", tool: "mac", title: "MAC Vendor Lookup", description: "Look up the hardware vendor for a MAC address"},
		{category: "docker", tool: "version", title: "Docker Version", description: "Look up the latest available Docker Engine version"},
		{category: "docker", tool: "port-mapping", title: "Port Mapping Helper", description: "Format or parse a Docker host:container port mapping"},
		{category: "docker", tool: "volume-helper", title: "Volume Mount Helper", description: "Format a Docker host:container volume mount string"},
		{category: "docker", tool: "dockerfile-generate", title: "Dockerfile Generator", description: "Generate a Dockerfile from a structured configuration"},
		{category: "docker", tool: "run-to-compose", title: "Run to Compose", description: "Convert docker run to docker-compose"},
		{category: "docker", tool: "compose-to-run", title: "Compose to Run", description: "Convert docker-compose to docker run"},
		{category: "docker", tool: "dockerfile-lint", title: "Dockerfile Linter", description: "Lint and validate Dockerfiles"},
		{category: "docker", tool: "compose-validate", title: "Compose Validator", description: "Validate docker-compose files"},
		{category: "docker", tool: "env-parser", title: "ENV Parser", description: "Parse environment variables"},
		{category: "docker", tool: "network-helper", title: "Network Helper", description: "Generate network configurations"},
		{category: "docker", tool: "best-practices", title: "Best Practices", description: "Docker best practices guide"},
		{category: "docker", tool: "security-scan", title: "Security Scanner", description: "Scan for security issues"},
		{category: "docker", tool: "size-optimizer", title: "Size Optimizer", description: "Optimize image size"},
		{category: "network", tool: "subnet", title: "Subnet Calculator", description: "Calculate network, broadcast, and host range details for a CIDR block"},
		{category: "network", tool: "ula", title: "ULA Generator", description: "Generate an RFC 4193 IPv6 unique-local-address prefix"},
		{category: "network", tool: "port", title: "Random Port", description: "Suggest a random unprivileged TCP/UDP port"},
		{category: "network", tool: "ping", title: "Ping Tool", description: "Measure TCP connect round-trip latency to a host"},
		{category: "network", tool: "ssl", title: "SSL Certificate Info", description: "Check SSL certificate subject, issuer, and validity for a host"},
		{category: "network", tool: "url", title: "URL Parser", description: "Parse and analyze a URL into its component parts"},
		{category: "network", tool: "whois", title: "WHOIS Lookup", description: "Look up domain and IP WHOIS registration information"},
		{category: "weather", tool: "current", title: "Current Weather", description: "Get current weather conditions for a location"},
		{category: "weather", tool: "forecast", title: "Weather Forecast", description: "Get a 1-16 day weather forecast for a location"},
		{category: "weather", tool: "air-quality", title: "Air Quality", description: "Get current air quality index and pollutant levels for a location"},
		{category: "weather", tool: "alerts", title: "Weather Alerts", description: "Get active government weather alerts for a location (NWS, Environment Canada, MeteoAlarm)"},
		{category: "weather", tool: "astronomy", title: "Astronomy", description: "Get sunrise, sunset, and daylight data for a location"},
		{category: "weather", tool: "historical", title: "Historical Weather", description: "Get historical daily weather for a location over a date range"},
		{category: "weather", tool: "hourly", title: "Hourly Forecast", description: "Get an hourly weather forecast for a location"},
		{category: "weather", tool: "marine", title: "Marine Conditions", description: "Get current marine and ocean conditions for a coastal location"},
		{category: "weather", tool: "pollen", title: "Pollen Count", description: "Get current pollen counts for a location"},
		{category: "weather", tool: "uv", title: "UV Index", description: "Get the current UV index for a location"},
		{category: "geo", tool: "ip", title: "IP Geolocation", description: "Look up geolocation details for a public IP address"},
		{category: "geo", tool: "distance", title: "Distance Calculator", description: "Calculate the great-circle distance between two coordinates"},
		{category: "geo", tool: "bearing", title: "Bearing Calculator", description: "Calculate the initial compass bearing from one coordinate to another"},
		{category: "geo", tool: "midpoint", title: "Midpoint Calculator", description: "Calculate the geographic midpoint between two coordinates"},
		{category: "geo", tool: "geocode", title: "Geocode Address", description: "Convert address to coordinates"},
		{category: "geo", tool: "reverse", title: "Reverse Geocode", description: "Get address from coordinates"},
		{category: "geo", tool: "timezone", title: "Timezone Lookup", description: "Get timezone from coordinates"},
		{category: "geo", tool: "country", title: "Country Info", description: "Get country information and codes"},
		{category: "geo", tool: "geohash", title: "Geohash Encoder", description: "Encode coordinates to geohash"},
		{category: "geo", tool: "h3", title: "H3 Encoder", description: "Uber H3 hexagonal indexing"},
		{category: "geo", tool: "pluscode", title: "Plus Codes", description: "Google Plus Codes encoding"},
		{category: "geo", tool: "bbox", title: "Bounding Box", description: "Calculate bounding boxes"},
		{category: "convert", tool: "length", title: "Length Converter", description: "Convert a length value between feet, meters, inches, centimeters, miles, and kilometers"},
		{category: "convert", tool: "temperature", title: "Temperature Converter", description: "Convert a temperature value between Celsius, Fahrenheit, and Kelvin"},
		{category: "convert", tool: "weight", title: "Weight Converter", description: "Convert a weight value between pounds, kilograms, ounces, and grams"},
		{category: "convert", tool: "volume", title: "Volume Converter", description: "Convert a volume value between gallons and liters"},
		{category: "convert", tool: "time", title: "Time Converter", description: "Convert a time value between seconds, minutes, hours, and days"},
		{category: "convert", tool: "area", title: "Area Converter", description: "Convert an area value between square meters, square feet, acres, and hectares"},
		{category: "convert", tool: "data", title: "Data Size Converter", description: "Convert a data size value between bytes, kilobytes, megabytes, gigabytes, and terabytes"},
		{category: "convert", tool: "energy", title: "Energy Converter", description: "Convert an energy value between joules, calories, and kilowatt-hours"},
		{category: "convert", tool: "pressure", title: "Pressure Converter", description: "Convert a pressure value between pascals, bar, PSI, and atmospheres"},
		{category: "convert", tool: "speed", title: "Speed Converter", description: "Convert a speed value between mph, km/h, m/s, and knots"},
		{category: "convert", tool: "color", title: "Color Converter", description: "Convert a color between hex, RGB, and HSL representations"},
		{category: "convert", tool: "currency", title: "Currency Converter", description: "Convert an amount between currencies using live ECB reference rates"},
		{category: "math", tool: "calculate", title: "Calculator", description: "Run add/subtract/multiply/divide and other math operations"},
		{category: "math", tool: "gcd", title: "GCD Calculator", description: "Find the greatest common divisor of two integers"},
		{category: "math", tool: "percentage", title: "Percentage Calculator", description: "Calculate a percentage of a value or the percentage change between two values"},
		{category: "math", tool: "logarithm", title: "Logarithm Calculator", description: "Calculate natural, base-10, or base-2 logarithms"},
		{category: "math", tool: "trigonometry", title: "Trigonometry Calculator", description: "Calculate sine, cosine, and tangent of an angle in radians"},
		{category: "math", tool: "prime", title: "Prime Checker", description: "Check whether a number is prime"},
		{category: "math", tool: "random", title: "Random Number Generator", description: "Generate a random integer within a range"},
		{category: "math", tool: "stats", title: "Statistics Calculator", description: "Calculate min, max, sum, average, and median of a list of numbers"},
		{category: "math", tool: "fibonacci", title: "Fibonacci Generator", description: "Generate the first N numbers of the Fibonacci sequence"},
		{category: "math", tool: "base", title: "Base Converter", description: "Convert a number between bases 2-36"},
		{category: "math", tool: "matrix", title: "Matrix Calculator", description: "Add, multiply, or find the determinant of matrices"},
		{category: "math", tool: "sequence", title: "Sequence Generator", description: "Generate arithmetic or geometric number sequences"},
		{category: "parse", tool: "json", title: "JSON Parser", description: "Parse a raw JSON document and view the decoded structure"},
		{category: "parse", tool: "xml", title: "XML Parser", description: "Parse a raw XML document and view the decoded structure"},
		{category: "parse", tool: "csv", title: "CSV Parser", description: "Parse a CSV document (first row as headers) into structured rows"},
		{category: "parse", tool: "jwt", title: "JWT Parser", description: "Decode and inspect the header, payload, and signature of a JSON Web Token"},
		{category: "parse", tool: "env", title: "Env Parser", description: "Parse .env-style KEY=VALUE documents into a key/value map"},
		{category: "parse", tool: "html", title: "HTML Parser", description: "Parse an HTML document into a structural summary (title, meta, headings, links, images, forms)"},
		{category: "parse", tool: "ini", title: "INI Parser", description: "Parse an INI document into sections of key/value pairs"},
		{category: "parse", tool: "log", title: "Log Parser", description: "Best-effort parse of log lines into timestamp, level, and message"},
		{category: "parse", tool: "markdown", title: "Markdown Structure Parser", description: "Extract headings, links, and code blocks from a Markdown document"},
		{category: "parse", tool: "sql", title: "SQL Structure Parser", description: "Best-effort extraction of statement type, tables, and columns from a SQL statement"},
		{category: "parse", tool: "toml", title: "TOML Parser", description: "Parse a TOML document into a structured map"},
		{category: "parse", tool: "yaml", title: "YAML Parser", description: "Parse a YAML document into a structured map"},
		{category: "research", tool: "citation", title: "Citation Formatter", description: "Format a reference into an APA, MLA, or Chicago style citation"},
		{category: "research", tool: "doi", title: "DOI Validator", description: "Validate a DOI and get its canonical https://doi.org resolver URL"},
		{category: "research", tool: "arxiv", title: "arXiv Lookup", description: "Look up an arXiv paper by ID using the free, keyless arXiv API"},
		{category: "research", tool: "isbn", title: "ISBN Lookup", description: "Look up book metadata by ISBN using the free, keyless Open Library API"},
		{category: "fun", tool: "joke", title: "Random Joke", description: "Get a random joke type paired with a fortune-cookie style saying"},
		{category: "fun", tool: "fortune", title: "Random Fortune", description: "Get a single random fortune-cookie style saying"},
		{category: "fun", tool: "dad-joke", title: "Dad Jokes", description: "Classic dad jokes"},
		{category: "fun", tool: "programming-joke", title: "Programming Jokes", description: "Jokes for developers"},
		{category: "fun", tool: "quote", title: "Random Quote", description: "Inspirational quotes"},
		{category: "fun", tool: "fact", title: "Random Fact", description: "Interesting facts"},
		{category: "fun", tool: "riddle", title: "Riddles", description: "Brain teasers and riddles"},
		{category: "fun", tool: "trivia", title: "Trivia Questions", description: "Random trivia"},
		{category: "fun", tool: "motivational", title: "Motivational Quote", description: "Get motivated"},
		{category: "fun", tool: "insult", title: "Insult Generator", description: "Playful, harmless roasts and mock insults"},
		{category: "fun", tool: "compliment", title: "Compliment Generator", description: "Random compliments"},
		{category: "fun", tool: "meme", title: "Meme Generator", description: "Classic meme caption text"},
		{category: "lorem", tool: "person", title: "Fake Person", description: "Generate a fake person with a name, email, and phone number"},
		{category: "lorem", tool: "address", title: "Fake Address", description: "Generate a fake street address"},
		{category: "lorem", tool: "company", title: "Fake Company", description: "Generate a fake company name and catchphrase"},
		{category: "testing", tool: "http", title: "Mock HTTP Response", description: "Generate a mock API response fixture and measure execution time"},
		{category: "testing", tool: "assertions", title: "Assertion Runner", description: "Run an equal, not_equal, contains, true, or false assertion and get a pass/fail result"},
		{category: "testing", tool: "fixtures", title: "Test Fixture Generator", description: "Generate a named test fixture (user, api_response, or custom type)"},
		{category: "testing", tool: "fake-data", title: "Fake Data Generator", description: "Generate a fake test email, username, or mock user"},
		{category: "testing", tool: "api-client", title: "API Client Code Generator", description: "Generate curl, JavaScript, Python, and Go client code for an HTTP request"},
		{category: "testing", tool: "curl-generator", title: "curl Command Generator", description: "Generate a single curl command from a method, URL, headers, and body"},
		{category: "testing", tool: "postman", title: "Postman Collection Generator", description: "Generate a minimal Postman Collection v2.1 JSON for an HTTP request"},
		{category: "testing", tool: "request-inspector", title: "Request Inspector", description: "Inspect the method, headers, query parameters, and body of the current request"},
		{category: "testing", tool: "status-codes", title: "HTTP Status Code Reference", description: "Look up an HTTP status code's reason phrase and description, or browse the full table"},
		{category: "testing", tool: "response-generator", title: "Mock Response Generator", description: "Generate a mock API response fixture"},
		{category: "testing", tool: "webhook", title: "Webhook Inspector", description: "POST a payload and get back an inspection of its headers and body"},
		{category: "osint", tool: "email", title: "Email Intelligence", description: "Validate an email address and check for MX records"},
		{category: "osint", tool: "domain", title: "WHOIS Lookup", description: "Look up registrar, creation/expiry dates, and nameservers for a domain"},
		{category: "osint", tool: "ip", title: "IP Intelligence", description: "Look up geolocation and ISP information for a public IP address"},
		{category: "osint", tool: "cert", title: "TLS Certificate Lookup", description: "Inspect a domain's TLS certificate details"},
		{category: "osint", tool: "subdomain", title: "Subdomain Discovery", description: "Discover subdomains of a domain by resolving common subdomain labels"},
		{category: "osint", tool: "tech-stack", title: "Tech Stack Detection", description: "Detect web server, framework, and CMS signatures from a site's HTTP response"},
		{category: "dev", tool: "format-json", title: "Format JSON", description: "Pretty-print and re-indent a raw JSON document"},
		{category: "dev", tool: "base64", title: "Base64 Encode/Decode", description: "Encode or decode text using standard or URL-safe base64"},
		{category: "dev", tool: "url-encode", title: "URL Encode/Decode", description: "Encode or decode text for safe use in URLs"},
		{category: "validate", tool: "email", title: "Validate Email", description: "Check whether an email address is correctly formatted"},
		{category: "validate", tool: "credit-card", title: "Validate Credit Card", description: "Check a credit card number against the Luhn algorithm"},
		{category: "validate", tool: "domain", title: "Validate Domain", description: "Check whether a domain name is correctly formatted"},
		{category: "validate", tool: "ip", title: "Validate IP Address", description: "Check whether a string is a valid IPv4 or IPv6 address"},
		{category: "validate", tool: "json", title: "Validate JSON", description: "Check whether a request body is well-formed JSON"},
		{category: "validate", tool: "mac", title: "Validate MAC Address", description: "Check whether a string is a correctly formatted MAC address"},
		{category: "validate", tool: "phone", title: "Validate Phone Number", description: "Check whether a string is a correctly formatted phone number"},
		{category: "validate", tool: "url", title: "Validate URL", description: "Check whether a string is a correctly formatted URL"},
		{category: "validate", tool: "uuid", title: "Validate UUID", description: "Check whether a string is a correctly formatted UUID"},
		{category: "validate", tool: "iban", title: "Validate IBAN", description: "Check an IBAN against the ISO 13616 mod-97 checksum"},
		{category: "validate", tool: "isbn", title: "Validate ISBN", description: "Check an ISBN-10 or ISBN-13 book number's check digit"},
		{category: "validate", tool: "vat", title: "Validate VAT Number", description: "Check an EU/UK/CH/NO VAT number's structural format"},
		{category: "image", tool: "placeholder", title: "Placeholder Image", description: "Generate a placeholder image of any size, format, and background color"},
		{category: "image", tool: "resize", title: "Resize Image", description: "Upload an image and resize it to a new width and height"},
		{category: "image", tool: "crop", title: "Crop Image", description: "Upload an image and crop a region out of it"},
		{category: "image", tool: "metadata", title: "Image Metadata", description: "Upload an image and inspect its dimensions, format, and size"},
		{category: "image", tool: "convert", title: "Convert Image Format", description: "Upload an image and convert it to PNG, JPEG, or GIF"},
		{category: "image", tool: "avatar", title: "Generate Avatar", description: "Generate an initials-based avatar image"},
		{category: "image", tool: "barcode", title: "Generate Barcode", description: "Generate a 1D barcode image from text data"},
		{category: "image", tool: "qr", title: "Generate QR Code", description: "Generate a QR code image from text data or a Wi-Fi join payload"},
		{category: "image", tool: "identicon", title: "Generate Identicon", description: "Generate a deterministic identicon image from a seed"},
		{category: "image", tool: "filter", title: "Apply Image Filter", description: "Upload an image and apply a grayscale, sepia, invert, blur, brighten, or darken filter"},
		{category: "image", tool: "optimize", title: "Optimize Image", description: "Upload an image and re-encode it to reduce file size"},
		{category: "image", tool: "watermark", title: "Watermark Image", description: "Upload an image and tile a text watermark across it"},
		{category: "language", tool: "phonetic", title: "Phonetic Encoding", description: "Generate the Soundex and Metaphone phonetic codes for a word"},
		{category: "language", tool: "word-count", title: "Word Count", description: "Count words, characters, lines, and sentences in text"},
		{category: "language", tool: "keywords", title: "Keyword Extraction", description: "Extract the most frequent non-stopword keywords from text"},
		{category: "language", tool: "readability", title: "Readability Scores", description: "Compute Flesch Reading Ease, Flesch-Kincaid Grade, and Gunning Fog scores for text"},
		{category: "language", tool: "reading-time", title: "Reading Time", description: "Estimate reading time for text at a given words-per-minute rate"},
		{category: "language", tool: "sentiment", title: "Sentiment Analysis", description: "Score text as positive, negative, or neutral using a lexicon-based heuristic"},
		{category: "language", tool: "dictionary", title: "Dictionary Lookup", description: "Look up word definitions using the free, keyless Dictionary API"},
		{category: "language", tool: "thesaurus", title: "Thesaurus", description: "Look up word synonyms and antonyms using the free, keyless Datamuse API"},
		{category: "text", tool: "encode", title: "Encode", description: "Encode text using base64, base32, hex, URL, or HTML encoding"},
		{category: "text", tool: "decode", title: "Decode", description: "Decode text encoded with base64, base32, hex, URL, or HTML encoding"},
		{category: "text", tool: "case", title: "Case Converter", description: "Convert text between upper, lower, title, camel, snake, kebab, and other case styles"},
		{category: "text", tool: "lorem", title: "Lorem Ipsum", description: "Generate placeholder Lorem Ipsum text by word, sentence, or paragraph"},
		{category: "datetime", tool: "convert", title: "Convert Timestamp", description: "Convert a Unix timestamp to a human-readable date/time in any timezone"},
		{category: "datetime", tool: "unix", title: "To Unix Timestamp", description: "Convert a human-readable date/time string to a Unix timestamp"},
		{category: "datetime", tool: "add", title: "Add Duration", description: "Add a duration to a Unix timestamp"},
		{category: "datetime", tool: "diff", title: "Timestamp Diff", description: "Compute the difference between two Unix timestamps"},
		{category: "datetime", tool: "format", title: "Date Formatter", description: "Format dates in various styles"},
		{category: "datetime", tool: "parse", title: "Date Parser", description: "Parse date strings to timestamps"},
		{category: "datetime", tool: "cron", title: "Cron Parser", description: "Parse and explain cron expressions"},
		{category: "datetime", tool: "calendar", title: "Calendar", description: "View calendar for any month/year"},
		{category: "datetime", tool: "workdays", title: "Business Days", description: "Calculate working days between dates"},
		{category: "datetime", tool: "sunrise", title: "Sunrise/Sunset", description: "Calculate sunrise and sunset times"},
		{category: "datetime", tool: "moon", title: "Moon Phase", description: "Calculate current moon phase"},
		{category: "text", tool: "compress", title: "Compress/Decompress", description: "Compress or decompress text using gzip, zlib, or flate/deflate"},
		{category: "text", tool: "diff", title: "Text Diff", description: "Compare two blocks of text and show the differences"},
		{category: "text", tool: "extract", title: "Extract", description: "Extract emails, URLs, IP addresses, or phone numbers from text"},
		{category: "text", tool: "nanoid", title: "NanoID Generator", description: "Generate a compact, URL-friendly unique ID"},
		{category: "text", tool: "ulid", title: "ULID Generator", description: "Generate a sortable, timestamp-based unique ID"},
		{category: "text", tool: "regex", title: "Regex Tester", description: "Test a regular expression against text: match, replace, or explain"},
		{category: "dev", tool: "regex", title: "Regex Tester", description: "Test a regular expression against text: match, replace, or explain"},
		{category: "dev", tool: "echo", title: "HTTP Echo", description: "Echo back request details"},
		{category: "dev", tool: "xml-format", title: "XML Formatter", description: "Format/minify XML"},
		{category: "dev", tool: "html-format", title: "HTML Formatter", description: "Format/minify HTML"},
		{category: "dev", tool: "css-format", title: "CSS Formatter", description: "Format/minify CSS"},
		{category: "dev", tool: "js-format", title: "JavaScript Formatter", description: "Format/minify JavaScript"},
		{category: "dev", tool: "sql-format", title: "SQL Formatter", description: "Format SQL queries"},
		{category: "dev", tool: "cron", title: "Cron Tester", description: "Test cron expressions"},
		{category: "dev", tool: "jwt", title: "JWT Debugger", description: "Debug JSON Web Tokens"},
		{category: "generate", tool: "barcode", title: "Barcode", description: "EAN, UPC, Code128, Code39"},
		{category: "generate", tool: "qr", title: "QR Code", description: "QR code from text data or a Wi-Fi join payload"},
		{category: "generate", tool: "avatar", title: "Avatar", description: "Generate avatars from initials"},
		{category: "generate", tool: "config", title: "Config Files", description: "Generate configuration templates"},
		{category: "generate", tool: "sql", title: "SQL Schema", description: "Generate SQL database schemas"},
		{category: "generate", tool: "api-docs", title: "API Documentation", description: "Generate API documentation"},
		{category: "generate", tool: "license", title: "License File", description: "Generate license files"},
		{category: "generate", tool: "gitignore", title: ".gitignore", description: "Generate .gitignore files"},
		{category: "generate", tool: "dockerfile", title: "Dockerfile", description: "Generate Dockerfile templates"},
		{category: "generate", tool: "ssh-key", title: "SSH Key", description: "Generate SSH key pairs"},
		{category: "generate", tool: "identicon", title: "Identicon", description: "Generate identicons from hashes"},
		{category: "generate", tool: "placeholder", title: "Placeholder Image", description: "Generate placeholder images"},
	}
}

// toolPageHandler renders a per-tool detail page under a category
func toolPageHandler(cfg *config.ServerConfig, category, tool, title, description string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data := newPageData(cfg, r, category)
		data.PageTitle = title
		data.PageDescription = description
		if titleKey, descriptionKey := toolMetadataKeys(category, tool); titleKey != "" && descriptionKey != "" {
			data.PageTitle = i18n.Translate(data.Lang, titleKey)
			data.PageDescription = i18n.Translate(data.Lang, descriptionKey)
		}
		renderPage(w, category+"/"+tool, data)
	}
}

// renderPage renders a page using the base layout.
func renderPage(w http.ResponseWriter, page string, data PageData) {
	renderPageWithFallback(w, page, data, data)
}

func renderPageWithFallback(w http.ResponseWriter, page string, data any, fallback PageData) {
	tmpl, ok := pageTemplates[page]
	if !ok {
		renderServerError(w, fallback)
		return
	}

	var rendered bytes.Buffer
	started := time.Now()
	err := tmpl.ExecuteTemplate(&rendered, "public.tmpl", data)
	recordServerTiming(w, "render", time.Since(started))
	if err != nil {
		renderServerError(w, fallback)
		return
	}
	_, _ = w.Write(rendered.Bytes())
}

func renderServerError(w http.ResponseWriter, data PageData) {
	tmpl, ok := pageTemplates["error"]
	message := i18n.Translate(data.Lang, "errors.server_error")
	if !ok {
		http.Error(w, message, http.StatusInternalServerError)
		return
	}
	data.ErrorCode = "500"
	data.ErrorTitle = message
	data.ErrorMessage = message
	data.PageTitle = message
	var rendered bytes.Buffer
	started := time.Now()
	err := tmpl.ExecuteTemplate(&rendered, "public.tmpl", data)
	recordServerTiming(w, "render", time.Since(started))
	if err != nil {
		http.Error(w, message, http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write(rendered.Bytes())
}

func frontendNotFoundHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return frontendErrorHandler(cfg, http.StatusNotFound, "errors.not_found")
}

func frontendMethodNotAllowedHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return frontendErrorHandler(cfg, http.StatusMethodNotAllowed, "errors.method_not_allowed")
}

func frontendErrorHandler(cfg *config.ServerConfig, status int, messageKey string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			errorResponse(w, r, "", status)
			return
		}
		data := newPageData(cfg, r, "error")
		data.ErrorCode = strconv.Itoa(status)
		data.ErrorTitle = i18n.Translate(data.Lang, messageKey)
		data.ErrorMessage = data.ErrorTitle
		data.PageTitle = data.ErrorTitle
		data.PageDescription = data.ErrorMessage
		var rendered bytes.Buffer
		started := time.Now()
		err := pageTemplates["error"].ExecuteTemplate(&rendered, "public.tmpl", data)
		recordServerTiming(w, "render", time.Since(started))
		if err != nil {
			http.Error(w, i18n.Translate(data.Lang, "errors.server_error"), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write(rendered.Bytes())
	}
}

// Web handlers
func homeHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data := newPageData(cfg, r, "home")
		homepage, err := resolveHomepageData(data.Lang)
		if err != nil {
			renderServerError(w, data)
			return
		}
		data.Homepage = homepage
		data.PageTitle = data.Homepage.Title
		data.PageDescription = data.Homepage.Description
		renderPage(w, "index", data)
	}
}

func textPageHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data := newPageData(cfg, r, "text")
		data.PageTitle, data.PageDescription = categoryMetadata(data.Lang, "text")
		renderPage(w, "text", data)
	}
}

func cryptoPageHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data := newPageData(cfg, r, "crypto")
		data.PageTitle, data.PageDescription = categoryMetadata(data.Lang, "crypto")
		renderPage(w, "crypto", data)
	}
}

func categoryPageHandler(cfg *config.ServerConfig, category, title, description string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data := newPageData(cfg, r, category)
		data.PageTitle, data.PageDescription = categoryMetadata(data.Lang, category)
		if data.PageTitle == "" {
			data.PageTitle, data.PageDescription = title, description
		}
		renderPage(w, category, data)
	}
}

// allCategories lists the 21 tool categories shown on the /categories index page
func allCategories() []CategoryInfo {
	categories := []CategoryInfo{
		{Path: "/text", Icon: "📝", Name: "Text Utilities", NameKey: "categories.text.name", Description: "UUID generation, hashing, encoding, and text manipulation", DescriptionKey: "categories.text.description", Count: 89},
		{Path: "/crypto", Icon: "🔐", Name: "Cryptography", NameKey: "categories.crypto.name", Description: "Password hashing, TOTP generation, and secure passwords", DescriptionKey: "categories.crypto.description", Count: 147},
		{Path: "/datetime", Icon: "🕐", Name: "Date & Time", NameKey: "categories.datetime.name", Description: "Timestamp conversion, timezone handling, and date calculations", DescriptionKey: "categories.datetime.description", Count: 67},
		{Path: "/network", Icon: "🌐", Name: "Network Tools", NameKey: "categories.network.name", Description: "IP lookup, DNS, WHOIS, SSL, and network utilities", DescriptionKey: "categories.network.description", Count: 98},
		{Path: "/convert", Icon: "🔄", Name: "Unit Conversion", NameKey: "categories.convert.name", Description: "Length, weight, temperature, currency, and color conversions", DescriptionKey: "categories.convert.description", Count: 42},
		{Path: "/dev", Icon: "🛠️", Name: "Developer Tools", NameKey: "categories.dev.name", Description: "HTTP echo, formatters, minifiers, and development utilities", DescriptionKey: "categories.dev.description", Count: 94},
		{Path: "/docker", Icon: "🐋", Name: "Docker Tools", NameKey: "categories.docker.name", Description: "Docker run/compose conversion, linting, and validation", DescriptionKey: "categories.docker.description", Count: 24},
		{Path: "/fun", Icon: "🎉", Name: "Fun & Content", NameKey: "categories.fun.name", Description: "Jokes, quotes, facts, and random entertainment", DescriptionKey: "categories.fun.description", Count: 71},
		{Path: "/generate", Icon: "✨", Name: "Generators", NameKey: "categories.generate.name", Description: "QR codes, barcodes, configs, avatars, and more", DescriptionKey: "categories.generate.description", Count: 76},
		{Path: "/geo", Icon: "🌍", Name: "Geolocation", NameKey: "categories.geo.name", Description: "IP lookup, geocoding, distance calculations, and geo encoding", DescriptionKey: "categories.geo.description", Count: 52},
		{Path: "/image", Icon: "🖼️", Name: "Images", NameKey: "categories.image.name", Description: "Image resize, crop, filters, and manipulation", DescriptionKey: "categories.image.description", Count: 68},
		{Path: "/language", Icon: "📖", Name: "Language Tools", NameKey: "categories.language.name", Description: "Spell checking, dictionary, thesaurus, and language detection", DescriptionKey: "categories.language.description", Count: 48},
		{Path: "/lorem", Icon: "🎭", Name: "Lorem & Fake Data", NameKey: "categories.lorem.name", Description: "Generate realistic fake data for testing and development", DescriptionKey: "categories.lorem.description", Count: 3},
		{Path: "/math", Icon: "🔢", Name: "Math & Numbers", NameKey: "categories.math.name", Description: "Calculations, statistics, primes, and matrix operations", DescriptionKey: "categories.math.description", Count: 84},
		{Path: "/osint", Icon: "🕵️", Name: "OSINT Tools", NameKey: "categories.osint.name", Description: "Email intelligence, domain research, and username searches", DescriptionKey: "categories.osint.description", Count: 42},
		{Path: "/parse", Icon: "🔍", Name: "Parsers", NameKey: "categories.parse.name", Description: "Parsing JSON, YAML, XML, CSV, and format conversions", DescriptionKey: "categories.parse.description", Count: 72},
		{Path: "/research", Icon: "📚", Name: "Research Tools", NameKey: "categories.research.name", Description: "Content extraction, summarization, and citations", DescriptionKey: "categories.research.description", Count: 28},
		{Path: "/system", Icon: "🩺", Name: "Health & System", NameKey: "categories.system.name", Description: "Server health checks, system information, and version details", DescriptionKey: "categories.system.description", Count: 3},
		{Path: "/testing", Icon: "🧪", Name: "Testing Tools", NameKey: "categories.testing.name", Description: "Mocks, fixtures, assertions, and API testing", DescriptionKey: "categories.testing.description", Count: 45},
		{Path: "/validate", Icon: "✅", Name: "Validators", NameKey: "categories.validate.name", Description: "Validating emails, phones, URLs, credit cards, and more", DescriptionKey: "categories.validate.description", Count: 68},
		{Path: "/weather", Icon: "⛅", Name: "Weather", NameKey: "categories.weather.name", Description: "Current weather, forecasts, and air quality data", DescriptionKey: "categories.weather.description", Count: 27},
	}
	counts := make(map[string]int, len(categories))
	for _, page := range toolPages() {
		counts[page.category]++
	}
	for i := range categories {
		categories[i].Count = counts[strings.TrimPrefix(categories[i].Path, "/")]
	}
	return categories
}

func categoriesPageHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data := newPageData(cfg, r, "categories")
		data.PageTitle = i18n.Translate(data.Lang, "nav.categories")
		data.PageDescription = i18n.Translate(data.Lang, "help.features")
		data.Categories = allCategories()
		renderPage(w, "categories", data)
	}
}

func datetimePageHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data := newPageData(cfg, r, "datetime")
		data.PageTitle, data.PageDescription = categoryMetadata(data.Lang, "datetime")
		renderPage(w, "datetime", data)
	}
}

func aboutPageHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data := newPageData(cfg, r, "about")
		data.PageTitle = i18n.Translate(data.Lang, "about.title")
		data.PageDescription = cfg.Server.Branding.Description
		data.Categories = allCategories()
		data.Tagline = cfg.Server.Branding.Tagline
		data.Version = Version
		data.CommitID = CommitID
		data.BuildDate = BuildDate
		data.Mode = cfg.Server.Mode
		renderPage(w, "about", data)
	}
}

func privacyPageHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data := newPageData(cfg, r, "privacy")
		data.PageTitle = i18n.Translate(data.Lang, "privacy.title")
		data.PageDescription = i18n.Translate(data.Lang, "privacy.summary")
		data.UpdatedAt = footerBuildDate()
		data.DPOName, data.DPOEmail = publicDPOContact(cfg)
		renderPage(w, "privacy", data)
	}
}

func dpoPageHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data := newPageData(cfg, r, "dpo")
		data.PageTitle = i18n.Translate(data.Lang, "dpo.title")
		data.PageDescription = i18n.Translate(data.Lang, "dpo.description")
		data.DPOName, data.DPOEmail = publicDPOContact(cfg)
		renderPage(w, "dpo", data)
	}
}

func dpoAPIHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name, email := publicDPOContact(cfg)
		privacyURL := BuildURL(requestWithServerConfig(r, cfg), "/server/privacy")
		writeEnvelopeOK(w, http.StatusOK, responseObject(responseField("name", name), responseField("email", email), responseField("privacy_url", privacyURL)))
	}
}

func publicDPOContact(cfg *config.ServerConfig) (name, email string) {
	if cfg == nil {
		return "", ""
	}
	contact := cfg.Server.Contact
	name = strings.TrimSpace(contact.DPO.Name)
	email = strings.TrimSpace(contact.DPO.Email)
	if email == "" {
		email = strings.TrimSpace(contact.General.Email)
	}
	return name, email
}

func helpPageHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data := newPageData(cfg, r, "help")
		data.PageTitle = i18n.Translate(data.Lang, "help.title")
		data.PageDescription = i18n.Translate(data.Lang, "help.getting_started")
		data.RateLimitRequests = cfg.Server.RateLimit.Read.Requests
		data.RateLimitWindow = cfg.Server.RateLimit.Read.Window
		renderPage(w, "help", data)
	}
}

// swaggerUIHandler serves the Swagger UI at the PART 14 canonical
// /server/docs/swagger path; it fetches its spec from /api/swagger.
func swaggerUIHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data := newPageData(cfg, r, "api")
		data.PageTitle = i18n.TranslateFormat(data.Lang, "swagger.title", map[string]string{"app_name": cfg.Server.Branding.Title})
		data.PageDescription = i18n.Translate(data.Lang, "swagger.description")
		data.DocsStylesheets = swagger.UIStylesheets()
		data.DocsScripts = swagger.UIScripts()
		data.DocsEndpoint = BuildURL(requestWithServerConfig(r, cfg), APIBasePath(cfg)+"/server/swagger")
		renderPage(w, "docs_swagger", data)
	}
}

// apiSwaggerSpecHandler serves the OpenAPI JSON spec. Mounted at both
// /api/swagger (unversioned alias) and /api/{api_version}/server/swagger (versioned
// canonical) — same handler, no redirect, per PART 14. JSON only, no YAML.
func apiSwaggerSpecHandler(cfg *config.ServerConfig) http.HandlerFunc {
	apiVersion := strings.TrimPrefix(APIBasePath(cfg), "/api/")
	return func(w http.ResponseWriter, r *http.Request) {
		r = requestWithServerConfig(r, cfg)
		swagger.ServeEmbeddedSuperset(Version, BuildURL(r, ""), apiVersion, func(condition string) bool {
			return apiRouteConditionEnabled(cfg, condition)
		}).ServeHTTP(w, r)
	}
}

func isInternalAPIRoute(path string) bool {
	if path == "/api/metrics" || strings.HasPrefix(path, "/api/metrics/") {
		return true
	}
	segments := strings.Split(strings.Trim(path, "/"), "/")
	return len(segments) >= 4 && segments[0] == "api" && segments[2] == "server" && segments[3] == "metrics"
}

func apiRouteConditionEnabled(cfg *config.ServerConfig, condition string) bool {
	switch strings.TrimSpace(condition) {
	case "", "always", "true":
		return true
	case "server.metrics.enabled":
		return cfg.Server.Metrics.Enabled
	case "server.metrics.root.enabled":
		return cfg.Server.Metrics.Root.Enabled
	case "server.healthz.root.enabled":
		return cfg.Server.Healthz.Root.Enabled
	case "--debug":
		return cfg.Runtime.Debug || mode.ShouldShowDebugEndpoints()
	default:
		return false
	}
}

// graphqlUIHandler serves the GraphiQL UI at the PART 14 canonical
// /server/docs/graphql path; it posts queries to the versioned endpoint.
func graphqlUIHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data := newPageData(cfg, r, "api")
		data.PageTitle = i18n.TranslateFormat(data.Lang, "graphql.title", map[string]string{"app_name": cfg.Server.Branding.Title})
		data.PageDescription = i18n.Translate(data.Lang, "graphql.description")
		data.DocsStylesheets = graphql.UIStylesheets()
		data.DocsScripts = graphql.UIScripts()
		data.DocsEndpoint = BuildURL(requestWithServerConfig(r, cfg), APIBasePath(cfg)+"/server/graphql")
		renderPage(w, "docs_graphql", data)
	}
}

// mountMetrics registers the PART 20 metrics surface. The bare
// /server/metrics path is an alias for /server/metrics/prometheus (same
// handler, never a redirect), and the whole prefix is repeated at the
// versioned API path, the unversioned API alias, and — gated on
// server.metrics.root.enabled — the root alias Prometheus scrapers default
// to. Every service is wrapped in metrics.AuthMiddleware, which enforces
// the per-service bearer token in constant time.
func mountMetrics(r chi.Router, cfg *config.ServerConfig) {
	mc := cfg.Server.Metrics
	m := metrics.GetMetrics()

	wrap := func(token string, h http.Handler) http.HandlerFunc {
		handler := metrics.AuthMiddleware(token, mc.Auth.AllowUnauthenticated, h)
		return handler.ServeHTTP
	}
	prometheusHandler := wrap(mc.Auth.Tokens.Prometheus, m.PrometheusHandler())
	grafanaHandler := wrap(mc.Auth.Tokens.Grafana, m.GrafanaHandler(paths.ProjectName))
	var lokiStatus metrics.LokiStatusSource
	if logger := GetLogger(); logger != nil {
		lokiStatus = logger.remote
	}
	lokiHandler := wrap(mc.Auth.Tokens.Loki, m.LokiStatusHandler(lokiStatus))

	mount := func(prefix string, namedServices bool) {
		r.Get(prefix, prometheusHandler)
		if namedServices {
			r.Get(prefix+"/prometheus", prometheusHandler)
			r.Get(prefix+"/grafana", grafanaHandler)
			r.Get(prefix+"/loki", lokiHandler)
		}
		r.Get(prefix+"/{service}", func(w http.ResponseWriter, request *http.Request) {
			switch chi.URLParam(request, "service") {
			case "prometheus":
				prometheusHandler.ServeHTTP(w, request)
			case "grafana":
				grafanaHandler.ServeHTTP(w, request)
			case "loki":
				lokiHandler.ServeHTTP(w, request)
			default:
				http.NotFound(w, request)
			}
		})
	}
	mount("/server/metrics", true)
	mount(APIBasePath(cfg)+"/server/metrics", false)
	mount("/api/metrics", false)
	if mc.Root.Enabled {
		mount("/metrics", false)
	}
}

func robotsHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r = requestWithServerConfig(r, cfg)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprintln(w, "User-agent: *")
		for _, path := range cfg.Web.Robots.Allow {
			_, _ = fmt.Fprintf(w, "Allow: %s\n", path)
		}
		for _, path := range cfg.Web.Robots.Deny {
			_, _ = fmt.Fprintf(w, "Disallow: %s\n", path)
		}
		// Add sitemap reference
		if _, err := fmt.Fprintf(w, "Sitemap: %s\n", BuildURL(r, "/sitemap.xml")); err != nil {
			return
		}
	}
}

func securityHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r = requestWithServerConfig(r, cfg)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		lines := make([]string, 0, 7)
		for _, contact := range securityContacts(cfg, r) {
			lines = append(lines, "Contact: "+contact)
		}
		if cfg.Web.Security.PublishPGPKey {
			if _, _, err := readSecurityPublicKey(); err == nil {
				lines = append(lines, "Encryption: "+BuildURL(r, "/.well-known/pgp-key.asc"))
			}
		}
		lines = append(lines,
			"Expires: "+cfg.Web.Security.Expires.UTC().Format(time.RFC3339),
			"Policy: "+BuildURL(r, "/server/security/policy"),
			"Preferred-Languages: en",
		)
		if _, err := w.Write([]byte(strings.Join(lines, "\n") + "\n")); err != nil {
			return
		}
	}
}

func manifestHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/manifest+json")
		// /manifest.json is never long-cached - a stale cached manifest
		// (icons/theme colors) delays PWA update visibility.
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", buildETag())
		// Manifest colors trace back to theme.ThemePaletteDark (the default
		// theme) in src/common/theme/colors.go, rather than unrelated
		// hardcoded hex values, so installed-PWA chrome matches the site.
		if err := writeTaggedJSON(w, manifestResponse{
			Name: cfg.Server.Branding.Title, ShortName: cfg.Server.Branding.Title,
			Description: cfg.Server.Branding.Description, StartURL: "/", Scope: "/",
			Display: "standalone", Orientation: "any",
			BackgroundColor: theme.ThemePaletteDark.Background, ThemeColor: theme.ThemePaletteDark.Primary,
			Categories: []string{"utilities"},
			// Icon URLs carry the build stamp for the same reason every other
			// static reference does: an installed PWA otherwise keeps serving
			// the icons cached under the previous build.
			Icons: []manifestIcon{
				{Src: assetURL("/static/images/icons/icon-192.png"), Sizes: "192x192", Type: "image/png", Purpose: "any"},
				{Src: assetURL("/static/images/icons/icon-512.png"), Sizes: "512x512", Type: "image/png", Purpose: "any"},
				{Src: assetURL("/static/images/icons/icon-192-maskable.png"), Sizes: "192x192", Type: "image/png", Purpose: "maskable"},
				{Src: assetURL("/static/images/icons/icon-512-maskable.png"), Sizes: "512x512", Type: "image/png", Purpose: "maskable"},
			},
		}); err != nil {
			log.Printf("manifest response write failed: %v", err)
		}
	}
}

type manifestResponse struct {
	Name            string         `json:"name"`
	ShortName       string         `json:"short_name"`
	Description     string         `json:"description"`
	StartURL        string         `json:"start_url"`
	Scope           string         `json:"scope"`
	Display         string         `json:"display"`
	Orientation     string         `json:"orientation"`
	BackgroundColor string         `json:"background_color"`
	ThemeColor      string         `json:"theme_color"`
	Categories      []string       `json:"categories"`
	Icons           []manifestIcon `json:"icons"`
}

type manifestIcon struct {
	Src     string `json:"src"`
	Sizes   string `json:"sizes"`
	Type    string `json:"type"`
	Purpose string `json:"purpose"`
}

// buildETag stamps a weak ETag from the running build so /sw.js and
// /manifest.json responses (see PART 16 "Offline Behavior" caching table)
// change identity on every new build without needing per-file hashing.
func buildETag() string {
	return fmt.Sprintf(`W/"%s"`, assetStamp())
}

// assetURL appends the running build stamp to a static asset path as the
// `?v=` query value AI.md PART 9 "Asset Version-Busting" mandates, so every
// asset URL changes on a new build and the static handler can serve the
// matching request as immutable.
func assetURL(path string) string {
	if isGeneratedStylesheetURL(path) {
		return path
	}
	if strings.Contains(path, "?") {
		return path + "&v=" + assetStamp()
	}
	return path + "?v=" + assetStamp()
}

func isGeneratedStylesheetURL(path string) bool {
	return strings.HasPrefix(path, "/static/css/runtime.css?v=") ||
		strings.HasPrefix(path, "/static/css/swagger-theme.css?v=") ||
		strings.HasPrefix(path, "/static/css/graphql-theme.css?v=")
}

// staticAssetHandler serves the embedded static tree under the PART 9 cache
// policy: a request whose `?v=` equals the running build stamp is cached for
// a year as immutable, while a bare or stale-stamped path gets no-cache plus
// the build-stamp ETag. HTML cached by an older build therefore keeps
// working - its asset requests simply revalidate instead of pinning stale
// bytes. The ETag is set before delegating so http.ServeContent answers a
// matching If-None-Match with 304.
func staticAssetHandler(cfg *config.ServerConfig) http.Handler {
	files := http.FileServer(http.FS(staticFS))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if content, ok := generatedStylesheet(cfg, strings.TrimPrefix(r.URL.Path, "/static/css/")); ok {
			stamp := generatedStylesheetStamp(r.URL.Path, content)
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			w.Header().Set("ETag", `"`+stamp+`"`)
			if r.URL.Query().Get("v") == stamp {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-cache")
			}
			if matchesIfNoneMatch(r.Header.Values("If-None-Match"), `"`+stamp+`"`) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = w.Write([]byte(content))
			return
		}
		if r.URL.Query().Get("v") == assetStamp() {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("ETag", buildETag())
		}
		files.ServeHTTP(w, r)
	})
}

func matchesIfNoneMatch(values []string, etag string) bool {
	target := weakEntityTag(etag)
	for _, value := range values {
		start := 0
		quoted := false
		for index := 0; index <= len(value); index++ {
			if index < len(value) && value[index] == '"' {
				quoted = !quoted
			}
			if index < len(value) && (value[index] != ',' || quoted) {
				continue
			}
			candidate := strings.TrimSpace(value[start:index])
			if candidate == "*" || (weakEntityTag(candidate) != "" && weakEntityTag(candidate) == target) {
				return true
			}
			start = index + 1
		}
	}
	return false
}

func weakEntityTag(value string) string {
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(value, "W/")
	if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
		return ""
	}
	return value
}

func generatedStylesheet(cfg *config.ServerConfig, name string) (string, bool) {
	if cfg == nil {
		return "", false
	}
	switch name {
	case "runtime.css":
		return theme.RuntimeCSS(cfg.Server.Notifications.WebUI.Duration, cfg.Server.Notifications.WebUI.WarningDuration, cfg.Web.UI.Accent), true
	case "swagger-theme.css":
		return swagger.ThemeCSS(), true
	case "graphql-theme.css":
		return graphql.ThemeCSS(), true
	default:
		return "", false
	}
}

func generatedStylesheetStamp(path, content string) string {
	return theme.GeneratedStylesheetStamp(path, content)
}

func runtimeCSSURL(cfg *config.ServerConfig) string {
	content, _ := generatedStylesheet(cfg, "runtime.css")
	return theme.GeneratedStylesheetURL("runtime.css", content)
}

// serviceWorkerVersionToken is the placeholder the embedded sw.js carries in
// place of the build version; serviceWorkerHandler substitutes it at serve
// time so a single embedded asset always advertises the running version.
const serviceWorkerVersionToken = "__SERVER_VERSION__"
const serviceWorkerAppNameToken = "__APP_NAME__"
const serviceWorkerAssetStampToken = "__ASSET_STAMP__"

// serviceWorkerHandler serves the embedded /sw.js at the required root
// scope with no-cache so browsers always see a new service worker promptly
// after a build changes it.
func serviceWorkerHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := staticFS.ReadFile("static/sw.js")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		// AI.md PART 16 requires the service worker cache name to carry the
		// full asset stamp, including the short commit, so rebuilds with the
		// same SemVer cannot reuse an older offline cache.
		data = bytes.ReplaceAll(data, []byte(serviceWorkerAppNameToken), []byte(paths.ProjectName))
		data = bytes.ReplaceAll(data, []byte(serviceWorkerAssetStampToken), []byte(assetStamp()))
		data = bytes.Replace(data, []byte(serviceWorkerVersionToken), []byte(Version), 1)
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", buildETag())
		_, _ = w.Write(data)
	}
}

// Response helpers
func jsonResponse(w http.ResponseWriter, data interface{}) {
	writeEnvelopeOK(w, http.StatusOK, data)
}

func textResponse(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(text))
}

func errorResponse(w http.ResponseWriter, r *http.Request, _ string, status int) {
	code, key := "INTERNAL_ERROR", "errors.server_error"
	if status < http.StatusInternalServerError {
		code, key = "BAD_REQUEST", "errors.bad_request"
		switch status {
		case http.StatusNotFound:
			code, key = "NOT_FOUND", "errors.not_found"
		case http.StatusMethodNotAllowed:
			code, key = "METHOD_NOT_ALLOWED", "errors.method_not_allowed"
		case http.StatusTooManyRequests:
			code, key = "RATE_LIMITED", "errors.rate_limited"
		case http.StatusUnprocessableEntity:
			code, key = "VALIDATION_FAILED", "errors.invalid_format"
		}
	}
	writeEnvelopeError(w, status, code, i18n.Translate(i18n.LangFromRequest(r), key), nil)
}

// Text API handlers
func apiUUIDHandler(w http.ResponseWriter, r *http.Request) {
	version := 4
	if v := paramValue(r, "version"); v != "" {
		version, _ = strconv.Atoi(v)
	}

	uuid, err := text.UUID(version)
	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusInternalServerError)
		return
	}

	writeEnvelopeOK(w, http.StatusOK, responseObject(responseField("uuid", uuid), responseField("version", version)))
}

func apiUUIDTextHandler(w http.ResponseWriter, r *http.Request) {
	version := 4
	if v := paramValue(r, "version"); v != "" {
		version, _ = strconv.Atoi(v)
	}

	uuid, err := text.UUID(version)
	if err != nil {
		writeLocalizedAPIError(w, r, http.StatusBadRequest, "INVALID_VERSION")
		return
	}

	textResponse(w, uuid)
}

func apiUUIDBatchHandler(w http.ResponseWriter, r *http.Request) {
	version := 4
	count := 10
	if v := paramValue(r, "version"); v != "" {
		version, _ = strconv.Atoi(v)
	}
	if c := paramValue(r, "count"); c != "" {
		count, _ = strconv.Atoi(c)
	}

	uuids, err := text.UUIDs(version, count)
	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusInternalServerError)
		return
	}

	writeEnvelopeOK(w, http.StatusOK, responseObject(responseField("uuids", uuids), responseField("version", version), responseField("count", len(uuids))))
}

func apiHashHandler(w http.ResponseWriter, r *http.Request) {
	algorithm := paramValue(r, "algorithm")
	input := paramValue(r, "input")

	hash, err := text.Hash(algorithm, input)
	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusBadRequest)
		return
	}

	jsonResponse(w, responseObject(responseField("algorithm", algorithm), responseField("input", input), responseField("hash", hash)))
}

func apiHashTextHandler(w http.ResponseWriter, r *http.Request) {
	algorithm := paramValue(r, "algorithm")
	input := paramValue(r, "input")

	hash, err := text.Hash(algorithm, input)
	if err != nil {
		writeLocalizedAPIError(w, r, http.StatusBadRequest, "INVALID_INPUT")
		return
	}

	textResponse(w, hash)
}

func apiHashMultiHandler(w http.ResponseWriter, r *http.Request) {
	input := paramValue(r, "input")
	hashes := text.HashAll(input)

	hashFields := responseObject(responseField("sha256", hashes["sha256"]), responseField("sha384", hashes["sha384"]), responseField("sha512", hashes["sha512"]))
	jsonResponse(w, responseObject(responseField("input", input), responseField("hashes", hashFields)))
}

type encodeParams struct {
	Encoding string `validate:"required,oneof=base64 base64url base32 hex base16 url"`
}

func apiEncodeHandler(w http.ResponseWriter, r *http.Request) {
	encoding := strings.ToLower(paramValue(r, "encoding"))
	input := paramValue(r, "input")

	if !validateStruct(w, r, encodeParams{Encoding: encoding}) {
		return
	}

	var output string
	var err error

	switch encoding {
	case "base64":
		output = text.Base64Encode(input)
	case "base64url":
		output = text.Base64URLEncode(input)
	case "base32":
		output = text.Base32Encode(input)
	case "hex", "base16":
		output = text.HexEncode(input)
	case "url":
		output = text.URLEncode(input)
	}

	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusBadRequest)
		return
	}

	jsonResponse(w, responseObject(responseField("encoding", encoding), responseField("input", input), responseField("output", output)))
}

func apiEncodeTextHandler(w http.ResponseWriter, r *http.Request) {
	encoding := strings.ToLower(paramValue(r, "encoding"))
	input := paramValue(r, "input")

	var output string

	switch encoding {
	case "base64":
		output = text.Base64Encode(input)
	case "base64url":
		output = text.Base64URLEncode(input)
	case "base32":
		output = text.Base32Encode(input)
	case "hex", "base16":
		output = text.HexEncode(input)
	case "url":
		output = text.URLEncode(input)
	default:
		writeLocalizedAPIError(w, r, http.StatusBadRequest, "INVALID_ENCODING")
		return
	}

	textResponse(w, output)
}

type decodeParams struct {
	Encoding string `validate:"required,oneof=base64 base64url base32 hex base16 url"`
}

func apiDecodeHandler(w http.ResponseWriter, r *http.Request) {
	encoding := strings.ToLower(paramValue(r, "encoding"))
	input := paramValue(r, "input")

	if !validateStruct(w, r, decodeParams{Encoding: encoding}) {
		return
	}

	var output string
	var err error

	switch encoding {
	case "base64":
		output, err = text.Base64Decode(input)
	case "base64url":
		output, err = text.Base64URLDecode(input)
	case "base32":
		output, err = text.Base32Decode(input)
	case "hex", "base16":
		output, err = text.HexDecode(input)
	case "url":
		output, err = text.URLDecode(input)
	}

	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusBadRequest)
		return
	}

	jsonResponse(w, responseObject(responseField("encoding", encoding), responseField("input", input), responseField("output", output)))
}

func apiDecodeTextHandler(w http.ResponseWriter, r *http.Request) {
	encoding := strings.ToLower(paramValue(r, "encoding"))
	input := paramValue(r, "input")

	var output string
	var err error

	switch encoding {
	case "base64":
		output, err = text.Base64Decode(input)
	case "base64url":
		output, err = text.Base64URLDecode(input)
	case "base32":
		output, err = text.Base32Decode(input)
	case "hex", "base16":
		output, err = text.HexDecode(input)
	case "url":
		output, err = text.URLDecode(input)
	default:
		writeLocalizedAPIError(w, r, http.StatusBadRequest, "INVALID_ENCODING")
		return
	}

	if err != nil {
		writeLocalizedAPIError(w, r, http.StatusBadRequest, "INVALID_INPUT")
		return
	}

	textResponse(w, output)
}

type caseParams struct {
	Style string `validate:"required,oneof=lower upper title camel snake kebab"`
}

func apiCaseHandler(w http.ResponseWriter, r *http.Request) {
	style := strings.ToLower(paramValue(r, "style"))
	input := paramValue(r, "input")

	if !validateStruct(w, r, caseParams{Style: style}) {
		return
	}

	var output string

	switch style {
	case "lower":
		output = text.ToLower(input)
	case "upper":
		output = text.ToUpper(input)
	case "title":
		output = text.ToTitle(input)
	case "camel":
		output = text.ToCamelCase(input)
	case "snake":
		output = text.ToSnakeCase(input)
	case "kebab":
		output = text.ToKebabCase(input)
	}

	jsonResponse(w, responseObject(responseField("style", style), responseField("input", input), responseField("output", output)))
}

func apiCaseTextHandler(w http.ResponseWriter, r *http.Request) {
	style := strings.ToLower(paramValue(r, "style"))
	input := paramValue(r, "input")

	var output string

	switch style {
	case "lower":
		output = text.ToLower(input)
	case "upper":
		output = text.ToUpper(input)
	case "title":
		output = text.ToTitle(input)
	case "camel":
		output = text.ToCamelCase(input)
	case "snake":
		output = text.ToSnakeCase(input)
	case "kebab":
		output = text.ToKebabCase(input)
	default:
		writeLocalizedAPIError(w, r, http.StatusBadRequest, "INVALID_STYLE")
		return
	}

	textResponse(w, output)
}

func apiLoremHandler(w http.ResponseWriter, r *http.Request) {
	loremType := paramValue(r, "type")
	if loremType == "" {
		loremType = "paragraphs"
	}

	count := 5
	if c := paramValue(r, "count"); c != "" {
		count, _ = strconv.Atoi(c)
	}

	var result interface{}

	switch loremType {
	case "words":
		result = text.LoremWords(count)
	case "sentences":
		result = text.LoremSentences(count)
	case "paragraphs":
		result = text.LoremParagraphs(count)
	default:
		result = text.LoremParagraphs(count)
	}

	jsonResponse(w, responseObject(responseField("type", loremType), responseField("count", count), responseField("text", result)))
}

func apiLoremTextHandler(w http.ResponseWriter, r *http.Request) {
	loremType := paramValue(r, "type")
	if loremType == "" {
		loremType = "paragraphs"
	}

	count := 5
	if c := paramValue(r, "count"); c != "" {
		count, _ = strconv.Atoi(c)
	}

	var result []string

	switch loremType {
	case "words":
		result = text.LoremWords(count)
	case "sentences":
		result = text.LoremSentences(count)
	case "paragraphs":
		result = text.LoremParagraphs(count)
	default:
		result = text.LoremParagraphs(count)
	}

	textResponse(w, strings.Join(result, "\n\n"))
}

func apiTextStatsHandler(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Text string `json:"text"`
	}
	if err := decodeJSONBody(r, &input); err != nil {
		errorResponse(w, r, "invalid request body", http.StatusBadRequest)
		return
	}

	stats := text.Stats(input.Text)
	jsonResponse(w, responseObject(responseField("characters", stats["characters"]), responseField("characters_no_space", stats["characters_no_space"]), responseField("words", stats["words"]), responseField("lines", stats["lines"]), responseField("bytes", stats["bytes"])))
}

func apiROT13Handler(w http.ResponseWriter, r *http.Request) {
	input := paramValue(r, "input")
	output := text.ROT13(input)

	jsonResponse(w, responseObject(responseField("input", input), responseField("output", output)))
}

func apiROT13TextHandler(w http.ResponseWriter, r *http.Request) {
	input := paramValue(r, "input")
	textResponse(w, text.ROT13(input))
}

func apiReverseHandler(w http.ResponseWriter, r *http.Request) {
	input := paramValue(r, "input")
	output := text.Reverse(input)

	jsonResponse(w, responseObject(responseField("input", input), responseField("output", output)))
}

func apiReverseTextHandler(w http.ResponseWriter, r *http.Request) {
	input := paramValue(r, "input")
	textResponse(w, text.Reverse(input))
}

// Crypto API handlers
func apiBcryptHandler(w http.ResponseWriter, r *http.Request) {
	password := paramValue(r, "password")
	cost := 12
	// Check URL param first, then query param
	if c := paramValue(r, "cost"); c != "" {
		cost, _ = strconv.Atoi(c)
	} else if c := r.URL.Query().Get("cost"); c != "" {
		cost, _ = strconv.Atoi(c)
	}

	hash, err := crypto.BcryptHash(password, cost)
	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusInternalServerError)
		return
	}

	jsonResponse(w, responseObject(responseField("algorithm", "bcrypt"), responseField("cost", cost), responseField("hash", hash)))
}

func apiBcryptVerifyGetHandler(w http.ResponseWriter, r *http.Request) {
	password := paramValue(r, "password")
	hash := paramValue(r, "hash")

	valid := crypto.BcryptVerify(password, hash)
	jsonResponse(w, responseObject(responseField("valid", valid)))
}

func apiBcryptVerifyHandler(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Password string `json:"password"`
		Hash     string `json:"hash"`
	}
	if err := decodeJSONBody(r, &input); err != nil {
		errorResponse(w, r, "invalid request body", http.StatusBadRequest)
		return
	}

	valid := crypto.BcryptVerify(input.Password, input.Hash)

	jsonResponse(w, responseObject(responseField("valid", valid), responseField("cost", crypto.BcryptCost(input.Hash))))
}

func apiPasswordHandler(w http.ResponseWriter, r *http.Request) {
	length := 16
	if l := paramValue(r, "length"); l != "" {
		length, _ = strconv.Atoi(l)
	}

	opts := crypto.DefaultPasswordOptions()

	if r.URL.Query().Get("uppercase") == "false" {
		opts.Uppercase = false
	}
	if r.URL.Query().Get("lowercase") == "false" {
		opts.Lowercase = false
	}
	if r.URL.Query().Get("numbers") == "false" {
		opts.Numbers = false
	}
	if r.URL.Query().Get("symbols") == "false" {
		opts.Symbols = false
	}
	if r.URL.Query().Get("exclude_similar") == "true" {
		opts.ExcludeSimilar = true
	}

	password, err := crypto.GeneratePassword(length, opts)
	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusInternalServerError)
		return
	}

	jsonResponse(w, responseObject(responseField("password", sanitize.PublicResponseValue{Value: password}), responseField("length", length)))
}

func apiPasswordTextHandler(w http.ResponseWriter, r *http.Request) {
	length := 16
	if l := paramValue(r, "length"); l != "" {
		length, _ = strconv.Atoi(l)
	}

	password, err := crypto.GeneratePassword(length, crypto.DefaultPasswordOptions())
	if err != nil {
		writeLocalizedAPIError(w, r, http.StatusInternalServerError, "GENERATION_FAILED")
		return
	}

	textResponse(w, password)
}

func apiPINHandler(w http.ResponseWriter, r *http.Request) {
	length := 4
	if l := paramValue(r, "length"); l != "" {
		length, _ = strconv.Atoi(l)
	}

	pin, err := crypto.GeneratePIN(length)
	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusInternalServerError)
		return
	}

	jsonResponse(w, responseObject(responseField("pin", pin), responseField("length", length)))
}

func apiPINTextHandler(w http.ResponseWriter, r *http.Request) {
	length := 4
	if l := paramValue(r, "length"); l != "" {
		length, _ = strconv.Atoi(l)
	}

	pin, err := crypto.GeneratePIN(length)
	if err != nil {
		writeLocalizedAPIError(w, r, http.StatusInternalServerError, "GENERATION_FAILED")
		return
	}

	textResponse(w, pin)
}

func apiTOTPGenerateHandler(w http.ResponseWriter, r *http.Request) {
	issuer := r.URL.Query().Get("issuer")
	if issuer == "" {
		issuer = "CasTools"
	}
	account := r.URL.Query().Get("account")
	if account == "" {
		account = "user@example.com"
	}

	secret, err := crypto.GenerateTOTPSecret(32)
	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusInternalServerError)
		return
	}

	code, _ := crypto.GenerateTOTP(secret, 6, 30)
	uri := crypto.GenerateTOTPURI(secret, issuer, account)

	jsonResponse(w, responseObject(responseField("secret", sanitize.PublicResponseValue{Value: secret}), responseField("uri", uri), responseField("current_code", sanitize.PublicResponseValue{Value: code}), responseField("issuer", issuer), responseField("account", account), responseField("algorithm", "SHA256"), responseField("digits", 6), responseField("period", 30)))
}

func apiTOTPCodeHandler(w http.ResponseWriter, r *http.Request) {
	secret := paramValue(r, "secret")

	code, err := crypto.GenerateTOTP(secret, 6, 30)
	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusBadRequest)
		return
	}

	remaining := 30 - (time.Now().Unix() % 30)

	jsonResponse(w, responseObject(responseField("code", sanitize.PublicResponseValue{Value: code}), responseField("remaining_seconds", remaining), responseField("period", 30)))
}

func apiTOTPCodeTextHandler(w http.ResponseWriter, r *http.Request) {
	secret := paramValue(r, "secret")

	code, err := crypto.GenerateTOTP(secret, 6, 30)
	if err != nil {
		writeLocalizedAPIError(w, r, http.StatusBadRequest, "INVALID_INPUT")
		return
	}

	textResponse(w, code)
}

func apiTOTPVerifyHandler(w http.ResponseWriter, r *http.Request) {
	secret := paramValue(r, "secret")
	code := paramValue(r, "code")

	valid := crypto.VerifyTOTP(secret, code, 6, 30, 1)

	jsonResponse(w, responseObject(responseField("valid", valid)))
}

func apiRandomBytesHandler(w http.ResponseWriter, r *http.Request) {
	count := 32
	if c := paramValue(r, "count"); c != "" {
		count, _ = strconv.Atoi(c)
	}

	bytes, err := crypto.RandomBytes(count)
	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusInternalServerError)
		return
	}

	jsonResponse(w, responseObject(responseField("bytes", bytes), responseField("hex", hex.EncodeToString(bytes)), responseField("length", len(bytes))))
}

func apiRandomHexHandler(w http.ResponseWriter, r *http.Request) {
	count := 32
	if c := paramValue(r, "count"); c != "" {
		count, _ = strconv.Atoi(c)
	}

	bytes, err := crypto.RandomBytes(count)
	if err != nil {
		writeLocalizedAPIError(w, r, http.StatusInternalServerError, "GENERATION_FAILED")
		return
	}

	textResponse(w, hex.EncodeToString(bytes))
}

func apiPasswordStrengthHandler(w http.ResponseWriter, r *http.Request) {
	password := paramValue(r, "password")
	jsonResponse(w, responseFieldsFromMap(crypto.PasswordStrength(password), "score", "strength", "length", "entropy_bits", "has_uppercase", "has_lowercase", "has_numbers", "has_symbols", "charset_size"))
}

func apiPasswordStrengthPostHandler(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Password string `json:"password"`
	}
	if err := decodeJSONBody(r, &input); err != nil {
		errorResponse(w, r, "invalid request body", http.StatusBadRequest)
		return
	}

	jsonResponse(w, responseFieldsFromMap(crypto.PasswordStrength(input.Password), "score", "strength", "length", "entropy_bits", "has_uppercase", "has_lowercase", "has_numbers", "has_symbols", "charset_size"))
}

// DateTime API handlers
func apiDateTimeNowHandler(w http.ResponseWriter, r *http.Request) {
	timezone := paramValue(r, "timezone")
	if timezone == "" {
		timezone = r.URL.Query().Get("timezone")
	}

	result, err := datetime.Now(timezone)
	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusBadRequest)
		return
	}

	jsonResponse(w, responseFieldsFromMap(result, "unix", "unix_ms", "unix_ns", "iso8601", "rfc2822", "rfc3339", "rfc3339_nano", "human", "date", "time", "timezone", "offset", "offset_seconds", "day_of_week", "day_of_week_name", "day_of_year", "week_number", "quarter", "is_leap_year", "days_in_month"))
}

func apiDateTimeNowTextHandler(w http.ResponseWriter, r *http.Request) {
	textResponse(w, strconv.FormatInt(time.Now().Unix(), 10))
}

func apiTimestampHandler(w http.ResponseWriter, r *http.Request) {
	jsonResponse(w, responseObject(responseField("unix", time.Now().Unix()), responseField("unix_ms", time.Now().UnixMilli()), responseField("unix_ns", time.Now().UnixNano())))
}

func apiTimestampTextHandler(w http.ResponseWriter, r *http.Request) {
	textResponse(w, strconv.FormatInt(time.Now().Unix(), 10))
}

func apiConvertTimestampHandler(w http.ResponseWriter, r *http.Request) {
	timestamp, err := strconv.ParseInt(paramValue(r, "timestamp"), 10, 64)
	if err != nil {
		errorResponse(w, r, "invalid timestamp", http.StatusBadRequest)
		return
	}

	timezone := paramValue(r, "timezone")

	result, err := datetime.FromUnix(timestamp, timezone)
	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusBadRequest)
		return
	}

	jsonResponse(w, responseFieldsFromMap(result, "unix", "unix_ms", "iso8601", "rfc2822", "human", "date", "time", "timezone", "offset", "day_of_week", "day_of_year", "is_leap_year"))
}

func apiToUnixHandler(w http.ResponseWriter, r *http.Request) {
	dt := paramValue(r, "datetime")

	timestamp, err := datetime.ToUnix(dt)
	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusBadRequest)
		return
	}

	jsonResponse(w, responseObject(responseField("datetime", dt), responseField("unix", timestamp)))
}

func apiAddDurationHandler(w http.ResponseWriter, r *http.Request) {
	timestamp, err := strconv.ParseInt(paramValue(r, "timestamp"), 10, 64)
	if err != nil {
		errorResponse(w, r, "invalid timestamp", http.StatusBadRequest)
		return
	}

	duration := paramValue(r, "duration")

	result, err := datetime.AddDuration(timestamp, duration)
	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusBadRequest)
		return
	}

	jsonResponse(w, responseFieldsFromMap(result, "original", "duration", "result", "result_unix"))
}

func apiDiffHandler(w http.ResponseWriter, r *http.Request) {
	timestamp1, err := strconv.ParseInt(paramValue(r, "timestamp1"), 10, 64)
	if err != nil {
		errorResponse(w, r, "invalid timestamp1", http.StatusBadRequest)
		return
	}

	timestamp2, err := strconv.ParseInt(paramValue(r, "timestamp2"), 10, 64)
	if err != nil {
		errorResponse(w, r, "invalid timestamp2", http.StatusBadRequest)
		return
	}

	jsonResponse(w, responseFieldsFromMap(datetime.Diff(timestamp1, timestamp2), "from", "to", "days", "hours", "minutes", "seconds", "milliseconds", "human"))
}

func apiTimezonesHandler(w http.ResponseWriter, r *http.Request) {
	zones := datetime.Timezones()
	responses := make([]taggedResponseObject, 0, len(zones))
	for _, zone := range zones {
		responses = append(responses, responseFieldsFromMap(zone, "name", "abbreviation", "offset", "offset_hours", "current_time"))
	}
	jsonResponse(w, responseObject(responseField("timezones", responses)))
}

func apiTimezoneInfoHandler(w http.ResponseWriter, r *http.Request) {
	timezone := paramValue(r, "timezone")

	result, err := datetime.TimezoneInfo(timezone)
	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusBadRequest)
		return
	}

	jsonResponse(w, responseFieldsFromMap(result, "name", "abbreviation", "offset", "offset_seconds", "current_time", "date", "time"))
}

func apiConvertTimezoneHandler(w http.ResponseWriter, r *http.Request) {
	timestamp, err := strconv.ParseInt(paramValue(r, "timestamp"), 10, 64)
	if err != nil {
		errorResponse(w, r, "invalid timestamp", http.StatusBadRequest)
		return
	}

	from := paramValue(r, "from")
	to := paramValue(r, "to")

	result, err := datetime.ConvertTimezone(timestamp, from, to)
	if err != nil {
		errorResponse(w, r, err.Error(), http.StatusBadRequest)
		return
	}

	jsonResponse(w, responseFieldsFromMap(result, "unix", "from", "from_zone", "to", "to_zone"))
}

// Middleware functions
