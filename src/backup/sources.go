package backup

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/paths"
)

// SupplementalSource is an explicitly referenced file with a stable archive
// path that differs from its on-disk path.
type SupplementalSource struct {
	Path        string
	ArchivePath string
}

// Sources returns the operator data required by PART 21. Optional trees are
// included only when present so a fresh installation still has a valid
// server.yml-only backup.
func Sources(configDir, dataDir string, includeSSL, includeData bool) []string {
	var sources []string
	if includeData {
		if info, err := os.Stat(dataDir); err == nil && info.IsDir() {
			sources = append(sources, dataDir)
		}
	} else {
		databasePath := filepath.Join(paths.GetDatabaseDir(dataDir), "server.db")
		if info, err := os.Stat(databasePath); err == nil && info.Mode().IsRegular() {
			sources = append(sources, databasePath)
		}
	}
	for _, path := range []string{
		filepath.Join(configDir, "server.yml"),
		filepath.Join(configDir, "server.d"),
		filepath.Join(configDir, "secrets.yml"),
		filepath.Join(configDir, "assets"),
		filepath.Join(configDir, "template"),
		filepath.Join(configDir, "security"),
	} {
		if info, err := os.Stat(path); err == nil && (info.IsDir() || info.Mode().IsRegular()) {
			sources = append(sources, path)
		}
	}
	if includeSSL {
		sslDir := filepath.Join(configDir, "ssl")
		if info, err := os.Stat(sslDir); err == nil && info.IsDir() {
			sources = append(sources, sslDir)
		}
	}
	return sources
}

// SourcesWithConfig adds only referenced connection TLS files and external
// manually supplied certificates to the normal backup source list.
func SourcesWithConfig(cfg *config.ServerConfig, configDir, dataDir string, includeSSL, includeData bool) ([]string, []SupplementalSource, error) {
	if cfg == nil {
		return nil, nil, fmt.Errorf("backup source configuration is required")
	}
	serverConfigPath := filepath.Join(configDir, "server.yml")
	serverConfigInfo, err := os.Stat(serverConfigPath)
	if err != nil {
		return nil, nil, fmt.Errorf("required backup source server.yml: %w", err)
	}
	if !serverConfigInfo.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("required backup source server.yml is not a regular file")
	}
	sources := Sources(configDir, dataDir, includeSSL, includeData)
	var supplemental []SupplementalSource
	if isRemoteDatabase(cfg.Server.Database.Driver) {
		serverDBPath := filepath.Join(paths.GetDatabaseDir(dataDir), "server.db")
		filtered := sources[:0]
		for _, source := range sources {
			if filepath.Clean(source) != filepath.Clean(serverDBPath) {
				filtered = append(filtered, source)
			}
		}
		sources = filtered
	}
	sslRoot, err := filepath.Abs(filepath.Join(configDir, "ssl"))
	if err != nil {
		return nil, nil, err
	}
	connectionSources := make(map[string]SupplementalSource)
	for _, item := range []struct {
		value string
		name  string
	}{
		{cfg.Server.Cache.TLSCA, "server.cache.tls_ca"},
		{cfg.Server.Cache.TLSCert, "server.cache.tls_cert"},
		{cfg.Server.Cache.TLSKey, "server.cache.tls_key"},
		{cfg.Server.Logs.Syslog.TLSCAFile, "log.syslog.tls_ca_file"},
		{cfg.Server.Logs.Syslog.TLSClientCertFile, "log.syslog.tls_client_cert_file"},
		{cfg.Server.Logs.Syslog.TLSClientKeyFile, "log.syslog.tls_client_key_file"},
	} {
		if strings.TrimSpace(item.value) == "" {
			continue
		}
		path, relative, err := resolveSSLConnectionFile(sslRoot, item.value)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", item.name, err)
		}
		if item.name == "log.syslog.tls_client_key_file" {
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0600 {
				return nil, nil, fmt.Errorf("%s: client private key must have mode 0600", item.name)
			}
		}
		if includeSSL {
			continue
		}
		archivePath := "ssl/" + filepath.ToSlash(relative)
		if previous, ok := connectionSources[archivePath]; ok {
			if filepath.Clean(previous.Path) != filepath.Clean(path) {
				return nil, nil, fmt.Errorf("connection TLS files resolve to conflicting sources")
			}
			continue
		}
		connectionSources[archivePath] = SupplementalSource{Path: path, ArchivePath: archivePath}
	}
	for _, source := range connectionSources {
		supplemental = append(supplemental, source)
	}
	for _, item := range []struct {
		value string
		name  string
		file  string
	}{
		{cfg.Server.SSL.Cert, "server.ssl.cert", "cert.pem"},
		{cfg.Server.SSL.Key, "server.ssl.key", "key.pem"},
	} {
		if strings.TrimSpace(item.value) == "" {
			continue
		}
		path, err := filepath.Abs(item.value)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: resolve path: %w", item.name, err)
		}
		if relative, err := filepath.Rel(sslRoot, path); err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			if err == nil {
				err = fmt.Errorf("path is not a regular file")
			}
			return nil, nil, fmt.Errorf("%s: inspect external TLS file: %w", item.name, err)
		}
		supplemental = append(supplemental, SupplementalSource{Path: path, ArchivePath: "ssl-external/" + item.file})
	}
	return sources, supplemental, nil
}

func isRemoteDatabase(driver string) bool {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "libsql", "turso":
		return true
	default:
		return false
	}
}

func resolveSSLConnectionFile(sslRoot, value string) (string, string, error) {
	path := value
	if !filepath.IsAbs(path) {
		path = filepath.Join(sslRoot, path)
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return "", "", err
	}
	resolvedRoot, err := filepath.EvalSymlinks(sslRoot)
	if err != nil {
		if os.IsNotExist(err) {
			resolvedRoot = sslRoot
		} else {
			return "", "", err
		}
	}
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", "", err
	}
	relative, err := filepath.Rel(resolvedRoot, resolvedPath)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", "", fmt.Errorf("file must resolve inside the configured ssl directory")
	}
	info, err := os.Stat(resolvedPath)
	if err != nil {
		return "", "", err
	}
	if !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("path is not a regular file")
	}
	return resolvedPath, relative, nil
}

// RestoreRoots returns only the canonical configuration and database
// destinations a backup may restore. It intentionally does not grant the
// whole config or data directory as a writable root.
func RestoreRoots(configDir, dataDir string, includeSSL, includeData bool) []string {
	dbDir := paths.GetDatabaseDir(dataDir)
	roots := []string{
		filepath.Join(configDir, "server.yml"),
		filepath.Join(configDir, "server.d"),
		filepath.Join(configDir, "secrets.yml"),
		filepath.Join(configDir, "assets"),
		filepath.Join(configDir, "template"),
		filepath.Join(configDir, "security", "pgp.pub.asc"),
		filepath.Join(configDir, "security", "pgp.priv.asc.enc"),
		filepath.Join(configDir, "security", "pgp.priv.old.asc.enc"),
		filepath.Join(configDir, "security", "keyservers.state"),
		filepath.Join(configDir, "security"),
	}
	if includeData {
		roots = append(roots, dataDir)
	} else {
		roots = append(roots, filepath.Join(dbDir, "server.db"))
	}
	roots = append(roots, filepath.Join(configDir, "ssl"))
	return roots
}
