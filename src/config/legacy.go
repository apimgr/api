package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/api/src/health"
	legodns "github.com/go-acme/lego/v5/providers/dns"
	"gopkg.in/yaml.v3"
)

var legacyConfigWarning sync.Once
var legacyDNSConflictMu sync.Mutex
var legacyDNSConflictsLogged = map[string]bool{}
var legacyUnknownWarningMu sync.Mutex
var legacyUnknownWarnings = map[string]bool{}
var legacyDNSProviderEnvironmentMu sync.Mutex
var legacyDNSProviderEnvironmentName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

var legacySectionNames = map[string]string{
	"database":        "db",
	"email":           "notify",
	"logging":         "log",
	"logs":            "log",
	"notifications":   "notify",
	"orgs":            "org",
	"pages":           "page",
	"rate_limit":      "limit",
	"limits":          "limit",
	"schedule":        "scheduler",
	"tokens":          "token",
	"trusted_proxies": "proxy",
	"users":           "user",
}

var identityConfigKeys = map[string]bool{
	"address": true, "api_version": true, "baseurl": true, "daemonize": true, "pid": true,
	"fqdn": true, "mode": true, "port": true, "token": true,
}

func migrateLegacyConfigLayout(configDir string) {
	health.SetDegradedReasonSource("config_conflict", "legacy_dns_alias", false)
	health.SetDegradedReasonSource("config_conflict", "legacy_dns_provider", false)
	health.SetDegradedReasonSource("config_migration_failed", "legacy_dns_provider", false)
	health.SetDegradedReasonSource("config_migration_failed", "legacy_dns_credentials", false)
	legacyDNSConflictMu.Lock()
	legacyDNSConflictsLogged = map[string]bool{}
	legacyDNSConflictMu.Unlock()
	legacyUnknownWarningMu.Lock()
	legacyUnknownWarnings = map[string]bool{}
	legacyUnknownWarningMu.Unlock()
	paths := []string{filepath.Join(configDir, "server.yml")}
	dropDir := configDropInDir(configDir)
	entries, err := os.ReadDir(dropDir)
	if err == nil {
		for _, entry := range entries {
			name := entry.Name()
			ext := strings.ToLower(filepath.Ext(name))
			if entry.IsDir() || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".orig") || (ext != ".yml" && ext != ".yaml") {
				continue
			}
			paths = append(paths, filepath.Join(dropDir, name))
		}
	}
	sort.Strings(paths)
	for _, path := range paths {
		migrateLegacyConfigFile(path, configDir)
	}
}

// ImportLegacyAppSecrets imports legacy database secrets before removing them
// from their configuration files. The callback must preserve existing rows.
func ImportLegacyAppSecrets(configDir string, importSecret func(name, value string) error) error {
	if importSecret == nil {
		return errors.New("legacy app secret importer is required")
	}
	files := []string{filepath.Join(configDir, "server.yml")}
	dropDir := configDropInDir(configDir)
	if entries, err := os.ReadDir(dropDir); err == nil {
		for _, entry := range entries {
			name := entry.Name()
			ext := strings.ToLower(filepath.Ext(name))
			if entry.IsDir() || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".orig") || (ext != ".yml" && ext != ".yaml") {
				continue
			}
			files = append(files, filepath.Join(dropDir, name))
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("list legacy config drop-ins: %w", err)
	}
	for index := len(files) - 1; index >= 0; index-- {
		if err := importLegacyAppSecretsFromFile(files[index], importSecret); err != nil {
			return err
		}
	}
	return nil
}

func importLegacyAppSecretsFromFile(path string, importSecret func(name, value string) error) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) || err == nil && !info.Mode().IsRegular() {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect legacy config file %s: %w", filepath.Base(path), err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read legacy config file %s: %w", filepath.Base(path), err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(original, &document); err != nil || len(document.Content) == 0 {
		return nil
	}
	root := document.Content[0]
	security := mappingValue(root, "security")
	if security == nil {
		security = mappingValue(mappingValue(root, "server"), "security")
	}
	if security == nil || security.Kind != yaml.MappingNode {
		return nil
	}
	keys := []struct{ legacy, canonical string }{
		{"installation_secret", "installation_secret"},
		{"installation_secret_previous", "installation_secret_previous"},
		{"installation_secret_previous_expires", "installation_secret_previous_until"},
		{"encryption_key_previous", "encryption_key_previous"},
		{"encryption_key_previous_expires", "encryption_key_previous_until"},
	}
	changed := false
	for _, key := range keys {
		value := mappingValue(security, key.legacy)
		if value == nil {
			continue
		}
		if value.Kind != yaml.ScalarNode || value.Tag != "!!str" && value.Tag != "!!timestamp" {
			return fmt.Errorf("legacy app secret %s in %s is not a string", key.legacy, filepath.Base(path))
		}
		if err := importSecret(key.canonical, value.Value); err != nil {
			return fmt.Errorf("import legacy app secret %s from %s: %w", key.canonical, filepath.Base(path), err)
		}
		removeYAMLMappingValue(security, key.legacy)
		changed = true
	}
	if !changed {
		return nil
	}
	if len(security.Content) == 0 {
		if mappingValue(root, "security") == security {
			removeYAMLMappingValue(root, "security")
		} else if server := mappingValue(root, "server"); server != nil {
			removeYAMLMappingValue(server, "security")
		}
	}
	data, err := yaml.Marshal(&document)
	if err != nil {
		return fmt.Errorf("encode migrated app secrets in %s: %w", filepath.Base(path), err)
	}
	if err := writeConfigAtomically(path+".bak", original, 0600); err != nil {
		return fmt.Errorf("back up legacy app secrets in %s: %w", filepath.Base(path), err)
	}
	if err := writeConfigAtomically(path, data, 0600); err != nil {
		return fmt.Errorf("remove imported app secrets from %s: %w", filepath.Base(path), err)
	}
	return nil
}

