package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	credentialSanitize "github.com/apimgr/api/src/common/sanitize"
	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/critical"
	"github.com/apimgr/api/src/database"
	"github.com/apimgr/api/src/paths"
)

// Logger handles all logging operations
type Logger struct {
	accessLog   *log.Logger
	serverLog   *log.Logger
	errorLog    *log.Logger
	appLog      *log.Logger
	authLog     *log.Logger
	securityLog *log.Logger
	debugLog    *log.Logger
	config      *config.LogsConfig
	lokiConfig  config.MetricsLokiConfig
	secrets     []string
	remote      *remoteLogForwarder
}

type criticalLogWriter struct {
	writer io.Writer
	mu     sync.Mutex
	failed bool
}

func (w *criticalLogWriter) Write(data []byte) (int, error) {
	n, err := w.writer.Write(data)
	w.mu.Lock()
	if err != nil && !w.failed {
		w.failed = true
		go critical.ReportWriteFailure("file_write")
	} else if err == nil {
		w.failed = false
	}
	w.mu.Unlock()
	return n, err
}

// sensitiveQueryParams are the query parameter names redacted from logged
// URLs and query strings, per the Output Sanitization Pipeline (AI.md
// PART 11). Matching is case-insensitive.
var sensitiveQueryParams = map[string]bool{
	"token":         true,
	"session":       true,
	"code":          true,
	"key":           true,
	"password":      true,
	"secret":        true,
	"auth":          true,
	"pwd":           true,
	"api_key":       true,
	"apikey":        true,
	"access_token":  true,
	"refresh_token": true,
}

// healthCheckPaths are the request paths excluded from access.log on a
// successful (2xx) response, per the Health-Check Log Suppression rules -
// mirrors the health-check routes actually registered in server.go
var healthCheckPaths = map[string]bool{
	"/healthz":        true,
	"/server/healthz": true,
	"/api/healthz":    true,
}

// redactQuery drops the value of any sensitive query parameter (matched
// case-insensitively) from a raw query string, preserving the rest
func redactQuery(rawQuery string) string {
	if rawQuery == "" {
		return rawQuery
	}

	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return rawQuery
	}

	redacted := false
	for key := range values {
		if sensitiveQueryParams[strings.ToLower(key)] {
			values.Set(key, "REDACTED")
			redacted = true
		}
	}

	if !redacted {
		return rawQuery
	}

	return values.Encode()
}

// isHealthCheckPath reports whether path is a health-check endpoint
// eligible for access-log suppression on a successful response
func isHealthCheckPath(path string) bool {
	return isHealthCheckPathForBase(path, "/api")
}

func isHealthCheckPathForBase(path, apiBase string) bool {
	return healthCheckPaths[path] || (strings.HasPrefix(path, apiBase+"/") && strings.HasSuffix(path, "/server/healthz"))
}

// NewLogger creates a new logger instance
func NewLogger(cfg *config.LogsConfig, lokiConfig ...config.MetricsLokiConfig) (*Logger, error) {
	var loki config.MetricsLokiConfig
	if len(lokiConfig) > 0 {
		loki = lokiConfig[0]
	}
	return newLogger(cfg, loki, nil)
}

