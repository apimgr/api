package database

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/email"
	_ "modernc.org/sqlite"
)

const cacheStateTable = "_api_cache_state"

var (
	sqlTableRewriteOnce  sync.Once
	sqlTableRewriteRules []sqlRewriteRule
	mirrorWriteTxs       sync.Map
)

type sqlRewriteRule struct {
	pattern *regexp.Regexp
	name    string
}

type libSQLCache struct {
	store             *Store
	remote            *sql.DB
	driver            string
	interval          time.Duration
	maxAge            time.Duration
	offlineMode       bool
	offlineOnly       bool
	syncing           bool
	restoreSeedPath   string
	stop              chan struct{}
	done              chan struct{}
	mu                sync.RWMutex
	syncMu            sync.Mutex
	writeGate         sync.RWMutex
	lastSync          time.Time
	lastDegradedAlert time.Time
	degradedSince     time.Time
	replayedWrites    int
	syncConflicts     int
}

func databaseDriverOrDefault(drivers []string, fallback string) string {
	if len(drivers) == 0 || strings.TrimSpace(drivers[0]) == "" {
		return normalizeDriver(fallback)
	}
	return normalizeDriver(drivers[0])
}

var serverCache *libSQLCache

func getServerCache() *libSQLCache {
	mu.RLock()
	defer mu.RUnlock()
	return serverCache
}

func CacheReadOnlyOffline() bool {
	cache := getServerCache()
	if cache == nil || !cache.offlineMode || !cache.fresh(time.Now().UTC()) {
		return false
	}
	cache.mu.RLock()
	offline := cache.offlineOnly
	cache.mu.RUnlock()
	return offline
}

func DatabaseDegraded() bool {
	return CacheReadOnlyOffline()
}

// DatabaseSyncing reports whether remote recovery is rebuilding the mirror.
func DatabaseSyncing() bool {
	cache := getServerCache()
	if cache == nil {
		return false
	}
	cache.mu.RLock()
	defer cache.mu.RUnlock()
	return cache.syncing
}

func refreshServerCacheAfterWrite(ctx context.Context, handle interface{}) {
	db, ok := handle.(*sql.DB)
	if !ok || !isServerDatabaseHandle(db) {
		return
	}
	cache := getServerCache()
	if cache == nil {
		return
	}
	cache.mu.RLock()
	syncing := cache.syncing
	cache.mu.RUnlock()
	if syncing {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*cache.interval)
	defer cancel()
	if err := cache.syncAndMark(ctx); err != nil {
		cache.invalidateFreshness(ctx)
		slog.Warn("libsql cache refresh after write failed", "error", err)
	}
}

func openLibSQLCache(path string, readers int, interval, maxAge time.Duration, offlineMode bool) (*libSQLCache, error) {
	if path == "" {
		return nil, errors.New("libsql cache path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("create libsql cache directory: %w", err)
	}
	if err := os.Chmod(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("secure libsql cache directory: %w", err)
	}
	store, err := OpenSQLite(path, readers)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("secure libsql cache file: %w", err)
	}
	cache := &libSQLCache{
		store:       store,
		driver:      "libsql",
		interval:    interval,
		maxAge:      maxAge,
		offlineMode: offlineMode,
		stop:        make(chan struct{}),
		done:        make(chan struct{}),
	}
	if _, err := store.writeDB.Exec(`CREATE TABLE IF NOT EXISTS ` + cacheStateTable + ` (id INTEGER PRIMARY KEY CHECK (id = 1), synced_at INTEGER NOT NULL)`); err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("create libsql cache state: %w", err)
	}
	if err := createMirrorJournalSchema(context.Background(), store.writeDB); err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("create mirror metadata: %w", err)
	}
	var syncedAt int64
	err = store.readDB.QueryRow(`SELECT synced_at FROM ` + cacheStateTable + ` WHERE id = 1`).Scan(&syncedAt)
	if err == nil {
		cache.lastSync = time.Unix(syncedAt, 0).UTC()
	} else if !errors.Is(err, sql.ErrNoRows) {
		_ = store.Close()
		return nil, fmt.Errorf("read libsql cache state: %w", err)
	}
	return cache, nil
}

type mirrorJournalEntry struct {
	Seq           int64
	TableName     string
	RowKey        string
	Op            string
	RowData       json.RawMessage
	BaseUpdatedAt sql.NullString
	BaseRow       json.RawMessage
	WrittenAt     time.Time
}

