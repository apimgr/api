package config

import (
	"strings"
	"sync"
)

// Keep this allowlist aligned with the declared adapters in IDEA.md.
var knownContactWebhookTransports = map[string]struct{}{
	"telegram":   {},
	"discord":    {},
	"slack":      {},
	"mattermost": {},
	"pushover":   {},
	"gotify":     {},
	"generic":    {},
}

var unknownContactWebhookWarnings sync.Map

var canonicalConfigSections = map[string]string{
	"backup":      "server.backup",
	"cache":       "server.cache",
	"compliance":  "server.compliance",
	"compression": "server.compression",
	"contact":     "server.contact",
	"db":          "server.database",
	"geoip":       "server.geoip",
	"healthz":     "server.healthz",
	"i18n":        "server.i18n",
	"i2p":         "server.i2p",
	"log":         "server.logs",
	"maintenance": "server.maintenance",
	"metrics":     "server.metrics",
	"notify":      "server.notifications",
	"page":        "server.pages",
	"privacy":     "server.privacy",
	"proxy":       "server.trusted_proxies",
	"restore":     "server.restore",
	"scheduler":   "server.scheduler",
	"security":    "server.security",
	"seo":         "server.seo",
	"ssl":         "server.ssl",
	"token":       "server.tokens",
	"tor":         "server.tor",
	"tracking":    "server.tracking",
	"update":      "server.update",
	"branding":    "server.branding",
}

func canonicalConfigMap(values map[string]interface{}) map[string]interface{} {
	result := cloneConfigMap(values)
	server, _ := result["server"].(map[string]interface{})
	if server == nil {
		server = map[string]interface{}{}
		result["server"] = server
	}
	if pid, exists := server["pid"]; exists {
		if _, canonicalExists := server["pidfile"]; !canonicalExists {
			server["pidfile"] = pid
		}
		delete(server, "pid")
	}
	if cors, exists := server["cors"]; exists {
		delete(server, "cors")
		setConfigPath(result, "web.cors", mergeConfigValues(getPathValue(result, "web.cors"), cors))
	}
	if csrf, exists := server["csrf"]; exists {
		delete(server, "csrf")
		setConfigPath(result, "server.csrf", mergeConfigValues(getPathValue(result, "server.csrf"), csrf))
	}
	for section, destination := range canonicalConfigSections {
		value, exists := result[section]
		if !exists {
			continue
		}
		delete(result, section)
		current, _ := getConfigPath(result, destination)
		setConfigPath(result, destination, mergeConfigValues(current, value))
	}
	normalizeContactWebhookKeys(result)
	normalizeNotificationKeys(result)
	normalizeMetricsKeys(result)
	normalizeBackupKeys(result)
	if web, ok := result["web"].(map[string]interface{}); ok {
		if csrf, exists := web["csrf"]; exists {
			delete(web, "csrf")
			setConfigPath(result, "server.csrf", mergeConfigValues(getPathValue(result, "server.csrf"), csrf))
		}
	}
	if value, exists := result["limit"]; exists {
		delete(result, "limit")
		if limits, ok := value.(map[string]interface{}); ok {
			rate := map[string]interface{}{}
			serverLimits := map[string]interface{}{}
			for key, entry := range limits {
				switch key {
				case "max_body_size", "read_timeout", "write_timeout", "idle_timeout", "max_active_requests":
					serverLimits[key] = entry
				default:
					rate[key] = entry
				}
			}
			setConfigPath(result, "server.rate_limit", mergeConfigValues(getPathValue(result, "server.rate_limit"), rate))
			setConfigPath(result, "server.limits", mergeConfigValues(getPathValue(result, "server.limits"), serverLimits))
		}
	}
	return result
}

