package tor

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Manager owns the lifecycle of the dedicated Tor Service - start, restart,
// config updates, key rotation, and shutdown - and is safe for concurrent
// use. There is exactly one Manager per running server process.
type Manager struct {
	mu sync.Mutex

	svc         *Service
	cfg         TorConfig
	enabled     bool
	starting    bool
	status      string
	startCancel context.CancelFunc
	startDone   chan struct{}

	configDir         string
	dataDir           string
	monitorCancel     context.CancelFunc
	onBackendListener func(net.Listener)

	vanityCancel   context.CancelFunc
	vanityPrefix   string
	vanityWorkers  int
	vanityStarted  time.Time
	vanityFinished time.Time
	vanityState    string
	vanityAttempts int64
}

type VanityStatus struct {
	State          string   `json:"state"`
	Prefix         string   `json:"prefix"`
	Workers        int      `json:"workers"`
	Attempts       int64    `json:"attempts"`
	Rate           float64  `json:"rate"`
	ElapsedSeconds float64  `json:"elapsed_seconds"`
	Candidates     []string `json:"candidates"`
}

// global holds the process-wide Manager instance so packages that cannot
// import a dependency cycle back to the composition root (e.g. the
// scheduler's tor_health task) can still reach the running Tor service.
var (
	globalMu sync.RWMutex
	global   *Manager
)

// Set registers m as the process-wide Manager instance. Called once from
// main.go's composition root after the Manager is created.
func Set(m *Manager) {
	globalMu.Lock()
	defer globalMu.Unlock()
	global = m
}

// Get returns the process-wide Manager instance, or nil if Tor was never
// started (e.g. no Tor binary found, or Tor is disabled).
func Get() *Manager {
	globalMu.RLock()
	defer globalMu.RUnlock()
	return global
}

// NewManager creates a Manager bound to the resolved config and data roots.
func NewManager(cfg TorConfig, configDir, dataDir string) *Manager {
	return &Manager{
		cfg:       cfg,
		configDir: configDir,
		dataDir:   dataDir,
		enabled:   true,
		status:    "starting",
	}
}

// onionKeyPath returns the path to the persistent v3 hidden-service key
// under the given {data_dir}.
func onionKeyPath(dataDir string) string {
	return filepath.Join(dataDir, "tor", "site", "hs_ed25519_secret_key")
}

// removeOnionKey deletes the hidden-service key directory so a fresh v3
// address is generated on the next start. Missing files are not an error.
func removeOnionKey(keyPath string) error {
	siteDir := filepath.Dir(keyPath)
	if err := os.RemoveAll(siteDir); err != nil {
		return err
	}
	return os.MkdirAll(siteDir, 0700)
}

// Start starts the dedicated Tor process and hidden service. A missing Tor
// binary or any Tor failure is returned as an error for the caller to log
// as non-fatal - the server must continue running without Tor.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.svc != nil || m.starting {
		m.mu.Unlock()
		return fmt.Errorf("tor already started")
	}
	m.starting = true
	m.status = "starting"
	m.enabled = true
	cfg, configDir, dataDir := m.cfg, m.configDir, m.dataDir
	startCtx, cancelStart := context.WithCancel(ctx)
	done := make(chan struct{})
	m.startCancel = cancelStart
	m.startDone = done
	m.mu.Unlock()

	svc, err := start(startCtx, cfg, configDir, dataDir)
	if err == nil && startCtx.Err() != nil {
		err = startCtx.Err()
	}
	if err != nil && svc != nil {
		_ = svc.Close()
		svc = nil
	}
	cancelStart()
	m.mu.Lock()
	m.starting = false
	m.startCancel = nil
	m.startDone = nil
	close(done)
	if err != nil {
		m.enabled = !errors.Is(err, ErrBinaryNotFound)
		if m.enabled {
			m.status = "unavailable"
		} else {
			m.status = "disabled"
		}
		m.mu.Unlock()
		recordStartFailed(err)
		return err
	}

	m.svc = svc
	m.status = "healthy"
	recordStarted()
	if m.monitorCancel == nil {
		monitorCtx, cancel := context.WithCancel(context.Background())
		m.monitorCancel = cancel
		go m.monitor(monitorCtx)
	}
	backendListener, onBackendListener := svc.backendListener, m.onBackendListener
	m.mu.Unlock()
	if onBackendListener != nil {
		onBackendListener(backendListener)
	}
	return nil
}

