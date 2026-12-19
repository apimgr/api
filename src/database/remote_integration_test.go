package database

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/api/src/config"
	"github.com/stretchr/testify/require"
)

const (
	remoteIntegrationConfirmEnv = "APIMGR_REMOTE_INTEGRATION_DISPOSABLE"
	remoteIntegrationConfirm    = "I_UNDERSTAND_THIS_DATABASE_IS_DISPOSABLE"
)

// TestRemoteDatabaseIntegration exercises schema migration and SQLite mirror
// recovery against explicitly configured disposable remote databases.
func TestRemoteDatabaseIntegration(t *testing.T) {
	settings := []struct {
		name   string
		driver string
		env    string
	}{
		{name: "postgresql", driver: "pgx", env: "APIMGR_REMOTE_INTEGRATION_PGX_DSN"},
		{name: "mysql", driver: "mysql", env: "APIMGR_REMOTE_INTEGRATION_MYSQL_DSN"},
		{name: "mariadb", driver: "mysql", env: "APIMGR_REMOTE_INTEGRATION_MARIADB_DSN"},
		{name: "sqlserver", driver: "sqlserver", env: "APIMGR_REMOTE_INTEGRATION_SQLSERVER_DSN"},
	}
	configured := false
	for _, setting := range settings {
		if strings.TrimSpace(os.Getenv(setting.env)) != "" {
			configured = true
		}
	}
	if !configured {
		t.Skip("set a remote integration DSN to run disposable database integration checks")
	}
	if os.Getenv(remoteIntegrationConfirmEnv) != remoteIntegrationConfirm {
		t.Fatalf("remote integration DSNs require %s=%s before connecting", remoteIntegrationConfirmEnv, remoteIntegrationConfirm)
	}

	for _, setting := range settings {
		dsn := strings.TrimSpace(os.Getenv(setting.env))
		if dsn == "" {
			continue
		}
		t.Run(setting.name, func(t *testing.T) {
			runRemoteDatabaseIntegration(t, setting.driver, dsn)
		})
	}
}

