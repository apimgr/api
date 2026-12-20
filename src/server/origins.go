package server

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/database"
	"github.com/apimgr/api/src/i2p"
	appmode "github.com/apimgr/api/src/mode"
	"github.com/apimgr/api/src/paths"
	"github.com/apimgr/api/src/tor"
	"golang.org/x/net/publicsuffix"
)

var activeURLConfig atomic.Pointer[config.ServerConfig]
var learnedProxyScheme atomic.Value
var learnedProxySchemeMu sync.Mutex

const learnedProxySchemeKey = "url_detection.proxy_scheme"

// ConfigureURLResolver atomically publishes the current URL-related server
// configuration for request and startup URL resolution.
func ConfigureURLResolver(cfg *config.ServerConfig) {
	activeURLConfig.Store(cfg)
}

func effectiveURLConfig(fallback *config.ServerConfig) *config.ServerConfig {
	if cfg := activeURLConfig.Load(); cfg != nil {
		return cfg
	}
	return fallback
}

// LoadPersistedProxyScheme restores the trusted-proxy scheme used by startup
// URL resolution.
func LoadPersistedProxyScheme(ctx context.Context) error {
	scheme, err := database.GetServerState(ctx, learnedProxySchemeKey)
	if err != nil {
		return err
	}
	setLearnedProxyScheme(scheme)
	return nil
}

func setLearnedProxyScheme(scheme string) {
	if scheme != "http" && scheme != "https" {
		scheme = ""
	}
	learnedProxyScheme.Store(scheme)
}

func getLearnedProxyScheme() string {
	scheme, _ := learnedProxyScheme.Load().(string)
	return scheme
}

func persistLearnedProxyScheme(ctx context.Context, scheme string) {
	if scheme != "http" && scheme != "https" {
		return
	}
	if database.GetServerDB() == nil {
		return
	}
	learnedProxySchemeMu.Lock()
	defer learnedProxySchemeMu.Unlock()
	if getLearnedProxyScheme() == scheme {
		return
	}
	if err := database.SetServerState(ctx, learnedProxySchemeKey, scheme); err != nil {
		log.Printf("URL detection: could not persist trusted-proxy scheme: %v", err)
		return
	}
	setLearnedProxyScheme(scheme)
}

// GetURLVars resolves the public origin for a request. Forwarded values are
// considered only when the original TCP peer is a configured trusted proxy.
func GetURLVars(r *http.Request) (proto, fqdn, port string) {
	var cfg *config.ServerConfig
	if r != nil {
		cfg, _ = r.Context().Value(serverConfigKey).(*config.ServerConfig)
	}
	return getURLVarsResolved(r, effectiveURLConfig(cfg))
}