// SetBackendListenerHandler registers the HTTP server callback for every
// private PROXY-protocol listener created during Tor start or restart.
func (m *Manager) SetBackendListenerHandler(handler func(net.Listener)) {
	m.mu.Lock()
	m.onBackendListener = handler
	listener := net.Listener(nil)
	if m.svc != nil {
		listener = m.svc.backendListener
	}
	m.mu.Unlock()
	if handler != nil && listener != nil {
		handler(listener)
	}
}

func (m *Manager) monitor(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := m.Ping(); err != nil {
				log.Printf("Tor: control connection lost, restarting: %v", err)
				restartCtx, cancel := context.WithTimeout(ctx, time.Duration(m.ConfigSnapshot().BootstrapTimeout)*time.Second)
				if restartErr := m.Restart(restartCtx); restartErr != nil {
					log.Printf("Tor: restart failed: %v", restartErr)
				}
				cancel()
			}
		}
	}
}

// Restart stops and restarts the dedicated Tor process using the current
// configuration.
func (m *Manager) Restart(ctx context.Context) error {
	m.mu.Lock()
	if m.starting {
		cancelStart, done := m.startCancel, m.startDone
		m.mu.Unlock()
		if cancelStart != nil {
			cancelStart()
		}
		if done != nil {
			<-done
		}
		return m.Restart(ctx)
	}
	svc := m.svc
	m.svc = nil
	m.status = "starting"
	m.mu.Unlock()

	if svc != nil {
		if err := svc.Close(); err != nil {
			log.Printf("Tor: warning, error stopping previous process: %v", err)
		}
	}

	// The process is down for the whole restart window, so the gauges must
	// report that until the following Start succeeds.
	recordStopped()

	return m.Start(ctx)
}

// UpdateConfig applies new settings and restarts Tor to pick them up. The
// torrc on disk is regenerated to match the new configuration.
func (m *Manager) UpdateConfig(ctx context.Context, cfg TorConfig) error {
	m.mu.Lock()
	m.cfg = cfg
	m.mu.Unlock()
	return m.Restart(ctx)
}

// RegenerateAddress discards the current hidden-service key, forcing a new
// v3 onion address to be generated on the next restart, and returns it.
func (m *Manager) RegenerateAddress(ctx context.Context) (string, error) {
	m.mu.Lock()
	svc := m.svc
	m.svc = nil
	dataDir := m.dataDir
	m.mu.Unlock()

	if svc != nil {
		if err := svc.Close(); err != nil {
			log.Printf("Tor: warning, error stopping previous process: %v", err)
		}
	}

	// The process is down for the whole restart window, so the gauges must
	// report that until the following Start succeeds.
	recordStopped()

	if err := removeOnionKey(onionKeyPath(dataDir)); err != nil {
		return "", fmt.Errorf("failed to remove existing onion key: %w", err)
	}

	if err := m.Start(ctx); err != nil {
		return "", err
	}

	return m.OnionAddress(), nil
}

// ApplyKeys imports an operator-supplied ed25519 private key blob so the
// hidden service takes on a specific (e.g. vanity) .onion address, and
// restarts Tor to apply it.
func (m *Manager) ApplyKeys(ctx context.Context, keyBlob []byte) (string, error) {
	m.mu.Lock()
	svc := m.svc
	m.svc = nil
	dataDir := m.dataDir
	m.mu.Unlock()

	if svc != nil {
		if err := svc.Close(); err != nil {
			log.Printf("Tor: warning, error stopping previous process: %v", err)
		}
	}

	// The process is down for the whole restart window, so the gauges must
	// report that until the following Start succeeds.
	recordStopped()

	if err := ensureTorFile(onionKeyPath(dataDir), keyBlob); err != nil {
		return "", fmt.Errorf("failed to save imported onion key: %w", err)
	}

	if err := m.Start(ctx); err != nil {
		return "", err
	}

	return m.OnionAddress(), nil
}

type InvalidKeyDirectoryError struct{ Message string }

func (e *InvalidKeyDirectoryError) Error() string { return e.Message }

