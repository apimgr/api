package database

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/paths"
	mysqldriver "github.com/go-sql-driver/mysql"
	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
)

var mysqlTLSConfigMu sync.Mutex
var mysqlTLSConfigs = make(map[string]struct{})
var libSQLTLSMu sync.Mutex

type libSQLTLSTransport struct {
	fallback        http.RoundTripper
	certificateBase *http.Transport
	mu              sync.RWMutex
	transports      map[string]http.RoundTripper
}

func (t *libSQLTLSTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method == http.MethodPost && request.URL.Scheme == "https" && request.URL.Path == "/v2/pipeline" {
		t.mu.RLock()
		transport := t.transports[strings.ToLower(request.URL.Host)]
		t.mu.RUnlock()
		if transport != nil {
			return transport.RoundTrip(request)
		}
	}
	return t.fallback.RoundTrip(request)
}

func installLibSQLTLS(host, caPath, certPath, keyPath string) error {
	var certificates []tls.Certificate
	if certPath != "" {
		certificate, err := tls.LoadX509KeyPair(certPath, keyPath)
		if err != nil {
			return fmt.Errorf("load libSQL client certificate: %w", err)
		}
		certificates = []tls.Certificate{certificate}
	}
	var roots *x509.CertPool
	if caPath != "" {
		var err error
		roots, err = x509.SystemCertPool()
		if err != nil {
			return fmt.Errorf("load system CA certificates for libSQL: %w", err)
		}
		if roots == nil {
			return errors.New("system CA certificates are unavailable for libSQL")
		}
		caPEM, err := os.ReadFile(caPath)
		if err != nil {
			return fmt.Errorf("read libSQL CA certificate: %w", err)
		}
		if !roots.AppendCertsFromPEM(caPEM) {
			return errors.New("database ssl_ca contains no certificates")
		}
	}
	libSQLTLSMu.Lock()
	defer libSQLTLSMu.Unlock()
	transport, ok := http.DefaultClient.Transport.(*libSQLTLSTransport)
	var baseTransport *http.Transport
	if !ok {
		fallback := http.DefaultClient.Transport
		if fallback == nil {
			fallback = http.DefaultTransport
		}
		baseTransport, ok = fallback.(*http.Transport)
		if !ok {
			return errors.New("libSQL client certificate requires an HTTP transport")
		}
		transport = &libSQLTLSTransport{
			fallback:        fallback,
			certificateBase: baseTransport,
			transports:      make(map[string]http.RoundTripper),
		}
		http.DefaultClient.Transport = transport
	} else {
		baseTransport = transport.certificateBase
	}
	base := baseTransport.Clone()
	base.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, Certificates: certificates}
	transport.mu.Lock()
	transport.transports[strings.ToLower(host)] = base
	transport.mu.Unlock()
	return nil
}

func clearLibSQLTLS(host string) {
	if host == "" {
		return
	}
	libSQLTLSMu.Lock()
	defer libSQLTLSMu.Unlock()
	transport, ok := http.DefaultClient.Transport.(*libSQLTLSTransport)
	if !ok {
		return
	}
	transport.mu.Lock()
	delete(transport.transports, strings.ToLower(host))
	empty := len(transport.transports) == 0
	transport.mu.Unlock()
	if empty && http.DefaultClient.Transport == transport {
		http.DefaultClient.Transport = transport.fallback
	}
}

func databaseDriverFromURL(raw string) string {
	if strings.HasPrefix(strings.ToLower(raw), "file:") {
		return "sqlite"
	}
	if separator := strings.Index(raw, "://"); separator > 0 {
		switch strings.ToLower(raw[:separator]) {
		case "sqlite", "sqlite2", "sqlite3", "file":
			return "sqlite"
		case "libsql", "https", "http":
			return "libsql"
		case "postgres", "postgresql":
			return "pgx"
		case "mysql", "mariadb":
			return "mysql"
		case "sqlserver", "mssql":
			return "sqlserver"
		}
	}
	trimmed := strings.TrimSpace(raw)
	if strings.Contains(trimmed, "=") {
		lowered := strings.ToLower(trimmed)
		if strings.HasPrefix(lowered, "server=") || strings.HasPrefix(lowered, "data source=") {
			return "sqlserver"
		}
		if strings.HasPrefix(lowered, "host=") || strings.HasPrefix(lowered, "host ") {
			return "pgx"
		}
	}
	return ""
}