func getURLVarsResolved(r *http.Request, cfg *config.ServerConfig) (proto, fqdn, port string) {
	if r == nil {
		return "http", GetFQDN(""), ""
	}
	peer := originalPeerAddr(r)
	trusted := cfg != nil && isTrustedPeer(cfg, peer)
	if manager := tor.Get(); manager != nil {
		if onion := manager.OnionAddress(); onion != "" && strings.EqualFold(r.Host, onion) {
			return "http", onion, ""
		}
	}
	if isI2PBackendRequest(r) {
		if manager := i2p.Get(); manager != nil {
			if address := manager.Address(); address != "" {
				return "http", address, ""
			}
		}
	}

	proto = "http"
	if r.TLS != nil {
		proto = "https"
	}
	if trusted {
		forwardedProto := firstForwardedValue(r.Header.Get("X-Forwarded-Proto"))
		if strings.EqualFold(forwardedProto, "https") || strings.EqualFold(forwardedProto, "http") {
			proto = strings.ToLower(forwardedProto)
		} else if forwardedSSL := firstForwardedValue(r.Header.Get("X-Forwarded-Ssl")); strings.EqualFold(forwardedSSL, "on") {
			proto = "https"
		} else if strings.EqualFold(forwardedSSL, "off") {
			proto = "http"
		} else if scheme := firstForwardedValue(r.Header.Get("X-Url-Scheme")); strings.EqualFold(scheme, "https") || strings.EqualFold(scheme, "http") {
			proto = strings.ToLower(scheme)
		} else if strings.EqualFold(firstForwardedValue(r.Header.Get("Front-End-Https")), "on") {
			proto = "https"
		}
	}

	if trusted {
		for _, header := range []string{"X-Forwarded-Host", "X-Real-Host", "X-Original-Host"} {
			if candidate := firstForwardedValue(r.Header.Get(header)); isPublicURLHost(candidate) {
				fqdn, port = splitURLHost(candidate)
				break
			}
		}
	}
	domains := configuredDomains(paths.ProjectName)
	primaryDomain := ""
	for _, domain := range domains {
		domain = strings.TrimSpace(domain)
		if domain != "" {
			primaryDomain = domain
			break
		}
	}
	if fqdn == "" && primaryDomain != "" {
		fqdn, port = splitURLHost(primaryDomain)
	} else if fqdn == "" && isPublicURLHost(r.Host) {
		host, hostPort := splitURLHost(r.Host)
		if primaryDomain == "" || domainAllowsHost(domains, host) {
			fqdn, port = host, hostPort
		}
	}
	if fqdn == "" {
		fqdn = fallbackHostname()
	}
	if port == "" && isPublicURLHost(r.Host) {
		host, hostPort := splitURLHost(r.Host)
		if (primaryDomain == "" || domainAllowsHost(domains, host)) && hostPort != "" {
			port = hostPort
		}
	}
	if trusted {
		if forwardedPort := firstForwardedValue(r.Header.Get("X-Forwarded-Port")); validPort(forwardedPort) {
			port = forwardedPort
		} else if realPort := firstForwardedValue(r.Header.Get("X-Real-Port")); validPort(realPort) {
			port = realPort
		}
	}
	if port == "" && cfg != nil && validPort(cfg.Server.Port) {
		port = cfg.Server.Port
	}
	if port == "80" && proto == "http" || port == "443" && proto == "https" {
		port = ""
	}
	return proto, fqdn, port
}

// BuildURL returns an absolute URL using the request's resolved public origin.
func BuildURL(r *http.Request, path string) string {
	var cfg *config.ServerConfig
	if r != nil {
		cfg, _ = r.Context().Value(serverConfigKey).(*config.ServerConfig)
	}
	cfg = effectiveURLConfig(cfg)
	proto, host, port := getURLVarsResolved(r, cfg)
	if host == "" {
		return ""
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") && net.ParseIP(host) != nil {
		host = "[" + host + "]"
	}
	if path != "" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if r != nil {
		if cfg != nil && isTrustedPeer(cfg, originalPeerAddr(r)) {
			prefix := firstForwardedValue(r.Header.Get("X-Forwarded-Prefix"))
			if prefix == "" {
				prefix = firstForwardedValue(r.Header.Get("X-Forwarded-Path"))
			}
			if prefix == "" {
				prefix = firstForwardedValue(r.Header.Get("X-Script-Name"))
			}
			prefix = validURLPrefix(prefix)
			if prefix != "" {
				return applyURLPrefix(path, prefix, proto, host)
			}
		}
		if cfg != nil {
			if prefix := validURLPrefix(cfg.Server.BaseURL); prefix != "" {
				return applyURLPrefix(path, prefix, proto, host)
			}
		}
	}
	return fmt.Sprintf("%s://%s%s", proto, host, path)
}