func normalizeBackupKeys(root map[string]interface{}) {
	backup, _ := getConfigPath(root, "server.backup")
	section, _ := backup.(map[string]interface{})
	encryption, _ := section["encryption"].(map[string]interface{})
	password, exists := encryption["password"]
	legacyPassword, hasLegacyPassword := section["encryption_password"]
	if hasLegacyPassword {
		delete(section, "encryption_password")
	}
	if exists {
		delete(encryption, "password")
	} else if hasLegacyPassword {
		password, exists = legacyPassword, true
	}
	if exists {
		setConfigPath(root, "server.backup.encryption_password", password)
	}
}

func normalizeMetricsKeys(root map[string]interface{}) {
	metrics, _ := getConfigPath(root, "server.metrics")
	section, _ := metrics.(map[string]interface{})
	authTokens, _ := getConfigPath(root, "server.metrics.auth.tokens")
	tokens, _ := authTokens.(map[string]interface{})
	for _, service := range []string{"prometheus", "grafana"} {
		values, _ := section[service].(map[string]interface{})
		if token, exists := values["token"]; exists {
			if tokens == nil {
				tokens = map[string]interface{}{}
			}
			tokens[service] = token
			delete(values, "token")
		}
	}
	if loki, _ := section["loki"].(map[string]interface{}); loki != nil {
		if token, ok := loki["token"].(map[string]interface{}); ok {
			if pull, exists := token["pull"]; exists {
				if tokens == nil {
					tokens = map[string]interface{}{}
				}
				tokens["loki"] = pull
				delete(token, "pull")
				if len(token) == 0 {
					delete(loki, "token")
				}
			}
		}
	}
	if len(tokens) > 0 {
		setConfigPath(root, "server.metrics.auth.tokens", tokens)
	}
}

func normalizeNotificationKeys(root map[string]interface{}) {
	notify, _ := getConfigPath(root, "server.notifications")
	section, _ := notify.(map[string]interface{})
	email, _ := section["email"].(map[string]interface{})
	for key, target := range map[string]string{
		"smtp_host": "smtp.host", "smtp_port": "smtp.port",
		"smtp_username": "smtp.username", "smtp_password": "smtp.password",
		"smtp_tls": "smtp.tls", "from_name": "from.name",
		"from_email": "from.email", "reply_to": "reply_to",
	} {
		if value, exists := email[key]; exists {
			delete(email, key)
			setConfigPath(root, "server.notifications.email."+target, value)
		}
	}
	for key, value := range email {
		if strings.HasPrefix(key, "events_") {
			delete(email, key)
			setConfigPath(root, "server.notifications.email.events."+strings.TrimPrefix(key, "events_"), value)
		}
	}
}

func normalizeContactWebhookKeys(root map[string]interface{}) {
	contact, _ := getConfigPath(root, "server.contact")
	roles, _ := contact.(map[string]interface{})
	for _, roleName := range []string{"admin", "security", "dpo", "abuse", "general"} {
		role, _ := roles[roleName].(map[string]interface{})
		webhooks, _ := role["webhooks"].(map[string]interface{})
		for key, value := range role {
			if !strings.HasPrefix(key, "webhooks_") {
				continue
			}
			transport := strings.TrimPrefix(key, "webhooks_")
			if transport == "" {
				continue
			}
			if _, known := knownContactWebhookTransports[strings.TrimSuffix(transport, "_secret")]; !known {
				warnUnknownContactWebhook(roleName, transport)
				delete(role, key)
				continue
			}
			if webhooks == nil {
				webhooks = map[string]interface{}{}
			}
			webhooks[transport] = value
			delete(role, key)
		}
		for transport := range webhooks {
			if _, known := knownContactWebhookTransports[strings.TrimSuffix(transport, "_secret")]; !known {
				warnUnknownContactWebhook(roleName, transport)
				delete(webhooks, transport)
			}
		}
		if len(webhooks) > 0 {
			role["webhooks"] = webhooks
		}
	}
}