func buildDatabaseDSN(cfg config.DatabaseConfig, driver string) (string, error) {
	driver = normalizeDriver(driver)
	if cfg.URL != "" {
		if detected := databaseDriverFromURL(cfg.URL); detected != "" && detected != driver {
			driver = detected
		}
		if driver == "libsql" {
			dsn := buildLibSQLURL(cfg.URL, cfg.Token)
			if cfg.SSLCA != "" || cfg.SSLCert != "" || cfg.SSLKey != "" || cfg.SSLMode != "" {
				return applyDatabaseTLSFiles(cfg, driver, dsn)
			}
			return dsn, nil
		}
		dsn, err := normalizeDatabaseURL(cfg.URL, driver)
		if err != nil {
			return "", err
		}
		return applyDatabaseTLSFiles(cfg, driver, dsn)
	}

	host := strings.TrimSpace(cfg.Host)
	if host == "" {
		host = "localhost"
	}
	name := cfg.Name
	if name == "" {
		name = paths.ProjectName
	}
	username := cfg.Username
	if username == "" {
		username = paths.ProjectName
	}
	mode, err := normalizeSSLMode(cfg.SSLMode)
	if err != nil {
		return "", err
	}
	if cfg.Port < 0 || cfg.Port > 65535 {
		return "", errors.New("database port must be between 1 and 65535")
	}

	switch driver {
	case "pgx":
		dsn := postgresDSN(host, cfg.Port, name, username, cfg.Password, mode)
		return applyDatabaseTLSFiles(cfg, driver, dsn)
	case "mysql":
		dsn, err := mysqlDSN(host, cfg.Port, name, username, cfg.Password, mode, nil)
		if err != nil {
			return "", err
		}
		return applyDatabaseTLSFiles(cfg, driver, dsn)
	case "sqlserver":
		dsn, err := sqlserverDSN(host, cfg.Port, name, username, cfg.Password, mode)
		if err != nil {
			return "", err
		}
		return applyDatabaseTLSFiles(cfg, driver, dsn)
	case "libsql":
		dsn := buildLibSQLURL("libsql://"+host, cfg.Token)
		if cfg.SSLCA != "" || cfg.SSLCert != "" || cfg.SSLKey != "" || cfg.SSLMode != "" {
			return applyDatabaseTLSFiles(cfg, driver, dsn)
		}
		return dsn, nil
	default:
		return "", fmt.Errorf("unsupported database driver %q", driver)
	}
}

func resolveDatabaseTLSFile(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	root, err := filepath.Abs(filepath.Join(paths.ConfigDir(), "ssl"))
	if err != nil {
		return "", fmt.Errorf("resolve database TLS directory: %w", err)
	}
	path := raw
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve database TLS file: %w", err)
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("database TLS files must be inside config_dir/ssl")
	}
	resolvedRoot, rootErr := filepath.EvalSymlinks(root)
	resolvedPath, pathErr := filepath.EvalSymlinks(path)
	if rootErr != nil || pathErr != nil {
		return "", errors.New("database TLS file or config_dir/ssl does not exist")
	}
	resolvedRoot, err = filepath.Abs(resolvedRoot)
	if err != nil {
		return "", err
	}
	resolvedPath, err = filepath.Abs(resolvedPath)
	if err != nil {
		return "", err
	}
	rel, err = filepath.Rel(resolvedRoot, resolvedPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("database TLS files must be inside config_dir/ssl")
	}
	info, err := os.Stat(resolvedPath)
	if err != nil {
		return "", fmt.Errorf("stat database TLS file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("database TLS path must be a regular file")
	}
	if info.Mode().Perm()&0077 != 0 {
		return "", errors.New("database TLS file permissions must deny access to group and other users")
	}
	return resolvedPath, nil
}

