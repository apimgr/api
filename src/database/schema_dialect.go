package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type schemaDB interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

var mysqlStringDefault = regexp.MustCompile(`(?i)\bDEFAULT\s+('(?:''|[^'])*')`)

func mysqlDefaultExpressions(statement string) string {
	statement = mysqlStringDefault.ReplaceAllString(statement, "DEFAULT ($1)")
	return strings.ReplaceAll(statement, "CURRENT_TIMESTAMP", "CURRENT_TIMESTAMP(6)")
}

func schemaExec(ctx context.Context, db schemaDB, driver, query string, args ...any) (sql.Result, error) {
	query, err := rewriteSQLDialect(driver, query)
	if err != nil {
		return nil, err
	}
	query, args, err = replaceMySQLApplicationTimeArgs(driver, query, args)
	if err != nil {
		return nil, err
	}
	return db.ExecContext(ctx, bindSQLPlaceholders(driver, query), args...)
}

func schemaQueryRow(ctx context.Context, db schemaDB, driver, query string, args ...any) *sql.Row {
	query, err := rewriteSQLDialect(driver, query)
	if err != nil {
		return db.QueryRowContext(ctx, query, args...)
	}
	return db.QueryRowContext(ctx, bindSQLPlaceholders(driver, query), args...)
}

// createRemoteServerSchema builds the server schema with native DDL for each
// remote engine. SQLite's schema and migrations remain on their original path.
func createRemoteServerSchema(db schemaDB, driver string) error {
	driver = normalizeDriver(driver)
	ctx, cancel := context.WithTimeout(context.Background(), timeoutSchema)
	defer cancel()
	definitions := remoteTableDefinitions(driver)
	for index := range definitions {
		previousName := definitions[index].name
		remoteName := tableNameForDriver(driver, previousName)
		definitions[index].create = strings.Replace(definitions[index].create, "TABLE IF NOT EXISTS "+previousName, "TABLE IF NOT EXISTS "+remoteName, 1)
		definitions[index].create = strings.ReplaceAll(definitions[index].create, "REFERENCES owners(", "REFERENCES "+tableNameForDriver(driver, "owners")+"(")
		definitions[index].name = remoteName
	}
	for tableIndex := range definitions {
		definitions[tableIndex].create = strings.ReplaceAll(definitions[tableIndex].create, "VARCHAR(1000)", "VARCHAR(100)")
		definitions[tableIndex].create = strings.ReplaceAll(definitions[tableIndex].create, "NVARCHAR(1000)", "NVARCHAR(200)")
		if driver == "sqlserver" {
			definitions[tableIndex].create = strings.ReplaceAll(definitions[tableIndex].create, "DEFAULT FALSE", "DEFAULT 0")
			definitions[tableIndex].create = strings.ReplaceAll(definitions[tableIndex].create, "DEFAULT TRUE", "DEFAULT 1")
		}
		for columnIndex := range definitions[tableIndex].columns {
			if definitions[tableIndex].name == tableNameForDriver(driver, "security_reports") && definitions[tableIndex].columns[columnIndex].name == "id_window" {
				definitions[tableIndex].columns[columnIndex].definition = "BIGINT"
			}
			definitions[tableIndex].columns[columnIndex].definition = strings.ReplaceAll(definitions[tableIndex].columns[columnIndex].definition, "VARCHAR(1000)", "VARCHAR(100)")
			definitions[tableIndex].columns[columnIndex].definition = strings.ReplaceAll(definitions[tableIndex].columns[columnIndex].definition, "NVARCHAR(1000)", "NVARCHAR(200)")
			if driver == "sqlserver" {
				definitions[tableIndex].columns[columnIndex].definition = strings.ReplaceAll(definitions[tableIndex].columns[columnIndex].definition, "DEFAULT FALSE", "DEFAULT 0")
				definitions[tableIndex].columns[columnIndex].definition = strings.ReplaceAll(definitions[tableIndex].columns[columnIndex].definition, "DEFAULT TRUE", "DEFAULT 1")
			}
		}
		definitions[tableIndex].columns = append(definitions[tableIndex].columns, remoteAdditionalColumns(driver, definitions[tableIndex].name)...)
	}
	for _, table := range definitions {
		statement := table.create
		if driver == "mysql" {
			statement = mysqlDefaultExpressions(statement)
		}
		if driver == "sqlserver" {
			statement = strings.Replace(statement, "CREATE TABLE IF NOT EXISTS", "CREATE TABLE", 1)
			statement = strings.Replace(statement, "CREATE TABLE "+table.name, "CREATE TABLE dbo."+table.name, 1)
			statement = strings.ReplaceAll(statement, "REFERENCES owners(", "REFERENCES dbo.owners(")
			statement = fmt.Sprintf("IF OBJECT_ID(N'dbo.%s',N'U') IS NULL BEGIN %s END", table.name, statement)
		}
		if _, err := schemaExec(ctx, db, driver, statement); err != nil {
			return fmt.Errorf("create %s table: %w", table.name, err)
		}
	}
	for _, table := range definitions {
		for _, column := range table.columns {
			oldName, isRename := remoteSchedulerRenameSource(table.name, column.name)
			if isRename {
				oldExists, err := remoteColumnExists(ctx, db, driver, table.name, oldName)
				if err != nil {
					return fmt.Errorf("inspect legacy %s.%s: %w", table.name, oldName, err)
				}
				if oldExists {
					continue
				}
			}
			if err := ensureRemoteColumn(ctx, db, driver, table.name, column.name, column.definition); err != nil {
				return fmt.Errorf("ensure %s.%s: %w", table.name, column.name, err)
			}
		}
	}
	if err := migrateRemoteSchedulerNames(ctx, db, driver); err != nil {
		return fmt.Errorf("migrate scheduler column names: %w", err)
	}
	if err := normalizeRemoteSchedulerTimestamps(ctx, db, driver); err != nil {
		return fmt.Errorf("normalize scheduler timestamps: %w", err)
	}
	if err := migrateRemoteOwnerTokens(ctx, db, driver); err != nil {
		return fmt.Errorf("migrate owner tokens: %w", err)
	}
	if err := migrateAppSecretsSchema(ctx, db, driver); err != nil {
		return fmt.Errorf("migrate app_secrets: %w", err)
	}
	if driver == "mysql" {
		table := tableNameForDriver(driver, "api_tokens")
		for _, column := range []remoteColumn{
			{"primary_owner_id", "VARCHAR(255) GENERATED ALWAYS AS (CASE WHEN kind = 'primary' AND revoked_at IS NULL THEN owner_id ELSE NULL END) STORED"},
			{"linked_owner_id", "VARCHAR(255) GENERATED ALWAYS AS (CASE WHEN kind = 'linked' THEN owner_id ELSE NULL END) STORED"},
			{"linked_name", "VARCHAR(255) GENERATED ALWAYS AS (CASE WHEN kind = 'linked' THEN name ELSE NULL END) STORED"},
		} {
			if err := ensureRemoteColumn(ctx, db, driver, table, column.name, column.definition); err != nil {
				return fmt.Errorf("ensure %s.%s: %w", table, column.name, err)
			}
		}
	}
	if err := migrateRemoteCreditName(ctx, db, driver); err != nil {
		return err
	}
	if err := migrateRemoteSecurityReportWindows(ctx, db, driver); err != nil {
		return err
	}
	for _, index := range remoteIndexes(driver) {
		index.name = tableNameForDriver(driver, index.name)
		index.table = tableNameForDriver(driver, index.table)
		if err := ensureRemoteIndex(ctx, db, driver, index); err != nil {
			return fmt.Errorf("create index %s: %w", index.name, err)
		}
	}
	for _, statement := range remoteSeedSQL(driver) {
		if _, err := schemaExec(ctx, db, driver, statement); err != nil {
			return fmt.Errorf("seed remote server schema: %w", err)
		}
	}
	if err := ensureRemoteConfigTriggers(ctx, db, driver); err != nil {
		return fmt.Errorf("create config version triggers: %w", err)
	}
	return nil
}

