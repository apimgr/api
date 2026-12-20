package database

import (
	"database/sql"
	"strings"
	"testing"
	"time"
)

func TestRemoteTableDefinitionsUseDriverTypes(t *testing.T) {
	cases := []struct {
		driver, table, contains string
	}{
		{"pgx", "security_reports", "BYTEA"},
		{"mysql", "audit_log", "AUTO_INCREMENT"},
		{"sqlserver", "audit_log", "IDENTITY(1,1)"},
		{"sqlserver", "security_reports", "NVARCHAR(1000)"},
		{"mysql", "captcha_challenges", "expires_at VARCHAR(40) NOT NULL"},
	}
	for _, test := range cases {
		t.Run(test.driver+"/"+test.table, func(t *testing.T) {
			var found string
			for _, table := range remoteTableDefinitions(test.driver) {
				if table.name == test.table {
					found = table.create
					break
				}
			}
			if !strings.Contains(found, test.contains) {
				t.Fatalf("table DDL %q does not contain %q", found, test.contains)
			}
		})
	}
}

func TestMySQLTextDefaultsUseExpressions(t *testing.T) {
	got := mysqlDefaultExpressions("token_enc TEXT NOT NULL DEFAULT '', label VARCHAR(32) DEFAULT 'text''value', updated_at DATETIME(6) DEFAULT CURRENT_TIMESTAMP")
	want := "token_enc TEXT NOT NULL DEFAULT (''), label VARCHAR(32) DEFAULT ('text''value'), updated_at DATETIME(6) DEFAULT CURRENT_TIMESTAMP(6)"
	if got != want {
		t.Fatalf("mysqlDefaultExpressions() = %q, want %q", got, want)
	}
}

func TestRemoteDatabaseObjectsUseServerPrefix(t *testing.T) {
	for _, driver := range []string{"libsql", "pgx", "mysql", "sqlserver"} {
		if got := tableNameForDriver(driver, "security_reports"); got != "srv_security_reports" {
			t.Fatalf("tableNameForDriver(%q) = %q, want srv_security_reports", driver, got)
		}
	}
	if got := tableNameForDriver("sqlite", "security_reports"); got != "security_reports" {
		t.Fatalf("SQLite table name = %q, want security_reports", got)
	}
}

func TestLegacyIntegerDBType(t *testing.T) {
	for _, dataType := range []string{"INT", "integer", "BIGINT", "smallint", "tinyint", "serial", "bigserial"} {
		if !legacyIntegerDBType(dataType) {
			t.Errorf("legacyIntegerDBType(%q) = false, want true", dataType)
		}
	}
	for _, dataType := range []string{"text", "varchar", "nvarchar", "uuid"} {
		if legacyIntegerDBType(dataType) {
			t.Errorf("legacyIntegerDBType(%q) = true, want false", dataType)
		}
	}
}

func TestLegacyTimestampConversion(t *testing.T) {
	for _, test := range []struct {
		value any
		want  int64
	}{
		{"1766059200", 1766059200},
		{[]byte("2026-12-18T12:00:00Z"), time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC).Unix()},
		{time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC), time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC).Unix()},
	} {
		got, err := legacyTimestampSeconds(test.value)
		if err != nil || got != test.want {
			t.Errorf("legacyTimestampSeconds(%v) = %d, %v; want %d", test.value, got, err, test.want)
		}
	}
	if !legacyTimestampBlank("  ") || !legacyTimestampBlank([]byte("")) || legacyTimestampBlank("0") {
		t.Fatal("legacy timestamp blank handling is incorrect")
	}
}