func applyDatabaseTLSFiles(cfg config.DatabaseConfig, driver, dsn string) (string, error) {
	if (cfg.SSLCert == "") != (cfg.SSLKey == "") {
		return "", errors.New("database ssl_cert and ssl_key must be configured together")
	}
	if driver == "libsql" {
		return applyLibSQLTLSFiles(cfg, dsn)
	}
	ca, err := resolveDatabaseTLSFile(cfg.SSLCA)
	if err != nil {
		return "", err
	}
	cert, err := resolveDatabaseTLSFile(cfg.SSLCert)
	if err != nil {
		return "", err
	}
	key, err := resolveDatabaseTLSFile(cfg.SSLKey)
	if err != nil {
		return "", err
	}
	if ca == "" && cert == "" && cfg.SSLMode == "" {
		return dsn, nil
	}
	mode, err := normalizeSSLMode(cfg.SSLMode)
	if err != nil {
		return "", err
	}
	if mode == "" {
		mode = databaseURLTLSMode(cfg.URL, driver)
	}
	if mode == "" {
		if ca != "" {
			mode = "verify-full"
		} else {
			mode = "require"
		}
	}
	if mode == "disable" && (ca != "" || cert != "") {
		return "", errors.New("database sslmode and ssl_ca/ssl_cert/ssl_key are incompatible")
	}
	switch driver {
	case "pgx":
		parsed, err := url.Parse(dsn)
		if err != nil {
			return "", errors.New("invalid PostgreSQL database URL")
		}
		q := parsed.Query()
		if cfg.SSLMode != "" || !q.Has("sslmode") || q.Get("sslmode") == "disable" {
			q.Set("sslmode", mode)
		}
		if ca != "" {
			q.Set("sslrootcert", ca)
		}
		if cert != "" {
			q.Set("sslcert", cert)
			q.Set("sslkey", key)
		}
		parsed.RawQuery = q.Encode()
		return parsed.String(), nil
	case "mysql":
		if ca == "" && cert == "" {
			return dsn, nil
		}
		parsed, err := mysqldriver.ParseDSN(dsn)
		if err != nil {
			return "", err
		}
		fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(parsed.Addr+"\x00"+mode+"\x00"+ca+"\x00"+cert+"\x00"+key)))
		name := "apimgr-db-" + fingerprint[:20]
		if !registerMySQLTLSConfig(name, parsed.Addr, mode, ca, cert, key) {
			return "", errors.New("could not register MySQL TLS configuration")
		}
		parsed.TLSConfig = name
		return parsed.FormatDSN(), nil
	case "sqlserver":
		parsed, err := url.Parse(dsn)
		if err != nil {
			return "", errors.New("invalid SQL Server database URL")
		}
		q := parsed.Query()
		q.Set("encrypt", "true")
		q.Set("TrustServerCertificate", strconv.FormatBool(mode == "require" || mode == "prefer"))
		parsed.RawQuery = q.Encode()
		return parsed.String(), nil
	default:
		return "", fmt.Errorf("database TLS files are unsupported for driver %q", driver)
	}
}