func warnUnknownContactWebhook(role, transport string) {
	transport = strings.TrimSuffix(transport, "_secret")
	path := "contact." + role + ".webhooks_" + transport
	if _, loaded := unknownContactWebhookWarnings.LoadOrStore(path, struct{}{}); loaded {
		return
	}
	logConfigWarning(path + " is undeclared; ignoring it")
}

func mergeConfigValues(base, overlay interface{}) interface{} {
	baseMap, baseIsMap := base.(map[string]interface{})
	overlayMap, overlayIsMap := overlay.(map[string]interface{})
	if !baseIsMap || !overlayIsMap {
		return cloneConfigValue(overlay)
	}
	merged := cloneConfigMap(baseMap)
	for key, value := range overlayMap {
		if current, exists := merged[key]; exists {
			merged[key] = mergeConfigValues(current, value)
		} else {
			merged[key] = cloneConfigValue(value)
		}
	}
	return merged
}

func getPathValue(root map[string]interface{}, path string) interface{} {
	value, _ := getConfigPath(root, path)
	return value
}

func canonicalConfigPath(path string) string {
	if path == "server.pidfile" {
		return "server.pid"
	}
	if strings.HasPrefix(path, "server.csrf.") {
		return "web.csrf." + strings.TrimPrefix(path, "server.csrf.")
	}
	if path == "server.backup.encryption_password" {
		return "backup.encryption.password"
	}
	if strings.HasPrefix(path, "server.contact.") {
		parts := strings.Split(path, ".")
		if len(parts) == 5 && parts[3] == "webhooks" {
			return "contact." + parts[2] + ".webhooks_" + parts[4]
		}
	}
	if strings.HasPrefix(path, "server.notifications.email.smtp.") {
		return "notify.email.smtp_" + strings.TrimPrefix(path, "server.notifications.email.smtp.")
	}
	if path == "server.notifications.email.from.name" {
		return "notify.email.from_name"
	}
	if path == "server.notifications.email.from.email" {
		return "notify.email.from_email"
	}
	if strings.HasPrefix(path, "server.notifications.email.events.") {
		return "notify.email.events_" + strings.TrimPrefix(path, "server.notifications.email.events.")
	}
	switch path {
	case "server.metrics.auth.tokens.prometheus":
		return "metrics.prometheus.token"
	case "server.metrics.auth.tokens.grafana":
		return "metrics.grafana.token"
	case "server.metrics.auth.tokens.loki":
		return "metrics.loki.token.pull"
	}
	for section, destination := range canonicalConfigSections {
		prefix := destination + "."
		if strings.HasPrefix(path, prefix) {
			return section + "." + strings.TrimPrefix(path, prefix)
		}
	}
	if strings.HasPrefix(path, "server.rate_limit.") {
		return "limit." + strings.TrimPrefix(path, "server.rate_limit.")
	}
	if strings.HasPrefix(path, "server.limits.") {
		return "limit." + strings.TrimPrefix(path, "server.limits.")
	}
	return path
}

func sourceConfigPath(values map[string]interface{}, internalPath string) string {
	canonicalPath := canonicalConfigPath(internalPath)
	if _, exists := getConfigPath(values, canonicalPath); exists {
		return canonicalPath
	}
	if canonicalPath == "backup.encryption.password" {
		if _, exists := getConfigPath(values, "backup.encryption_password"); exists {
			return "backup.encryption_password"
		}
	}
	if _, exists := getConfigPath(values, internalPath); exists {
		return internalPath
	}
	return canonicalPath
}

func getSourceConfigPath(values map[string]interface{}, internalPath string) (interface{}, bool) {
	canonicalPath := canonicalConfigPath(internalPath)
	if value, exists := getConfigPath(values, canonicalPath); exists {
		return value, true
	}
	if canonicalPath == "backup.encryption.password" {
		if value, exists := getConfigPath(values, "backup.encryption_password"); exists {
			return value, true
		}
	}
	return getConfigPath(values, internalPath)
}
