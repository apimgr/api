package server

import (
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/apimgr/api/src/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSitemapHandlerUsesRequestOriginAndPublicRoutes(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := config.DefaultConfig()
	cfg.Server.Port = ""
	cfg.Web.Robots.Deny = append(cfg.Web.Robots.Deny, "/crypto")
	req := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	req.Host = "site.example"
	rec := httptest.NewRecorder()

	sitemapHandler(cfg).ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Header().Get("Content-Type"), "application/xml")
	assert.Empty(t, rec.Header().Get("Last-Modified"))
	conditionalRequest := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	conditionalRequest.Host = "site.example"
	conditionalRequest.Header.Set("If-Modified-Since", "Wed, 31 Dec 2099 23:59:59 GMT")
	conditionalResponse := httptest.NewRecorder()
	sitemapHandler(cfg).ServeHTTP(conditionalResponse, conditionalRequest)
	assert.Equal(t, http.StatusOK, conditionalResponse.Code)
	assert.Equal(t, rec.Header().Get("ETag"), conditionalResponse.Header().Get("ETag"))
	etagRequest := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	etagRequest.Host = "site.example"
	etagRequest.Header.Set("If-None-Match", rec.Header().Get("ETag"))
	etagResponse := httptest.NewRecorder()
	sitemapHandler(cfg).ServeHTTP(etagResponse, etagRequest)
	assert.Equal(t, http.StatusNotModified, etagResponse.Code)
	assert.Contains(t, rec.Body.String(), "http://site.example/")
	assert.Contains(t, rec.Body.String(), "http://site.example/server/docs/swagger")
	assert.Contains(t, rec.Body.String(), "http://site.example/server/terms")
	assert.Contains(t, rec.Body.String(), "http://site.example/server/dpo")
	assert.Contains(t, rec.Body.String(), "http://site.example/server/security/policy")
	assert.Contains(t, rec.Body.String(), "http://site.example/server/help/mcp")
	assert.NotContains(t, rec.Body.String(), "http://site.example/crypto")
	assert.NotContains(t, rec.Body.String(), "http://site.example/server/contact")
	assert.NotContains(t, rec.Body.String(), "http://site.example/server/preferences/sync")
	assert.NotContains(t, rec.Body.String(), "http://site.example/server/preferences/tokens")
	assert.NotContains(t, rec.Body.String(), "http://site.example/api/")
	assert.NotContains(t, rec.Body.String(), "<lastmod>")
	assert.NotContains(t, rec.Body.String(), "xmlns:image=")
}

func TestSitemapImagesUseAbsoluteEligiblePrimaryImageURLs(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cases := []struct {
		name     string
		image    string
		want     string
		unwanted string
	}{
		{name: "local image", image: "/branding/og-image", want: "http://site.example/branding/og-image"},
		{name: "external https image", image: "https://images.example/og.png", want: "https://images.example/og.png"},
		{name: "external http image is served as local branding asset", image: "http://images.example/og.png", want: "http://site.example/branding/og-image", unwanted: "http://images.example/og.png"},
		{name: "relative image is served as local branding asset", image: "images/og.png", want: "http://site.example/branding/og-image", unwanted: "images/og.png"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Server.Port = ""
			cfg.Server.SEO.Sitemap.IncludeImages = true
			cfg.Server.SEO.OGImage = test.image
			request := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
			request.Host = "site.example"
			response := httptest.NewRecorder()
			sitemapHandler(cfg).ServeHTTP(response, request)

			require.Equal(t, http.StatusOK, response.Code)
			assert.Contains(t, response.Body.String(), `xmlns:image="`+sitemapImageNamespace+`"`)
			assert.NotContains(t, response.Body.String(), "<lastmod>")
			if test.want != "" {
				assert.Contains(t, response.Body.String(), "<image:loc>"+test.want+"</image:loc>")
			} else {
				assert.NotContains(t, response.Body.String(), "<image:image>")
			}
			if test.unwanted != "" {
				assert.NotContains(t, response.Body.String(), test.unwanted)
			}
		})
	}
}

func TestSitemapSplitsIntoBoundedFiles(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := config.DefaultConfig()
	cfg.Server.Port = ""
	cfg.Server.SEO.Sitemap.MaxURLs = 2
	req := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	req.Host = "site.example"
	rec := httptest.NewRecorder()
	sitemapHandler(cfg).ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var index sitemapIndexDocument
	require.NoError(t, xml.Unmarshal(rec.Body.Bytes(), &index))
	require.Greater(t, len(index.Files), 1)
	require.Contains(t, rec.Body.String(), "<sitemapindex")

	shardHandler := sitemapShardHandler(cfg)
	for i, file := range index.Files {
		require.Contains(t, file.Location, "/sitemap-"+strconv.Itoa(i+1)+".xml")
		shardRequest := httptest.NewRequest(http.MethodGet, "/sitemap-"+strconv.Itoa(i+1)+".xml", nil)
		shardRequest.Host = "site.example"
		shardResponse := httptest.NewRecorder()
		shardHandler.ServeHTTP(shardResponse, shardRequest)
		require.Equal(t, http.StatusOK, shardResponse.Code)
		var shard sitemapDocument
		require.NoError(t, xml.Unmarshal(shardResponse.Body.Bytes(), &shard))
		require.NotEmpty(t, shard.URLs)
		require.LessOrEqual(t, len(shard.URLs), cfg.Server.SEO.Sitemap.MaxURLs)
	}

	missingShard := httptest.NewRecorder()
	missingRequest := httptest.NewRequest(http.MethodGet, "/sitemap-"+strconv.Itoa(len(index.Files)+1)+".xml", nil)
	shardHandler.ServeHTTP(missingShard, missingRequest)
	require.Equal(t, http.StatusNotFound, missingShard.Code)
}