// BuildStartupURL resolves an absolute URL from the effective startup
// configuration without using request headers or a request Host value.
func BuildStartupURL(path string) (string, bool) {
	cfg := effectiveURLConfig(config.Get())
	if cfg == nil {
		return "", false
	}
	host := GetFQDN(paths.ProjectName)
	if !isPublicURLHost(host) {
		return "", false
	}

	ports := strings.Split(cfg.Server.Port, ",")
	for i := range ports {
		ports[i] = strings.TrimSpace(ports[i])
	}
	proto, port := "http", ""
	switch {
	case len(ports) == 2:
		proto, port = "https", ports[1]
	case cfg.Server.SSL.Enabled:
		proto, port = "https", ports[0]
	case len(ports) == 1 && ports[0] == "443":
		proto, port = "https", ports[0]
	case len(ports) == 1:
		port = ports[0]
	default:
		return "", false
	}
	learnedHTTPS := proto == "http" && cfg.URLDetection.Learning && cfg.URLDetection.LiveReload && getLearnedProxyScheme() == "https"
	if learnedHTTPS {
		proto, port = "https", ""
	} else if !validPort(port) {
		return "", false
	}
	if port == "80" && proto == "http" || port == "443" && proto == "https" {
		port = ""
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if path != "" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return fmt.Sprintf("%s://%s%s", proto, host, path), true
}

// GetFQDN resolves the static hostname used when no request context is
// available. DOMAIN is the explicit override; server.fqdn is informational
// configuration and is not an origin source.
var invalidDomainWarning sync.Once

func GetFQDN(projectName string) string {
	devMode := appmode.IsVerboseMode()
	domains := configuredDomains(projectName)
	hostname, _ := os.Hostname()
	return resolveFQDN(domains, hostname, os.Getenv("HOSTNAME"), globalIP(true), globalIP(false), devMode, projectName)
}

func configuredDomains(projectName string) []string {
	devMode := appmode.IsVerboseMode()
	domains := strings.Split(os.Getenv("DOMAIN"), ",")
	validDomains := make([]string, 0, len(domains))
	invalidDomain := false
	for _, domain := range domains {
		domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
		if domain == "" {
			continue
		}
		if isDomainNameValid(domain, devMode, projectName) {
			validDomains = append(validDomains, domain)
		} else {
			invalidDomain = true
		}
	}
	if invalidDomain {
		invalidDomainWarning.Do(func() {
			log.Print("Warning: invalid DOMAIN hostname entries were ignored")
		})
	}
	return validDomains
}

// GetBaseDomain returns the registrable domain for the primary configured or
// learned host, or an empty string when no public domain has been detected.
func GetBaseDomain() string {
	domains := configuredDomains(paths.ProjectName)
	if len(domains) > 0 {
		return registrableDomain(domains[0])
	}
	counts := make(map[string]int)
	var order []string
	for _, host := range learnedHostnames() {
		base := registrableDomain(host)
		if base == "" {
			continue
		}
		if counts[base] == 0 {
			order = append(order, base)
		}
		counts[base]++
	}
	best := ""
	for _, base := range order {
		if best == "" || counts[base] > counts[best] {
			best = base
		}
	}
	return best
}

// GetWildcardDomain infers a wildcard when configured or learned hosts share
// one registrable domain. A single configured host can learn its subdomains;
// without an explicit host, at least two distinct hosts are required.
func GetWildcardDomain() string {
	configured := configuredDomains(paths.ProjectName)
	hosts := append([]string(nil), configured...)
	hosts = append(hosts, learnedHostnames()...)
	if len(hosts) == 0 {
		return ""
	}
	base := ""
	distinct := make(map[string]struct{})
	for _, host := range hosts {
		current := registrableDomain(host)
		if current == "" {
			continue
		}
		if base == "" {
			base = current
		} else if current != base {
			return ""
		}
		distinct[host] = struct{}{}
	}
	if base == "" || len(distinct) < 2 {
		return ""
	}
	return "*." + base
}

func learnedHostnames() []string {
	origins := learnedOriginStore.snapshot()
	hosts := make([]string, 0, len(origins))
	for _, origin := range origins {
		separator := strings.Index(origin, "://")
		if separator < 0 {
			continue
		}
		host, _ := splitURLHost(origin[separator+3:])
		if isDomainNameValid(host, appmode.IsVerboseMode(), paths.ProjectName) {
			hosts = append(hosts, strings.ToLower(strings.TrimSuffix(host, ".")))
		}
	}
	return hosts
}

func registrableDomain(host string) string {
	base, err := publicsuffix.EffectiveTLDPlusOne(strings.ToLower(strings.TrimSuffix(host, ".")))
	if err != nil {
		return ""
	}
	return base
}

func resolveFQDN(domains []string, hostname, environmentHostname, publicIPv6, publicIPv4 string, devMode bool, projectName string) string {
	for _, domain := range domains {
		domain = strings.TrimSpace(domain)
		if isDomainNameValid(domain, devMode, projectName) && !isLoopbackHost(domain) {
			return domain
		}
	}
	for _, host := range []string{strings.TrimSpace(hostname), strings.TrimSpace(environmentHostname)} {
		if isDomainNameValid(host, devMode, projectName) && !isLoopbackHost(host) {
			return strings.ToLower(strings.TrimSuffix(host, "."))
		}
	}
	for _, host := range []string{publicIPv6, publicIPv4} {
		if validURLHost(host) && !isLoopbackHost(host) {
			return host
		}
	}
	return ""
}

func isDomainNameValid(host string, devMode bool, projectName string) bool {
	host = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(host, ".")))
	if host == "" || strings.Contains(host, ":") || !validURLHost(host) || net.ParseIP(host) != nil {
		return false
	}
	if host == "localhost" {
		return devMode
	}
	if !strings.Contains(host, ".") {
		return false
	}
	if strings.HasSuffix(host, ".onion") || strings.HasSuffix(host, ".i2p") || strings.HasSuffix(host, ".exit") {
		return false
	}
	if projectName != "" && strings.HasSuffix(host, "."+strings.ToLower(strings.TrimSpace(projectName))) {
		return devMode
	}
	suffix, isICANN := publicsuffix.PublicSuffix(host)
	for _, devSuffix := range []string{"localhost", "test", "example", "invalid", "local", "lan", "internal", "home", "localdomain", "home.arpa", "intranet", "corp", "private"} {
		if suffix == devSuffix || host == devSuffix || strings.HasSuffix(host, "."+devSuffix) {
			return devMode
		}
	}
	if !isICANN && !devMode {
		return false
	}
	_, err := publicsuffix.EffectiveTLDPlusOne(host)
	return err == nil
}

