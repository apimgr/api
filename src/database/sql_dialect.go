package database

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const mysqlApplicationTimeMarker = "__API_APPLICATION_UNIX_TIME__"

var mysqlLegacyTime atomic.Bool
var mysqlTimeConfigured atomic.Bool

// rewriteSQLDialect adapts the SQLite-shaped runtime statements used by the
// application to the configured remote SQL dialect. SQLite and libSQL are
// intentionally returned byte-for-byte unchanged.
func rewriteSQLDialect(driver, query string) (string, error) {
	driver = normalizeDriver(driver)
	if driver == "sqlite" || driver == "libsql" || driver == "" {
		return query, nil
	}
	query = rewriteUnixNow(driver, query)
	if driver == "pgx" {
		return query, nil
	}
	if driver != "mysql" && driver != "sqlserver" {
		return query, nil
	}
	query = quoteRemoteReservedIdentifiers(driver, query)
	start := findTopLevelKeyword(query, "ON CONFLICT", 0)
	if start < 0 {
		return query, nil
	}
	return rewriteConflictUpsert(driver, query, start)
}

func quoteRemoteReservedIdentifiers(driver, query string) string {
	for offset := 0; offset < len(query); {
		start := findUnquotedSQL(query, "key", offset)
		if start < 0 {
			return query
		}
		previous := strings.ToUpper(previousSQLWord(query, start))
		if previous == "PRIMARY" || previous == "FOREIGN" || previous == "UNIQUE" || previous == "DUPLICATE" {
			offset = start + len("key")
			continue
		}
		quoted := mysqlIdentifier("key")
		if normalizeDriver(driver) == "sqlserver" {
			quoted = "[key]"
		}
		query = query[:start] + quoted + query[start+len("key"):]
		offset = start + len(quoted)
	}
	return query
}

func previousSQLWord(query string, position int) string {
	end := position
	for end > 0 && (query[end-1] == ' ' || query[end-1] == '\t' || query[end-1] == '\n' || query[end-1] == '\r') {
		end--
	}
	start := end
	for start > 0 && isSQLWord(query[start-1]) {
		start--
	}
	return query[start:end]
}

func rewriteUnixNow(driver, query string) string {
	replacement := ""
	switch driver {
	case "pgx":
		replacement = "EXTRACT(EPOCH FROM NOW())::bigint"
	case "mysql":
		if mysqlLegacyTime.Load() {
			replacement = mysqlApplicationTimeMarker
		} else {
			replacement = "UNIX_TIMESTAMP()"
		}
	case "sqlserver":
		replacement = "DATEDIFF_BIG(SECOND, '1970-01-01', SYSUTCDATETIME())"
	default:
		return query
	}
	for {
		start := findUnquotedSQL(query, "strftime", 0)
		if start < 0 {
			return query
		}
		open := skipSQLSpace(query, start+len("strftime"))
		if open >= len(query) || query[open] != '(' {
			return query
		}
		end := matchingSQLParen(query, open)
		if end < 0 {
			return query
		}
		args := splitSQLTopLevel(query[open+1:end], ',')
		if len(args) == 2 && strings.TrimSpace(args[0]) == "'%s'" && strings.TrimSpace(args[1]) == "'now'" {
			query = query[:start] + replacement + query[end+1:]
			continue
		}
		return query
	}
}