func createMirrorJournalSchema(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS cache_meta (
			table_name TEXT PRIMARY KEY,
			synced_at TEXT NOT NULL,
			watermark TEXT
		)`,
		`CREATE TABLE IF NOT EXISTS mirror_journal (
			seq INTEGER PRIMARY KEY AUTOINCREMENT,
			table_name TEXT NOT NULL,
			row_key TEXT NOT NULL,
			op TEXT NOT NULL CHECK (op IN ('insert', 'update', 'delete')),
			row_data TEXT NOT NULL,
			base_updated_at TEXT,
			base_row TEXT,
			written_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_mirror_journal_table_seq ON mirror_journal(table_name, seq)`,
		`CREATE TABLE IF NOT EXISTS cache_dirty (
			table_name TEXT PRIMARY KEY,
			marked_at TEXT NOT NULL
		)`,
	}
	for _, statement := range statements {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

type mirrorRowSnapshot struct {
	key       map[string]any
	row       map[string]any
	updatedAt sql.NullString
}

func snapshotMirrorRows(ctx context.Context, tx *sql.Tx) (map[string]map[string]mirrorRowSnapshot, error) {
	tables, err := remoteApplicationTables(ctx, tx, "sqlite")
	if err != nil {
		return nil, err
	}
	snapshot := make(map[string]map[string]mirrorRowSnapshot, len(tables))
	for _, table := range tables {
		columns, err := tableColumns(ctx, tx, table, "sqlite")
		if err != nil {
			return nil, fmt.Errorf("read mirror columns for %s: %w", table, err)
		}
		rows, err := tx.QueryContext(ctx, `PRAGMA table_info(`+quoteIdentifier(table)+`)`)
		if err != nil {
			return nil, err
		}
		var keys []struct {
			position int
			name     string
		}
		for rows.Next() {
			var cid, notNull, primaryKey int
			var name, columnType string
			var defaultValue sql.NullString
			if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if primaryKey > 0 {
				keys = append(keys, struct {
					position int
					name     string
				}{primaryKey, name})
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
		if len(keys) == 0 {
			return nil, fmt.Errorf("mirror table %s has no primary key; degraded writes cannot be journaled safely", table)
		}
		sort.Slice(keys, func(i, j int) bool { return keys[i].position < keys[j].position })
		quoted := make([]string, len(columns))
		for i, column := range columns {
			quoted[i] = quoteIdentifier(column)
		}
		result, err := tx.QueryContext(ctx, `SELECT `+strings.Join(quoted, ",")+` FROM `+quoteIdentifier(table))
		if err != nil {
			return nil, err
		}
		tableRows := make(map[string]mirrorRowSnapshot)
		for result.Next() {
			values := make([]any, len(columns))
			dest := make([]any, len(columns))
			for i := range values {
				dest[i] = &values[i]
			}
			if err := result.Scan(dest...); err != nil {
				_ = result.Close()
				return nil, err
			}
			row := make(map[string]any, len(columns))
			for i, value := range values {
				if bytes, ok := value.([]byte); ok {
					row[columns[i]] = append([]byte(nil), bytes...)
				} else {
					row[columns[i]] = value
				}
			}
			key := make(map[string]any, len(keys))
			for _, column := range keys {
				key[column.name] = row[column.name]
			}
			keyBytes, err := json.Marshal(key)
			if err != nil {
				_ = result.Close()
				return nil, err
			}
			entry := mirrorRowSnapshot{key: key, row: row}
			if updated, exists := row["updated_at"]; exists && updated != nil {
				if value, ok := updated.([]byte); ok {
					entry.updatedAt = sql.NullString{String: string(value), Valid: true}
				} else {
					entry.updatedAt = sql.NullString{String: fmt.Sprint(updated), Valid: true}
				}
			}
			tableRows[string(keyBytes)] = entry
		}
		if err := errors.Join(result.Err(), result.Close()); err != nil {
			return nil, err
		}
		snapshot[table] = tableRows
	}
	return snapshot, nil
}

func journalMirrorChanges(ctx context.Context, tx *sql.Tx, before, after map[string]map[string]mirrorRowSnapshot) error {
	tables := make([]string, 0, len(before)+len(after))
	seen := make(map[string]bool)
	for table := range before {
		tables = append(tables, table)
		seen[table] = true
	}
	for table := range after {
		if !seen[table] {
			tables = append(tables, table)
		}
	}
	sort.Strings(tables)
	for _, table := range tables {
		oldRows, newRows := before[table], after[table]
		keys := make(map[string]bool, len(oldRows)+len(newRows))
		for key := range oldRows {
			keys[key] = true
		}
		for key := range newRows {
			keys[key] = true
		}
		orderedKeys := make([]string, 0, len(keys))
		for key := range keys {
			orderedKeys = append(orderedKeys, key)
		}
		sort.Strings(orderedKeys)
		for _, key := range orderedKeys {
			oldRow, existed := oldRows[key]
			newRow, exists := newRows[key]
			if existed && exists {
				oldJSON, err := json.Marshal(oldRow.row)
				if err != nil {
					return err
				}
				newJSON, err := json.Marshal(newRow.row)
				if err != nil {
					return err
				}
				if bytes.Equal(oldJSON, newJSON) {
					continue
				}
			}
			entry := mirrorJournalEntry{TableName: table, RowKey: key, Op: "insert", RowData: json.RawMessage("null")}
			if existed {
				entry.BaseUpdatedAt = oldRow.updatedAt
				entry.BaseRow, _ = json.Marshal(oldRow.row)
			}
			if existed && !exists {
				entry.Op = "delete"
			} else if existed {
				entry.Op = "update"
			}
			if entry.Op != "delete" {
				rowData, err := json.Marshal(newRow.row)
				if err != nil {
					return err
				}
				entry.RowData = rowData
			}
			if _, err := appendMirrorJournal(ctx, tx, entry); err != nil {
				return err
			}
		}
	}
	return nil
}

func (cache *libSQLCache) writeDegraded(ctx context.Context, fn func(*sql.Tx) error) error {
	if cache == nil || cache.store == nil || !cache.fresh(time.Now().UTC()) {
		return errors.New("a fresh SQLite mirror is unavailable")
	}
	return cache.store.Write(ctx, func(tx *sql.Tx) error {
		before, err := snapshotMirrorRows(ctx, tx)
		if err != nil {
			return err
		}
		mirrorWriteTxs.Store(tx, struct{}{})
		defer mirrorWriteTxs.Delete(tx)
		if err := fn(tx); err != nil {
			return err
		}
		if err := encryptMirrorAppSecrets(ctx, tx); err != nil {
			return err
		}
		after, err := snapshotMirrorRows(ctx, tx)
		if err != nil {
			return err
		}
		return journalMirrorChanges(ctx, tx, before, after)
	})
}

func encryptMirrorAppSecrets(ctx context.Context, tx *sql.Tx) error {
	var tableCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'srv_app_secrets'`).Scan(&tableCount); err != nil {
		return err
	}
	if tableCount == 0 {
		return nil
	}
	key := config.Get().Server.Security.EncryptionKey
	if key == "" {
		return errors.New("cannot encrypt degraded app_secrets without the at-rest encryption key")
	}
	rows, err := tx.QueryContext(ctx, `SELECT name, value FROM srv_app_secrets`)
	if err != nil {
		return err
	}
	type secretValue struct{ name, value string }
	var values []secretValue
	for rows.Next() {
		var value secretValue
		if err := rows.Scan(&value.name, &value.value); err != nil {
			_ = rows.Close()
			return err
		}
		if !strings.HasPrefix(value.value, "enc:v1:") {
			values = append(values, value)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, value := range values {
		sealed, err := config.EncryptAtRestSecret(value.value, key)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE srv_app_secrets SET value = ? WHERE name = ?`, sealed, value.name); err != nil {
			return err
		}
	}
	return nil
}

func appendMirrorJournal(ctx context.Context, tx *sql.Tx, entry mirrorJournalEntry) (int64, error) {
	if tx == nil || !safeIdentifier(entry.TableName) || entry.RowKey == "" {
		return 0, errors.New("invalid mirror journal entry")
	}
	switch entry.Op {
	case "insert", "update", "delete":
	default:
		return 0, errors.New("invalid mirror journal operation")
	}
	if len(entry.RowData) == 0 || !json.Valid(entry.RowData) {
		return 0, errors.New("mirror journal row_data must be valid JSON")
	}
	if len(entry.BaseRow) > 0 && !json.Valid(entry.BaseRow) {
		return 0, errors.New("mirror journal base_row must be valid JSON")
	}
	if entry.WrittenAt.IsZero() {
		entry.WrittenAt = time.Now().UTC()
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO mirror_journal
		(table_name, row_key, op, row_data, base_updated_at, base_row, written_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, entry.TableName, entry.RowKey, entry.Op,
		string(entry.RowData), nullJSON(entry.BaseUpdatedAt), nullJSONRaw(entry.BaseRow),
		entry.WrittenAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

func nullJSON(value sql.NullString) any {
	if !value.Valid {
		return nil
	}
	return value.String
}

func nullJSONRaw(value json.RawMessage) any {
	if len(value) == 0 || string(value) == "null" {
		return nil
	}
	return string(value)
}

func readMirrorJournal(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]mirrorJournalEntry, error) {
	rows, err := db.QueryContext(ctx, `SELECT seq, table_name, row_key, op, row_data, base_updated_at, base_row, written_at FROM mirror_journal ORDER BY seq`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	entries := make([]mirrorJournalEntry, 0)
	for rows.Next() {
		var entry mirrorJournalEntry
		var rowData, baseRow sql.NullString
		var writtenAt string
		if err := rows.Scan(&entry.Seq, &entry.TableName, &entry.RowKey, &entry.Op, &rowData, &entry.BaseUpdatedAt, &baseRow, &writtenAt); err != nil {
			return nil, err
		}
		entry.RowData = json.RawMessage(rowData.String)
		if baseRow.Valid {
			entry.BaseRow = json.RawMessage(baseRow.String)
		}
		if !safeIdentifier(entry.TableName) || entry.RowKey == "" || !json.Valid(entry.RowData) || len(entry.BaseRow) > 0 && !json.Valid(entry.BaseRow) {
			return nil, errors.New("mirror journal contains an invalid row")
		}
		if entry.Op != "insert" && entry.Op != "update" && entry.Op != "delete" {
			return nil, errors.New("mirror journal contains an invalid operation")
		}
		entry.WrittenAt, err = time.Parse(time.RFC3339Nano, writtenAt)
		if err != nil {
			return nil, fmt.Errorf("mirror journal timestamp is invalid: %w", err)
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func acknowledgeMirrorJournal(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, seq int64) error {
	if seq < 1 {
		return errors.New("invalid mirror journal sequence")
	}
	result, err := db.ExecContext(ctx, `DELETE FROM mirror_journal WHERE seq = ?`, seq)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return fmt.Errorf("mirror journal sequence %d was not present", seq)
	}
	return nil
}

func updateMirrorTableMeta(ctx context.Context, tx *sql.Tx, table string, syncedAt time.Time, watermark sql.NullString) error {
	if tx == nil || !safeIdentifier(table) || syncedAt.IsZero() {
		return errors.New("invalid mirror metadata")
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO cache_meta (table_name, synced_at, watermark) VALUES (?, ?, ?)
		ON CONFLICT(table_name) DO UPDATE SET synced_at = excluded.synced_at, watermark = excluded.watermark`,
		table, syncedAt.UTC().Format(time.RFC3339Nano), nullJSON(watermark))
	return err
}

func readMirrorWatermark(ctx context.Context, db *sql.DB, table string) (sql.NullString, error) {
	var watermark sql.NullString
	err := db.QueryRowContext(ctx, `SELECT watermark FROM cache_meta WHERE table_name = ?`, table).Scan(&watermark)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.NullString{}, nil
	}
	return watermark, err
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func markMirrorTableDirty(ctx context.Context, tx *sql.Tx, table string, at time.Time) error {
	if tx == nil || !safeIdentifier(table) || at.IsZero() {
		return errors.New("invalid dirty mirror table")
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO cache_dirty (table_name, marked_at) VALUES (?, ?)
		ON CONFLICT(table_name) DO UPDATE SET marked_at = excluded.marked_at`, table, at.UTC().Format(time.RFC3339Nano))
	return err
}

func clearMirrorTableDirty(ctx context.Context, tx *sql.Tx, table string) error {
	if tx == nil || !safeIdentifier(table) {
		return errors.New("invalid dirty mirror table")
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM cache_dirty WHERE table_name = ?`, table)
	return err
}

func initializeLibSQLCache(path string, readers int, interval, maxAge time.Duration, offlineMode bool, remote *sql.DB, drivers ...string) (*libSQLCache, error) {
	cache, err := openLibSQLCache(path, readers, interval, maxAge, offlineMode)
	if err != nil {
		return nil, err
	}
	cache.remote = remote
	if len(drivers) > 0 {
		cache.driver = normalizeDriver(drivers[0])
	}
	if err := cache.store.Write(context.Background(), func(tx *sql.Tx) error {
		return createSchema(tx, "sqlite")
	}); err != nil {
		_ = cache.store.Close()
		return nil, fmt.Errorf("create cache schema: %w", err)
	}
	return cache, nil
}

func installRestoredSQLiteCache(sourcePath, cachePath string) error {
	info, err := os.Stat(sourcePath)
	if err != nil {
		return fmt.Errorf("restored server.db unavailable: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("restored server.db %q is a directory", sourcePath)
	}
	same, err := sameFilePath(sourcePath, cachePath)
	if err != nil {
		return fmt.Errorf("resolve restored cache paths: %w", err)
	}
	if same {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(cachePath), 0755); err != nil {
		return fmt.Errorf("create cache directory: %w", err)
	}
	source, err := sql.Open("sqlite", "file:"+filepath.ToSlash(sourcePath)+"?mode=ro")
	if err != nil {
		return fmt.Errorf("open restored server.db: %w", err)
	}
	defer func() { _ = source.Close() }()
	if err := source.Ping(); err != nil {
		return fmt.Errorf("read restored server.db: %w", err)
	}
	tables, err := sqliteTableNames(context.Background(), source)
	if err != nil {
		return fmt.Errorf("inspect restored server.db: %w", err)
	}
	if len(tables) == 0 {
		return errors.New("restored server.db contains no tables")
	}
	temporary, err := os.CreateTemp(filepath.Dir(cachePath), ".cache-restore-*.db")
	if err != nil {
		return fmt.Errorf("create restored cache snapshot: %w", err)
	}
	temporaryPath := temporary.Name()
	if err := temporary.Close(); err != nil {
		_ = os.Remove(temporaryPath)
		return err
	}
	if err := os.Remove(temporaryPath); err != nil {
		return err
	}
	if _, err := source.Exec(`VACUUM INTO ?`, temporaryPath); err != nil {
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("snapshot restored server.db: %w", err)
	}
	if err := os.Chmod(temporaryPath, 0600); err != nil {
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("secure restored cache snapshot: %w", err)
	}
	if err := resetSQLiteCacheWhenJournalEmpty(cachePath); err != nil {
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("replace restored cache: %w", err)
	}
	if err := os.Rename(temporaryPath, cachePath); err != nil {
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("install restored cache snapshot: %w", err)
	}
	return nil
}

func sameFilePath(left, right string) (bool, error) {
	leftAbs, err := filepath.Abs(left)
	if err != nil {
		return false, err
	}
	rightAbs, err := filepath.Abs(right)
	if err != nil {
		return false, err
	}
	return filepath.Clean(leftAbs) == filepath.Clean(rightAbs), nil
}

func resetSQLiteCacheFiles(path string) error {
	for _, candidate := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Remove(candidate); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func resetSQLiteCacheWhenJournalEmpty(path string) error {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("inspect mirror before reset: %w", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return fmt.Errorf("open mirror before reset: %w", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Ping(); err != nil {
		return fmt.Errorf("read mirror before reset: %w", err)
	}
	var journalTable int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'mirror_journal'`).Scan(&journalTable); err != nil {
		return fmt.Errorf("inspect mirror journal before reset: %w", err)
	}
	if journalTable > 0 {
		var pending int64
		if err := db.QueryRow(`SELECT COUNT(*) FROM mirror_journal`).Scan(&pending); err != nil {
			return fmt.Errorf("read mirror journal before reset: %w", err)
		}
		if pending != 0 {
			return fmt.Errorf("mirror has %d pending journal entries", pending)
		}
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("close mirror before reset: %w", err)
	}
	return resetSQLiteCacheFiles(path)
}

func (cache *libSQLCache) fresh(now time.Time) bool {
	if cache == nil {
		return false
	}
	cache.mu.RLock()
	last := cache.lastSync
	cache.mu.RUnlock()
	return !last.IsZero() && now.Sub(last) <= cache.maxAge
}

func (cache *libSQLCache) beginDegraded(cause error) {
	if cache == nil {
		return
	}
	now := time.Now().UTC()
	message := sanitizedMirrorError(cause)
	cache.mu.Lock()
	if cache.degradedSince.IsZero() {
		cache.degradedSince = now
	}
	cache.lastDegradedAlert = now
	cache.mu.Unlock()
	slog.Error("Database degraded: the remote database is unreachable (" + message + "); running from the local SQLite mirror. Fix the remote database now: writes are kept locally and synced when it returns.")
	if err := WriteAuditEvent(context.Background(), "db.degraded", "", "", map[string]any{"reason": "remote_database_unreachable"}); err != nil {
		slog.Warn("database degraded audit event failed", "error", err)
	}
	if notifier := email.DefaultNotifier(); notifier != nil {
		if err := notifier.NotifyDatabaseError(nil, message, now.Format(time.RFC3339)); err != nil {
			slog.Warn("database degraded notification failed", "error", err)
		}
	}
}

func (cache *libSQLCache) repeatDegradedAlert(cause error) {
	if cache == nil {
		return
	}
	now := time.Now().UTC()
	cache.mu.Lock()
	if !cache.lastDegradedAlert.IsZero() && now.Sub(cache.lastDegradedAlert) < 15*time.Minute {
		cache.mu.Unlock()
		return
	}
	cache.lastDegradedAlert = now
	cache.mu.Unlock()
	message := sanitizedMirrorError(cause)
	slog.Error("Database degraded: the remote database is unreachable (" + message + "); running from the local SQLite mirror. Fix the remote database now: writes are kept locally and synced when it returns.")
}

func sanitizedMirrorError(cause error) string {
	if cause == nil {
		return "remote database is unreachable"
	}
	message := cause.Error()
	cfg := config.Get()
	for _, secret := range []string{cfg.Server.Database.URL, cfg.Server.Database.Token, cfg.Server.Database.Password} {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[redacted]")
		}
	}
	if len(message) > 512 {
		message = message[:512]
	}
	return message
}

func (cache *libSQLCache) tableFresh(ctx context.Context, table string, now time.Time) (bool, error) {
	if cache == nil || cache.store == nil || !safeIdentifier(table) {
		return false, nil
	}
	var dirty int
	if err := cache.store.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM cache_dirty WHERE table_name = ?`, table).Scan(&dirty); err != nil {
		return false, err
	}
	if dirty != 0 {
		return false, nil
	}
	var syncedAt string
	if err := cache.store.readDB.QueryRowContext(ctx, `SELECT synced_at FROM cache_meta WHERE table_name = ?`, table).Scan(&syncedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	synced, err := time.Parse(time.RFC3339Nano, syncedAt)
	if err != nil {
		return false, fmt.Errorf("mirror sync timestamp for %s is invalid: %w", table, err)
	}
	age := now.Sub(synced)
	return age >= 0 && age <= cache.maxAge, nil
}

func (cache *libSQLCache) markSynced(ctx context.Context, at time.Time) error {
	if _, err := cache.store.writeDB.ExecContext(ctx, `INSERT INTO `+cacheStateTable+` (id, synced_at) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET synced_at = excluded.synced_at`, at.Unix()); err != nil {
		return err
	}
	cache.mu.Lock()
	cache.lastSync = at
	cache.mu.Unlock()
	return nil
}

func (cache *libSQLCache) invalidateFreshness(ctx context.Context) {
	cache.mu.Lock()
	cache.lastSync = time.Time{}
	cache.mu.Unlock()
	if _, err := cache.store.writeDB.ExecContext(ctx, `DELETE FROM `+cacheStateTable+` WHERE id = 1`); err != nil {
		slog.Warn("libsql cache freshness could not be invalidated", "error", err)
	}
}

func (cache *libSQLCache) sync(ctx context.Context, forceFull bool) error {
	if cache == nil || cache.remote == nil || cache.store == nil {
		return errors.New("libsql cache is unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*cache.interval)
	defer cancel()
	if cache.driver == "mysql" {
		configureMySQLTimeCompatibility(ctx, cache.remote)
	}
	journal, err := readMirrorJournal(ctx, cache.store.readDB)
	if err != nil {
		return fmt.Errorf("read mirror journal before sync: %w", err)
	}
	if len(journal) > 0 {
		if err := cache.replayMirrorJournal(ctx); err != nil {
			return err
		}
		journal, err = readMirrorJournal(ctx, cache.store.readDB)
		if err != nil {
			return fmt.Errorf("read mirror journal after replay: %w", err)
		}
		if len(journal) > 0 {
			return errors.New("remote mirror sync is waiting for pending journal replay")
		}
	}
	if cache.restoreSeedPath != "" {
		if err := seedRestoredSQLite(ctx, cache.remote, cache.restoreSeedPath); err != nil {
			return fmt.Errorf("seed restored database into empty remote: %w", err)
		}
	}
	// The transaction is used only for a consistent read; SQL Server's driver
	// rejects the database/sql ReadOnly option even for read-only credentials.
	remoteTx, err := cache.remote.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = remoteTx.Rollback() }()
	tables, err := remoteApplicationTables(ctx, remoteTx, cache.driver)
	if err != nil {
		return err
	}
	for _, table := range tables {
		localTable := localTableName(table)
		watermark, err := remoteTableWatermark(ctx, remoteTx, table, cache.driver)
		if err != nil {
			return fmt.Errorf("read cache watermark %s: %w", table, err)
		}
		previousWatermark, err := readMirrorWatermark(ctx, cache.store.readDB, table)
		if err != nil {
			return fmt.Errorf("read local mirror watermark %s: %w", table, err)
		}
		columns, err := tableColumns(ctx, remoteTx, table, cache.driver)
		if err != nil {
			return fmt.Errorf("read mirror columns %s: %w", table, err)
		}
		incremental := !forceFull && previousWatermark.Valid && watermark.Valid && containsString(columns, "updated_at")
		syncedAt := time.Now().UTC()
		if err := cache.store.Write(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
				return err
			}
			if err := ensureCacheTableSchema(ctx, tx, remoteTx, table, localTable, cache.driver); err != nil {
				return fmt.Errorf("sync cache schema %s: %w", table, err)
			}
			if incremental {
				err = copyRemoteTableIncremental(ctx, tx, remoteTx, table, localTable, previousWatermark.String, cache.driver)
			} else {
				err = copyRemoteTable(ctx, tx, remoteTx, table, localTable, cache.driver)
			}
			if err != nil {
				return fmt.Errorf("sync cache table %s: %w", table, err)
			}
			if err := updateMirrorTableMeta(ctx, tx, table, syncedAt, watermark); err != nil {
				return err
			}
			return clearMirrorTableDirty(ctx, tx, table)
		}); err != nil {
			return err
		}
	}
	return remoteTx.Commit()
}

func (cache *libSQLCache) replayMirrorJournal(ctx context.Context) error {
	for {
		entries, err := readMirrorJournal(ctx, cache.store.readDB)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			return nil
		}
		entry := entries[0]
		conflict, remoteUpdatedAt, err := replayMirrorEntry(ctx, cache.remote, cache.driver, entry)
		if err != nil {
			return fmt.Errorf("replay mirror journal sequence %d: %w", entry.Seq, err)
		}
		if conflict {
			key, err := decodeMirrorObject([]byte(entry.RowKey))
			if err != nil {
				return err
			}
			localUpdatedAt := entry.BaseUpdatedAt.String
			if entry.Op != "delete" {
				if row, err := decodeMirrorObject(entry.RowData); err == nil {
					if value, ok := row["updated_at"]; ok && value != nil {
						localUpdatedAt = fmt.Sprint(value)
					}
				}
			}
			if err := WriteAuditEvent(WithAuditFileOnly(ctx), "db.sync_conflict", "", "", map[string]any{
				"table": entry.TableName, "row_key": key,
				"local_updated_at": localUpdatedAt, "remote_updated_at": remoteUpdatedAt,
			}); err != nil {
				return fmt.Errorf("record mirror sync conflict: %w", err)
			}
		}
		if err := acknowledgeMirrorJournal(ctx, cache.store.writeDB, entry.Seq); err != nil {
			return err
		}
		cache.mu.Lock()
		if conflict {
			cache.syncConflicts++
		} else {
			cache.replayedWrites++
		}
		cache.mu.Unlock()
	}
}

func replayMirrorEntry(ctx context.Context, remote *sql.DB, driver string, entry mirrorJournalEntry) (bool, string, error) {
	if !safeIdentifier(entry.TableName) {
		return false, "", errors.New("invalid journal table name")
	}
	columns, err := remoteTableColumnInfo(ctx, remote, driver, entry.TableName)
	if err != nil {
		return false, "", err
	}
	if len(columns) == 0 {
		return false, "", fmt.Errorf("remote schema for %s is unavailable", entry.TableName)
	}
	binaryColumns := make(map[string]bool, len(columns))
	validColumns := make(map[string]bool, len(columns))
	for _, column := range columns {
		validColumns[column.name] = true
		binaryColumns[column.name] = strings.HasPrefix(column.definition, "BLOB")
	}
	key, err := decodeMirrorObject([]byte(entry.RowKey))
	if err != nil || len(key) == 0 {
		return false, "", errors.New("journal row key is invalid")
	}
	keyNames := make([]string, 0, len(key))
	for name := range key {
		if !validColumns[name] {
			return false, "", fmt.Errorf("journal key column %q is not in %s", name, entry.TableName)
		}
		keyNames = append(keyNames, name)
	}
	sort.Strings(keyNames)
	selectColumns := make([]string, len(columns))
	for i, column := range columns {
		selectColumns[i] = quoteIdentifierForDriver(driver, column.name)
	}
	where := make([]string, len(keyNames))
	keyArgs := make([]any, len(keyNames))
	for i, name := range keyNames {
		where[i] = quoteIdentifierForDriver(driver, name) + " = ?"
		keyArgs[i] = replayDriverValue(key[name], binaryColumns[name])
	}
	selectQuery := `SELECT ` + strings.Join(selectColumns, ",") + ` FROM ` + remoteTableQuote(driver, entry.TableName) + ` WHERE ` + strings.Join(where, " AND ")
	remoteRow, found, err := readRemoteMirrorRow(ctx, remote, driver, selectQuery, keyArgs, columns, binaryColumns)
	if err != nil {
		return false, "", err
	}
	remoteUpdatedAt := ""
	if value, ok := remoteRow["updated_at"]; ok && value != nil {
		remoteUpdatedAt = fmt.Sprint(value)
	}
	var written map[string]any
	if entry.Op != "delete" {
		written, err = decodeMirrorObject(entry.RowData)
		if err != nil || written == nil {
			return false, remoteUpdatedAt, errors.New("journal row data is invalid")
		}
		for name := range written {
			if !validColumns[name] {
				return false, remoteUpdatedAt, fmt.Errorf("journal data column %q is not in %s", name, entry.TableName)
			}
		}
		if entry.TableName == tableNameForDriver(driver, "app_secrets") {
			if value, ok := written["value"].(string); ok && strings.HasPrefix(value, "enc:v1:") {
				plain, err := decryptMirroredAppSecret(value)
				if err != nil {
					return false, remoteUpdatedAt, err
				}
				written["value"] = plain
			}
		}
	}
	if entry.Op == "delete" && !found || entry.Op != "delete" && found && sameMirrorRows(remoteRow, written) {
		return false, remoteUpdatedAt, nil
	}
	baseMatches := false
	if entry.Op == "insert" {
		baseMatches = !found
	} else if found && entry.BaseUpdatedAt.Valid {
		baseMatches = remoteUpdatedAt == entry.BaseUpdatedAt.String
	} else if found && len(entry.BaseRow) > 0 && string(entry.BaseRow) != "null" {
		base, err := decodeMirrorObject(entry.BaseRow)
		if err != nil {
			return false, remoteUpdatedAt, err
		}
		baseMatches = sameMirrorRows(remoteRow, base)
	}
	if !baseMatches {
		return true, remoteUpdatedAt, nil
	}
	tx, err := remote.BeginTx(ctx, nil)
	if err != nil {
		return false, remoteUpdatedAt, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	switch entry.Op {
	case "delete":
		_, err = tx.ExecContext(ctx, bindSQLPlaceholders(driver, `DELETE FROM `+remoteTableQuote(driver, entry.TableName)+` WHERE `+strings.Join(where, " AND ")), keyArgs...)
	case "insert":
		names := make([]string, 0, len(columns))
		args := make([]any, 0, len(columns))
		placeholders := make([]string, 0, len(columns))
		for _, column := range columns {
			value, exists := written[column.name]
			if !exists {
				return false, remoteUpdatedAt, fmt.Errorf("journal insert omits column %s", column.name)
			}
			names = append(names, quoteIdentifierForDriver(driver, column.name))
			args = append(args, replayDriverValue(value, binaryColumns[column.name]))
			placeholders = append(placeholders, "?")
		}
		query := `INSERT INTO ` + remoteTableQuote(driver, entry.TableName) + ` (` + strings.Join(names, ",") + `) VALUES (` + strings.Join(placeholders, ",") + `)`
		_, err = tx.ExecContext(ctx, bindSQLPlaceholders(driver, query), args...)
	case "update":
		sets := make([]string, 0, len(written))
		args := make([]any, 0, len(written))
		for _, column := range columns {
			if _, isKey := key[column.name]; isKey {
				continue
			}
			value, exists := written[column.name]
			if !exists {
				return false, remoteUpdatedAt, fmt.Errorf("journal update omits column %s", column.name)
			}
			sets = append(sets, quoteIdentifierForDriver(driver, column.name)+" = ?")
			args = append(args, replayDriverValue(value, binaryColumns[column.name]))
		}
		args = append(args, keyArgs...)
		query := `UPDATE ` + remoteTableQuote(driver, entry.TableName) + ` SET ` + strings.Join(sets, ",") + ` WHERE ` + strings.Join(where, " AND ")
		_, err = tx.ExecContext(ctx, bindSQLPlaceholders(driver, query), args...)
	default:
		return false, remoteUpdatedAt, errors.New("invalid mirror journal operation")
	}
	if err != nil {
		return false, remoteUpdatedAt, err
	}
	if err := tx.Commit(); err != nil {
		return false, remoteUpdatedAt, err
	}
	committed = true
	return false, remoteUpdatedAt, nil
}

func readRemoteMirrorRow(ctx context.Context, remote *sql.DB, driver, query string, args []any, columns []remoteColumn, binaryColumns map[string]bool) (map[string]any, bool, error) {
	query = bindSQLPlaceholders(driver, query)
	values := make([]any, len(columns))
	dest := make([]any, len(columns))
	for i := range values {
		dest[i] = &values[i]
	}
	err := remote.QueryRowContext(ctx, query, args...).Scan(dest...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	row := make(map[string]any, len(columns))
	for i, value := range values {
		if data, ok := value.([]byte); ok {
			if binaryColumns[columns[i].name] {
				row[columns[i].name] = append([]byte(nil), data...)
			} else {
				row[columns[i].name] = string(data)
			}
		} else {
			row[columns[i].name] = value
		}
	}
	return row, true, nil
}

func sameMirrorRows(left, right map[string]any) bool {
	leftJSON, leftErr := json.Marshal(left)
	rightJSON, rightErr := json.Marshal(right)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftJSON, rightJSON)
}

func decodeMirrorObject(data []byte) (map[string]any, error) {
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return value, nil
}

func replayDriverValue(value any, binary bool) any {
	if binary {
		if encoded, ok := value.(string); ok {
			decoded, err := base64.StdEncoding.DecodeString(encoded)
			if err == nil {
				return decoded
			}
		}
	}
	if number, ok := value.(json.Number); ok {
		if integer, err := number.Int64(); err == nil {
			return integer
		}
		if decimal, err := number.Float64(); err == nil {
			return decimal
		}
	}
	return value
}

func remoteTableWatermark(ctx context.Context, source interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, table string, drivers ...string) (sql.NullString, error) {
	driver := databaseDriverOrDefault(drivers, "libsql")
	columns, err := tableColumns(ctx, source, table, driver)
	if err != nil {
		return sql.NullString{}, err
	}
	updatedAt := false
	for _, column := range columns {
		if column == "updated_at" {
			updatedAt = true
			break
		}
	}
	if !updatedAt {
		return sql.NullString{}, nil
	}
	var watermark sql.NullString
	err = source.QueryRowContext(ctx, `SELECT MAX(`+quoteIdentifierForDriver(driver, "updated_at")+`) FROM `+remoteTableQuote(driver, table)).Scan(&watermark)
	return watermark, err
}

func ensureCacheTableSchema(ctx context.Context, target *sql.Tx, source interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, table, localTable string, drivers ...string) error {
	driver := databaseDriverOrDefault(drivers, "libsql")
	if driver != "libsql" && driver != "sqlite" {
		return ensureGenericRemoteCacheTable(ctx, target, source, driver, table, localTable)
	}
	var createStatement sql.NullString
	if err := source.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&createStatement); err != nil {
		return err
	}
	var exists int
	if err := target.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, localTable).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		if !createStatement.Valid || strings.TrimSpace(createStatement.String) == "" {
			return fmt.Errorf("remote schema for %s is unavailable", table)
		}
		if _, err := target.ExecContext(ctx, sqliteCacheSQL(createStatement.String)); err != nil {
			return err
		}
	}
	indexes, err := source.QueryContext(ctx, `SELECT name, sql FROM sqlite_master WHERE type = 'index' AND tbl_name = ? AND sql IS NOT NULL ORDER BY name`, table)
	if err != nil {
		return err
	}
	defer func() { _ = indexes.Close() }()
	for indexes.Next() {
		var name, statement string
		if err := indexes.Scan(&name, &statement); err != nil {
			return err
		}
		localIndex := localTableName(name)
		if !safeIdentifier(name) {
			return fmt.Errorf("invalid remote index name %q", name)
		}
		var count int
		if err := target.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, localIndex).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			if _, err := target.ExecContext(ctx, sqliteCacheSQL(statement)); err != nil {
				return err
			}
		}
	}
	return indexes.Err()
}

