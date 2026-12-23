package config

import (
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/apimgr/api/src/critical"
	"github.com/apimgr/api/src/health"
	"github.com/apimgr/api/src/paths"
	"gopkg.in/yaml.v3"
)

var lastGoodConfigFiles = map[string]map[string]interface{}{}
var configFileCacheMu sync.Mutex
var configOverridesMu sync.RWMutex
var configOverrides []ConfigOverride
var nativeConnectionCredential = regexp.MustCompile(`(?i)(password|pwd)(\s*=\s*)(\{[^}]*\}|"(?:[^"\\]|\\.)*"|'[^']*'|[^;\s]+)`)

// ConfigOverride identifies the layer that replaced an earlier configuration value.
type ConfigOverride struct {
	Key           string
	PreviousLayer string
	Layer         string
	value         interface{}
}

// LastConfigOverrides returns accepted overrides from the most recent full merge.
func LastConfigOverrides(cfg *ServerConfig) []ConfigOverride {
	configOverridesMu.RLock()
	defer configOverridesMu.RUnlock()
	if cfg == nil {
		return nil
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return nil
	}
	var effective map[string]interface{}
	if yaml.Unmarshal(data, &effective) != nil {
		return nil
	}
	accepted := make([]ConfigOverride, 0, len(configOverrides))
	for _, override := range configOverrides {
		value, exists := getConfigPath(effective, override.Key)
		if exists && reflect.DeepEqual(value, override.value) {
			accepted = append(accepted, ConfigOverride{
				Key: override.Key, PreviousLayer: override.PreviousLayer, Layer: override.Layer,
			})
		}
	}
	return accepted
}

var secretConfigPaths = []string{
	"server.token",
	"server.security.encryption_key",
	"server.security.encryption_key_version",
	"server.notifications.email.smtp.password",
	"server.cache.password",
	"server.database.password",
	"server.database.token",
	"server.database.url",
	"server.cache.url",
	"server.pages.contact.captcha_secret_key",
	"server.ssl.letsencrypt.dns_credentials",
	"server.backup.encryption_password",
	"server.metrics.auth.tokens.prometheus",
	"server.metrics.auth.tokens.grafana",
	"server.metrics.auth.tokens.loki",
	"server.metrics.loki.token.push",
	"server.metrics.loki.username",
	"server.metrics.loki.password",
	"data.cve.api_key",
}

func loadMergedConfig(defaults *ServerConfig) ([]byte, error) {
	configDir := paths.ConfigDir()
	secretsPath := filepath.Join(configDir, "secrets.yml")
	if _, err := os.Lstat(secretsPath); err == nil {
		readConfigFile(secretsPath, false, false)
	}
	migrateServerYAML(configDir)
	if err := enforcePrivateConfigFile(filepath.Join(configDir, "server.yml"), false); err != nil {
		return nil, err
	}
	if err := enforcePrivateConfigFile(filepath.Join(configDir, "secrets.yml"), false); err != nil {
		return nil, err
	}
	if err := enforceDropInPermissions(configDropInDir(configDir)); err != nil {
		return nil, err
	}
	migrateLegacyConfigLayout(configDir)
	defaultData, err := yaml.Marshal(defaults)
	if err != nil {
		return nil, fmt.Errorf("marshal configuration defaults: %w", err)
	}
	var defaultMap map[string]interface{}
	if err := yaml.Unmarshal(defaultData, &defaultMap); err != nil {
		return nil, fmt.Errorf("decode configuration defaults: %w", err)
	}
	merged := cloneConfigMap(defaultMap)
	winners := make(map[string]string)
	var overrides []ConfigOverride
	var defaultKeys []string
	collectConfigLeaves(defaultMap, "", &defaultKeys)
	for _, keyPath := range defaultKeys {
		winners[keyPath] = "built-in defaults"
	}
	applyLayer := func(values map[string]interface{}, source string) {
		values = discardInvalidRuntimeConfig(values, source)
		var layerKeys []string
		collectConfigLeaves(values, "", &layerKeys)
		for _, keyPath := range layerKeys {
			value, exists := getConfigPath(values, keyPath)
			if !exists {
				continue
			}
			if _, exists := getConfigPath(merged, keyPath); exists {
				overrides = append(overrides, ConfigOverride{
					Key: keyPath, PreviousLayer: winners[keyPath], Layer: source, value: value,
				})
			}
			winners[keyPath] = source
		}
		merged = mergeConfigMap(merged, defaultMap, values)
	}

	serverPath := filepath.Join(paths.ConfigDir(), "server.yml")
	if values, ok := readConfigFile(serverPath, true, false); ok {
		applyLayer(canonicalConfigMap(values), "server.yml")
	}

	dropDir := configDropInDir(paths.ConfigDir())
	if entries, err := os.ReadDir(dropDir); err == nil {
		files := make([]string, 0, len(entries))
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".orig") {
				continue
			}
			ext := strings.ToLower(filepath.Ext(name))
			if ext != ".yml" && ext != ".yaml" {
				continue
			}
			files = append(files, filepath.Join(dropDir, name))
		}
		sort.Slice(files, func(i, j int) bool {
			return filepath.Base(files[i]) < filepath.Base(files[j])
		})
		for _, path := range files {
			if values, ok := readConfigFile(path, false, true); ok {
				log.Printf("Config: loaded drop-in %s", filepath.Base(path))
				applyLayer(canonicalConfigMap(values), sourceLayerName(path))
			}
		}
	} else if !os.IsNotExist(err) {
		log.Printf("Warning: cannot list config drop-in directory %s: %v", dropDir, err)
	}

	secretsPath = filepath.Join(paths.ConfigDir(), "secrets.yml")
	if _, err := os.Lstat(secretsPath); os.IsNotExist(err) {
		health.SetDegradedReasonSource("secrets_unreadable", "secrets_file", false)
	}
	if values, ok := readConfigFile(secretsPath, true, false); ok {
		secretValues := canonicalConfigMap(values)
		secretValues = filterSecretConfig(secretValues, "")
		applyLayer(secretValues, "secrets.yml")
	}
	secretsUnreadable := health.HasDegradedReason("secrets_unreadable")
	if !secretsUnreadable {
		if err := ensureBackupPasswordEncryptionKey(merged, defaults); err != nil {
			return nil, err
		}
	}
	if !secretsUnreadable {
		if changed, err := migrateConfigFiles(defaultMap, merged); err != nil {
			log.Printf("Warning: configuration migration skipped: %v", err)
		} else if changed {
			return loadMergedConfig(defaults)
		}
	}
	credentialsBeforeProtection := cloneConfigMap(merged)
	if err := protectDNSCredentialsWithPersistence(merged, !secretsUnreadable); err != nil {
		merged = credentialsBeforeProtection
		health.SetDegradedReasonSource("config_migration_failed", "dns_credentials", true)
		log.Printf("ERROR: DNS credential migration failed; ssl.letsencrypt.dns_credentials remains unchanged")
	} else {
		health.SetDegradedReasonSource("config_migration_failed", "dns_credentials", false)
	}
	if err := protectBackupEncryptionPasswordWithPersistence(merged, defaults, !secretsUnreadable); err != nil {
		return nil, err
	}
	configOverridesMu.Lock()
	configOverrides = overrides
	configOverridesMu.Unlock()
	return yaml.Marshal(merged)
}