func newLogger(cfg *config.LogsConfig, loki config.MetricsLokiConfig, secrets []string) (*Logger, error) {
	logDir := paths.LogDir()

	// Ensure log directory exists
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create log directory: %w", err)
	}

	logger := &Logger{
		config:     cfg,
		lokiConfig: loki,
		secrets:    uniqueSecrets(secrets),
	}

	// Initialize access log
	if err := logger.initAccessLog(logDir); err != nil {
		return nil, err
	}

	// Initialize server log
	if err := logger.initServerLog(logDir); err != nil {
		return nil, err
	}

	// Initialize error log
	if err := logger.initErrorLog(logDir); err != nil {
		return nil, err
	}

	// Initialize app log
	if err := logger.initAppLog(logDir); err != nil {
		return nil, err
	}

	// Initialize auth log
	if err := logger.initAuthLog(logDir); err != nil {
		return nil, err
	}

	// Initialize security log
	if err := logger.initSecurityLog(logDir); err != nil {
		return nil, err
	}

	// Initialize debug log (if enabled)
	if cfg.Debug.Enabled {
		if err := logger.initDebugLog(logDir); err != nil {
			return nil, err
		}
	}
	remote, err := newRemoteLogForwarder(logger.lokiConfig, cfg.Syslog, logger.secrets...)
	if err != nil {
		_ = closeLogFiles(logger.fileClosers())
		return nil, fmt.Errorf("configure remote log delivery: %w", err)
	}
	logger.remote = remote

	return logger, nil
}

// initAccessLog initializes the access log
func (l *Logger) initAccessLog(logDir string) error {
	logPath := filepath.Join(logDir, l.config.Access.Filename)
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return fmt.Errorf("failed to open access log: %w", err)
	}

	l.accessLog = log.New(&criticalLogWriter{writer: f}, "", 0)
	return nil
}

// initServerLog initializes the server log
func (l *Logger) initServerLog(logDir string) error {
	logPath := filepath.Join(logDir, l.config.Server.Filename)
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return fmt.Errorf("failed to open server log: %w", err)
	}

	l.serverLog = log.New(&criticalLogWriter{writer: f}, "", 0)
	return nil
}

// initErrorLog initializes the error log
func (l *Logger) initErrorLog(logDir string) error {
	logPath := filepath.Join(logDir, l.config.Error.Filename)
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return fmt.Errorf("failed to open error log: %w", err)
	}

	l.errorLog = log.New(&criticalLogWriter{writer: f}, "", 0)
	return nil
}

// initAppLog initializes the application event log (logfmt)
func (l *Logger) initAppLog(logDir string) error {
	logPath := filepath.Join(logDir, l.config.App.Filename)
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return fmt.Errorf("failed to open app log: %w", err)
	}

	l.appLog = log.New(&criticalLogWriter{writer: f}, "", 0)
	return nil
}

// initAuthLog initializes the authentication event log (syslog RFC 3164)
func (l *Logger) initAuthLog(logDir string) error {
	logPath := filepath.Join(logDir, l.config.Auth.Filename)
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return fmt.Errorf("failed to open auth log: %w", err)
	}

	l.authLog = log.New(&criticalLogWriter{writer: f}, "", 0)
	return nil
}

// initSecurityLog initializes the security log
func (l *Logger) initSecurityLog(logDir string) error {
	logPath := filepath.Join(logDir, l.config.Security.Filename)
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return fmt.Errorf("failed to open security log: %w", err)
	}

	l.securityLog = log.New(&criticalLogWriter{writer: f}, "", 0)
	return nil
}

// initDebugLog initializes the debug log
func (l *Logger) initDebugLog(logDir string) error {
	logPath := filepath.Join(logDir, l.config.Debug.Filename)
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return fmt.Errorf("failed to open debug log: %w", err)
	}

	l.debugLog = log.New(&criticalLogWriter{writer: f}, "", 0)
	return nil
}