func (m *Manager) ApplyKeyDirectory(ctx context.Context, sourceDir, expectedAddress string) (string, error) {
	if !filepath.IsAbs(sourceDir) {
		return "", &InvalidKeyDirectoryError{Message: "key directory path must be absolute"}
	}
	dirInfo, err := os.Lstat(sourceDir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return "", &InvalidKeyDirectoryError{Message: "key directory is missing or unsafe"}
	}
	files := map[string][]byte{}
	for _, name := range []string{"hs_ed25519_secret_key", "hs_ed25519_public_key", "hostname"} {
		path := filepath.Join(sourceDir, name)
		info, statErr := os.Lstat(path)
		if statErr != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return "", &InvalidKeyDirectoryError{Message: fmt.Sprintf("key directory is missing a regular %s file", name)}
		}
		contents, readErr := os.ReadFile(path)
		if readErr != nil {
			return "", &InvalidKeyDirectoryError{Message: fmt.Sprintf("cannot read %s", name)}
		}
		files[name] = contents
	}
	secretHeader := []byte("== ed25519v1-secret: type0 ==")
	publicHeader := []byte("== ed25519v1-public: type0 ==")
	if len(files["hs_ed25519_secret_key"]) != len(secretHeader)+64 || !strings.HasPrefix(string(files["hs_ed25519_secret_key"]), string(secretHeader)) {
		return "", &InvalidKeyDirectoryError{Message: "secret key file has an invalid Tor format"}
	}
	if len(files["hs_ed25519_public_key"]) != len(publicHeader)+32 || !strings.HasPrefix(string(files["hs_ed25519_public_key"]), string(publicHeader)) {
		return "", &InvalidKeyDirectoryError{Message: "public key file has an invalid Tor format"}
	}
	address := strings.TrimSpace(string(files["hostname"]))
	if !onionHostnamePattern.MatchString(address) || expectedAddress != "" && address != expectedAddress {
		return "", &InvalidKeyDirectoryError{Message: "hostname does not match the candidate address"}
	}

	m.mu.Lock()
	svc := m.svc
	m.svc = nil
	dataDir := m.dataDir
	m.mu.Unlock()
	if svc != nil {
		if err := svc.Close(); err != nil {
			log.Printf("Tor: warning, error stopping previous process: %v", err)
		}
	}
	recordStopped()
	if err := removeOnionKey(onionKeyPath(dataDir)); err != nil {
		return "", fmt.Errorf("replace live Tor key directory: %w", err)
	}
	for name, contents := range files {
		if err := ensureTorFile(filepath.Join(dataDir, "tor", "site", name), contents); err != nil {
			return "", fmt.Errorf("install Tor key file %s: %w", name, err)
		}
	}
	if err := m.Start(ctx); err != nil {
		return "", err
	}
	actualAddress := m.OnionAddress()
	if actualAddress != address {
		_ = m.Close()
		log.Printf("ERROR Tor: published hostname %s does not match imported candidate %s", actualAddress, address)
		return "", fmt.Errorf("tor published %s after importing keys for %s", actualAddress, address)
	}
	return actualAddress, nil
}

// ConfigSnapshot returns a copy of the Manager's current TorConfig, for
// read-only inspection (e.g. the internal /server/tor/status and
// /server/tor/validate handlers).
func (m *Manager) ConfigSnapshot() TorConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg
}

func (m *Manager) StatusDetails() (pid int, version string, bootstrapPercent int, circuitEstablished bool) {
	m.mu.Lock()
	svc := m.svc
	m.mu.Unlock()
	if svc == nil {
		return 0, "", 0, false
	}
	return svc.StatusDetails()
}

func defaultVanityWorkers() int {
	workers := runtime.NumCPU() - 1
	if workers < 1 {
		return 1
	}
	return workers
}