func discardInvalidRuntimeConfig(values map[string]interface{}, source string) map[string]interface{} {
	values = cloneConfigMap(values)
	if raw, ok := getConfigPath(values, "web.ui.accent"); ok && raw != nil {
		text, validType := raw.(string)
		normalized, warnings := (UIConfig{Accent: text}).Normalized()
		if !validType || (text != "" && (len(warnings) > 0 || normalized.Accent == "")) {
			deleteRuntimeConfigPath(values, "web.ui.accent")
			logRuntimeConfigWarning(source, "web.ui.accent")
		}
	}
	for _, key := range []string{
		"server.notifications.webui.duration",
		"server.notifications.webui.warning_duration",
	} {
		if raw, ok := getConfigPath(values, key); ok && raw != nil {
			value, validType := raw.(int)
			if !validType || value < 0 {
				deleteRuntimeConfigPath(values, key)
				logRuntimeConfigWarning(source, key)
			}
		}
	}
	return values
}

func logRuntimeConfigWarning(source, key string) {
	location := findConfigLayerValueLocation(source, key)
	if location.line == 0 {
		log.Printf("Warning: %s: source line unavailable: invalid value for %s; ignoring layer value", source, key)
		return
	}
	log.Printf("Warning: %s:%d: %s: invalid value; ignoring layer value", location.file, location.line, key)
}

func findConfigLayerValueLocation(source, key string) configValueLocation {
	path := filepath.Join(paths.ConfigDir(), filepath.FromSlash(source))
	data, err := os.ReadFile(path)
	if err != nil {
		return configValueLocation{}
	}
	var root yaml.Node
	if yaml.Unmarshal(data, &root) != nil || len(root.Content) == 0 {
		return configValueLocation{}
	}
	keys := []string{key}
	if strings.HasPrefix(key, "notify.webui.") {
		keys = append(keys, "server.notifications.webui."+strings.TrimPrefix(key, "notify.webui."))
	}
	if strings.HasPrefix(key, "server.notifications.webui.") {
		keys = append(keys, "notify.webui."+strings.TrimPrefix(key, "server.notifications.webui."))
	}
	for _, candidate := range keys {
		parts := make([]string, 0)
		for _, match := range configWarningPathPart.FindAllStringSubmatch(candidate, -1) {
			if match[1] != "" {
				parts = append(parts, match[1])
			} else {
				parts = append(parts, match[2])
			}
		}
		if line := yamlNodePathLine(root.Content[0], parts); line > 0 {
			return configValueLocation{file: source, line: line}
		}
	}
	return configValueLocation{}
}

func deleteRuntimeConfigPath(values map[string]interface{}, path string) {
	parts := strings.Split(path, ".")
	current := values
	for _, part := range parts[:len(parts)-1] {
		next, ok := current[part].(map[string]interface{})
		if !ok {
			return
		}
		current = next
	}
	delete(current, parts[len(parts)-1])
}

func filterSecretConfig(values map[string]interface{}, prefix string) map[string]interface{} {
	filtered := map[string]interface{}{}
	for key, value := range values {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		if nested, ok := value.(map[string]interface{}); ok {
			kept := filterSecretConfig(nested, path)
			if len(kept) > 0 {
				filtered[key] = kept
			}
			continue
		}
		if isSecretConfigPath(path, value, true) {
			filtered[key] = cloneConfigValue(value)
		} else {
			log.Printf("Warning: ignoring non-credential key in secrets.yml: %s", path)
		}
	}
	return filtered
}

// loadEarlyServerSettings reads only the listener and startup lifecycle keys
// required before the full configuration load. It never reads secrets.yml or
// validates unrelated configuration values.
func loadEarlyServerSettings(cfg *ServerConfig) error {
	configDir := paths.ConfigDir()
	migrateServerYAML(configDir)
	if err := enforcePrivateConfigFile(filepath.Join(configDir, "server.yml"), false); err != nil {
		return err
	}
	dropDir := configDropInDir(configDir)
	if err := enforceDropInPermissions(dropDir); err != nil {
		return err
	}
	defaultData, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal early configuration defaults: %w", err)
	}
	var defaults map[string]interface{}
	if err := yaml.Unmarshal(defaultData, &defaults); err != nil {
		return fmt.Errorf("decode early configuration defaults: %w", err)
	}
	merged := cloneConfigMap(defaults)
	serverPath := filepath.Join(configDir, "server.yml")
	if values, ok := readConfigFile(serverPath, false, false); ok {
		merged = mergeConfigMap(merged, defaults, earlyServerSettingsOnly(canonicalConfigMap(values)))
	}
	if entries, readErr := os.ReadDir(dropDir); readErr == nil {
		files := make([]string, 0, len(entries))
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".orig") {
				continue
			}
			ext := strings.ToLower(filepath.Ext(name))
			if ext == ".yml" || ext == ".yaml" {
				files = append(files, filepath.Join(dropDir, name))
			}
		}
		sort.Slice(files, func(i, j int) bool { return filepath.Base(files[i]) < filepath.Base(files[j]) })
		for _, path := range files {
			if values, ok := readConfigFile(path, false, true); ok {
				merged = mergeConfigMap(merged, defaults, earlyServerSettingsOnly(canonicalConfigMap(values)))
			}
		}
	}
	for key, target := range map[string]*string{
		"server.port":    &cfg.Server.Port,
		"server.address": &cfg.Server.Address,
	} {
		if value, ok := getConfigPath(merged, key); ok {
			if text, valid := value.(string); valid && strings.TrimSpace(text) != "" {
				*target = text
			}
		}
	}
	if value, ok := getConfigPath(merged, "server.pidfile"); ok {
		cfg.Server.PIDFile = ParseBoolOrDefault("server.pidfile", fmt.Sprint(value), true)
	}
	if value, ok := getConfigPath(merged, "server.daemonize"); ok {
		cfg.Server.Daemonize = ParseBoolOrDefault("server.daemonize", fmt.Sprint(value), false)
	}
	if value, ok := getConfigPath(merged, "server.update.branch"); ok {
		if branch, valid := value.(string); valid {
			cfg.Server.Update.Branch = branch
		}
	}
	cfg.Server.Update, _ = cfg.Server.Update.Normalized()
	applyRuntimeOptions(cfg)
	return nil
}

