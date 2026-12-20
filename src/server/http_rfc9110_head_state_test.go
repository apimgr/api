package server

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/api/src/database"
)

const rfc9110HEADProxyHost = "rfc9110-head-state.example.test"

type rfc9110InMemoryProductState struct {
	Order             []string
	Samples           map[string][]time.Time
	LastSeen          map[string]time.Time
	Seen              map[string]string
	ProxyScheme       string
	ContactForms      map[string]time.Time
	ContactReviews    map[string]time.Time
	ContactDuplicates map[string]contactDuplicateEntry
	ContactRequests   map[string][]time.Time
	ContactStrikes    map[string][]time.Time
	ContactBans       map[string]time.Time
}

func snapshotRFC9110InMemoryProductState() rfc9110InMemoryProductState {
	learnedOriginStore.mu.RLock()

	state := rfc9110InMemoryProductState{
		Order:       append([]string(nil), learnedOriginStore.order...),
		Samples:     make(map[string][]time.Time, len(learnedOriginStore.samples)),
		LastSeen:    make(map[string]time.Time, len(learnedOriginStore.lastSeen)),
		Seen:        make(map[string]string, len(learnedOriginStore.seen)),
		ProxyScheme: getLearnedProxyScheme(),
	}
	for host, samples := range learnedOriginStore.samples {
		state.Samples[host] = append([]time.Time(nil), samples...)
	}
	for host, lastSeen := range learnedOriginStore.lastSeen {
		state.LastSeen[host] = lastSeen
	}
	for host, origin := range learnedOriginStore.seen {
		state.Seen[host] = origin
	}
	learnedOriginStore.mu.RUnlock()

	contactWorkflowTokens.Lock()
	state.ContactForms = make(map[string]time.Time, len(contactWorkflowTokens.forms))
	state.ContactReviews = make(map[string]time.Time, len(contactWorkflowTokens.reviews))
	state.ContactDuplicates = make(map[string]contactDuplicateEntry, len(contactWorkflowTokens.duplicates))
	for token, expiry := range contactWorkflowTokens.forms {
		state.ContactForms[token] = expiry
	}
	for token, expiry := range contactWorkflowTokens.reviews {
		state.ContactReviews[token] = expiry
	}
	for key, entry := range contactWorkflowTokens.duplicates {
		state.ContactDuplicates[key] = entry
	}
	contactWorkflowTokens.Unlock()

	contactRateState.Lock()
	state.ContactRequests = make(map[string][]time.Time, len(contactRateState.requests))
	state.ContactStrikes = make(map[string][]time.Time, len(contactRateState.strikes))
	state.ContactBans = make(map[string]time.Time, len(contactRateState.bans))
	for key, stamps := range contactRateState.requests {
		state.ContactRequests[key] = append([]time.Time(nil), stamps...)
	}
	for key, stamps := range contactRateState.strikes {
		state.ContactStrikes[key] = append([]time.Time(nil), stamps...)
	}
	for ip, expiry := range contactRateState.bans {
		state.ContactBans[ip] = expiry
	}
	contactRateState.Unlock()
	return state
}

func restoreRFC9110InMemoryProductState(state rfc9110InMemoryProductState) {
	learnedOriginStore.mu.Lock()
	learnedOriginStore.order = append([]string(nil), state.Order...)
	learnedOriginStore.samples = make(map[string][]time.Time, len(state.Samples))
	learnedOriginStore.lastSeen = make(map[string]time.Time, len(state.LastSeen))
	learnedOriginStore.seen = make(map[string]string, len(state.Seen))
	for host, samples := range state.Samples {
		learnedOriginStore.samples[host] = append([]time.Time(nil), samples...)
	}
	for host, lastSeen := range state.LastSeen {
		learnedOriginStore.lastSeen[host] = lastSeen
	}
	for host, origin := range state.Seen {
		learnedOriginStore.seen[host] = origin
	}
	learnedOriginStore.mu.Unlock()
	setLearnedProxyScheme(state.ProxyScheme)

	contactWorkflowTokens.Lock()
	contactWorkflowTokens.forms = make(map[string]time.Time, len(state.ContactForms))
	contactWorkflowTokens.reviews = make(map[string]time.Time, len(state.ContactReviews))
	contactWorkflowTokens.duplicates = make(map[string]contactDuplicateEntry, len(state.ContactDuplicates))
	for token, expiry := range state.ContactForms {
		contactWorkflowTokens.forms[token] = expiry
	}
	for token, expiry := range state.ContactReviews {
		contactWorkflowTokens.reviews[token] = expiry
	}
	for key, entry := range state.ContactDuplicates {
		contactWorkflowTokens.duplicates[key] = entry
	}
	contactWorkflowTokens.Unlock()

	contactRateState.Lock()
	contactRateState.requests = make(map[string][]time.Time, len(state.ContactRequests))
	contactRateState.strikes = make(map[string][]time.Time, len(state.ContactStrikes))
	contactRateState.bans = make(map[string]time.Time, len(state.ContactBans))
	for key, stamps := range state.ContactRequests {
		contactRateState.requests[key] = append([]time.Time(nil), stamps...)
	}
	for key, stamps := range state.ContactStrikes {
		contactRateState.strikes[key] = append([]time.Time(nil), stamps...)
	}
	for ip, expiry := range state.ContactBans {
		contactRateState.bans[ip] = expiry
	}
	contactRateState.Unlock()
}

func setRFC9110TrustedProxyHeaders(request *http.Request) {
	request.Header.Set("X-Forwarded-Host", rfc9110HEADProxyHost)
	request.Header.Set("X-Forwarded-Proto", "https")
}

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