func isPublicURLHost(value string) bool {
	if !validURLHost(value) {
		return false
	}
	host, _ := splitURLHost(value)
	return !isLoopbackHost(host)
}

// GetDisplayURL chooses an externally useful startup URL, replacing local or
// development-only names with a public interface address when one exists.
func GetDisplayURL(projectName string, port int, isHTTPS bool) string {
	host := GetFQDN(projectName)
	if host == "" {
		return ""
	}
	if isDevTLD(host, projectName) || strings.EqualFold(host, "localhost") || net.ParseIP(host) != nil {
		if ip := globalIP(true); ip != "" {
			host = ip
		} else if ip := globalIP(false); ip != "" {
			host = ip
		} else if isLoopbackHost(host) {
			return ""
		}
	}

	proto := "http"
	if isHTTPS {
		proto = "https"
	}
	urlHost := host
	if port > 0 && (port != 80 || proto != "http") && (port != 443 || proto != "https") {
		urlHost = net.JoinHostPort(host, strconv.Itoa(port))
	} else if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
		urlHost = "[" + host + "]"
	}
	return proto + "://" + urlHost
}

func isDevTLD(host, projectName string) bool {
	lowerHost := strings.ToLower(strings.TrimSuffix(host, "."))
	lowerProject := strings.ToLower(strings.TrimSpace(projectName))
	if lowerProject != "" && (lowerHost == lowerProject || strings.HasSuffix(lowerHost, "."+lowerProject)) {
		return true
	}
	if lowerHost == "localhost" {
		return true
	}
	for _, tld := range []string{"local", "test", "example", "invalid", "localhost", "lan", "internal", "home", "localdomain", "home.arpa", "intranet", "corp", "private"} {
		if lowerHost == tld || strings.HasSuffix(lowerHost, "."+tld) {
			return true
		}
	}
	return false
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func applyURLPrefix(path, prefix, proto, host string) string {
	path = prefix + "/" + strings.TrimPrefix(path, "/")
	path = strings.TrimSuffix(path, "/")
	return fmt.Sprintf("%s://%s%s", proto, host, path)
}

func validURLPrefix(prefix string) string {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" || prefix == "/" || strings.ContainsAny(prefix, "?#\\") {
		return ""
	}
	for _, segment := range strings.Split(prefix, "/") {
		if segment == ".." || segment == "." {
			return ""
		}
	}
	return "/" + strings.Trim(prefix, "/")
}