func earlyServerSettingsOnly(values map[string]interface{}) map[string]interface{} {
	server, ok := values["server"].(map[string]interface{})
	if !ok {
		return map[string]interface{}{}
	}
	filtered := make(map[string]interface{}, 5)
	for _, key := range []string{"port", "address", "pidfile", "daemonize"} {
		if value, exists := server[key]; exists {
			filtered[key] = value
		}
	}
	if update, ok := server["update"].(map[string]interface{}); ok {
		if branch, exists := update["branch"]; exists {
			filtered["update"] = map[string]interface{}{"branch": branch}
		}
	}
	return map[string]interface{}{"server": filtered}
}

// EarlyDNSCredentialFilePath reads only the configured DNS key-file path from
// server.yml and ordered server.d drop-ins. It never reads secrets.yml.
func EarlyDNSCredentialFilePath() (string, error) {
	configDir := paths.ConfigDir()
	merged := map[string]interface{}{}
	readPath := func(path string, contained bool) {
		values, ok := readDNSCredentialPathConfigFile(path, contained, configDropInDir(configDir))
		if !ok {
			return
		}
		canonical := canonicalConfigMap(values)
		server, ok := canonical["server"].(map[string]interface{})
		if !ok {
			return
		}
		ssl, _ := server["ssl"].(map[string]interface{})
		letsencrypt, _ := ssl["letsencrypt"].(map[string]interface{})
		credentials, _ := letsencrypt["dns_credentials"].(map[string]interface{})
		if value, exists := credentials["DNSUPDATE_TSIG_FILE"]; exists {
			setConfigPath(merged, "server.ssl.letsencrypt.dns_credentials.DNSUPDATE_TSIG_FILE", value)
		}
	}
	readPath(filepath.Join(configDir, "server.yml"), false)
	dropDir := configDropInDir(configDir)
	if entries, err := os.ReadDir(dropDir); err == nil {
		var files []string
		for _, entry := range entries {
			name := entry.Name()
			ext := strings.ToLower(filepath.Ext(name))
			if entry.IsDir() || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".orig") || (ext != ".yml" && ext != ".yaml") {
				continue
			}
			files = append(files, filepath.Join(dropDir, name))
		}
		sort.Slice(files, func(i, j int) bool { return filepath.Base(files[i]) < filepath.Base(files[j]) })
		for _, path := range files {
			readPath(path, true)
		}
	}
	value, exists := getConfigPath(merged, "server.ssl.letsencrypt.dns_credentials.DNSUPDATE_TSIG_FILE")
	if !exists || value == nil || strings.TrimSpace(fmt.Sprint(value)) == "" {
		return "", nil
	}
	path, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("configured path is not a string")
	}
	return strings.TrimSpace(path), nil
}

func readDNSCredentialPathConfigFile(path string, allowContainedSymlink bool, dropDir string) (map[string]interface{}, bool) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, false
	}
	resolved := path
	if info.Mode()&os.ModeSymlink != 0 {
		if !allowContainedSymlink {
			return nil, false
		}
		resolved, err = filepath.EvalSymlinks(path)
		if err != nil {
			return nil, false
		}
		resolvedDir, dirErr := filepath.EvalSymlinks(dropDir)
		relative, relErr := filepath.Rel(resolvedDir, resolved)
		if dirErr != nil || relErr != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
			return nil, false
		}
		info, err = os.Stat(resolved)
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return nil, false
	}
	values := make(map[string]interface{})
	if yaml.Unmarshal(data, &values) != nil {
		return nil, false
	}
	return values, true
}

// ensureBackupPasswordEncryptionKey creates the shared at-rest key when a
// plaintext backup password needs migration and no key has been provisioned.
func ensureBackupPasswordEncryptionKey(merged map[string]interface{}, defaults *ServerConfig) error {
	passwordValue, ok := getConfigPath(merged, "server.backup.encryption_password")
	password, isString := passwordValue.(string)
	if !ok || !isString || password == "" || strings.HasPrefix(password, atRestCipherPrefix) {
		return nil
	}
	keyValue, _ := getConfigPath(merged, "server.security.encryption_key")
	key, _ := keyValue.(string)
	if key != "" {
		return nil
	}
	generated, err := randomSecretString(encryptionKeyBytes, true)
	if err != nil {
		return fmt.Errorf("generate encryption key for backup password: %w", err)
	}
	setConfigPath(merged, "server.security.encryption_key", generated)
	setConfigPath(merged, "server.security.encryption_key_version", 1)
	if defaults != nil {
		found := false
		for _, name := range defaults.GeneratedSecrets {
			if name == "server.security.encryption_key" {
				found = true
				break
			}
		}
		if !found {
			defaults.GeneratedSecrets = append(defaults.GeneratedSecrets, "server.security.encryption_key")
		}
	}
	return nil
}