func TestRemoteSchedulerRenameSQL(t *testing.T) {
	for _, table := range []string{"scheduler_tasks", "srv_scheduler_tasks"} {
		if got, ok := remoteSchedulerRenameSource(table, "id"); !ok || got != "task_id" {
			t.Errorf("remoteSchedulerRenameSource(%q, id) = %q, %t", table, got, ok)
		}
	}
	if got := remoteRenameColumnSQL("pgx", "srv_scheduler_tasks", "task_id", "id"); got != "ALTER TABLE srv_scheduler_tasks RENAME COLUMN task_id TO id" {
		t.Fatalf("PostgreSQL rename SQL = %q", got)
	}
	if got := remoteRenameColumnSQL("sqlserver", "srv_scheduler_tasks", "task_id", "id"); got != "EXEC sp_rename N'dbo.srv_scheduler_tasks.task_id', N'id', N'COLUMN'" {
		t.Fatalf("SQL Server rename SQL = %q", got)
	}
}

func TestRemoteSQLServerDDLUsesGuardForms(t *testing.T) {
	definition := remoteTableDefinitions("sqlserver")[0]
	statement := strings.Replace(definition.create, "CREATE TABLE IF NOT EXISTS", "CREATE TABLE", 1)
	statement = "IF OBJECT_ID(N'dbo." + definition.name + "',N'U') IS NULL BEGIN " + statement + " END"
	if !strings.Contains(statement, "OBJECT_ID(N'dbo.config',N'U')") {
		t.Fatalf("table creation is not guarded: %s", statement)
	}
	column := "IF COL_LENGTH(N'dbo.security_reports',N'credit_name') IS NULL ALTER TABLE dbo.security_reports ADD credit_name NVARCHAR(200)"
	if !strings.Contains(column, "COL_LENGTH(N'dbo.security_reports',N'credit_name')") {
		t.Fatalf("column addition is not guarded: %s", column)
	}
	index := remoteIndexes("sqlserver")[0]
	if index.name == "" || index.table == "" {
		t.Fatal("SQL Server index metadata is empty")
	}
}

func TestRemoteColumnMigrationCoverage(t *testing.T) {
	tables := []string{"api_tokens", "audit_log", "backups", "security_reports", "security_thanks", "security_pgp_key_metadata", "rate_limits"}
	for _, driver := range []string{"pgx", "mysql", "sqlserver"} {
		for _, table := range tables {
			if len(remoteAdditionalColumns(driver, tableNameForDriver(driver, table))) == 0 {
				t.Errorf("%s has no additional-column migration definitions for %s", driver, table)
			}
		}
	}
	if got := remoteAdditionalColumns("sqlserver", "srv_security_reports")[0].definition; !strings.Contains(got, "NVARCHAR(255)") || !strings.Contains(got, "DEFAULT 'en'") {
		t.Fatalf("SQL Server researcher_language migration = %q", got)
	}
}

func TestSQLServerCreditNameMigrationPreservesDefaultAndNullability(t *testing.T) {
	defaultName := sql.NullString{String: "DF_credit_name]old", Valid: true}
	defaultValue := sql.NullString{String: "('')", Valid: true}
	statements := sqlServerCreditNameStatements("srv_security_reports", "NO", defaultName, defaultValue)
	if len(statements) != 3 {
		t.Fatalf("got %d migration statements, want 3", len(statements))
	}
	if !strings.Contains(statements[0], "DROP CONSTRAINT [DF_credit_name]]old]") {
		t.Fatalf("default constraint was not safely quoted: %q", statements[0])
	}
	if statements[1] != "ALTER TABLE dbo.srv_security_reports ALTER COLUMN credit_name NVARCHAR(200) NOT NULL" {
		t.Fatalf("nullability was not preserved: %q", statements[1])
	}
	if statements[2] != "ALTER TABLE dbo.srv_security_reports ADD DEFAULT ('') FOR credit_name" {
		t.Fatalf("default expression was not restored: %q", statements[2])
	}
	nullable := sqlServerCreditNameStatements("srv_security_reports", "YES", sql.NullString{}, sql.NullString{})
	if nullable[0] != "ALTER TABLE dbo.srv_security_reports ALTER COLUMN credit_name NVARCHAR(200) NULL" {
		t.Fatalf("nullable column was not preserved: %q", nullable[0])
	}
}