func runRemoteDatabaseIntegration(t *testing.T, driver, dsn string) {
	t.Helper()
	auditPath := useTestAuditFile(t, "never", "forever")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	remote, err := sql.Open(driver, dsn)
	requireRemoteIntegrationNoError(t, err, "open remote database")
	t.Cleanup(func() { _ = remote.Close() })
	if err := remote.PingContext(ctx); err != nil {
		t.Fatalf("remote database ping failed (%T)", err)
	}
	if driver == "mysql" {
		previousLegacy := mysqlLegacyTime.Swap(false)
		previousConfigured := mysqlTimeConfigured.Swap(false)
		t.Cleanup(func() {
			mysqlLegacyTime.Store(previousLegacy)
			mysqlTimeConfigured.Store(previousConfigured)
		})
		configureMySQLTimeCompatibility(ctx, remote)
	}

	configTable := tableNameForDriver(driver, "config")
	columns, err := remoteTableColumnInfo(ctx, remote, driver, configTable)
	requireRemoteIntegrationNoError(t, err, "inspect legacy config table")
	if len(columns) != 0 {
		t.Fatal("remote integration database must be empty; existing server config table found")
	}
	legacyDDL := map[string]string{
		"pgx":       `CREATE TABLE srv_config ("key" TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		"mysql":     "CREATE TABLE srv_config (`key` VARCHAR(255) PRIMARY KEY, value TEXT NOT NULL)",
		"sqlserver": `CREATE TABLE dbo.srv_config ([key] NVARCHAR(255) PRIMARY KEY, value NVARCHAR(MAX) NOT NULL)`,
	}[driver]
	if _, err := remote.ExecContext(ctx, legacyDDL); err != nil {
		t.Fatalf("create legacy config table failed (%T)", err)
	}
	if _, err := schemaExec(ctx, remote, driver, `INSERT INTO srv_config (`+quoteIdentifierForDriver(driver, "key")+`, value) VALUES (?, ?)`, "remote_integration_legacy", "preserved"); err != nil {
		t.Fatalf("insert legacy config row failed (%T)", err)
	}
	requireRemoteIntegrationNoError(t, createSchema(remote, driver), "first remote schema creation")
	requireRemoteIntegrationNoError(t, createSchema(remote, driver), "idempotent remote schema creation")
	for _, column := range []string{"type", "updated_at"} {
		exists, err := remoteColumnExists(ctx, remote, driver, configTable, column)
		requireRemoteIntegrationNoError(t, err, "inspect migrated config column")
		require.True(t, exists, "schema migration should add config.%s", column)
	}
	var legacyValue string
	if err := schemaQueryRow(ctx, remote, driver, `SELECT value FROM srv_config WHERE key = ?`, "remote_integration_legacy").Scan(&legacyValue); err != nil {
		t.Fatalf("read legacy config row failed (%T)", err)
	}
	require.Equal(t, "preserved", legacyValue)
	configMetaTable := remoteTableQuote(driver, tableNameForDriver(driver, "config_meta"))
	var configVersion, configUpdatedAt int64
	if err := schemaQueryRow(ctx, remote, driver, `SELECT version, updated_at FROM `+configMetaTable+` WHERE id = 1`).Scan(&configVersion, &configUpdatedAt); err != nil {
		t.Fatalf("read seeded config metadata failed (%T)", err)
	}
	require.EqualValues(t, 1, configVersion, "initial config metadata seed must be present")
	require.Positive(t, configUpdatedAt, "initial config metadata seed must have a timestamp")
	if _, err := schemaExec(ctx, remote, driver, `UPDATE `+remoteTableQuote(driver, configTable)+` SET value = ? WHERE `+quoteIdentifierForDriver(driver, "key")+` = ?`, "updated", "remote_integration_legacy"); err != nil {
		t.Fatalf("update legacy config row failed (%T)", err)
	}
	if err := schemaQueryRow(ctx, remote, driver, `SELECT version, updated_at FROM `+configMetaTable+` WHERE id = 1`).Scan(&configVersion, &configUpdatedAt); err != nil {
		t.Fatalf("read triggered config metadata failed (%T)", err)
	}
	require.EqualValues(t, 2, configVersion, "config update trigger must increment the version")
	require.Positive(t, configUpdatedAt, "config update trigger must set a timestamp")

	previousConfig := config.Get()
	updatedConfig := *previousConfig
	updatedConfig.Server.Security.EncryptionKey = base64.StdEncoding.EncodeToString([]byte("01234567890123456789012345678901"))
	config.Set(&updatedConfig)
	t.Cleanup(func() { config.Set(previousConfig) })
	indexName := quoteIdentifierForDriver(driver, "idx_remote_integration_secret_updated")
	if _, err := schemaExec(ctx, remote, driver, `CREATE INDEX `+indexName+` ON `+remoteTableQuote(driver, tableNameForDriver(driver, "app_secrets"))+` (updated_at)`); err != nil {
		t.Fatalf("create remote index failed (%T)", err)
	}

	mirrorPath := filepath.Join(t.TempDir(), "mirror.db")
	cache, err := initializeLibSQLCache(mirrorPath, 2, 30*time.Second, time.Hour, true, remote, driver)
	requireRemoteIntegrationNoError(t, err, "initialize SQLite mirror")
	t.Cleanup(func() { _ = cache.store.Close() })
	requireRemoteIntegrationNoError(t, cache.syncAndMark(ctx), "initial full mirror sync")
	var mirroredIndexCount int
	requireRemoteIntegrationNoError(t, cache.store.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = ? AND sql LIKE '%updated_at%'`, tableNameForDriver(driver, "app_secrets")).Scan(&mirroredIndexCount), "inspect mirrored indexes")
	require.GreaterOrEqual(t, mirroredIndexCount, 1, "remote app_secrets indexes must be preserved in the mirror")
	mu.Lock()
	previousServerCache := serverCache
	serverCache = cache
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		serverCache = previousServerCache
		mu.Unlock()
	})

	secretTable := remoteTableQuote(driver, tableNameForDriver(driver, "app_secrets"))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	seedName := "remote-integration-seed-" + strings.ReplaceAll(fmt.Sprint(time.Now().UnixNano()), "-", "")
	if _, err := schemaExec(ctx, remote, driver, `INSERT INTO `+secretTable+` (name, value, updated_at) VALUES (?, ?, ?)`, seedName, "seed-value", now); err != nil {
		t.Fatalf("seed remote secret failed (%T)", err)
	}
	requireRemoteIntegrationNoError(t, cache.sync(ctx, false), "incremental mirror sync")
	var seededMirrorValue string
	if err := cache.store.readDB.QueryRowContext(ctx, `SELECT value FROM srv_app_secrets WHERE name = ?`, seedName).Scan(&seededMirrorValue); err != nil {
		t.Fatalf("read incrementally synced secret failed (%T)", err)
	}
	require.True(t, strings.HasPrefix(seededMirrorValue, "enc:v1:"), "mirrored app_secrets values must be encrypted")

	localName := seedName + "-replay"
	conflictName := seedName + "-conflict"
	if _, err := schemaExec(ctx, remote, driver, `INSERT INTO `+secretTable+` (name, value, updated_at) VALUES (?, ?, ?)`, conflictName, "before-conflict", now); err != nil {
		t.Fatalf("seed conflict secret failed (%T)", err)
	}
	requireRemoteIntegrationNoError(t, cache.sync(ctx, false), "sync conflict baseline")
	requireRemoteIntegrationNoError(t, remote.Close(), "simulate remote database outage")
	setCacheOfflineOnly(cache, errors.New("remote integration outage"))
	requireRemoteIntegrationNoError(t, cache.writeDegraded(ctx, func(tx *sql.Tx) error {
		for _, value := range []struct{ name, secret string }{
			{localName, "replayed-secret"},
			{conflictName, "local-conflicting-secret"},
		} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO srv_app_secrets (name, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, value.name, value.secret, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
				return err
			}
		}
		return nil
	}), "journal degraded mirror writes")
	var encryptedLocal string
	if err := cache.store.readDB.QueryRowContext(ctx, `SELECT value FROM srv_app_secrets WHERE name = ?`, localName).Scan(&encryptedLocal); err != nil {
		t.Fatalf("read degraded secret failed (%T)", err)
	}
	require.True(t, strings.HasPrefix(encryptedLocal, "enc:v1:"), "degraded app_secrets values must be encrypted")
	remote, err = sql.Open(driver, dsn)
	requireRemoteIntegrationNoError(t, err, "reconnect remote database")
	cache.remote = remote
	requireRemoteIntegrationNoError(t, remote.PingContext(ctx), "ping recovered remote database")
	conflictUpdate := `UPDATE ` + secretTable + ` SET value = ?, updated_at = ? WHERE name = ?`
	if _, err := schemaExec(ctx, remote, driver, conflictUpdate, "remote-winning-secret", time.Now().UTC().Add(time.Second).Format(time.RFC3339Nano), conflictName); err != nil {
		t.Fatalf("create remote mirror conflict failed (%T)", err)
	}
	requireRemoteIntegrationNoError(t, cache.replayMirrorJournal(ctx), "replay degraded mirror journal")
	var replayedRemote, conflictRemote string
	if err := schemaQueryRow(ctx, remote, driver, `SELECT value FROM `+secretTable+` WHERE name = ?`, localName).Scan(&replayedRemote); err != nil {
		t.Fatalf("read replayed remote secret failed (%T)", err)
	}
	if err := schemaQueryRow(ctx, remote, driver, `SELECT value FROM `+secretTable+` WHERE name = ?`, conflictName).Scan(&conflictRemote); err != nil {
		t.Fatalf("read conflict remote secret failed (%T)", err)
	}
	require.Equal(t, "replayed-secret", replayedRemote)
	require.Equal(t, "remote-winning-secret", conflictRemote, "conflicts must preserve the remote row")
	cache.mu.RLock()
	replayedWrites, syncConflicts := cache.replayedWrites, cache.syncConflicts
	cache.mu.RUnlock()
	require.Equal(t, 1, replayedWrites)
	require.Equal(t, 1, syncConflicts)
	var journalCount int
	requireRemoteIntegrationNoError(t, cache.store.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM mirror_journal`).Scan(&journalCount), "count pending mirror journal rows")
	require.Zero(t, journalCount)

	requireRemoteIntegrationNoError(t, cache.syncAndMark(ctx), "full mirror sync after journal replay")
	require.False(t, cacheOfflineOnly(cache), "full recovery sync must clear degraded mode")
	auditLog, err := os.ReadFile(auditPath)
	requireRemoteIntegrationNoError(t, err, "read degraded/recovered audit events")
	require.Contains(t, string(auditLog), `"event":"db.degraded"`)
	require.Contains(t, string(auditLog), `"event":"db.recovered"`)
	var finalLocal string
	if err := cache.store.readDB.QueryRowContext(ctx, `SELECT value FROM srv_app_secrets WHERE name = ?`, conflictName).Scan(&finalLocal); err != nil {
		t.Fatalf("read full-sync conflict result failed (%T)", err)
	}
	require.True(t, strings.HasPrefix(finalLocal, "enc:v1:"), "full sync must keep mirrored secrets encrypted")
}

func requireRemoteIntegrationNoError(t *testing.T, err error, action string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s failed (%T): %s", action, err, safeRemoteIntegrationError(err))
	}
}

func safeRemoteIntegrationError(err error) string {
	message := err.Error()
	for _, value := range []string{
		"seed-value",
		"replayed-secret",
		"local-conflicting-secret",
		"remote-winning-secret",
	} {
		message = strings.ReplaceAll(message, value, "[redacted]")
	}
	return message
}