func protectBackupEncryptionPasswordWithPersistence(merged map[string]interface{}, defaults *ServerConfig, persist bool) error {
	const passwordPath = "server.backup.encryption_password"
	value, ok := getConfigPath(merged, passwordPath)
	if !ok || value == nil {
		return nil
	}
	password, ok := value.(string)
	if !ok {
		return fmt.Errorf("%s must be a string", passwordPath)
	}
	if password == "" {
		return nil
	}
	keyValue, _ := getConfigPath(merged, "server.security.encryption_key")
	key, _ := keyValue.(string)
	securityValue, _ := getConfigPath(merged, "server.security")
	security, _ := securityValue.(map[string]interface{})
	previous, _ := security["encryption_key_previous"].(string)
	plain, err := DecryptAtRestSecret(password, key, previous)
	if err != nil {
		if strings.HasPrefix(password, atRestCipherPrefix) {
			setConfigPath(merged, passwordPath, "")
			if defaults != nil {
				defaults.Server.Backup.EncryptionPasswordUnreadable = true
			}
			return nil
		}
		return fmt.Errorf("cannot encrypt %s", passwordPath)
	}
	if strings.HasPrefix(password, atRestCipherPrefix) {
		setConfigPath(merged, passwordPath, plain)
		return nil
	}
	if !persist {
		setConfigPath(merged, passwordPath, plain)
		return nil
	}
	if key == "" {
		return fmt.Errorf("cannot encrypt %s without server.security.encryption_key", passwordPath)
	}
	sealed, err := EncryptAtRestSecret(plain, key)
	if err != nil {
		return fmt.Errorf("cannot encrypt %s", passwordPath)
	}
	configDir := paths.ConfigDir()
	secretPath := filepath.Join(configDir, "secrets.yml")
	if info, err := os.Lstat(secretPath); err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
		return fmt.Errorf("secrets.yml must be a regular file for backup password encryption")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	secrets, _ := readConfigFile(secretPath, false, false)
	if secrets == nil {
		secrets = map[string]interface{}{}
	}
	setConfigPath(secrets, sourceConfigPath(secrets, passwordPath), sealed)
	setConfigPath(secrets, sourceConfigPath(secrets, "server.security.encryption_key"), key)
	if version, found := getConfigPath(merged, "server.security.encryption_key_version"); found {
		setConfigPath(secrets, sourceConfigPath(secrets, "server.security.encryption_key_version"), version)
	}
	secretData, err := updateConfigYAML(secretPath, secrets)
	if err != nil {
		return err
	}
	if err := writeConfigAtomically(secretPath, secretData, 0600); err != nil {
		return err
	}
	setConfigPath(merged, passwordPath, plain)
	return nil
}

// protectDNSCredentials keeps DNS provider values encrypted in secrets.yml,
// while returning the decrypted map to the in-memory configuration decoder.
func protectDNSCredentials(merged map[string]interface{}) error {
	return protectDNSCredentialsWithPersistence(merged, true)
}

func protectDNSCredentialsWithPersistence(merged map[string]interface{}, persist bool) error {
	const credentialsPath = "server.ssl.letsencrypt.dns_credentials"
	value, ok := getConfigPath(merged, credentialsPath)
	if !ok || value == nil {
		return nil
	}
	credentials, ok := value.(map[string]interface{})
	if !ok {
		return fmt.Errorf("%s must be a flat map of strings", credentialsPath)
	}
	keyValue, _ := getConfigPath(merged, "server.security.encryption_key")
	key, _ := keyValue.(string)
	needsKey := false
	for name, raw := range credentials {
		if name == "DNSUPDATE_TSIG_FILE" {
			continue
		}
		credential, ok := raw.(string)
		if !ok {
			return fmt.Errorf("%s.%s must be a string", credentialsPath, name)
		}
		if strings.HasPrefix(credential, dnsCredentialCipherPrefix) && key == "" {
			return fmt.Errorf("cannot decrypt DNS credential %s without server.security.encryption_key", name)
		}
		if !strings.HasPrefix(credential, dnsCredentialCipherPrefix) && credential != "" {
			needsKey = true
		}
	}
	if key == "" && needsKey {
		if !persist {
			return fmt.Errorf("cannot persist DNS credential encryption while secrets.yml is unreadable")
		}
		generated, err := randomSecretString(encryptionKeyBytes, true)
		if err != nil {
			return fmt.Errorf("generate encryption key for DNS credentials: %w", err)
		}
		key = generated
		setConfigPath(merged, "server.security.encryption_key", key)
		setConfigPath(merged, "server.security.encryption_key_version", 1)
	}
	securityValue, _ := getConfigPath(merged, "server.security")
	security, _ := securityValue.(map[string]interface{})
	previous, _ := security["encryption_key_previous"].(string)
	for name, raw := range credentials {
		if name == "DNSUPDATE_TSIG_FILE" {
			continue
		}
		credential := raw.(string)
		plain, err := DecryptDNSCredential(credential, key, previous)
		if err != nil {
			return fmt.Errorf("cannot decrypt DNS credential %s", name)
		}
		credentials[name] = plain
	}
	if !needsKey || !persist {
		return nil
	}
	// Persist through the existing atomic, owner-only config writer. Migration
	// has already moved all credential sources into the canonical secret file.
	configDir := paths.ConfigDir()
	secretPath := filepath.Join(configDir, "secrets.yml")
	if info, err := os.Lstat(secretPath); err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
		return fmt.Errorf("secrets.yml must be a regular file for DNS credential encryption")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	secretMap, _ := readConfigFile(secretPath, false, false)
	if secretMap == nil {
		secretMap = map[string]interface{}{}
	}
	encrypted := make(map[string]interface{}, len(credentials))
	for name, raw := range credentials {
		plain := raw.(string)
		sealed, err := EncryptDNSCredential(plain, key)
		if err != nil {
			return fmt.Errorf("encrypt DNS credential %s", name)
		}
		encrypted[name] = sealed
	}
	setConfigPath(secretMap, sourceConfigPath(secretMap, credentialsPath), encrypted)
	setConfigPath(secretMap, sourceConfigPath(secretMap, "server.security.encryption_key"), key)
	if version, found := getConfigPath(merged, "server.security.encryption_key_version"); found {
		setConfigPath(secretMap, sourceConfigPath(secretMap, "server.security.encryption_key_version"), version)
	}
	secretData, err := updateConfigYAML(secretPath, secretMap)
	if err != nil {
		return err
	}
	if err := writeConfigAtomically(secretPath, secretData, 0600); err != nil {
		return err
	}
	return nil
}

