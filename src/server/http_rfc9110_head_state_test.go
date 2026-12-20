package server

import (
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/apimgr/api/src/database"
)

type rfc9110ProductTableState struct {
	Name   string   `json:"name"`
	Schema string   `json:"schema"`
	Rows   []string `json:"rows"`
}

func snapshotRFC9110ProductDatabaseState(t *testing.T) string {
	t.Helper()
	db := database.GetServerDB()
	if db == nil {
		t.Fatal("server database is not initialized")
	}

	tableRows, err := db.Query("SELECT name, sql FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		t.Fatalf("list product database tables: %v", err)
	}
	var tables []rfc9110ProductTableState
	for tableRows.Next() {
		var name string
		var schema sql.NullString
		if err := tableRows.Scan(&name, &schema); err != nil {
			closeRFC9110Rows(t, tableRows)
			t.Fatalf("read product database table: %v", err)
		}
		if isRFC9110OperationalDatabaseTable(name) {
			continue
		}
		state := rfc9110ProductTableState{Name: name, Schema: schema.String}
		query := `SELECT * FROM "` + strings.ReplaceAll(name, `"`, `""`) + `"`
		rows, err := db.Query(query)
		if err != nil {
			closeRFC9110Rows(t, tableRows)
			t.Fatalf("read product table %q: %v", name, err)
		}
		columns, err := rows.Columns()
		if err != nil {
			closeRFC9110Rows(t, rows)
			closeRFC9110Rows(t, tableRows)
			t.Fatalf("read columns for product table %q: %v", name, err)
		}
		for rows.Next() {
			values := make([]any, len(columns))
			destinations := make([]any, len(columns))
			for i := range values {
				destinations[i] = &values[i]
			}
			if err := rows.Scan(destinations...); err != nil {
				closeRFC9110Rows(t, rows)
				closeRFC9110Rows(t, tableRows)
				t.Fatalf("read row from product table %q: %v", name, err)
			}
			encoded, err := json.Marshal(values)
			if err != nil {
				closeRFC9110Rows(t, rows)
				closeRFC9110Rows(t, tableRows)
				t.Fatalf("encode row from product table %q: %v", name, err)
			}
			state.Rows = append(state.Rows, string(encoded))
		}
		if err := rows.Err(); err != nil {
			closeRFC9110Rows(t, rows)
			closeRFC9110Rows(t, tableRows)
			t.Fatalf("iterate product table %q: %v", name, err)
		}
		if err := rows.Close(); err != nil {
			closeRFC9110Rows(t, tableRows)
			t.Fatalf("close product table %q: %v", name, err)
		}
		sort.Strings(state.Rows)
		tables = append(tables, state)
	}
	if err := tableRows.Err(); err != nil {
		closeRFC9110Rows(t, tableRows)
		t.Fatalf("iterate product database tables: %v", err)
	}
	if err := tableRows.Close(); err != nil {
		t.Fatalf("close product database table list: %v", err)
	}
	encoded, err := json.Marshal(tables)
	if err != nil {
		t.Fatalf("encode product database state: %v", err)
	}
	return string(encoded)
}

func closeRFC9110Rows(t *testing.T, rows *sql.Rows) {
	t.Helper()
	if err := rows.Close(); err != nil {
		t.Errorf("close product database rows: %v", err)
	}
}

func isRFC9110OperationalDatabaseTable(name string) bool {
	name = strings.TrimPrefix(name, "srv_")
	switch name {
	case "audit_log", "rate_limits", "server_request_hours", "server_stats":
		return true
	default:
		return false
	}
}
