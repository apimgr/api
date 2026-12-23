package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/apimgr/api/src/common/i18n"
	"github.com/apimgr/api/src/config"
)

const sitemapNamespace = "http://www.sitemaps.org/schemas/sitemap/0.9"
const sitemapImageNamespace = "http://www.google.com/schemas/sitemap-image/1.1"

type verificationMetaTag struct {
	Name     string
	Property string
	Content  string
}

func canonicalPageURL(r *http.Request, configured string) string {
	if parsed, err := url.Parse(strings.TrimSpace(configured)); err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil {
		parsed.Path = strings.TrimRight(parsed.Path, "/") + "/" + strings.TrimLeft(r.URL.Path, "/")
		parsed.RawQuery = ""
		parsed.Fragment = ""
		return parsed.String()
	}
	return BuildURL(r, r.URL.Path)
}

func absoluteAssetURL(r *http.Request, value string) string {
	if value == "" || strings.HasPrefix(value, "https://") || strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "data:") {
		return value
	}
	return BuildURL(r, value)
}

func validSEOMetaTags(tags map[string]string) map[string]string {
	valid := make(map[string]string)
	for name, content := range tags {
		if !validSEOAttribute(name) || len(content) > 1024 {
			continue
		}
		switch strings.ToLower(name) {
		case "description", "keywords", "author", "robots", "viewport":
			continue
		}
		valid[name] = content
	}
	return valid
}

func validSEOAttribute(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for _, character := range value {
		if (character < 'a' || character > 'z') &&
			(character < 'A' || character > 'Z') &&
			(character < '0' || character > '9') &&
			!strings.ContainsRune(":_.-", character) {
			return false
		}
	}
	return true
}

