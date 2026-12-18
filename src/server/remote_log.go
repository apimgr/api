package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/api/src/common/sanitize"
	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/metrics"
	"github.com/apimgr/api/src/paths"
)

const remoteLogQueueSize = 10000

type remoteLogEvent struct {
	Time    time.Time
	Source  string
	Level   string
	Message string
	Debug   bool
}

type remoteLogForwarder struct {
	loki            config.MetricsLokiConfig
	syslog          config.SyslogLogConfig
	tlsConfig       *tls.Config
	queue           chan remoteLogEvent
	stop            chan struct{}
	once            sync.Once
	dropped         atomic.Uint64
	lokiDepth       atomic.Int64
	statusMu        sync.RWMutex
	lokiState       string
	lastSuccess     *time.Time
	lastFailureCode *string
	secrets         []string
}

type lokiPushRequest struct {
	Streams []lokiPushStream `json:"streams"`
}
type lokiPushStream struct {
	Stream map[string]string `json:"stream"`
	Values [][2]string       `json:"values"`
}

func newRemoteLogForwarder(loki config.MetricsLokiConfig, syslog config.SyslogLogConfig, secrets ...string) (*remoteLogForwarder, error) {
	if !loki.Enabled && !syslog.Enabled {
		return nil, nil
	}
	if loki.Enabled {
		if err := validateLokiPushURL(loki.URL); err != nil {
			return nil, err
		}
		if loki.Token.Push != "" && (loki.Username != "" || loki.Password != "") {
			return nil, errors.New("configure either Loki bearer or Basic authentication, not both")
		}
		if (loki.Username == "") != (loki.Password == "") {
			return nil, errors.New("loki basic authentication requires both username and password")
		}
	}
	if syslog.Enabled {
		if err := validateSyslogConfig(syslog); err != nil {
			return nil, err
		}
	}
	secrets = append(secrets, loki.Token.Push, loki.Username, loki.Password)
	f := &remoteLogForwarder{loki: loki, syslog: syslog, queue: make(chan remoteLogEvent, remoteLogQueueSize), stop: make(chan struct{}), lokiState: "disabled", secrets: uniqueSecrets(secrets)}
	if syslog.Enabled && strings.EqualFold(strings.TrimSpace(syslog.Transport), "tls") {
		tlsConfig, err := syslogTLSConfig(syslog)
		if err != nil {
			return nil, err
		}
		f.tlsConfig = tlsConfig
	}
	if loki.Enabled {
		f.lokiState = "idle"
	}
	go f.run()
	return f, nil
}

func validateLokiPushURL(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return errors.New("metrics.loki.url must be a full push URL without credentials, query, or fragment")
	}
	if !strings.HasSuffix(parsed.Path, "/loki/api/v1/push") {
		return errors.New("metrics.loki.url must end in /loki/api/v1/push")
	}
	switch parsed.Scheme {
	case "https":
	case "http":
		ip := net.ParseIP(parsed.Hostname())
		if parsed.Hostname() != "localhost" && (ip == nil || !isPrivateIP(ip)) {
			return errors.New("HTTP Loki URLs are allowed only for loopback or private IP hosts")
		}
	default:
		return errors.New("metrics.loki.url must use HTTPS, or HTTP on a trusted private network")
	}
	return nil
}

func isPrivateIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

