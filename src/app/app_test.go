package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/database"
	"github.com/apimgr/api/src/mode"
	"github.com/apimgr/api/src/paths"
	"github.com/apimgr/api/src/pidfile"
	"github.com/apimgr/api/src/sysservice"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestHelpOutputDocumentsExitCodes(t *testing.T) {
	previousLang := mode.GetLang()
	mode.SetLang("en")
	t.Cleanup(func() { mode.SetLang(previousLang) })

	serverHelp := captureHelpOutput(t, func() { printHelp("api") })
	detailedHelp := strings.Index(serverHelp, "Run 'api <flag> --help' for detailed help on any command flag.")
	exitCodes := strings.Index(serverHelp, "Exit Codes (")
	require.GreaterOrEqual(t, detailedHelp, 0)
	require.Greater(t, exitCodes, detailedHelp)
	require.Contains(t, serverHelp, "65 invalid input")
	require.Contains(t, serverHelp, "66 not found")
	require.Contains(t, serverHelp, "69 service unavailable")
	require.Contains(t, serverHelp, "74 I/O error")
	require.Contains(t, serverHelp, "75 temporary failure, retry")
	require.Contains(t, serverHelp, "77 permission denied")
	require.Contains(t, serverHelp, "78 configuration cannot be used")
	require.True(t, strings.HasSuffix(strings.TrimSpace(serverHelp), "78 configuration cannot be used"))

	maintenanceHelp := captureHelpOutput(t, func() { printMaintenanceHelp("api") })
	require.Contains(t, maintenanceHelp, "65 invalid input")
	require.Contains(t, maintenanceHelp, "66 not found")
	require.Contains(t, maintenanceHelp, "69 required service unavailable")
	require.Contains(t, maintenanceHelp, "74 I/O error")
	require.Contains(t, maintenanceHelp, "75 temporary failure, retry")
	require.Contains(t, maintenanceHelp, "77 permission denied")
	require.True(t, strings.HasSuffix(strings.TrimSpace(maintenanceHelp), "78 configuration cannot be used"))

	complianceHelp := captureHelpOutput(t, func() { printDataComplianceHelp("api") })
	require.Contains(t, complianceHelp, "65 invalid input")
	require.Contains(t, complianceHelp, "66 not found")
	require.True(t, strings.HasSuffix(strings.TrimSpace(complianceHelp), "78 configuration cannot be used"))

	updateHelp := captureHelpOutput(t, func() { printUpdateHelp("api") })
	require.Contains(t, updateHelp, "65 invalid input")
	require.Contains(t, updateHelp, "69 update service unavailable")
	require.Contains(t, updateHelp, "74 I/O error")
	require.Contains(t, updateHelp, "77 permission denied")
	require.Contains(t, updateHelp, "78 invalid configuration")

	for name, help := range map[string]string{
		"tor":       captureHelpOutput(t, func() { printTorHelp("api") }),
		"scheduler": captureHelpOutput(t, func() { require.Zero(t, printSchedulerHelp("api")) }),
		"security":  captureHelpOutput(t, func() { printSecurityMaintenanceHelp("api") }),
	} {
		require.Containsf(t, help, "65 invalid input", "%s help is missing input code", name)
		require.Containsf(t, help, "66", "%s help is missing not-found code", name)
	}

	serviceHelp := captureHelpOutput(t, func() { printServiceHelp("api") })
	require.Contains(t, serviceHelp, "69 required service or resource unavailable")
	require.True(t, strings.HasSuffix(strings.TrimSpace(serviceHelp), "77 permission denied or authentication failed"))
}

func TestServiceFailureExitCodeUsesSpecificCode(t *testing.T) {
	require.Equal(t, exNoPerm, serviceFailureExitCode(sysservice.ErrInsufficientPrivileges))
	require.Equal(t, exUnavailable, serviceFailureExitCode(sysservice.ErrAccountToolsUnavailable))
	require.Equal(t, 1, serviceFailureExitCode(errors.New("service failed")))
}