func rewriteConflictUpsert(driver, query string, conflict int) (string, error) {
	insert := findTopLevelKeyword(query, "INSERT INTO", 0)
	if insert < 0 || insert > conflict {
		return "", fmt.Errorf("cannot safely translate ON CONFLICT statement")
	}
	values := findTopLevelKeyword(query, "VALUES", insert)
	if values < 0 || values > conflict {
		return "", fmt.Errorf("cannot safely translate ON CONFLICT statement without VALUES")
	}
	tableStart := skipSQLSpace(query, insert+len("INSERT INTO"))
	colsOpen := strings.IndexByte(query[tableStart:], '(')
	if colsOpen < 0 {
		return "", fmt.Errorf("cannot safely translate ON CONFLICT statement without insert columns")
	}
	colsOpen += tableStart
	table := strings.TrimSpace(query[tableStart:colsOpen])
	colsEnd := matchingSQLParen(query, colsOpen)
	valsOpen := strings.IndexByte(query[values+len("VALUES"):], '(')
	if table == "" || colsEnd < 0 || valsOpen < 0 {
		return "", fmt.Errorf("cannot safely translate ON CONFLICT insert")
	}
	valsOpen += values + len("VALUES")
	valsEnd := matchingSQLParen(query, valsOpen)
	if valsEnd < 0 {
		return "", fmt.Errorf("cannot safely translate ON CONFLICT values")
	}
	columns := splitSQLTopLevel(query[colsOpen+1:colsEnd], ',')
	valuesList := splitSQLTopLevel(query[valsOpen+1:valsEnd], ',')
	if len(columns) == 0 || len(columns) != len(valuesList) {
		return "", fmt.Errorf("cannot safely translate ON CONFLICT with mismatched insert columns and values")
	}
	clause := strings.TrimSpace(query[conflict+len("ON CONFLICT"):])
	keyOpen := strings.IndexByte(clause, '(')
	if keyOpen < 0 {
		return "", fmt.Errorf("cannot safely translate ON CONFLICT without a target")
	}
	keyEnd := matchingSQLParen(clause, keyOpen)
	if keyEnd < 0 {
		return "", fmt.Errorf("cannot safely translate ON CONFLICT target")
	}
	keys := splitSQLTopLevel(clause[keyOpen+1:keyEnd], ',')
	afterKey := strings.TrimSpace(clause[keyEnd+1:])
	if len(keys) == 0 {
		return "", fmt.Errorf("cannot safely translate empty ON CONFLICT target")
	}
	if strings.HasPrefix(strings.ToUpper(afterKey), "DO NOTHING") {
		if driver == "sqlserver" {
			return makeMerge(query, table, columns, valuesList, keys, nil, "", conflict, valsOpen, valsEnd, colsOpen, colsEnd), nil
		}
		return makeMySQLInsertIfAbsent(query, table, columns, valuesList, keys, insert, valsOpen, valsEnd, conflict), nil
	}
	const doUpdate = "DO UPDATE SET"
	if !strings.HasPrefix(strings.ToUpper(afterKey), doUpdate) {
		return "", fmt.Errorf("cannot safely translate ON CONFLICT action")
	}
	setStart := strings.Index(strings.ToUpper(afterKey), doUpdate) + len(doUpdate)
	setAndWhere := strings.TrimSpace(afterKey[setStart:])
	whereAt := findTopLevelKeyword(setAndWhere, "WHERE", 0)
	condition := ""
	assignmentsText := setAndWhere
	if whereAt >= 0 {
		assignmentsText = strings.TrimSpace(setAndWhere[:whereAt])
		condition = strings.TrimSpace(setAndWhere[whereAt+len("WHERE"):])
	}
	assignments := splitSQLTopLevel(assignmentsText, ',')
	if len(assignments) == 0 || assignmentsText == "" {
		return "", fmt.Errorf("cannot safely translate empty ON CONFLICT update")
	}
	if driver == "mysql" {
		converted := make([]string, 0, len(assignments))
		for _, assignment := range assignments {
			pair := strings.SplitN(assignment, "=", 2)
			if len(pair) != 2 {
				return "", fmt.Errorf("cannot safely translate ON CONFLICT assignment")
			}
			rhs := replaceExcluded(strings.TrimSpace(pair[1]), "VALUES")
			if condition != "" {
				rhs = "IF(" + condition + ", " + rhs + ", " + strings.TrimSpace(pair[0]) + ")"
			}
			converted = append(converted, strings.TrimSpace(pair[0])+" = "+rhs)
		}
		return query[:conflict] + "ON DUPLICATE KEY UPDATE " + strings.Join(converted, ", "), nil
	}
	return makeMerge(query, table, columns, valuesList, keys, assignments, condition, conflict, valsOpen, valsEnd, colsOpen, colsEnd), nil
}