// migrateConfigFiles moves hand-written credentials into secrets.yml without
// changing effective values or moving ordinary settings between files.
func migrateConfigFiles(_ map[string]interface{}, merged map[string]interface{}) (bool, error) {
	configDir := paths.ConfigDir()
	secretsPath := filepath.Join(configDir, "secrets.yml")
	secrets := map[string]interface{}{}
	if existing, ok := readConfigFile(secretsPath, false, false); ok {
		secrets = cloneConfigMap(existing)
	}
	existingSecrets := cloneConfigMap(secrets)
	sources := []string{filepath.Join(configDir, "server.yml")}
	dropDir := configDropInDir(configDir)
	if entries, err := os.ReadDir(dropDir); err == nil {
		for _, entry := range entries {
			name := entry.Name()
			ext := strings.ToLower(filepath.Ext(name))
			if entry.IsDir() || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".orig") || (ext != ".yml" && ext != ".yaml") {
				continue
			}
			sources = append(sources, filepath.Join(dropDir, name))
		}
		sort.Slice(sources[1:], func(i, j int) bool {
			return filepath.Base(sources[i+1]) < filepath.Base(sources[j+1])
		})
	}
	changed := false
	type pendingSource struct {
		path   string
		data   []byte
		backup []byte
	}
	var pending []pendingSource
	for _, path := range sources {
		values, ok := readConfigFile(path, false, filepath.Dir(path) == dropDir)
		if !ok {
			continue
		}
		fileChanged := false
		migrationPaths := make([]string, 0, len(secretConfigPaths))
		for _, secretPath := range secretConfigPaths {
			if secretPath != "server.ssl.letsencrypt.dns_credentials" {
				migrationPaths = append(migrationPaths, secretPath)
			}
		}
		if credentialValue, found := getSourceConfigPath(values, "server.ssl.letsencrypt.dns_credentials"); found {
			if credentialMap, ok := credentialValue.(map[string]interface{}); ok {
				for name := range credentialMap {
					if name != "DNSUPDATE_TSIG_FILE" {
						migrationPaths = append(migrationPaths, "server.ssl.letsencrypt.dns_credentials."+name)
					}
				}
			}
		}
		for _, role := range []string{"admin", "security", "dpo", "abuse", "general"} {
			for _, transport := range []string{"telegram", "discord", "slack", "mattermost", "pushover", "gotify", "generic"} {
				migrationPaths = append(migrationPaths,
					"server.contact."+role+".webhooks."+transport,
					"server.contact."+role+".webhooks."+transport+"_secret")
			}
		}
		for _, secretPath := range migrationPaths {
			value, found := getSourceConfigPath(values, secretPath)
			if !found || !secretValuePresent(value) {
				continue
			}
			if secretPath == "server.database.url" || secretPath == "server.cache.url" {
				text, ok := value.(string)
				if !ok || !urlHasCredentials(text) && !nativeConnectionCredential.MatchString(text) {
					continue
				}
			}
			if _, exists := getSourceConfigPath(existingSecrets, secretPath); !exists {
				if secretPath == "server.backup.encryption_password" {
					password, ok := value.(string)
					if !ok {
						return false, fmt.Errorf("%s must be a string", secretPath)
					}
					keyValue, _ := getConfigPath(merged, "server.security.encryption_key")
					key, _ := keyValue.(string)
					if !strings.HasPrefix(password, atRestCipherPrefix) {
						sealed, err := EncryptAtRestSecret(password, key)
						if err != nil {
							return false, fmt.Errorf("cannot encrypt %s", secretPath)
						}
						value = sealed
					}
					if key != "" {
						if _, exists := getConfigPath(existingSecrets, "server.security.encryption_key"); !exists {
							setConfigPath(secrets, "server.security.encryption_key", key)
						}
						version, _ := getConfigPath(merged, "server.security.encryption_key_version")
						if _, exists := getConfigPath(existingSecrets, "server.security.encryption_key_version"); !exists {
							setConfigPath(secrets, "server.security.encryption_key_version", version)
						}
					}
				}
				setConfigPath(secrets, canonicalConfigPath(secretPath), cloneConfigValue(value))
				changed = true
			}
			deleteConfigPath(values, sourceConfigPath(values, secretPath))
			fileChanged = true
		}
		if fileChanged {
			data, err := updateConfigYAML(path, values)
			if err != nil {
				return false, err
			}
			original, err := os.ReadFile(path)
			if err != nil {
				return false, fmt.Errorf("read credential source %s: %w", path, err)
			}
			pending = append(pending, pendingSource{path: path, data: data, backup: original})
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	if err := os.MkdirAll(configDir, 0700); err != nil {
		return false, err
	}
	secretData, err := updateConfigYAML(secretsPath, secrets)
	if err != nil {
		return false, err
	}
	if err := writeConfigAtomically(secretsPath, secretData, 0600); err != nil {
		return false, err
	}
	for _, source := range pending {
		backupPath := source.path + ".bak"
		if _, err := os.Lstat(backupPath); err != nil && !os.IsNotExist(err) {
			return false, fmt.Errorf("inspect credential backup %s: %w", backupPath, err)
		}
		if err := writeConfigAtomically(backupPath, source.backup, 0600); err != nil {
			return false, fmt.Errorf("back up credential source %s: %w", source.path, err)
		}
		if err := writeConfigAtomically(source.path, source.data, 0600); err != nil {
			return false, fmt.Errorf("migrate credentials in %s: %w", source.path, err)
		}
	}
	return true, nil
}

func saveConfig(cfg *ServerConfig) error {
	configDir := paths.ConfigDir()
	if err := os.MkdirAll(configDir, 0700); err != nil {
		return err
	}
	if err := os.Chmod(configDir, 0700); err != nil {
		return fmt.Errorf("set config directory mode 0700: %w", err)
	}
	desiredData, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	var desired map[string]interface{}
	if err := yaml.Unmarshal(desiredData, &desired); err != nil {
		return err
	}
	currentData, err := loadMergedConfig(defaultConfig())
	if err != nil {
		return err
	}
	var current map[string]interface{}
	if err := yaml.Unmarshal(currentData, &current); err != nil {
		return err
	}
	changes := configChanges(current, desired, "")
	oldKey, _ := getConfigPath(current, "server.security.encryption_key")
	newKey, _ := getConfigPath(desired, "server.security.encryption_key")
	if oldKey != newKey {
		if cfg.Server.Backup.EncryptionPasswordUnreadable && cfg.Server.Backup.EncryptionPassword == "" {
			return ErrBackupPasswordUnreadable
		}
		if credentialMap, ok := getConfigPath(desired, "server.ssl.letsencrypt.dns_credentials"); ok {
			if credentials, ok := credentialMap.(map[string]interface{}); ok {
				for name := range credentials {
					changes = append(changes, "server.ssl.letsencrypt.dns_credentials."+name)
				}
			}
		}
		if password, ok := getConfigPath(desired, "server.backup.encryption_password"); ok {
			if value, ok := password.(string); ok && value != "" {
				changes = append(changes, "server.backup.encryption_password")
			}
		}
	}
	files := map[string]map[string]interface{}{}
	targetFiles := map[string]bool{}
	loadForUpdate := func(path string) map[string]interface{} {
		if values, exists := files[path]; exists {
			return values
		}
		values, _ := readConfigFile(path, false, filepath.Dir(path) == configDropInDir(configDir))
		if values == nil {
			values = map[string]interface{}{}
		}
		files[path] = values
		return values
	}
	for _, keyPath := range changes {
		value, hasValue := getConfigPath(desired, keyPath)
		secret := isSecretConfigPath(keyPath, value, hasValue)
		target := filepath.Join(configDir, "server.yml")
		if secret {
			target = filepath.Join(configDir, "secrets.yml")
		} else {
			for _, sourcePath := range configSourceFiles(configDir) {
				if sourcePath == filepath.Join(configDir, "secrets.yml") {
					continue
				}
				if _, exists := getSourceConfigPath(loadForUpdate(sourcePath), keyPath); exists {
					target = sourcePath
				}
			}
		}
		targetFiles[target] = true
		if secret {
			for _, sourcePath := range configSourceFiles(configDir) {
				if sourcePath == target {
					continue
				}
				if _, existed := getSourceConfigPath(loadForUpdate(sourcePath), keyPath); existed {
					deleteConfigPath(files[sourcePath], sourceConfigPath(files[sourcePath], keyPath))
				}
			}
		}
		values := loadForUpdate(target)
		if hasValue {
			if keyPath == "server.backup.encryption_password" {
				password, ok := value.(string)
				if !ok {
					return fmt.Errorf("%s must be a string", keyPath)
				}
				keyValue, _ := getConfigPath(desired, "server.security.encryption_key")
				key, _ := keyValue.(string)
				sealed, err := EncryptAtRestSecret(password, key)
				if err != nil {
					return fmt.Errorf("cannot encrypt %s", keyPath)
				}
				value = sealed
			}
			if secret && strings.HasPrefix(keyPath, "server.ssl.letsencrypt.dns_credentials.") {
				credential, ok := value.(string)
				if !ok {
					return fmt.Errorf("%s must be a string", keyPath)
				}
				keyValue, _ := getConfigPath(desired, "server.security.encryption_key")
				key, _ := keyValue.(string)
				sealed, err := EncryptDNSCredential(credential, key)
				if err != nil {
					return fmt.Errorf("encrypt DNS credential %s", strings.TrimPrefix(keyPath, "server.ssl.letsencrypt.dns_credentials."))
				}
				value = sealed
			}
			setConfigPath(values, sourceConfigPath(values, keyPath), value)
		} else {
			deleteConfigPath(values, sourceConfigPath(values, keyPath))
		}
	}
	pathsToWrite := make([]string, 0, len(files))
	for path := range files {
		pathsToWrite = append(pathsToWrite, path)
	}
	sort.Strings(pathsToWrite)
	write := func(path string) error {
		values := files[path]
		if filepath.Dir(path) == configDropInDir(configDir) {
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return err
			}
			if err := os.Chmod(filepath.Dir(path), 0700); err != nil {
				return err
			}
		}
		data, err := updateConfigYAML(path, values)
		if err != nil {
			return err
		}
		if path == filepath.Join(configDir, "server.yml") {
			if _, statErr := os.Lstat(path); os.IsNotExist(statErr) {
				data = append([]byte("# Base configuration. Files in server.d/ override it, credentials are in secrets.yml; see docs/configuration.md.\n\n"), data...)
			}
		}
		if err := writeConfigAtomically(path, data, 0600); err != nil {
			return err
		}
		return nil
	}
	for _, priority := range []bool{true, false} {
		for _, path := range pathsToWrite {
			if targetFiles[path] != priority {
				continue
			}
			if err := write(path); err != nil {
				return err
			}
		}
	}
	serverPath := filepath.Join(configDir, "server.yml")
	if _, err := os.Stat(serverPath); os.IsNotExist(err) {
		if err := writeConfigAtomically(serverPath, []byte("# Base configuration. Files in server.d/ override it, credentials are in secrets.yml; see docs/configuration.md.\n\n{}\n"), 0600); err != nil {
			return err
		}
	}
	return nil
}

