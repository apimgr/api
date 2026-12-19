package database

import (
	"strings"
	"testing"
)

func TestBindSQLPlaceholders(t *testing.T) {
	tests := []struct {
		name   string
		driver string
		query  string
		want   string
	}{
		{
			name:   "postgres skips literals comments and dollar-quoted strings",
			driver: "pgx",
			query:  "SELECT ?, '?', \"?\", `?`, [?], $$?$$, $body$?$body$ -- ?\nWHERE id = ? /* ? */",
			want:   "SELECT $1, '?', \"?\", `?`, [?], $$?$$, $body$?$body$ -- ?\nWHERE id = $2 /* ? */",
		},
		{
			name:   "mssql skips escaped bracket identifiers and strings",
			driver: "mssql",
			query:  "SELECT ?, 'it''s ?', [a?], [b]]?], \"?\" -- ?\nWHERE id = ?",
			want:   "SELECT @p1, 'it''s ?', [a?], [b]]?], \"?\" -- ?\nWHERE id = @p2",
		},
		{
			name:   "mysql keeps question-mark placeholders",
			driver: "mysql",
			query:  "SELECT ? WHERE id = ?",
			want:   "SELECT ? WHERE id = ?",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := bindSQLPlaceholders(test.driver, test.query); got != test.want {
				t.Fatalf("bindSQLPlaceholders() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestRewriteSQLDialect(t *testing.T) {
	const conditional = `INSERT INTO security_pgp_exports (actor, last_export_at)
		VALUES (?, ?) ON CONFLICT(actor) DO UPDATE SET last_export_at = excluded.last_export_at
		WHERE security_pgp_exports.last_export_at <= ?`
	t.Run("mysql conditional update preserves argument order", func(t *testing.T) {
		got, err := rewriteSQLDialect("mysql", conditional)
		if err != nil {
			t.Fatal(err)
		}
		want := "ON DUPLICATE KEY UPDATE last_export_at = IF(security_pgp_exports.last_export_at <= ?, VALUES(last_export_at), last_export_at)"
		if !strings.Contains(got, want) {
			t.Fatalf("rewriteSQLDialect() = %q, want clause %q", got, want)
		}
		if strings.Count(got, "?") != 3 {
			t.Fatalf("rewritten query has %d placeholders, want 3: %q", strings.Count(got, "?"), got)
		}
	})
	t.Run("mysql arithmetic upsert uses inserted value", func(t *testing.T) {
		got, err := rewriteSQLDialect("mysql", `INSERT INTO server_request_hours (hour, count) VALUES (?, ?) ON CONFLICT(hour) DO UPDATE SET count = count + excluded.count`)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(got, "ON DUPLICATE KEY UPDATE count = count + VALUES(count)") {
			t.Fatalf("unexpected rewrite: %q", got)
		}
	})
	t.Run("mysql targeted do nothing uses guarded insert", func(t *testing.T) {
		query := `INSERT INTO app_secrets (name, value) VALUES (?, ?) ON CONFLICT(name) DO NOTHING`
		got, err := rewriteSQLDialect("mysql", query)
		if err != nil {
			t.Fatal(err)
		}
		for _, fragment := range []string{"INSERT INTO app_secrets (name, value) SELECT source.`name`, source.`value`", "FROM (SELECT ? AS `name`, ? AS `value`) AS source", "WHERE NOT EXISTS (SELECT 1 FROM app_secrets AS existing WHERE existing.`name` = source.`name`)"} {
			if !strings.Contains(got, fragment) {
				t.Fatalf("rewrite missing %q in %q", fragment, got)
			}
		}
		if strings.Count(got, "?") != 2 || strings.Contains(got, "ON DUPLICATE KEY") {
			t.Fatalf("unexpected no-op rewrite: %q", got)
		}
	})
	t.Run("remote reserved key identifiers are quoted without changing syntax", func(t *testing.T) {
		mysql, err := rewriteSQLDialect("mysql", `INSERT INTO config (key, value) VALUES (?, 'key') ON CONFLICT(key) DO UPDATE SET value = excluded.value`)
		if err != nil {
			t.Fatal(err)
		}
		for _, fragment := range []string{"config (`key`, value)", "VALUES (?, 'key')", "ON DUPLICATE KEY UPDATE"} {
			if !strings.Contains(mysql, fragment) {
				t.Fatalf("MySQL rewrite missing %q in %q", fragment, mysql)
			}
		}
		if got := quoteRemoteReservedIdentifiers("mysql", "SELECT 'key' -- key\nWHERE key = ?"); got != "SELECT 'key' -- key\nWHERE `key` = ?" {
			t.Fatalf("MySQL reserved identifier rewrite changed a literal or comment: %q", got)
		}
		mssql, err := rewriteSQLDialect("sqlserver", `INSERT INTO config (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`)
		if err != nil {
			t.Fatal(err)
		}
		for _, fragment := range []string{"source.[key]", "target.[key]", "INSERT ([key], value)"} {
			if !strings.Contains(mssql, fragment) {
				t.Fatalf("SQL Server rewrite missing %q in %q", fragment, mssql)
			}
		}
	})
	t.Run("mssql emits locked merge and conditional update", func(t *testing.T) {
		got, err := rewriteSQLDialect("mssql", conditional)
		if err != nil {
			t.Fatal(err)
		}
		got = bindSQLPlaceholders("mssql", got)
		for _, fragment := range []string{"MERGE security_pgp_exports WITH (HOLDLOCK) AS target", "WHEN MATCHED AND target.last_export_at <= @p3 THEN UPDATE SET target.last_export_at = source.last_export_at", "WHEN NOT MATCHED THEN INSERT (actor, last_export_at) VALUES (source.actor, source.last_export_at)"} {
			if !strings.Contains(got, fragment) {
				t.Fatalf("rewrite missing %q in %q", fragment, got)
			}
		}
		if strings.Contains(got, "ON CONFLICT") || strings.Count(got, "@p") != 3 {
			t.Fatalf("bad bind/rewrite result: %q", got)
		}
	})
	t.Run("mssql do nothing omits matched action", func(t *testing.T) {
		got, err := rewriteSQLDialect("mssql", `INSERT INTO security_thanks (tracking_id, credit) VALUES (?, ?) ON CONFLICT(tracking_id) DO NOTHING`)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "MERGE security_thanks WITH (HOLDLOCK)") || strings.Contains(got, "WHEN MATCHED") {
			t.Fatalf("unexpected no-op merge: %q", got)
		}
	})
	t.Run("remote unix time forms", func(t *testing.T) {
		legacyTime := mysqlLegacyTime.Swap(false)
		defer mysqlLegacyTime.Store(legacyTime)
		query := `UPDATE x SET created = strftime('%s','now'), text='strftime(%s,now)' WHERE id = ? -- strftime('%s','now')`
		for driver, want := range map[string]string{"pgx": "EXTRACT(EPOCH FROM NOW())::bigint", "mysql": "UNIX_TIMESTAMP()", "mssql": "DATEDIFF_BIG(SECOND, '1970-01-01', SYSUTCDATETIME())"} {
			got, err := rewriteSQLDialect(driver, query)
			if err != nil || !strings.Contains(got, want) {
				t.Fatalf("%s rewrite = %q, error %v", driver, got, err)
			}
			if strings.Contains(got, "-- "+want) {
				t.Fatalf("rewrote SQL comment for %s: %q", driver, got)
			}
		}
	})
	t.Run("column dependent unix time remains untouched", func(t *testing.T) {
		query := `UPDATE rate_limits SET window_start = CAST(strftime('%s', window_start) AS INTEGER)`
		for _, driver := range []string{"pgx", "mysql", "mssql"} {
			got, err := rewriteSQLDialect(driver, query)
			if err != nil || got != query {
				t.Fatalf("%s rewrite = %q, error %v", driver, got, err)
			}
		}
	})
	t.Run("sqlite and libsql remain byte-for-byte unchanged", func(t *testing.T) {
		for _, driver := range []string{"sqlite", "libsql"} {
			got, err := rewriteSQLDialect(driver, conditional)
			if err != nil || got != conditional {
				t.Fatalf("%s rewrite changed query: %q, error %v", driver, got, err)
			}
		}
	})
}

func TestMySQLVersionTimeCompatibility(t *testing.T) {
	for _, test := range []struct {
		version string
		want    bool
	}{
		{"5.7.44", true},
		{"8.0.27", true},
		{"8.0.28", false},
		{"8.4.0", false},
		{"5.5.5-10.5.18-MariaDB", true},
		{"10.11.7-MariaDB", true},
		{"11.5.0-MariaDB", false},
	} {
		if got := mysqlVersionNeedsApplicationTime(test.version); got != test.want {
			t.Errorf("mysqlVersionNeedsApplicationTime(%q) = %v, want %v", test.version, got, test.want)
		}
	}
}

func TestLegacyMySQLApplicationTimeKeepsPlaceholderOrder(t *testing.T) {
	mu.Lock()
	oldDriver := serverDriver
	serverDriver = "mysql"
	mu.Unlock()
	oldLegacy := mysqlLegacyTime.Swap(true)
	t.Cleanup(func() {
		mysqlLegacyTime.Store(oldLegacy)
		mu.Lock()
		serverDriver = oldDriver
		mu.Unlock()
	})
	for _, test := range []struct {
		query     string
		args      []any
		timeIndex int
	}{
		{`UPDATE owners SET updated_at = strftime('%s','now') WHERE id = ?`, []any{"owner"}, 0},
		{`INSERT INTO owners (id, updated_at) VALUES (?, strftime('%s','now'))`, []any{"owner"}, 1},
	} {
		query, args, err := rewriteServerSQLWithArgs(test.query, test.args)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(query, "?") {
			t.Fatalf("query has no bound parameters: %q", query)
		}
		if len(args) != 2 {
			t.Fatalf("argument count = %d, want 2", len(args))
		}
		if _, ok := args[test.timeIndex].(int64); !ok {
			t.Errorf("time argument type = %T, want int64", args[test.timeIndex])
		}
		if args[1-test.timeIndex] != "owner" {
			t.Errorf("original argument order changed: %#v", args)
		}
	}
}

func TestMySQLApplicationTimeMarkerIsDriverSpecific(t *testing.T) {
	oldLegacy := mysqlLegacyTime.Swap(true)
	t.Cleanup(func() { mysqlLegacyTime.Store(oldLegacy) })
	query := "UPDATE owners SET updated_at = " + mysqlApplicationTimeMarker + " WHERE id = ?"
	args := []any{"owner"}
	gotQuery, gotArgs, err := replaceMySQLApplicationTimeArgs("sqlserver", query, args)
	if err != nil {
		t.Fatal(err)
	}
	if gotQuery != query || len(gotArgs) != 1 || gotArgs[0] != "owner" {
		t.Fatalf("non-MySQL marker rewrite = (%q, %#v), want unchanged query and arguments", gotQuery, gotArgs)
	}
	gotQuery, gotArgs, err = replaceMySQLApplicationTimeArgs("mariadb", query, args)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(gotQuery, mysqlApplicationTimeMarker) || len(gotArgs) != 2 || gotArgs[0] == "owner" || gotArgs[1] != "owner" {
		t.Fatalf("MariaDB marker rewrite = (%q, %#v), want a timestamp argument before the owner", gotQuery, gotArgs)
	}
}