func migrateLegacyConfigFile(path string, configDirs ...string) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	if info.Mode().Perm() != 0600 {
		if err := os.Chmod(path, 0600); err != nil {
			legacyConfigWarning.Do(func() {
				log.Printf("Warning: cannot set private mode for legacy config file %s; migration skipped", filepath.Base(path))
			})
			return
		}
	}
	original, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var document yaml.Node
	if err := yaml.Unmarshal(original, &document); err != nil || len(document.Content) == 0 {
		return
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return
	}
	dnsAliasConflict := hasLegacyDNSCredentialAliasConflict(root)
	dnsMigrationInput := dnsAliasConflict || hasLegacyDNSMigrationInput(root)
	changed := migrateLegacyServerNode(root)
	changed = migrateLegacyTopLevelNode(root) || changed
	configDir := filepath.Dir(path)
	if len(configDirs) > 0 && configDirs[0] != "" {
		configDir = configDirs[0]
	}
	changed = migrateLegacyDNSConfig(root, configDir) || changed
	if !changed {
		if dnsMigrationInput {
			backupPath := path + ".bak"
			backupInfo, statErr := os.Lstat(backupPath)
			writeBackup := os.IsNotExist(statErr)
			if statErr == nil && backupInfo.Mode().IsRegular() {
				backup, readErr := os.ReadFile(backupPath)
				writeBackup = readErr == nil && !bytes.Equal(backup, original)
			} else if statErr != nil && !os.IsNotExist(statErr) || statErr == nil && !backupInfo.Mode().IsRegular() {
				legacyConfigWarning.Do(func() {
					log.Printf("Warning: cannot inspect backup for legacy DNS migration in %s", filepath.Base(path))
				})
			}
			if writeBackup {
				if err := writeConfigAtomically(backupPath, original, 0600); err != nil {
					legacyConfigWarning.Do(func() {
						log.Printf("Warning: cannot back up legacy DNS migration in %s", filepath.Base(path))
					})
				}
			}
		}
		return
	}
	data, err := yaml.Marshal(&document)
	if err != nil {
		return
	}
	if err := writeConfigAtomically(path+".bak", original, 0600); err != nil {
		legacyConfigWarning.Do(func() {
			log.Printf("Warning: cannot back up legacy config file %s; legacy keys remain active", filepath.Base(path))
		})
		return
	}
	if err := writeConfigAtomically(path, data, 0600); err != nil {
		legacyConfigWarning.Do(func() {
			log.Printf("Warning: cannot migrate legacy config file %s; legacy keys remain active", filepath.Base(path))
		})
	}
}

func migrateLegacyTopLevelNode(root *yaml.Node) bool {
	changed := false
	for _, migrate := range []func(*yaml.Node) bool{
		migrateLegacyWebNode, migrateLegacyDatabaseNode, migrateLegacyMetricsNode,
		migrateLegacySchedulerNode, migrateLegacyNotificationFlags, migrateLegacyDNSCredentialAliases,
		migrateLegacyObsoleteKeys,
	} {
		if migrate(root) {
			changed = true
		}
	}
	return changed
}

func migrateLegacyDNSConfig(root *yaml.Node, configDir string) bool {
	ssl := mappingValue(root, "ssl")
	if ssl == nil {
		ssl = mappingValue(mappingValue(root, "server"), "ssl")
	}
	dns01 := mappingValue(ssl, "dns01")
	letsencrypt := mappingValue(ssl, "letsencrypt")
	if letsencrypt == nil {
		return false
	}
	changed := false
	canonical := mappingValue(letsencrypt, "dns_provider")
	providerAliases := []*yaml.Node{mappingValue(dns01, "provider"), mappingValue(letsencrypt, "provider")}
	if providerAliases[0] != nil && providerAliases[1] != nil && canonical == nil && !sameLegacyDNSCredential(providerAliases[0], providerAliases[1]) {
		health.SetDegradedReasonSource("config_conflict", "legacy_dns_provider", true)
		log.Printf("ERROR: conflicting legacy DNS provider aliases; migration skipped")
		providerAliases = nil
	}
	if providerAliases != nil {
		for _, alias := range providerAliases {
			if alias == nil {
				continue
			}
			if alias.Kind != yaml.ScalarNode || alias.Tag != "!!str" || strings.TrimSpace(alias.Value) == "" {
				health.SetDegradedReasonSource("config_migration_failed", "legacy_dns_provider", true)
				log.Printf("ERROR: invalid legacy DNS provider alias; migration skipped")
				return changed
			}
			if !legacyDNSProviderKnown(alias.Value) {
				health.SetDegradedReasonSource("config_migration_failed", "legacy_dns_provider", true)
				log.Printf("ERROR: unsupported legacy DNS provider; migration skipped")
				return changed
			}
			if canonical == nil {
				clone := *alias
				clone.Value = strings.ToLower(strings.TrimSpace(alias.Value))
				letsencrypt.Content = append(letsencrypt.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "dns_provider"}, &clone)
				canonical = &clone
			}
		}
		if dns01 != nil && removeYAMLMappingValue(dns01, "provider") != nil {
			changed = true
		}
		if removeYAMLMappingValue(letsencrypt, "provider") != nil {
			changed = true
		}
	}
	if canonical != nil && canonical.Kind == yaml.ScalarNode && canonical.Tag == "!!str" && !legacyDNSProviderKnown(canonical.Value) {
		health.SetDegradedReasonSource("config_migration_failed", "legacy_dns_provider", true)
	}
	for _, source := range []*yaml.Node{dns01, letsencrypt} {
		legacy := mappingValue(source, "credentials_encrypted")
		if legacy == nil {
			continue
		}
		if canonical == nil || canonical.Kind != yaml.ScalarNode || canonical.Tag != "!!str" || !legacyDNSProviderKnown(canonical.Value) {
			health.SetDegradedReasonSource("config_migration_failed", "legacy_dns_credentials", true)
			log.Printf("ERROR: encrypted legacy DNS credentials have no valid provider; value preserved")
			continue
		}
		key := legacyEncryptionKey(root)
		if key == "" {
			key = legacySecretsEncryptionKey(configDir, "server.security.encryption_key")
		}
		if legacy.Kind != yaml.ScalarNode || legacy.Tag != "!!str" || key == "" {
			health.SetDegradedReasonSource("config_migration_failed", "legacy_dns_credentials", true)
			log.Printf("ERROR: encrypted legacy DNS credentials cannot be validated; value preserved")
			continue
		}
		plain, err := DecryptAtRestSecret(legacy.Value, key, legacyPreviousEncryptionKey(root))
		var credentials map[string]string
		if err == nil {
			err = json.Unmarshal([]byte(plain), &credentials)
		}
		if err == nil && len(credentials) == 0 {
			err = errors.New("empty credentials")
		}
		destination := mappingValue(letsencrypt, "dns_credentials")
		if err == nil && destination != nil && destination.Kind != yaml.MappingNode {
			err = errors.New("invalid destination")
		}
		if err == nil {
			for name := range credentials {
				if name == "" || mappingValue(destination, name) != nil {
					err = errors.New("credential collision")
					break
				}
			}
		}
		if err == nil && !legacyValidateDNSProvider(canonical.Value, credentials) {
			err = errors.New("provider validation failed")
		}
		encryptedCredentials := make(map[string]string, len(credentials))
		if err == nil {
			for name, value := range credentials {
				sealed, sealErr := EncryptDNSCredential(value, key)
				if sealErr != nil {
					err = errors.New("credential encryption failed")
					break
				}
				encryptedCredentials[name] = sealed
			}
		}
		if err != nil {
			health.SetDegradedReasonSource("config_migration_failed", "legacy_dns_credentials", true)
			log.Printf("ERROR: encrypted legacy DNS credentials failed validation; value preserved")
			continue
		}
		if destination == nil {
			destination = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			letsencrypt.Content = append(letsencrypt.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "dns_credentials"}, destination)
		}
		for name, value := range encryptedCredentials {
			destination.Content = append(destination.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value})
		}
		removeYAMLMappingValue(source, "credentials_encrypted")
		changed = true
	}
	return changed
}

