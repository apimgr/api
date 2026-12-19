package config

import (
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/apimgr/api/src/paths"
	"gopkg.in/yaml.v3"
)

// ShowConfiguration returns the effective configuration as dotted paths with
// the supplying layer. Secret values are masked before they leave this package.
func ShowConfiguration() (string, error) {
	return ShowConfigurationWithOptions(RuntimeOptions{})
}

// ShowConfigurationWithOptions applies command-line and every-start listener
// overrides so the display matches the values used by this invocation.
func ShowConfigurationWithOptions(options RuntimeOptions) (string, error) {
	defaults := defaultConfig()
	data, err := yaml.Marshal(defaults)
	if err != nil {
		return "", fmt.Errorf("marshal configuration defaults: %w", err)
	}
	var defaultMap map[string]interface{}
	if err := yaml.Unmarshal(data, &defaultMap); err != nil {
		return "", fmt.Errorf("decode configuration defaults: %w", err)
	}
	mergedData, err := loadMergedConfig(defaults)
	if err != nil {
		return "", err
	}
	var merged map[string]interface{}
	if err := yaml.Unmarshal(mergedData, &merged); err != nil {
		return "", fmt.Errorf("decode merged configuration: %w", err)
	}
	sources := make(map[string]string)
	var defaultPaths []string
	collectConfigLeaves(defaultMap, "", &defaultPaths)
	for _, path := range defaultPaths {
		sources[path] = "built-in default"
	}
	for _, path := range configSourceFiles(paths.ConfigDir()) {
		values, ok := readConfigFile(path, false, filepathIsDropIn(path))
		if !ok {
			continue
		}
		layer := canonicalConfigMap(values)
		if strings.HasSuffix(path, string(os.PathSeparator)+"secrets.yml") {
			layer = filterSecretConfig(layer, "")
		}
		var layerPaths []string
		collectConfigLeaves(layer, "", &layerPaths)
		for _, keyPath := range layerPaths {
			value, exists := getConfigPath(layer, keyPath)
			if !exists || value == nil {
				continue
			}
			if _, emptyString := value.(string); emptyString && value == "" {
				continue
			}
			sources[keyPath] = sourceLayerName(path)
		}
	}
	for _, override := range []struct {
		path, flag, env, value string
	}{
		{path: "server.port", flag: "port", env: "PORT", value: runtimePathOption(options.Port, "PORT")},
		{path: "server.address", flag: "address", env: "LISTEN", value: runtimePathOption(options.Address, "LISTEN")},
		{path: "server.baseurl", flag: "baseurl", value: options.BaseURL},
	} {
		if override.value == "" {
			continue
		}
		setConfigPath(merged, override.path, override.value)
		source := "environment variable " + override.env
		if override.env == "" {
			source = "command-line --" + override.flag
		} else if hasRuntimeFlag(options.RawArgs, override.flag) {
			source = "command-line --" + override.flag
		}
		sources[override.path] = source
	}
	var keys []string
	collectConfigLeaves(merged, "", &keys)
	sort.Strings(keys)
	var output strings.Builder
	output.WriteString("Configuration (effective values; secret values masked)\n")
	for _, keyPath := range keys {
		value, exists := getConfigPath(merged, keyPath)
		if !exists {
			continue
		}
		if keyPath == "server.database.url" || keyPath == "server.cache.url" {
			text := fmt.Sprint(value)
			switch {
			case urlHasCredentials(text):
				value = redactConfigURL(text)
			case nativeConnectionCredential.MatchString(text):
				value = nativeConnectionCredential.ReplaceAllString(text, "${1}${2}********")
			case isSecretConfigPath(keyPath, value, true):
				value = "********"
			}
		} else if isSecretConfigPath(keyPath, value, true) {
			value = "********"
		}
		encoded, err := yaml.Marshal(value)
		if err != nil {
			return "", fmt.Errorf("format configuration value %s: %w", keyPath, err)
		}
		text := strings.TrimSpace(string(encoded))
		text = strings.ReplaceAll(text, "\n", " ")
		layer := sources[keyPath]
		if layer == "" {
			layer = "generated or derived"
		}
		fmt.Fprintf(&output, "%s: %s  [%s]\n", keyPath, text, layer)
	}
	if directory := strings.TrimSpace(os.Getenv("DATABASE_DIR")); directory != "" {
		encoded, err := yaml.Marshal(directory)
		if err != nil {
			return "", fmt.Errorf("format environment value DATABASE_DIR: %w", err)
		}
		fmt.Fprintf(&output, "environment.DATABASE_DIR: %s  [environment]\n", strings.TrimSpace(string(encoded)))
	}
	return output.String(), nil
}

func hasRuntimeFlag(arguments []string, name string) bool {
	prefix := "--" + name
	for _, argument := range arguments {
		if argument == prefix || strings.HasPrefix(argument, prefix+"=") {
			return true
		}
	}
	return false
}

func filepathIsDropIn(path string) bool {
	return strings.Contains(path, string(os.PathSeparator)+"server.d"+string(os.PathSeparator))
}

func sourceLayerName(path string) string {
	if filepathIsDropIn(path) {
		return "server.d/" + path[strings.LastIndex(path, string(os.PathSeparator))+1:]
	}
	return path[strings.LastIndex(path, string(os.PathSeparator))+1:]
}

func redactConfigURL(value string) string {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" {
		return "********"
	}
	const placeholder = "CONFIGREDACTEDVALUE"
	if parsed.User != nil {
		username := parsed.User.Username()
		if _, hasPassword := parsed.User.Password(); hasPassword {
			parsed.User = url.UserPassword(username, placeholder)
		} else {
			parsed.User = url.User(placeholder)
		}
	}
	query := parsed.Query()
	for key := range query {
		switch strings.ToLower(key) {
		case "password", "pwd", "token", "authtoken":
			query.Set(key, placeholder)
		}
	}
	parsed.RawQuery = query.Encode()
	return strings.ReplaceAll(parsed.String(), placeholder, "********")
}