func validSEOVerification(config config.VerificationConfig) []verificationMetaTag {
	var tags []verificationMetaTag
	appendTag := func(name, property, content string, valid bool) {
		if valid && strings.TrimSpace(content) != "" {
			tags = append(tags, verificationMetaTag{Name: name, Property: property, Content: content})
		}
	}
	appendTag("google-site-verification", "", config.Google, validPattern(config.Google, 43, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-"))
	appendTag("msvalidate.01", "", config.Bing, validPattern(config.Bing, 32, "0123456789abcdefABCDEF"))
	appendTag("yandex-verification", "", config.Yandex, validPattern(config.Yandex, 32, "0123456789abcdef"))
	appendTag("baidu-site-verification", "", config.Baidu, validPattern(config.Baidu, 64, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-"))
	appendTag("p:domain_verify", "", config.Pinterest, validPattern(config.Pinterest, 64, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-"))
	appendTag("", "fb:domain_verification", config.Facebook, validPattern(config.Facebook, 64, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-"))
	for _, custom := range config.Custom {
		if (custom.Name == "") == (custom.Property == "") || (custom.Name != "" && !validSEOAttribute(custom.Name)) || (custom.Property != "" && !validSEOAttribute(custom.Property)) || len(custom.Content) > 256 || strings.TrimSpace(custom.Content) == "" {
			continue
		}
		appendTag(custom.Name, custom.Property, custom.Content, true)
	}
	return tags
}

func validPattern(value string, maximum int, allowed string) bool {
	if value == "" || len(value) > maximum {
		return false
	}
	for _, character := range value {
		if !strings.ContainsRune(allowed, character) {
			return false
		}
	}
	return true
}

func publicIndexableRoute(path string) bool {
	if path == "/server/help/mcp" {
		return true
	}
	for _, publicPath := range publicSitemapPaths() {
		if path == publicPath {
			return true
		}
	}
	return false
}

func robotsTagMiddleware(cfg *config.ServerConfig) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if publicIndexableRoute(r.URL.Path) && (cfg == nil || !cfg.Server.SEO.NoIndex) {
				w.Header().Set("X-Robots-Tag", "index, follow")
			} else {
				w.Header().Set("X-Robots-Tag", "noindex, nofollow")
			}
			next.ServeHTTP(w, r)
		})
	}
}

func normalizedTitleSeparator(separator string) string {
	if separator == "" || len(separator) > 8 {
		return " - "
	}
	return separator
}

func websiteJSONLD(name, description, canonical string) template.HTML {
	body, err := json.Marshal(map[string]string{
		"@context":    "https://schema.org",
		"@type":       "WebSite",
		"name":        name,
		"description": description,
		"url":         canonical,
	})
	if err != nil {
		return "{}"
	}
	return template.HTML(body)
}

type sitemapDocument struct {
	XMLName    xml.Name     `xml:"urlset"`
	XMLNS      string       `xml:"xmlns,attr"`
	XMLNSImage string       `xml:"xmlns:image,attr,omitempty"`
	URLs       []sitemapURL `xml:"url"`
}

type sitemapURL struct {
	Location   string         `xml:"loc"`
	LastMod    string         `xml:"lastmod,omitempty"`
	ChangeFreq string         `xml:"changefreq"`
	Priority   string         `xml:"priority"`
	Images     []sitemapImage `xml:"image:image,omitempty"`
}

type sitemapImage struct {
	Location string `xml:"image:loc"`
}

type sitemapIndexDocument struct {
	XMLName xml.Name            `xml:"sitemapindex"`
	XMLNS   string              `xml:"xmlns,attr"`
	Files   []sitemapIndexEntry `xml:"sitemap"`
}

type sitemapIndexEntry struct {
	Location string `xml:"loc"`
}

type atomDocument struct {
	XMLName  xml.Name    `xml:"feed"`
	XMLNS    string      `xml:"xmlns,attr"`
	Title    string      `xml:"title"`
	Subtitle string      `xml:"subtitle,omitempty"`
	ID       string      `xml:"id"`
	Updated  string      `xml:"updated"`
	Links    []atomLink  `xml:"link"`
	Entries  []atomEntry `xml:"entry"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr,omitempty"`
	Type string `xml:"type,attr,omitempty"`
}

type atomEntry struct {
	Title   string `xml:"title"`
	ID      string `xml:"id"`
	Updated string `xml:"updated"`
}

type rssDocument struct {
	XMLName xml.Name   `xml:"rss"`
	Version string     `xml:"version,attr"`
	Channel rssChannel `xml:"channel"`
}

type rssChannel struct {
	Title       string    `xml:"title"`
	Link        string    `xml:"link"`
	Description string    `xml:"description"`
	LastBuild   string    `xml:"lastBuildDate"`
	Items       []rssItem `xml:"item"`
}

type rssItem struct {
	Title string `xml:"title"`
	Link  string `xml:"link"`
	GUID  string `xml:"guid"`
}

func sitemapHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r = requestWithServerConfig(r, cfg)
		urls := sitemapURLs(cfg, r)
		maxURLs := sitemapMaxURLs(cfg)
		if len(urls) > maxURLs {
			index := sitemapIndexDocument{XMLNS: sitemapNamespace}
			for shard := 1; shard <= sitemapShardCount(len(urls), maxURLs); shard++ {
				index.Files = append(index.Files, sitemapIndexEntry{Location: BuildURL(r, "/sitemap-"+strconv.Itoa(shard)+".xml")})
			}
			writeXMLDocument(w, r, index, time.Time{}, "application/xml; charset=utf-8")
			return
		}
		writeXMLDocument(w, r, sitemapDocument{XMLNS: sitemapNamespace, XMLNSImage: sitemapImagesNamespace(cfg), URLs: urls}, time.Time{}, "application/xml; charset=utf-8")
	}
}

func sitemapShardHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r = requestWithServerConfig(r, cfg)
		shard, ok := sitemapShardNumber(r.URL.Path)
		if !ok {
			http.NotFound(w, r)
			return
		}
		urls := sitemapURLs(cfg, r)
		maxURLs := sitemapMaxURLs(cfg)
		shardCount := sitemapShardCount(len(urls), maxURLs)
		if len(urls) <= maxURLs || shard > shardCount {
			http.NotFound(w, r)
			return
		}
		start := (shard - 1) * maxURLs
		end := min(start+maxURLs, len(urls))
		writeXMLDocument(w, r, sitemapDocument{XMLNS: sitemapNamespace, XMLNSImage: sitemapImagesNamespace(cfg), URLs: urls[start:end]}, time.Time{}, "application/xml; charset=utf-8")
	}
}

func sitemapURLs(cfg *config.ServerConfig, r *http.Request) []sitemapURL {
	registeredPages := registeredServerPages(i18n.LangFromRequest(r)).Preferences
	privatePages := make(map[string]struct{}, len(registeredPages))
	for _, page := range registeredPages {
		privatePages[page.Path] = struct{}{}
	}
	urls := make([]sitemapURL, 0, len(publicSitemapPaths()))
	for _, path := range publicSitemapPaths() {
		if _, registered := privatePages[path]; registered || !robotsAllowsPath(cfg, path) {
			continue
		}
		entry := sitemapURL{Location: BuildURL(r, path), ChangeFreq: "weekly", Priority: "0.8", Images: sitemapImageLocations(cfg, r)}
		switch path {
		case "/":
			entry.ChangeFreq = "daily"
			entry.Priority = "1.0"
		case "/server/docs/swagger", "/server/docs/graphql":
			entry.Priority = "0.7"
		}
		urls = append(urls, entry)
	}
	return urls
}

