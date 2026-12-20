package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/database"
)

// TestDomainEnvOrigins covers DOMAIN env parsing: comma-separated
// hostnames become https:// origins, whitespace is trimmed, empty entries
// are skipped, and an unset/empty DOMAIN yields no origins.
func TestDomainEnvOrigins(t *testing.T) {
	t.Run("unset returns nil", func(t *testing.T) {
		t.Setenv("DOMAIN", "")
		assert.Nil(t, domainEnvOrigins())
	})

	t.Run("single hostname", func(t *testing.T) {
		t.Setenv("DOMAIN", "example.com")
		assert.Equal(t, []string{"https://example.com"}, domainEnvOrigins())
	})

	t.Run("multiple hostnames trimmed, empties skipped", func(t *testing.T) {
		t.Setenv("DOMAIN", "example.com, api.example.com ,, other.example.com")
		assert.Equal(t, []string{
			"https://example.com",
			"https://api.example.com",
			"https://other.example.com",
		}, domainEnvOrigins())
	})
}

func TestGetFQDNUsesFirstDomainOverride(t *testing.T) {
	t.Setenv("DOMAIN", " api.example.com, www.example.com")
	assert.Equal(t, "api.example.com", GetFQDN("api"))
}

func TestResolveFQDNLeavesUnresolvedHostEmpty(t *testing.T) {
	assert.Empty(t, resolveFQDN(nil, "localhost", "127.0.0.1", "", "", false, "api"))
	assert.Empty(t, resolveFQDN([]string{"localhost", "127.0.0.1"}, "", "", "", "", false, "api"))
	assert.Equal(t, "api.example.com", resolveFQDN([]string{"api.example.com", "www.example.com"}, "", "", "", "", false, "api"))
	assert.Equal(t, "2001:db8::1", resolveFQDN(nil, "", "", "2001:db8::1", "198.51.100.1", false, "api"))
}

func TestIsDomainNameValidUsesModeAndPublicSuffix(t *testing.T) {
	tests := []struct {
		host    string
		devMode bool
		want    bool
	}{
		{"api.example.com", false, true},
		{"my.server.domain.co.uk", false, true},
		{"dev.local", false, false},
		{"dev.local", true, true},
		{"app.api", true, true},
		{"app.api", false, false},
		{"myhost", true, false},
		{"localhost", true, true},
		{"localhost", false, false},
		{"192.0.2.1", true, false},
		{"api.example.com:8443", false, false},
		{"site.onion", true, false},
	}
	for _, test := range tests {
		assert.Equal(t, test.want, isDomainNameValid(test.host, test.devMode, "api"), test.host)
	}
}

func TestGetDisplayURLDoesNotReturnLoopbackFallback(t *testing.T) {
	t.Setenv("DOMAIN", "localhost")
	t.Setenv("HOSTNAME", "localhost")
	assert.NotContains(t, GetDisplayURL("api", 8080, false), "localhost")
}

func TestGetURLVarsDoesNotUseInvalidDomainOverride(t *testing.T) {
	t.Setenv("DOMAIN", "localhost")
	t.Setenv("HOSTNAME", "localhost")
	req := httptest.NewRequest(http.MethodGet, "http://localhost/path", nil)
	_, host, _ := GetURLVars(req)
	assert.NotEqual(t, "localhost", host)
}

func TestGetURLVarsSupportsAllDocumentedProxyURLHeaders(t *testing.T) {
	t.Setenv("DOMAIN", "")
	for _, test := range []struct {
		name      string
		headers   map[string]string
		wantProto string
		wantPort  string
	}{
		{name: "X-Forwarded-Ssl on", headers: map[string]string{"X-Forwarded-Ssl": "on"}, wantProto: "https"},
		{name: "X-Forwarded-Ssl off", headers: map[string]string{"X-Forwarded-Ssl": "off"}, wantProto: "http"},
		{name: "Front-End-Https", headers: map[string]string{"Front-End-Https": "on"}, wantProto: "https"},
		{name: "X-Real-Port", headers: map[string]string{"X-Real-Port": "8443"}, wantProto: "http", wantPort: "8443"},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://api.example.com/path", nil)
			req.RemoteAddr = "10.0.0.1:12345"
			for name, value := range test.headers {
				req.Header.Set(name, value)
			}
			cfg := &config.ServerConfig{}
			req = requestWithServerConfig(req, cfg)
			proto, host, port := GetURLVars(req)
			assert.Equal(t, test.wantProto, proto)
			assert.Equal(t, "api.example.com", host)
			assert.Equal(t, test.wantPort, port)
		})
	}
}

