package server

import (
	"bytes"
	"crypto/sha1"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/paths"
	"github.com/go-chi/chi/v5"
)

const securityPublicKeyMaxBytes = 128 << 10

const wkdZBase32Alphabet = "ybndrfg8ejkmcpqxot1uwisza345h769"

func wellKnownWKDMethodMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		keyHash := strings.TrimPrefix(path, "/.well-known/openpgpkey/hu/")
		wkdKeyPath := strings.HasPrefix(path, "/.well-known/openpgpkey/hu/") && keyHash != "" && !strings.Contains(keyHash, "/")
		wkdPolicyPath := path == "/.well-known/openpgpkey/policy"
		if (wkdKeyPath || wkdPolicyPath) && r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func readSecurityPublicKey() ([]byte, string, error) {
	path := filepath.Join(paths.ConfigDir(), "security", "pgp.pub.asc")
	info, err := os.Lstat(path)
	if err != nil {
		return nil, "", err
	}
	if !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > securityPublicKeyMaxBytes {
		return nil, "", errors.New("public key file is not a valid regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	if !strings.HasPrefix(strings.TrimSpace(string(data)), "-----BEGIN PGP PUBLIC KEY BLOCK-----") {
		return nil, "", errors.New("public key file is not ASCII armored")
	}
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(data))
	if err != nil || len(entities) == 0 || entities[0].PrimaryKey == nil {
		return nil, "", errors.New("public key file is invalid")
	}
	return data, strings.ToUpper(hex.EncodeToString(entities[0].PrimaryKey.Fingerprint[:])), nil
}

func securityPublicKeyHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg == nil || !cfg.Web.Security.PublishPGPKey {
			http.NotFound(w, r)
			return
		}
		data, _, err := readSecurityPublicKey()
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/pgp-keys; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	}
}

func securityWKDEnabled(cfg *config.ServerConfig, r *http.Request) bool {
	if cfg == nil || !cfg.Web.Security.PublishPGPKey {
		return false
	}
	if _, _, err := readSecurityPublicKey(); err != nil {
		return false
	}
	_, domain, ok := securityWKDMailbox(cfg.Server.Contact.ResolveSecurity().Email)
	if !ok {
		return false
	}
	servedHost, _ := splitURLHost(r.Host)
	contactHost, _ := splitURLHost(domain)
	return servedHost != "" && strings.EqualFold(servedHost, contactHost)
}

func securityWKDHash(localPart string) string {
	local := []byte(localPart)
	for i, value := range local {
		if value >= 'A' && value <= 'Z' {
			local[i] = value + ('a' - 'A')
		}
	}
	digest := sha1.Sum(local)
	return base32.NewEncoding(wkdZBase32Alphabet).WithPadding(base32.NoPadding).EncodeToString(digest[:])
}

func securityWKDKeyHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !securityWKDEnabled(cfg, r) {
			http.NotFound(w, r)
			return
		}
		localPart, _, ok := securityWKDMailbox(cfg.Server.Contact.ResolveSecurity().Email)
		if !ok || chi.URLParam(r, "hash") != securityWKDHash(localPart) {
			http.NotFound(w, r)
			return
		}
		data, err := securityWKDBinaryKey()
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	}
}

func securityWKDMailbox(email string) (string, string, bool) {
	address, err := mail.ParseAddress(securityMailto(email))
	if err != nil {
		return "", "", false
	}
	separator := strings.LastIndexByte(address.Address, '@')
	if separator <= 0 || separator == len(address.Address)-1 {
		return "", "", false
	}
	return address.Address[:separator], address.Address[separator+1:], true
}

func securityWKDBinaryKey() ([]byte, error) {
	data, _, err := readSecurityPublicKey()
	if err != nil {
		return nil, err
	}
	entities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(data))
	if err != nil || len(entities) == 0 {
		return nil, errors.New("public key file is invalid")
	}
	var binary bytes.Buffer
	if err := entities[0].Serialize(&binary); err != nil {
		return nil, err
	}
	return binary.Bytes(), nil
}

func securityWKDPolicyHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !securityWKDEnabled(cfg, r) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("X-Content-Type-Options", "nosniff")
	}
}