func TestIOFailureExitCodeDistinguishesPermission(t *testing.T) {
	require.Equal(t, exNoPerm, ioFailureExitCode(os.ErrPermission))
	require.Equal(t, exIOErr, ioFailureExitCode(errors.New("disk full")))
	require.Equal(t, 1, startupPIDFailureExitCode(fmt.Errorf("already running: %w", pidfile.ErrAlreadyRunning)))
	require.Equal(t, exNoPerm, startupPIDFailureExitCode(os.ErrPermission))
	require.Equal(t, exIOErr, startupPIDFailureExitCode(errors.New("disk full")))
}

func TestUpdateFailureExitCodeDistinguishesAvailabilityAndIO(t *testing.T) {
	require.Equal(t, exUnavailable, updateFailureExitCode(errors.New("release service unavailable")))
	require.Equal(t, exNoPerm, updateFailureExitCode(os.ErrPermission))
	require.Equal(t, exIOErr, updateFailureExitCode(&os.PathError{Op: "write", Path: "update", Err: errors.New("disk failure")}))
}

func TestStatusResponseKeepsErrorsOnStderr(t *testing.T) {
	previousLang := mode.GetLang()
	mode.SetLang("en")
	t.Cleanup(func() { mode.SetLang(previousLang) })

	t.Run("healthy status is stdout only", func(t *testing.T) {
		response := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"healthy"}`))}
		var stdout, stderr bytes.Buffer
		require.Zero(t, statusResponseExitCode(response, "64580", "/etc/api/server.yml", &stdout, &stderr))
		require.Contains(t, stdout.String(), "Service is running")
		require.Empty(t, stderr.String())
	})

	t.Run("unhealthy report stays on stdout and reason on stderr", func(t *testing.T) {
		response := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader(`{"status":"unhealthy"}`))}
		var stdout, stderr bytes.Buffer
		require.Equal(t, 1, statusResponseExitCode(response, "64580", "/etc/api/server.yml", &stdout, &stderr))
		require.Contains(t, stdout.String(), "Service is degraded or unhealthy")
		require.Contains(t, stderr.String(), "health endpoint reports unhealthy")
	})

	t.Run("unexpected HTTP status is a failed query", func(t *testing.T) {
		response := &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}
		var stdout, stderr bytes.Buffer
		require.Equal(t, 1, statusResponseExitCode(response, "64580", "/etc/api/server.yml", &stdout, &stderr))
		require.Contains(t, stdout.String(), "Service status: unknown")
		require.Contains(t, stderr.String(), "health endpoint returned HTTP 404")
	})
}

func TestStatusResponseWriteFailureReturnsFailure(t *testing.T) {
	previousLang := mode.GetLang()
	mode.SetLang("en")
	t.Cleanup(func() { mode.SetLang(previousLang) })

	t.Run("stdout failure", func(t *testing.T) {
		response := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"healthy"}`))}
		var stderr bytes.Buffer
		require.Equal(t, 1, statusResponseExitCode(response, "64580", "/etc/api/server.yml", failingOutputWriter{}, &stderr))
		require.Contains(t, stderr.String(), "could not write status output: io: read/write on closed pipe")
	})

	t.Run("stderr failure", func(t *testing.T) {
		response := &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}
		var stdout bytes.Buffer
		require.Equal(t, 1, statusResponseExitCode(response, "64580", "/etc/api/server.yml", &stdout, failingOutputWriter{}))
	})
}

type failingOutputWriter struct{}

func (failingOutputWriter) Write([]byte) (int, error) {
	return 0, io.ErrClosedPipe
}

func TestCLIOutputWriteFailureReturnsError(t *testing.T) {
	err := writeCLIOutput(failingOutputWriter{}, "prompt")
	require.ErrorIs(t, err, io.ErrClosedPipe)
}

func TestRestoredBackupPasswordUsesRequiredEnvironmentVariable(t *testing.T) {
	key := strings.ToUpper(paths.ProjectName) + "_BACKUP_PASSWORD_NEW"
	t.Setenv(key, "new-scheduled-backup-secret")

	password, err := restoredBackupPassword()
	require.NoError(t, err)
	require.Equal(t, "new-scheduled-backup-secret", password)

	t.Setenv(key, "")
	password, err = restoredBackupPassword()
	require.Error(t, err)
	require.Empty(t, password)
	require.Equal(t, exDataErr, backupFailureExitCode(err))
}