func TestGetDisplayURLUsesResolvedDomainAndStripsDefaultPorts(t *testing.T) {
	t.Setenv("DOMAIN", "api.example.com")
	assert.Equal(t, "http://api.example.com", GetDisplayURL("api", 80, false))
	assert.Equal(t, "https://api.example.com", GetDisplayURL("api", 443, true))
	assert.Equal(t, "https://api.example.com:8443", GetDisplayURL("api", 8443, true))
}

func TestBuildStartupURLUsesOnlyConfiguredOrigin(t *testing.T) {
	t.Setenv("DOMAIN", "api.example.com")
	previous := config.Get()
	t.Cleanup(func() { config.Set(previous) })
	cfg := config.DefaultConfig()
	cfg.Server.Port = "8443"
	cfg.Server.SSL.Enabled = true
	config.Set(cfg)

	got, ok := BuildStartupURL("server/docs")
	assert.True(t, ok)
	assert.Equal(t, "https://api.example.com:8443/server/docs", got)
}

func TestBuildStartupURLUsesHTTPSListenerForDualPort(t *testing.T) {
	t.Setenv("DOMAIN", "api.example.com")
	previous := config.Get()
	t.Cleanup(func() { config.Set(previous) })
	cfg := config.DefaultConfig()
	cfg.Server.Port = "8080,8443"
	cfg.Server.SSL.Enabled = true
	config.Set(cfg)

	got, ok := BuildStartupURL("")
	assert.True(t, ok)
	assert.Equal(t, "https://api.example.com:8443", got)
}

func TestBuildStartupURLUsesPersistedProxyScheme(t *testing.T) {
	t.Setenv("DOMAIN", "api.example.com")
	previousConfig := config.Get()
	previousScheme := getLearnedProxyScheme()
	t.Cleanup(func() {
		config.Set(previousConfig)
		setLearnedProxyScheme(previousScheme)
	})
	cfg := config.DefaultConfig()
	cfg.Server.Port = "8080"
	config.Set(cfg)
	setLearnedProxyScheme("https")

	got, ok := BuildStartupURL("")
	assert.True(t, ok)
	assert.Equal(t, "https://api.example.com", got)
}

func TestBuildStartupURLOmitsUnresolvedOrigin(t *testing.T) {
	t.Setenv("DOMAIN", "localhost")
	t.Setenv("HOSTNAME", "localhost")
	previous := config.Get()
	t.Cleanup(func() { config.Set(previous) })
	cfg := config.DefaultConfig()
	cfg.Server.Port = "8080"
	config.Set(cfg)

	got, ok := BuildStartupURL("/")
	assert.False(t, ok)
	assert.Empty(t, got)
}

func TestURLResolverUsesReloadedConfigForRequests(t *testing.T) {
	t.Setenv("DOMAIN", "api.example.com")
	previous := activeURLConfig.Load()
	t.Cleanup(func() { ConfigureURLResolver(previous) })
	initial := config.DefaultConfig()
	initial.Server.Port = "8080"
	initial.Server.BaseURL = "/old"
	ConfigureURLResolver(initial)

	req := httptest.NewRequest(http.MethodGet, "http://api.example.com/", nil)
	req = requestWithServerConfig(req, initial)
	assert.Equal(t, "http://api.example.com:8080/old", BuildURL(req, "/"))

	reloaded := config.DefaultConfig()
	reloaded.Server.Port = "8443"
	reloaded.Server.BaseURL = "/new"
	ConfigureURLResolver(reloaded)
	assert.Equal(t, "http://api.example.com:8443/new", BuildURL(req, "/"))
}

func TestIsDevTLD(t *testing.T) {
	for _, host := range []string{"localhost", "api", "dev.api", "example.test", "node.home.arpa", "node.localhost"} {
		assert.True(t, isDevTLD(host, "api"), host)
	}
	assert.False(t, isDevTLD("api.example.com", "api"))
}