func sitemapImagesNamespace(cfg *config.ServerConfig) string {
	if cfg.Server.SEO.Sitemap.IncludeImages {
		return sitemapImageNamespace
	}
	return ""
}

func sitemapImageLocations(cfg *config.ServerConfig, r *http.Request) []sitemapImage {
	if !cfg.Server.SEO.Sitemap.IncludeImages || strings.TrimSpace(cfg.Server.SEO.OGImage) == "" {
		return nil
	}
	image := brandingAssetURL(cfg.Server.SEO.OGImage, brandingOGImageRoute, "")
	if strings.HasPrefix(image, "https://") {
		return []sitemapImage{{Location: image}}
	}
	if strings.HasPrefix(image, "/") {
		return []sitemapImage{{Location: BuildURL(r, image)}}
	}
	return nil
}

func sitemapMaxURLs(cfg *config.ServerConfig) int {
	maxURLs := cfg.Server.SEO.Sitemap.MaxURLs
	if maxURLs <= 0 || maxURLs > 50000 {
		return 50000
	}
	return maxURLs
}

func sitemapShardCount(urlCount, maxURLs int) int {
	if urlCount <= 0 || maxURLs <= 0 {
		return 0
	}
	return (urlCount + maxURLs - 1) / maxURLs
}

func sitemapShardNumber(path string) (int, bool) {
	if !strings.HasPrefix(path, "/sitemap-") || !strings.HasSuffix(path, ".xml") {
		return 0, false
	}
	number, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, "/sitemap-"), ".xml"))
	return number, err == nil && number > 0
}

func publicSitemapPaths() []string {
	paths := []string{
		"/", "/text", "/crypto", "/datetime", "/network", "/categories",
		"/convert", "/dev", "/docker", "/fun", "/generate", "/geo",
		"/image", "/language", "/lorem", "/math", "/osint", "/parse",
		"/research", "/system", "/testing", "/validate", "/weather",
		"/server/about", "/server/privacy", "/server/dpo", "/server/help", "/server/terms", "/server/security", "/server/security/policy",
		"/server/help/mcp",
		"/server/docs/swagger", "/server/docs/graphql",
	}
	for _, page := range toolPages() {
		paths = append(paths, "/"+page.category+"/"+page.tool)
	}
	return paths
}

func robotsAllowsPath(cfg *config.ServerConfig, path string) bool {
	allowed := false
	for _, rule := range cfg.Web.Robots.Allow {
		rule = strings.TrimSpace(rule)
		if rule != "" && strings.HasPrefix(path, rule) {
			allowed = true
			break
		}
	}
	if !allowed {
		return false
	}
	for _, rule := range cfg.Web.Robots.Deny {
		rule = strings.TrimSpace(rule)
		if rule != "" && strings.HasPrefix(path, rule) {
			return false
		}
	}
	return true
}

func feedHandler(cfg *config.ServerConfig, rss bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r = requestWithServerConfig(r, cfg)
		origin := BuildURL(r, "")
		title := cfg.Server.SEO.Feed.Title
		if title == "" {
			title = cfg.Server.Branding.Title
		}
		if title == "" {
			title = "api"
		}
		updated := time.Now().UTC().Truncate(5 * time.Minute)
		var document any
		if rss {
			document = rssDocument{
				Version: "2.0",
				Channel: rssChannel{
					Title: title, Link: origin, Description: cfg.Server.Branding.Description,
					LastBuild: updated.Format(time.RFC1123Z), Items: []rssItem{},
				},
			}
		} else {
			feedURL := BuildURL(r, "/feed.xml")
			document = atomDocument{
				XMLNS: "http://www.w3.org/2005/Atom", Title: title,
				Subtitle: cfg.Server.Branding.Description,
				ID:       origin, Updated: updated.Format(time.RFC3339),
				Links:   []atomLink{{Href: origin}, {Href: feedURL, Rel: "self", Type: "application/atom+xml"}},
				Entries: []atomEntry{},
			}
		}
		contentType := "application/atom+xml; charset=utf-8"
		if rss {
			contentType = "application/rss+xml; charset=utf-8"
		}
		writeXMLDocument(w, r, document, updated, contentType)
	}
}