func validURLHost(value string) bool {
	host, port := splitURLHost(value)
	if host == "" || strings.ContainsAny(host, " \t\r\n/\\?#@") || port != "" && !validPort(port) {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	if len(host) > 253 || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, char := range label {
			if char == '-' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' {
				continue
			}
			return false
		}
	}
	return true
}

func splitURLHost(value string) (string, string) {
	if host, port, err := net.SplitHostPort(value); err == nil {
		return strings.Trim(host, "[]"), port
	}
	return strings.Trim(value, "[]"), ""
}

func validPort(value string) bool {
	if value == "" || len(value) > 5 {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	port, err := strconv.Atoi(value)
	return err == nil && port > 0 && port <= 65535
}

func domainAllowsHost(domains []string, host string) bool {
	for _, domain := range domains {
		base, _ := splitURLHost(strings.TrimSpace(domain))
		if base == host || strings.HasSuffix(host, "."+base) {
			return true
		}
	}
	return false
}

func fallbackHostname() string {
	return GetFQDN("")
}

func globalIP(wantIPv6 bool) string {
	if addresses, err := net.InterfaceAddrs(); err == nil {
		for _, address := range addresses {
			var ip net.IP
			switch value := address.(type) {
			case *net.IPNet:
				ip = value.IP
			case *net.IPAddr:
				ip = value.IP
			}
			if ip == nil || (ip.To4() == nil) != wantIPv6 || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			return ip.String()
		}
	}
	return ""
}

// originSet tracks trusted-proxy host samples and accepted origins in memory.
type originSet struct {
	mu       sync.RWMutex
	order    []string
	samples  map[string][]time.Time
	lastSeen map[string]time.Time
	seen     map[string]string
}

const maxOriginCandidates = 1024

// learnedOriginStore accumulates X-Forwarded-Host values seen from trusted
// reverse-proxy peers after the configured sample threshold is reached.
var learnedOriginStore = &originSet{samples: map[string][]time.Time{}, seen: map[string]string{}}

// add records an origin after enough recent samples of its hostname.
func (s *originSet) add(origin string, minSamples int, sampleWindow time.Duration, logChanges bool) bool {
	return s.addAt(origin, minSamples, sampleWindow, logChanges, time.Now())
}

func (s *originSet) addAt(origin string, minSamples int, sampleWindow time.Duration, logChanges bool, now time.Time) bool {
	host, valid := learnedOriginHost(origin)
	if !valid || minSamples < 1 || sampleWindow <= 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.samples == nil {
		s.samples = map[string][]time.Time{}
	}
	if s.lastSeen == nil {
		s.lastSeen = map[string]time.Time{}
	}
	if s.seen == nil {
		s.seen = map[string]string{}
	}
	cutoff := now.Add(-sampleWindow)
	for candidate, samples := range s.samples {
		recentSamples := samples[:0]
		for _, sample := range samples {
			if !sample.Before(cutoff) {
				recentSamples = append(recentSamples, sample)
			}
		}
		if len(recentSamples) == 0 {
			delete(s.samples, candidate)
			delete(s.lastSeen, candidate)
			continue
		}
		s.samples[candidate] = recentSamples
	}
	if _, exists := s.samples[host]; !exists && len(s.samples) >= maxOriginCandidates {
		oldestHost := ""
		var oldest time.Time
		for candidate, lastSeen := range s.lastSeen {
			if oldestHost == "" || lastSeen.Before(oldest) {
				oldestHost, oldest = candidate, lastSeen
			}
		}
		delete(s.samples, oldestHost)
		delete(s.lastSeen, oldestHost)
	}
	recent := s.samples[host][:0]
	for _, sample := range s.samples[host] {
		if !sample.Before(cutoff) {
			recent = append(recent, sample)
		}
	}
	recent = append(recent, now)
	s.samples[host] = recent
	s.lastSeen[host] = now
	if len(recent) < minSamples {
		return false
	}
	previous, exists := s.seen[host]
	if !exists {
		s.order = append(s.order, host)
	} else if previous == origin {
		return false
	}
	s.seen[host] = origin
	if logChanges {
		if exists {
			log.Printf("URL detection: learned origin changed from %s to %s", previous, origin)
		} else {
			log.Printf("URL detection: learned origin %s after %d trusted-proxy samples", origin, minSamples)
		}
	}
	return true
}

func (s *originSet) previewAdd(origin string, minSamples int, sampleWindow time.Duration, now time.Time) []string {
	host, valid := learnedOriginHost(origin)
	if !valid || minSamples < 1 || sampleWindow <= 0 {
		return s.snapshot()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	recentSamples := 0
	cutoff := now.Add(-sampleWindow)
	for _, sample := range s.samples[host] {
		if !sample.Before(cutoff) {
			recentSamples++
		}
	}
	previous, exists := s.seen[host]
	willAccept := recentSamples+1 >= minSamples && (!exists || previous != origin)
	out := make([]string, 0, len(s.order)+1)
	listed := false
	for _, currentHost := range s.order {
		if currentHost == host && willAccept {
			out = append(out, origin)
			listed = true
			continue
		}
		if acceptedOrigin := s.seen[currentHost]; acceptedOrigin != "" {
			out = append(out, acceptedOrigin)
			if currentHost == host {
				listed = true
			}
		}
	}
	if willAccept && !listed {
		out = append(out, origin)
	}
	return out
}

func learnedOriginHost(origin string) (string, bool) {
	separator := strings.Index(origin, "://")
	if separator < 0 || (origin[:separator] != "http" && origin[:separator] != "https") || !isPublicURLHost(origin[separator+3:]) {
		return "", false
	}
	host, _ := splitURLHost(origin[separator+3:])
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host, host != ""
}

// snapshot returns a copy of the currently recorded origins, in the order
// they were first learned.
func (s *originSet) snapshot() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.order))
	for _, host := range s.order {
		if origin := s.seen[host]; origin != "" {
			out = append(out, origin)
		}
	}
	return out
}