func legacyEncryptionKey(root *yaml.Node) string {
	security := mappingValue(root, "security")
	if security == nil {
		security = mappingValue(mappingValue(root, "server"), "security")
	}
	value := mappingValue(security, "encryption_key")
	if value != nil && value.Kind == yaml.ScalarNode {
		return value.Value
	}
	return ""
}

func legacyPreviousEncryptionKey(root *yaml.Node) string {
	security := mappingValue(root, "security")
	if security == nil {
		security = mappingValue(mappingValue(root, "server"), "security")
	}
	value := mappingValue(security, "encryption_key_previous")
	if value != nil && value.Kind == yaml.ScalarNode {
		return value.Value
	}
	return ""
}

func legacyDNSProviderKnown(provider string) bool {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "rfc2136" {
		return true
	}
	for _, name := range legodns.GetProviderCodes() {
		if provider == name {
			return true
		}
	}
	return false
}

func legacyValidateDNSProvider(provider string, credentials map[string]string) bool {
	if !legacyDNSProviderKnown(provider) {
		return false
	}
	for name := range credentials {
		if !legacyDNSProviderEnvironmentName.MatchString(name) {
			return false
		}
	}
	legacyDNSProviderEnvironmentMu.Lock()
	defer legacyDNSProviderEnvironmentMu.Unlock()
	previous := make(map[string]struct {
		value  string
		exists bool
	}, len(credentials))
	for name, value := range credentials {
		oldValue, exists := os.LookupEnv(name)
		previous[name] = struct {
			value  string
			exists bool
		}{value: oldValue, exists: exists}
		if err := os.Setenv(name, value); err != nil {
			restoreLegacyDNSProviderEnvironment(previous)
			return false
		}
	}
	defer restoreLegacyDNSProviderEnvironment(previous)
	_, err := legodns.NewDNSChallengeProviderByName(strings.ToLower(strings.TrimSpace(provider)))
	return err == nil
}

func restoreLegacyDNSProviderEnvironment(values map[string]struct {
	value  string
	exists bool
}) {
	for name, previous := range values {
		if previous.exists {
			_ = os.Setenv(name, previous.value)
		} else {
			_ = os.Unsetenv(name)
		}
	}
}

func hasLegacyDNSMigrationInput(root *yaml.Node) bool {
	ssl := mappingValue(root, "ssl")
	if ssl == nil {
		ssl = mappingValue(mappingValue(root, "server"), "ssl")
	}
	for _, source := range []*yaml.Node{mappingValue(ssl, "dns01"), mappingValue(ssl, "letsencrypt")} {
		if mappingValue(source, "provider") != nil || mappingValue(source, "credentials_encrypted") != nil {
			return true
		}
	}
	return false
}

func legacySecretsEncryptionKey(configDir, keyPath string) string {
	values, ok := readConfigFile(filepath.Join(configDir, "secrets.yml"), false, false)
	if !ok {
		return ""
	}
	value, _ := getConfigPath(canonicalConfigMap(values), keyPath)
	key, _ := value.(string)
	return key
}

func migrateLegacyServerNode(root *yaml.Node) bool {
	server := mappingValue(root, "server")
	if server == nil || server.Kind != yaml.MappingNode {
		return false
	}
	changed := false
	for index := 0; index+1 < len(server.Content); {
		key := server.Content[index]
		if key.Kind != yaml.ScalarNode {
			index += 2
			continue
		}
		name := key.Value
		if name == "pidfile" {
			if mappingValue(server, "pid") != nil {
				server.Content = append(server.Content[:index], server.Content[index+2:]...)
			} else {
				key.Value = "pid"
				index += 2
			}
			changed = true
			continue
		}
		if name == "https_port" {
			migrateLegacyHTTPSPort(server, server.Content[index+1])
			server.Content = append(server.Content[:index], server.Content[index+2:]...)
			changed = true
			continue
		}
		if name == "maintenance_mode" || name == "secret_key" {
			server.Content = append(server.Content[:index], server.Content[index+2:]...)
			changed = true
			continue
		}
		if name == "title" || name == "description" {
			value := server.Content[index+1]
			server.Content = append(server.Content[:index], server.Content[index+2:]...)
			moveYAMLNode(root, []string{"branding", name}, key, value)
			changed = true
			continue
		}
		if name == "admin" {
			migrateLegacyAdmin(root, key, server.Content[index+1])
			server.Content = append(server.Content[:index], server.Content[index+2:]...)
			changed = true
			continue
		}
		if identityConfigKeys[name] {
			index += 2
			continue
		}
		section, known := legacySectionNames[name]
		if !known {
			if _, known = canonicalConfigSections[name]; known {
				section = name
			} else {
				switch name {
				case "web", "data", "output", "debug", "cli", "csrf", "cors":
					section = name
					known = true
				}
			}
		}
		if !known {
			warnLegacyUnknownKey("server." + name)
			index += 2
			continue
		}
		value := server.Content[index+1]
		switch name {
		case "email":
			value = migrateLegacyEmailNode(value, true)
		case "notifications":
			value = migrateLegacyEmailNode(value, false)
		case "logging", "logs":
			normalizeLegacyLogNode(root, value)
		case "schedule":
			normalizeLegacyScheduleNode(value)
		case "security":
			value = migrateLegacyServerSecurity(root, value)
		case "branding":
			migrateLegacyBranding(root, value)
		case "seo":
			migrateLegacySEO(root, value)
		case "pages":
			migrateLegacyPageContent(root, value)
		}
		normalizeLegacyTailRule(value, []string{section})
		destination := []string{section}
		switch name {
		case "csrf":
			destination = []string{"web", "csrf"}
		case "cors":
			destination = []string{"web", "cors"}
		}
		server.Content = append(server.Content[:index], server.Content[index+2:]...)
		moveYAMLNode(root, destination, key, value)
		changed = true
	}
	if migrateLegacySecurityHeaders(server, root) {
		changed = true
	}
	if migrateLegacyWebNode(root) {
		changed = true
	}
	if migrateLegacyDatabaseNode(root) {
		changed = true
	}
	if migrateLegacyMetricsNode(root) {
		changed = true
	}
	if migrateLegacySchedulerNode(root) {
		changed = true
	}
	if migrateLegacyNotificationFlags(root) {
		changed = true
	}
	if migrateLegacyObsoleteKeys(root) {
		changed = true
	}
	if migrateLegacyDNSCredentialAliases(root) {
		changed = true
	}
	return changed
}

