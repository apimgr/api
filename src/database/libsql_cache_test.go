package database

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/api/src/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLibSQLCacheSyncCopiesRemoteRows(t *testing.T) {
	ctx := context.Background()
	remote, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "remote.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = remote.Close() })
	_, err = remote.Exec(`CREATE TABLE srv_items (id INTEGER PRIMARY KEY, value TEXT NOT NULL); INSERT INTO srv_items (id, value) VALUES (1, 'remote'); CREATE TABLE srv_rate_limits (key TEXT PRIMARY KEY); CREATE TABLE usr_members (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`)
	require.NoError(t, err)

	cache, err := openLibSQLCache(filepath.Join(t.TempDir(), "cache.db"), 2, time.Second, time.Minute, true)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cache.store.Close() })
	cache.remote = remote
	_, err = cache.store.writeDB.Exec(`CREATE TABLE srv_items (id INTEGER PRIMARY KEY, value TEXT NOT NULL)`)
	require.NoError(t, err)

	require.NoError(t, cache.syncAndMark(ctx))
	var value string
	require.NoError(t, cache.store.readDB.QueryRow(`SELECT value FROM srv_items WHERE id = 1`).Scan(&value))
	require.Equal(t, "remote", value)
	var prefixedTables int
	require.NoError(t, cache.store.readDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'srv_items'`).Scan(&prefixedTables))
	require.Equal(t, 1, prefixedTables)
	var userTables int
	require.NoError(t, cache.store.readDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'usr_members'`).Scan(&userTables))
	require.Equal(t, 1, userTables)
	var rateLimitTables int
	require.NoError(t, cache.store.readDB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'srv_rate_limits'`).Scan(&rateLimitTables))
	require.Zero(t, rateLimitTables)
	require.Equal(t, `SELECT * FROM srv_items`, sqliteCacheSQL(`SELECT * FROM srv_items`))
	require.True(t, cache.fresh(time.Now().UTC()))
}

func TestLibSQLCacheIncrementalSyncAppliesUpdatesAndDeletes(t *testing.T) {
	ctx := context.Background()
	remote, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "remote.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = remote.Close() })
	_, err = remote.Exec(`CREATE TABLE srv_items (id INTEGER PRIMARY KEY, value TEXT NOT NULL, updated_at INTEGER NOT NULL); INSERT INTO srv_items VALUES (1, 'first', 1), (2, 'deleted', 1)`)
	require.NoError(t, err)

	cache, err := openLibSQLCache(filepath.Join(t.TempDir(), "cache.db"), 1, time.Second, time.Minute, true)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cache.store.Close() })
	cache.remote = remote
	require.NoError(t, cache.syncAndMark(ctx))
	_, err = remote.Exec(`UPDATE srv_items SET value = 'updated', updated_at = 2 WHERE id = 1; DELETE FROM srv_items WHERE id = 2; INSERT INTO srv_items VALUES (3, 'inserted', 2)`)
	require.NoError(t, err)
	require.NoError(t, cache.syncAndMark(ctx))

	var value string
	require.NoError(t, cache.store.readDB.QueryRowContext(ctx, `SELECT value FROM srv_items WHERE id = 1`).Scan(&value))
	require.Equal(t, "updated", value)
	require.NoError(t, cache.store.readDB.QueryRowContext(ctx, `SELECT value FROM srv_items WHERE id = 3`).Scan(&value))
	require.Equal(t, "inserted", value)
	var count int
	require.NoError(t, cache.store.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM srv_items WHERE id = 2`).Scan(&count))
	require.Zero(t, count)
}

func TestDatabaseSyncingReportsFullSyncState(t *testing.T) {
	mu.Lock()
	previous := serverCache
	serverCache = &libSQLCache{}
	mu.Unlock()
	defer func() {
		mu.Lock()
		serverCache = previous
		mu.Unlock()
	}()
	if DatabaseSyncing() {
		t.Fatal("database reports syncing before recovery begins")
	}
	cache := getServerCache()
	cache.mu.Lock()
	cache.syncing = true
	cache.mu.Unlock()
	if !DatabaseSyncing() {
		t.Fatal("database does not report active recovery synchronization")
	}
}