// resetLearnedOrigins clears the learned-origin store. Test-only helper so
// each test case starts from a clean slate.
func resetLearnedOrigins() {
	learnedOriginStore.mu.Lock()
	defer learnedOriginStore.mu.Unlock()
	learnedOriginStore.order = nil
	learnedOriginStore.samples = map[string][]time.Time{}
	learnedOriginStore.lastSeen = map[string]time.Time{}
	learnedOriginStore.seen = map[string]string{}
}

// firstForwardedValue returns the first entry of a comma-separated proxy
// header value (X-Forwarded-Host/X-Forwarded-Proto may carry a chain when
// requests pass through multiple hops), trimmed of surrounding whitespace.
func firstForwardedValue(header string) string {
	if header == "" {
		return ""
	}
	parts := strings.Split(header, ",")
	return strings.TrimSpace(parts[0])
}

// domainEnvOrigins parses the comma-separated DOMAIN environment variable
// into "https://" origins, per AI.md PART 16 CORS Allow-list Resolution
// Order step 2 ("every DOMAIN env hostname as an https:// origin").
func domainEnvOrigins() []string {
	raw := os.Getenv("DOMAIN")
	if raw == "" {
		return nil
	}
	var origins []string
	for _, part := range strings.Split(raw, ",") {
		host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(part), "."))
		if host == "" || !isDomainNameValid(host, appmode.IsVerboseMode(), paths.ProjectName) {
			continue
		}
		origins = append(origins, "https://"+host)
	}
	return origins
}

// originalPeerAddr returns the pre-rewrite TCP peer address recorded by
// realIPMiddleware, falling back to r.RemoteAddr when unset (e.g. in tests
// that don't run the full middleware chain).
func originalPeerAddr(r *http.Request) string {
	if v, ok := r.Context().Value(originalPeerContextKey).(string); ok && v != "" {
		return v
	}
	return r.RemoteAddr
}

