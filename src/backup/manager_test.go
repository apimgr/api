package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/apimgr/api/src/config"
)

// auditRecorder captures the audit events a Manager emits.
type auditRecorder struct {
	events  []string
	details []map[string]interface{}
}

// record is the AuditFunc handed to the Manager under test.
func (a *auditRecorder) record(event string, details map[string]interface{}) {
	a.events = append(a.events, event)
	a.details = append(a.details, details)
}

// has reports whether an event was emitted.
func (a *auditRecorder) has(event string) bool {
	for _, candidate := range a.events {
		if candidate == event {
			return true
		}
	}
	return false
}

// newTestManager builds a Manager over a temp backup dir with a small source
// tree to archive. The maximum threshold keeps shared runner disk usage out of
// ordinary backup tests; the disk-full test sets its own failing threshold.
func newTestManager(t *testing.T, password string, retention config.BackupRetentionConfig) (*Manager, *auditRecorder, string) {
	t.Helper()

	source := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "server.yml"), []byte("server:\n  port: 8080\n"), 0600))

	recorder := &auditRecorder{}
	manager := NewManager(BackupManagerOptions{
		Dir:              t.TempDir(),
		Sources:          []string{source},
		ExportAppSecrets: func(context.Context) ([]byte, error) { return []byte("[]"), nil },
		Password:         password,
		Retention:        retention,
		DiskThreshold:    100,
		AppVersion:       "1.2.3",
		Audit:            recorder.record,
	})

	return manager, recorder, source
}

// A first daily run creates and verifies a full backup; the incremental is
// skipped because no previous full snapshot exists yet.
func TestManagerRunDailyCreatesAndVerifies(t *testing.T) {
	manager, recorder, _ := newTestManager(t, "", config.BackupRetentionConfig{MaxBackups: 1, MaxTotalSize: "0"})
	now := time.Date(2026, 5, 20, 2, 0, 0, 0, time.UTC)

	require.NoError(t, manager.RunDaily(now))

	assert.FileExists(t, filepath.Join(manager.Dir(), FullBackupName(now, false)))
	assert.NoFileExists(t, filepath.Join(manager.Dir(), DailyIncrementalName(false)))
	assert.True(t, recorder.has(EventCreated))
	assert.False(t, recorder.has(EventDailyUpdated))
	assert.False(t, recorder.has(EventVerificationFailed))
}

func TestSnapshotIncludesAppSecretsAndRedactsOnlyBackupCopy(t *testing.T) {
	configDir := t.TempDir()
	secretsPath := filepath.Join(configDir, "secrets.yml")
	original := []byte("server:\n  token: operator-secret\n  backup:\n    encryption_password: backup-secret\n    other: retained\n")
	require.NoError(t, os.WriteFile(secretsPath, original, 0600))
	manager := NewManager(BackupManagerOptions{
		Dir:     t.TempDir(),
		Sources: []string{secretsPath},
		ExportAppSecrets: func(context.Context) ([]byte, error) {
			return []byte(`[{"name":"installation_secret","value":"encoded","updated_at":"2026-01-02T03:04:05Z"}]`), nil
		},
	})
	options, workspace, err := manager.snapshotSourcesAtRunStart()
	require.NoError(t, err)
	defer func() { _ = os.RemoveAll(workspace) }()
	require.Len(t, options.SnapshotFiles, 2)
	var archiveSecret, appSecret string
	for _, file := range options.SnapshotFiles {
		switch file.ArchivePath {
		case "secrets.yml":
			data, readErr := os.ReadFile(file.Path)
			require.NoError(t, readErr)
			archiveSecret = string(data)
		case "app_secrets.json":
			data, readErr := os.ReadFile(file.Path)
			require.NoError(t, readErr)
			appSecret = string(data)
		}
	}
	require.NotContains(t, archiveSecret, "operator-secret")
	require.NotContains(t, archiveSecret, "backup-secret")
	require.Contains(t, archiveSecret, "other: retained")
	require.Contains(t, appSecret, "installation_secret")
	unchanged, err := os.ReadFile(secretsPath)
	require.NoError(t, err)
	require.Equal(t, original, unchanged)
}