func validateSyslogConfig(cfg config.SyslogLogConfig) error {
	transport := strings.ToLower(strings.TrimSpace(cfg.Transport))
	if transport == "" {
		transport = "udp"
	}
	if transport != "udp" && transport != "tcp" && transport != "tls" {
		return errors.New("log.syslog.transport must be udp, tcp, or tls")
	}
	if strings.HasPrefix(cfg.Address, "/") && transport == "tls" {
		return errors.New("syslog TLS transport requires a TCP host and port")
	}
	if strings.TrimSpace(cfg.Address) == "" {
		return errors.New("log.syslog.address is required when syslog forwarding is enabled")
	}
	network, address, err := syslogAddress(strings.TrimSpace(cfg.Address), transport)
	if err != nil {
		return err
	}
	if network != "unixgram" && network != "unix" {
		host, port, err := net.SplitHostPort(address)
		if err != nil || strings.TrimSpace(host) == "" || strings.ContainsAny(host, "/?#@ \t\r\n") {
			return errors.New("log.syslog.address must be a host and optional port")
		}
		portNumber, err := strconv.Atoi(port)
		if err != nil || portNumber < 1 || portNumber > 65535 {
			return errors.New("log.syslog.address port must be between 1 and 65535")
		}
	}
	if cfg.Facility != "" {
		if _, ok := syslogFacilities[strings.ToLower(cfg.Facility)]; !ok {
			return errors.New("log.syslog.facility is invalid")
		}
	}
	if transport != "tls" && (cfg.TLSCAFile != "" || cfg.TLSClientCertFile != "" || cfg.TLSClientKeyFile != "") {
		return errors.New("syslog TLS files require log.syslog.transport tls")
	}
	if (cfg.TLSClientCertFile == "") != (cfg.TLSClientKeyFile == "") {
		return errors.New("syslog mutual TLS requires both client certificate and key files")
	}
	if transport == "tls" {
		if _, err := syslogTLSConfig(cfg); err != nil {
			return err
		}
	}
	return nil
}

func syslogTLSConfig(cfg config.SyslogLogConfig) (*tls.Config, error) {
	result := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: syslogHost(cfg.Address)}
	if cfg.TLSVerifyPeer != nil && !*cfg.TLSVerifyPeer {
		result.InsecureSkipVerify = true
	}
	sslDir := filepath.Join(paths.ConfigDir(), "ssl")
	if cfg.TLSCAFile != "" {
		path, err := safeTLSFile(sslDir, cfg.TLSCAFile, false)
		if err != nil {
			return nil, fmt.Errorf("syslog CA file: %w", err)
		}
		pem, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read syslog CA file: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("syslog CA file contains no valid certificates")
		}
		result.RootCAs = pool
	}
	if cfg.TLSClientCertFile != "" {
		certPath, err := safeTLSFile(sslDir, cfg.TLSClientCertFile, false)
		if err != nil {
			return nil, fmt.Errorf("syslog client certificate: %w", err)
		}
		keyPath, err := safeTLSFile(sslDir, cfg.TLSClientKeyFile, true)
		if err != nil {
			return nil, fmt.Errorf("syslog client key: %w", err)
		}
		pair, err := tls.LoadX509KeyPair(certPath, keyPath)
		if err != nil {
			return nil, errors.New("load syslog client certificate and key")
		}
		result.Certificates = []tls.Certificate{pair}
	}
	return result, nil
}

func safeTLSFile(root, name string, private bool) (string, error) {
	if filepath.IsAbs(name) || filepath.Clean(name) != name || name == "." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
		return "", errors.New("path must be relative to config_dir/ssl")
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	path := filepath.Join(rootAbs, name)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(rootAbs, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("file must stay inside config_dir/ssl")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("file must be regular")
	}
	if private && info.Mode().Perm() != 0600 {
		return "", errors.New("client private key must have mode 0600")
	}
	return resolved, nil
}

func syslogHost(address string) string {
	host, _, err := net.SplitHostPort(address)
	if err == nil {
		return strings.Trim(host, "[]")
	}
	return strings.Trim(address, "[]")
}

func (f *remoteLogForwarder) enqueue(event remoteLogEvent, debug bool) {
	if f == nil {
		return
	}
	if debug && !f.loki.Debug && !f.syslog.ForwardDebug {
		return
	}
	event.Time = time.Now().UTC()
	event.Debug = debug
	event.Level = sanitize.SanitizeLogText(event.Level)
	event.Source = sanitize.SanitizeLogText(event.Source)
	event.Message = sanitize.SanitizeLogText(event.Message)
	secrets := uniqueSecrets(append(append([]string(nil), f.secrets...), f.loki.Token.Push, f.loki.Username, f.loki.Password))
	for _, secret := range secrets {
		if secret != "" {
			event.Message = strings.ReplaceAll(event.Message, secret, "[REDACTED]")
		}
	}
	select {
	case f.queue <- event:
		if f.loki.Enabled && (!debug || f.loki.Debug) {
			f.lokiDepth.Add(1)
		}
	default:
		f.dropped.Add(1)
		metrics.RecordRemoteLogDropped()
		f.warnDrop()
	}
}

