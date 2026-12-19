package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMirrorJournalPersistsOrderedEntriesAndMetadata(t *testing.T) {
	ctx := context.Background()
	cache, err := openLibSQLCache(filepath.Join(t.TempDir(), "cache.db"), 1, time.Second, time.Minute, true)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cache.store.Close() })

	first := mirrorJournalEntry{
		TableName: "srv_items",
		RowKey:    "item-1",
		Op:        "insert",
		RowData:   json.RawMessage(`{"id":"item-1","value":"first"}`),
		WrittenAt: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
	}
	second := mirrorJournalEntry{
		TableName:     "srv_items",
		RowKey:        "item-2",
		Op:            "update",
		RowData:       json.RawMessage(`{"id":"item-2","value":"second"}`),
		BaseUpdatedAt: sql.NullString{String: "2026-12-18T11:00:00Z", Valid: true},
		BaseRow:       json.RawMessage(`{"id":"item-2","value":"old"}`),
		WrittenAt:     first.WrittenAt.Add(time.Second),
	}
	tx, err := cache.store.writeDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	firstSeq, err := appendMirrorJournal(ctx, tx, first)
	require.NoError(t, err)
	secondSeq, err := appendMirrorJournal(ctx, tx, second)
	require.NoError(t, err)
	require.NoError(t, updateMirrorTableMeta(ctx, tx, "srv_items", first.WrittenAt, sql.NullString{String: "v2", Valid: true}))
	require.NoError(t, markMirrorTableDirty(ctx, tx, "srv_items", first.WrittenAt))
	require.NoError(t, tx.Commit())
	require.Less(t, firstSeq, secondSeq)

	entries, err := readMirrorJournal(ctx, cache.store.readDB)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	require.Equal(t, firstSeq, entries[0].Seq)
	require.Equal(t, "insert", entries[0].Op)
	require.Equal(t, "2026-12-18T11:00:00Z", entries[1].BaseUpdatedAt.String)
	require.JSONEq(t, string(second.BaseRow), string(entries[1].BaseRow))
	var watermark string
	require.NoError(t, cache.store.readDB.QueryRowContext(ctx, `SELECT watermark FROM cache_meta WHERE table_name = ?`, "srv_items").Scan(&watermark))
	require.Equal(t, "v2", watermark)

	tx, err = cache.store.writeDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, clearMirrorTableDirty(ctx, tx, "srv_items"))
	require.NoError(t, tx.Commit())
	var dirty int
	require.NoError(t, cache.store.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM cache_dirty WHERE table_name = ?`, "srv_items").Scan(&dirty))
	require.Zero(t, dirty)

	require.NoError(t, acknowledgeMirrorJournal(ctx, cache.store.writeDB, firstSeq))
	entries, err = readMirrorJournal(ctx, cache.store.readDB)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, secondSeq, entries[0].Seq)
}

func TestMirrorQueryTablesFindsEveryScopedReadTable(t *testing.T) {
	query := `SELECT 'FROM srv_fake' FROM srv_items i JOIN "usr_members" m ON m.id = i.owner_id
		WHERE i.note = 'JOIN srv_ignored' /* FROM srv_comment */ AND i.id = ?`
	require.Equal(t, []string{"srv_items", "usr_members"}, mirrorQueryTables(query))
	require.Empty(t, mirrorQueryTables(`SELECT 1 -- FROM srv_ignored`))
}

func TestMirrorQueryFreshRequiresEveryTableAndCleanMetadata(t *testing.T) {
	ctx := context.Background()
	cache, err := openLibSQLCache(filepath.Join(t.TempDir(), "cache.db"), 1, time.Second, time.Minute, true)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cache.store.Close() })
	now := time.Now().UTC()
	tx, err := cache.store.writeDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, updateMirrorTableMeta(ctx, tx, "srv_items", now, sql.NullString{}))
	require.NoError(t, updateMirrorTableMeta(ctx, tx, "usr_members", now, sql.NullString{}))
	require.NoError(t, tx.Commit())
	query := `SELECT i.id FROM srv_items i JOIN usr_members m ON m.id = i.owner_id`
	require.True(t, mirrorQueryFresh(ctx, cache, query))
	tx, err = cache.store.writeDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, markMirrorTableDirty(ctx, tx, "usr_members", now))
	require.NoError(t, tx.Commit())
	require.False(t, mirrorQueryFresh(ctx, cache, query))
}

func TestResetSQLiteCachePreservesPendingJournal(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "cache.db")
	cache, err := openLibSQLCache(path, 1, time.Second, time.Minute, true)
	require.NoError(t, err)
	tx, err := cache.store.writeDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = appendMirrorJournal(ctx, tx, mirrorJournalEntry{
		TableName: "srv_items",
		RowKey:    "item-1",
		Op:        "insert",
		RowData:   json.RawMessage(`{"id":"item-1"}`),
	})
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.NoError(t, cache.store.Close())

	err = resetSQLiteCacheWhenJournalEmpty(path)
	require.ErrorContains(t, err, "pending journal entries")
	_, err = os.Stat(path)
	require.NoError(t, err)
}

func TestResetSQLiteCacheRemovesEmptyJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.db")
	cache, err := openLibSQLCache(path, 1, time.Second, time.Minute, true)
	require.NoError(t, err)
	require.NoError(t, cache.store.Close())
	require.NoError(t, resetSQLiteCacheWhenJournalEmpty(path))
	_, err = os.Stat(path)
	require.ErrorIs(t, err, os.ErrNotExist)
}