func (cache *libSQLCache) syncAndMark(ctx context.Context) error {
	cache.syncMu.Lock()
	defer cache.syncMu.Unlock()
	cache.mu.Lock()
	cache.syncing = true
	cache.mu.Unlock()
	defer func() {
		cache.mu.Lock()
		cache.syncing = false
		cache.mu.Unlock()
	}()
	cache.writeGate.Lock()
	defer cache.writeGate.Unlock()
	wasOffline := cacheOfflineOnly(cache)
	if err := cache.sync(ctx, wasOffline); err != nil {
		return err
	}
	if err := cache.markSynced(ctx, time.Now().UTC()); err != nil {
		return err
	}
	cache.mu.Lock()
	cache.offlineOnly = false
	if wasOffline {
		cache.lastDegradedAlert = time.Time{}
	}
	cache.mu.Unlock()
	if wasOffline {
		slog.Info("Database connection recovered after mirror replay and full sync")
		cache.mu.RLock()
		since := cache.degradedSince
		replayed := cache.replayedWrites
		conflicts := cache.syncConflicts
		cache.mu.RUnlock()
		if err := WriteAuditEvent(WithAuditFileOnly(ctx), "db.recovered", "", "", map[string]any{"source": "sqlite_mirror"}); err != nil {
			slog.Warn("database recovery audit event failed", "error", err)
		}
		if notifier := email.DefaultNotifier(); notifier != nil {
			duration := time.Since(since).Round(time.Second).String()
			if err := notifier.NotifyDatabaseRecovered(nil, since.Format(time.RFC3339), duration, strconv.Itoa(replayed), strconv.Itoa(conflicts)); err != nil {
				slog.Warn("database recovery notification failed", "error", err)
			}
		}
		cache.mu.Lock()
		cache.degradedSince = time.Time{}
		cache.replayedWrites = 0
		cache.syncConflicts = 0
		cache.mu.Unlock()
	}
	return nil
}