func captureHelpOutput(t *testing.T, write func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	previousStdout := os.Stdout
	os.Stdout = writer
	defer func() {
		os.Stdout = previousStdout
		_ = reader.Close()
		_ = writer.Close()
	}()

	write()
	require.NoError(t, writer.Close())
	os.Stdout = previousStdout
	output, err := io.ReadAll(reader)
	require.NoError(t, err)
	return string(output)
}

func TestExitCodeUsesTwoForUsageErrors(t *testing.T) {
	err := &ExitError{Code: exUsage, Err: errors.New("invalid argument")}
	if got := ExitCode(err); got != 2 {
		t.Fatalf("ExitCode() = %d, want 2 for a usage error", got)
	}
}

func TestShouldDaemonizeManuallyOnlyWithoutServiceManager(t *testing.T) {
	for _, test := range []struct {
		name      string
		requested bool
		container bool
		manager   sysservice.ServiceType
		service   bool
		want      bool
	}{
		{name: "manual request", requested: true, manager: sysservice.ServiceUnknown, want: runtime.GOOS != "windows"},
		{name: "systemd service manager", requested: true, manager: sysservice.ServiceSystemd},
		{name: "OpenRC service manager", requested: true, manager: sysservice.ServiceOpenRC},
		{name: "runit service manager", requested: true, manager: sysservice.ServiceRunit},
		{name: "s6 service manager", requested: true, manager: sysservice.ServiceS6},
		{name: "launchd service manager", requested: true, manager: sysservice.ServiceLaunchd},
		{name: "BSD rc service manager", requested: true, manager: sysservice.ServiceBSDRC},
		{name: "SysV service manager", requested: true, manager: sysservice.ServiceSysVinit},
		{name: "container", requested: true, container: true, manager: sysservice.ServiceUnknown},
		{name: "service invocation", requested: true, manager: sysservice.ServiceUnknown, service: true},
		{name: "not requested", manager: sysservice.ServiceUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := shouldDaemonizeManually(test.requested, test.container, test.manager, test.service); got != test.want {
				t.Fatalf("shouldDaemonizeManually() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestIsServiceManagerContext(t *testing.T) {
	for _, test := range []struct {
		name         string
		parentPID    int
		invocationID string
		rcService    string
		svDir        string
		s6Logging    string
		want         bool
	}{
		{name: "ordinary manual process"},
		{name: "init parent", parentPID: 1, want: true},
		{name: "systemd", invocationID: "unit", want: true},
		{name: "OpenRC", rcService: "api", want: true},
		{name: "runit", svDir: "/run/service", want: true},
		{name: "s6", s6Logging: "1", want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := isServiceManagerContext(test.parentPID, test.invocationID, test.rcService, test.svDir, test.s6Logging)
			if got != test.want {
				t.Fatalf("isServiceManagerContext() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestListenTCPAcceptsBracketedIPv6Wildcard(t *testing.T) {
	listener, address, err := listenTCP("[::]", "0")
	require.NoError(t, err)
	require.NotNil(t, listener)
	t.Cleanup(func() { require.NoError(t, listener.Close()) })
	require.Contains(t, []string{"::", "0.0.0.0"}, address)
	_, ok := listener.Addr().(*net.TCPAddr)
	require.True(t, ok)
}

func TestResumeEncryptionKeyRotationRecoversBeforeConfigSwitch(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	paths.SetApplicationPathOverrides(configDir, dataDir, t.TempDir())
	t.Setenv("DATABASE_DIR", filepath.Join(dataDir, "db"))
	require.NoError(t, database.InitDatabase(config.DatabaseConfig{Driver: "sqlite"}, dataDir))
	t.Cleanup(func() {
		require.NoError(t, database.Close())
	})

	ctx := context.Background()
	oldKey := []byte("0123456789abcdef0123456789abcdef")
	newKey := []byte("abcdef0123456789abcdef0123456789")
	oldKeyEncoded := base64.StdEncoding.EncodeToString(oldKey)
	newKeyEncoded := base64.StdEncoding.EncodeToString(newKey)
	credential, err := config.EncryptDNSCredential("dns-api-secret", oldKeyEncoded)
	require.NoError(t, err)

	storedConfig := &config.ServerConfig{}
	storedConfig.Server.Security.EncryptionKey = oldKeyEncoded
	storedConfig.Server.Security.EncryptionKeyVersion = 1
	storedConfig.Server.SSL.LetsEncrypt.DNSCredentials = map[string]string{
		"CF_DNS_API_TOKEN": credential,
	}
	require.NoError(t, config.Save(storedConfig))

	until := time.Now().UTC().Add(time.Hour)
	require.NoError(t, database.StorePendingEncryptionKey(ctx, oldKey, newKey, until))
	require.NoError(t, database.StorePreviousEncryptionKey(ctx, oldKey, newKey, until))

	loadedConfig, err := config.Load(nil)
	require.NoError(t, err)
	require.Equal(t, oldKeyEncoded, loadedConfig.Server.Security.EncryptionKey)
	require.Equal(t, "dns-api-secret", loadedConfig.Server.SSL.LetsEncrypt.DNSCredentials["CF_DNS_API_TOKEN"])

	require.NoError(t, resumeEncryptionKeyRotation(ctx, loadedConfig))
	require.Equal(t, newKeyEncoded, loadedConfig.Server.Security.EncryptionKey)
	require.Equal(t, "dns-api-secret", loadedConfig.Server.SSL.LetsEncrypt.DNSCredentials["CF_DNS_API_TOKEN"])

	reloadedConfig, err := config.Load(nil)
	require.NoError(t, err)
	require.Equal(t, newKeyEncoded, reloadedConfig.Server.Security.EncryptionKey)
	require.Equal(t, "dns-api-secret", reloadedConfig.Server.SSL.LetsEncrypt.DNSCredentials["CF_DNS_API_TOKEN"])

	secretsFile, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	require.NoError(t, err)
	var secrets struct {
		SSL struct {
			LetsEncrypt struct {
				DNSCredentials map[string]string `yaml:"dns_credentials"`
			} `yaml:"letsencrypt"`
		} `yaml:"ssl"`
	}
	require.NoError(t, yaml.Unmarshal(secretsFile, &secrets))
	sealedCredential := secrets.SSL.LetsEncrypt.DNSCredentials["CF_DNS_API_TOKEN"]
	require.Contains(t, sealedCredential, "enc:v1:")
	plain, err := config.DecryptDNSCredential(sealedCredential, newKeyEncoded, "")
	require.NoError(t, err)
	require.Equal(t, "dns-api-secret", plain)
	_, err = config.DecryptDNSCredential(sealedCredential, oldKeyEncoded, "")
	require.Error(t, err)

	retainedPrevious, err := database.LoadPreviousEncryptionKey(ctx, newKey, time.Now().UTC())
	require.NoError(t, err)
	require.Equal(t, oldKey, retainedPrevious)
	_, _, err = database.LoadPendingEncryptionKey(ctx, oldKey, time.Now().UTC())
	require.ErrorIs(t, err, database.ErrSecretNotFound)
}

func TestRunServesAndShutsDownWithInjectedListener(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	logDir := t.TempDir()
	t.Setenv("CONFIG_DIR", configDir)
	t.Setenv("DATA_DIR", dataDir)
	t.Setenv("LOG_DIR", logDir)
	t.Setenv("CACHE_DIR", t.TempDir())
	t.Setenv("BACKUP_DIR", t.TempDir())
	t.Setenv("DATABASE_DIR", filepath.Join(dataDir, "db"))
	paths.SetApplicationPathOverrides(configDir, dataDir, logDir)
	paths.InitCache(t.TempDir())
	paths.InitBackup(t.TempDir())
	cfg, err := config.Load(nil)
	require.NoError(t, err)
	cfg.Server.Address = "127.0.0.1"
	cfg.Server.Port = "0"
	cfg.Server.Database.Driver = "sqlite"
	cfg.Server.Token = "test-only-operator-token"
	cfg.Server.GeoIP.Enabled = false
	cfg.Server.Tor.Expose = false
	cfg.Server.I2P.Enabled = false
	cfg.Server.Notifications.Email.SMTP.Host = "127.0.0.1"
	cfg.Server.Notifications.Email.SMTP.Port = 1

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ready := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- run(ctx, cfg, listener, ready) }()

	select {
	case <-ready:
	case <-time.After(15 * time.Second):
		cancel()
		t.Fatal("server did not become ready")
	}
	response, err := http.Get("http://" + listener.Addr().String() + "/server/healthz")
	require.NoError(t, err)
	_ = response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)

	cancel()
	select {
	case err := <-result:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("server did not stop after context cancellation")
	}
}

func TestRunImportsDNSCredentialFileAtStartupAndLeavesFileUnchanged(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	logDir := t.TempDir()
	t.Setenv("CONFIG_DIR", configDir)
	t.Setenv("DATA_DIR", dataDir)
	t.Setenv("LOG_DIR", logDir)
	t.Setenv("CACHE_DIR", t.TempDir())
	t.Setenv("BACKUP_DIR", t.TempDir())
	t.Setenv("DATABASE_DIR", filepath.Join(dataDir, "db"))
	paths.SetApplicationPathOverrides(configDir, dataDir, logDir)
	paths.InitCache(t.TempDir())
	paths.InitBackup(t.TempDir())
	sslDir := filepath.Join(configDir, "ssl")
	require.NoError(t, os.MkdirAll(sslDir, 0700))
	keyPath := filepath.Join(sslDir, "dns.key")
	firstKey := []byte(`key "first." { algorithm hmac-sha256.; secret "c2VjcmV0"; };`)
	require.NoError(t, os.WriteFile(keyPath, firstKey, 0600))
	configSource := []byte("ssl:\n  letsencrypt:\n    dns_credentials:\n      DNSUPDATE_TSIG_FILE: dns.key\n")
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "server.yml"), configSource, 0600))

	startAndStop := func() {
		cfg, err := config.Load(nil)
		require.NoError(t, err)
		cfg.Server.Address = "127.0.0.1"
		cfg.Server.Port = "0"
		cfg.Server.Database.Driver = "sqlite"
		cfg.Server.Token = "test-only-operator-token"
		cfg.Server.GeoIP.Enabled = false
		cfg.Server.Tor.Expose = false
		cfg.Server.I2P.Enabled = false
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		ready := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		go func() { result <- run(ctx, cfg, listener, ready) }()
		select {
		case <-ready:
		case <-time.After(15 * time.Second):
			cancel()
			t.Fatal("server did not become ready")
		}
		cancel()
		select {
		case err := <-result:
			require.NoError(t, err)
		case <-time.After(30 * time.Second):
			t.Fatal("server did not stop after context cancellation")
		}
	}

	startAndStop()
	loaded, err := config.Load(nil)
	require.NoError(t, err)
	require.Equal(t, "first.", loaded.Server.SSL.LetsEncrypt.DNSCredentials["DNSUPDATE_TSIG_KEY"])
	stored, err := os.ReadFile(keyPath)
	require.NoError(t, err)
	require.Equal(t, firstKey, stored)

	secondKey := []byte(`key "second." { algorithm hmac-sha512.; secret "bmV3LXNlY3JldA=="; };`)
	require.NoError(t, os.WriteFile(keyPath, secondKey, 0600))
	startAndStop()
	loaded, err = config.Load(nil)
	require.NoError(t, err)
	require.Equal(t, "second.", loaded.Server.SSL.LetsEncrypt.DNSCredentials["DNSUPDATE_TSIG_KEY"])
	require.Equal(t, "hmac-sha512.", loaded.Server.SSL.LetsEncrypt.DNSCredentials["DNSUPDATE_TSIG_ALGORITHM"])
	stored, err = os.ReadFile(keyPath)
	require.NoError(t, err)
	require.Equal(t, secondKey, stored)
}