func uniqueSecrets(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	secrets := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		secrets = append(secrets, value)
	}
	return secrets
}

func configuredSecretValues(value any) []string {
	var secrets []string
	collectConfigSecrets(reflect.ValueOf(value), false, &secrets)
	return uniqueSecrets(secrets)
}

func collectConfigSecrets(value reflect.Value, inheritedSecret bool, secrets *[]string) {
	if !value.IsValid() {
		return
	}
	for value.Kind() == reflect.Interface || value.Kind() == reflect.Pointer {
		if value.IsNil() {
			return
		}
		value = value.Elem()
	}
	switch value.Kind() {
	case reflect.Struct:
		typeOf := value.Type()
		for index := 0; index < value.NumField(); index++ {
			field := typeOf.Field(index)
			if !field.IsExported() {
				continue
			}
			name := strings.ToLower(field.Name + " " + strings.Split(field.Tag.Get("yaml"), ",")[0])
			secret := inheritedSecret || configFieldContainsSecret(name)
			collectConfigSecrets(value.Field(index), secret, secrets)
		}
	case reflect.Map:
		iterator := value.MapRange()
		for iterator.Next() {
			collectConfigSecrets(iterator.Value(), inheritedSecret, secrets)
		}
	case reflect.Slice, reflect.Array:
		for index := 0; index < value.Len(); index++ {
			collectConfigSecrets(value.Index(index), inheritedSecret, secrets)
		}
	case reflect.String:
		if inheritedSecret && value.String() != "" {
			*secrets = append(*secrets, value.String())
		}
	}
}

func configFieldContainsSecret(name string) bool {
	if strings.Contains(name, "generatedsecret") || strings.Contains(name, "keyfile") || strings.Contains(name, "key_file") || strings.Contains(name, "filepath") || strings.Contains(name, "path") || strings.Contains(name, "filename") {
		return false
	}
	for _, marker := range []string{"password", "token", "secret", "credential", "webhook", "url", "api_key", "apikey", "accesskey", "privatekey", "private_key", "encryptionkey", "encryption_key", "key"} {
		if strings.Contains(name, marker) {
			return true
		}
	}
	return false
}

var remoteDropWarning atomic.Int64

func (f *remoteLogForwarder) warnDrop() {
	now := time.Now().Unix()
	previous := remoteDropWarning.Load()
	if now-previous >= 60 && remoteDropWarning.CompareAndSwap(previous, now) {
		log.Printf("Warning: remote log queue full; newest event dropped (total=%d)", f.dropped.Load())
	}
}

func (f *remoteLogForwarder) run() {
	defer func() {
		for {
			select {
			case event := <-f.queue:
				if f.loki.Enabled && (!event.Debug || f.loki.Debug) {
					f.lokiDepth.Add(-1)
				}
				f.deliver(event)
			default:
				return
			}
		}
	}()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	batch := make([]remoteLogEvent, 0, 1000)
	for {
		select {
		case event := <-f.queue:
			if f.loki.Enabled && (!event.Debug || f.loki.Debug) {
				f.lokiDepth.Add(-1)
			}
			batch = append(batch, event)
			if len(batch) == 1000 {
				f.deliverBatch(batch)
				batch = batch[:0]
			}
		case <-ticker.C:
			if len(batch) > 0 {
				f.deliverBatch(batch)
				batch = batch[:0]
			}
		case <-f.stop:
			if len(batch) > 0 {
				f.deliverBatch(batch)
			}
			return
		}
	}
}

func (f *remoteLogForwarder) close() {
	if f != nil {
		f.once.Do(func() { close(f.stop) })
	}
}

func (f *remoteLogForwarder) deliverBatch(batch []remoteLogEvent) {
	if f.loki.Enabled {
		lokiEvents := remoteEventsForSink(batch, f.loki.Debug)
		if len(lokiEvents) > 0 {
			f.pushLoki(lokiEvents)
		}
	}
	if f.syslog.Enabled {
		for _, event := range remoteEventsForSink(batch, f.syslog.ForwardDebug) {
			f.sendSyslog(event)
		}
	}
}