func migrateLegacyDNSCredentialAliases(root *yaml.Node) bool {
	ssl := mappingValue(root, "ssl")
	if ssl == nil {
		ssl = mappingValue(mappingValue(root, "server"), "ssl")
	}
	letsencrypt := mappingValue(ssl, "letsencrypt")
	if letsencrypt == nil || letsencrypt.Kind != yaml.MappingNode {
		return false
	}
	conflictNames := legacyDNSCredentialAliasConflicts(letsencrypt)
	if len(conflictNames) > 0 {
		health.SetDegradedReasonSource("config_conflict", "legacy_dns_alias", true)
		for name := range conflictNames {
			logLegacyDNSCredentialConflict(name)
		}
	}
	canonicalNames := map[string]bool{}
	if credentials := mappingValue(letsencrypt, "dns_credentials"); credentials != nil && credentials.Kind == yaml.MappingNode {
		for index := 0; index+1 < len(credentials.Content); index += 2 {
			canonicalNames[credentials.Content[index].Value] = true
		}
	}
	changed := false
	for index := 0; index+1 < len(letsencrypt.Content); {
		key := letsencrypt.Content[index]
		const prefix = "dns_credentials_"
		if key.Kind != yaml.ScalarNode || !strings.HasPrefix(key.Value, prefix) || len(key.Value) == len(prefix) {
			index += 2
			continue
		}
		name := strings.TrimPrefix(key.Value, prefix)
		if conflictNames[name] {
			index += 2
			continue
		}
		value := letsencrypt.Content[index+1]
		credentials := mappingValue(letsencrypt, "dns_credentials")
		if credentials == nil {
			credentials = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			letsencrypt.Content = append(letsencrypt.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "dns_credentials"}, credentials)
		}
		if credentials.Kind != yaml.MappingNode {
			index += 2
			continue
		}
		if mappingValue(credentials, name) != nil {
			if canonicalNames[name] {
				log.Printf("Warning: legacy DNS credential %s conflicts with ssl.letsencrypt.dns_credentials.%s; the map value wins", key.Value, name)
			}
		} else {
			credentials.Content = append(credentials.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, value)
		}
		letsencrypt.Content = append(letsencrypt.Content[:index], letsencrypt.Content[index+2:]...)
		changed = true
	}
	return changed
}

func logLegacyDNSCredentialConflict(name string) {
	legacyDNSConflictMu.Lock()
	defer legacyDNSConflictMu.Unlock()
	if legacyDNSConflictsLogged[name] {
		return
	}
	legacyDNSConflictsLogged[name] = true
	log.Printf("ERROR: conflicting legacy DNS credential aliases for %s; migration skipped", name)
}

func hasLegacyDNSCredentialAliasConflict(root *yaml.Node) bool {
	ssl := mappingValue(root, "ssl")
	if ssl == nil {
		ssl = mappingValue(mappingValue(root, "server"), "ssl")
	}
	letsencrypt := mappingValue(ssl, "letsencrypt")
	return letsencrypt != nil && letsencrypt.Kind == yaml.MappingNode && len(legacyDNSCredentialAliasConflicts(letsencrypt)) > 0
}

func legacyDNSCredentialAliasConflicts(letsencrypt *yaml.Node) map[string]bool {
	conflicts := map[string]bool{}
	if letsencrypt == nil || letsencrypt.Kind != yaml.MappingNode {
		return conflicts
	}
	credentials := mappingValue(letsencrypt, "dns_credentials")
	seen := map[string]*yaml.Node{}
	const prefix = "dns_credentials_"
	for index := 0; index+1 < len(letsencrypt.Content); index += 2 {
		key, value := letsencrypt.Content[index], letsencrypt.Content[index+1]
		if key.Kind != yaml.ScalarNode || !strings.HasPrefix(key.Value, prefix) || len(key.Value) == len(prefix) {
			continue
		}
		name := strings.TrimPrefix(key.Value, prefix)
		if mappingValue(credentials, name) != nil {
			continue
		}
		if previous, ok := seen[name]; ok && !sameLegacyDNSCredential(previous, value) {
			conflicts[name] = true
		} else {
			seen[name] = value
		}
	}
	return conflicts
}

func sameLegacyDNSCredential(left, right *yaml.Node) bool {
	if left == nil || right == nil || left.Kind != right.Kind || left.Tag != right.Tag || left.Value != right.Value || len(left.Content) != len(right.Content) {
		return false
	}
	for index := range left.Content {
		if !sameLegacyDNSCredential(left.Content[index], right.Content[index]) {
			return false
		}
	}
	return true
}

func normalizeLegacyTailRule(node *yaml.Node, path []string) {
	if node == nil || node.Kind != yaml.MappingNode || isLegacyLanguageMap(path) {
		return
	}
	original := node.Content
	flattened := make(map[int]bool)
	occupied := make(map[string]bool)
	for index := 0; index+1 < len(original); index += 2 {
		key, value := original[index], original[index+1]
		childPath := append(append([]string(nil), path...), key.Value)
		flattened[index] = value.Kind == yaml.MappingNode && len(childPath) >= 4 && !isLegacyLanguageMap(childPath)
		if !flattened[index] {
			occupied[key.Value] = true
		}
	}
	content := make([]*yaml.Node, 0, len(original))
	inserted := make(map[string]bool)
	for index := 0; index+1 < len(original); index += 2 {
		key, value := original[index], original[index+1]
		childPath := append(append([]string(nil), path...), key.Value)
		if flattened[index] {
			additions := make([]*yaml.Node, 0)
			flattenLegacyTail(value, []string{key.Value}, &additions)
			for addition := 0; addition+1 < len(additions); addition += 2 {
				name := additions[addition].Value
				if occupied[name] || inserted[name] {
					continue
				}
				additions[addition].HeadComment = key.HeadComment
				content = append(content, additions[addition], additions[addition+1])
				inserted[name] = true
			}
			continue
		}
		normalizeLegacyTailRule(value, childPath)
		content = append(content, key, value)
	}
	node.Content = content
}

