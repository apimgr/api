package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/api/src/common/sanitize"
	"github.com/apimgr/api/src/database"
	"github.com/apimgr/api/src/paths"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

func TestWriteTokenAPIErrorUsesTranslatedCanonicalEnvelope(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences/tokens?lang=es", nil)
	recorder := httptest.NewRecorder()
	writeTokenAPIError(recorder, request, "BAD_REQUEST", "errors.bad_request", http.StatusBadRequest)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadRequest)
	}
	var response map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if response["ok"] != false || response["error"] != "BAD_REQUEST" || response["message"] != "Formato de solicitud inválido" {
		t.Fatalf("response = %#v", response)
	}
	if _, exists := response["details"]; exists {
		t.Fatalf("unexpected details field: %#v", response)
	}
}

func TestRFC9110Section113PrimaryOwnerCredentialBearerChallenges(t *testing.T) {
	cfg := newTestConfig(t)
	require.NoError(t, database.InitDatabase(cfg.Server.Database, paths.DataDir()))
	t.Cleanup(func() { _ = database.Close() })

	for _, test := range []struct {
		name, token, want string
	}{
		{name: "missing token", want: `Bearer realm="` + paths.ProjectName + `"`},
		{name: "invalid token", token: "invalid", want: `Bearer realm="` + paths.ProjectName + `", error="invalid_token"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences/tokens", nil)
			if test.token != "" {
				request.Header.Set("Authorization", "Bearer "+test.token)
			}
			recorder := httptest.NewRecorder()
			_, ok := primaryOwnerCredential(recorder, request, cfg)
			require.False(t, ok)
			require.Equal(t, http.StatusUnauthorized, recorder.Code)
			require.Equal(t, test.want, recorder.Header().Get("WWW-Authenticate"))
		})
	}
}

func TestLinkedTokenMutationErrorStatuses(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want int
	}{
		{name: "duplicate name", err: database.ErrLinkedTokenNameConflict, want: http.StatusConflict},
		{name: "maximum reached", err: database.ErrLinkedTokenLimit, want: http.StatusConflict},
		{name: "missing token", err: database.ErrInvalidOwnerToken, want: http.StatusNotFound},
		{name: "invalid fields", err: database.ErrLinkedTokenValidation, want: http.StatusBadRequest},
		{name: "database failure", err: errors.New("database unavailable"), want: http.StatusInternalServerError},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences/tokens", nil)
			recorder := httptest.NewRecorder()
			writeLinkedTokenMutationError(recorder, request, test.err)
			if recorder.Code != test.want {
				t.Fatalf("status = %d, want %d", recorder.Code, test.want)
			}
		})
	}
}

func TestOwnerTokenExpiryRequestAcceptsSpecFields(t *testing.T) {
	expires := "never"
	got, err := (ownerTokenExpiryRequest{Expires: &expires}).parseExpiry()
	if err != nil || got != nil {
		t.Fatalf("expires field result = %v, %v; want nil, nil", got, err)
	}

	expiresOn := "2099-01-31"
	got, err = (ownerTokenExpiryRequest{ExpiresOn: &expiresOn}).parseExpiry()
	wantExpiry := "2099-02-01"
	if err != nil || got == nil || got.UTC().Format("2006-01-02") != wantExpiry {
		t.Fatalf("expires_on field result = %v, %v; want %s", got, err, wantExpiry)
	}
	today := time.Now().UTC().Format("2006-01-02")
	got, err = (ownerTokenExpiryRequest{ExpiresOn: &today}).parseExpiry()
	if err != nil || got == nil || got.UTC().Format("2006-01-02") != time.Now().UTC().AddDate(0, 0, 1).Format("2006-01-02") {
		t.Fatalf("today's expires_on field result = %v, %v", got, err)
	}
	dateAsDuration := "2099-01-31"
	if _, err := (ownerTokenExpiryRequest{Expires: &dateAsDuration}).parseExpiry(); err == nil {
		t.Fatal("a date was accepted in expires instead of expires_on")
	}

	if _, err := (ownerTokenExpiryRequest{Expires: &expires, ExpiresOn: &expiresOn}).parseExpiry(); err == nil {
		t.Fatal("both expires and expires_on were accepted")
	}
}

func TestOwnerTokenAPIItemMasksCredentialFields(t *testing.T) {
	item := ownerTokenAPIItemFrom(database.OwnerToken{
		ID: "018f0000-0000-7000-8000-000000000001", Kind: "linked", Name: "ci",
		Scope: "read", Prefix: "own_abcdefgh", Last4: "WXYZ", Status: "active",
	})
	if item.TokenMasked != "own_"+strings.Repeat("•", 28)+"WXYZ" {
		t.Fatalf("masked token = %q", item.TokenMasked)
	}
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode API token item: %v", err)
	}
	var response map[string]any
	if err := json.Unmarshal(encoded, &response); err != nil {
		t.Fatalf("decode API token item: %v", err)
	}
	if response["id"] != item.ID || response["token_masked"] != item.TokenMasked || response["scope"] != "read" {
		t.Fatalf("token item = %#v", response)
	}
	for _, key := range []string{"prefix", "last4", "owner_id"} {
		if _, exists := response[key]; exists {
			t.Fatalf("unexpected token field %q in %#v", key, response)
		}
	}
}

func TestOwnerTokenAPIExposesOneTimeCredentials(t *testing.T) {
	const primary = "own_abcdefghijklmnopqrstuvwxyz123456"
	primaryRecorder := httptest.NewRecorder()
	writeEnvelopeOK(primaryRecorder, http.StatusCreated,
		responseObject(responseField("owner_token", sanitize.PublicResponseValue{Value: primary})))
	var primaryResponse struct {
		OK   bool `json:"ok"`
		Data struct {
			OwnerToken string `json:"owner_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(primaryRecorder.Body.Bytes(), &primaryResponse); err != nil {
		t.Fatalf("decode primary-token response: %v", err)
	}
	if primaryRecorder.Code != http.StatusCreated || !primaryResponse.OK || primaryResponse.Data.OwnerToken != primary {
		t.Fatalf("primary token response = %s", primaryRecorder.Body.String())
	}

	const linked = "own_zyxwvutsrqponmlkjihgfedcba654321"
	linkedRecorder := httptest.NewRecorder()
	item := ownerTokenAPIItem{ID: "018f0000-0000-7000-8000-000000000001", Kind: "linked", Scope: "read-write", Status: "active", LinkedToken: linked}
	writeEnvelopeOK(linkedRecorder, http.StatusCreated, item)
	var linkedResponse struct {
		Data struct {
			LinkedToken string `json:"linked_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(linkedRecorder.Body.Bytes(), &linkedResponse); err != nil {
		t.Fatalf("decode linked-token response: %v", err)
	}
	if linkedRecorder.Code != http.StatusCreated || linkedResponse.Data.LinkedToken != linked {
		t.Fatalf("linked token response = %s", linkedRecorder.Body.String())
	}
}

func TestRFC9110Section932HEADOwnerTokenListDoesNotRecordUsage(t *testing.T) {
	cfg := newTestConfig(t)
	require.NoError(t, database.InitDatabase(cfg.Server.Database, paths.DataDir()))
	t.Cleanup(func() { require.NoError(t, database.Close()) })
	require.NoError(t, database.EnsureAppSecrets(t.Context()))
	databaseConn := database.GetServerDB()
	token, owner, err := database.IssueOwnerToken(t.Context(), databaseConn, ownerEncryptionKey(cfg))
	require.NoError(t, err)

	path := APIBasePath(cfg) + "/server/preferences/tokens"
	router := chi.NewRouter()
	router.Get(path, apiOwnerTokensHandler(cfg))
	httpServer := httptest.NewServer(headAwareRouter{Mux: router})
	t.Cleanup(httpServer.Close)
	url := httpServer.URL + path

	getRequest, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	getRequest.Header.Set("Authorization", "Bearer "+token)
	getResponse, err := httpServer.Client().Do(getRequest)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, getResponse.Body)
	require.NoError(t, err)
	require.NoError(t, getResponse.Body.Close())
	require.Equal(t, http.StatusOK, getResponse.StatusCode)

	var before sql.NullInt64
	require.NoError(t, databaseConn.QueryRowContext(t.Context(), "SELECT last_used_at FROM api_tokens WHERE COALESCE(public_id, id) = ?", owner.TokenID).Scan(&before))

	headRequest, err := http.NewRequest(http.MethodHead, url, nil)
	require.NoError(t, err)
	headRequest.Header.Set("Authorization", "Bearer "+token)
	headResponse, err := httpServer.Client().Do(headRequest)
	require.NoError(t, err)
	headBody, err := io.ReadAll(headResponse.Body)
	require.NoError(t, err)
	require.Empty(t, headBody)
	require.NoError(t, headResponse.Body.Close())
	require.Equal(t, getResponse.StatusCode, headResponse.StatusCode)
	for _, header := range []string{"Content-Type", "Content-Length", "Cache-Control", "WWW-Authenticate"} {
		require.Equal(t, getResponse.Header.Values(header), headResponse.Header.Values(header), "HEAD must preserve GET metadata for %s", header)
	}
	require.Empty(t, headResponse.Header.Values("Set-Cookie"))

	var after sql.NullInt64
	require.NoError(t, databaseConn.QueryRowContext(t.Context(), "SELECT last_used_at FROM api_tokens WHERE COALESCE(public_id, id) = ?", owner.TokenID).Scan(&after))
	require.Equal(t, before, after, "HEAD must not record owner-token usage")
}