func updateConfigYAML(path string, values map[string]interface{}) ([]byte, error) {
	original, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return yaml.Marshal(values)
	}
	if err != nil {
		return nil, err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(original, &document); err != nil || len(document.Content) == 0 {
		return yaml.Marshal(values)
	}
	var originalValues map[string]interface{}
	if err := yaml.Unmarshal(original, &originalValues); err != nil {
		return nil, err
	}
	changes := configChanges(originalValues, values, "")
	sort.Strings(changes)
	for _, keyPath := range changes {
		value, exists := getConfigPath(values, keyPath)
		if exists {
			if err := setYAMLNodePath(document.Content[0], strings.Split(keyPath, "."), value); err != nil {
				return nil, err
			}
		} else {
			deleteYAMLNodePath(document.Content[0], strings.Split(keyPath, "."))
		}
	}
	return yaml.Marshal(&document)
}

func setYAMLNodePath(node *yaml.Node, parts []string, value interface{}) error {
	if len(parts) == 0 {
		return nil
	}
	if node.Kind != yaml.MappingNode {
		node.Kind = yaml.MappingNode
		node.Tag = "!!map"
		node.Content = nil
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value != parts[0] {
			continue
		}
		if len(parts) == 1 {
			replacement, err := yamlValueNode(value)
			if err != nil {
				return err
			}
			replacement.HeadComment = node.Content[index+1].HeadComment
			replacement.LineComment = node.Content[index+1].LineComment
			replacement.FootComment = node.Content[index+1].FootComment
			node.Content[index+1] = replacement
			return nil
		}
		return setYAMLNodePath(node.Content[index+1], parts[1:], value)
	}
	key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: parts[0]}
	child := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if len(parts) == 1 {
		var err error
		child, err = yamlValueNode(value)
		if err != nil {
			return err
		}
	} else if err := setYAMLNodePath(child, parts[1:], value); err != nil {
		return err
	}
	node.Content = append(node.Content, key, child)
	return nil
}

func deleteYAMLNodePath(node *yaml.Node, parts []string) {
	if node.Kind != yaml.MappingNode || len(parts) == 0 {
		return
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value != parts[0] {
			continue
		}
		if len(parts) == 1 {
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
		} else {
			deleteYAMLNodePath(node.Content[index+1], parts[1:])
		}
		return
	}
}