func flattenLegacyTail(node *yaml.Node, parts []string, additions *[]*yaml.Node) {
	if node.Kind != yaml.MappingNode || len(node.Content) == 0 {
		key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: strings.Join(parts, "_")}
		*additions = append(*additions, key, node)
		return
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		flattenLegacyTail(node.Content[index+1], append(append([]string(nil), parts...), node.Content[index].Value), additions)
	}
}

func isLegacyLanguageMap(path []string) bool {
	joined := strings.Join(path, ".")
	return joined == "branding.tagline" || joined == "branding.description" ||
		strings.HasPrefix(joined, "branding.content.") && strings.Contains(joined, ".body") &&
			(strings.HasSuffix(joined, ".body") || strings.Count(joined, ".") >= 4)
}

func migrateLegacyHTTPSPort(server, value *yaml.Node) {
	if value.Kind != yaml.ScalarNode || value.Value == "" || value.Value == "0" {
		return
	}
	port := mappingValue(server, "port")
	if port == nil || port.Kind != yaml.ScalarNode || strings.Contains(port.Value, ",") {
		return
	}
	if !isPositivePort(value.Value) {
		return
	}
	port.Value += "," + value.Value
	port.Tag = "!!str"
}

func isPositivePort(value string) bool {
	port, err := strconv.Atoi(value)
	return err == nil && port > 0 && port <= 65535
}

func migrateLegacyEmailNode(value *yaml.Node, wrap bool) *yaml.Node {
	if value.Kind != yaml.MappingNode {
		return value
	}
	email := mappingValue(value, "email")
	if email == nil && wrap {
		email = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: value.Content}
		value.Content = nil
		value.Content = append(value.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "email"}, email)
	} else if email == nil || email.Kind != yaml.MappingNode {
		email = value
	}
	smtp := mappingValue(email, "smtp")
	for _, field := range []string{"host", "port", "username", "password", "tls"} {
		if smtp == nil || smtp.Kind != yaml.MappingNode {
			break
		}
		if legacy := removeYAMLMappingValue(smtp, field); legacy != nil {
			moveYAMLNode(email, []string{"smtp_" + field}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "smtp_" + field}, legacy)
		}
	}
	if smtp != nil && smtp.Kind == yaml.MappingNode && len(smtp.Content) == 0 {
		removeYAMLMappingValue(email, "smtp")
	}
	return value
}

func normalizeLegacyLogNode(root, value *yaml.Node) {
	if value.Kind != yaml.MappingNode {
		return
	}
	removeYAMLMappingValue(value, "include_debug")
	if loki := removeYAMLMappingValue(value, "loki"); loki != nil && loki.Kind == yaml.MappingNode {
		for _, alias := range []struct{ old, current string }{
			{"push_url", "url"}, {"tenant_id", "tenant"}, {"auth_bearer_token", "token.push"},
		} {
			if entry := removeYAMLMappingValue(loki, alias.old); entry != nil {
				moveYAMLNode(root, append([]string{"metrics", "loki"}, strings.Split(alias.current, ".")...),
					&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: pathLast(alias.current)}, entry)
			}
		}
		for index := 0; index+1 < len(loki.Content); {
			key, entry := loki.Content[index], loki.Content[index+1]
			loki.Content = append(loki.Content[:index], loki.Content[index+2:]...)
			moveYAMLNode(root, []string{"metrics", "loki", key.Value}, key, entry)
		}
	}
	if legacy := removeYAMLMappingValue(value, "access_format"); legacy != nil {
		access := ensureYAMLMappingPath(value, []string{"access"})
		moveYAMLNode(access, []string{"type"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "type"}, legacy)
	}
	for index := 0; index+1 < len(value.Content); index += 2 {
		kind := value.Content[index].Value
		section := value.Content[index+1]
		if section.Kind != yaml.MappingNode || kind == "loki" {
			continue
		}
		for _, rename := range []struct{ old, current string }{{"filename", "file"}, {"format", "type"}} {
			if legacy := removeYAMLMappingValue(section, rename.old); legacy != nil {
				moveYAMLNode(section, []string{rename.current}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: rename.current}, legacy)
			}
		}
	}
}

func pathLast(path string) string {
	parts := strings.Split(path, ".")
	return parts[len(parts)-1]
}

func migrateLegacyBranding(root, value *yaml.Node) {
	if value == nil || value.Kind != yaml.MappingNode {
		return
	}
	for _, alias := range []struct{ old, current string }{
		{"logo_url", "logo"}, {"favicon_url", "favicon"},
	} {
		if legacy := removeYAMLMappingValue(value, alias.old); legacy != nil {
			moveYAMLNode(root, []string{"branding", alias.current}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: alias.current}, legacy)
		}
	}
	if legacy := removeYAMLMappingValue(value, "primary_color"); legacy != nil {
		moveYAMLNode(root, []string{"web", "ui", "accent"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "accent"}, legacy)
	}
	if legacy := removeYAMLMappingValue(value, "footer_text"); legacy != nil {
		body := "<p>" + html.EscapeString(legacy.Value) + "</p>"
		moveYAMLNode(root, []string{"branding", "content", "footer", "format"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "format"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "html"})
		moveYAMLNode(root, []string{"branding", "content", "footer", "body"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "body"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: body})
	}
	removeYAMLMappingValue(value, "theme_color")
	removeYAMLMappingValue(value, "source_code_url")
}