func TestRemoteMirrorIdentifierHelpers(t *testing.T) {
	require.Equal(t, "[dbo].[srv_items]", remoteTableQuote("sqlserver", "srv_items"))
	require.Equal(t, "`srv_items`", remoteTableQuote("mysql", "srv_items"))
	require.Equal(t, `"srv_items"`, remoteTableQuote("pgx", "srv_items"))
	require.Empty(t, remoteTableQuote("mysql", "srv_items; DROP TABLE srv_items"))
	require.Equal(t, "pgx", databaseDriverOrDefault([]string{"postgres"}, "sqlite"))
	require.Equal(t, "sqlite", databaseDriverOrDefault(nil, "sqlite"))
}

func TestGenericRemoteSchemaDefaultsAndIdentity(t *testing.T) {
	for _, value := range []struct{ input, want string }{
		{"((0))", "0"},
		{"N'active'", "'active'"},
		{"CURRENT_TIMESTAMP", "CURRENT_TIMESTAMP"},
		{"UNIX_TIMESTAMP()", `strftime('%s','now')`},
	} {
		got, ok := sqliteSafeDefault(value.input)
		if !ok || got != value.want {
			t.Errorf("sqliteSafeDefault(%q) = %q, %v; want %q", value.input, got, ok, value.want)
		}
	}
	if _, ok := sqliteSafeDefault("nextval('audit_id_seq')"); ok {
		t.Fatal("sequence expression must not be copied into SQLite")
	}
	if !isRemoteIdentity(sql.NullString{String: "nextval('audit_id_seq')", Valid: true}, nil) {
		t.Fatal("PostgreSQL serial default was not identified")
	}
	if !isRemoteIdentity(sql.NullString{}, "auto_increment") {
		t.Fatal("MySQL auto-increment column was not identified")
	}
}