func remoteEventsForSink(events []remoteLogEvent, includeDebug bool) []remoteLogEvent {
	filtered := make([]remoteLogEvent, 0, len(events))
	for _, event := range events {
		if !event.Debug || includeDebug {
			filtered = append(filtered, event)
		}
	}
	return filtered
}

func (f *remoteLogForwarder) deliver(event remoteLogEvent) { f.deliverBatch([]remoteLogEvent{event}) }

func (f *remoteLogForwarder) pushLoki(events []remoteLogEvent) {
	f.setLokiState("sending", nil, nil)
	groups := make(map[string]*lokiPushStream)
	for _, event := range events {
		labels := map[string]string{"service": paths.ProjectName, "level": strings.ToLower(normalizeLogLevel(event.Level))}
		if f.loki.Environment != "" {
			labels["environment"] = sanitize.SanitizeLogText(f.loki.Environment)
		}
		encoded, _ := json.Marshal(labels)
		key := string(encoded)
		stream := groups[key]
		if stream == nil {
			stream = &lokiPushStream{Stream: labels}
			groups[key] = stream
		}
		stream.Values = append(stream.Values, [2]string{strconv.FormatInt(event.Time.UnixNano(), 10), event.Message})
	}
	body := lokiPushRequest{Streams: make([]lokiPushStream, 0, len(groups))}
	for _, stream := range groups {
		body.Streams = append(body.Streams, *stream)
	}
	data, err := json.Marshal(body)
	if err != nil {
		return
	}
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	requestURL := f.loki.URL
	failureCode := "network_error"
	for attempt := 0; attempt < 5; attempt++ {
		request, err := http.NewRequestWithContext(context.Background(), http.MethodPost, requestURL, bytes.NewReader(data))
		if err != nil {
			code := "invalid_request"
			f.setLokiState("error", nil, &code)
			return
		}
		request.Header.Set("Content-Type", "application/json")
		if f.loki.Tenant != "" {
			request.Header.Set("X-Scope-OrgID", f.loki.Tenant)
		}
		if f.loki.Token.Push != "" {
			request.Header.Set("Authorization", "Bearer "+f.loki.Token.Push)
		}
		if f.loki.Username != "" {
			request.SetBasicAuth(f.loki.Username, f.loki.Password)
		}
		response, err := client.Do(request)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
			_ = response.Body.Close()
			if response.StatusCode >= 200 && response.StatusCode < 300 {
				now := time.Now().UTC()
				f.setLokiState("idle", &now, nil)
				return
			}
			if response.StatusCode < 500 && response.StatusCode != http.StatusTooManyRequests {
				failureCode = "http_rejected"
				break
			}
			if response.StatusCode == http.StatusTooManyRequests {
				failureCode = "http_rate_limited"
			} else {
				failureCode = "http_server_error"
			}
		}
		time.Sleep(time.Duration(1<<attempt) * 100 * time.Millisecond)
	}
	code := failureCode
	f.setLokiState("error", nil, &code)
	f.warnDelivery("Loki")
}

func (f *remoteLogForwarder) setLokiState(state string, lastSuccess *time.Time, lastFailure *string) {
	f.statusMu.Lock()
	defer f.statusMu.Unlock()
	f.lokiState = state
	if lastSuccess != nil {
		f.lastSuccess = lastSuccess
		f.lastFailureCode = nil
	}
	if lastFailure != nil {
		f.lastFailureCode = lastFailure
	}
}

func (f *remoteLogForwarder) LokiDeliveryStatus() metrics.LokiDeliveryStatus {
	if f == nil || !f.loki.Enabled {
		return metrics.LokiDeliveryStatus{Enabled: false, State: "disabled"}
	}
	f.statusMu.RLock()
	defer f.statusMu.RUnlock()
	var success *time.Time
	if f.lastSuccess != nil {
		value := *f.lastSuccess
		success = &value
	}
	var failure *string
	if f.lastFailureCode != nil {
		value := *f.lastFailureCode
		failure = &value
	}
	return metrics.LokiDeliveryStatus{Enabled: true, State: f.lokiState, QueueDepth: int(f.lokiDepth.Load()), LastSuccessAt: success, LastFailureCode: failure}
}

func normalizeLogLevel(level string) string {
	switch strings.ToLower(level) {
	case "error", "err", "fatal", "panic":
		return "error"
	case "warn", "warning":
		return "warn"
	case "debug", "trace":
		return "debug"
	default:
		return "info"
	}
}

