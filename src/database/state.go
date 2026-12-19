package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// GetServerState reads a persistent non-secret server-state value. A missing
// key returns an empty string and a nil error.
func GetServerState(ctx context.Context, key string) (string, error) {
	db := GetServerDB()
	if db == nil {
		return "", errors.New("server state: database not initialized")
	}
	query := `SELECT value FROM ` + TableName("server_state") + ` WHERE key = ?`
	queryCtx, cancel := context.WithTimeout(ctx, timeoutSimpleSelect)
	defer cancel()
	var value sql.NullString
	if err := queryRowContext(queryCtx, db, query, key).Scan(&value); err != nil {
		recordQueryError(query, err)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("server state: read %s: %w", key, err)
	}
	return value.String, nil
}

// SetServerState persists a non-secret server-state value.
func SetServerState(ctx context.Context, key, value string) error {
	db := serverWriteDB()
	if db == nil {
		return errors.New("server state: database not initialized")
	}
	query := `INSERT INTO ` + TableName("server_state") + ` (key, value, updated_at)
		VALUES (?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(key) DO UPDATE SET
			value = excluded.value,
			updated_at = excluded.updated_at`
	queryCtx, cancel := context.WithTimeout(ctx, timeoutWrite)
	defer cancel()
	if _, err := execContext(queryCtx, db, query, key, value); err != nil {
		recordQueryError(query, err)
		return fmt.Errorf("server state: write %s: %w", key, err)
	}
	return nil
}