func (cache *libSQLCache) run() {
	ticker := time.NewTicker(cache.interval)
	defer ticker.Stop()
	defer close(cache.done)
	for {
		select {
		case <-cache.stop:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 2*cache.interval)
			if err := cache.syncAndMark(ctx); err != nil {
				if cacheOfflineOnly(cache) {
					cache.repeatDegradedAlert(err)
				} else {
					slog.Warn("SQLite mirror synchronization failed", "error", sanitizedMirrorError(err))
				}
			}
			cancel()
		}
	}
}

func (cache *libSQLCache) close() error {
	if cache == nil {
		return nil
	}
	close(cache.stop)
	<-cache.done
	return cache.store.Close()
}

func remoteApplicationTables(ctx context.Context, remote interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, drivers ...string) ([]string, error) {
	driver := databaseDriverOrDefault(drivers, "libsql")
	query := `SELECT name FROM sqlite_master WHERE type = 'table' AND (substr(name, 1, 4) = 'srv_' OR substr(name, 1, 4) = 'usr_') AND name <> 'srv_rate_limits' ORDER BY name`
	switch driver {
	case "pgx":
		query = `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE' AND LEFT(table_name, 4) IN ('srv_', 'usr_') AND table_name <> 'srv_rate_limits' ORDER BY table_name`
	case "mysql":
		query = `SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE' AND LEFT(table_name, 4) IN ('srv_', 'usr_') AND table_name <> 'srv_rate_limits' ORDER BY table_name`
	case "sqlserver":
		query = `SELECT TABLE_NAME FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_SCHEMA = 'dbo' AND TABLE_TYPE = 'BASE TABLE' AND LEFT(TABLE_NAME, 4) IN ('srv_', 'usr_') AND TABLE_NAME <> 'srv_rate_limits' ORDER BY TABLE_NAME`
	}
	rows, err := remote.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if !safeIdentifier(name) {
			return nil, fmt.Errorf("unexpected remote table name %q", name)
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func quoteIdentifierForDriver(driver, name string) string {
	if !safeIdentifier(name) {
		return ""
	}
	switch normalizeDriver(driver) {
	case "mysql":
		return "`" + name + "`"
	case "sqlserver":
		return "[" + name + "]"
	default:
		return `"` + name + `"`
	}
}

func remoteTableQuote(driver, name string) string {
	quoted := quoteIdentifierForDriver(driver, name)
	if quoted == "" {
		return ""
	}
	if normalizeDriver(driver) == "sqlserver" {
		return "[dbo]." + quoted
	}
	return quoted
}

func remoteTableColumnInfo(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, driver, table string) ([]remoteColumn, error) {
	if !safeIdentifier(table) {
		return nil, fmt.Errorf("invalid table name %q", table)
	}
	if normalizeDriver(driver) == "libsql" || normalizeDriver(driver) == "sqlite" {
		rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+quoteIdentifier(table)+`)`)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		var columns []remoteColumn
		for rows.Next() {
			var cid, notNull, primaryKey int
			var name, dataType string
			var defaultValue sql.NullString
			if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
				return nil, err
			}
			if !safeIdentifier(name) {
				return nil, fmt.Errorf("invalid remote column name %q", name)
			}
			typ := strings.ToUpper(strings.TrimSpace(dataType))
			if typ == "" {
				typ = "TEXT"
			}
			if strings.Contains(typ, "BLOB") {
				typ = "BLOB"
			} else if strings.Contains(typ, "INT") || typ == "BOOLEAN" {
				typ = "INTEGER"
			} else if strings.Contains(typ, "REAL") || strings.Contains(typ, "NUM") || strings.Contains(typ, "FLOAT") || strings.Contains(typ, "DOUBLE") {
				typ = "REAL"
			} else {
				typ = "TEXT"
			}
			definition := typ
			if notNull != 0 {
				definition += " NOT NULL"
			}
			columns = append(columns, remoteColumn{name: name, definition: definition})
		}
		return columns, rows.Err()
	}
	query := `SELECT column_name, data_type, is_nullable, column_default, is_identity FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1 ORDER BY ordinal_position`
	switch normalizeDriver(driver) {
	case "mysql":
		query = `SELECT column_name, data_type, is_nullable, column_default, extra FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? ORDER BY ordinal_position`
	case "sqlserver":
		query = `SELECT COLUMN_NAME, DATA_TYPE, IS_NULLABLE, COLUMN_DEFAULT, COLUMNPROPERTY(OBJECT_ID(QUOTENAME(TABLE_SCHEMA)+'.'+QUOTENAME(TABLE_NAME)), COLUMN_NAME, 'IsIdentity') FROM INFORMATION_SCHEMA.COLUMNS WHERE TABLE_SCHEMA = 'dbo' AND TABLE_NAME = @p1 ORDER BY ORDINAL_POSITION`
	}
	rows, err := db.QueryContext(ctx, query, table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var columns []remoteColumn
	for rows.Next() {
		var name, dataType, nullable string
		var defaultValue sql.NullString
		var identity any
		if err := rows.Scan(&name, &dataType, &nullable, &defaultValue, &identity); err != nil {
			return nil, err
		}
		if !safeIdentifier(name) {
			return nil, fmt.Errorf("invalid remote column name %q", name)
		}
		typ := "TEXT"
		switch strings.ToLower(dataType) {
		case "smallint", "integer", "int", "bigint", "tinyint", "bit", "bool", "boolean":
			typ = "INTEGER"
		case "real", "float", "double", "numeric", "decimal":
			typ = "REAL"
		case "blob", "tinyblob", "mediumblob", "longblob", "binary", "varbinary", "image", "bytea":
			typ = "BLOB"
		}
		definition := typ
		if nullable == "NO" {
			definition += " NOT NULL"
		}
		if isRemoteIdentity(defaultValue, identity) {
			definition += " AUTOINCREMENT"
		}
		if defaultValue.Valid {
			if fallback, ok := sqliteSafeDefault(defaultValue.String); ok {
				definition += " DEFAULT " + fallback
			}
		}
		columns = append(columns, remoteColumn{name: name, definition: definition})
	}
	return columns, rows.Err()
}

func isRemoteIdentity(defaultValue sql.NullString, identity any) bool {
	if defaultValue.Valid && strings.Contains(strings.ToLower(defaultValue.String), "nextval(") {
		return true
	}
	switch value := identity.(type) {
	case string:
		return strings.Contains(strings.ToLower(value), "auto_increment") || strings.EqualFold(value, "yes")
	case []byte:
		text := string(value)
		return strings.Contains(strings.ToLower(text), "auto_increment") || strings.EqualFold(text, "yes")
	case int64:
		return value != 0
	case int32:
		return value != 0
	case bool:
		return value
	}
	return false
}

func sqliteSafeDefault(value string) (string, bool) {
	value = strings.TrimSpace(value)
	for strings.HasPrefix(value, "(") && strings.HasSuffix(value, ")") {
		value = strings.TrimSpace(value[1 : len(value)-1])
	}
	if strings.HasPrefix(value, "N'") {
		value = value[1:]
	}
	upper := strings.ToUpper(value)
	if upper == "CURRENT_TIMESTAMP" || upper == "CURRENT_DATE" || upper == "CURRENT_TIME" || upper == "TRUE" || upper == "FALSE" || upper == "NULL" {
		return upper, true
	}
	if matched, _ := regexp.MatchString(`^[+-]?[0-9]+(?:\.[0-9]+)?$`, value); matched {
		return value, true
	}
	if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
		valid := true
		for i := 1; i < len(value)-1; i++ {
			if value[i] == '\'' {
				if i+1 < len(value)-1 && value[i+1] == '\'' {
					i++
					continue
				}
				valid = false
				break
			}
		}
		if valid {
			return value, true
		}
	}
	if upper == "UNIX_TIMESTAMP()" || strings.HasPrefix(upper, "EXTRACT(EPOCH FROM NOW())") || strings.HasPrefix(upper, "DATEDIFF_BIG(") {
		return `strftime('%s','now')`, true
	}
	return "", false
}