// TestLearnedOrigins covers steps 2+3 of the CORS Allow-list Resolution
// Order: DOMAIN env entries always included, X-Forwarded-Host only learned
// from a trusted peer, and an untrusted peer's forwarded host must never be
// recorded.
func TestLearnedOrigins(t *testing.T) {
	t.Run("DOMAIN env only, no request", func(t *testing.T) {
		resetLearnedOrigins()
		t.Setenv("DOMAIN", "example.com")
		cfg := &config.ServerConfig{}
		cfg.URLDetection = config.DefaultURLDetectionConfig()
		assert.Equal(t, []string{"https://example.com"}, learnedOrigins(cfg, nil))
	})

	t.Run("trusted proxy X-Forwarded-Host is learned", func(t *testing.T) {
		resetLearnedOrigins()
		t.Setenv("DOMAIN", "")
		cfg := &config.ServerConfig{}

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "127.0.0.1:9999"
		req.Header.Set("X-Forwarded-Host", "proxy.example.com")
		req.Header.Set("X-Forwarded-Proto", "https")

		var origins []string
		for range 3 {
			origins = learnedOrigins(cfg, req)
		}
		assert.Equal(t, []string{"https://proxy.example.com"}, origins)
	})

	t.Run("untrusted proxy X-Forwarded-Host is never learned", func(t *testing.T) {
		resetLearnedOrigins()
		t.Setenv("DOMAIN", "")
		cfg := &config.ServerConfig{}
		cfg.URLDetection = config.DefaultURLDetectionConfig()

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "203.0.113.9:9999"
		req.Header.Set("X-Forwarded-Host", "evil.example.com")

		assert.Empty(t, learnedOrigins(cfg, req))
	})

	t.Run("learned origin persists across subsequent calls", func(t *testing.T) {
		resetLearnedOrigins()
		t.Setenv("DOMAIN", "")
		cfg := &config.ServerConfig{}

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "127.0.0.1:9999"
		req.Header.Set("X-Forwarded-Host", "proxy.example.com")
		req.Header.Set("X-Forwarded-Proto", "https")
		for range 3 {
			learnedOrigins(cfg, req)
		}

		// A second, unrelated request with no forwarded header should still
		// see the previously learned origin.
		plain := httptest.NewRequest(http.MethodGet, "/", nil)
		plain.RemoteAddr = "127.0.0.1:9999"
		assert.Equal(t, []string{"https://proxy.example.com"}, learnedOrigins(cfg, plain))
	})

	t.Run("missing forwarded scheme defaults to request scheme", func(t *testing.T) {
		resetLearnedOrigins()
		t.Setenv("DOMAIN", "")
		cfg := &config.ServerConfig{}
		cfg.URLDetection = config.DefaultURLDetectionConfig()

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "127.0.0.1:9999"
		req.Header.Set("X-Forwarded-Host", "proxy.example.com")

		var origins []string
		for range 3 {
			origins = learnedOrigins(cfg, req)
		}
		assert.Equal(t, []string{"http://proxy.example.com"}, origins)
	})
}

func TestOriginSetRequiresThresholdWithinSampleWindow(t *testing.T) {
	set := &originSet{}
	start := time.Date(2026, time.December, 18, 12, 0, 0, 0, time.UTC)
	assert.False(t, set.addAt("https://api.example.com", 3, 5*time.Minute, false, start))
	assert.False(t, set.addAt("https://api.example.com", 3, 5*time.Minute, false, start.Add(4*time.Minute)))
	assert.False(t, set.addAt("https://api.example.com", 3, 5*time.Minute, false, start.Add(8*time.Minute)))
	assert.Empty(t, set.snapshot())
	assert.True(t, set.addAt("https://api.example.com", 3, 5*time.Minute, false, start.Add(9*time.Minute)))
	assert.Equal(t, []string{"https://api.example.com"}, set.snapshot())
}

func TestOriginSetBoundsUnacceptedCandidates(t *testing.T) {
	set := &originSet{}
	start := time.Date(2026, time.December, 18, 12, 0, 0, 0, time.UTC)
	for i := range maxOriginCandidates + 1 {
		set.addAt(fmt.Sprintf("https://host-%d.example.com", i), 3, 24*time.Hour, false, start.Add(time.Duration(i)*time.Second))
	}
	assert.Len(t, set.samples, maxOriginCandidates)
	assert.Empty(t, set.snapshot())
}