func TestRemoteAppSecretsAreCapturedBeforeFilesystemSources(t *testing.T) {
	sourceDir := t.TempDir()
	sourcePath := filepath.Join(sourceDir, "server.yml")
	require.NoError(t, os.WriteFile(sourcePath, []byte("server: old\n"), 0600))
	manager := NewManager(BackupManagerOptions{
		Dir:     t.TempDir(),
		Sources: []string{sourcePath},
		ExportAppSecrets: func(context.Context) ([]byte, error) {
			return []byte("[]\n"), os.WriteFile(sourcePath, []byte("server: after-db-snapshot\n"), 0600)
		},
	})
	options, workspace, err := manager.snapshotSourcesAtRunStart()
	require.NoError(t, err)
	defer func() { _ = os.RemoveAll(workspace) }()

	var captured []byte
	for _, file := range options.SnapshotFiles {
		if file.ArchivePath == "server.yml" {
			captured, err = os.ReadFile(file.Path)
			require.NoError(t, err)
		}
	}
	assert.Equal(t, []byte("server: after-db-snapshot\n"), captured)
}

func TestManagerRestoreAppliesAppSecretsPayloadAfterVerification(t *testing.T) {
	root := t.TempDir()
	serverYAML := filepath.Join(root, "server.yml")
	secretsJSON := filepath.Join(root, "app_secrets.json")
	require.NoError(t, os.WriteFile(serverYAML, []byte("server: {}\n"), 0600))
	wantSecrets := []byte(`[{"name":"installation_secret","value":"encoded","updated_at":"2026-01-02T03:04:05Z"}]`)
	require.NoError(t, os.WriteFile(secretsJSON, wantSecrets, 0600))
	archive := filepath.Join(t.TempDir(), "restore.tar.gz")
	_, err := CreateWithOptions(archive, CreateOptions{Kind: KindFull, SnapshotFiles: []SnapshotFile{
		{ArchivePath: "server.yml", Path: serverYAML},
		{ArchivePath: "app_secrets.json", Path: secretsJSON},
	}})
	require.NoError(t, err)
	var restored []byte
	output := filepath.Join(t.TempDir(), "config")
	manager := NewManager(BackupManagerOptions{
		Dir:          t.TempDir(),
		RestoreRoots: []string{output},
		RestoreAppSecrets: func(_ context.Context, data []byte) error {
			restored = append([]byte(nil), data...)
			return nil
		},
	})
	require.NoError(t, manager.Restore(Caller{FirstRun: true}, archive, ""))
	require.Equal(t, wantSecrets, restored)
	require.FileExists(t, filepath.Join(output, "server.yml"))
	require.NoFileExists(t, filepath.Join(output, "app_secrets.json"))
}

func TestManagerRestorePersistsBackupPasswordAfterAppSecrets(t *testing.T) {
	root := t.TempDir()
	serverYAML := filepath.Join(root, "server.yml")
	secretsJSON := filepath.Join(root, "app_secrets.json")
	require.NoError(t, os.WriteFile(serverYAML, []byte("server: restored\n"), 0600))
	require.NoError(t, os.WriteFile(secretsJSON, []byte("[]\n"), 0600))
	archive := filepath.Join(t.TempDir(), "restore.tar.gz")
	_, err := CreateWithOptions(archive, CreateOptions{Kind: KindFull, SnapshotFiles: []SnapshotFile{
		{ArchivePath: "server.yml", Path: serverYAML},
		{ArchivePath: "app_secrets.json", Path: secretsJSON},
	}})
	require.NoError(t, err)
	output := t.TempDir()
	order := []string{}
	manager := NewManager(BackupManagerOptions{
		RestoreRoots: []string{output},
		RestoreAppSecrets: func(context.Context, []byte) error {
			order = append(order, "app-secrets")
			return nil
		},
		RestoreBackupPassword: func(context.Context) error {
			order = append(order, "backup-password")
			data, readErr := os.ReadFile(filepath.Join(output, "server.yml"))
			if readErr != nil {
				return readErr
			}
			if string(data) != "server: restored\n" {
				return errors.New("restored file is not installed")
			}
			return nil
		},
	})

	require.NoError(t, manager.Restore(Caller{FirstRun: true}, archive, ""))
	assert.Equal(t, []string{"app-secrets", "backup-password"}, order)
}

