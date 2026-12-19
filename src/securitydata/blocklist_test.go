package securitydata

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/api/src/config"
)

func TestParseBlocklistFiltersUnsafeIPAndInvalidLines(t *testing.T) {
	input := strings.NewReader("# comment\n203.0.113.4\n10.0.0.0/8\ninvalid\n198.51.100.0/24; note\n")
	entries, parsed, skipped, err := ParseBlocklist("test", "ip", input, []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")})
	if err != nil {
		t.Fatal(err)
	}
	if skipped != 3 {
		t.Fatalf("skipped=%d, want 3", skipped)
	}
	if len(entries) != 1 || entries[0] != "198.51.100.0/24" {
		t.Fatalf("entries=%v", entries)
	}
	if len(parsed.IPs) != 1 {
		t.Fatalf("parsed IPs=%v", parsed.IPs)
	}
}

func TestParseBlocklistDomainPublicSuffixAndWildcardMatching(t *testing.T) {
	_, parsed, skipped, err := ParseBlocklist("domains", "domain", strings.NewReader("example.com\n*.example.net\n*.co.uk\nBÜCHER.example\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if skipped != 1 {
		t.Fatalf("skipped=%d, want 1", skipped)
	}
	manager := &BlocklistManager{lists: map[string]Blocklist{"domains": parsed}, loadedAt: map[string]time.Time{}}
	for host, want := range map[string]bool{"example.com": true, "sub.example.net": true, "example.net": false, "other.co.uk": false, "xn--bcher-kva.example": true} {
		_, got := manager.MatchesDomain(host)
		if got != want {
			t.Errorf("MatchesDomain(%q)=%t want %t", host, got, want)
		}
	}
}

func TestBlocklistStatusFreshness(t *testing.T) {
	now := time.Now().UTC()
	manager := &BlocklistManager{loadedAt: map[string]time.Time{"fresh": now.Add(-time.Hour), "stale": now.Add(-73 * time.Hour)}}
	if got := manager.Status("fresh", now); got != "ok" {
		t.Fatalf("fresh status=%q", got)
	}
	if got := manager.Status("stale", now); got != "degraded" {
		t.Fatalf("stale status=%q", got)
	}
	if got := manager.Status("missing", now); got != "degraded" {
		t.Fatalf("missing status=%q, want degraded for fail-open blocklists", got)
	}
}

func TestReloadUsesEachBlocklistFreshnessMarker(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	root := t.TempDir()
	directory := filepath.Join(root, "blocklists")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	for id, marker := range map[string]time.Time{
		"fresh": now.Add(-time.Hour),
		"stale": now.Add(-73 * time.Hour),
	} {
		if err := os.WriteFile(filepath.Join(directory, id+".txt"), []byte("198.51.100.9\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, id+".last_updated"), []byte(marker.Format(time.RFC3339)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	freshEnabled, staleEnabled := true, true
	cfg := &config.ServerConfig{
		Data: map[string]interface{}{"security_dir": root},
		Server: config.ServerSettings{
			Security: config.ServerSecurityConfig{
				Blocklists: config.BlocklistsConfig{Enabled: true, ExtraSources: []config.BlocklistSource{
					{ID: "fresh", Type: "ip", Enabled: &freshEnabled},
					{ID: "stale", Type: "ip", Enabled: &staleEnabled},
				}},
			},
		},
	}
	manager := &BlocklistManager{}
	manager.Reload(cfg, now)
	if got := manager.Status("fresh", now); got != "ok" {
		t.Fatalf("fresh source status=%q, want ok", got)
	}
	if got := manager.Status("stale", now); got != "degraded" {
		t.Fatalf("stale source status=%q, want degraded", got)
	}
	if _, ok := manager.MatchesIP(netip.MustParseAddr("198.51.100.9")); !ok {
		t.Fatal("last-known-good entries should remain loaded for fresh and stale sources")
	}
}

func TestBlocklistCacheSnapshotIsSortedAndDetached(t *testing.T) {
	manager := &BlocklistManager{lists: map[string]Blocklist{
		"z-list": {ID: "z-list", Type: "ip", IPs: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}},
		"a-list": {ID: "a-list", Type: "domain", Domains: []domainPattern{{name: "example.test", wildcard: true}}},
	}}
	snapshot := manager.CacheSnapshot()
	if len(snapshot) != 2 || snapshot[0].ID != "a-list" || snapshot[1].ID != "z-list" {
		t.Fatalf("snapshot order/content = %#v", snapshot)
	}
	snapshot[1].IPs[0] = "changed"
	if got := manager.CacheSnapshot()[1].IPs[0]; got != "192.0.2.0/24" {
		t.Fatalf("snapshot mutation changed manager data: %q", got)
	}
}