func (m *Manager) StartVanitySearch(prefix string, workers int) error {
	if err := ValidateVanityPrefix(prefix); err != nil {
		return err
	}
	cpuCount := runtime.NumCPU()
	if workers == 0 {
		workers = defaultVanityWorkers()
	}
	if workers < 1 || workers > cpuCount {
		return fmt.Errorf("workers must be between 1 and %d", cpuCount)
	}

	m.mu.Lock()
	if m.vanityCancel != nil {
		runningPrefix := m.vanityPrefix
		m.mu.Unlock()
		return &VanitySearchRunningError{Prefix: runningPrefix}
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.vanityCancel = cancel
	m.vanityPrefix = strings.ToLower(prefix)
	m.vanityWorkers = workers
	m.vanityStarted = time.Now()
	m.vanityFinished = time.Time{}
	m.vanityState = "running"
	atomic.StoreInt64(&m.vanityAttempts, 0)
	m.mu.Unlock()

	go m.runVanitySearch(ctx, cancel, strings.ToLower(prefix), workers)
	return nil
}

type VanitySearchRunningError struct{ Prefix string }

func (e *VanitySearchRunningError) Error() string {
	return fmt.Sprintf("a vanity search for %s is already running", e.Prefix)
}

func (m *Manager) runVanitySearch(ctx context.Context, cancel context.CancelFunc, prefix string, workers int) {
	var workerGroup sync.WaitGroup
	found := make(chan *VanityResult, 1)
	for range workers {
		workerGroup.Add(1)
		go func() {
			defer workerGroup.Done()
			result, _ := GenerateVanityAddressWithProgress(ctx, prefix, 0, func(attempts int64) {
				atomic.AddInt64(&m.vanityAttempts, attempts)
			})
			if result == nil {
				return
			}
			atomic.AddInt64(&m.vanityAttempts, result.Attempts%1024)
			select {
			case found <- result:
			default:
			}
		}()
	}
	go func() {
		workerGroup.Wait()
		close(found)
	}()

	var result *VanityResult
	select {
	case result = <-found:
		cancel()
	case <-ctx.Done():
	}
	persisted := false
	if result != nil {
		if err := m.persistVanityCandidate(result); err != nil {
			log.Printf("Tor: failed to persist vanity candidate %s: %v", result.Address, err)
		} else {
			persisted = true
		}
	}
	workerGroup.Wait()

	m.mu.Lock()
	m.vanityCancel = nil
	if persisted {
		m.vanityState = "found"
		m.vanityFinished = time.Now()
	} else if len(m.vanityCandidatesLocked()) > 0 {
		m.vanityState = "found"
		m.vanityPrefix = ""
		m.vanityWorkers = 0
		m.vanityStarted = time.Time{}
		m.vanityFinished = time.Time{}
	} else {
		m.vanityState = "idle"
		m.vanityPrefix = ""
		m.vanityWorkers = 0
		m.vanityStarted = time.Time{}
		m.vanityFinished = time.Time{}
	}
	m.mu.Unlock()
}

func (m *Manager) persistVanityCandidate(result *VanityResult) error {
	root := filepath.Join(m.dataDir, "tor", "vanity")
	if err := os.MkdirAll(root, 0700); err != nil {
		return fmt.Errorf("create candidate directory: %w", err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		return fmt.Errorf("secure candidate directory: %w", err)
	}
	tempDir, err := os.MkdirTemp(root, ".candidate-")
	if err != nil {
		return fmt.Errorf("create temporary candidate directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(tempDir) }()
	files := map[string][]byte{
		"hs_ed25519_secret_key": result.Blob,
		"hs_ed25519_public_key": result.Public,
		"hostname":              []byte(result.Address + "\n"),
	}
	for name, contents := range files {
		if err := os.WriteFile(filepath.Join(tempDir, name), contents, 0600); err != nil {
			return fmt.Errorf("write candidate file: %w", err)
		}
	}
	address := strings.TrimSuffix(result.Address, ".onion")
	if err := os.Rename(tempDir, filepath.Join(root, address)); err != nil {
		return fmt.Errorf("publish candidate directory: %w", err)
	}
	return nil
}

func (m *Manager) vanityCandidatesLocked() []string {
	root := filepath.Join(m.dataDir, "tor", "vanity")
	entries, err := os.ReadDir(root)
	if err != nil {
		return []string{}
	}
	candidates := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		contents, err := os.ReadFile(filepath.Join(root, entry.Name(), "hostname"))
		if err == nil && onionHostnamePattern.MatchString(strings.TrimSpace(string(contents))) {
			candidates = append(candidates, strings.TrimSpace(string(contents)))
		}
	}
	sort.Strings(candidates)
	return candidates
}

func (m *Manager) VanityStatus() VanityStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	status := VanityStatus{
		State:      m.vanityState,
		Prefix:     m.vanityPrefix,
		Workers:    m.vanityWorkers,
		Attempts:   atomic.LoadInt64(&m.vanityAttempts),
		Candidates: m.vanityCandidatesLocked(),
	}
	if status.State == "" {
		status.State = "idle"
	}
	if status.State == "idle" && len(status.Candidates) == 0 {
		return VanityStatus{State: "idle"}
	}
	if !m.vanityStarted.IsZero() {
		elapsed := time.Since(m.vanityStarted)
		if !m.vanityFinished.IsZero() {
			elapsed = m.vanityFinished.Sub(m.vanityStarted)
		}
		status.ElapsedSeconds = elapsed.Seconds()
		if status.ElapsedSeconds > 0 {
			status.Rate = float64(status.Attempts) / status.ElapsedSeconds
		}
	}
	if status.State == "idle" && len(status.Candidates) > 0 {
		status.State = "found"
	}
	return status
}

func (m *Manager) StopVanity() bool {
	m.mu.Lock()
	cancel := m.vanityCancel
	m.mu.Unlock()
	if cancel == nil {
		return false
	}
	cancel()
	return true
}

type VanityCandidateError struct {
	Candidates []string
	Ambiguous  bool
}

func (e *VanityCandidateError) Error() string {
	if e.Ambiguous {
		return "vanity address prefix matches multiple candidates"
	}
	return "no vanity address candidate matches the requested address"
}

func (m *Manager) ApplyVanity(ctx context.Context, prefix string) (string, error) {
	m.mu.Lock()
	candidates := m.vanityCandidatesLocked()
	m.mu.Unlock()
	matches := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if prefix == "" || strings.HasPrefix(candidate, prefix) {
			matches = append(matches, candidate)
		}
	}
	if len(matches) != 1 {
		ambiguous := len(matches) > 1
		if len(matches) == 0 {
			matches = candidates
		}
		return "", &VanityCandidateError{Candidates: matches, Ambiguous: ambiguous}
	}
	address := matches[0]
	path := filepath.Join(m.dataDir, "tor", "vanity", strings.TrimSuffix(address, ".onion"))
	if _, err := m.ApplyKeyDirectory(ctx, path, address); err != nil {
		return "", err
	}
	if err := os.RemoveAll(path); err != nil {
		return "", fmt.Errorf("remove applied vanity candidate: %w", err)
	}
	return address, nil
}

// OnionAddress returns the current hidden service's .onion address, or ""
// if Tor is not running.
func (m *Manager) OnionAddress() string {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.svc == nil || m.status != "healthy" {
		return ""
	}
	return m.svc.OnionAddress()
}

// GetHTTPClient returns an *http.Client, optionally routed through Tor. See
// Service.GetHTTPClient.
func (m *Manager) GetHTTPClient(useTor bool) *http.Client {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.svc == nil {
		return &http.Client{}
	}
	return m.svc.GetHTTPClient(useTor)
}

// Ping checks the running Tor control connection is still responsive. It
// returns an error (never panics) when Tor was never started.
func (m *Manager) Ping() error {
	m.mu.Lock()
	svc := m.svc
	m.mu.Unlock()

	if svc == nil {
		return fmt.Errorf("tor not running")
	}

	err := svc.Ping()
	m.mu.Lock()
	if err != nil {
		m.status = "unavailable"
	} else if m.svc == svc {
		m.status = "healthy"
	}
	m.mu.Unlock()
	recordHealth(err)
	return err
}

// Running reports whether the dedicated Tor process is currently active.
func (m *Manager) Running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.svc != nil && m.status == "healthy"
}

// StatusSnapshot returns Tor's fixed health state without waiting for bootstrap.
func (m *Manager) StatusSnapshot() (enabled, running bool, status, hostname string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.svc != nil && m.status == "healthy" {
		hostname = m.svc.OnionAddress()
	}
	return m.enabled, m.svc != nil && m.status == "healthy", m.status, hostname
}

// BackendListener returns the private Tor-only listener after successful start.
func (m *Manager) BackendListener() net.Listener {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.svc == nil {
		return nil
	}
	return m.svc.backendListener
}

// Close stops the dedicated Tor process, if running.
func (m *Manager) Close() error {
	m.StopVanity()
	m.mu.Lock()
	svc := m.svc
	m.svc = nil
	m.status = "unavailable"
	startCancel, startDone := m.startCancel, m.startDone
	cancel := m.monitorCancel
	m.monitorCancel = nil
	m.mu.Unlock()
	if startCancel != nil {
		startCancel()
	}
	if startDone != nil {
		<-startDone
		m.mu.Lock()
		svc = m.svc
		m.svc = nil
		m.mu.Unlock()
	}
	if cancel != nil {
		cancel()
	}

	recordStopped()

	if svc == nil {
		return nil
	}
	return svc.Close()
}