func TestSitemapShardRouteIsMountedAndReturnsNotFoundWhenUnsplit(t *testing.T) {
	cfg := newTestConfig(t)
	router := newTestServer(t, cfg).Handler
	request := httptest.NewRequest(http.MethodGet, "/sitemap-1.xml", nil)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusNotFound, recorder.Code)

	methodRequest := httptest.NewRequest(http.MethodTrace, "/sitemap-1.xml", nil)
	methodResponse := httptest.NewRecorder()
	router.ServeHTTP(methodResponse, methodRequest)
	require.Equal(t, http.StatusMethodNotAllowed, methodResponse.Code)
	require.Equal(t, "GET, HEAD", methodResponse.Header().Get("Allow"))

	unrelatedRequest := httptest.NewRequest(http.MethodGet, "/not-a-sitemap.xml", nil)
	unrelatedResponse := httptest.NewRecorder()
	router.ServeHTTP(unrelatedResponse, unrelatedRequest)
	require.Equal(t, http.StatusNotFound, unrelatedResponse.Code)
}

func TestRFC9110Sections1312And1545FeedValidationAndRFC9111Section5221MaxAge(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := config.DefaultConfig()
	cfg.Server.Port = ""
	cfg.Server.Branding.Title = "API & tools"
	cfg.Server.Branding.Description = "Utilities & tools"
	handler := feedHandler(cfg, false)
	firstRequest := httptest.NewRequest(http.MethodGet, "/feed.xml", nil)
	firstRequest.Host = "site.example"
	firstResponse := httptest.NewRecorder()
	handler.ServeHTTP(firstResponse, firstRequest)

	require.Equal(t, http.StatusOK, firstResponse.Code)
	assert.Contains(t, firstResponse.Header().Get("Content-Type"), "application/atom+xml")
	assert.Equal(t, "public, max-age=300", firstResponse.Header().Get("Cache-Control"))
	assert.NotEmpty(t, firstResponse.Header().Get("ETag"))
	assert.NotEmpty(t, firstResponse.Header().Get("Last-Modified"))
	assert.Contains(t, firstResponse.Body.String(), "<title>API &amp; tools</title>")
	assert.Contains(t, firstResponse.Body.String(), "http://site.example/feed.xml")
	assert.NotContains(t, firstResponse.Body.String(), "<entry>")

	conditional := httptest.NewRequest(http.MethodGet, "/feed.xml", nil)
	conditional.Host = "site.example"
	conditional.Header.Set("If-None-Match", firstResponse.Header().Get("ETag"))
	conditionalResponse := httptest.NewRecorder()
	handler.ServeHTTP(conditionalResponse, conditional)
	assert.Equal(t, http.StatusNotModified, conditionalResponse.Code)
	assert.Empty(t, conditionalResponse.Body.String())
	assert.Equal(t, firstResponse.Header().Get("Vary"), conditionalResponse.Header().Get("Vary"))

	headRequest := httptest.NewRequest(http.MethodHead, "/feed.xml", nil)
	headRequest.Host = "site.example"
	headResponse := httptest.NewRecorder()
	handler.ServeHTTP(headResponse, headRequest)
	assert.Equal(t, http.StatusOK, headResponse.Code)
	assert.Empty(t, headResponse.Body.String())
	assert.True(t, strings.Contains(headResponse.Header().Get("Content-Type"), "application/atom+xml"))
}

func TestRSSHandlerUsesRSSContentType(t *testing.T) {
	t.Setenv("DOMAIN", "")
	req := httptest.NewRequest(http.MethodGet, "/rss.xml", nil)
	req.Host = "site.example"
	rec := httptest.NewRecorder()
	cfg := config.DefaultConfig()
	cfg.Server.Port = ""
	feedHandler(cfg, true).ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Header().Get("Content-Type"), "application/rss+xml")
	assert.Contains(t, rec.Body.String(), "<rss version=\"2.0\">")
}

func TestCanonicalPageURLAndSEOValidation(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/server/about?preview=1", nil)
	req.Host = "site.example"
	assert.Equal(t, "https://canonical.example/base/server/about", canonicalPageURL(req, "https://canonical.example/base"))
	assert.Equal(t, "http://site.example/server/about", canonicalPageURL(req, "http://insecure.example"))

	meta := validSEOMetaTags(map[string]string{
		"theme-color": "#123456",
		"bad name":    "ignored",
		"robots":      "index,follow",
	})
	assert.Equal(t, map[string]string{"theme-color": "#123456"}, meta)

	tags := validSEOVerification(config.VerificationConfig{
		Google: "valid_123-code",
		Bing:   "ABCDEF0123456789",
		Yandex: "ABCDEF",
		Custom: []config.CustomVerificationTag{
			{Name: "service-check", Content: "ok"},
			{Name: "bad name", Content: "ignored"},
			{Name: "name", Property: "property", Content: "ignored"},
		},
	})
	require.Len(t, tags, 3)
	assert.Equal(t, "google-site-verification", tags[0].Name)
	assert.Equal(t, "msvalidate.01", tags[1].Name)
	assert.Equal(t, "service-check", tags[2].Name)
}