func migrateLegacySEO(root, value *yaml.Node) {
	if value == nil || value.Kind != yaml.MappingNode {
		return
	}
	for _, alias := range []struct{ old, current string }{
		{"default_title", "title"}, {"default_description", "description"},
	} {
		if legacy := removeYAMLMappingValue(value, alias.old); legacy != nil {
			moveYAMLIfUnsetOrEmpty(root, []string{"branding", alias.current}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: alias.current}, legacy)
		}
	}
	if openGraph := removeYAMLMappingValue(value, "opengraph"); openGraph != nil && openGraph.Kind == yaml.MappingNode {
		if image := removeYAMLMappingValue(openGraph, "image"); image != nil {
			moveYAMLIfUnsetOrEmpty(root, []string{"seo", "og_image"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "og_image"}, image)
		}
		removeYAMLMappingValue(openGraph, "description")
	}
	if twitter := removeYAMLMappingValue(value, "twitter"); twitter != nil && twitter.Kind == yaml.MappingNode {
		if site := removeYAMLMappingValue(twitter, "site"); site != nil {
			moveYAMLIfUnsetOrEmpty(root, []string{"seo", "twitter_handle"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "twitter_handle"}, site)
		}
	}
	removeYAMLMappingValue(value, "enabled")
	if sitemap := mappingValue(value, "sitemap"); sitemap != nil && sitemap.Kind == yaml.MappingNode {
		removeYAMLMappingValue(sitemap, "enabled")
	}
	if feed := mappingValue(value, "feed"); feed != nil && feed.Kind == yaml.MappingNode {
		removeYAMLMappingValue(feed, "enabled")
	}
}

func moveYAMLIfUnsetOrEmpty(root *yaml.Node, destination []string, key, value *yaml.Node) {
	current := yamlPathValue(root, destination)
	if current == nil {
		moveYAMLNode(root, destination, key, value)
		return
	}
	if current.Kind == yaml.ScalarNode && current.Value == "" {
		removeYAMLPath(root, destination)
		moveYAMLNode(root, destination, key, value)
	}
}

func yamlPathValue(root *yaml.Node, path []string) *yaml.Node {
	node := root
	for _, part := range path {
		node = mappingValue(node, part)
		if node == nil {
			return nil
		}
	}
	return node
}

func removeYAMLPath(root *yaml.Node, path []string) {
	if len(path) == 0 {
		return
	}
	parent := yamlPathValue(root, path[:len(path)-1])
	removeYAMLMappingValue(parent, path[len(path)-1])
}

func migrateLegacyPageContent(root, value *yaml.Node) {
	if value == nil || value.Kind != yaml.MappingNode {
		return
	}
	for _, page := range []string{"about", "privacy", "terms"} {
		section := mappingValue(value, page)
		if section == nil || section.Kind != yaml.MappingNode {
			continue
		}
		content := removeYAMLMappingValue(section, "content")
		if content == nil {
			continue
		}
		moveYAMLNode(root, []string{"branding", "content", page, "format"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "format"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "md"})
		moveYAMLNode(root, []string{"branding", "content", page, "body"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "body"}, content)
	}
}

func migrateLegacyMetricsNode(root *yaml.Node) bool {
	metrics := mappingValue(root, "metrics")
	if metrics == nil || metrics.Kind != yaml.MappingNode {
		return false
	}
	changed := false
	if auth := mappingValue(metrics, "auth"); auth != nil && auth.Kind == yaml.MappingNode {
		if tokens := removeYAMLMappingValue(auth, "tokens"); tokens != nil && tokens.Kind == yaml.MappingNode {
			for len(tokens.Content) >= 2 {
				key := tokens.Content[0]
				value := removeYAMLMappingValue(tokens, key.Value)
				if key.Value == "loki" {
					moveYAMLNode(root, []string{"metrics", "loki", "token", "pull"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "pull"}, value)
				} else {
					moveYAMLNode(root, []string{"metrics", key.Value, "token"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "token"}, value)
				}
			}
			changed = true
		}
		if len(auth.Content) == 0 {
			removeYAMLMappingValue(metrics, "auth")
		}
	}
	if loki := mappingValue(metrics, "loki"); loki != nil && loki.Kind == yaml.MappingNode {
		if token := mappingValue(loki, "token"); token != nil && token.Kind == yaml.ScalarNode {
			legacy := removeYAMLMappingValue(loki, "token")
			moveYAMLNode(loki, []string{"token", "push"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "push"}, legacy)
			changed = true
		}
	}
	if removeYAMLMappingValue(metrics, "endpoint") != nil {
		changed = true
	}
	return changed
}

func migrateLegacySchedulerNode(root *yaml.Node) bool {
	scheduler := mappingValue(root, "scheduler")
	if scheduler == nil || scheduler.Kind != yaml.MappingNode {
		return false
	}
	changed := removeYAMLMappingValue(scheduler, "enabled") != nil
	if logRotation := mappingValue(scheduler, "log_rotation"); logRotation != nil && logRotation.Kind == yaml.MappingNode {
		if compress := removeYAMLMappingValue(logRotation, "compress"); compress != nil {
			kindCompressExists := false
			if logConfig := mappingValue(root, "log"); logConfig != nil && logConfig.Kind == yaml.MappingNode {
				for index := 0; index+1 < len(logConfig.Content); index += 2 {
					section := logConfig.Content[index+1]
					if section.Kind == yaml.MappingNode && mappingValue(section, "compress") != nil {
						kindCompressExists = true
						break
					}
				}
			}
			if !kindCompressExists {
				moveYAMLNode(root, []string{"log", "compress"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "compress"}, compress)
			}
			changed = true
		}
	}
	if normalizeCanonicalSchedulerTasks(scheduler) {
		changed = true
	}
	return changed
}

func normalizeCanonicalSchedulerTasks(scheduler *yaml.Node) bool {
	defaults := defaultConfig().Server.Scheduler.Tasks
	tasks := mappingValue(scheduler, "tasks")
	if tasks == nil || tasks.Kind != yaml.MappingNode {
		return false
	}
	changed := false
	for index := 0; index+1 < len(tasks.Content); {
		idNode, taskNode := tasks.Content[index], tasks.Content[index+1]
		if idNode.Kind != yaml.ScalarNode || taskNode.Kind != yaml.MappingNode {
			index += 2
			continue
		}
		defaultTask, exists := defaults[idNode.Value]
		if !exists {
			index += 2
			continue
		}
		for fieldIndex := 0; fieldIndex+1 < len(taskNode.Content); {
			field := taskNode.Content[fieldIndex]
			switch field.Value {
			case "enabled", "schedule", "retry_on_fail", "retry_delay", "timeout":
				fieldIndex += 2
			default:
				taskNode.Content = append(taskNode.Content[:fieldIndex], taskNode.Content[fieldIndex+2:]...)
				changed = true
			}
		}
		if len(taskNode.Content) == 0 {
			tasks.Content = append(tasks.Content[:index], tasks.Content[index+2:]...)
			changed = true
			continue
		}
		effective := defaultTask
		if err := taskNode.Decode(&effective); err == nil && reflect.DeepEqual(effective, defaultTask) {
			tasks.Content = append(tasks.Content[:index], tasks.Content[index+2:]...)
			changed = true
			continue
		}
		index += 2
	}
	return changed
}