func remoteTablePrimaryKeys(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, driver, table string) ([]string, error) {
	if driver == "sqlite" || driver == "libsql" {
		rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+quoteIdentifier(table)+`)`)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		type primaryKeyColumn struct {
			name  string
			order int
		}
		var primaryKeys []primaryKeyColumn
		for rows.Next() {
			var cid, notNull, primaryKey int
			var name, columnType string
			var defaultValue sql.NullString
			if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
				return nil, err
			}
			if primaryKey > 0 {
				primaryKeys = append(primaryKeys, primaryKeyColumn{name: name, order: primaryKey})
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		sort.Slice(primaryKeys, func(i, j int) bool { return primaryKeys[i].order < primaryKeys[j].order })
		keys := make([]string, len(primaryKeys))
		for index, column := range primaryKeys {
			keys[index] = column.name
		}
		return keys, nil
	}
	query := `SELECT kcu.column_name FROM information_schema.table_constraints tc JOIN information_schema.key_column_usage kcu ON tc.constraint_name = kcu.constraint_name AND tc.table_schema = kcu.table_schema AND tc.table_name = kcu.table_name WHERE tc.constraint_type = 'PRIMARY KEY' AND tc.table_schema = current_schema() AND tc.table_name = $1 ORDER BY kcu.ordinal_position`
	switch normalizeDriver(driver) {
	case "mysql":
		query = `SELECT kcu.column_name FROM information_schema.table_constraints tc JOIN information_schema.key_column_usage kcu ON tc.constraint_name = kcu.constraint_name AND tc.table_schema = kcu.table_schema AND tc.table_name = kcu.table_name WHERE tc.constraint_type = 'PRIMARY KEY' AND tc.table_schema = DATABASE() AND tc.table_name = ? ORDER BY kcu.ordinal_position`
	case "sqlserver":
		query = `SELECT kcu.column_name FROM information_schema.table_constraints tc JOIN information_schema.key_column_usage kcu ON tc.constraint_name = kcu.constraint_name AND tc.table_schema = kcu.table_schema AND tc.table_name = kcu.table_name WHERE tc.constraint_type = 'PRIMARY KEY' AND tc.table_schema = 'dbo' AND tc.table_name = @p1 ORDER BY kcu.ordinal_position`
	}
	rows, err := db.QueryContext(ctx, query, table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var keys []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if !safeIdentifier(name) {
			return nil, fmt.Errorf("invalid remote primary key column %q", name)
		}
		keys = append(keys, name)
	}
	return keys, rows.Err()
}