func remoteSchedulerRenameSource(table, column string) (string, bool) {
	baseTable := strings.TrimPrefix(table, "srv_")
	for _, rename := range []struct{ table, old, new string }{
		{"scheduler_tasks", "task_id", "id"},
		{"scheduler_tasks", "task_name", "name"},
		{"scheduler_history", "ran_at", "started_at"},
		{"scheduler_history", "completed_at", "finished_at"},
	} {
		if baseTable == rename.table && column == rename.new {
			return rename.old, true
		}
	}
	return "", false
}

func migrateRemoteSecurityReportWindows(ctx context.Context, db schemaDB, driver string) error {
	table := remoteTableReference(driver, "security_reports")
	createdAt := "CAST(created_at AS VARCHAR(40))"
	switch normalizeDriver(driver) {
	case "mysql":
		createdAt = "CAST(created_at AS CHAR(40))"
	case "sqlserver":
		createdAt = "CONVERT(VARCHAR(40), created_at, 127)"
	}
	rows, err := db.QueryContext(ctx, "SELECT tracking_id, "+createdAt+" FROM "+table+" WHERE id_window IS NULL OR id_window = 0")
	if err != nil {
		return fmt.Errorf("read security report window backfill: %w", err)
	}
	type reportWindow struct {
		trackingID string
		createdAt  sql.NullString
	}
	var reports []reportWindow
	for rows.Next() {
		var report reportWindow
		if err := rows.Scan(&report.trackingID, &report.createdAt); err != nil {
			_ = rows.Close()
			return err
		}
		reports = append(reports, report)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, report := range reports {
		if !report.createdAt.Valid {
			return fmt.Errorf("cannot migrate security report id_window for tracking_id %q: missing created_at", report.trackingID)
		}
		createdAt := migrationTimestamp(report.createdAt.String)
		if createdAt == "" {
			return fmt.Errorf("cannot migrate security report id_window for tracking_id %q: invalid created_at", report.trackingID)
		}
		parsed, err := time.Parse(time.RFC3339Nano, createdAt)
		if err != nil {
			return fmt.Errorf("parse security report creation time for tracking_id %q: %w", report.trackingID, err)
		}
		if _, err := schemaExec(ctx, db, driver, "UPDATE "+table+" SET id_window = ? WHERE tracking_id = ? AND (id_window IS NULL OR id_window = 0)", parsed.Unix()/172800, report.trackingID); err != nil {
			return fmt.Errorf("backfill security report id_window for tracking_id %q: %w", report.trackingID, err)
		}
	}
	return nil
}

func ensureRemoteConfigTriggers(ctx context.Context, db schemaDB, driver string) error {
	configTable := tableNameForDriver(driver, "config")
	metaTable := tableNameForDriver(driver, "config_meta")
	trigger := tableNameForDriver(driver, "config_version_trigger")
	switch normalizeDriver(driver) {
	case "pgx":
		function := tableNameForDriver(driver, "config_version_fn")
		body := fmt.Sprintf(`CREATE OR REPLACE FUNCTION %s() RETURNS trigger AS $body$ BEGIN UPDATE %s SET version = version + 1, updated_at = EXTRACT(EPOCH FROM CURRENT_TIMESTAMP)::bigint WHERE id = 1; RETURN NULL; END; $body$ LANGUAGE plpgsql`, function, metaTable)
		if _, err := db.ExecContext(ctx, body); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON %s`, trigger, configTable)); err != nil {
			return err
		}
		_, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TRIGGER %s AFTER INSERT OR UPDATE OR DELETE ON %s FOR EACH ROW EXECUTE FUNCTION %s()`, trigger, configTable, function))
		return err
	case "mysql":
		for _, event := range []string{"INSERT", "UPDATE", "DELETE"} {
			name := tableNameForDriver(driver, "config_version_after_"+strings.ToLower(event))
			var exists int
			if err := schemaQueryRow(ctx, db, driver, `SELECT COUNT(*) FROM information_schema.triggers WHERE trigger_schema = DATABASE() AND trigger_name = ?`, name).Scan(&exists); err != nil {
				return err
			}
			if exists > 0 {
				continue
			}
			statement := fmt.Sprintf(`CREATE TRIGGER %s AFTER %s ON %s FOR EACH ROW UPDATE %s SET version = version + 1, updated_at = CAST(UNIX_TIMESTAMP() AS SIGNED) WHERE id = 1`, name, event, configTable, metaTable)
			if _, err := db.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	case "sqlserver":
		statement := fmt.Sprintf(`CREATE OR ALTER TRIGGER dbo.%s ON dbo.%s AFTER INSERT, UPDATE, DELETE AS BEGIN SET NOCOUNT ON; UPDATE dbo.%s SET version = version + 1, updated_at = DATEDIFF_BIG(SECOND, '1970-01-01', SYSUTCDATETIME()) WHERE id = 1; END`, trigger, configTable, metaTable)
		_, err := db.ExecContext(ctx, statement)
		return err
	default:
		return fmt.Errorf("config version triggers are unsupported for %s", driver)
	}
}