func warnLegacyUnknownKey(path string) {
	legacyUnknownWarningMu.Lock()
	defer legacyUnknownWarningMu.Unlock()
	if legacyUnknownWarnings[path] {
		return
	}
	legacyUnknownWarnings[path] = true
	log.Printf("Warning: unknown legacy configuration key %s was preserved", path)
}

func migrateLegacyNotificationFlags(root *yaml.Node) bool {
	notify := mappingValue(root, "notify")
	if notify == nil || notify.Kind != yaml.MappingNode {
		return false
	}
	changed := removeYAMLMappingValue(notify, "email_enabled") != nil
	if removeYAMLMappingValue(notify, "webhook_enabled") != nil {
		changed = true
	}
	return changed
}

func migrateLegacyObsoleteKeys(root *yaml.Node) bool {
	changed := false
	for _, alias := range []struct{ section, key string }{
		{"log", "include_debug"}, {"i18n", "auto_detect"}, {"i18n", "rtl_languages"},
		{"i18n", "show_selector"}, {"i18n", "translations_dir"}, {"geoip", "enabled"},
		{"geoip", "dir"}, {"geoip", "databases"}, {"geoip", "country_mode"},
		{"limit", "enabled"}, {"limit", "requests"}, {"limit", "window"},
	} {
		if section := mappingValue(root, alias.section); section != nil && removeYAMLMappingValue(section, alias.key) != nil {
			changed = true
		}
	}
	if privacy := mappingValue(root, "privacy"); privacy != nil && removeYAMLMappingValue(privacy, "content") != nil {
		changed = true
	}
	if removeYAMLMappingValue(root, "mcp") != nil {
		changed = true
	}
	if limit := mappingValue(root, "limit"); limit != nil && removeYAMLMappingValue(limit, "auth") != nil {
		changed = true
	}
	return changed
}

func migrateLegacyAdmin(root, key, value *yaml.Node) {
	if value == nil || value.Kind != yaml.MappingNode {
		return
	}
	if email := removeYAMLMappingValue(value, "email"); email != nil {
		moveYAMLNode(root, []string{"contact", "admin", "email"}, key, email)
	}
}

func migrateLegacyServerSecurity(root, value *yaml.Node) *yaml.Node {
	if value == nil || value.Kind != yaml.MappingNode {
		return value
	}
	if hsts := removeYAMLMappingValue(value, "hsts"); hsts != nil {
		moveYAMLNode(root, []string{"web", "hsts"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "hsts"}, hsts)
	}
	if csrf := removeYAMLMappingValue(value, "csrf"); csrf != nil {
		moveYAMLNode(root, []string{"web", "csrf"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "csrf"}, csrf)
	}
	if nel := removeYAMLMappingValue(value, "nel"); nel != nil && nel.Kind == yaml.MappingNode {
		for len(nel.Content) >= 2 {
			key := nel.Content[0]
			entry := removeYAMLMappingValue(nel, key.Value)
			key.Value = "nel_" + key.Value
			moveYAMLNode(root, []string{"web", "headers", key.Value}, key, entry)
		}
	}
	if headers := removeYAMLMappingValue(value, "headers"); headers != nil && headers.Kind == yaml.MappingNode {
		if clearSiteData := removeYAMLMappingValue(headers, "clear_site_data"); clearSiteData != nil && clearSiteData.Kind == yaml.MappingNode {
			for len(clearSiteData.Content) >= 2 {
				key := clearSiteData.Content[0]
				entry := removeYAMLMappingValue(clearSiteData, key.Value)
				key.Value = "clear_site_data_" + key.Value
				moveYAMLNode(root, []string{"web", "headers", key.Value}, key, entry)
			}
		}
	}
	return value
}

func migrateLegacyWebNode(root *yaml.Node) bool {
	web := mappingValue(root, "web")
	if web == nil || web.Kind != yaml.MappingNode {
		return false
	}
	changed := false
	if favicon := removeYAMLMappingValue(web, "favicon_url"); favicon != nil {
		moveYAMLNode(root, []string{"branding", "favicon"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "favicon"}, favicon)
		changed = true
	}
	if footer := mappingValue(web, "footer"); footer != nil && footer.Kind == yaml.MappingNode {
		if html := removeYAMLMappingValue(footer, "custom_html"); html != nil {
			moveYAMLNode(root, []string{"branding", "content", "footer", "format"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "format"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "html"})
			moveYAMLNode(root, []string{"branding", "content", "footer", "body"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "body"}, html)
			changed = true
		}
		if len(footer.Content) == 0 {
			removeYAMLMappingValue(web, "footer")
		}
	}
	if ui := mappingValue(web, "ui"); ui != nil && ui.Kind == yaml.MappingNode {
		for _, alias := range []struct{ old, current string }{{"favicon", "favicon"}, {"logo", "logo"}} {
			if legacy := removeYAMLMappingValue(ui, alias.old); legacy != nil {
				moveYAMLNode(root, []string{"branding", alias.current}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: alias.current}, legacy)
				changed = true
			}
		}
		if len(ui.Content) == 0 {
			removeYAMLMappingValue(web, "ui")
		}
	}
	if consent := mappingValue(web, "cookie_consent"); consent != nil && consent.Kind == yaml.MappingNode {
		for _, alias := range []struct{ old, current string }{{"message", "message"}, {"policy_url", "policy_url"}} {
			if legacy := removeYAMLMappingValue(consent, alias.old); legacy != nil {
				moveYAMLNode(root, []string{"privacy", "consent", alias.current}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: alias.current}, legacy)
				changed = true
			}
		}
		if removeYAMLMappingValue(consent, "enabled") != nil {
			changed = true
		}
		if len(consent.Content) == 0 {
			removeYAMLMappingValue(web, "cookie_consent")
		}
	}
	if llms := mappingValue(web, "llms"); llms != nil && llms.Kind == yaml.MappingNode {
		if removeYAMLMappingValue(llms, "enabled") != nil {
			changed = true
		}
	}
	if removeYAMLMappingValue(web, "permissions_policy") != nil {
		changed = true
	}
	if removeYAMLMappingValue(web, "honor_dnt") != nil {
		changed = true
	}
	if robots := mappingValue(web, "robots"); robots != nil && robots.Kind == yaml.MappingNode {
		if removeYAMLMappingValue(robots, "ai_bots") != nil {
			changed = true
		}
	}
	return changed
}