// LogAccess logs HTTP access in the specified format
func (l *Logger) LogAccess(r *http.Request, status int, size int, duration time.Duration) {
	if l.accessLog == nil {
		return
	}

	// Suppress successful health-check requests in every mode. Failures
	// remain visible in the access log.
	if status >= 200 && status < 300 && isHealthCheckPath(r.URL.Path) {
		return
	}
	requestPath := r.URL.Path
	l.forwardRemote("access", "info", fmt.Sprintf("%s %s %d %d", r.Method, requestPath, status, size), false)

	switch l.config.Access.Format {
	case "apache", "combined":
		// Apache Combined Log Format
		// IP - - [datetime] "METHOD path HTTP/version" status size "referer" "user-agent"
		timestamp := time.Now().Format("02/Jan/2006:15:04:05 -0700")
		referer := r.Header.Get("Referer")
		if referer == "" {
			referer = "-"
		}
		userAgent := r.Header.Get("User-Agent")
		if userAgent == "" {
			userAgent = "-"
		}

		logLine := fmt.Sprintf("%s - - [%s] \"%s %s %s\" %d %d \"%s\" \"%s\"",
			r.RemoteAddr,
			timestamp,
			r.Method,
			r.URL.Path,
			r.Proto,
			status,
			size,
			referer,
			userAgent,
		)
		l.accessLog.Println(credentialSanitize.SanitizeLogText(logLine))

	case "nginx":
		// Nginx Common Log Format
		timestamp := time.Now().Format("02/Jan/2006:15:04:05 -0700")
		logLine := fmt.Sprintf("%s - - [%s] \"%s %s %s\" %d %d",
			r.RemoteAddr,
			timestamp,
			r.Method,
			r.URL.Path,
			r.Proto,
			status,
			size,
		)
		l.accessLog.Println(credentialSanitize.SanitizeLogText(logLine))

	case "json":
		// Structured JSON format
		entry := map[string]interface{}{
			"time":       time.Now().UTC().Format(time.RFC3339),
			"ip":         r.RemoteAddr,
			"method":     r.Method,
			"path":       r.URL.Path,
			"query":      redactQuery(r.URL.RawQuery),
			"status":     status,
			"size":       size,
			"latency_ms": duration.Milliseconds(),
			"ua":         r.Header.Get("User-Agent"),
			"referer":    r.Header.Get("Referer"),
			"request_id": r.Header.Get("X-Request-ID"),
		}
		data, _ := json.Marshal(credentialSanitize.SanitizeLogFields(entry))
		l.accessLog.Println(string(data))

	case "custom":
		// Custom format using variables
		logLine := l.formatCustom(l.config.Access.Custom, r, status, size, duration)
		l.accessLog.Println(credentialSanitize.SanitizeLogText(logLine))
	}
}

// LogServer logs application events
func (l *Logger) LogServer(level, message string) {
	level, message = credentialSanitize.SanitizeLogText(level), credentialSanitize.SanitizeLogText(message)
	l.forwardRemote("server", level, message, false)
	if l.serverLog == nil {
		return
	}

	switch l.config.Server.Format {
	case "text":
		timestamp := time.Now().Format("2006-01-02 15:04:05")
		l.serverLog.Printf("%s [%s] %s", timestamp, level, message)

	case "json":
		entry := map[string]interface{}{
			"time":  time.Now().UTC().Format(time.RFC3339),
			"level": level,
			"msg":   message,
		}
		data, _ := json.Marshal(credentialSanitize.SanitizeLogFields(entry))
		l.serverLog.Println(string(data))
	}
}

// LogError logs error messages
func (l *Logger) LogError(err error, context map[string]interface{}) {
	if err == nil {
		return
	}
	errMessage := credentialSanitize.SanitizeLogText(err.Error())
	context = credentialSanitize.SanitizeLogFields(context)
	fields, _ := json.Marshal(context)
	l.forwardRemote("error", "error", errMessage+" "+string(fields), false)
	if l.errorLog == nil {
		return
	}

	switch l.config.Error.Format {
	case "text":
		timestamp := time.Now().Format("2006-01-02 15:04:05")
		l.errorLog.Printf("%s [ERROR] %s", timestamp, errMessage)

	case "json":
		entry := map[string]interface{}{
			"time":  time.Now().UTC().Format(time.RFC3339),
			"level": "ERROR",
			"error": errMessage,
		}
		// Merge context
		for k, v := range context {
			entry[k] = v
		}
		data, _ := json.Marshal(credentialSanitize.SanitizeLogFields(entry))
		l.errorLog.Println(string(data))
	}
}