type remoteColumn struct{ name, definition string }
type remoteTable struct {
	name, create string
	columns      []remoteColumn
}

func remoteAdditionalColumns(driver, table string) []remoteColumn {
	driver = normalizeDriver(driver)
	text := "TEXT"
	timestamp := "TIMESTAMP"
	boolean := "BOOLEAN"
	falseDefault := "FALSE"
	switch driver {
	case "mysql":
		text = "LONGTEXT"
	case "sqlserver":
		text = "NVARCHAR(MAX)"
		timestamp = "DATETIME2"
		boolean = "BIT"
		falseDefault = "0"
	}
	stringType := func(size string) string {
		if driver == "sqlserver" {
			return "NVARCHAR(" + size + ")"
		}
		return "VARCHAR(" + size + ")"
	}
	base := strings.TrimPrefix(table, "srv_")
	switch base {
	case "api_tokens":
		return []remoteColumn{{"created_at", "BIGINT NOT NULL DEFAULT 0"}, {"expires_at", "BIGINT"}, {"last_used_at", "BIGINT"}, {"revoked_at", "BIGINT"}}
	case "audit_log":
		return []remoteColumn{{"timestamp", timestamp + " NOT NULL DEFAULT CURRENT_TIMESTAMP"}, {"event", stringType("255") + " NOT NULL DEFAULT ''"}, {"actor", stringType("255")}, {"ip_address", stringType("64")}, {"details", text}}
	case "backups":
		return []remoteColumn{{"filename", stringType("255") + " NOT NULL DEFAULT ''"}, {"path", text + " NOT NULL DEFAULT ''"}, {"size_bytes", "BIGINT NOT NULL DEFAULT 0"}, {"encrypted", boolean + " NOT NULL DEFAULT " + falseDefault}, {"created_at", timestamp + " NOT NULL DEFAULT CURRENT_TIMESTAMP"}, {"created_by", stringType("255")}}
	case "security_reports":
		return []remoteColumn{{"researcher_language", stringType("255") + " NOT NULL DEFAULT 'en'"}}
	case "security_thanks":
		return []remoteColumn{{"credit", stringType("255") + " NOT NULL DEFAULT ''"}, {"severity", stringType("32") + " NOT NULL DEFAULT ''"}, {"disclosed_on", stringType("10") + " NOT NULL DEFAULT ''"}}
	case "security_pgp_key_metadata":
		return []remoteColumn{{"fingerprint", stringType("40") + " NOT NULL DEFAULT ''"}, {"created_at", timestamp + " NOT NULL DEFAULT CURRENT_TIMESTAMP"}, {"expires_at", timestamp}, {"last_rotated_at", timestamp}, {"keyservers_published", text + " NOT NULL DEFAULT '[]'"}, {"revoked", boolean + " NOT NULL DEFAULT " + falseDefault}}
	case "rate_limits":
		return []remoteColumn{{"count", "BIGINT NOT NULL DEFAULT 1"}, {"prev_count", "BIGINT NOT NULL DEFAULT 0"}, {"window_start", "BIGINT NOT NULL DEFAULT 0"}, {"updated_at", "BIGINT NOT NULL DEFAULT 0"}}
	default:
		return nil
	}
}