func TestMirrorEncryptsAppSecretValues(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	source, err := sql.Open("sqlite", filepath.Join(dir, "remote.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = source.Close() })
	_, err = source.Exec(`CREATE TABLE srv_app_secrets (name TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL); INSERT INTO srv_app_secrets VALUES ('installation_secret', 'cGxhaW50ZXh0', '2026-01-01T00:00:00Z')`)
	require.NoError(t, err)
	target, err := sql.Open("sqlite", filepath.Join(dir, "mirror.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = target.Close() })
	_, err = target.Exec(`CREATE TABLE srv_app_secrets (name TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL)`)
	require.NoError(t, err)

	previousConfig := config.Get()
	updatedConfig := *previousConfig
	updatedConfig.Server.Security.EncryptionKey = base64.StdEncoding.EncodeToString(make([]byte, 32))
	config.Set(&updatedConfig)
	t.Cleanup(func() { config.Set(previousConfig) })

	tx, err := target.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, copyRemoteTable(ctx, tx, source, "srv_app_secrets", "srv_app_secrets", "libsql"))
	require.NoError(t, tx.Commit())
	var sealed string
	require.NoError(t, target.QueryRow(`SELECT value FROM srv_app_secrets WHERE name = 'installation_secret'`).Scan(&sealed))
	assert.True(t, strings.HasPrefix(sealed, "enc:v1:"))
	plain, err := config.DecryptAtRestSecret(sealed, updatedConfig.Server.Security.EncryptionKey, "")
	require.NoError(t, err)
	assert.Equal(t, "cGxhaW50ZXh0", plain)
	previousCache := getServerCache()
	mu.Lock()
	serverCache = &libSQLCache{offlineMode: true, offlineOnly: true, maxAge: time.Hour, lastSync: time.Now().UTC()}
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		serverCache = previousCache
		mu.Unlock()
	})
	decoded, err := decryptMirroredAppSecret(sealed)
	require.NoError(t, err)
	assert.Equal(t, "cGxhaW50ZXh0", decoded)
}

func TestDegradedWriteCommitsRowAndJournalTogether(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	remote, err := sql.Open("sqlite", filepath.Join(dir, "remote.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = remote.Close() })
	store, err := OpenSQLite(filepath.Join(dir, "mirror.db"), 2)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	_, err = store.writeDB.Exec(`CREATE TABLE srv_owners (id TEXT PRIMARY KEY, created_at TEXT, last_seen_at TEXT, updated_at TEXT)`)
	require.NoError(t, err)
	require.NoError(t, createMirrorJournalSchema(ctx, store.writeDB))
	cache := &libSQLCache{store: store, remote: remote, driver: "pgx", offlineMode: true, offlineOnly: true, maxAge: time.Hour, lastSync: time.Now().UTC()}

	mu.Lock()
	oldDB, oldStore, oldDriver, oldCache := serverDB, serverStore, serverDriver, serverCache
	serverDB, serverStore, serverDriver, serverCache = remote, nil, "pgx", cache
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		serverDB, serverStore, serverDriver, serverCache = oldDB, oldStore, oldDriver, oldCache
		mu.Unlock()
	})

	err = withWriteTransaction(ctx, remote, func(tx *sql.Tx) error {
		_, err := execTxContext(ctx, tx, `INSERT INTO owners (id, created_at, last_seen_at, updated_at) VALUES (?, ?, ?, ?)`, "owner-7", "2026-12-19T12:00:00Z", "2026-12-19T12:00:00Z", "2026-12-19T12:00:00Z")
		return err
	})
	require.NoError(t, err)
	var value string
	require.NoError(t, store.readDB.QueryRow(`SELECT id FROM srv_owners WHERE id = 'owner-7'`).Scan(&value))
	assert.Equal(t, "owner-7", value)
	var op, table string
	require.NoError(t, store.readDB.QueryRow(`SELECT op, table_name FROM mirror_journal`).Scan(&op, &table))
	assert.Equal(t, "insert", op)
	assert.Equal(t, "srv_owners", table)
}

func TestMirrorSyncReplaysPendingJournalBeforeFullSync(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	remote, err := sql.Open("sqlite", filepath.Join(dir, "remote.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = remote.Close() })
	_, err = remote.Exec(`CREATE TABLE srv_owners (id TEXT PRIMARY KEY, created_at TEXT, last_seen_at TEXT, updated_at TEXT)`)
	require.NoError(t, err)
	cache, err := openLibSQLCache(filepath.Join(dir, "cache.db"), 2, time.Second, time.Hour, true)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cache.store.Close() })
	cache.remote = remote
	cache.driver = "libsql"
	_, err = cache.store.writeDB.Exec(`CREATE TABLE srv_owners (id TEXT PRIMARY KEY, created_at TEXT, last_seen_at TEXT, updated_at TEXT); INSERT INTO srv_owners (id) VALUES ('pending')`)
	require.NoError(t, err)
	require.NoError(t, cache.store.Write(ctx, func(tx *sql.Tx) error {
		_, err := appendMirrorJournal(ctx, tx, mirrorJournalEntry{TableName: "srv_owners", RowKey: `{"id":"pending"}`, Op: "insert", RowData: json.RawMessage(`{"id":"pending","created_at":null,"last_seen_at":null,"updated_at":null}`)})
		return err
	}))

	err = cache.syncAndMark(ctx)
	require.NoError(t, err)
	var count int
	require.NoError(t, cache.store.readDB.QueryRow(`SELECT COUNT(*) FROM srv_owners WHERE id = 'pending'`).Scan(&count))
	assert.Equal(t, 1, count)
	require.NoError(t, cache.store.readDB.QueryRow(`SELECT COUNT(*) FROM mirror_journal`).Scan(&count))
	assert.Zero(t, count)
	require.NoError(t, remote.QueryRow(`SELECT COUNT(*) FROM srv_owners WHERE id = 'pending'`).Scan(&count))
	assert.Equal(t, 1, count)
}

func TestJournalMirrorChangesStoresUpdatedRows(t *testing.T) {
	ctx := context.Background()
	cache, err := openLibSQLCache(filepath.Join(t.TempDir(), "cache.db"), 2, time.Second, time.Minute, true)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cache.store.Close() })
	before := map[string]map[string]mirrorRowSnapshot{
		"srv_config": {
			`{"key":"server.name"}`: {
				key:       map[string]any{"key": "server.name"},
				row:       map[string]any{"key": "server.name", "value": "before", "updated_at": "2026-12-19T12:00:00Z"},
				updatedAt: sql.NullString{String: "2026-12-19T12:00:00Z", Valid: true},
			},
		},
	}
	after := map[string]map[string]mirrorRowSnapshot{
		"srv_config": {
			`{"key":"server.name"}`: {
				key:       map[string]any{"key": "server.name"},
				row:       map[string]any{"key": "server.name", "value": "after", "updated_at": "2026-12-19T12:01:00Z"},
				updatedAt: sql.NullString{String: "2026-12-19T12:01:00Z", Valid: true},
			},
		},
	}
	require.NoError(t, cache.store.Write(ctx, func(tx *sql.Tx) error {
		return journalMirrorChanges(ctx, tx, before, after)
	}))
	entries, err := readMirrorJournal(ctx, cache.store.readDB)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "update", entries[0].Op)
	var row map[string]any
	require.NoError(t, json.Unmarshal(entries[0].RowData, &row))
	assert.Equal(t, "after", row["value"])
}