func makeMySQLInsertIfAbsent(query, table string, columns, valuesList, keys []string, insert, valsOpen, valsEnd, conflict int) string {
	var b strings.Builder
	b.WriteString(query[:insert])
	b.WriteString("INSERT INTO ")
	b.WriteString(table)
	b.WriteString(" (")
	b.WriteString(strings.Join(columns, ", "))
	b.WriteString(") SELECT ")
	for i, column := range columns {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("source.")
		b.WriteString(mysqlIdentifier(column))
	}
	b.WriteString(" FROM (SELECT ")
	for i, column := range columns {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(valuesList[i])
		b.WriteString(" AS ")
		b.WriteString(mysqlIdentifier(column))
	}
	b.WriteString(") AS source WHERE NOT EXISTS (SELECT 1 FROM ")
	b.WriteString(table)
	b.WriteString(" AS existing WHERE ")
	for i, key := range keys {
		if i > 0 {
			b.WriteString(" AND ")
		}
		b.WriteString("existing.")
		b.WriteString(mysqlIdentifier(key))
		b.WriteString(" = source.")
		b.WriteString(mysqlIdentifier(key))
	}
	b.WriteString(")")
	if strings.HasSuffix(strings.TrimSpace(query[conflict:]), ";") {
		b.WriteByte(';')
	}
	_ = valsOpen
	_ = valsEnd
	return b.String()
}

func mysqlIdentifier(value string) string {
	return "`" + strings.ReplaceAll(cleanIdentifier(value), "`", "``") + "`"
}

func makeMerge(query, table string, columns, valuesList, keys, assignments []string, condition string, conflict, valsOpen, valsEnd, colsOpen, colsEnd int) string {
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		k := remoteIdentifierForDriver("sqlserver", key)
		parts = append(parts, "target."+k+" = source."+k)
	}
	prefix := query[:strings.Index(strings.ToUpper(query), "INSERT INTO")]
	var b strings.Builder
	b.WriteString(prefix)
	b.WriteString("MERGE ")
	b.WriteString(table)
	b.WriteString(" WITH (HOLDLOCK) AS target USING (VALUES (")
	b.WriteString(query[valsOpen+1 : valsEnd])
	b.WriteString(")) AS source (")
	b.WriteString(strings.Join(columns, ", "))
	b.WriteString(") ON ")
	b.WriteString(strings.Join(parts, " AND "))
	if len(assignments) > 0 {
		b.WriteString(" WHEN MATCHED")
		if condition != "" {
			condition = replaceTableQualifier(replaceExcluded(condition, "source"), table, "target")
			b.WriteString(" AND ")
			b.WriteString(condition)
			b.WriteString(" ")
		}
		b.WriteString("THEN UPDATE SET ")
		converted := make([]string, 0, len(assignments))
		for _, assignment := range assignments {
			pair := strings.SplitN(assignment, "=", 2)
			if len(pair) != 2 {
				continue
			}
			lhs := "target." + remoteIdentifierForDriver("sqlserver", pair[0])
			rhs := replaceExcluded(strings.TrimSpace(pair[1]), "source")
			rhs = replaceTableQualifier(rhs, table, "target")
			converted = append(converted, lhs+" = "+rhs)
		}
		b.WriteString(strings.Join(converted, ", "))
	}
	b.WriteString(" WHEN NOT MATCHED THEN INSERT (")
	b.WriteString(strings.Join(columns, ", "))
	b.WriteString(") VALUES (")
	for i, col := range columns {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("source.")
		b.WriteString(remoteIdentifierForDriver("sqlserver", col))
	}
	b.WriteString(");")
	_ = valuesList
	_ = conflict
	_ = colsOpen
	_ = colsEnd
	return b.String()
}

