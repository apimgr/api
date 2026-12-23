package config

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

const dnsCredentialFileSetting = "ssl.letsencrypt.dns_credentials.DNSUPDATE_TSIG_FILE"

var bindTSIGKey = regexp.MustCompile(`(?s)^\s*key\s+"([^"\r\n]+)"\s*\{\s*algorithm\s+([A-Za-z0-9.-]+)\s*;\s*secret\s+"([^"]+)"\s*;\s*\}\s*;?\s*$`)

var warnedDNSCredentialPermissions sync.Once

// DNSCredentialFileImport contains parsed values that are applied after the
// full configuration load.
type DNSCredentialFileImport struct {
	Key        string
	Secret     string
	Algorithm  string
	Nameserver string
}

// ResolveDNSCredentialFilePath applies the configured relative-path rule.
func ResolveDNSCredentialFilePath(path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(filepath.Dir(GetConfigPath()), "ssl", filepath.FromSlash(path))
}

// ReadDNSCredentialFile parses a BIND TSIG key or certbot RFC 2136 file.
func ReadDNSCredentialFile(path string) (*DNSCredentialFileImport, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("missing")
		}
		return nil, fmt.Errorf("unreadable")
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("invalid")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("unreadable")
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, fmt.Errorf("invalid")
	}
	current, err := os.Lstat(path)
	if err != nil || current.Mode()&os.ModeSymlink != 0 || !current.Mode().IsRegular() || !os.SameFile(opened, current) {
		return nil, fmt.Errorf("invalid")
	}
	if opened.Mode().Perm()&0044 != 0 {
		warnedDNSCredentialPermissions.Do(func() { log.Printf("Warning: %s file is readable by group or others", dnsCredentialFileSetting) })
	}
	data, err := io.ReadAll(io.LimitReader(file, 1024*1024+1))
	if err != nil {
		return nil, fmt.Errorf("unreadable")
	}
	if len(data) > 1024*1024 {
		return nil, fmt.Errorf("invalid")
	}
	content := strings.TrimSpace(string(data))
	if match := bindTSIGKey.FindStringSubmatch(content); match != nil {
		algorithm, err := normalizeTSIGAlgorithm(match[2])
		if err != nil {
			return nil, err
		}
		if _, err := base64.StdEncoding.DecodeString(match[3]); err != nil {
			return nil, fmt.Errorf("invalid")
		}
		return &DNSCredentialFileImport{Key: match[1], Secret: match[3], Algorithm: algorithm}, nil
	}
	if certbotFormat(content) {
		values := make(map[string]string)
		scanner := bufio.NewScanner(strings.NewReader(content))
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			key, value, found := strings.Cut(line, "=")
			if !found {
				return nil, fmt.Errorf("invalid")
			}
			key, value = strings.TrimSpace(key), strings.TrimSpace(value)
			if strings.HasPrefix(key, "dns_rfc2136_") {
				values[key] = value
			}
		}
		if scanner.Err() != nil {
			return nil, fmt.Errorf("unreadable")
		}
		server, name, secret := values["dns_rfc2136_server"], values["dns_rfc2136_name"], values["dns_rfc2136_secret"]
		if server == "" || name == "" || secret == "" {
			return nil, fmt.Errorf("invalid")
		}
		port := 53
		if value := values["dns_rfc2136_port"]; value != "" {
			parsed, err := strconv.Atoi(value)
			if err != nil || parsed < 1 || parsed > 65535 {
				return nil, fmt.Errorf("invalid")
			}
			port = parsed
		}
		algorithm := values["dns_rfc2136_algorithm"]
		if algorithm == "" || strings.EqualFold(algorithm, "HMAC-MD5") || strings.EqualFold(algorithm, "hmac-md5.sig-alg.reg.int.") {
			return nil, fmt.Errorf("unsupported_algorithm")
		}
		algorithm, err := normalizeTSIGAlgorithm(algorithm)
		if err != nil {
			return nil, err
		}
		if _, err := base64.StdEncoding.DecodeString(secret); err != nil {
			return nil, fmt.Errorf("invalid")
		}
		return &DNSCredentialFileImport{Key: name, Secret: secret, Algorithm: algorithm, Nameserver: net.JoinHostPort(strings.Trim(server, "[]"), strconv.Itoa(port))}, nil
	}
	return nil, fmt.Errorf("unknown_format")
}

func certbotFormat(content string) bool {
	for _, line := range strings.Split(content, "\n") {
		key, _, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && strings.HasPrefix(strings.TrimSpace(key), "dns_rfc2136_") {
			return true
		}
	}
	return false
}

func normalizeTSIGAlgorithm(value string) (string, error) {
	algorithm := strings.ToLower(strings.TrimSpace(value))
	algorithm = strings.TrimSuffix(algorithm, ".")
	if algorithm == "hmac-md5" || algorithm == "hmac-md5.sig-alg.reg.int" {
		return "", fmt.Errorf("unsupported_algorithm")
	}
	if !map[string]bool{"hmac-sha1": true, "hmac-sha224": true, "hmac-sha256": true, "hmac-sha384": true, "hmac-sha512": true}[algorithm] {
		return "", fmt.Errorf("unsupported_algorithm")
	}
	return algorithm + ".", nil
}

// ApplyDNSCredentialFileImport overwrites imported values and persists only
// changed settings through the standard configuration writer.
func ApplyDNSCredentialFileImport(cfg *ServerConfig, imported *DNSCredentialFileImport) ([]string, error) {
	if cfg == nil || imported == nil {
		return nil, fmt.Errorf("DNS credential import is unavailable")
	}
	credentials := cfg.Server.SSL.LetsEncrypt.DNSCredentials
	if credentials == nil {
		credentials = make(map[string]string)
		cfg.Server.SSL.LetsEncrypt.DNSCredentials = credentials
	}
	old := make(map[string]string, len(credentials))
	for key, value := range credentials {
		old[key] = value
	}
	oldEncryptionKey := cfg.Server.Security.EncryptionKey
	oldEncryptionKeyVersion := cfg.Server.Security.EncryptionKeyVersion
	if oldEncryptionKey == "" {
		key, err := randomSecretString(encryptionKeyBytes, true)
		if err != nil {
			return nil, fmt.Errorf("cannot create DNS credential encryption key")
		}
		cfg.Server.Security.EncryptionKey = key
		cfg.Server.Security.EncryptionKeyVersion = 1
	}
	credentials["DNSUPDATE_TSIG_KEY"] = imported.Key
	credentials["DNSUPDATE_TSIG_SECRET"] = imported.Secret
	credentials["DNSUPDATE_TSIG_ALGORITHM"] = imported.Algorithm
	if strings.TrimSpace(credentials["DNSUPDATE_NAMESERVER"]) == "" && imported.Nameserver != "" {
		credentials["DNSUPDATE_NAMESERVER"] = imported.Nameserver
	}
	keys := make([]string, 0)
	for key, value := range credentials {
		if old[key] != value {
			keys = append(keys, "ssl.letsencrypt.dns_credentials."+key)
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return nil, nil
	}
	if err := Save(cfg); err != nil {
		cfg.Server.SSL.LetsEncrypt.DNSCredentials = old
		cfg.Server.Security.EncryptionKey = oldEncryptionKey
		cfg.Server.Security.EncryptionKeyVersion = oldEncryptionKeyVersion
		return nil, err
	}
	return keys, nil
}