func remoteTableUniqueKeys(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, driver, table string) ([][]string, error) {
	query := `SELECT tc.constraint_name, kcu.column_name FROM information_schema.table_constraints tc JOIN information_schema.key_column_usage kcu ON tc.constraint_name = kcu.constraint_name AND tc.table_schema = kcu.table_schema AND tc.table_name = kcu.table_name WHERE tc.constraint_type = 'UNIQUE' AND tc.table_schema = current_schema() AND tc.table_name = $1 ORDER BY tc.constraint_name, kcu.ordinal_position`
	switch normalizeDriver(driver) {
	case "mysql":
		query = `SELECT tc.constraint_name, kcu.column_name FROM information_schema.table_constraints tc JOIN information_schema.key_column_usage kcu ON tc.constraint_name = kcu.constraint_name AND tc.table_schema = kcu.table_schema AND tc.table_name = kcu.table_name WHERE tc.constraint_type = 'UNIQUE' AND tc.table_schema = DATABASE() AND tc.table_name = ? ORDER BY tc.constraint_name, kcu.ordinal_position`
	case "sqlserver":
		query = `SELECT tc.constraint_name, kcu.column_name FROM information_schema.table_constraints tc JOIN information_schema.key_column_usage kcu ON tc.constraint_name = kcu.constraint_name AND tc.table_schema = kcu.table_schema AND tc.table_name = kcu.table_name WHERE tc.constraint_type = 'UNIQUE' AND tc.table_schema = 'dbo' AND tc.table_name = @p1 ORDER BY tc.constraint_name, kcu.ordinal_position`
	}
	rows, err := db.QueryContext(ctx, query, table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	type uniqueKey struct {
		name    string
		columns []string
	}
	var groups []uniqueKey
	for rows.Next() {
		var name, column string
		if err := rows.Scan(&name, &column); err != nil {
			return nil, err
		}
		if !safeIdentifier(name) || !safeIdentifier(column) {
			return nil, errors.New("invalid remote unique constraint metadata")
		}
		if len(groups) == 0 || groups[len(groups)-1].name != name {
			groups = append(groups, uniqueKey{name: name})
		}
		groups[len(groups)-1].columns = append(groups[len(groups)-1].columns, column)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	keys := make([][]string, len(groups))
	for i, group := range groups {
		keys[i] = group.columns
	}
	return keys, nil
}

func ensureGenericRemoteCacheTable(ctx context.Context, target *sql.Tx, source interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, driver, table, localTable string) error {
	columns, err := remoteTableColumnInfo(ctx, source, driver, table)
	if err != nil {
		return err
	}
	if len(columns) == 0 {
		return fmt.Errorf("remote schema for %s is unavailable", table)
	}
	keys, err := remoteTablePrimaryKeys(ctx, source, driver, table)
	if err != nil {
		return err
	}
	definitions := make([]string, 0, len(columns)+1)
	identityKey := ""
	for _, column := range columns {
		definition := strings.ReplaceAll(column.definition, " AUTOINCREMENT", "")
		if strings.Contains(column.definition, " AUTOINCREMENT") {
			if len(keys) != 1 || keys[0] != column.name {
				return fmt.Errorf("remote identity column %s.%s is not its sole primary key", table, column.name)
			}
			identityKey = column.name
			definition = "INTEGER PRIMARY KEY AUTOINCREMENT"
		}
		definitions = append(definitions, quoteIdentifier(column.name)+" "+definition)
	}
	if len(keys) > 0 && identityKey == "" {
		quotedKeys := make([]string, len(keys))
		for i, key := range keys {
			quotedKeys[i] = quoteIdentifier(key)
		}
		definitions = append(definitions, "PRIMARY KEY ("+strings.Join(quotedKeys, ",")+")")
	}
	if _, err := target.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+quoteIdentifier(localTable)+` (`+strings.Join(definitions, ",")+`)`); err != nil {
		return fmt.Errorf("create mirror table %s with schema %s: %w", localTable, strings.Join(definitions, ","), err)
	}
	uniqueKeys, err := remoteTableUniqueKeys(ctx, source, driver, table)
	if err != nil {
		return err
	}
	for _, unique := range uniqueKeys {
		if len(unique) == len(keys) && strings.Join(unique, "\x00") == strings.Join(keys, "\x00") {
			continue
		}
		quoted := make([]string, len(unique))
		for i, column := range unique {
			if !safeIdentifier(column) {
				return fmt.Errorf("invalid remote unique column %q", column)
			}
			quoted[i] = quoteIdentifier(column)
		}
		hash := sha256.Sum256([]byte(table + "\x00" + strings.Join(unique, "\x00")))
		indexName := fmt.Sprintf("idx_mirror_uq_%x", hash[:8])
		if _, err := target.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS `+quoteIdentifier(indexName)+` ON `+quoteIdentifier(localTable)+` (`+strings.Join(quoted, ",")+`)`); err != nil {
			return fmt.Errorf("create mirror unique index for %s: %w", table, err)
		}
	}
	indexes, err := remoteTableIndexes(ctx, source, driver, table)
	if err != nil {
		return err
	}
	for _, index := range indexes {
		if index.filtered || len(index.columns) == 0 {
			continue
		}
		quoted := make([]string, len(index.columns))
		for position, column := range index.columns {
			if !safeIdentifier(column) {
				return fmt.Errorf("invalid remote index column %q", column)
			}
			quoted[position] = quoteIdentifier(column)
		}
		hash := sha256.Sum256([]byte(table + "\x00" + index.name))
		indexName := fmt.Sprintf("idx_mirror_%x", hash[:8])
		unique := ""
		if index.unique {
			unique = "UNIQUE "
		}
		statement := `CREATE ` + unique + `INDEX IF NOT EXISTS ` + quoteIdentifier(indexName) + ` ON ` + quoteIdentifier(localTable) + ` (` + strings.Join(quoted, ",") + `)`
		if _, err := target.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("create mirror index %s for %s: %w", index.name, table, err)
		}
	}
	return nil
}

type mirrorIndexDefinition struct {
	name     string
	unique   bool
	filtered bool
	columns  []string
}

func remoteTableIndexes(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, driver, table string) ([]mirrorIndexDefinition, error) {
	var query string
	switch normalizeDriver(driver) {
	case "pgx":
		query = `SELECT indexes.relname, info.indisunique, attributes.attname, pg_get_expr(info.indpred, info.indrelid) FROM pg_class tables JOIN pg_index info ON tables.oid = info.indrelid JOIN pg_class indexes ON info.indexrelid = indexes.oid LEFT JOIN LATERAL unnest(info.indkey) WITH ORDINALITY AS keys(attnum, ordinality) ON true LEFT JOIN pg_attribute attributes ON attributes.attrelid = tables.oid AND attributes.attnum = keys.attnum WHERE tables.relnamespace = current_schema()::regnamespace AND tables.relname = $1 AND NOT info.indisprimary ORDER BY indexes.relname, keys.ordinality`
	case "mysql":
		query = `SELECT index_name, non_unique = 0, column_name, NULL FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ? AND index_name <> 'PRIMARY' ORDER BY index_name, seq_in_index`
	case "sqlserver":
		query = `SELECT indexes.name, indexes.is_unique, columns.name, indexes.filter_definition FROM sys.indexes indexes JOIN sys.index_columns index_columns ON indexes.object_id = index_columns.object_id AND indexes.index_id = index_columns.index_id JOIN sys.columns columns ON index_columns.object_id = columns.object_id AND index_columns.column_id = columns.column_id WHERE indexes.object_id = OBJECT_ID(N'dbo.' + @p1) AND indexes.is_primary_key = 0 AND index_columns.key_ordinal > 0 ORDER BY indexes.name, index_columns.key_ordinal`
	default:
		return nil, fmt.Errorf("remote index inspection is unsupported for %s", driver)
	}
	rows, err := db.QueryContext(ctx, query, table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	byName := make(map[string]*mirrorIndexDefinition)
	for rows.Next() {
		var name string
		var unique bool
		var column, filter sql.NullString
		if err := rows.Scan(&name, &unique, &column, &filter); err != nil {
			return nil, err
		}
		if !safeIdentifier(name) {
			return nil, fmt.Errorf("invalid remote index name %q", name)
		}
		index := byName[name]
		if index == nil {
			index = &mirrorIndexDefinition{name: name, unique: unique, filtered: filter.Valid && strings.TrimSpace(filter.String) != ""}
			byName[name] = index
		}
		if column.Valid {
			if !safeIdentifier(column.String) {
				index.filtered = true
				continue
			}
			index.columns = append(index.columns, column.String)
		} else {
			index.filtered = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	indexes := make([]mirrorIndexDefinition, 0, len(byName))
	for _, index := range byName {
		indexes = append(indexes, *index)
	}
	sort.Slice(indexes, func(i, j int) bool { return indexes[i].name < indexes[j].name })
	return indexes, nil
}

func copyRemoteTable(ctx context.Context, target *sql.Tx, source interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, table, localTable string, drivers ...string) error {
	return copyRemoteTableMode(ctx, target, source, table, localTable, databaseDriverOrDefault(drivers, "libsql"), "", "")
}

func copyRemoteTableIncremental(ctx context.Context, target *sql.Tx, source interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, table, localTable, watermark, driver string) error {
	return copyRemoteTableMode(ctx, target, source, table, localTable, driver, "updated_at", watermark)
}

func remoteMirrorBinaryColumns(ctx context.Context, source interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, driver, table string) (map[string]bool, error) {
	binaryColumns := make(map[string]bool)
	if driver == "sqlite" || driver == "libsql" {
		return binaryColumns, nil
	}
	info, err := remoteTableColumnInfo(ctx, source, driver, table)
	if err != nil {
		return nil, err
	}
	for _, column := range info {
		binaryColumns[column.name] = strings.HasPrefix(column.definition, "BLOB")
	}
	return binaryColumns, nil
}

func copyRemoteTableMode(ctx context.Context, target *sql.Tx, source interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, table, localTable, driver, sinceColumn, watermark string) error {
	columns, err := tableColumns(ctx, source, table, driver)
	if err != nil {
		return err
	}
	binaryColumns := make(map[string]bool)
	if driver != "sqlite" && driver != "libsql" {
		info, err := remoteTableColumnInfo(ctx, source, driver, table)
		if err != nil {
			return err
		}
		for _, column := range info {
			binaryColumns[column.name] = strings.HasPrefix(column.definition, "BLOB")
		}
	}
	if len(columns) == 0 {
		return nil
	}
	quotedTable := remoteTableQuote(driver, table)
	quotedLocalTable := quoteIdentifier(localTable)
	quotedColumns := make([]string, len(columns))
	placeholders := make([]string, len(columns))
	for i, column := range columns {
		quotedColumns[i] = quoteIdentifierForDriver(driver, column)
		placeholders[i] = "?"
	}
	incremental := sinceColumn != "" && containsString(columns, sinceColumn)
	if !incremental {
		if _, err := target.ExecContext(ctx, `DELETE FROM `+quotedLocalTable); err != nil {
			return err
		}
	}
	query := `SELECT ` + strings.Join(quotedColumns, ",") + ` FROM ` + quotedTable
	var queryArgs []any
	if incremental {
		query += ` WHERE ` + quoteIdentifierForDriver(driver, sinceColumn) + ` >= ? OR ` + quoteIdentifierForDriver(driver, sinceColumn) + ` IS NULL`
		query = bindSQLPlaceholders(driver, query)
		queryArgs = append(queryArgs, mirrorWatermarkValue(watermark))
	}
	rows, err := source.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	verb := `INSERT INTO `
	if incremental {
		verb = `INSERT OR REPLACE INTO `
	}
	statement, err := target.PrepareContext(ctx, verb+quotedLocalTable+` (`+strings.Join(quotedColumns, ",")+") VALUES ("+strings.Join(placeholders, ",")+")")
	if err != nil {
		return err
	}
	defer func() { _ = statement.Close() }()
	isAppSecrets := table == tableNameForDriver(driver, "app_secrets")
	var encryptionKey string
	if isAppSecrets {
		encryptionKey = config.Get().Server.Security.EncryptionKey
		if encryptionKey == "" {
			return errors.New("cannot encrypt app_secrets in the local mirror without the at-rest encryption key")
		}
	}
	for rows.Next() {
		values := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		if isAppSecrets {
			for i, column := range columns {
				if column != "value" {
					continue
				}
				var value string
				switch typed := values[i].(type) {
				case string:
					value = typed
				case []byte:
					value = string(typed)
				default:
					return errors.New("remote app_secrets value is not text")
				}
				sealed, err := config.EncryptAtRestSecret(value, encryptionKey)
				if err != nil {
					return fmt.Errorf("encrypt mirrored app_secrets value: %w", err)
				}
				values[i] = sealed
			}
		}
		for i, value := range values {
			if bytes, ok := value.([]byte); ok {
				if binaryColumns[columns[i]] {
					values[i] = append([]byte(nil), bytes...)
				} else {
					values[i] = string(bytes)
				}
			}
		}
		if _, err := statement.ExecContext(ctx, values...); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if incremental {
		return pruneMissingMirrorRows(ctx, target, source, driver, table, localTable)
	}
	return nil
}

func mirrorWatermarkValue(value string) any {
	if integer, err := strconv.ParseInt(value, 10, 64); err == nil {
		return integer
	}
	return value
}

func pruneMissingMirrorRows(ctx context.Context, target *sql.Tx, source interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, driver, table, localTable string) error {
	keys, err := remoteTablePrimaryKeys(ctx, source, driver, table)
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return errors.New("cannot incrementally synchronize a table without a primary key")
	}
	binaryColumns, err := remoteMirrorBinaryColumns(ctx, source, driver, table)
	if err != nil {
		return err
	}
	hash := sha256.Sum256([]byte(table))
	tempTable := fmt.Sprintf("_api_mirror_keys_%x", hash[:8])
	definitions := make([]string, len(keys))
	quotedKeys := make([]string, len(keys))
	placeholders := make([]string, len(keys))
	for index, key := range keys {
		if !safeIdentifier(key) {
			return fmt.Errorf("invalid primary key column %q", key)
		}
		definitions[index] = fmt.Sprintf("k%d", index)
		quotedKeys[index] = quoteIdentifierForDriver(driver, key)
		placeholders[index] = "?"
	}
	if _, err := target.ExecContext(ctx, `CREATE TEMP TABLE `+quoteIdentifier(tempTable)+` (`+strings.Join(definitions, ",")+`)`); err != nil {
		return err
	}
	defer func() {
		_, _ = target.ExecContext(context.Background(), `DROP TABLE IF EXISTS `+quoteIdentifier(tempTable))
	}()
	rows, err := source.QueryContext(ctx, `SELECT `+strings.Join(quotedKeys, ",")+` FROM `+remoteTableQuote(driver, table))
	if err != nil {
		return err
	}
	insert, err := target.PrepareContext(ctx, `INSERT INTO `+quoteIdentifier(tempTable)+` VALUES (`+strings.Join(placeholders, ",")+`)`)
	if err != nil {
		_ = rows.Close()
		return err
	}
	for rows.Next() {
		values := make([]any, len(keys))
		dest := make([]any, len(keys))
		for index := range values {
			dest[index] = &values[index]
		}
		if err := rows.Scan(dest...); err != nil {
			_ = rows.Close()
			_ = insert.Close()
			return err
		}
		for index, value := range values {
			if data, ok := value.([]byte); ok {
				if binaryColumns[keys[index]] {
					values[index] = append([]byte(nil), data...)
				} else {
					values[index] = string(data)
				}
			}
		}
		if _, err := insert.ExecContext(ctx, values...); err != nil {
			_ = rows.Close()
			_ = insert.Close()
			return err
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		_ = insert.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		_ = insert.Close()
		return err
	}
	if err := insert.Close(); err != nil {
		return err
	}
	comparisons := make([]string, len(keys))
	for index, key := range keys {
		comparisons[index] = quoteIdentifier(localTable) + `.` + quoteIdentifier(key) + ` = ` + quoteIdentifier(tempTable) + `.` + quoteIdentifier(definitions[index])
	}
	query := `DELETE FROM ` + quoteIdentifier(localTable) + ` WHERE NOT EXISTS (SELECT 1 FROM ` + quoteIdentifier(tempTable) + ` WHERE ` + strings.Join(comparisons, ` AND `) + `)`
	_, err = target.ExecContext(ctx, query)
	return err
}

func tableColumns(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, table string, drivers ...string) ([]string, error) {
	if !safeIdentifier(table) {
		return nil, fmt.Errorf("invalid table name %q", table)
	}
	driver := databaseDriverOrDefault(drivers, "sqlite")
	if driver != "sqlite" && driver != "libsql" {
		columns, err := remoteTableColumnInfo(ctx, db, driver, table)
		if err != nil {
			return nil, err
		}
		names := make([]string, len(columns))
		for i, column := range columns {
			names[i] = column.name
		}
		return names, nil
	}
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+quoteIdentifier(table)+`)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var columns []string
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return nil, err
		}
		if !safeIdentifier(name) {
			return nil, fmt.Errorf("invalid column name %q in %s", name, table)
		}
		columns = append(columns, name)
	}
	return columns, rows.Err()
}

