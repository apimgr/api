package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/database"
	"github.com/apimgr/api/src/paths"
	"github.com/go-chi/chi/v5"
)

func cliBinaryDownloadHandler(cfg *config.ServerConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.CLI.BinaryDownload.RequireAuth {
			token := bearerToken(r)
			validateToken := validateConfiguredOwnerToken
			if r.Method == http.MethodHead {
				validateToken = validateConfiguredOwnerTokenReadOnly
			}
			credential, err := validateToken(r.Context(), cfg, token)
			if err != nil {
				if r.Method != http.MethodHead && token != "" && strings.HasPrefix(r.UserAgent(), paths.ProjectName+"-cli/") {
					if auditErr := database.WriteAuditEventWithSource(r.Context(), "cli.token_revoked_detected", "", getClientIP(r), "cli", map[string]any{"token_prefix": ownerTokenPrefix(token)}); auditErr != nil {
						log.Printf("CLI download: could not record invalid-token audit event: %v", auditErr)
					}
				}
				setBearerUnauthorizedChallenge(w, token, err)
				writeTokenAPIError(w, r, "TOKEN_REVOKED", "errors.unauthorized", http.StatusUnauthorized)
				return
			}
			_ = credential
		}

		artifact := chi.URLParam(r, "artifact")
		platform, filename, ok := cliArtifact(artifact)
		if !ok {
			http.NotFound(w, r)
			return
		}
		versions := discoverCLIVersions(cfg)
		release, ok := versions[platform]
		if !ok {
			http.NotFound(w, r)
			return
		}
		dir := strings.TrimSpace(cfg.CLI.BinaryDownload.Dir)
		if dir == "" {
			dir = filepath.Join(paths.DataDir(), "cli")
		}
		path := filepath.Join(dir, filename)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		file, err := os.Open(path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer func() { _ = file.Close() }()
		actual, err := hashOpenFile(file)
		if err != nil || actual != release.SHA256 {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodHead {
			if err := database.WriteAuditEventWithSource(r.Context(), "cli.update_started", "", getClientIP(r), "cli", map[string]any{"platform": platform, "served_version": release.Version}); err != nil {
				log.Printf("CLI download: could not record update audit event: %v", err)
			}
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
		w.Header().Set("ETag", fmt.Sprintf("\"%s\"", actual))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet {
			r.Header.Del("Range")
		} else if rangeValues := r.Header.Values("Range"); len(rangeValues) > 0 {
			rangeValue := strings.Join(rangeValues, ", ")
			rangeValue, valid := normalizeByteRangeSet(rangeValue, info.Size())
			if !valid {
				r.Header.Del("Range")
			} else {
				r.Header.Set("Range", rangeValue)
			}
		}
		if ifRangeValues := r.Header.Values("If-Range"); len(ifRangeValues) > 0 {
			ifRangeValue := strings.Join(ifRangeValues, ", ")
			if _, err := http.ParseTime(ifRangeValue); err == nil {
				r.Header.Del("Range")
				r.Header.Del("If-Range")
			} else if !validIfRangeValue(ifRangeValue) {
				r.Header.Del("Range")
			} else {
				r.Header.Set("If-Range", ifRangeValue)
			}
		}
		for _, field := range []string{"If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since"} {
			if values := r.Header.Values(field); len(values) > 1 {
				r.Header.Set(field, strings.Join(values, ", "))
			}
		}
		modifiedAt := info.ModTime()
		if modifiedAt.After(time.Now()) {
			modifiedAt = time.Now()
		}
		http.ServeContent(w, r, filename, modifiedAt, file)
	}
}

func validByteRangeSet(value string) bool {
	unit, ranges, ok := strings.Cut(strings.TrimSpace(value), "=")
	if !ok || !strings.EqualFold(unit, "bytes") || strings.TrimSpace(ranges) == "" {
		return false
	}
	for _, item := range strings.Split(ranges, ",") {
		item = strings.TrimSpace(item)
		first, last, ok := strings.Cut(item, "-")
		if !ok || (first == "" && last == "") || (!asciiDigits(first) && first != "") || (!asciiDigits(last) && last != "") {
			return false
		}
	}
	return true
}

func normalizeByteRangeSet(value string, size int64) (string, bool) {
	if !validByteRangeSet(value) || size < 0 {
		return "", false
	}
	_, ranges, _ := strings.Cut(strings.TrimSpace(value), "=")
	sizeText := strconv.FormatInt(size, 10)
	normalized := make([]string, 0, strings.Count(ranges, ",")+1)
	for _, item := range strings.Split(ranges, ",") {
		first, last, _ := strings.Cut(strings.TrimSpace(item), "-")
		if first != "" {
			first = normalizeDecimal(first)
		}
		if last != "" {
			last = normalizeDecimal(last)
		}
		if first != "" && last != "" && compareDecimal(last, first) < 0 {
			return "", false
		}
		if first == "" {
			if compareDecimal(last, "0") == 0 {
				first = sizeText
				last = ""
			} else if compareDecimal(last, sizeText) > 0 {
				last = sizeText
			}
		} else if compareDecimal(first, sizeText) >= 0 {
			first = sizeText
			if last != "" {
				last = sizeText
			}
		} else if last != "" && size > 0 {
			lastLimit := strconv.FormatInt(size-1, 10)
			if compareDecimal(last, lastLimit) > 0 {
				last = lastLimit
			}
		}
		if first == "" {
			normalized = append(normalized, "-"+last)
		} else {
			normalized = append(normalized, first+"-"+last)
		}
	}
	return "bytes=" + strings.Join(normalized, ","), true
}

func normalizeDecimal(value string) string {
	value = strings.TrimLeft(value, "0")
	if value == "" {
		return "0"
	}
	return value
}

func compareDecimal(left, right string) int {
	left, right = normalizeDecimal(left), normalizeDecimal(right)
	if len(left) < len(right) {
		return -1
	}
	if len(left) > len(right) {
		return 1
	}
	return strings.Compare(left, right)
}

func validIfRangeValue(value string) bool {
	value = strings.TrimSpace(value)
	entityTag := strings.TrimPrefix(value, "W/")
	if len(entityTag) >= 2 && entityTag[0] == '"' && entityTag[len(entityTag)-1] == '"' {
		for index := 1; index < len(entityTag)-1; index++ {
			if !validEntityTagCharacter(entityTag[index]) {
				return false
			}
		}
		return true
	}
	_, err := http.ParseTime(value)
	return err == nil
}

func asciiDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

func cliArtifact(name string) (platform, filename string, ok bool) {
	for _, candidate := range []string{"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64", "windows-amd64", "windows-arm64", "freebsd-amd64", "freebsd-arm64"} {
		filename = paths.ProjectName + "-cli-" + candidate
		if strings.HasPrefix(candidate, "windows-") {
			filename += ".exe"
		}
		if name == filename {
			return candidate, filename, true
		}
	}
	return "", "", false
}

func hashOpenFile(file *os.File) (string, error) {
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