func TestMirrorReplayKeepsRemoteUpdateOnConflict(t *testing.T) {
	ctx := context.Background()
	remote, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "remote.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = remote.Close() })
	_, err = remote.Exec(`CREATE TABLE srv_owners (id TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL); INSERT INTO srv_owners VALUES ('owner-1', 'remote', '2026-12-19T12:01:00Z')`)
	require.NoError(t, err)
	entry := mirrorJournalEntry{
		Seq: 1, TableName: "srv_owners", RowKey: `{"id":"owner-1"}`, Op: "update",
		RowData:       json.RawMessage(`{"id":"owner-1","value":"local","updated_at":"2026-12-19T12:02:00Z"}`),
		BaseUpdatedAt: sql.NullString{String: "2026-12-19T12:00:00Z", Valid: true},
	}
	conflict, remoteUpdatedAt, err := replayMirrorEntry(ctx, remote, "libsql", entry)
	require.NoError(t, err)
	assert.True(t, conflict)
	assert.Equal(t, "2026-12-19T12:01:00Z", remoteUpdatedAt)
	var value string
	require.NoError(t, remote.QueryRow(`SELECT value FROM srv_owners WHERE id = 'owner-1'`).Scan(&value))
	assert.Equal(t, "remote", value)
}

func TestSeedRestoredSQLiteOnlyIntoEmptyRemote(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "server.db")
	source, err := sql.Open("sqlite", sourcePath)
	require.NoError(t, err)
	_, err = source.Exec(`CREATE TABLE owners (id TEXT PRIMARY KEY); INSERT INTO owners (id) VALUES ('restored')`)
	require.NoError(t, err)

	remote, err := sql.Open("sqlite", filepath.Join(dir, "remote.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = remote.Close() })
	_, err = remote.Exec(`CREATE TABLE srv_config_meta (id INTEGER PRIMARY KEY); INSERT INTO srv_config_meta (id) VALUES (1); CREATE TABLE srv_owners (id TEXT PRIMARY KEY)`)
	require.NoError(t, err)

	require.NoError(t, seedRestoredSQLite(ctx, remote, sourcePath))
	var owner string
	require.NoError(t, remote.QueryRow(`SELECT id FROM srv_owners`).Scan(&owner))
	require.Equal(t, "restored", owner)

	_, err = source.Exec(`INSERT INTO owners (id) VALUES ('later')`)
	require.NoError(t, err)
	require.NoError(t, seedRestoredSQLite(ctx, remote, sourcePath))
	var count int
	require.NoError(t, remote.QueryRow(`SELECT COUNT(*) FROM srv_owners`).Scan(&count))
	require.Equal(t, 1, count)
}

func TestInstallRestoredSQLiteCacheReplacesCacheFromBackup(t *testing.T) {
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "server.db")
	source, err := sql.Open("sqlite", sourcePath)
	require.NoError(t, err)
	_, err = source.Exec(`CREATE TABLE owners (id TEXT PRIMARY KEY); INSERT INTO owners (id) VALUES ('restored-owner')`)
	require.NoError(t, err)
	require.NoError(t, source.Close())

	cachePath := filepath.Join(dir, "cache.db")
	cache, err := sql.Open("sqlite", cachePath)
	require.NoError(t, err)
	_, err = cache.Exec(`CREATE TABLE old_cache (value TEXT)`)
	require.NoError(t, err)
	require.NoError(t, cache.Close())

	require.NoError(t, installRestoredSQLiteCache(sourcePath, cachePath))
	seeded, err := sql.Open("sqlite", cachePath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = seeded.Close() })
	var owner string
	require.NoError(t, seeded.QueryRow(`SELECT id FROM owners`).Scan(&owner))
	require.Equal(t, "restored-owner", owner)
	var oldTables int
	require.NoError(t, seeded.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'old_cache'`).Scan(&oldTables))
	require.Zero(t, oldTables)
}

func TestInstallRestoredSQLiteCachePreservesPendingJournal(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "server.db")
	source, err := sql.Open("sqlite", sourcePath)
	require.NoError(t, err)
	_, err = source.Exec(`CREATE TABLE owners (id TEXT PRIMARY KEY); INSERT INTO owners (id) VALUES ('restored-owner')`)
	require.NoError(t, err)
	require.NoError(t, source.Close())

	cachePath := filepath.Join(dir, "cache.db")
	cache, err := openLibSQLCache(cachePath, 1, time.Second, time.Minute, true)
	require.NoError(t, err)
	tx, err := cache.store.writeDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = appendMirrorJournal(ctx, tx, mirrorJournalEntry{
		TableName: "srv_items", RowKey: "item-1", Op: "insert",
		RowData: json.RawMessage(`{"id":"item-1"}`),
	})
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.NoError(t, cache.store.Close())

	err = installRestoredSQLiteCache(sourcePath, cachePath)
	require.ErrorContains(t, err, "pending journal entries")
	entriesDB, err := sql.Open("sqlite", cachePath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = entriesDB.Close() })
	var journalCount int
	require.NoError(t, entriesDB.QueryRow(`SELECT COUNT(*) FROM mirror_journal`).Scan(&journalCount))
	require.Equal(t, 1, journalCount)
}

func TestLibSQLCacheFreshnessUsesConfiguredMaximumAge(t *testing.T) {
	cache := &libSQLCache{maxAge: time.Minute, lastSync: time.Unix(100, 0).UTC()}
	require.True(t, cache.fresh(time.Unix(160, 0).UTC()))
	require.False(t, cache.fresh(time.Unix(161, 0).UTC()))
	cache.lastSync = time.Time{}
	require.False(t, cache.fresh(time.Unix(100, 0).UTC()))
}

func TestRewriteSQLTablesPrefixesRemoteObjectsOnly(t *testing.T) {
	mu.Lock()
	previousDriver := serverDriver
	serverDriver = "libsql"
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		serverDriver = previousDriver
		mu.Unlock()
	})

	query := `INSERT INTO api_tokens (owner_id) VALUES (?)`
	require.Equal(t, `INSERT INTO srv_api_tokens (owner_id) VALUES (?)`, rewriteSQLTables(query))
	require.Equal(t, `SELECT r.tracking_id FROM srv_security_reports r JOIN srv_owners o ON o.id = r.tracking_id`, rewriteSQLTables(`SELECT r.tracking_id FROM security_reports r JOIN owners o ON o.id = r.tracking_id`))
	require.Equal(t, `CREATE INDEX IF NOT EXISTS srv_idx_captcha ON srv_captcha_challenges(expires_at)`, rewriteSQLTables(`CREATE INDEX IF NOT EXISTS idx_captcha ON captcha_challenges(expires_at)`))
	require.Equal(t, `SELECT 'api_tokens' FROM srv_owners`, rewriteSQLTables(`SELECT 'api_tokens' FROM owners`))
	require.Equal(t, `SELECT 'srv_owner', 'it''s srv_owner', "srv_owners", [srv_api_tokens], `+"`srv_audit_log`"+` FROM srv_owners -- srv_tokens
/* srv_config */`, sqliteCacheSQL(`SELECT 'srv_owner', 'it''s srv_owner', "srv_owners", [srv_api_tokens], `+"`srv_audit_log`"+` FROM srv_owners -- srv_tokens
/* srv_config */`))

	mu.Lock()
	serverDriver = "sqlite"
	mu.Unlock()
	require.Equal(t, query, rewriteSQLTables(query))
}

func TestTimedRowCacheNoRowsDoesNotFallThroughToRemote(t *testing.T) {
	dir := t.TempDir()
	cache, err := sql.Open("sqlite", filepath.Join(dir, "cache.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = cache.Close() })
	_, err = cache.Exec(`CREATE TABLE items (value TEXT)`)
	require.NoError(t, err)

	remote, err := sql.Open("sqlite", filepath.Join(dir, "remote.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = remote.Close() })
	_, err = remote.Exec(`CREATE TABLE items (value TEXT); INSERT INTO items (value) VALUES ('remote')`)
	require.NoError(t, err)

	row := timedRow{
		row:      cache.QueryRow(`SELECT value FROM items`),
		fallback: remote,
		query:    `SELECT value FROM items`,
		ctx:      context.Background(),
		cancel:   func() {},
	}
	var value string
	require.ErrorIs(t, row.Scan(&value), sql.ErrNoRows)
	require.Empty(t, value)
}

func TestLibSQLSchemaUsesPrefixedTablesAndMigrations(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "remote-schema.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, createSchema(db, "libsql"))
	assertTablesExist(t, db, []string{
		"srv_config", "srv_config_meta", "srv_app_secrets", "srv_owners", "srv_api_tokens",
		"srv_audit_log", "srv_scheduler_tasks", "srv_scheduler_history", "srv_backups",
		"srv_security_reports", "srv_security_thanks", "srv_rate_limits", "srv_server_stats", "srv_server_request_hours", "srv_server_state",
	})
	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM srv_config_meta`).Scan(&count))
	require.Equal(t, 1, count)
	columns, err := db.Query(`PRAGMA table_info(srv_app_secrets)`)
	require.NoError(t, err)
	columnNames := make([]string, 0, 3)
	for columns.Next() {
		var cid, notNull, primaryKey int
		var name, dataType string
		var defaultValue sql.NullString
		require.NoError(t, columns.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey))
		columnNames = append(columnNames, name)
	}
	require.NoError(t, errors.Join(columns.Err(), columns.Close()))
	require.Equal(t, []string{"name", "value", "updated_at"}, columnNames)
}