func remoteTableDefinitions(driver string) []remoteTable {
	driver = normalizeDriver(driver)
	serial, text, boolType, blob, timestamp := "BIGSERIAL", "TEXT", "BOOLEAN", "BYTEA", "TIMESTAMP"
	switch driver {
	case "mysql":
		serial, text, boolType, blob, timestamp = "BIGINT AUTO_INCREMENT", "TEXT", "BOOLEAN", "LONGBLOB", "DATETIME(6)"
	case "sqlserver":
		serial, text, boolType, blob, timestamp = "BIGINT IDENTITY(1,1)", "NVARCHAR(MAX)", "BIT", "VARBINARY(MAX)", "DATETIME2"
	}
	str := func(size string) string {
		if driver == "sqlserver" {
			return "NVARCHAR(" + size + ")"
		}
		return "VARCHAR(" + size + ")"
	}
	pkText := str("255")
	if driver == "pgx" {
		pkText = "TEXT"
	}
	if driver == "mysql" {
		pkText = "VARCHAR(255)"
	}
	if driver == "sqlserver" {
		pkText = "NVARCHAR(255)"
	}
	bytes := "BIGINT"
	if driver == "sqlserver" {
		bytes = "BIGINT"
	}
	return []remoteTable{
		{"config", `CREATE TABLE IF NOT EXISTS config (key ` + pkText + ` PRIMARY KEY, value ` + text + ` NOT NULL, type ` + str("32") + ` NOT NULL DEFAULT 'string', updated_at BIGINT NOT NULL DEFAULT 0)`, []remoteColumn{{"value", text + " NOT NULL DEFAULT ''"}, {"type", str("32") + " NOT NULL DEFAULT 'string'"}, {"updated_at", "BIGINT NOT NULL DEFAULT 0"}}},
		{"config_meta", `CREATE TABLE IF NOT EXISTS config_meta (id INTEGER PRIMARY KEY, version BIGINT NOT NULL DEFAULT 1, updated_at BIGINT NOT NULL DEFAULT 0)`, []remoteColumn{{"version", "BIGINT NOT NULL DEFAULT 1"}, {"updated_at", "BIGINT NOT NULL DEFAULT 0"}}},
		{"server_stats", `CREATE TABLE IF NOT EXISTS server_stats (id INTEGER PRIMARY KEY, requests_total BIGINT NOT NULL DEFAULT 0)`, []remoteColumn{{"requests_total", "BIGINT NOT NULL DEFAULT 0"}}},
		{"server_request_hours", `CREATE TABLE IF NOT EXISTS server_request_hours (hour BIGINT PRIMARY KEY, count BIGINT NOT NULL DEFAULT 0)`, []remoteColumn{{"count", "BIGINT NOT NULL DEFAULT 0"}}},
		{"app_secrets", `CREATE TABLE IF NOT EXISTS app_secrets (name ` + pkText + ` PRIMARY KEY, value ` + text + ` NOT NULL, updated_at ` + str("40") + ` NOT NULL DEFAULT '')`, []remoteColumn{{"value", text + " NOT NULL DEFAULT ''"}, {"updated_at", str("40") + " NOT NULL DEFAULT ''"}}},
		{"compliance_standards", `CREATE TABLE IF NOT EXISTS compliance_standards (name ` + pkText + ` PRIMARY KEY, enabled ` + boolType + ` NOT NULL, updated_at BIGINT NOT NULL DEFAULT 0)`, []remoteColumn{{"enabled", boolType + " NOT NULL DEFAULT FALSE"}, {"updated_at", "BIGINT NOT NULL DEFAULT 0"}}},
		{"owners", `CREATE TABLE IF NOT EXISTS owners (id ` + pkText + ` PRIMARY KEY, created_at BIGINT NOT NULL DEFAULT 0, last_seen_at BIGINT NOT NULL DEFAULT 0)`, []remoteColumn{{"created_at", "BIGINT NOT NULL DEFAULT 0"}, {"last_seen_at", "BIGINT NOT NULL DEFAULT 0"}}},
		{"api_tokens", `CREATE TABLE IF NOT EXISTS api_tokens (id ` + pkText + ` PRIMARY KEY, public_id ` + str("36") + `, owner_id ` + pkText + ` NOT NULL REFERENCES owners(id) ON DELETE CASCADE, kind ` + str("16") + ` NOT NULL DEFAULT 'primary', scope ` + str("16") + ` NOT NULL DEFAULT 'global', name ` + str("255") + `, token_hash ` + str("128") + ` NOT NULL UNIQUE, token_prefix ` + str("32") + ` NOT NULL, token_last4 ` + str("4") + ` NOT NULL DEFAULT '', token_enc ` + text + ` NOT NULL DEFAULT '', created_at BIGINT NOT NULL DEFAULT 0, rotated_at BIGINT, expires_at BIGINT, last_used_at BIGINT, revoked_at BIGINT, revoked_reason ` + text + `)`, []remoteColumn{{"public_id", str("36")}, {"owner_id", pkText}, {"kind", str("16") + " NOT NULL DEFAULT 'primary'"}, {"scope", str("16") + " NOT NULL DEFAULT 'global'"}, {"name", str("255")}, {"token_last4", str("4") + " NOT NULL DEFAULT ''"}, {"token_enc", text + " NOT NULL DEFAULT ''"}, {"rotated_at", "BIGINT"}, {"revoked_reason", text}}},
		{"audit_log", `CREATE TABLE IF NOT EXISTS audit_log (id ` + serial + ` PRIMARY KEY, timestamp ` + timestamp + ` NOT NULL DEFAULT CURRENT_TIMESTAMP, event ` + str("255") + ` NOT NULL, actor ` + str("255") + `, ip_address ` + str("64") + `, source ` + str("64") + ` NOT NULL DEFAULT '', details ` + text + `, request_id ` + str("128") + `)`, []remoteColumn{{"source", str("64") + " NOT NULL DEFAULT ''"}, {"request_id", str("128")}}},
		{"ip_blocks", `CREATE TABLE IF NOT EXISTS ip_blocks (ip ` + str("64") + ` PRIMARY KEY, reason ` + text + ` NOT NULL, blocked_at BIGINT NOT NULL, expires_at BIGINT NOT NULL, offense_count INTEGER NOT NULL DEFAULT 1, auto_blocked ` + boolType + ` NOT NULL DEFAULT TRUE)`, []remoteColumn{{"reason", text + " NOT NULL DEFAULT ''"}, {"blocked_at", "BIGINT NOT NULL DEFAULT 0"}, {"expires_at", "BIGINT NOT NULL DEFAULT 0"}, {"offense_count", "INTEGER NOT NULL DEFAULT 1"}, {"auto_blocked", boolType + " NOT NULL DEFAULT TRUE"}}},
		{"server_state", `CREATE TABLE IF NOT EXISTS server_state (key ` + pkText + ` PRIMARY KEY, value ` + text + ` NOT NULL, updated_at ` + timestamp + ` NOT NULL DEFAULT CURRENT_TIMESTAMP)`, []remoteColumn{{"value", text + " NOT NULL DEFAULT ''"}, {"updated_at", timestamp + " NOT NULL DEFAULT CURRENT_TIMESTAMP"}}},
		{"scheduler_tasks", `CREATE TABLE IF NOT EXISTS scheduler_tasks (id ` + pkText + ` PRIMARY KEY, name ` + str("255") + ` NOT NULL DEFAULT '', schedule ` + str("255") + ` NOT NULL DEFAULT '', last_run BIGINT, last_status ` + str("64") + `, last_error ` + text + `, next_run BIGINT, run_count BIGINT NOT NULL DEFAULT 0, fail_count BIGINT NOT NULL DEFAULT 0, enabled INTEGER NOT NULL DEFAULT 1, locked_by ` + str("255") + `, locked_at BIGINT)`, []remoteColumn{{"id", pkText}, {"name", str("255") + " NOT NULL DEFAULT ''"}, {"schedule", str("255") + " NOT NULL DEFAULT ''"}, {"last_run", "BIGINT"}, {"last_status", str("64")}, {"last_error", text}, {"next_run", "BIGINT"}, {"run_count", "BIGINT NOT NULL DEFAULT 0"}, {"fail_count", "BIGINT NOT NULL DEFAULT 0"}, {"enabled", "INTEGER NOT NULL DEFAULT 1"}, {"locked_by", str("255")}, {"locked_at", "BIGINT"}}},
		{"scheduler_history", `CREATE TABLE IF NOT EXISTS scheduler_history (id ` + serial + ` PRIMARY KEY, task_id ` + pkText + ` NOT NULL DEFAULT '', started_at BIGINT NOT NULL DEFAULT 0, finished_at BIGINT, status ` + str("64") + ` NOT NULL DEFAULT '', error ` + text + `, duration_ms BIGINT)`, []remoteColumn{{"task_id", pkText + " NOT NULL DEFAULT ''"}, {"started_at", "BIGINT NOT NULL DEFAULT 0"}, {"finished_at", "BIGINT"}, {"status", str("64") + " NOT NULL DEFAULT ''"}, {"error", text}, {"duration_ms", "BIGINT"}}},
		{"backups", `CREATE TABLE IF NOT EXISTS backups (id ` + serial + ` PRIMARY KEY, filename ` + str("255") + ` NOT NULL, path ` + text + ` NOT NULL, size_bytes ` + bytes + ` NOT NULL, encrypted ` + boolType + ` NOT NULL DEFAULT FALSE, created_at ` + timestamp + ` NOT NULL DEFAULT CURRENT_TIMESTAMP, created_by ` + str("255") + `)`, nil},
		{"security_reports", `CREATE TABLE IF NOT EXISTS security_reports (tracking_id ` + str("64") + ` PRIMARY KEY, id_window BIGINT NOT NULL DEFAULT 0, severity ` + str("32") + ` NOT NULL, component ` + str("255") + ` NOT NULL, status ` + str("32") + ` NOT NULL DEFAULT 'received', body_enc ` + blob + ` NOT NULL, body_alg ` + str("32") + ` NOT NULL, contact_enc ` + blob + ` NOT NULL, credit_pref ` + str("16") + ` NOT NULL DEFAULT 'no', credit_name ` + str("1000") + `, researcher_comment ` + text + ` NOT NULL DEFAULT '', disclosure_date ` + str("10") + `, cve_requested ` + boolType + ` NOT NULL DEFAULT FALSE, token_hash ` + str("128") + ` NOT NULL, token_last_used ` + str("32") + `, created_at ` + str("40") + ` NOT NULL DEFAULT '', updated_at ` + str("40") + ` NOT NULL DEFAULT '', closed_at ` + str("40") + `)`, []remoteColumn{{"id_window", "BIGINT NOT NULL DEFAULT 0"}, {"severity", str("32") + " NOT NULL DEFAULT ''"}, {"component", str("255") + " NOT NULL DEFAULT ''"}, {"status", str("32") + " NOT NULL DEFAULT 'received'"}, {"body_enc", blob + " NOT NULL DEFAULT ''"}, {"body_alg", str("32") + " NOT NULL DEFAULT ''"}, {"contact_enc", blob + " NOT NULL DEFAULT ''"}, {"credit_pref", str("16") + " NOT NULL DEFAULT 'no'"}, {"credit_name", str("1000")}, {"researcher_comment", text + " NOT NULL DEFAULT ''"}, {"disclosure_date", str("10")}, {"cve_requested", boolType + " NOT NULL DEFAULT FALSE"}, {"token_hash", str("128") + " NOT NULL DEFAULT ''"}, {"token_last_used", str("32")}, {"created_at", str("40") + " NOT NULL DEFAULT ''"}, {"updated_at", str("40") + " NOT NULL DEFAULT ''"}, {"closed_at", str("40")}}},
		{"security_thanks", `CREATE TABLE IF NOT EXISTS security_thanks (tracking_id ` + str("64") + ` PRIMARY KEY, credit ` + str("255") + ` NOT NULL, severity ` + str("32") + ` NOT NULL, disclosed_on ` + str("10") + ` NOT NULL)`, nil},
		{"security_pgp_key_metadata", `CREATE TABLE IF NOT EXISTS security_pgp_key_metadata (id INTEGER PRIMARY KEY, fingerprint ` + str("40") + ` NOT NULL, created_at ` + timestamp + ` NOT NULL, expires_at ` + timestamp + `, last_rotated_at ` + timestamp + `, keyservers_published ` + text + ` NOT NULL DEFAULT '[]', revoked ` + boolType + ` NOT NULL DEFAULT FALSE)`, nil},
		{"captcha_challenges", `CREATE TABLE IF NOT EXISTS captcha_challenges (id ` + str("32") + ` PRIMARY KEY, answer_hash ` + str("64") + ` NOT NULL, expires_at ` + str("40") + ` NOT NULL)`, nil},
		{"rate_limits", `CREATE TABLE IF NOT EXISTS rate_limits (key ` + pkText + ` PRIMARY KEY, count BIGINT NOT NULL DEFAULT 1, prev_count BIGINT NOT NULL DEFAULT 0, window_start BIGINT NOT NULL DEFAULT 0, updated_at BIGINT NOT NULL DEFAULT 0)`, nil},
	}
}