func applyLibSQLTLSFiles(cfg config.DatabaseConfig, dsn string) (string, error) {
	mode, err := normalizeSSLMode(cfg.SSLMode)
	if err != nil {
		return "", err
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Host == "" {
		return "", errors.New("invalid libSQL database URL")
	}
	ca, err := resolveDatabaseTLSFile(cfg.SSLCA)
	if err != nil {
		return "", err
	}
	cert, err := resolveDatabaseTLSFile(cfg.SSLCert)
	if err != nil {
		return "", err
	}
	key, err := resolveDatabaseTLSFile(cfg.SSLKey)
	if err != nil {
		return "", err
	}
	if ca != "" && mode == "" {
		mode = "verify-full"
	}
	if mode == "disable" && (ca != "" || cert != "" || parsed.Scheme == "https" || parsed.Scheme == "libsql") {
		return "", errors.New("database sslmode=disable is incompatible with a TLS URL or ssl_ca/ssl_cert/ssl_key")
	}
	if mode != "" && mode != "disable" && parsed.Scheme == "http" {
		parsed.Scheme = "https"
		dsn = parsed.String()
	}
	if ca == "" && cert == "" {
		return dsn, nil
	}
	if parsed.Scheme == "http" {
		parsed.Scheme = "https"
	}
	if parsed.Scheme != "libsql" && parsed.Scheme != "https" {
		return "", errors.New("libSQL TLS files require a TLS URL")
	}
	if err := installLibSQLTLS(parsed.Host, ca, cert, key); err != nil {
		return "", err
	}
	return parsed.String(), nil
}

func registerMySQLTLSConfig(name, address, mode, ca, certPath, keyPath string) bool {
	mysqlTLSConfigMu.Lock()
	defer mysqlTLSConfigMu.Unlock()
	if _, ok := mysqlTLSConfigs[name]; ok {
		return true
	}
	serverName, _, err := net.SplitHostPort(address)
	if err != nil {
		serverName = address
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: serverName}
	if mode == "require" || mode == "prefer" {
		tlsConfig.InsecureSkipVerify = true
	}
	if ca != "" {
		pem, err := os.ReadFile(ca)
		if err != nil {
			return false
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return false
		}
		tlsConfig.RootCAs = pool
	}
	if mode == "verify-ca" {
		tlsConfig.InsecureSkipVerify = true
		tlsConfig.VerifyConnection = func(state tls.ConnectionState) error {
			return verifyCertificateChain(state.PeerCertificates, tlsConfig.RootCAs)
		}
	}
	if certPath != "" {
		certificate, err := tls.LoadX509KeyPair(certPath, keyPath)
		if err != nil {
			return false
		}
		tlsConfig.Certificates = []tls.Certificate{certificate}
	}
	if err := mysqldriver.RegisterTLSConfig(name, tlsConfig); err != nil {
		return false
	}
	mysqlTLSConfigs[name] = struct{}{}
	return true
}

func sqlServerTLSConnector(dsn string, cfg config.DatabaseConfig) (*mssql.Connector, error) {
	if cfg.SSLCA == "" && cfg.SSLCert == "" && cfg.SSLKey == "" {
		return nil, nil
	}
	ca, err := resolveDatabaseTLSFile(cfg.SSLCA)
	if err != nil {
		return nil, err
	}
	cert, err := resolveDatabaseTLSFile(cfg.SSLCert)
	if err != nil {
		return nil, err
	}
	key, err := resolveDatabaseTLSFile(cfg.SSLKey)
	if err != nil {
		return nil, err
	}
	if (cert == "") != (key == "") {
		return nil, errors.New("database ssl_cert and ssl_key must be configured together")
	}
	mode, err := normalizeSSLMode(cfg.SSLMode)
	if err != nil {
		return nil, err
	}
	if mode == "" {
		mode = databaseURLTLSMode(cfg.URL, "sqlserver")
	}
	if mode == "" {
		if ca != "" {
			mode = "verify-full"
		} else {
			mode = "require"
		}
	}
	if mode == "disable" {
		return nil, errors.New("database sslmode=disable is incompatible with ssl_ca/ssl_cert/ssl_key")
	}
	params, err := msdsn.Parse(dsn)
	if err != nil {
		return nil, err
	}
	if params.TLSConfig == nil {
		params.TLSConfig = &tls.Config{}
	}
	params.TLSConfig = params.TLSConfig.Clone()
	params.TLSConfig.MinVersion = tls.VersionTLS12
	params.TLSConfig.InsecureSkipVerify = mode != "verify-full"
	if ca != "" {
		pem, err := os.ReadFile(ca)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("database ssl_ca contains no certificates")
		}
		params.TLSConfig.RootCAs = pool
	}
	if mode == "verify-ca" {
		params.TLSConfig.InsecureSkipVerify = true
		params.TLSConfig.VerifyConnection = func(state tls.ConnectionState) error {
			return verifyCertificateChain(state.PeerCertificates, params.TLSConfig.RootCAs)
		}
	}
	if cert != "" {
		pair, err := tls.LoadX509KeyPair(cert, key)
		if err != nil {
			return nil, err
		}
		params.TLSConfig.Certificates = []tls.Certificate{pair}
	}
	return mssql.NewConnectorConfig(params), nil
}

