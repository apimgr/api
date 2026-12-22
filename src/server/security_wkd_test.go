package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/api/src/paths"
	"github.com/apimgr/api/src/service/crypto"
	"github.com/stretchr/testify/require"
)

func TestSecurityWKDServesOnlyConfiguredSameHostContact(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Server.Contact.Security.Email = "mailto:Alice+tag@example.test"
	publicKey, _, _, err := crypto.GenerateSecurityPGPKeys("Security", "Alice+tag@example.test", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	require.NoError(t, err)
	keyDir := filepath.Join(paths.ConfigDir(), "security")
	require.NoError(t, os.MkdirAll(keyDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(keyDir, "pgp.pub.asc"), []byte(publicKey), 0o600))

	hash := securityWKDHash("Alice+tag")
	request := reqWithParams(http.MethodGet, "/.well-known/openpgpkey/hu/"+hash+"?l=ignored", map[string]string{"hash": hash}, nil)
	request.Host = "EXAMPLE.TEST:443"
	recorder := httptest.NewRecorder()
	securityWKDKeyHandler(cfg)(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "application/octet-stream", recorder.Header().Get("Content-Type"))
	require.NotEmpty(t, recorder.Body.Bytes())
	require.NotContains(t, recorder.Body.String(), "BEGIN PGP PUBLIC KEY BLOCK")

	policyRequest := httptest.NewRequest(http.MethodGet, "/.well-known/openpgpkey/policy", nil)
	policyRequest.Host = "example.test"
	policyRecorder := httptest.NewRecorder()
	securityWKDPolicyHandler(cfg)(policyRecorder, policyRequest)
	require.Equal(t, http.StatusOK, policyRecorder.Code)
	require.Empty(t, policyRecorder.Body.Bytes())

	for _, host := range []string{"other.test", "example.test.evil"} {
		wrongHostRequest := reqWithParams(http.MethodGet, "/.well-known/openpgpkey/hu/"+hash, map[string]string{"hash": hash}, nil)
		wrongHostRequest.Host = host
		wrongHostRecorder := httptest.NewRecorder()
		securityWKDKeyHandler(cfg)(wrongHostRecorder, wrongHostRequest)
		require.Equal(t, http.StatusNotFound, wrongHostRecorder.Code)
	}

	wrongHashRequest := reqWithParams(http.MethodGet, "/.well-known/openpgpkey/hu/not-the-contact", map[string]string{"hash": "not-the-contact"}, nil)
	wrongHashRequest.Host = "example.test"
	wrongHashRecorder := httptest.NewRecorder()
	securityWKDKeyHandler(cfg)(wrongHashRecorder, wrongHashRequest)
	require.Equal(t, http.StatusNotFound, wrongHashRecorder.Code)
}

func TestSecurityWKDRequiresConfiguredKeyAndSameHost(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Server.Contact.Security.Email = "security@example.test"
	request := reqWithParams(http.MethodGet, "/.well-known/openpgpkey/hu/hash", map[string]string{"hash": securityWKDHash("security")}, nil)
	request.Host = "example.test"
	recorder := httptest.NewRecorder()
	securityWKDKeyHandler(cfg)(recorder, request)
	require.Equal(t, http.StatusNotFound, recorder.Code)

	cfg.Web.Security.PublishPGPKey = false
	policyRequest := httptest.NewRequest(http.MethodGet, "/.well-known/openpgpkey/policy", nil)
	policyRequest.Host = "example.test"
	policyRecorder := httptest.NewRecorder()
	securityWKDPolicyHandler(cfg)(policyRecorder, policyRequest)
	require.Equal(t, http.StatusNotFound, policyRecorder.Code)
}

func TestSecurityWKDMailboxPreservesQuotedLocalPart(t *testing.T) {
	localPart, domain, ok := securityWKDMailbox(`"team@security"@example.test`)
	require.True(t, ok)
	require.Equal(t, "team@security", localPart)
	require.Equal(t, "example.test", domain)
	require.Equal(t, securityWKDHash("team@security"), securityWKDHash(localPart))
}