func yamlValueNode(value interface{}) (*yaml.Node, error) {
	data, err := yaml.Marshal(value)
	if err != nil {
		return nil, err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	if len(document.Content) == 0 {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
	}
	return document.Content[0], nil
}

func configChanges(old, current map[string]interface{}, prefix string) []string {
	keys := make(map[string]struct{}, len(old)+len(current))
	for key := range old {
		keys[key] = struct{}{}
	}
	for key := range current {
		keys[key] = struct{}{}
	}
	var changes []string
	for key := range keys {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		oldValue, oldOK := old[key]
		newValue, newOK := current[key]
		oldMap, oldIsMap := oldValue.(map[string]interface{})
		newMap, newIsMap := newValue.(map[string]interface{})
		if oldIsMap || newIsMap {
			if !oldIsMap {
				oldMap = map[string]interface{}{}
			}
			if !newIsMap {
				newMap = map[string]interface{}{}
			}
			changes = append(changes, configChanges(oldMap, newMap, path)...)
			continue
		}
		if oldOK != newOK || !configValuesEqual(oldValue, newValue) {
			changes = append(changes, path)
		}
	}
	return changes
}

func configValuesEqual(a, b interface{}) bool {
	left, errLeft := yaml.Marshal(a)
	right, errRight := yaml.Marshal(b)
	return errLeft == nil && errRight == nil && string(left) == string(right)
}

func configSourceFiles(configDir string) []string {
	files := []string{filepath.Join(configDir, "server.yml")}
	dir := configDropInDir(configDir)
	entries, err := os.ReadDir(dir)
	if err == nil {
		for _, entry := range entries {
			name := entry.Name()
			ext := strings.ToLower(filepath.Ext(name))
			if entry.IsDir() || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".orig") || (ext != ".yml" && ext != ".yaml") {
				continue
			}
			files = append(files, filepath.Join(dir, name))
		}
	}
	files = append(files, filepath.Join(configDir, "secrets.yml"))
	return files
}

func isSecretConfigPath(path string, value interface{}, exists bool) bool {
	if path == "server.ssl.letsencrypt.dns_credentials.DNSUPDATE_TSIG_FILE" {
		return false
	}
	if path == "server.metrics.loki.token.push" || path == "server.metrics.loki.username" || path == "server.metrics.loki.password" {
		return true
	}
	if strings.HasPrefix(path, "server.ssl.letsencrypt.dns_credentials.") {
		return true
	}
	if strings.HasPrefix(path, "server.contact.") {
		parts := strings.Split(path, ".")
		if len(parts) >= 4 && (strings.HasPrefix(parts[len(parts)-1], "webhooks_") ||
			len(parts) == 5 && parts[3] == "webhooks" && parts[4] != "") {
			return true
		}
	}
	for _, secretPath := range secretConfigPaths {
		if path == secretPath && path != "server.database.url" && path != "server.cache.url" {
			return true
		}
	}
	if (path == "server.database.url" || path == "server.cache.url") && exists {
		text, ok := value.(string)
		return ok && (urlHasCredentials(text) || nativeConnectionCredential.MatchString(text))
	}
	return false
}

func urlHasCredentials(value string) bool {
	parsed, err := url.Parse(value)
	if err != nil {
		return false
	}
	if parsed.User != nil {
		return true
	}
	query := parsed.Query()
	for key := range query {
		switch strings.ToLower(key) {
		case "password", "pwd", "token", "authtoken":
			return true
		}
	}
	return false
}

func secretValuePresent(value interface{}) bool {
	if value == nil {
		return false
	}
	if text, ok := value.(string); ok {
		return text != ""
	}
	return true
}

func getConfigPath(root map[string]interface{}, path string) (interface{}, bool) {
	parts := strings.Split(path, ".")
	var current interface{} = root
	for _, part := range parts {
		child, ok := current.(map[string]interface{})
		if !ok {
			return nil, false
		}
		current, ok = child[part]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func deleteConfigPath(root map[string]interface{}, path string) (interface{}, bool) {
	parts := strings.Split(path, ".")
	current := root
	for _, part := range parts[:len(parts)-1] {
		child, ok := current[part].(map[string]interface{})
		if !ok {
			return nil, false
		}
		current = child
	}
	value, ok := current[parts[len(parts)-1]]
	delete(current, parts[len(parts)-1])
	return value, ok
}

func setConfigPath(root map[string]interface{}, path string, value interface{}) {
	parts := strings.Split(path, ".")
	current := root
	for _, part := range parts[:len(parts)-1] {
		child, ok := current[part].(map[string]interface{})
		if !ok {
			child = make(map[string]interface{})
			current[part] = child
		}
		current = child
	}
	current[parts[len(parts)-1]] = cloneConfigValue(value)
}

func writeConfigAtomically(path string, data []byte, mode os.FileMode) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".config-*.tmp")
	if err != nil {
		return reportConfigWriteFailure(err)
	}
	tmp := file.Name()
	defer func() {
		if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
			log.Printf("Warning: failed to remove temporary config file %s: %v", filepath.Base(tmp), err)
		}
	}()
	if err := file.Chmod(mode); err != nil {
		return reportConfigWriteFailure(errors.Join(err, file.Close()))
	}
	if _, err := file.Write(data); err != nil {
		return reportConfigWriteFailure(errors.Join(err, file.Close()))
	}
	if err := file.Sync(); err != nil {
		return reportConfigWriteFailure(errors.Join(err, file.Close()))
	}
	if err := file.Close(); err != nil {
		return reportConfigWriteFailure(err)
	}
	return reportConfigWriteFailure(atomicConfigReplace(tmp, path))
}

func reportConfigWriteFailure(err error) error {
	if err != nil {
		critical.ReportWriteFailure("file_write")
	}
	return err
}

func prepareDropInDirectory(dir string) error {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		info, err = os.Stat(dir)
		if err != nil {
			return fmt.Errorf("resolve drop-in directory symlink: %w", err)
		}
	}
	if !info.IsDir() {
		return fmt.Errorf("path is not a directory")
	}
	if info.Mode().Perm() != 0700 {
		if err := os.Chmod(dir, 0700); err != nil {
			return fmt.Errorf("set directory mode 0700: %w", err)
		}
	}
	return nil
}