type remoteIndex struct {
	name, table, columns string
	unique               bool
	where                string
}

func remoteIndexes(driver string) []remoteIndex {
	indexes := []remoteIndex{
		{"idx_config_key_prefix", "config", "key", false, ""}, {"idx_ip_blocks_expiry", "ip_blocks", "expires_at", false, ""},
		{"idx_captcha_challenges_expires", "captcha_challenges", "expires_at", false, ""},
		{"idx_audit_timestamp", "audit_log", "timestamp", false, ""}, {"idx_audit_actor", "audit_log", "actor", false, ""},
		{"idx_backups_created", "backups", "created_at", false, ""}, {"idx_security_reports_status", "security_reports", "status, created_at", false, ""},
		{"idx_rate_limits_window", "rate_limits", "window_start", false, ""}, {"idx_scheduler_next_run", "scheduler_tasks", "next_run, enabled", false, ""},
		{"idx_scheduler_history_task", "scheduler_history", "task_id", false, ""}, {"idx_scheduler_history_started", "scheduler_history", "started_at", false, ""},
		{"idx_api_tokens_public_id", "api_tokens", "public_id", true, ""}, {"idx_api_tokens_hash", "api_tokens", "token_hash", false, ""},
		{"idx_api_tokens_prefix", "api_tokens", "token_prefix", false, ""}, {"idx_api_tokens_owner", "api_tokens", "owner_id", false, ""},
		{"idx_api_tokens_active", "api_tokens", "revoked_at", false, "revoked_at IS NULL"},
		{"idx_api_tokens_primary", "api_tokens", "owner_id", true, "kind = 'primary' AND revoked_at IS NULL"},
		{"idx_api_tokens_owner_name", "api_tokens", "owner_id, name", true, "kind = 'linked'"},
	}
	if normalizeDriver(driver) == "mysql" {
		for index := range indexes {
			switch indexes[index].name {
			case "idx_api_tokens_primary":
				indexes[index].columns = "primary_owner_id"
				indexes[index].where = ""
			case "idx_api_tokens_owner_name":
				indexes[index].columns = "linked_owner_id, linked_name"
				indexes[index].where = ""
			}
		}
	}
	return indexes
}

