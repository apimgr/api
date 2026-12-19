package scheduler

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/securitydata"
)

func TestUpdateBlocklistSourceWritesIndependentFreshnessMarker(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("203.0.113.7\n"))
	}))
	defer server.Close()
	previousClient := http.DefaultClient
	http.DefaultClient = server.Client()
	t.Cleanup(func() { http.DefaultClient = previousClient })

	directory := t.TempDir()
	source := config.BlocklistSource{ID: "test_list", Type: "ip", URL: server.URL}
	if err := updateBlocklistSource(source, &config.ServerConfig{}, directory); err != nil {
		t.Fatalf("updateBlocklistSource() error = %v", err)
	}
	contents, err := os.ReadFile(filepath.Join(directory, "test_list.txt"))
	if err != nil {
		t.Fatalf("read blocklist: %v", err)
	}
	if string(contents) != "203.0.113.7/32\n" {
		t.Fatalf("blocklist contents = %q", contents)
	}
	marker, err := os.ReadFile(filepath.Join(directory, "test_list.last_updated"))
	if err != nil {
		t.Fatalf("read source freshness marker: %v", err)
	}
	if _, err := time.Parse(time.RFC3339, strings.TrimSpace(string(marker))); err != nil {
		t.Fatalf("source freshness marker is not UTC RFC 3339: %q (%v)", marker, err)
	}
	if _, err := os.Stat(filepath.Join(directory, ".last_updated")); !os.IsNotExist(err) {
		t.Fatalf("shared freshness marker stat error = %v, want not-exist", err)
	}
}

func TestUpdateBlocklistSourceFailurePreservesFileAndMarker(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not-an-ip\n"))
	}))
	defer server.Close()
	previousClient := http.DefaultClient
	http.DefaultClient = server.Client()
	t.Cleanup(func() { http.DefaultClient = previousClient })

	directory := t.TempDir()
	oldData := []byte("198.51.100.9\n")
	oldMarker := []byte("2026-12-18T10:00:00Z\n")
	if err := os.WriteFile(filepath.Join(directory, "test_list.txt"), oldData, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "test_list.last_updated"), oldMarker, 0o644); err != nil {
		t.Fatal(err)
	}
	source := config.BlocklistSource{ID: "test_list", Type: "ip", URL: server.URL}
	if err := updateBlocklistSource(source, &config.ServerConfig{}, directory); err == nil {
		t.Fatal("updateBlocklistSource() succeeded with no valid entries")
	}
	gotData, err := os.ReadFile(filepath.Join(directory, "test_list.txt"))
	if err != nil {
		t.Fatal(err)
	}
	gotMarker, err := os.ReadFile(filepath.Join(directory, "test_list.last_updated"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotData) != string(oldData) || string(gotMarker) != string(oldMarker) {
		t.Fatalf("failed update changed stored source: data=%q marker=%q", gotData, gotMarker)
	}
}

func TestCleanupBlocklistStagingRemovesOnlyExactTemporaryFiles(t *testing.T) {
	directory := t.TempDir()
	staged, err := os.CreateTemp(directory, ".blocklist-test_list-*.tmp")
	if err != nil {
		t.Fatal(err)
	}
	stagedPath := staged.Name()
	if err := staged.Close(); err != nil {
		t.Fatal(err)
	}
	otherSource, err := os.CreateTemp(directory, ".blocklist-other-*.tmp")
	if err != nil {
		t.Fatal(err)
	}
	otherPath := otherSource.Name()
	if err := otherSource.Close(); err != nil {
		t.Fatal(err)
	}
	operatorFile := filepath.Join(directory, ".blocklist-test_list-owned.tmp")
	if err := os.WriteFile(operatorFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	numericOperatorFile := filepath.Join(directory, ".blocklist-test_list-00000000.tmp")
	if err := os.WriteFile(numericOperatorFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := cleanupBlocklistStaging(directory, "test_list"); err != nil {
		t.Fatalf("cleanupBlocklistStaging() error = %v", err)
	}
	for _, path := range []string{stagedPath} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("staging path %q stat error = %v, want not-exist", path, err)
		}
	}
	for _, path := range []string{otherPath, operatorFile, numericOperatorFile} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("unowned path %q was removed: %v", path, err)
		}
	}
}

func TestIsTempRandomPartMatchesGoTempSuffix(t *testing.T) {
	for _, test := range []struct {
		value string
		want  bool
	}{
		{value: "", want: false},
		{value: "0", want: true},
		{value: "1", want: true},
		{value: "12345678", want: true},
		{value: "123456789", want: true},
		{value: "1234567890", want: true},
		{value: "4294967295", want: true},
		{value: "4294967296", want: false},
		{value: "12345678901", want: false},
		{value: "00000000", want: false},
		{value: "1234567!", want: false},
		{value: "operator", want: false},
		{value: "abcdefgh", want: false},
	} {
		if got := isTempRandomPart(test.value); got != test.want {
			t.Errorf("isTempRandomPart(%q) = %v, want %v", test.value, got, test.want)
		}
	}
}