func verifyCertificateChain(certificates []*x509.Certificate, roots *x509.CertPool) error {
	if len(certificates) == 0 {
		return errors.New("database server did not present a certificate")
	}
	intermediates := x509.NewCertPool()
	for _, certificate := range certificates[1:] {
		intermediates.AddCert(certificate)
	}
	_, err := certificates[0].Verify(x509.VerifyOptions{
		Roots:         roots,
		Intermediates: intermediates,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	return err
}

func databaseURLTLSMode(raw, driver string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	query := parsed.Query()
	switch driver {
	case "pgx":
		return strings.ToLower(query.Get("sslmode"))
	case "mysql":
		mode := optionValue(query, "tls", "ssl")
		if mode == "" {
			mode = query.Get("sslmode")
		}
		switch strings.ToLower(mode) {
		case "false", "off", "disabled":
			return "disable"
		case "optional", "preferred", "prefer":
			return "prefer"
		case "true", "on", "required", "skip-verify":
			return "require"
		}
	case "sqlserver":
		mode := strings.ToLower(query.Get("encrypt"))
		if mode == "false" || mode == "disable" {
			return "disable"
		}
		if mode == "true" {
			return "require"
		}
		if mode != "" {
			return mode
		}
	}
	return ""
}

func normalizeDatabaseURL(raw, driver string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if driver == "pgx" {
		if !strings.Contains(trimmed, "://") {
			if !strings.Contains(trimmed, "sslmode=") {
				trimmed += " sslmode=disable"
			}
			return trimmed, nil
		}
		parsed, err := url.Parse(trimmed)
		if err != nil {
			return "", errors.New("invalid PostgreSQL database URL")
		}
		query := parsed.Query()
		if !query.Has("sslmode") {
			query.Set("sslmode", "disable")
		} else if strings.EqualFold(query.Get("sslmode"), "allow") {
			query.Set("sslmode", "prefer")
		} else if mode, modeErr := normalizeSSLMode(query.Get("sslmode")); modeErr != nil {
			return "", modeErr
		} else if mode == "" {
			query.Set("sslmode", "disable")
		}
		parsed.RawQuery = query.Encode()
		return parsed.String(), nil
	}
	if driver == "mysql" {
		return mysqlURLDSN(trimmed)
	}
	if driver == "sqlserver" {
		if strings.Contains(trimmed, "://") {
			parsed, err := url.Parse(trimmed)
			if err != nil {
				return "", errors.New("invalid SQL Server database URL")
			}
			parsed.Scheme = "sqlserver"
			query := parsed.Query()
			mode := query.Get("sslmode")
			if mode == "" {
				mode = query.Get("tls")
			}
			if !query.Has("encrypt") {
				switch strings.ToLower(mode) {
				case "", "disable":
					query.Set("encrypt", "false")
				case "require":
					query.Set("encrypt", "true")
					query.Set("TrustServerCertificate", "true")
				case "true", "on":
					query.Set("encrypt", "true")
					query.Set("TrustServerCertificate", "true")
				case "false", "off":
					query.Set("encrypt", "false")
				case "verify-ca", "verify-full":
					query.Set("encrypt", "true")
					query.Set("TrustServerCertificate", "false")
				default:
					return "", fmt.Errorf("invalid SQL Server sslmode %q", mode)
				}
			} else if strings.EqualFold(query.Get("encrypt"), "true") {
				if !query.Has("TrustServerCertificate") {
					verify := strings.EqualFold(mode, "verify-ca") || strings.EqualFold(mode, "verify-full")
					query.Set("TrustServerCertificate", strconv.FormatBool(!verify))
				}
			}
			query.Del("sslmode")
			query.Del("tls")
			parsed.RawQuery = query.Encode()
			return parsed.String(), nil
		}
		return trimmed, nil
	}
	return trimmed, nil
}

func databaseFilePath(raw, dataDir string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return filepath.Join(paths.GetDatabaseDir(dataDir), "server.db"), nil
	}
	if strings.Contains(raw, "://") || strings.HasPrefix(strings.ToLower(raw), "file:") {
		parsed, err := url.Parse(raw)
		if err != nil || (parsed.Scheme != "file" && parsed.Scheme != "sqlite") {
			return "", errors.New("invalid SQLite database URL")
		}
		if len(parsed.Query()) > 0 || parsed.Fragment != "" || parsed.Host != "" {
			return "", errors.New("SQLite database URL must be a plain file path without a query or host")
		}
		raw = parsed.Path
	}
	if raw == "" {
		return "", errors.New("SQLite database URL has an empty file path")
	}
	if !filepath.IsAbs(raw) {
		raw = filepath.Join(paths.GetDatabaseDir(dataDir), raw)
	}
	return filepath.Clean(raw), nil
}

func normalizeSSLMode(mode string) (string, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case "", "disable", "prefer", "require", "verify-ca", "verify-full":
		return mode, nil
	default:
		return "", fmt.Errorf("invalid database sslmode %q", mode)
	}
}

func postgresDSN(host string, port int, databaseName, username, password, sslmode string) string {
	query := url.Values{}
	if sslmode == "" {
		sslmode = "disable"
	}
	query.Set("sslmode", sslmode)
	if strings.HasPrefix(host, "unix://") {
		query.Set("host", strings.TrimPrefix(host, "unix://"))
		host = ""
	} else if port > 0 {
		host = net.JoinHostPort(host, strconv.Itoa(port))
	}
	u := url.URL{Scheme: "postgres", Host: host, Path: "/" + databaseName, RawQuery: query.Encode()}
	if username != "" {
		u.User = url.UserPassword(username, password)
	}
	return u.String()
}