func ensureRemoteColumn(ctx context.Context, db schemaDB, driver, table, column, definition string) error {
	driver = normalizeDriver(driver)
	if driver == "mysql" {
		definition = mysqlDefaultExpressions(definition)
	}
	exists, err := remoteColumnExists(ctx, db, driver, table, column)
	if err != nil {
		return fmt.Errorf("inspect %s.%s: %w", table, column, err)
	}
	if exists {
		return nil
	}
	tableName := table
	if driver == "sqlserver" {
		tableName = "dbo." + table
	}
	statement := "ALTER TABLE " + tableName + " ADD COLUMN " + column + " " + definition
	if driver == "sqlserver" {
		statement = "IF COL_LENGTH(N'dbo." + table + "',N'" + column + "') IS NULL ALTER TABLE dbo." + table + " ADD " + column + " " + definition
	}
	if driver == "mysql" {
		statement = "ALTER TABLE " + table + " ADD COLUMN " + column + " " + definition
	}
	_, err = schemaExec(ctx, db, driver, statement)
	return err
}

func remoteColumnExists(ctx context.Context, db schemaDB, driver, table, column string) (bool, error) {
	driver = normalizeDriver(driver)
	var count int
	var err error
	switch driver {
	case "pgx":
		err = schemaQueryRow(ctx, db, driver, `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = ? AND column_name = ?`, table, column).Scan(&count)
	case "mysql":
		err = schemaQueryRow(ctx, db, driver, `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?`, table, column).Scan(&count)
	case "sqlserver":
		err = schemaQueryRow(ctx, db, driver, `SELECT COUNT(*) FROM INFORMATION_SCHEMA.COLUMNS WHERE TABLE_SCHEMA = 'dbo' AND TABLE_NAME = ? AND COLUMN_NAME = ?`, table, column).Scan(&count)
	default:
		return false, fmt.Errorf("unsupported database driver %q", driver)
	}
	return count > 0, err
}

func migrateRemoteOwnerTokens(ctx context.Context, db schemaDB, driver string) error {
	table := tableNameForDriver(driver, "api_tokens")
	qualified := remoteTableReference(driver, "api_tokens")
	var unowned int64
	if err := schemaQueryRow(ctx, db, driver, `SELECT COUNT(*) FROM `+qualified+` WHERE owner_id IS NULL`).Scan(&unowned); err != nil {
		return err
	}
	if unowned > 0 {
		return fmt.Errorf("%d legacy API tokens have no owner identity and cannot be migrated safely", unowned)
	}
	if _, err := schemaExec(ctx, db, driver, `UPDATE `+qualified+` SET scope = CASE WHEN kind = 'primary' THEN 'global' WHEN scope IN ('read', 'read-write') THEN scope ELSE 'read-write' END`); err != nil {
		return err
	}
	if _, err := schemaExec(ctx, db, driver, `UPDATE `+qualified+` SET revoked_at = COALESCE(revoked_at, strftime('%s', 'now')) WHERE token_enc = ''`); err != nil {
		return err
	}
	idType, err := remoteColumnType(ctx, db, driver, table, "id")
	if err != nil {
		return err
	}
	if !legacyIntegerDBType(idType) {
		return nil
	}
	rows, err := schemaQueryRows(ctx, db, driver, `SELECT id FROM `+qualified+` WHERE public_id IS NULL ORDER BY id`)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, id := range ids {
		publicID, err := uuid.NewV7()
		if err != nil {
			return err
		}
		if _, err := schemaExec(ctx, db, driver, `UPDATE `+qualified+` SET public_id = ? WHERE id = ? AND public_id IS NULL`, publicID.String(), id); err != nil {
			return err
		}
	}
	return nil
}