func remoteIdentifierForDriver(driver, value string) string {
	identifier := cleanIdentifier(value)
	if strings.EqualFold(identifier, "key") {
		return quoteIdentifierForDriver(driver, "key")
	}
	return identifier
}

func replaceExcluded(value, replacement string) string {
	pattern := regexp.MustCompile(`(?i)\bexcluded\.([A-Za-z_][A-Za-z0-9_]*)`)
	if replacement == "VALUES" {
		return pattern.ReplaceAllString(value, "VALUES($1)")
	}
	return pattern.ReplaceAllString(value, replacement+".$1")
}
func replaceTableQualifier(value, table, replacement string) string {
	value = strings.ReplaceAll(value, table+".", replacement+".")
	return strings.ReplaceAll(value, strings.TrimPrefix(table, "srv_")+".", replacement+".")
}
func cleanIdentifier(value string) string { return strings.TrimSpace(strings.Trim(value, " `\"[]")) }

func skipSQLSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\n' || s[i] == '\r' || s[i] == '\t') {
		i++
	}
	return i
}
func matchingSQLParen(s string, open int) int {
	depth := 0
	for i := open; i < len(s); {
		if s[i] == '\'' || s[i] == '"' || s[i] == '`' || s[i] == '[' {
			end, ok := consumeQuotedSQL(s, i)
			if !ok {
				return -1
			}
			i = end
			continue
		}
		if i+1 < len(s) && s[i] == '-' && s[i+1] == '-' {
			end := strings.IndexByte(s[i+2:], '\n')
			if end < 0 {
				return -1
			}
			i += end + 3
			continue
		}
		if i+1 < len(s) && s[i] == '/' && s[i+1] == '*' {
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return -1
			}
			i += end + 4
			continue
		}
		if s[i] == '(' {
			depth++
		}
		if s[i] == ')' {
			depth--
			if depth == 0 {
				return i
			}
		}
		i++
	}
	return -1
}
func splitSQLTopLevel(s string, separator byte) []string {
	var result []string
	start, depth := 0, 0
	for i := 0; i < len(s); {
		if s[i] == '\'' || s[i] == '"' || s[i] == '`' || s[i] == '[' {
			end, ok := consumeQuotedSQL(s, i)
			if !ok {
				return nil
			}
			i = end
			continue
		}
		if i+1 < len(s) && s[i] == '-' && s[i+1] == '-' {
			end := strings.IndexByte(s[i+2:], '\n')
			if end < 0 {
				break
			}
			i += end + 3
			continue
		}
		if i+1 < len(s) && s[i] == '/' && s[i+1] == '*' {
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return nil
			}
			i += end + 4
			continue
		}
		if s[i] == '(' {
			depth++
		}
		if s[i] == ')' {
			depth--
		}
		if s[i] == separator && depth == 0 {
			result = append(result, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
		i++
	}
	result = append(result, strings.TrimSpace(s[start:]))
	return result
}
func findTopLevelKeyword(s, keyword string, from int) int {
	depth := 0
	for i := from; i+len(keyword) <= len(s); {
		if s[i] == '\'' || s[i] == '"' || s[i] == '`' || s[i] == '[' {
			end, ok := consumeQuotedSQL(s, i)
			if !ok {
				return -1
			}
			i = end
			continue
		}
		if i+1 < len(s) && s[i] == '-' && s[i+1] == '-' {
			end := strings.IndexByte(s[i+2:], '\n')
			if end < 0 {
				return -1
			}
			i += end + 3
			continue
		}
		if i+1 < len(s) && s[i] == '/' && s[i+1] == '*' {
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return -1
			}
			i += end + 4
			continue
		}
		if s[i] == '(' {
			depth++
		}
		if s[i] == ')' {
			depth--
		}
		if depth == 0 && strings.EqualFold(s[i:i+len(keyword)], keyword) && (i == 0 || !isSQLWord(s[i-1])) && (i+len(keyword) == len(s) || !isSQLWord(s[i+len(keyword)])) {
			return i
		}
		i++
	}
	return -1
}
func findUnquotedSQL(s, keyword string, from int) int {
	for i := from; i+len(keyword) <= len(s); {
		if s[i] == '\'' || s[i] == '"' || s[i] == '`' || s[i] == '[' {
			end, ok := consumeQuotedSQL(s, i)
			if !ok {
				return -1
			}
			i = end
			continue
		}
		if i+1 < len(s) && s[i] == '-' && s[i+1] == '-' {
			end := strings.IndexByte(s[i+2:], '\n')
			if end < 0 {
				return -1
			}
			i += end + 3
			continue
		}
		if i+1 < len(s) && s[i] == '/' && s[i+1] == '*' {
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return -1
			}
			i += end + 4
			continue
		}
		if strings.EqualFold(s[i:i+len(keyword)], keyword) && (i == 0 || !isSQLWord(s[i-1])) && (i+len(keyword) == len(s) || !isSQLWord(s[i+len(keyword)])) {
			return i
		}
		i++
	}
	return -1
}
func isSQLWord(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

// bindSQLPlaceholders rewrites positional placeholders for drivers that do
// not use question marks, while leaving quoted text, identifiers, and comments
// unchanged.
func bindSQLPlaceholders(driver, query string) string {
	driver = normalizeDriver(driver)
	if driver == "postgres" || driver == "postgresql" {
		driver = "pgx"
	}
	if driver == "mssql" {
		driver = "sqlserver"
	}
	if driver != "pgx" && driver != "sqlserver" {
		return query
	}
	var output strings.Builder
	output.Grow(len(query) + 16)
	placeholder := 0
	for index := 0; index < len(query); {
		char := query[index]
		if char == '\'' || char == '"' || char == '`' || char == '[' {
			end, ok := consumeQuotedSQL(query, index)
			output.WriteString(query[index:end])
			index = end
			if !ok {
				break
			}
			continue
		}
		if index+1 < len(query) && char == '-' && query[index+1] == '-' {
			end := strings.IndexByte(query[index+2:], '\n')
			if end < 0 {
				output.WriteString(query[index:])
				break
			}
			end += index + 3
			output.WriteString(query[index:end])
			index = end
			continue
		}
		if index+1 < len(query) && char == '/' && query[index+1] == '*' {
			end := strings.Index(query[index+2:], "*/")
			if end < 0 {
				output.WriteString(query[index:])
				break
			}
			end += index + 4
			output.WriteString(query[index:end])
			index = end
			continue
		}
		if driver == "pgx" && char == '$' {
			if end := postgresDollarQuoteEnd(query, index); end > index {
				output.WriteString(query[index:end])
				index = end
				continue
			}
		}
		if char == '?' {
			placeholder++
			if driver == "pgx" {
				output.WriteByte('$')
				output.WriteString(strconv.Itoa(placeholder))
			} else {
				output.WriteString("@p")
				output.WriteString(strconv.Itoa(placeholder))
			}
			index++
			continue
		}
		output.WriteByte(char)
		index++
	}
	return output.String()
}

func bindServerSQLPlaceholders(query string) string {
	mu.RLock()
	driver := serverDriver
	mu.RUnlock()
	return bindSQLPlaceholders(driver, query)
}

func rewriteServerSQL(query string) (string, error) {
	mu.RLock()
	driver := serverDriver
	mu.RUnlock()
	query = rewriteSQLTables(query)
	query, err := rewriteSQLDialect(driver, query)
	if err != nil {
		return "", err
	}
	return bindSQLPlaceholders(driver, query), nil
}

func rewriteServerSQLWithArgs(query string, args []any) (string, []any, error) {
	rewritten, err := rewriteServerSQL(query)
	if err != nil {
		return "", nil, err
	}
	mu.RLock()
	driver := serverDriver
	mu.RUnlock()
	return replaceMySQLApplicationTimeArgs(driver, rewritten, args)
}

func replaceMySQLApplicationTimeArgs(driver, query string, args []any) (string, []any, error) {
	if normalizeDriver(driver) != "mysql" || !mysqlLegacyTime.Load() {
		return query, args, nil
	}
	for {
		position := strings.Index(query, mysqlApplicationTimeMarker)
		if position < 0 {
			return query, args, nil
		}
		parameterIndex := countSQLParameters(query[:position])
		if parameterIndex > len(args) {
			return "", nil, fmt.Errorf("application timestamp parameter position %d exceeds %d query arguments", parameterIndex, len(args))
		}
		args = append(args, nil)
		copy(args[parameterIndex+1:], args[parameterIndex:])
		args[parameterIndex] = time.Now().UTC().Unix()
		query = query[:position] + "?" + query[position+len(mysqlApplicationTimeMarker):]
	}
}

func countSQLParameters(query string) int {
	count := 0
	for index := 0; index < len(query); {
		if query[index] == '\'' || query[index] == '"' || query[index] == '`' || query[index] == '[' {
			if end, ok := consumeQuotedSQL(query, index); ok {
				index = end
				continue
			}
		}
		if index+1 < len(query) && query[index] == '-' && query[index+1] == '-' {
			for index < len(query) && query[index] != '\n' {
				index++
			}
			continue
		}
		if index+1 < len(query) && query[index] == '/' && query[index+1] == '*' {
			if end := strings.Index(query[index+2:], "*/"); end >= 0 {
				index += end + 4
				continue
			}
		}
		if query[index] == '?' {
			count++
		}
		index++
	}
	return count
}

func mysqlVersionNeedsApplicationTime(version string) bool {
	lower := strings.ToLower(version)
	versions := regexp.MustCompile(`[0-9]+\.[0-9]+\.[0-9]+`).FindAllString(version, -1)
	if len(versions) == 0 {
		return true
	}
	selected := versions[0]
	if strings.Contains(lower, "mariadb") {
		selected = versions[len(versions)-1]
	}
	parts := strings.Split(selected, ".")
	if len(parts) != 3 {
		return true
	}
	major, errMajor := strconv.Atoi(parts[0])
	minor, errMinor := strconv.Atoi(parts[1])
	patch, errPatch := strconv.Atoi(parts[2])
	if errMajor != nil || errMinor != nil || errPatch != nil {
		return true
	}
	if strings.Contains(lower, "mariadb") {
		return major < 11 || major == 11 && minor < 5
	}
	return major < 8 || major == 8 && minor == 0 && patch < 28
}

func consumeQuotedSQL(query string, start int) (int, bool) {
	open := query[start]
	close := open
	if open == '[' {
		close = ']'
	}
	for index := start + 1; index < len(query); index++ {
		if query[index] != close {
			continue
		}
		if index+1 < len(query) && query[index+1] == close {
			index++
			continue
		}
		return index + 1, true
	}
	return len(query), false
}

func postgresDollarQuoteEnd(query string, start int) int {
	if start+1 >= len(query) {
		return 0
	}
	end := start + 1
	for end < len(query) && (query[end] == '_' || query[end] >= 'a' && query[end] <= 'z' || query[end] >= 'A' && query[end] <= 'Z' || query[end] >= '0' && query[end] <= '9') {
		end++
	}
	if end >= len(query) || query[end] != '$' {
		return 0
	}
	tag := query[start : end+1]
	close := strings.Index(query[end+1:], tag)
	if close < 0 {
		return 0
	}
	return end + 1 + close + len(tag)
}
