package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/apimgr/api/src/paths"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadDNSCredentialFileFormats(t *testing.T) {
	dir := t.TempDir()
	bindPath := filepath.Join(dir, "bind.key")
	require.NoError(t, os.WriteFile(bindPath, []byte(`key "sample." { algorithm hmac-sha256.; secret "c2VjcmV0"; };`), 0600))
	bind, err := ReadDNSCredentialFile(bindPath)
	require.NoError(t, err)
	assert.Equal(t, &DNSCredentialFileImport{Key: "sample.", Secret: "c2VjcmV0", Algorithm: "hmac-sha256."}, bind)

	certbotPath := filepath.Join(dir, "certbot.conf")
	require.NoError(t, os.WriteFile(certbotPath, []byte("# key\ndns_rfc2136_server = ns.example.test\ndns_rfc2136_name = sample.\ndns_rfc2136_secret = c2VjcmV0\ndns_rfc2136_algorithm = HMAC-SHA512\ndns_rfc2136_port = 5353\ndns_rfc2136_sign_query = true\n"), 0600))
	certbot, err := ReadDNSCredentialFile(certbotPath)
	require.NoError(t, err)
	assert.Equal(t, "hmac-sha512.", certbot.Algorithm)
	assert.Equal(t, "ns.example.test:5353", certbot.Nameserver)
}

func TestReadDNSCredentialFileRejectsMD5AndNonRegularFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "certbot.conf")
	require.NoError(t, os.WriteFile(path, []byte("dns_rfc2136_server=ns.example.test\ndns_rfc2136_name=sample.\ndns_rfc2136_secret=c2VjcmV0\n"), 0600))
	_, err := ReadDNSCredentialFile(path)
	require.Error(t, err)
	assert.EqualError(t, err, "unsupported_algorithm")
	link := filepath.Join(dir, "link")
	require.NoError(t, os.Symlink(path, link))
	_, err = ReadDNSCredentialFile(link)
	require.Error(t, err)
	assert.EqualError(t, err, "invalid")
}

func TestDNSCredentialFileIsReadOnlyAndChangesApplyOnNextRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dns.key")
	first := []byte(`key "first." { algorithm hmac-sha256.; secret "c2VjcmV0"; };`)
	require.NoError(t, os.WriteFile(path, first, 0600))
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	imported, err := ReadDNSCredentialFile(path)
	require.NoError(t, err)
	assert.Equal(t, "first.", imported.Key)
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, before, after)

	second := []byte(`key "second." { algorithm hmac-sha512.; secret "bmV3LXNlY3JldA=="; };`)
	require.NoError(t, os.WriteFile(path, second, 0600))
	imported, err = ReadDNSCredentialFile(path)
	require.NoError(t, err)
	assert.Equal(t, "second.", imported.Key)
	assert.Equal(t, "hmac-sha512.", imported.Algorithm)
}

func TestEarlyDNSCredentialFilePathReadsOnlySelectedSetting(t *testing.T) {
	configDir := t.TempDir()
	paths.SetApplicationPathOverrides(configDir, t.TempDir(), t.TempDir())
	require.NoError(t, os.MkdirAll(filepath.Join(configDir, "server.d"), 0700))
	serverPath := filepath.Join(configDir, "server.yml")
	dropInPath := filepath.Join(configDir, "server.d", "20-dns.yml")
	require.NoError(t, os.WriteFile(serverPath, []byte("server:\n  ssl:\n    letsencrypt:\n      dns_credentials:\n        DNSUPDATE_TSIG_FILE: first.key\n        unrelated: value\n"), 0600))
	require.NoError(t, os.WriteFile(dropInPath, []byte("ssl:\n  letsencrypt:\n    dns_credentials:\n      DNSUPDATE_TSIG_FILE: second.key\n"), 0600))
	require.NoError(t, os.Chmod(serverPath, 0644))
	require.NoError(t, os.Chmod(dropInPath, 0644))
	path, err := EarlyDNSCredentialFilePath()
	require.NoError(t, err)
	assert.Equal(t, "second.key", path)
	assert.Equal(t, filepath.Join(configDir, "ssl", "second.key"), ResolveDNSCredentialFilePath(path))
	serverInfo, err := os.Stat(serverPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0644), serverInfo.Mode().Perm())
	dropInInfo, err := os.Stat(dropInPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0644), dropInInfo.Mode().Perm())
}

func TestApplyDNSCredentialFileImportEncryptsSecretsAndKeepsPath(t *testing.T) {
	configDir := t.TempDir()
	paths.SetApplicationPathOverrides(configDir, t.TempDir(), t.TempDir())
	cfg := defaultConfig()
	cfg.Server.SSL.LetsEncrypt.DNSCredentials = map[string]string{"DNSUPDATE_TSIG_FILE": "/etc/certbot/dns.conf", "DNSUPDATE_NAMESERVER": "explicit.example.test:5353"}
	imported := &DNSCredentialFileImport{Key: "sample.", Secret: "c2VjcmV0", Algorithm: "hmac-sha256.", Nameserver: "ns.example.test:53"}
	changed, err := ApplyDNSCredentialFileImport(cfg, imported)
	require.NoError(t, err)
	assert.Len(t, changed, 3)
	assert.NotEmpty(t, cfg.Server.Security.EncryptionKey)
	assert.Equal(t, 1, cfg.Server.Security.EncryptionKeyVersion)
	serverData, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	require.NoError(t, err)
	assert.Contains(t, string(serverData), "DNSUPDATE_TSIG_FILE: /etc/certbot/dns.conf")
	secretData, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	require.NoError(t, err)
	assert.NotContains(t, string(secretData), "/etc/certbot/dns.conf")
	assert.NotContains(t, string(secretData), "c2VjcmV0")
	assert.Contains(t, string(secretData), "enc:v1:")

	loaded, err := Load(nil)
	require.NoError(t, err)
	assert.Equal(t, "/etc/certbot/dns.conf", loaded.Server.SSL.LetsEncrypt.DNSCredentials["DNSUPDATE_TSIG_FILE"])
	assert.Equal(t, imported.Secret, loaded.Server.SSL.LetsEncrypt.DNSCredentials["DNSUPDATE_TSIG_SECRET"])
	assert.Equal(t, "explicit.example.test:5353", loaded.Server.SSL.LetsEncrypt.DNSCredentials["DNSUPDATE_NAMESERVER"])
	assert.Equal(t, cfg.Server.Security.EncryptionKey, loaded.Server.Security.EncryptionKey)
	changed, err = ApplyDNSCredentialFileImport(loaded, imported)
	require.NoError(t, err)
	assert.Empty(t, changed)
}