func migrateRemoteSchedulerNames(ctx context.Context, db schemaDB, driver string) error {
	for _, rename := range []struct{ table, old, new string }{
		{"scheduler_tasks", "task_id", "id"},
		{"scheduler_tasks", "task_name", "name"},
		{"scheduler_history", "ran_at", "started_at"},
		{"scheduler_history", "completed_at", "finished_at"},
	} {
		table := tableNameForDriver(driver, rename.table)
		oldExists, err := remoteColumnExists(ctx, db, driver, table, rename.old)
		if err != nil {
			return err
		}
		if !oldExists {
			continue
		}
		newExists, err := remoteColumnExists(ctx, db, driver, table, rename.new)
		if err != nil {
			return err
		}
		if newExists {
			continue
		}
		statement := remoteRenameColumnSQL(driver, table, rename.old, rename.new)
		if _, err := schemaExec(ctx, db, driver, statement); err != nil {
			return fmt.Errorf("rename %s.%s to %s: %w", table, rename.old, rename.new, err)
		}
	}
	return nil
}

func remoteRenameColumnSQL(driver, table, old, new string) string {
	if normalizeDriver(driver) == "sqlserver" {
		return "EXEC sp_rename N'dbo." + table + "." + old + "', N'" + new + "', N'COLUMN'"
	}
	return "ALTER TABLE " + table + " RENAME COLUMN " + old + " TO " + new
}

func normalizeRemoteSchedulerTimestamps(ctx context.Context, db schemaDB, driver string) error {
	for _, item := range []struct{ table, column string }{
		{"scheduler_tasks", "last_run"},
		{"scheduler_tasks", "next_run"},
		{"scheduler_history", "started_at"},
		{"scheduler_history", "finished_at"},
	} {
		table := tableNameForDriver(driver, item.table)
		dataType, err := remoteColumnType(ctx, db, driver, table, item.column)
		if err != nil {
			return err
		}
		if legacyIntegerDBType(dataType) {
			continue
		}
		qualified := remoteTableReference(driver, item.table)
		rows, err := schemaQueryRows(ctx, db, driver, `SELECT id, `+item.column+` FROM `+qualified+` WHERE `+item.column+` IS NOT NULL`)
		if err != nil {
			return err
		}
		type timestampRow struct {
			id    any
			value any
		}
		var pending []timestampRow
		for rows.Next() {
			var row timestampRow
			if err := rows.Scan(&row.id, &row.value); err != nil {
				_ = rows.Close()
				return err
			}
			pending = append(pending, row)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, row := range pending {
			if legacyTimestampBlank(row.value) {
				continue
			}
			seconds, err := legacyTimestampSeconds(row.value)
			if err != nil {
				return fmt.Errorf("parse %s.%s for row %v: %w", table, item.column, row.id, err)
			}
			if _, err := schemaExec(ctx, db, driver, `UPDATE `+qualified+` SET `+item.column+` = ? WHERE id = ?`, seconds, row.id); err != nil {
				return err
			}
		}
	}
	return nil
}

func legacyTimestampBlank(value any) bool {
	switch typed := value.(type) {
	case []byte:
		return strings.TrimSpace(string(typed)) == ""
	case string:
		return strings.TrimSpace(typed) == ""
	default:
		return false
	}
}

func legacyTimestampSeconds(value any) (int64, error) {
	switch typed := value.(type) {
	case int64:
		return typed, nil
	case int32:
		return int64(typed), nil
	case int:
		return int64(typed), nil
	case float64:
		return int64(typed), nil
	case time.Time:
		return typed.UTC().Unix(), nil
	case []byte:
		return legacyTimestampString(string(typed))
	case string:
		return legacyTimestampString(typed)
	default:
		return 0, fmt.Errorf("unsupported timestamp value type %T", value)
	}
}

func legacyTimestampString(value string) (int64, error) {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		return seconds, nil
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05", "2006-01-02"} {
		if parsed, err := time.ParseInLocation(layout, value, time.UTC); err == nil {
			return parsed.UTC().Unix(), nil
		}
	}
	return 0, fmt.Errorf("invalid timestamp %q", value)
}

func schemaQueryRows(ctx context.Context, db schemaDB, driver, query string, args ...any) (*sql.Rows, error) {
	rewritten, err := rewriteSQLDialect(driver, query)
	if err != nil {
		return nil, err
	}
	return db.QueryContext(ctx, bindSQLPlaceholders(driver, rewritten), args...)
}

func remoteColumnType(ctx context.Context, db schemaDB, driver, table, column string) (string, error) {
	var dataType string
	var err error
	switch normalizeDriver(driver) {
	case "pgx":
		err = schemaQueryRow(ctx, db, driver, `SELECT data_type FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = ? AND column_name = ?`, table, column).Scan(&dataType)
	case "mysql":
		err = schemaQueryRow(ctx, db, driver, `SELECT data_type FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?`, table, column).Scan(&dataType)
	case "sqlserver":
		err = schemaQueryRow(ctx, db, driver, `SELECT DATA_TYPE FROM INFORMATION_SCHEMA.COLUMNS WHERE TABLE_SCHEMA = 'dbo' AND TABLE_NAME = ? AND COLUMN_NAME = ?`, table, column).Scan(&dataType)
	default:
		return "", fmt.Errorf("unsupported database driver %q", driver)
	}
	return strings.ToLower(dataType), err
}

func legacyIntegerDBType(dataType string) bool {
	switch strings.ToLower(strings.TrimSpace(dataType)) {
	case "int", "integer", "bigint", "smallint", "tinyint", "serial", "bigserial":
		return true
	default:
		return false
	}
}