func seedRestoredSQLite(ctx context.Context, remote *sql.DB, sourcePath string) error {
	info, err := os.Stat(sourcePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("restore seed source %q is a directory", sourcePath)
	}
	empty, err := remoteDatabaseEmpty(ctx, remote)
	if err != nil || !empty {
		return err
	}
	source, err := sql.Open("sqlite", "file:"+filepath.ToSlash(sourcePath)+"?mode=ro")
	if err != nil {
		return fmt.Errorf("open restore seed source: %w", err)
	}
	defer func() { _ = source.Close() }()
	if err := source.PingContext(ctx); err != nil {
		return fmt.Errorf("read restore seed source: %w", err)
	}
	sourceTables, err := sqliteTableNames(ctx, source)
	if err != nil {
		return err
	}
	sort.SliceStable(sourceTables, func(i, j int) bool {
		return restoreTableOrder(sourceTables[i]) < restoreTableOrder(sourceTables[j])
	})
	return withWriteTransaction(ctx, remote, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
			return err
		}
		for _, name := range sourceTables {
			if strings.HasPrefix(name, "sqlite_") || name == cacheStateTable {
				continue
			}
			target := name
			if !strings.HasPrefix(target, "srv_") {
				target = tableNameForDriver("libsql", target)
			}
			if err := ensureRestoredRemoteTable(ctx, tx, target); err != nil {
				return fmt.Errorf("prepare restored table %s: %w", target, err)
			}
			exists, err := remoteTableExists(ctx, tx, target)
			if err != nil {
				return err
			}
			if !exists {
				continue
			}
			if err := seedTable(ctx, tx, source, name, target); err != nil {
				return fmt.Errorf("seed remote table %s: %w", target, err)
			}
		}
		return nil
	})
}

