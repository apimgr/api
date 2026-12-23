package database

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/paths"
)

func TestVerifyCertificateChainChecksTrustWithoutHostname(t *testing.T) {
	now := time.Now().UTC()
	rootKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rootTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Database Test CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, rootTemplate, rootTemplate, &rootKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(rootDER)
	if err != nil {
		t.Fatal(err)
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "other.example"},
		DNSNames:     []string{"other.example"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTemplate, root, &serverKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	server, err := x509.ParseCertificate(serverDER)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(root)
	if err := verifyCertificateChain([]*x509.Certificate{server}, roots); err != nil {
		t.Fatalf("verify-ca rejected a trusted chain: %v", err)
	}
	if _, err := server.Verify(x509.VerifyOptions{Roots: roots, DNSName: "db.example", KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err == nil {
		t.Fatal("verify-full accepted a certificate with the wrong hostname")
	}
}

func TestDatabaseTLSFilesResolveWithinPrivateSSLDirectory(t *testing.T) {
	configDir := t.TempDir()
	sslDir := filepath.Join(configDir, "ssl")
	if err := os.Mkdir(sslDir, 0700); err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(sslDir, "ca.pem")
	if err := os.WriteFile(ca, []byte("test-ca"), 0600); err != nil {
		t.Fatal(err)
	}
	previousConfigDir := paths.ConfigDir()
	paths.SetApplicationPathOverrides(configDir, "", "")
	t.Cleanup(func() { paths.SetApplicationPathOverrides(previousConfigDir, "", "") })

	resolved, err := resolveDatabaseTLSFile("ca.pem")
	if err != nil {
		t.Fatal(err)
	}
	if resolved != ca {
		t.Fatalf("resolved TLS file = %q, want %q", resolved, ca)
	}
	info, err := os.Stat(ca)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("TLS file mode = %04o, want 0600", info.Mode().Perm())
	}
	if _, err := resolveDatabaseTLSFile("../outside.pem"); err == nil {
		t.Fatal("path escaping config_dir/ssl was accepted")
	}
}

func TestDatabaseTLSFilesSetPostgresModeAndRejectDisable(t *testing.T) {
	configDir := t.TempDir()
	sslDir := filepath.Join(configDir, "ssl")
	if err := os.Mkdir(sslDir, 0700); err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(sslDir, "ca.pem")
	if err := os.WriteFile(ca, []byte("test-ca"), 0600); err != nil {
		t.Fatal(err)
	}
	previousConfigDir := paths.ConfigDir()
	paths.SetApplicationPathOverrides(configDir, "", "")
	t.Cleanup(func() { paths.SetApplicationPathOverrides(previousConfigDir, "", "") })

	dsn, err := applyDatabaseTLSFiles(config.DatabaseConfig{URL: "postgres://owner@db.example/api", SSLCA: "ca.pem"}, "pgx", "postgres://owner@db.example/api?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Query().Get("sslmode") != "verify-full" {
		t.Fatalf("sslmode = %q, want verify-full", parsed.Query().Get("sslmode"))
	}
	if parsed.Query().Get("sslrootcert") != ca {
		t.Fatalf("sslrootcert = %q, want %q", parsed.Query().Get("sslrootcert"), ca)
	}

	_, err = applyDatabaseTLSFiles(config.DatabaseConfig{URL: "postgres://owner@db.example/api?sslmode=disable", SSLCA: "ca.pem"}, "pgx", "postgres://owner@db.example/api?sslmode=disable")
	if err == nil {
		t.Fatal("sslmode=disable with ssl_ca was accepted")
	}
}

func TestDatabaseTLSFilesRequireClientCertificatePair(t *testing.T) {
	_, err := applyDatabaseTLSFiles(config.DatabaseConfig{SSLCert: "client.pem"}, "pgx", "postgres://owner@db.example/api")
	if err == nil {
		t.Fatal("ssl_cert without ssl_key was accepted")
	}
}

func TestLibSQLTLSSettingsAreIgnored(t *testing.T) {
	config := config.DatabaseConfig{
		URL:     "libsql://db.example.test",
		SSLCA:   "missing-ca.pem",
		SSLCert: "missing-client.pem",
		SSLKey:  "missing-client-key.pem",
		SSLMode: "invalid-mode",
	}
	dsn, err := applyDatabaseTLSFiles(config, "libsql", config.URL)
	if err != nil {
		t.Fatalf("libSQL ignored TLS settings: %v", err)
	}
	if dsn != config.URL {
		t.Fatalf("DSN = %q, want URL unchanged %q", dsn, config.URL)
	}
}