func ensureRemoteIndex(ctx context.Context, db schemaDB, driver string, index remoteIndex) error {
	driver = normalizeDriver(driver)
	if driver == "mysql" && index.unique && index.where != "" {
		return nil
	}
	if driver == "mysql" || driver == "sqlserver" {
		var count int
		var err error
		if driver == "mysql" {
			err = schemaQueryRow(ctx, db, driver, `SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ? AND index_name = ?`, index.table, index.name).Scan(&count)
		} else {
			err = schemaQueryRow(ctx, db, driver, `SELECT COUNT(*) FROM sys.indexes WHERE name = ? AND object_id = OBJECT_ID(?)`, index.name, "dbo."+index.table).Scan(&count)
		}
		if err != nil {
			return err
		}
		if count > 0 {
			return nil
		}
	}
	name, table := index.name, index.table
	if driver == "sqlserver" {
		table = "dbo." + table
	}
	unique := ""
	if index.unique {
		unique = "UNIQUE "
	}
	statement := "CREATE " + unique + "INDEX " + name + " ON " + table + "(" + index.columns + ")"
	if index.where != "" && driver != "mysql" {
		statement += " WHERE " + index.where
	}
	if driver == "pgx" {
		statement = "CREATE " + unique + "INDEX IF NOT EXISTS " + name + " ON " + table + "(" + index.columns + ")"
		if index.where != "" {
			statement += " WHERE " + index.where
		}
	}
	if driver == "sqlserver" {
		statement = "IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name = N'" + name + "' AND object_id = OBJECT_ID(N'dbo." + index.table + "')) CREATE " + unique + "INDEX " + name + " ON dbo." + index.table + "(" + index.columns + ")"
		if index.where != "" {
			statement += " WHERE " + index.where
		}
	}
	_, err := schemaExec(ctx, db, driver, statement)
	return err
}

func migrateRemoteCreditName(ctx context.Context, db schemaDB, driver string) error {
	if driver != "sqlserver" {
		return nil
	}
	var dataType, nullable string
	var width sql.NullInt64
	var defaultName, defaultValue sql.NullString
	table := tableNameForDriver(driver, "security_reports")
	err := schemaQueryRow(ctx, db, driver, `SELECT c.DATA_TYPE, c.IS_NULLABLE, c.CHARACTER_MAXIMUM_LENGTH, dc.name, dc.definition FROM INFORMATION_SCHEMA.COLUMNS c LEFT JOIN sys.default_constraints dc ON dc.parent_object_id = OBJECT_ID(?) AND dc.parent_column_id = COLUMNPROPERTY(OBJECT_ID(?), N'credit_name', 'ColumnId') WHERE c.TABLE_SCHEMA = 'dbo' AND c.TABLE_NAME = ? AND c.COLUMN_NAME = 'credit_name'`, "dbo."+table, "dbo."+table, table).Scan(&dataType, &nullable, &width, &defaultName, &defaultValue)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect dbo.security_reports.credit_name: %w", err)
	}
	if strings.EqualFold(dataType, "nvarchar") && width.Valid && width.Int64 >= 200 {
		return nil
	}
	if !strings.EqualFold(dataType, "varchar") && !strings.EqualFold(dataType, "nvarchar") {
		return fmt.Errorf("cannot safely migrate dbo.security_reports.credit_name from %s", dataType)
	}
	for _, statement := range sqlServerCreditNameStatements(table, nullable, defaultName, defaultValue) {
		if _, err := schemaExec(ctx, db, driver, statement); err != nil {
			return fmt.Errorf("migrate dbo.security_reports.credit_name: %w", err)
		}
	}
	return nil
}

func sqlServerCreditNameStatements(table, nullable string, defaultName, defaultValue sql.NullString) []string {
	definition := "NVARCHAR(200) NULL"
	if strings.EqualFold(nullable, "NO") {
		definition = "NVARCHAR(200) NOT NULL"
	}
	qualifiedTable := "dbo." + table
	statements := make([]string, 0, 3)
	if defaultName.Valid {
		statements = append(statements, "ALTER TABLE "+qualifiedTable+" DROP CONSTRAINT ["+strings.ReplaceAll(defaultName.String, "]", "]]")+"]")
	}
	statements = append(statements, "ALTER TABLE "+qualifiedTable+" ALTER COLUMN credit_name "+definition)
	if defaultValue.Valid {
		statements = append(statements, "ALTER TABLE "+qualifiedTable+" ADD DEFAULT "+defaultValue.String+" FOR credit_name")
	}
	return statements
}

func remoteSeedSQL(driver string) []string {
	driver = normalizeDriver(driver)
	configMeta := remoteTableReference(driver, "config_meta")
	serverStats := remoteTableReference(driver, "server_stats")
	now := "0"
	if driver == "pgx" {
		now = "EXTRACT(EPOCH FROM CURRENT_TIMESTAMP)::bigint"
	}
	if driver == "mysql" {
		now = "UNIX_TIMESTAMP()"
	}
	if driver == "sqlserver" {
		now = "DATEDIFF_BIG(SECOND, '1970-01-01', SYSUTCDATETIME())"
	}
	return []string{
		fmt.Sprintf(`INSERT INTO %s (id, version, updated_at) SELECT 1, 1, %s WHERE NOT EXISTS (SELECT 1 FROM %s WHERE id = 1)`, configMeta, now, configMeta),
		fmt.Sprintf(`INSERT INTO %s (id, requests_total) SELECT 1, 0 WHERE NOT EXISTS (SELECT 1 FROM %s WHERE id = 1)`, serverStats, serverStats),
	}
}

func remoteTableReference(driver, name string) string {
	table := tableNameForDriver(driver, name)
	if normalizeDriver(driver) == "sqlserver" {
		return "dbo." + table
	}
	return table
}
