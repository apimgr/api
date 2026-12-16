package config

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/apimgr/api/src/paths"
)

var dropInLayoutWarning sync.Once
var serverYAMLWarning sync.Once
var privateConfigWarningMu sync.Mutex
var privateConfigWarnings = map[string]struct{}{}

func configDropInDir(configDir string) string {
	current := filepath.Join(configDir, "server.d")
	legacy := filepath.Join(configDir, "yaml.d")
	_, currentErr := os.Lstat(current)
	_, legacyErr := os.Lstat(legacy)
	if os.IsNotExist(currentErr) && legacyErr == nil {
		if err := os.Rename(legacy, current); err == nil {
			return current
		}
		dropInLayoutWarning.Do(func() {
			log.Printf("Warning: cannot rename yaml.d to server.d; reading the legacy drop-in directory read-only")
		})
		return legacy
	}
	if currentErr == nil && legacyErr == nil {
		dropInLayoutWarning.Do(func() {
			log.Printf("Warning: server.d exists; ignoring legacy yaml.d")
		})
	}
	return current
}

func migrateServerYAML(configDir string) {
	current := filepath.Join(configDir, "server.yml")
	legacy := filepath.Join(configDir, "server.yaml")
	if _, err := os.Lstat(current); err == nil {
		return
	}
	if _, err := os.Lstat(legacy); err != nil {
		return
	}
	if err := os.Rename(legacy, current); err != nil {
		serverYAMLWarning.Do(func() {
			log.Printf("Warning: cannot rename server.yaml to server.yml: %v", err)
		})
	}
}

func enforcePrivateConfigFile(path string, allowContainedSymlink bool) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat configuration file %s: %w", path, err)
	}
	resolved := path
	if info.Mode()&os.ModeSymlink != 0 {
		if !allowContainedSymlink {
			return fmt.Errorf("configuration file %s must not be a symlink", path)
		}
		resolved, err = filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("resolve configuration file %s: %w", path, err)
		}
		base, baseErr := filepath.EvalSymlinks(filepath.Dir(path))
		relative, relErr := filepath.Rel(base, resolved)
		if baseErr != nil || relErr != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
			return fmt.Errorf("configuration symlink %s must target a file inside server.d", path)
		}
		info, err = os.Stat(resolved)
	}
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("configuration file %s must be a regular file", path)
	}
	if err := enforcePrivateConfigMode(path, resolved, info.Mode().Perm(), os.Chmod); err != nil {
		return err
	}
	return nil
}

func enforcePrivateConfigMode(path, resolved string, mode os.FileMode, chmod func(string, os.FileMode) error) error {
	if mode == 0600 {
		return nil
	}
	if err := chmod(resolved, 0600); err != nil {
		if mode.Perm()&0077 != 0 {
			return fmt.Errorf("configuration file %s must have mode 0600: %w", path, err)
		}
		privateConfigWarningMu.Lock()
		if _, warned := privateConfigWarnings[path]; !warned {
			privateConfigWarnings[path] = struct{}{}
			log.Printf("Warning: configuration file %s is private but could not be changed to mode 0600: %v", path, err)
		}
		privateConfigWarningMu.Unlock()
	}
	return nil
}

func enforceDropInPermissions(dir string) error {
	if err := prepareDropInDirectory(dir); err != nil {
		return fmt.Errorf("configuration directory %s must have mode 0700: %w", dir, err)
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read configuration directory %s: %w", dir, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		ext := strings.ToLower(filepath.Ext(name))
		if entry.IsDir() || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".orig") || (ext != ".yml" && ext != ".yaml") {
			continue
		}
		if err := enforcePrivateConfigFile(filepath.Join(dir, name), true); err != nil {
			return err
		}
	}
	return nil
}

// HasSourceFiles reports whether an operator configuration source already exists.
func HasSourceFiles() bool {
	configDir := paths.ConfigDir()
	migrateServerYAML(configDir)
	for _, name := range []string{"server.yml", "secrets.yml"} {
		if _, err := os.Stat(filepath.Join(configDir, name)); err == nil {
			return true
		} else if !os.IsNotExist(err) {
			return true
		}
	}
	dropDir := configDropInDir(configDir)
	entries, err := os.ReadDir(dropDir)
	if err != nil {
		return !os.IsNotExist(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		ext := strings.ToLower(filepath.Ext(name))
		if entry.IsDir() || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".orig") || (ext != ".yml" && ext != ".yaml") {
			continue
		}
		return true
	}
	return false
}