func TestLearnedOriginsFallsBackAfterInvalidForwardedScheme(t *testing.T) {
	resetLearnedOrigins()
	t.Setenv("DOMAIN", "")
	cfg := &config.ServerConfig{URLDetection: config.DefaultURLDetectionConfig()}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:9999"
	req.Header.Set("X-Forwarded-Host", "proxy.example.com")
	req.Header.Set("X-Forwarded-Proto", "javascript")
	for range 3 {
		learnedOrigins(cfg, req)
	}
	assert.Equal(t, []string{"http://proxy.example.com"}, learnedOriginStore.snapshot())
}

func TestLearnedOriginsRespectLiveReloadSetting(t *testing.T) {
	resetLearnedOrigins()
	t.Setenv("DOMAIN", "")
	settings := config.DefaultURLDetectionConfig()
	settings.LiveReload = false
	cfg := &config.ServerConfig{URLDetection: settings}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:9999"
	req.Header.Set("X-Forwarded-Host", "proxy.example.com")
	for range settings.MinSamples {
		learnedOrigins(cfg, req)
	}
	assert.Empty(t, learnedOriginStore.snapshot())
}

func TestLearnedProxySchemePersistsIndependentlyOfHostThreshold(t *testing.T) {
	previousConfig := config.Get()
	previousResolver := activeURLConfig.Load()
	if err := database.InitDatabase(config.DatabaseConfig{Driver: "sqlite"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = database.Close()
		config.Set(previousConfig)
		ConfigureURLResolver(previousResolver)
		resetLearnedOrigins()
		setLearnedProxyScheme("")
	})
	t.Setenv("DOMAIN", "")

	cases := []struct {
		name    string
		url     string
		headers map[string]string
		want    string
	}{
		{name: "forwarded proto", url: "http://internal.example/", headers: map[string]string{"X-Forwarded-Proto": "https"}, want: "https"},
		{name: "forwarded ssl off", url: "http://internal.example/", headers: map[string]string{"X-Forwarded-Ssl": "off"}, want: "http"},
		{name: "URL scheme", url: "http://internal.example/", headers: map[string]string{"X-Url-Scheme": "https"}, want: "https"},
		{name: "front end https", url: "http://internal.example/", headers: map[string]string{"Front-End-Https": "on"}, want: "https"},
		{name: "TLS request", url: "https://internal.example/", want: "https"},
		{name: "default", url: "http://internal.example/", want: "http"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			resetLearnedOrigins()
			setLearnedProxyScheme("")
			cfg := config.DefaultConfig()
			cfg.URLDetection.MinSamples = 10
			config.Set(cfg)
			ConfigureURLResolver(cfg)
			req := httptest.NewRequest(http.MethodGet, test.url, nil)
			req.RemoteAddr = "127.0.0.1:9999"
			req.Header.Set("X-Forwarded-Host", "proxy.example.com")
			for name, value := range test.headers {
				req.Header.Set(name, value)
			}
			learnedOrigins(cfg, req)
			persisted, err := database.GetServerState(context.Background(), learnedProxySchemeKey)
			assert.NoError(t, err)
			assert.Equal(t, test.want, persisted)
			assert.Empty(t, learnedOriginStore.snapshot())
		})
	}
}