func writeXMLDocument(w http.ResponseWriter, r *http.Request, document any, modified time.Time, contentType string) {
	document = cleanXMLValues(document)
	body, err := xml.MarshalIndent(document, "", "  ")
	if err != nil {
		http.Error(w, i18n.Translate(i18n.LangFromRequest(r), "errors.server_error"), http.StatusInternalServerError)
		return
	}
	body = append([]byte(xml.Header), body...)
	lastModified := modified.UTC().Truncate(time.Second)
	digest := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(digest[:]) + `"`
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("ETag", etag)
	if !lastModified.IsZero() {
		w.Header().Set("Last-Modified", lastModified.Format(http.TimeFormat))
	}
	w.Header().Add("Vary", "Host, X-Forwarded-Host, X-Forwarded-Proto, X-Forwarded-Port, X-Forwarded-Prefix")
	if status := httpConditionalStatus(r, etag, lastModified); status != 0 {
		w.WriteHeader(status)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func httpConditionalStatus(r *http.Request, etag string, lastModified time.Time) int {
	lastModified = lastModified.UTC().Truncate(time.Second)
	if ifMatch := strings.Join(r.Header.Values("If-Match"), ","); ifMatch != "" {
		if !entityTagListMatches(ifMatch, etag, false) {
			return http.StatusPreconditionFailed
		}
	} else if !lastModified.IsZero() {
		if since, ok := parseHTTPDateFieldValues(r.Header.Values("If-Unmodified-Since")); ok && lastModified.After(since) {
			return http.StatusPreconditionFailed
		}
	}

	if ifNoneMatch := strings.Join(r.Header.Values("If-None-Match"), ","); ifNoneMatch != "" {
		if entityTagListMatches(ifNoneMatch, etag, true) {
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				return http.StatusNotModified
			}
			return http.StatusPreconditionFailed
		}
	} else if !lastModified.IsZero() && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		if since, ok := parseHTTPDateFieldValues(r.Header.Values("If-Modified-Since")); ok && !lastModified.After(since) {
			return http.StatusNotModified
		}
	}
	return 0
}

func parseHTTPDateFieldValues(values []string) (time.Time, bool) {
	if len(values) == 0 {
		return time.Time{}, false
	}
	since, err := http.ParseTime(strings.Join(values, ", "))
	return since, err == nil
}

func entityTagListMatches(header, current string, weakComparison bool) bool {
	index := skipEntityTagWhitespace(header, 0)
	if index < len(header) && header[index] == '*' {
		return skipEntityTagWhitespace(header, index+1) == len(header)
	}

	matched := false
	for index < len(header) {
		index = skipEntityTagWhitespace(header, index)
		for index < len(header) && header[index] == ',' {
			index = skipEntityTagWhitespace(header, index+1)
		}
		if index == len(header) {
			return matched
		}

		weak := strings.HasPrefix(header[index:], "W/")
		if weak {
			index += len("W/")
		}
		if index == len(header) || header[index] != '"' {
			return false
		}
		start := index
		index++
		for index < len(header) && header[index] != '"' {
			if !validEntityTagCharacter(header[index]) {
				return false
			}
			index++
		}
		if index == len(header) {
			return false
		}
		candidate := header[start : index+1]
		if candidate == current && (weakComparison || !weak) {
			matched = true
		}
		index = skipEntityTagWhitespace(header, index+1)
		if index < len(header) && header[index] != ',' {
			return false
		}
	}
	return matched
}

func skipEntityTagWhitespace(value string, index int) int {
	for index < len(value) && (value[index] == ' ' || value[index] == '\t') {
		index++
	}
	return index
}

func validEntityTagCharacter(value byte) bool {
	return value == 0x21 || value >= 0x23 && value <= 0x7e || value >= 0x80
}

func cleanXMLValues(document any) any {
	clean := func(value string) string {
		return strings.Map(func(char rune) rune {
			if char == '\t' || char == '\n' || char == '\r' || char >= 0x20 && char <= 0xd7ff || char >= 0xe000 && char <= 0xfffd || char >= 0x10000 && char <= 0x10ffff && !unicode.IsControl(char) {
				return char
			}
			return -1
		}, value)
	}
	switch value := document.(type) {
	case sitemapDocument:
		for i := range value.URLs {
			value.URLs[i].Location = clean(value.URLs[i].Location)
			for imageIndex := range value.URLs[i].Images {
				value.URLs[i].Images[imageIndex].Location = clean(value.URLs[i].Images[imageIndex].Location)
			}
		}
		return value
	case sitemapIndexDocument:
		for i := range value.Files {
			value.Files[i].Location = clean(value.Files[i].Location)
		}
		return value
	case atomDocument:
		value.Title = clean(value.Title)
		value.Subtitle = clean(value.Subtitle)
		value.ID = clean(value.ID)
		for i := range value.Links {
			value.Links[i].Href = clean(value.Links[i].Href)
		}
		return value
	case rssDocument:
		value.Channel.Title = clean(value.Channel.Title)
		value.Channel.Link = clean(value.Channel.Link)
		value.Channel.Description = clean(value.Channel.Description)
		return value
	}
	return document
}