func TestManagerRestoreBackupPasswordFailureRollsBackFilesAndAppSecrets(t *testing.T) {
	root := t.TempDir()
	serverYAML := filepath.Join(root, "server.yml")
	secretsJSON := filepath.Join(root, "app_secrets.json")
	require.NoError(t, os.WriteFile(serverYAML, []byte("server: restored\n"), 0600))
	require.NoError(t, os.WriteFile(secretsJSON, []byte("[]\n"), 0600))
	archive := filepath.Join(t.TempDir(), "restore.tar.gz")
	_, err := CreateWithOptions(archive, CreateOptions{Kind: KindFull, SnapshotFiles: []SnapshotFile{
		{ArchivePath: "server.yml", Path: serverYAML},
		{ArchivePath: "app_secrets.json", Path: secretsJSON},
	}})
	require.NoError(t, err)
	output := t.TempDir()
	serverPath := filepath.Join(output, "server.yml")
	require.NoError(t, os.WriteFile(serverPath, []byte("server: original\n"), 0600))
	rollbackCalled := false
	passwordCallbackCalled := false
	passwordErr := errors.New("password persistence failed")
	manager := NewManager(BackupManagerOptions{
		RestoreRoots: []string{output},
		RestoreAppSecrets: func(context.Context, []byte) error {
			return nil
		},
		RollbackAppSecrets: func(context.Context) error {
			rollbackCalled = true
			return nil
		},
		RestoreBackupPassword: func(context.Context) error {
			passwordCallbackCalled = true
			return passwordErr
		},
	})

	require.ErrorIs(t, manager.Restore(Caller{FirstRun: true}, archive, ""), passwordErr)
	assert.True(t, passwordCallbackCalled)
	assert.True(t, rollbackCalled)
	restored, readErr := os.ReadFile(serverPath)
	require.NoError(t, readErr)
	assert.Equal(t, "server: original\n", string(restored))
}

// Encrypted runs must produce .enc archives that verify with the password.
func TestManagerRunDailyEncrypted(t *testing.T) {
	manager, _, _ := newTestManager(t, "correct-horse", config.BackupRetentionConfig{MaxBackups: 1, MaxTotalSize: "0"})
	now := time.Date(2026, 5, 21, 2, 0, 0, 0, time.UTC)

	require.NoError(t, manager.RunDaily(now))

	path := filepath.Join(manager.Dir(), FullBackupName(now, true))
	require.FileExists(t, path)

	manifest, err := Verify(path, "correct-horse")
	require.NoError(t, err)
	assert.True(t, manifest.Encrypted)
	assert.Equal(t, EncryptionMethod, manifest.EncryptionMethod)
}

// A successful daily run prunes older fulls only after both verifications
// pass.
func TestManagerRunDailyAppliesRetention(t *testing.T) {
	manager, recorder, _ := newTestManager(t, "", config.BackupRetentionConfig{MaxBackups: 1, MaxTotalSize: "0"})
	writeBackupFile(t, manager.Dir(), "api_backup_2026-05-01.tar.gz", 10)
	writeBackupFile(t, manager.Dir(), "api_backup_2026-05-02.tar.gz", 10)

	now := time.Date(2026, 5, 22, 2, 0, 0, 0, time.UTC)
	require.NoError(t, manager.RunDaily(now))

	assert.NoFileExists(t, filepath.Join(manager.Dir(), "api_backup_2026-05-01.tar.gz"))
	assert.NoFileExists(t, filepath.Join(manager.Dir(), "api_backup_2026-05-02.tar.gz"))
	assert.FileExists(t, filepath.Join(manager.Dir(), FullBackupName(now, false)))
	assert.True(t, recorder.has(EventRetentionCleanup))
	assert.True(t, recorder.has(EventDeleted))
}

// Compliance mode blocks backups entirely until a password is configured.
func TestManagerComplianceRequiresPassword(t *testing.T) {
	recorder := &auditRecorder{}
	manager := NewManager(BackupManagerOptions{
		Dir:               t.TempDir(),
		Sources:           []string{t.TempDir()},
		ComplianceEnabled: true,
		Retention:         config.BackupRetentionConfig{MaxBackups: 1, MaxTotalSize: "0"},
		Audit:             recorder.record,
	})

	err := manager.RunDaily(time.Now())
	require.ErrorIs(t, err, ErrEncryptionRequired)
	assert.True(t, recorder.has(EventFailed))
	assert.Empty(t, backupNames(t, manager.Dir()))
}