func mysqlDSN(host string, port int, databaseName, username, password, sslmode string, options url.Values) (string, error) {
	if port < 0 || port > 65535 {
		return "", errors.New("database port must be between 1 and 65535")
	}
	cfg := mysqldriver.NewConfig()
	cfg.User = username
	cfg.Passwd = password
	cfg.DBName = databaseName
	cfg.ParseTime = true
	cfg.Params = make(map[string]string)
	for key, values := range options {
		if len(values) > 0 && !strings.EqualFold(key, "tls") && !strings.EqualFold(key, "ssl") && !strings.EqualFold(key, "sslmode") {
			cfg.Params[key] = values[len(values)-1]
		}
	}
	if strings.HasPrefix(host, "unix://") {
		cfg.Net = "unix"
		cfg.Addr = strings.TrimPrefix(host, "unix://")
	} else {
		cfg.Net = "tcp"
		if port == 0 {
			port = 3306
		}
		cfg.Addr = net.JoinHostPort(host, strconv.Itoa(port))
	}
	if modeValue := optionValue(options, "tls", "ssl"); modeValue != "" {
		tlsConfig, err := mysqlTLSConfig(modeValue)
		if err != nil {
			return "", err
		}
		cfg.TLSConfig = tlsConfig
	} else if sslmode != "" {
		tlsConfig, err := mysqlTLSConfig(sslmode)
		if err != nil {
			return "", err
		}
		cfg.TLSConfig = tlsConfig
	}
	return cfg.FormatDSN(), nil
}

func mysqlURLDSN(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return "", errors.New("invalid MySQL database URL")
	}
	username, password := "", ""
	if parsed.User != nil {
		username = parsed.User.Username()
		password, _ = parsed.User.Password()
	}
	port := 0
	if parsed.Port() != "" {
		port, err = strconv.Atoi(parsed.Port())
		if err != nil || port < 1 || port > 65535 {
			return "", errors.New("invalid port in MySQL database URL")
		}
	}
	options := parsed.Query()
	mode := optionValue(options, "tls", "ssl")
	if mode == "" {
		mode = options.Get("sslmode")
	}
	return mysqlDSN(parsed.Hostname(), port, strings.TrimPrefix(parsed.Path, "/"), username, password, "", optionsWithTLS(options, mode))
}

func optionsWithTLS(options url.Values, mode string) url.Values {
	copy := make(url.Values, len(options)+1)
	for key, values := range options {
		copy[key] = append([]string(nil), values...)
	}
	if mode != "" {
		copy.Set("tls", mode)
	}
	return copy
}

func optionValue(options url.Values, names ...string) string {
	for _, name := range names {
		for key, values := range options {
			if strings.EqualFold(key, name) && len(values) > 0 {
				return values[len(values)-1]
			}
		}
	}
	return ""
}

func mysqlTLSConfig(mode string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "disable", "false", "off":
		return "false", nil
	case "prefer", "optional", "preferred":
		return "preferred", nil
	case "require", "required", "true", "on", "skip-verify":
		return "skip-verify", nil
	case "verify-ca", "verify-full":
		return "true", nil
	default:
		return "", fmt.Errorf("invalid MySQL TLS mode %q", mode)
	}
}

func sqlserverDSN(host string, port int, databaseName, username, password, sslmode string) (string, error) {
	if port < 0 || port > 65535 {
		return "", errors.New("database port must be between 1 and 65535")
	}
	query := url.Values{}
	if databaseName != "" {
		query.Set("database", databaseName)
	}
	switch sslmode {
	case "", "disable":
		query.Set("encrypt", "false")
	case "require":
		query.Set("encrypt", "true")
		query.Set("TrustServerCertificate", "true")
	case "verify-ca", "verify-full":
		query.Set("encrypt", "true")
		query.Set("TrustServerCertificate", "false")
	case "prefer":
		return "", errors.New("SQL Server does not support sslmode=prefer")
	}
	if port == 0 {
		port = 1433
	}
	address := host
	if !strings.Contains(host, ",") && !strings.Contains(host, "\\") {
		address = net.JoinHostPort(host, strconv.Itoa(port))
	}
	u := url.URL{Scheme: "sqlserver", Host: address, RawQuery: query.Encode()}
	if username != "" {
		if password == "" {
			u.User = url.User(username)
		} else {
			u.User = url.UserPassword(username, password)
		}
	}
	return u.String(), nil
}