func TestLearnedOriginsHEADPreviewsWithoutPersistingOrLearning(t *testing.T) {
	previousConfig := config.Get()
	previousResolver := activeURLConfig.Load()
	previousScheme := getLearnedProxyScheme()
	if err := database.InitDatabase(config.DatabaseConfig{Driver: "sqlite"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = database.Close()
		config.Set(previousConfig)
		ConfigureURLResolver(previousResolver)
		resetLearnedOrigins()
		setLearnedProxyScheme(previousScheme)
	})
	t.Setenv("DOMAIN", "")
	resetLearnedOrigins()
	setLearnedProxyScheme("")
	cfg := config.DefaultConfig()
	cfg.URLDetection.MinSamples = 3
	config.Set(cfg)
	ConfigureURLResolver(cfg)
	persistedBefore, err := database.GetServerState(t.Context(), learnedProxySchemeKey)
	assert.NoError(t, err)
	for index := range 2 {
		learnedOriginStore.addAt("https://proxy.example.com", cfg.URLDetection.MinSamples, cfg.URLDetection.SampleWindowDuration(), false, time.Now().Add(time.Duration(index-2)*time.Second))
	}

	req := httptest.NewRequest(http.MethodHead, "http://internal.example/", nil)
	req.RemoteAddr = "127.0.0.1:9999"
	req.Header.Set("X-Forwarded-Host", "proxy.example.com")
	req.Header.Set("X-Forwarded-Proto", "https")

	assert.Equal(t, []string{"https://proxy.example.com"}, learnedOrigins(cfg, req))
	assert.Empty(t, learnedOriginStore.snapshot())
	learnedOriginStore.mu.RLock()
	sampleCount := len(learnedOriginStore.samples["proxy.example.com"])
	learnedOriginStore.mu.RUnlock()
	assert.Equal(t, 2, sampleCount)
	assert.Empty(t, getLearnedProxyScheme())
	persisted, err := database.GetServerState(t.Context(), learnedProxySchemeKey)
	assert.NoError(t, err)
	assert.Equal(t, persistedBefore, persisted)
}

func TestBaseAndWildcardDomainInference(t *testing.T) {
	t.Run("explicit domains share a registrable domain", func(t *testing.T) {
		resetLearnedOrigins()
		t.Setenv("DOMAIN", "api.example.co.uk,www.example.co.uk")
		assert.Equal(t, "example.co.uk", GetBaseDomain())
		assert.Equal(t, "*.example.co.uk", GetWildcardDomain())
	})

	t.Run("one explicit domain learns a subdomain", func(t *testing.T) {
		resetLearnedOrigins()
		t.Setenv("DOMAIN", "example.com")
		learnedOriginStore.add("https://api.example.com", 1, time.Minute, false)
		assert.Equal(t, "example.com", GetBaseDomain())
		assert.Equal(t, "*.example.com", GetWildcardDomain())
	})

	t.Run("unrelated domains do not infer a wildcard", func(t *testing.T) {
		resetLearnedOrigins()
		t.Setenv("DOMAIN", "example.com,other.net")
		assert.Empty(t, GetWildcardDomain())
	})
}

// TestResolveCORSOrigins covers the full 4-step CORS Allow-list Resolution
// Order: explicit config, "" disabling and stopping resolution, wildcard
// short-circuit, DOMAIN-env fallback, trusted-proxy-learned fallback, and
// the final "*" default.
func TestResolveCORSOrigins(t *testing.T) {
	t.Run("explicit config list is used verbatim", func(t *testing.T) {
		resetLearnedOrigins()
		t.Setenv("DOMAIN", "")
		cfg := &config.ServerConfig{}
		cfg.URLDetection = config.DefaultURLDetectionConfig()
		cfg.Web.CORS.AllowedOrigins = []string{"https://a.com", "https://b.com"}

		origins, disabled := resolveCORSOrigins(cfg, nil)
		assert.False(t, disabled)
		assert.Equal(t, []string{"https://a.com", "https://b.com"}, origins)
	})

	t.Run("single empty-string entry disables CORS and stops resolution", func(t *testing.T) {
		resetLearnedOrigins()
		t.Setenv("DOMAIN", "example.com")
		cfg := &config.ServerConfig{}
		cfg.Web.CORS.AllowedOrigins = []string{""}

		origins, disabled := resolveCORSOrigins(cfg, nil)
		assert.True(t, disabled)
		assert.Nil(t, origins)
	})

	t.Run("explicit wildcard short-circuits to pure wildcard mode", func(t *testing.T) {
		resetLearnedOrigins()
		t.Setenv("DOMAIN", "example.com")
		cfg := &config.ServerConfig{}
		cfg.Web.CORS.AllowedOrigins = []string{"*"}

		origins, disabled := resolveCORSOrigins(cfg, nil)
		assert.False(t, disabled)
		assert.Equal(t, []string{"*"}, origins)
	})

	t.Run("no explicit config falls back to DOMAIN env entries", func(t *testing.T) {
		resetLearnedOrigins()
		t.Setenv("DOMAIN", "example.com")
		cfg := &config.ServerConfig{}

		origins, disabled := resolveCORSOrigins(cfg, nil)
		assert.False(t, disabled)
		assert.Equal(t, []string{"https://example.com"}, origins)
	})

	t.Run("no explicit config, no DOMAIN, falls back to trusted-proxy-learned host", func(t *testing.T) {
		resetLearnedOrigins()
		t.Setenv("DOMAIN", "")
		cfg := &config.ServerConfig{}

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "127.0.0.1:9999"
		req.Header.Set("X-Forwarded-Host", "proxy.example.com")
		req.Header.Set("X-Forwarded-Proto", "https")

		var origins []string
		var disabled bool
		for range 3 {
			origins, disabled = resolveCORSOrigins(cfg, req)
		}
		assert.False(t, disabled)
		assert.Equal(t, []string{"https://proxy.example.com"}, origins)
	})

	t.Run("nothing resolved falls back to * default", func(t *testing.T) {
		resetLearnedOrigins()
		t.Setenv("DOMAIN", "")
		cfg := &config.ServerConfig{}

		origins, disabled := resolveCORSOrigins(cfg, nil)
		assert.False(t, disabled)
		assert.Equal(t, []string{"*"}, origins)
	})

	t.Run("explicit config merged with DOMAIN env, deduplicated", func(t *testing.T) {
		resetLearnedOrigins()
		t.Setenv("DOMAIN", "example.com")
		cfg := &config.ServerConfig{}
		cfg.Web.CORS.AllowedOrigins = []string{"https://example.com", "https://custom.example.com"}

		origins, disabled := resolveCORSOrigins(cfg, nil)
		assert.False(t, disabled)
		assert.Equal(t, []string{"https://example.com", "https://custom.example.com"}, origins)
	})
}