// LogApp logs general application events (info/warn) in logfmt
// Example: time=2026-05-13T10:58:00-04:00 level=INFO msg="user created" id=abc123 ip=1.2.3.4
func (l *Logger) LogApp(level, message string, fields map[string]interface{}) {
	level, message = credentialSanitize.SanitizeLogText(level), credentialSanitize.SanitizeLogText(message)
	fields = credentialSanitize.SanitizeLogFields(fields)
	if l.appLog == nil {
		return
	}

	var b strings.Builder
	fmt.Fprintf(&b, "time=%s level=%s msg=%q", time.Now().Format(time.RFC3339), level, message)

	for k, v := range fields {
		fmt.Fprintf(&b, " %s=%v", k, v)
	}

	l.appLog.Println(b.String())
}

// LogAuth logs authentication events (token issue/revoke, failures) in
// syslog RFC 3164 format
// Example: May 13 10:58:00 hostname api[pid]: auth: token_id=xxx ip=1.2.3.4 result=fail reason=invalid_token
func (l *Logger) LogAuth(fields map[string]interface{}) {
	if l.authLog == nil {
		return
	}

	fields = credentialSanitize.SanitizeLogFields(fields)
	hostname, _ := os.Hostname()
	hostname = credentialSanitize.SanitizeLogText(hostname)
	timestamp := time.Now().Format("Jan _2 15:04:05")

	var b strings.Builder
	fmt.Fprintf(&b, "%s %s api[%d]: auth:", timestamp, hostname, os.Getpid())

	for k, v := range fields {
		fmt.Fprintf(&b, " %s=%v", k, v)
	}

	l.authLog.Println(b.String())
}

// LogAudit logs audit events (JSON only)
func (l *Logger) LogAudit(event string, details map[string]interface{}) {
	if l == nil || l.config == nil || !l.config.Audit.Enabled {
		return
	}
	if err := database.WriteAuditEvent(context.Background(), event, "", "", details); err != nil {
		log.Printf("audit: write %s failed: %s", credentialSanitize.SanitizeLogText(event), credentialSanitize.SanitizeLogText(err.Error()))
	}
	encoded, _ := json.Marshal(credentialSanitize.SanitizeLogFields(details))
	l.forwardRemote("audit", "info", event+" "+string(encoded), false)
}

// LogSecurity logs security events
func (l *Logger) LogSecurity(event string, ip string, details map[string]interface{}) {
	if l.securityLog == nil {
		return
	}

	event, ip = credentialSanitize.SanitizeLogText(event), credentialSanitize.SanitizeLogText(ip)
	details = credentialSanitize.SanitizeLogFields(details)
	encoded, _ := json.Marshal(details)
	l.forwardRemote("security", "warn", event+" from "+ip+" "+string(encoded), false)
	timestamp := time.Now().Format("2006-01-02 15:04:05")

	switch l.config.Security.Format {
	case "fail2ban":
		// Fail2ban compatible format
		l.securityLog.Printf("%s [security] %s from %s", timestamp, event, ip)

	case "syslog":
		// RFC 5424 syslog format
		hostname, _ := os.Hostname()
		hostname = credentialSanitize.SanitizeLogText(hostname)
		l.securityLog.Printf("<%d>1 %s %s api - - - %s ip=%s",
			14, // facility=user, severity=info
			time.Now().UTC().Format(time.RFC3339),
			hostname,
			event,
			ip,
		)

	case "cef":
		// Common Event Format (CEF:Version|Vendor|Product|Version|SignatureID|Name|Severity|Extension)
		var ext strings.Builder
		fmt.Fprintf(&ext, "src=%s", ip)
		for k, v := range details {
			fmt.Fprintf(&ext, " %s=%v", k, v)
		}
		l.securityLog.Printf("CEF:0|apimgr|api|1.0|%s|%s|5|%s", event, event, ext.String())

	case "json":
		entry := map[string]interface{}{
			"time":  time.Now().UTC().Format(time.RFC3339),
			"event": event,
			"ip":    ip,
		}
		for k, v := range details {
			entry[k] = v
		}
		data, _ := json.Marshal(credentialSanitize.SanitizeLogFields(entry))
		l.securityLog.Println(string(data))

	case "text":
		l.securityLog.Printf("%s [SECURITY] %s from %s", timestamp, event, ip)
	}
}