// A disk already past the threshold aborts the run with the skipped event and
// leaves existing backups alone.
func TestManagerRunDailySkipsWhenDiskFull(t *testing.T) {
	manager, recorder, _ := newTestManager(t, "", config.BackupRetentionConfig{MaxBackups: 5, MaxTotalSize: "0"})
	existing := writeBackupFile(t, manager.Dir(), "api_backup_2026-06-01.tar.gz", 10)

	// Any real volume is below 100% used, so a negative threshold is the way
	// to force the guard without touching the filesystem.
	manager.diskThreshold = -1

	err := manager.RunDaily(time.Date(2026, 6, 2, 2, 0, 0, 0, time.UTC))
	require.ErrorIs(t, err, ErrDiskFull)
	assert.True(t, recorder.has(EventSkippedDiskFull))
	assert.FileExists(t, existing)
}

// A manual backup uses the timestamped naming pattern and verifies clean.
func TestManagerCreateManual(t *testing.T) {
	manager, recorder, _ := newTestManager(t, "", config.BackupRetentionConfig{MaxBackups: 1, MaxTotalSize: "0"})
	now := time.Date(2026, 7, 4, 12, 30, 15, 0, time.UTC)

	path, err := manager.CreateManual("", now)
	require.NoError(t, err)

	assert.Equal(t, ManualBackupName(now, false), filepath.Base(path))
	assert.True(t, recorder.has(EventCreated))

	manifest, err := Verify(path, "")
	require.NoError(t, err)
	assert.Equal(t, KindManual, manifest.Kind)
}

// Restore verifies before unpacking and records backup.restored.
func TestManagerRestoreVerifiesFirst(t *testing.T) {
	manager, recorder, source := newTestManager(t, "", config.BackupRetentionConfig{MaxBackups: 1, MaxTotalSize: "0"})

	path, err := manager.CreateManual("", time.Date(2026, 8, 1, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)

	require.NoError(t, os.Remove(filepath.Join(source, "server.yml")))
	require.NoError(t, manager.Restore(Caller{FirstRun: true}, path, ""))

	assert.FileExists(t, filepath.Join(source, "server.yml"))
	assert.True(t, recorder.has(EventRestored))
}

func TestManagerRestoreRollsBackFilesWhenAppSecretsCommitFails(t *testing.T) {
	manager, _, source := newTestManager(t, "", config.BackupRetentionConfig{MaxBackups: 1, MaxTotalSize: "0"})
	path, err := manager.CreateManual("", time.Date(2026, 8, 3, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(source, "server.yml")))
	manager.restoreAppSecrets = func(context.Context, []byte) error { return errors.New("database write failed") }
	err = manager.Restore(Caller{FirstRun: true}, path, "")
	require.Error(t, err)
	assert.NoFileExists(t, filepath.Join(source, "server.yml"))
}

// A corrupted archive fails verification and is never restored.
func TestManagerRestoreRejectsCorruptedArchive(t *testing.T) {
	manager, recorder, _ := newTestManager(t, "", config.BackupRetentionConfig{MaxBackups: 1, MaxTotalSize: "0"})

	path, err := manager.CreateManual("", time.Date(2026, 8, 2, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	data[len(data)/2] ^= 0xFF
	require.NoError(t, os.WriteFile(path, data, 0600))

	err = manager.Restore(Caller{FirstRun: true}, path, "")
	require.Error(t, err)
	assert.True(t, recorder.has(EventVerificationFailed))
}

// TestFormatSize covers the operator-facing size rendering used by the
// backup_complete and backup_failed notifications (AI.md PART 17).
func TestFormatSize(t *testing.T) {
	assert.Equal(t, "0 B", formatSize(0))
	assert.Equal(t, "512 B", formatSize(512))
	assert.Equal(t, "1.0 KB", formatSize(1024))
	assert.Equal(t, "1.5 MB", formatSize(1024*1024*3/2))
	assert.Equal(t, "2.0 GB", formatSize(2*1024*1024*1024))
}

// TestArchiveSizeMissingFile proves a size lookup on a deleted archive
// degrades to zero rather than failing the notification path.
func TestArchiveSizeMissingFile(t *testing.T) {
	assert.Equal(t, int64(0), archiveSize(filepath.Join(t.TempDir(), "missing.tar.gz")))
}