func TestEnsureAppSecretsUsesFreshOfflineCacheWithoutWriting(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	remote, err := sql.Open("sqlite", filepath.Join(dir, "remote.db"))
	require.NoError(t, err)
	require.NoError(t, createSchema(remote, "libsql"))
	cacheStore, err := OpenSQLite(filepath.Join(dir, "cache.db"), 2)
	require.NoError(t, err)
	require.NoError(t, createSchema(cacheStore.writeDB, "sqlite"))
	require.NoError(t, createMirrorJournalSchema(ctx, cacheStore.writeDB))
	_, err = cacheStore.writeDB.Exec(`ALTER TABLE app_secrets RENAME TO srv_app_secrets`)
	require.NoError(t, err)
	value := base64.StdEncoding.EncodeToString(make([]byte, 32))
	old := time.Now().UTC().AddDate(0, -7, 0).Unix()
	require.NoError(t, cacheStore.Write(ctx, func(tx *sql.Tx) error {
		for _, name := range []string{SecretInstallationSecret, SecretCookieSigningKey, SecretCSRFTokenSecret} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO srv_app_secrets (name, value, updated_at) VALUES (?, ?, ?)`, name, value, time.Unix(old, 0).UTC().Format(time.RFC3339Nano)); err != nil {
				return err
			}
		}
		return nil
	}))
	require.NoError(t, cacheStore.Write(ctx, func(tx *sql.Tx) error {
		return updateMirrorTableMeta(ctx, tx, "srv_app_secrets", time.Now().UTC(), sql.NullString{})
	}))

	mu.Lock()
	previousDB, previousStore, previousDriver, previousCache := serverDB, serverStore, serverDriver, serverCache
	serverDB, serverStore, serverDriver = remote, nil, "libsql"
	serverCache = &libSQLCache{store: cacheStore, remote: remote, offlineMode: true, offlineOnly: true, maxAge: time.Hour, lastSync: time.Now().UTC()}
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		serverDB, serverStore, serverDriver, serverCache = previousDB, previousStore, previousDriver, previousCache
		mu.Unlock()
		_ = cacheStore.Close()
		_ = remote.Close()
	})

	require.True(t, CacheReadOnlyOffline())
	require.NoError(t, EnsureAppSecrets(ctx))
	var remoteCount int
	require.NoError(t, remote.QueryRow(`SELECT COUNT(*) FROM srv_app_secrets`).Scan(&remoteCount))
	require.Zero(t, remoteCount)
	_, err = cacheStore.writeDB.Exec(`DELETE FROM srv_app_secrets WHERE name = ?`, SecretCookieSigningKey)
	require.NoError(t, err)
	err = EnsureAppSecrets(ctx)
	require.ErrorContains(t, err, "missing from the fresh SQLite mirror")
}