// learnedOrigins implements steps 2 and 3 of the CORS Allow-list Resolution
// Order (AI.md PART 16): every DOMAIN env hostname, plus any host learned
// from a trusted reverse-proxy's X-Forwarded-Host header. This is also the
// exact `{learned_origins}` set that AI.md PART 11's CSP auto-detection
// injects into connect-src/frame-ancestors/form-action — it deliberately
// excludes the operator's explicit server.cors.allowed_origins list (step 1)
// and the "*" fallback (step 4), since those aren't "learned", they're
// configured or defaulted.
func learnedOrigins(cfg *config.ServerConfig, r *http.Request) []string {
	cfg = effectiveURLConfig(cfg)
	result := domainEnvOrigins()

	if r != nil {
		peer := originalPeerAddr(r)
		settings := config.DefaultURLDetectionConfig()
		if cfg != nil {
			settings = cfg.URLDetection
			if settings == (config.URLDetectionConfig{}) {
				settings = config.DefaultURLDetectionConfig()
			}
			if settings.MinSamples == 0 {
				settings.MinSamples = 3
			}
			if settings.SampleWindow == "" {
				settings.SampleWindow = "5m"
			}
		}
		if settings.Learning && settings.LiveReload && isTrustedPeer(cfg, peer) {
			scheme, _, _ := getURLVarsResolved(r, cfg)
			fwHost := firstForwardedValue(r.Header.Get("X-Forwarded-Host"))
			if r.Method == http.MethodHead {
				if fwHost != "" && (scheme == "http" || scheme == "https") {
					result = append(result, learnedOriginStore.previewAdd(scheme+"://"+fwHost, settings.MinSamples, settings.SampleWindowDuration(), time.Now())...)
				}
			} else {
				persistLearnedProxyScheme(r.Context(), scheme)
			}
			if r.Method != http.MethodHead && fwHost != "" {
				if scheme == "http" || scheme == "https" {
					learnedOriginStore.add(scheme+"://"+fwHost, settings.MinSamples, settings.SampleWindowDuration(), settings.LogChanges)
				}
			}
		}
	}

	result = append(result, learnedOriginStore.snapshot()...)

	seen := map[string]bool{}
	deduped := make([]string, 0, len(result))
	for _, o := range result {
		if o == "" || seen[o] {
			continue
		}
		seen[o] = true
		deduped = append(deduped, o)
	}
	return deduped
}

// resolveCORSOrigins implements the full CORS Allow-list Resolution Order
// from AI.md PART 16:
//  1. explicit server.cors.allowed_origins ("" as the sole entry disables
//     CORS entirely and stops resolution)
//  2. every DOMAIN env hostname as an https:// origin
//  3. reverse-proxy-learned hosts via X-Forwarded-Host, trusted peers only
//  4. default "*" if nothing else resolved
//
// A "*" anywhere in the explicit config list short-circuits to pure
// wildcard mode, since mixing a literal "*" with specific origins in the
// same Access-Control-Allow-Origin response is not meaningful and would
// make "credentials never sent with *" ambiguous to enforce.
func resolveCORSOrigins(cfg *config.ServerConfig, r *http.Request) (origins []string, disabled bool) {
	cfg = effectiveURLConfig(cfg)
	explicit := cfg.Web.CORS.AllowedOrigins

	if len(explicit) == 1 && explicit[0] == "" {
		return nil, true
	}

	for _, o := range explicit {
		if o == "*" {
			return []string{"*"}, false
		}
	}

	seen := map[string]bool{}
	result := make([]string, 0, len(explicit))
	add := func(o string) {
		if o == "" || seen[o] {
			return
		}
		seen[o] = true
		result = append(result, o)
	}

	for _, o := range explicit {
		add(o)
	}
	for _, o := range learnedOrigins(cfg, r) {
		add(o)
	}

	if len(result) == 0 {
		return []string{"*"}, false
	}
	return result, false
}