func (f *remoteLogForwarder) sendSyslog(event remoteLogEvent) {
	cfg := f.syslog
	transport := strings.ToLower(strings.TrimSpace(cfg.Transport))
	if transport == "" {
		transport = "udp"
	}
	network, address, err := syslogAddress(cfg.Address, transport)
	if err != nil {
		return
	}
	if transport == "tls" {
		network = "tcp"
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	message := formatRFC5424(event, cfg)
	if transport == "tcp" || transport == "tls" {
		message = strconv.Itoa(len([]byte(message))) + " " + message
	}
	tries := 1
	if transport == "tcp" || transport == "tls" {
		tries = 4
	}
	for attempt := 0; attempt < tries; attempt++ {
		var conn net.Conn
		if transport == "tls" {
			conn, err = tls.DialWithDialer(dialer, network, address, f.tlsConfig)
		} else {
			conn, err = dialer.Dial(network, address)
		}
		if err == nil {
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			_, err = io.WriteString(conn, message)
			_ = conn.Close()
			if err == nil {
				return
			}
		}
		if attempt+1 < tries {
			time.Sleep(time.Duration(1<<attempt) * 100 * time.Millisecond)
		}
	}
	f.warnDelivery("syslog")
}

func (f *remoteLogForwarder) warnDelivery(sink string) {
	now := time.Now().Unix()
	previous := remoteFailureWarning.Load()
	if now-previous >= 60 && remoteFailureWarning.CompareAndSwap(previous, now) {
		log.Printf("Warning: remote %s delivery failed after retries", sink)
	}
}

var remoteFailureWarning atomic.Int64

func syslogAddress(address, transport string) (string, string, error) {
	if strings.HasPrefix(address, "/") {
		if transport == "udp" {
			return "unixgram", address, nil
		}
		if transport == "tcp" {
			return "unix", address, nil
		}
		return "", "", errors.New("syslog Unix sockets support udp or tcp transport")
	}
	if _, _, err := net.SplitHostPort(address); err == nil {
		return transport, address, nil
	}
	host := strings.Trim(address, "[]")
	port := "514"
	if transport == "tls" {
		port = "6514"
	}
	return transport, net.JoinHostPort(host, port), nil
}

var syslogFacilities = map[string]int{"kern": 0, "user": 1, "mail": 2, "daemon": 3, "auth": 4, "syslog": 5, "lpr": 6, "news": 7, "uucp": 8, "cron": 9, "authpriv": 10, "ftp": 11, "ntp": 12, "audit": 13, "alert": 14, "clock": 15, "local0": 16, "local1": 17, "local2": 18, "local3": 19, "local4": 20, "local5": 21, "local6": 22, "local7": 23}

func formatRFC5424(event remoteLogEvent, cfg config.SyslogLogConfig) string {
	facility, ok := syslogFacilities[strings.ToLower(cfg.Facility)]
	if !ok {
		facility = syslogFacilities["user"]
	}
	severity := map[string]int{"error": 3, "warn": 4, "info": 6, "debug": 7}[normalizeLogLevel(event.Level)]
	if event.Source == "security" && severity > 4 {
		severity = 4
	}
	hostname, _ := os.Hostname()
	hostname = syslogToken(sanitize.SanitizeLogText(hostname), 255)
	appName := syslogToken(cfg.AppName, 48)
	if appName == "" {
		appName = paths.ProjectName
	}
	msgID := syslogToken(event.Source, 32)
	if msgID == "" {
		msgID = "app"
	}
	source := strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "]", "\\]").Replace(event.Source)
	structuredData := fmt.Sprintf("[event source=\"%s\"]", source)
	return fmt.Sprintf("<%d>1 %s %s %s %d %s %s %s", facility*8+severity, event.Time.UTC().Format(time.RFC3339), hostname, appName, os.Getpid(), msgID, structuredData, event.Message)
}

func syslogToken(value string, max int) string {
	value = strings.Map(func(r rune) rune {
		if r < 33 || r > 126 {
			return -1
		}
		return r
	}, value)
	if len(value) > max {
		value = value[:max]
	}
	if value == "" {
		return "-"
	}
	return value
}