func readConfigFile(path string, required, allowContainedSymlink bool) (map[string]interface{}, bool) {
	secretsFile := filepath.Clean(path) == filepath.Join(paths.ConfigDir(), "secrets.yml")
	markSecretsUnreadable := func() {
		if secretsFile {
			health.SetDegradedReasonSource("secrets_unreadable", "secrets_file", true)
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) && secretsFile {
			health.SetDegradedReasonSource("secrets_unreadable", "secrets_file", false)
		} else if !os.IsNotExist(err) {
			markSecretsUnreadable()
		}
		if !os.IsNotExist(err) && required {
			log.Printf("Warning: cannot stat config file %s: %v", path, err)
		}
		return nil, false
	}
	resolved := path
	if info.Mode()&os.ModeSymlink != 0 {
		if !allowContainedSymlink {
			markSecretsUnreadable()
			log.Printf("Warning: ignoring config symlink %s: symlinks are not allowed here", filepath.Base(path))
			return nil, false
		}
		resolved, err = filepath.EvalSymlinks(path)
		if err != nil {
			markSecretsUnreadable()
			log.Printf("Warning: ignoring config file %s: %v", filepath.Base(path), err)
			return nil, false
		}
		resolvedDir, dirErr := filepath.EvalSymlinks(filepath.Dir(path))
		relative, relErr := filepath.Rel(resolvedDir, resolved)
		if dirErr != nil || relErr != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
			markSecretsUnreadable()
			log.Printf("Warning: ignoring config symlink %s: target must stay inside server.d", filepath.Base(path))
			return nil, false
		}
		info, err = os.Stat(resolved)
	}
	if err != nil || !info.Mode().IsRegular() {
		markSecretsUnreadable()
		log.Printf("Warning: ignoring config file %s: not a regular file", filepath.Base(path))
		return nil, false
	}
	if info.Mode().Perm() != 0600 {
		if err := os.Chmod(resolved, 0600); err != nil {
			markSecretsUnreadable()
			log.Printf("Warning: ignoring config file %s: cannot set mode 0600: %v", filepath.Base(path), err)
			return nil, false
		}
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		markSecretsUnreadable()
		log.Printf("Warning: ignoring config file %s: %v", filepath.Base(path), err)
		return nil, false
	}
	values := make(map[string]interface{})
	if err := yaml.Unmarshal(data, &values); err != nil {
		markSecretsUnreadable()
		configFileCacheMu.Lock()
		cached, ok := lastGoodConfigFiles[path]
		configFileCacheMu.Unlock()
		if ok {
			log.Printf("ERROR: config file %s cannot be parsed; retaining last good values: %v", filepath.Base(path), err)
			return cloneConfigMap(cached), true
		}
		log.Printf("ERROR: ignoring config file %s because it cannot be parsed: %v", filepath.Base(path), err)
		return nil, false
	}
	if secretsFile {
		health.SetDegradedReasonSource("secrets_unreadable", "secrets_file", false)
	}
	configFileCacheMu.Lock()
	lastGoodConfigFiles[path] = cloneConfigMap(values)
	configFileCacheMu.Unlock()
	return values, true
}

func mergeConfigMap(base, defaults, overlay map[string]interface{}) map[string]interface{} {
	result := cloneConfigMap(base)
	for key, value := range overlay {
		if value == nil {
			if defaultValue, ok := defaults[key]; ok {
				result[key] = cloneConfigValue(defaultValue)
			} else {
				delete(result, key)
			}
			continue
		}
		overlayMap, isMap := value.(map[string]interface{})
		if !isMap {
			result[key] = cloneConfigValue(value)
			continue
		}
		baseChild, _ := result[key].(map[string]interface{})
		defaultChild, _ := defaults[key].(map[string]interface{})
		result[key] = mergeConfigMap(baseChild, defaultChild, overlayMap)
	}
	return result
}

// unmarshalConfigResilient applies valid values individually when a single
// invalid YAML type would otherwise reject the merged configuration.
func unmarshalConfigResilient(data []byte, cfg *ServerConfig) error {
	var merged map[string]interface{}
	if err := yaml.Unmarshal(data, &merged); err != nil {
		return err
	}
	defaultsData, err := yaml.Marshal(defaultConfig())
	if err != nil {
		return err
	}
	var defaults map[string]interface{}
	if err := yaml.Unmarshal(defaultsData, &defaults); err != nil {
		return err
	}
	normalizeBooleanConfigValues(merged, defaults, "")
	data, err = yaml.Marshal(merged)
	if err != nil {
		return err
	}
	if err := yaml.Unmarshal(data, cfg); err == nil {
		return nil
	}
	paths := make([]string, 0)
	collectConfigLeaves(merged, "", &paths)
	sort.Strings(paths)
	candidate := cloneConfigMap(defaults)
	for _, keyPath := range paths {
		value, ok := getConfigPath(merged, keyPath)
		if !ok {
			continue
		}
		trialMap := cloneConfigMap(candidate)
		setConfigPath(trialMap, keyPath, value)
		trialData, err := yaml.Marshal(trialMap)
		if err != nil {
			return err
		}
		trial := defaultConfig()
		if err := yaml.Unmarshal(trialData, trial); err != nil {
			logConfigWarning(fmt.Sprintf("%s is invalid; using its default", keyPath))
			continue
		}
		candidate = trialMap
	}
	finalData, err := yaml.Marshal(candidate)
	if err != nil {
		return err
	}
	return yaml.Unmarshal(finalData, cfg)
}

// normalizeBooleanConfigValues converts the project's flexible boolean
// vocabulary before typed YAML decoding. Invalid booleans fall back to the
// matching built-in default without masking invalid values of other types.
func normalizeBooleanConfigValues(values, defaults map[string]interface{}, prefix string) {
	for key, value := range values {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		defaultValue, hasDefault := defaults[key]
		if defaultBool, isBoolean := defaultValue.(bool); hasDefault && isBoolean {
			switch typed := value.(type) {
			case bool:
				continue
			case string:
				values[key] = ParseBoolOrDefault(path, typed, defaultBool)
			default:
				values[key] = ParseBoolOrDefault(path, fmt.Sprint(typed), defaultBool)
			}
			continue
		}
		valueMap, isMap := value.(map[string]interface{})
		if !isMap {
			continue
		}
		defaultMap, _ := defaultValue.(map[string]interface{})
		normalizeBooleanConfigValues(valueMap, defaultMap, path)
	}
}

func collectConfigLeaves(values map[string]interface{}, prefix string, result *[]string) {
	for key, value := range values {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		if nested, ok := value.(map[string]interface{}); ok && len(nested) > 0 {
			collectConfigLeaves(nested, path, result)
			continue
		}
		*result = append(*result, path)
	}
}

func cloneConfigMap(value map[string]interface{}) map[string]interface{} {
	copy := make(map[string]interface{}, len(value))
	for key, item := range value {
		copy[key] = cloneConfigValue(item)
	}
	return copy
}

func cloneConfigValue(value interface{}) interface{} {
	switch item := value.(type) {
	case map[string]interface{}:
		return cloneConfigMap(item)
	case []interface{}:
		copy := make([]interface{}, len(item))
		for i := range item {
			copy[i] = cloneConfigValue(item[i])
		}
		return copy
	default:
		return value
	}
}
