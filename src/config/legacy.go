package config

import (
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

var legacyConfigWarning sync.Once

var legacySectionNames = map[string]string{
	"database":        "db",
	"logs":            "log",
	"notifications":   "notify",
	"pages":           "page",
	"rate_limit":      "limit",
	"limits":          "limit",
	"tokens":          "token",
	"trusted_proxies": "proxy",
}

var identityConfigKeys = map[string]bool{
	"address": true, "api_version": true, "baseurl": true, "daemonize": true,
	"fqdn": true, "mode": true, "port": true, "token": true,
}

func migrateLegacyConfigLayout(configDir string) {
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
		migrateLegacyConfigFile(path)
	}
}

func migrateLegacyConfigFile(path string) {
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
	changed := migrateLegacyServerNode(root)
	if !changed {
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
			index += 2
			continue
		}
		value := server.Content[index+1]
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
	return changed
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
