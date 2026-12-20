package database

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/paths"
	"github.com/apimgr/api/src/ssl"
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

func TestLibSQLClientCertificateUsesSystemTrust(t *testing.T) {
	configDir := t.TempDir()
	sslDir := filepath.Join(configDir, "ssl")
	if err := os.Mkdir(sslDir, 0700); err != nil {
		t.Fatal(err)
	}
	certPath, keyPath := writeDatabaseClientCertificate(t, sslDir)
	previousConfigDir := paths.ConfigDir()
	paths.SetApplicationPathOverrides(configDir, "", "")
	t.Cleanup(func() { paths.SetApplicationPathOverrides(previousConfigDir, "", "") })
	previousTransport := http.DefaultClient.Transport
	t.Cleanup(func() { http.DefaultClient.Transport = previousTransport })

	dsn, err := applyDatabaseTLSFiles(config.DatabaseConfig{
		URL:     "libsql://db.example.test",
		SSLCert: filepath.Base(certPath),
		SSLKey:  filepath.Base(keyPath),
	}, "libsql", "libsql://db.example.test")
	if err != nil {
		t.Fatalf("apply libSQL client certificate: %v", err)
	}
	if dsn != "libsql://db.example.test" {
		t.Fatalf("DSN = %q, want libsql URL unchanged", dsn)
	}
	transport, ok := http.DefaultClient.Transport.(*libSQLTLSTransport)
	if !ok {
		t.Fatalf("default transport type = %T, want libSQL TLS router", http.DefaultClient.Transport)
	}
	certificateTransport, ok := transport.transports["db.example.test"].(*http.Transport)
	if !ok {
		t.Fatalf("certificate transport type = %T, want *http.Transport", transport.transports["db.example.test"])
	}
	if certificateTransport.TLSClientConfig.RootCAs != nil {
		t.Fatal("libSQL client certificate transport replaced system trust roots")
	}
	if len(certificateTransport.TLSClientConfig.Certificates) != 1 {
		t.Fatalf("loaded client certificates = %d, want 1", len(certificateTransport.TLSClientConfig.Certificates))
	}
	certificateRequests := &requestRecorder{}
	fallbackRequests := &requestRecorder{}
	transport.transports["db.example.test"] = certificateRequests
	transport.fallback = fallbackRequests
	for _, target := range []struct {
		method string
		url    string
		want   string
	}{
		{http.MethodPost, "https://db.example.test/v2/pipeline", "certificate"},
		{http.MethodPost, "https://other.example/v2/pipeline", "fallback"},
		{http.MethodGet, "https://db.example.test/v2/pipeline", "fallback"},
		{http.MethodPost, "https://db.example.test/other", "fallback"},
	} {
		request, err := http.NewRequest(target.method, target.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := transport.RoundTrip(request); err != nil {
			t.Fatal(err)
		}
	}
	if certificateRequests.count != 1 || fallbackRequests.count != 3 {
		t.Fatalf("certificate/fallback requests = %d/%d, want 1/3", certificateRequests.count, fallbackRequests.count)
	}
	clearLibSQLTLS("db.example.test")
	if _, ok := http.DefaultClient.Transport.(*libSQLTLSTransport); ok {
		t.Fatal("clearing libSQL TLS configuration left its transport installed")
	}
}

func TestLibSQLConfiguredCAUsesSystemRootsAndVerifiesHost(t *testing.T) {
	configDir := t.TempDir()
	sslDir := filepath.Join(configDir, "ssl")
	if err := os.Mkdir(sslDir, 0700); err != nil {
		t.Fatal(err)
	}
	caPath, _, err := ssl.GenerateSelfSigned(sslDir, "db.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(caPath, 0600); err != nil {
		t.Fatal(err)
	}
	caName, err := filepath.Rel(sslDir, caPath)
	if err != nil {
		t.Fatal(err)
	}
	clientCert, clientKey := writeDatabaseClientCertificate(t, sslDir)
	previousConfigDir := paths.ConfigDir()
	paths.SetApplicationPathOverrides(configDir, "", "")
	t.Cleanup(func() { paths.SetApplicationPathOverrides(previousConfigDir, "", "") })
	previousTransport := http.DefaultClient.Transport
	t.Cleanup(func() { http.DefaultClient.Transport = previousTransport })

	dsn, err := applyDatabaseTLSFiles(config.DatabaseConfig{
		URL:     "http://db.example.test",
		SSLCA:   caName,
		SSLCert: filepath.Base(clientCert),
		SSLKey:  filepath.Base(clientKey),
	}, "libsql", "http://db.example.test")
	if err != nil {
		t.Fatalf("apply configured libSQL CA: %v", err)
	}
	if dsn != "https://db.example.test" {
		t.Fatalf("DSN = %q, want HTTPS after configuring a CA", dsn)
	}
	transport, ok := http.DefaultClient.Transport.(*libSQLTLSTransport)
	if !ok {
		t.Fatalf("default transport type = %T, want libSQL TLS router", http.DefaultClient.Transport)
	}
	certificateTransport, ok := transport.transports["db.example.test"].(*http.Transport)
	if !ok || certificateTransport.TLSClientConfig.RootCAs == nil {
		t.Fatal("configured libSQL CA did not install a custom root pool")
	}
	if len(certificateTransport.TLSClientConfig.Certificates) != 1 {
		t.Fatalf("loaded client certificates = %d, want 1", len(certificateTransport.TLSClientConfig.Certificates))
	}
	caPEM, err := os.ReadFile(caPath)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(caPEM)
	if block == nil {
		t.Fatal("generated CA file contains no PEM certificate")
	}
	caCertificate, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := caCertificate.Verify(x509.VerifyOptions{
		Roots: certificateTransport.TLSClientConfig.RootCAs, DNSName: "db.example.test",
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		t.Fatalf("configured libSQL CA did not verify its certificate: %v", err)
	}
	if _, err := applyDatabaseTLSFiles(config.DatabaseConfig{
		URL: "https://db.example.test", SSLCA: caName, SSLMode: "disable",
	}, "libsql", "https://db.example.test"); err == nil {
		t.Fatal("sslmode=disable with ssl_ca was accepted")
	}
	if _, err := applyDatabaseTLSFiles(config.DatabaseConfig{
		URL: "https://db.example.test", SSLCA: "missing-private-ca.pem",
	}, "libsql", "https://db.example.test"); err == nil {
		t.Fatal("missing configured libSQL CA was ignored")
	}
}

func TestLibSQLClientCertificateEnablesTLSAndRejectsDisable(t *testing.T) {
	configDir := t.TempDir()
	sslDir := filepath.Join(configDir, "ssl")
	if err := os.Mkdir(sslDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeDatabaseClientCertificate(t, sslDir)
	previousConfigDir := paths.ConfigDir()
	paths.SetApplicationPathOverrides(configDir, "", "")
	t.Cleanup(func() { paths.SetApplicationPathOverrides(previousConfigDir, "", "") })
	previousTransport := http.DefaultClient.Transport
	t.Cleanup(func() { http.DefaultClient.Transport = previousTransport })
	config := config.DatabaseConfig{URL: "http://127.0.0.1:8080", SSLCert: "client.pem", SSLKey: "client-key.pem"}
	dsn, err := applyDatabaseTLSFiles(config, "libsql", config.URL)
	if err != nil {
		t.Fatalf("client certificate did not enable TLS: %v", err)
	}
	if dsn != "https://127.0.0.1:8080" {
		t.Fatalf("DSN = %q, want HTTPS after enabling TLS", dsn)
	}
	config.SSLMode = "disable"
	if _, err := applyDatabaseTLSFiles(config, "libsql", config.URL); err == nil {
		t.Fatal("sslmode=disable with a client certificate was accepted")
	}
}

func TestLibSQLSSLModeEnablesTLSForHTTPURL(t *testing.T) {
	config := config.DatabaseConfig{URL: "http://127.0.0.1:8080", SSLMode: "require"}
	dsn, err := applyDatabaseTLSFiles(config, "libsql", config.URL)
	if err != nil {
		t.Fatal(err)
	}
	if dsn != "https://127.0.0.1:8080" {
		t.Fatalf("DSN = %q, want HTTPS for sslmode=require", dsn)
	}
}

func writeDatabaseClientCertificate(t *testing.T, dir string) (string, string) {
	t.Helper()
	now := time.Now().UTC()
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: "Database Test Client"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	certificateDER, err := x509.CreateCertificate(rand.Reader, template, template, &privateKey.PublicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	privateKeyDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	certificatePath := filepath.Join(dir, "client.pem")
	privateKeyPath := filepath.Join(dir, "client-key.pem")
	if err := os.WriteFile(certificatePath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificateDER}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(privateKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateKeyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	return certificatePath, privateKeyPath
}

type requestRecorder struct {
	count int
}

func (r *requestRecorder) RoundTrip(*http.Request) (*http.Response, error) {
	r.count++
	return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
}