func TestReplaceBlocklistAndMarkerRollsBackDataOnMarkerFailure(t *testing.T) {
	directory := t.TempDir()
	target := filepath.Join(directory, "test_list.txt")
	oldData := []byte("198.51.100.9\n")
	if err := os.WriteFile(target, oldData, 0o644); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(directory, ".candidate.tmp")
	if err := os.WriteFile(candidate, []byte("203.0.113.7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	markerCandidate := filepath.Join(directory, ".marker.tmp")
	if err := os.WriteFile(markerCandidate, []byte("2026-12-18T11:00:00Z\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(directory, "test_list.last_updated")
	if err := os.Mkdir(marker, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := replaceDataAndMarker(candidate, target, markerCandidate, marker, ".blocklist-test_list-rollback-"); err == nil {
		t.Fatal("replaceBlocklistAndMarker() succeeded with a directory at the marker path")
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(oldData) {
		t.Fatalf("failed marker replacement left data %q, want %q", got, oldData)
	}
}

func TestCleanupBlocklistRollbackUsesMarkerCommitState(t *testing.T) {
	for _, committed := range []bool{false, true} {
		name := "uncommitted"
		if committed {
			name = "committed"
		}
		t.Run(name, func(t *testing.T) {
			directory := t.TempDir()
			target := filepath.Join(directory, "test_list.txt")
			oldData := []byte("198.51.100.9/32\n")
			newData := []byte("203.0.113.7/32\n")
			oldMarker := []byte("2026-12-18T10:00:00Z\n")
			newMarker := []byte("2026-12-18T11:00:00Z\n")
			marker := oldMarker
			if committed {
				marker = newMarker
			}
			if err := os.WriteFile(target, newData, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, "test_list.last_updated"), marker, 0o644); err != nil {
				t.Fatal(err)
			}
			markerHash := sha256.Sum256(newMarker)
			backup := filepath.Join(directory, ".blocklist-test_list-rollback-"+hex.EncodeToString(markerHash[:])+"-1234567890.tmp")
			if err := os.WriteFile(backup, oldData, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := cleanupBlocklistStaging(directory, "test_list"); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			want := oldData
			if committed {
				want = newData
			}
			if string(got) != string(want) {
				t.Fatalf("recovered data = %q, want %q", got, want)
			}
			if _, err := os.Lstat(backup); !os.IsNotExist(err) {
				t.Fatalf("rollback file stat error = %v, want not-exist", err)
			}
		})
	}
}

func TestCleanupNVDStagingUsesMarkerCommitState(t *testing.T) {
	for _, committed := range []bool{false, true} {
		name := "uncommitted"
		if committed {
			name = "committed"
		}
		t.Run(name, func(t *testing.T) {
			directory := t.TempDir()
			oldData := []byte("previous-nvd-data")
			newData := []byte("new-nvd-data")
			oldMarker := []byte("2026-12-18T10:00:00Z\n")
			newMarker := []byte("2026-12-18T11:00:00Z\n")
			marker := oldMarker
			if committed {
				marker = newMarker
			}
			if err := os.WriteFile(filepath.Join(directory, "nvd.json"), newData, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, ".last_updated"), marker, 0o644); err != nil {
				t.Fatal(err)
			}
			markerHash := sha256.Sum256(newMarker)
			backup := filepath.Join(directory, ".nvd-rollback-"+hex.EncodeToString(markerHash[:])+"-1234567890.tmp")
			if err := os.WriteFile(backup, oldData, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := cleanupNVDStaging(directory); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(directory, "nvd.json"))
			if err != nil {
				t.Fatal(err)
			}
			want := oldData
			if committed {
				want = newData
			}
			if string(got) != string(want) {
				t.Fatalf("recovered data = %q, want %q", got, want)
			}
			if _, err := os.Lstat(backup); !os.IsNotExist(err) {
				t.Fatalf("rollback file stat error = %v, want not-exist", err)
			}
		})
	}
}

func TestCleanupTrivyStagingRemovesOnlyExactTemporaryDirectories(t *testing.T) {
	parent := t.TempDir()
	staged, err := os.MkdirTemp(parent, ".trivy-stage-*.tmp")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, "partial"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	operatorDir := filepath.Join(parent, ".trivy-stage-operator.tmp")
	if err := os.Mkdir(operatorDir, 0o700); err != nil {
		t.Fatal(err)
	}
	numericOperatorDir := filepath.Join(parent, ".trivy-stage-00000000.tmp")
	if err := os.Mkdir(numericOperatorDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stageLikeFile := filepath.Join(parent, ".trivy-stage-abcdef.tmp")
	if err := os.WriteFile(stageLikeFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := cleanupTrivyStaging(parent); err != nil {
		t.Fatalf("cleanupTrivyStaging() error = %v", err)
	}
	if _, err := os.Lstat(staged); !os.IsNotExist(err) {
		t.Errorf("staging directory stat error = %v, want not-exist", err)
	}
	for _, path := range []string{operatorDir, numericOperatorDir, stageLikeFile} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("unowned path %q was removed: %v", path, err)
		}
	}
}

func TestRecoverTrivyDirectoryRestoresPreviousDirectory(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, "trivy")
	backup := filepath.Join(parent, ".trivy-old-1797637178")
	if err := os.Mkdir(backup, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backup, "trivy.db"), []byte("last-good"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := securitydata.RecoverTrivyDirectory(target); err != nil {
		t.Fatalf("RecoverTrivyDirectory() error = %v", err)
	}
	data, err := os.ReadFile(filepath.Join(target, "trivy.db"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "last-good" {
		t.Fatalf("recovered Trivy database = %q", data)
	}
	if _, err := os.Lstat(backup); !os.IsNotExist(err) {
		t.Fatalf("backup path stat error = %v, want not-exist", err)
	}
}