func migrateLegacyDatabaseNode(root *yaml.Node) bool {
	database := mappingValue(root, "db")
	if database == nil || database.Kind != yaml.MappingNode {
		return false
	}
	changed := false
	if legacy := removeYAMLMappingValue(database, "type"); legacy != nil {
		moveYAMLNode(database, []string{"driver"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "driver"}, legacy)
		changed = true
	}
	if primary := removeYAMLMappingValue(database, "primary"); primary != nil && primary.Kind == yaml.MappingNode {
		mergeYAMLNodes(database, primary)
		changed = true
	}
	if legacy := removeYAMLMappingValue(database, "sqlite"); legacy != nil {
		changed = true
	}
	if cache := mappingValue(database, "cache"); cache != nil && cache.Kind == yaml.MappingNode {
		if removeYAMLMappingValue(cache, "enabled") != nil {
			changed = true
		}
		if removeYAMLMappingValue(cache, "offline_mode") != nil {
			changed = true
		}
		if len(cache.Content) == 0 {
			removeYAMLMappingValue(database, "cache")
		}
	}
	return changed
}

func normalizeLegacyScheduleNode(value *yaml.Node) bool {
	if value.Kind != yaml.MappingNode {
		return false
	}
	knownTasks := defaultConfig().Server.Scheduler.Tasks
	changed := false
	for index := 0; index+1 < len(value.Content); {
		id := value.Content[index].Value
		task := value.Content[index+1]
		if _, exists := knownTasks[id]; !exists || task.Kind != yaml.ScalarNode || task.Tag != "!!str" || !validLegacySchedule(task.Value) {
			log.Printf("Warning: unknown or malformed legacy schedule %s was removed from active config; its original is preserved in .bak", id)
			value.Content = append(value.Content[:index], value.Content[index+2:]...)
			changed = true
			continue
		}
		schedule := *task
		task.Kind, task.Tag, task.Value = yaml.MappingNode, "!!map", ""
		task.Content = []*yaml.Node{
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "schedule"},
			&schedule,
		}
		index += 2
		changed = true
	}
	return changed
}

func validLegacySchedule(value string) bool {
	switch value {
	case "@hourly", "@daily", "@weekly", "@monthly", "@yearly", "@midnight":
		return true
	}
	if strings.HasPrefix(value, "@every ") {
		interval, err := time.ParseDuration(strings.TrimPrefix(value, "@every "))
		return err == nil && interval > 0
	}
	fields := strings.Fields(value)
	if len(fields) != 5 {
		return false
	}
	ranges := [][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	for index, field := range fields {
		if !validLegacyCronField(field, ranges[index][0], ranges[index][1]) {
			return false
		}
	}
	return true
}

func validLegacyCronField(field string, minimum, maximum int) bool {
	for _, term := range strings.Split(field, ",") {
		if term == "" {
			return false
		}
		parts := strings.Split(term, "/")
		if len(parts) > 2 {
			return false
		}
		if len(parts) == 2 {
			step, err := strconv.Atoi(parts[1])
			if err != nil || step < 1 {
				return false
			}
		}
		base := parts[0]
		if base == "*" {
			continue
		}
		bounds := strings.Split(base, "-")
		if len(bounds) > 2 {
			return false
		}
		start, err := strconv.Atoi(bounds[0])
		if err != nil || start < minimum || start > maximum {
			return false
		}
		if len(bounds) == 2 {
			end, err := strconv.Atoi(bounds[1])
			if err != nil || end < start || end > maximum {
				return false
			}
		}
	}
	return true
}

func migrateLegacySecurityHeaders(server, root *yaml.Node) bool {
	legacy := removeYAMLMappingValue(server, "security_headers")
	if legacy == nil || legacy.Kind != yaml.MappingNode {
		return false
	}
	web := ensureYAMLMappingPath(root, []string{"web"})
	hsts := ensureYAMLMappingPath(web, []string{"hsts"})
	if value := removeYAMLMappingValue(legacy, "hsts"); value != nil {
		moveYAMLNode(hsts, []string{"enabled"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "enabled"}, value)
	}
	if value := removeYAMLMappingValue(legacy, "hsts_max_age"); value != nil {
		moveYAMLNode(hsts, []string{"max_age_seconds"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "max_age_seconds"}, value)
	}
	return true
}

func removeYAMLMappingValue(node *yaml.Node, name string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value != name {
			continue
		}
		value := node.Content[index+1]
		node.Content = append(node.Content[:index], node.Content[index+2:]...)
		return value
	}
	return nil
}

func mappingValue(node *yaml.Node, name string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value == name {
			return node.Content[index+1]
		}
	}
	return nil
}

func moveYAMLNode(root *yaml.Node, destination []string, key, value *yaml.Node) {
	if len(destination) == 0 {
		return
	}
	parent := ensureYAMLMappingPath(root, destination[:len(destination)-1])
	name := destination[len(destination)-1]
	if existing := mappingValue(parent, name); existing != nil {
		if existing.HeadComment == "" {
			existing.HeadComment = key.HeadComment
		}
		mergeYAMLNodes(existing, value)
		return
	}
	key.Value = name
	parent.Content = append(parent.Content, key, value)
}

func ensureYAMLMappingPath(root *yaml.Node, path []string) *yaml.Node {
	node := root
	for _, name := range path {
		child := mappingValue(node, name)
		if child == nil {
			key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}
			child = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			node.Content = append(node.Content, key, child)
		}
		if child.Kind != yaml.MappingNode {
			return node
		}
		node = child
	}
	return node
}

func mergeYAMLNodes(destination, source *yaml.Node) {
	if destination.Kind != yaml.MappingNode || source.Kind != yaml.MappingNode {
		return
	}
	for index := 0; index+1 < len(source.Content); {
		key := source.Content[index]
		value := source.Content[index+1]
		if existing := mappingValue(destination, key.Value); existing != nil {
			mergeYAMLNodes(existing, value)
			index += 2
			continue
		}
		destination.Content = append(destination.Content, key, value)
		index += 2
	}
}