// LogDebug logs debug messages (only if debug enabled)
func (l *Logger) LogDebug(message string, context map[string]interface{}) {
	if l.debugLog == nil || !l.config.Debug.Enabled {
		return
	}

	message = credentialSanitize.SanitizeLogText(message)
	context = credentialSanitize.SanitizeLogFields(context)
	encoded, _ := json.Marshal(context)
	l.forwardRemote("debug", "debug", message+" "+string(encoded), true)
	switch l.config.Debug.Format {
	case "text":
		timestamp := time.Now().Format("2006-01-02 15:04:05")
		l.debugLog.Printf("%s [DEBUG] %s", timestamp, message)

	case "json":
		entry := map[string]interface{}{
			"time":  time.Now().UTC().Format(time.RFC3339),
			"level": "DEBUG",
			"msg":   message,
		}
		for k, v := range context {
			entry[k] = v
		}
		data, _ := json.Marshal(credentialSanitize.SanitizeLogFields(entry))
		l.debugLog.Println(string(data))
	}
}

func (l *Logger) forwardRemote(source, level, message string, debug bool) {
	if l == nil || l.remote == nil {
		return
	}
	l.remote.enqueue(remoteLogEvent{Source: source, Level: level, Message: message}, debug)
}

// formatCustom formats a custom log line using variables
func (l *Logger) formatCustom(format string, r *http.Request, status int, size int, duration time.Duration) string {
	// Replace variables with actual values
	result := format
	replacements := map[string]string{
		"{time}":       time.Now().Format("15:04:05"),
		"{date}":       time.Now().Format("2006-01-02"),
		"{datetime}":   time.Now().Format("2006-01-02 15:04:05"),
		"{remote_ip}":  r.RemoteAddr,
		"{method}":     r.Method,
		"{path}":       r.URL.Path,
		"{query}":      redactQuery(r.URL.RawQuery),
		"{status}":     fmt.Sprintf("%d", status),
		"{bytes}":      fmt.Sprintf("%d", size),
		"{latency}":    duration.String(),
		"{latency_ms}": fmt.Sprintf("%d", duration.Milliseconds()),
		"{user_agent}": r.Header.Get("User-Agent"),
		"{referer}":    r.Header.Get("Referer"),
		"{request_id}": r.Header.Get("X-Request-ID"),
		"{fqdn}":       r.Host,
		"{protocol}":   r.Proto,
	}

	for key, value := range replacements {
		result = strings.ReplaceAll(result, key, value)
	}

	return credentialSanitize.SanitizeLogText(result)
}

// Global logger instance
var globalLogger *Logger

// InitLogger initializes the global logger
func InitLogger(cfg *config.LogsConfig, lokiConfig ...config.MetricsLokiConfig) error {
	logger, err := NewLogger(cfg, lokiConfig...)
	if err != nil {
		return err
	}
	return installLogger(logger)
}

// InitLoggerForConfig initializes logging with all configured secret values
// available to the remote-sink redactor.
func InitLoggerForConfig(cfg *config.ServerConfig) error {
	if cfg == nil {
		return fmt.Errorf("server configuration is required")
	}
	logger, err := newLogger(&cfg.Server.Logs, cfg.Server.Metrics.Loki, configuredSecretValues(cfg))
	if err != nil {
		return err
	}
	return installLogger(logger)
}

func installLogger(logger *Logger) error {
	previous := globalLogger
	globalLogger = logger
	if previous != nil && previous.remote != nil {
		previous.remote.close()
	}
	return nil
}

// GetLogger returns the global logger instance
func GetLogger() *Logger {
	return globalLogger
}