func TestBuildURLTrustAndDomainResolution(t *testing.T) {
	t.Run("trusted proxy headers determine origin and default port is stripped", func(t *testing.T) {
		t.Setenv("DOMAIN", "")
		cfg := &config.ServerConfig{}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "127.0.0.1:8080"
		req.Header.Set("X-Forwarded-Host", "public.example:443")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-Forwarded-Prefix", "/edge")
		ctx := req.Context()
		ctx = context.WithValue(ctx, serverConfigKey, cfg)
		ctx = context.WithValue(ctx, originalPeerContextKey, req.RemoteAddr)
		req = req.WithContext(ctx)

		assert.Equal(t, "https://public.example/edge/path", BuildURL(req, "path"))
	})

	t.Run("untrusted forwarded headers are ignored", func(t *testing.T) {
		t.Setenv("DOMAIN", "")
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = "public.example"
		req.RemoteAddr = "203.0.113.10:8080"
		req.Header.Set("X-Forwarded-Host", "attacker.example")
		req.Header.Set("X-Forwarded-Proto", "https")

		assert.Equal(t, "http://public.example/path", BuildURL(req, "/path"))
	})

	t.Run("host outside DOMAIN uses configured primary domain", func(t *testing.T) {
		t.Setenv("DOMAIN", "primary.example.com,other.example.com")
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = "attacker.example.com"

		assert.Equal(t, "http://primary.example.com/path", BuildURL(req, "/path"))
	})

	t.Run("configured base URL path is applied to absolute links", func(t *testing.T) {
		t.Setenv("DOMAIN", "")
		cfg := &config.ServerConfig{}
		cfg.Server.BaseURL = "/configured"
		req := httptest.NewRequest(http.MethodGet, "http://site.example/", nil)
		req = requestWithServerConfig(req, cfg)

		assert.Equal(t, "http://site.example/configured/path", BuildURL(req, "/path"))
	})
}

func TestCSRFCookieSecureTrustsForwardedProto(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := &config.ServerConfig{}
	makeRequest := func(peer string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "http://site.example/", nil)
		req.RemoteAddr = peer
		req.Header.Set("X-Forwarded-Proto", "https")
		ctx := context.WithValue(req.Context(), serverConfigKey, cfg)
		ctx = context.WithValue(ctx, originalPeerContextKey, peer)
		return req.WithContext(ctx)
	}

	assert.False(t, csrfCookieSecure(makeRequest("203.0.113.10:1234"), "auto"))
	assert.True(t, csrfCookieSecure(makeRequest("127.0.0.1:1234"), "auto"))
}