func ensureRestoredRemoteTable(ctx context.Context, tx *sql.Tx, table string) error {
	if !safeIdentifier(table) || !strings.HasPrefix(table, "srv_") {
		return fmt.Errorf("invalid restored remote table %q", table)
	}
	switch strings.TrimPrefix(table, "srv_") {
	case "captcha_challenges":
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS srv_captcha_challenges (
			id VARCHAR(32) PRIMARY KEY,
			answer_hash VARCHAR(64) NOT NULL,
			expires_at TIMESTAMP NOT NULL
		)`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS srv_idx_captcha_challenges_expires ON srv_captcha_challenges(expires_at)`)
		return err
	case "security_pgp_key_metadata":
		_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS srv_security_pgp_key_metadata (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			fingerprint VARCHAR(40) NOT NULL,
			created_at TIMESTAMP NOT NULL,
			expires_at TIMESTAMP,
			last_rotated_at TIMESTAMP,
			keyservers_published TEXT NOT NULL DEFAULT '[]',
			revoked BOOLEAN NOT NULL DEFAULT FALSE
		)`)
		return err
	case "security_pgp_metadata":
		_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS srv_security_pgp_metadata (
			singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
			fingerprint TEXT NOT NULL,
			created_at TEXT NOT NULL,
			expires_at TEXT NOT NULL,
			last_rotated_at TEXT,
			keyservers_published TEXT NOT NULL DEFAULT '{}',
			revoked BOOLEAN NOT NULL DEFAULT FALSE
		)`)
		return err
	case "security_pgp_exports":
		_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS srv_security_pgp_exports (
			actor TEXT PRIMARY KEY,
			last_export_at TEXT NOT NULL
		)`)
		return err
	default:
		return nil
	}
}

func restoreTableOrder(name string) int {
	switch strings.TrimPrefix(name, "srv_") {
	case "owners":
		return 0
	case "api_tokens":
		return 1
	default:
		return 2
	}
}

func remoteDatabaseEmpty(ctx context.Context, remote *sql.DB) (bool, error) {
	tables, err := remoteApplicationTables(ctx, remote)
	if err != nil {
		return false, err
	}
	for _, table := range tables {
		if table == "srv_config_meta" {
			continue
		}
		var count int64
		if err := remote.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+quoteIdentifier(table)).Scan(&count); err != nil {
			return false, err
		}
		if count != 0 {
			return false, nil
		}
	}
	return true, nil
}

func sqliteTableNames(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if !safeIdentifier(name) {
			return nil, fmt.Errorf("invalid SQLite table name %q", name)
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func seedTable(ctx context.Context, target *sql.Tx, source *sql.DB, sourceName, targetName string) error {
	sourceColumns, err := tableColumns(ctx, source, sourceName)
	if err != nil {
		return err
	}
	targetColumns, err := tableColumns(ctx, target, targetName)
	if err != nil {
		return err
	}
	targetSet := make(map[string]bool, len(targetColumns))
	for _, column := range targetColumns {
		targetSet[column] = true
	}
	var columns []string
	for _, column := range sourceColumns {
		if targetSet[column] {
			columns = append(columns, column)
		}
	}
	if len(columns) == 0 {
		return nil
	}
	quoted := make([]string, len(columns))
	placeholders := make([]string, len(columns))
	for i, column := range columns {
		quoted[i], placeholders[i] = quoteIdentifier(column), "?"
	}
	rows, err := source.QueryContext(ctx, `SELECT `+strings.Join(quoted, ",")+` FROM `+quoteIdentifier(sourceName))
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	statement, err := target.PrepareContext(ctx, `INSERT OR IGNORE INTO `+quoteIdentifier(targetName)+` (`+strings.Join(quoted, ",")+") VALUES ("+strings.Join(placeholders, ",")+")")
	if err != nil {
		return err
	}
	defer func() { _ = statement.Close() }()
	for rows.Next() {
		values := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		if _, err := statement.ExecContext(ctx, values...); err != nil {
			return err
		}
	}
	return rows.Err()
}

func remoteTableExists(ctx context.Context, remote interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, name string) (bool, error) {
	var count int
	if err := remote.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&count); err != nil {
		return false, err
	}
	return count == 1, nil
}

func safeIdentifier(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		valid := char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_'
		if !valid {
			return false
		}
	}
	return true
}

func localTableName(remoteName string) string {
	return remoteName
}

func sqliteCacheSQL(query string) string {
	var rewritten strings.Builder
	rewritten.Grow(len(query))
	for i := 0; i < len(query); {
		if query[i] == '\'' {
			end := scanSQLQuoted(query, i, '\'')
			rewritten.WriteString(query[i:end])
			i = end
			continue
		}
		if i+1 < len(query) && query[i] == '-' && query[i+1] == '-' {
			end := i + 2
			for end < len(query) && query[end] != '\n' {
				end++
			}
			rewritten.WriteString(query[i:end])
			i = end
			continue
		}
		if i+1 < len(query) && query[i] == '/' && query[i+1] == '*' {
			end := strings.Index(query[i+2:], "*/")
			if end < 0 {
				rewritten.WriteString(query[i:])
				break
			}
			end += i + 4
			rewritten.WriteString(query[i:end])
			i = end
			continue
		}
		if closing, ok := sqlIdentifierQuote(query[i]); ok {
			end := scanSQLQuoted(query, i, closing)
			quoted := query[i:end]
			rewritten.WriteString(quoted)
			i = end
			continue
		}
		if isSQLIdentifierStart(query[i]) {
			end := i + 1
			for end < len(query) && isSQLIdentifierPart(query[end]) {
				end++
			}
			identifier := query[i:end]
			rewritten.WriteString(identifier)
			i = end
			continue
		}
		rewritten.WriteByte(query[i])
		i++
	}
	return rewritten.String()
}

func scanSQLQuoted(query string, start int, closing byte) int {
	for i := start + 1; i < len(query); i++ {
		if query[i] != closing {
			continue
		}
		if i+1 < len(query) && query[i+1] == closing {
			i++
			continue
		}
		return i + 1
	}
	return len(query)
}

func sqlIdentifierQuote(char byte) (byte, bool) {
	switch char {
	case '"', '`':
		return char, true
	case '[':
		return ']', true
	default:
		return 0, false
	}
}

func isSQLIdentifierStart(char byte) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char == '_'
}

func isSQLIdentifierPart(char byte) bool {
	return isSQLIdentifierStart(char) || char >= '0' && char <= '9'
}

func quoteIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func rewriteSQLTables(query string) string {
	mu.RLock()
	driver := serverDriver
	mu.RUnlock()
	if tableNameForDriver(driver, "probe") == "probe" {
		return query
	}
	sqlTableRewriteOnce.Do(func() {
		tables := []string{
			"config", "config_meta", "app_secrets", "owners", "api_tokens", "audit_log",
			"scheduler_tasks", "scheduler_history", "backups", "security_reports", "security_thanks",
			"rate_limits", "server_stats", "server_request_hours", "server_state", "captcha_challenges", "security_pgp_key_metadata", "security_pgp_metadata", "security_pgp_exports",
		}
		for _, table := range tables {
			quoted := regexp.QuoteMeta(table)
			for _, verb := range []string{"FROM", "JOIN", "INTO", "UPDATE", "TABLE", "ON", "REFERENCES"} {
				pattern := regexp.MustCompile(`(?i)(\b` + verb + `\s+)([` + "\"" + `]?)(` + quoted + `)\b`)
				sqlTableRewriteRules = append(sqlTableRewriteRules, sqlRewriteRule{pattern: pattern, name: table})
			}
			pattern := regexp.MustCompile(`(?i)(\btable_info\s*\(\s*)([` + "\"" + `]?)(` + quoted + `)\b`)
			sqlTableRewriteRules = append(sqlTableRewriteRules, sqlRewriteRule{pattern: pattern, name: table})
		}
	})
	for _, rule := range sqlTableRewriteRules {
		query = rule.pattern.ReplaceAllString(query, `${1}${2}`+tableNameForDriver(driver, rule.name))
	}
	query = rewriteSQLObjectName(query, `(?i)(\bCREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:IF\s+NOT\s+EXISTS\s+)?)([A-Za-z_][A-Za-z0-9_]*)`)
	query = rewriteSQLObjectName(query, `(?i)(\bDROP\s+INDEX\s+(?:IF\s+EXISTS\s+)?)([A-Za-z_][A-Za-z0-9_]*)`)
	query = rewriteSQLObjectName(query, `(?i)(\bCREATE\s+TRIGGER\s+(?:IF\s+NOT\s+EXISTS\s+)?)([A-Za-z_][A-Za-z0-9_]*)`)
	return query
}

func rewriteSQLObjectName(query, expression string) string {
	mu.RLock()
	driver := serverDriver
	mu.RUnlock()
	pattern := regexp.MustCompile(expression)
	return pattern.ReplaceAllStringFunc(query, func(match string) string {
		parts := pattern.FindStringSubmatch(match)
		if len(parts) != 3 || strings.HasPrefix(parts[2], "srv_") {
			return match
		}
		return parts[1] + tableNameForDriver(driver, parts[2])
	})
}

func execTxContext(ctx context.Context, tx *sql.Tx, query string, args ...any) (sql.Result, error) {
	if _, ok := mirrorWriteTxs.Load(tx); ok {
		return tx.ExecContext(ctx, bindSQLPlaceholders("sqlite", rewriteSQLTables(query)), args...)
	}
	serverQuery, args, err := rewriteServerSQLWithArgs(query, args)
	if err != nil {
		return nil, err
	}
	return tx.ExecContext(ctx, serverQuery, args...)
}

func queryTxContext(ctx context.Context, tx *sql.Tx, query string, args ...any) (*sql.Rows, error) {
	if _, ok := mirrorWriteTxs.Load(tx); ok {
		return tx.QueryContext(ctx, bindSQLPlaceholders("sqlite", rewriteSQLTables(query)), args...)
	}
	serverQuery, args, err := rewriteServerSQLWithArgs(query, args)
	if err != nil {
		return nil, err
	}
	return tx.QueryContext(ctx, serverQuery, args...)
}

func queryRowTxContext(ctx context.Context, tx *sql.Tx, query string, args ...any) *sql.Row {
	if _, ok := mirrorWriteTxs.Load(tx); ok {
		return tx.QueryRowContext(ctx, bindSQLPlaceholders("sqlite", rewriteSQLTables(query)), args...)
	}
	serverQuery, serverArgs, err := rewriteServerSQLWithArgs(query, args)
	if err != nil {
		serverQuery = bindServerSQLPlaceholders(rewriteSQLTables(query))
		serverArgs = args
	}
	return tx.QueryRowContext(ctx, serverQuery, serverArgs...)
}
