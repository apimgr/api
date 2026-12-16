package config

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

type failingRandomReader struct{}

func (failingRandomReader) Read([]byte) (int, error) {
	return 0, errors.New("random source unavailable")
}

func TestGeneratedMetricsTokensUseCanonicalSecretsKeys(t *testing.T) {
	configDir, _ := initTestPaths(t)
	loaded, err := Load(nil)
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	require.NoError(t, err)
	var secrets map[string]interface{}
	require.NoError(t, yaml.Unmarshal(data, &secrets))
	require.Equal(t, loaded.Server.Metrics.Auth.Tokens.Prometheus, getPathValue(secrets, "metrics.prometheus.token"))
	require.Equal(t, loaded.Server.Metrics.Auth.Tokens.Grafana, getPathValue(secrets, "metrics.grafana.token"))
	require.Equal(t, loaded.Server.Metrics.Auth.Tokens.Loki, getPathValue(secrets, "metrics.loki.token.pull"))
	require.Equal(t, loaded.Server.Metrics.Auth.Tokens.Prometheus, getPathValue(canonicalConfigMap(secrets), "server.metrics.auth.tokens.prometheus"))
	require.Equal(t, loaded.Server.Metrics.Auth.Tokens.Grafana, getPathValue(canonicalConfigMap(secrets), "server.metrics.auth.tokens.grafana"))
	require.Equal(t, loaded.Server.Metrics.Auth.Tokens.Loki, getPathValue(canonicalConfigMap(secrets), "server.metrics.auth.tokens.loki"))
	reloaded, err := Load(nil)
	require.NoError(t, err)
	require.Equal(t, loaded.Server.Metrics.Auth.Tokens.Prometheus, reloaded.Server.Metrics.Auth.Tokens.Prometheus)
	require.Equal(t, loaded.Server.Metrics.Auth.Tokens.Grafana, reloaded.Server.Metrics.Auth.Tokens.Grafana)
	require.Equal(t, loaded.Server.Metrics.Auth.Tokens.Loki, reloaded.Server.Metrics.Auth.Tokens.Loki)
}

func TestLokiPushCredentialsStayInSecretsAndReload(t *testing.T) {
	configDir, _ := initTestPaths(t)
	cfg := defaultConfig()
	cfg.Server.Metrics.Loki.Token.Push = "loki-push-secret"
	cfg.Server.Metrics.Loki.Username = "loki-user-secret"
	cfg.Server.Metrics.Loki.Password = "loki-password-secret"
	require.NoError(t, Save(cfg))

	secrets, ok := readConfigFile(filepath.Join(configDir, "secrets.yml"), false, false)
	require.True(t, ok)
	require.Equal(t, "loki-push-secret", getPathValue(secrets, "metrics.loki.token.push"))
	require.Equal(t, "loki-user-secret", getPathValue(secrets, "metrics.loki.username"))
	require.Equal(t, "loki-password-secret", getPathValue(secrets, "metrics.loki.password"))

	serverBytes, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err == nil {
		require.NotContains(t, string(serverBytes), "loki-push-secret")
		require.NotContains(t, string(serverBytes), "loki-user-secret")
		require.NotContains(t, string(serverBytes), "loki-password-secret")
	} else {
		require.ErrorIs(t, err, os.ErrNotExist)
	}

	reloaded, err := Load(nil)
	require.NoError(t, err)
	require.Equal(t, "loki-push-secret", reloaded.Server.Metrics.Loki.Token.Push)
	require.Equal(t, "loki-user-secret", reloaded.Server.Metrics.Loki.Username)
	require.Equal(t, "loki-password-secret", reloaded.Server.Metrics.Loki.Password)
}

func TestEnsureFirstRunSecretsFailsWhenMetricsTokenCannotBeGenerated(t *testing.T) {
	previousReader := rand.Reader
	rand.Reader = failingRandomReader{}
	t.Cleanup(func() { rand.Reader = previousReader })

	cfg := defaultConfig()
	cfg.Server.Security.EncryptionKey = "already-configured"
	cfg.Server.Token = "already-configured"

	changed, err := ensureFirstRunSecrets(cfg)
	require.Error(t, err)
	require.False(t, changed)
	require.ErrorContains(t, err, "generate metrics prometheus token")
	require.Empty(t, cfg.Server.Metrics.Auth.Tokens.Prometheus)
}
