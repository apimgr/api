package geoip

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/health"
	maxminddb "github.com/oschwald/maxminddb-golang"
)

// GeoIPDB represents the set of loaded MMDB databases (ASN, country, city).
// Any subset may be nil when its database file is missing or failed to
// load - lookups gracefully degrade per database rather than failing
// outright (see IDEA.md "Failure mode for GeoIP").
type GeoIPDB struct {
	mu         sync.RWMutex
	asnDB      *maxminddb.Reader
	countryDB  *maxminddb.Reader
	cityIPv4DB *maxminddb.Reader
	cityIPv6DB *maxminddb.Reader
	loaded     bool
}

// DatabaseInfo describes which GeoIP datasets are loaded without exposing
// database records or filesystem paths.
type DatabaseInfo struct {
	Loaded   bool `json:"loaded"`
	ASN      bool `json:"asn"`
	Country  bool `json:"country"`
	CityIPv4 bool `json:"city_ipv4"`
	CityIPv6 bool `json:"city_ipv6"`
}

// GeoIPEntry represents the result of a GeoIP lookup for a single IP.
// Fields are populated only when the corresponding database is loaded and
// contains data for the queried address; unavailable fields are left at
// their zero value.
type GeoIPEntry struct {
	IP          string
	Country     string
	CountryCode string
	Region      string
	City        string
	Postcode    string
	State2      string
	Timezone    string
	Latitude    float64
	Longitude   float64
	ASN         uint32
	ASNOrg      string
}

// asnRecord maps the origin-asn MMDB record.
type asnRecord struct {
	ASN uint32 `maxminddb:"autonomous_system_number"`
	Org string `maxminddb:"autonomous_system_organization"`
}

// countryRecord maps the user-country MMDB's canonical nested ISO code.
type countryRecord struct {
	Country struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"country"`
}

func (r countryRecord) code() string {
	return r.Country.ISOCode
}

// cityRecord maps the dbip-city MMDB (IPv4/IPv6 split databases)
type cityRecord struct {
	City        string  `maxminddb:"city"`
	CountryCode string  `maxminddb:"country_code"`
	Latitude    float64 `maxminddb:"latitude"`
	Longitude   float64 `maxminddb:"longitude"`
	Postcode    string  `maxminddb:"postcode"`
	State1      string  `maxminddb:"state1"`
	State2      string  `maxminddb:"state2"`
	Timezone    string  `maxminddb:"timezone"`
}

// MMDB file names on disk match the canonical upstream release assets.
const (
	fileASN           = "origin-asn.mmdb"
	fileCountry       = "user-country.mmdb"
	fileCityIPv4      = "dbip-city-ipv4.mmdb"
	fileCityIPv6      = "dbip-city-ipv6.mmdb"
	lastUpdatedSuffix = ".last_updated"
)

const maxDatabaseAge = 21 * 24 * time.Hour

// dbFile describes one downloadable MMDB database
type dbFile struct {
	id           string
	name         string
	url          string
	databaseType string
	probeIP      string
}

// geoipFiles is the exact set of MMDB databases per AI.md PART 19. There is
// no separate WHOIS database - organization names come from the ASN
// database's autonomous_system_organization field, combined with the country
// database at query time.
var geoipFiles = []dbFile{
	{id: "asn", name: fileASN, url: "https://github.com/sapics/ip-location-db/releases/download/latest/origin-asn.mmdb", databaseType: "ASN (compat=GeoLite2-ASN)", probeIP: "8.8.8.8"},
	{id: "country", name: fileCountry, url: "https://github.com/sapics/ip-location-db/releases/download/latest/user-country.mmdb", databaseType: "Country (compat=GeoLite2-Country)", probeIP: "8.8.8.8"},
	{id: "city_ipv4", name: fileCityIPv4, url: "https://github.com/sapics/ip-location-db/releases/download/latest/dbip-city-ipv4.mmdb", databaseType: "city ipv4", probeIP: "8.8.8.8"},
	{id: "city_ipv6", name: fileCityIPv6, url: "https://github.com/sapics/ip-location-db/releases/download/latest/dbip-city-ipv6.mmdb", databaseType: "city ipv6", probeIP: "2001:4860:4860::8888"},
}

var geoipHTTPClient = &http.Client{Timeout: 90 * time.Second}

// ResolveDir returns the fixed PART 19 database directory.
func ResolveDir(_ config.GeoIPConfig, dataDir string) string {
	return geoipDir(dataDir)
}

var (
	db     *GeoIPDB
	dbOnce sync.Once
)

// GetGeoIPDatabase returns the singleton GeoIP database.
func GetGeoIPDatabase() *GeoIPDB {
	dbOnce.Do(func() {
		db = &GeoIPDB{}
	})
	return db
}

// geoipDir returns the directory holding the MMDB files, per AI.md PART 19
// config sample: {data_dir}/security/geoip
func geoipDir(dataDir string) string {
	return filepath.Join(dataDir, "security", "geoip")
}

// NeedsInitialDownload reports whether this installation has no successful
// full GeoIP database refresh recorded yet.
func NeedsInitialDownload(dataDir string) bool {
	dir := geoipDir(dataDir)
	for _, dataset := range geoipFiles {
		if _, err := os.Stat(filepath.Join(dir, dataset.name)); err != nil {
			return true
		}
		if _, err := os.Stat(datasetMarkerPath(dir, dataset)); err != nil {
			return true
		}
	}
	return false
}

// RegisterHealthChecks exposes the freshness of each required GeoIP dataset.
func RegisterHealthChecks(dataDir string) {
	dir := geoipDir(dataDir)
	for _, dataset := range geoipFiles {
		dataset := dataset
		health.Register("geoip_"+dataset.id, false, func() string {
			return databaseStatus(dir, dataset, time.Now().UTC())
		})
	}
}

func databaseStatus(dir string, dataset dbFile, now time.Time) string {
	info, err := os.Stat(filepath.Join(dir, dataset.name))
	if err != nil || info.Size() == 0 {
		return "degraded"
	}
	data, err := os.ReadFile(datasetMarkerPath(dir, dataset))
	if err != nil {
		return "degraded"
	}
	updated, err := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
	if err != nil || now.Sub(updated) > maxDatabaseAge || updated.After(now.Add(time.Minute)) {
		return "degraded"
	}
	return "ok"
}

// Load opens whatever MMDB databases are present on disk. Missing files are
// not an error - GeoIP is a risk signal only, and per IDEA.md the geo/
// network tools must keep returning IP-only results when databases are
// unavailable. All other tools are unaffected.
func (g *GeoIPDB) Load(dataDir string) error {
	return g.loadFrom(geoipDir(dataDir))
}

// LoadFromConfig opens the MMDB databases selected by the server.geoip
// config tree from the operator-configured directory. When GeoIP is disabled
// entirely every database is closed and the package degrades to IP-only
// results, exactly as it does when no database file exists.
func (g *GeoIPDB) LoadFromConfig(geo config.GeoIPConfig, dataDir string) error {
	if !geo.Enabled {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.closeLocked()
		g.loaded = false
		log.Println("GeoIP: disabled by configuration, lookups will return IP only")
		return nil
	}

	if invalid := ValidatePresets(geo); len(invalid) > 0 {
		log.Printf("GeoIP: presets with invalid ISO 3166-1 alpha-2 codes are ignored: %s", strings.Join(invalid, ", "))
	}

	return g.loadFrom(ResolveDir(geo, dataDir))
}

// loadFrom opens every enabled MMDB file found in dir, replacing whatever was
// previously open. Missing and disabled databases are skipped rather than
// treated as errors.
func (g *GeoIPDB) loadFrom(dir string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.closeLocked()

	if reader, ok := openIfExists(filepath.Join(dir, fileASN)); ok {
		g.asnDB = reader
	}
	if reader, ok := openIfExists(filepath.Join(dir, fileCountry)); ok {
		g.countryDB = reader
	}
	if reader, ok := openIfExists(filepath.Join(dir, fileCityIPv4)); ok {
		g.cityIPv4DB = reader
	}
	if reader, ok := openIfExists(filepath.Join(dir, fileCityIPv6)); ok {
		g.cityIPv6DB = reader
	}

	g.loaded = g.asnDB != nil || g.countryDB != nil || g.cityIPv4DB != nil || g.cityIPv6DB != nil

	if !g.loaded {
		log.Printf("GeoIP: no databases found in %s, geo/network tools will return IP only until downloaded", dir)
	}

	return nil
}

// HasCountryDB reports whether the country database is loaded. Country
// blocking is skipped (fail-open) whenever this is false.
func (g *GeoIPDB) HasCountryDB() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.countryDB != nil
}

// GetDatabaseInfo returns metadata only; MMDB contents and on-disk paths
// are never copied into the cache.
func (g *GeoIPDB) GetDatabaseInfo() DatabaseInfo {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return DatabaseInfo{
		Loaded:   g.loaded,
		ASN:      g.asnDB != nil,
		Country:  g.countryDB != nil,
		CityIPv4: g.cityIPv4DB != nil,
		CityIPv6: g.cityIPv6DB != nil,
	}
}

// openIfExists opens an MMDB file, logging and returning ok=false on any
// failure (missing file, corrupt file) so that other databases can still
// load.
func openIfExists(path string) (*maxminddb.Reader, bool) {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil, false
	}

	reader, err := maxminddb.Open(path)
	if err != nil {
		log.Printf("GeoIP: failed to open %s: %v", path, err)
		return nil, false
	}

	return reader, true
}

// closeLocked closes any previously opened databases. Caller must hold g.mu.
func (g *GeoIPDB) closeLocked() {
	for _, reader := range []*maxminddb.Reader{g.asnDB, g.countryDB, g.cityIPv4DB, g.cityIPv6DB} {
		if reader != nil {
			_ = reader.Close()
		}
	}
	g.asnDB = nil
	g.countryDB = nil
	g.cityIPv4DB = nil
	g.cityIPv6DB = nil
}

// Lookup performs a GeoIP lookup for an IP address, joining ASN, country,
// and city data where available. Per AI.md PART 19 (GeoIP is a risk signal,
// never the sole access gate) and IDEA.md's graceful-degradation failure
// mode, a missing or partially loaded database never fails the lookup -
// the entry is simply left with fewer populated fields, falling back to
// IP-only when no database is available at all.
func (g *GeoIPDB) Lookup(ip string) (*GeoIPEntry, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	parsedIP := net.ParseIP(ip)
	if parsedIP == nil {
		return nil, fmt.Errorf("invalid IP address: %s", ip)
	}

	entry := &GeoIPEntry{IP: parsedIP.String()}

	if g.asnDB != nil {
		var rec asnRecord
		if err := g.asnDB.Lookup(parsedIP, &rec); err == nil {
			entry.ASN = rec.ASN
			entry.ASNOrg = rec.Org
		}
	}

	if g.countryDB != nil {
		var rec countryRecord
		if err := g.countryDB.Lookup(parsedIP, &rec); err == nil && rec.code() != "" {
			entry.CountryCode = rec.code()
			entry.Country = rec.code()
		}
	}

	cityDB := g.cityIPv6DB
	if parsedIP.To4() != nil {
		cityDB = g.cityIPv4DB
	}
	if cityDB != nil {
		var rec cityRecord
		if err := cityDB.Lookup(parsedIP, &rec); err == nil {
			entry.City = rec.City
			entry.Region = rec.State1
			entry.State2 = rec.State2
			entry.Postcode = rec.Postcode
			entry.Timezone = rec.Timezone
			entry.Latitude = rec.Latitude
			entry.Longitude = rec.Longitude
			if entry.CountryCode == "" {
				entry.CountryCode = rec.CountryCode
				entry.Country = rec.CountryCode
			}
		}
	}

	return entry, nil
}

// Download fetches the latest MMDB databases from the ip-location-db CDN
// (per AI.md PART 19) into {data_dir}/security/geoip/ and reloads them.
// Each file is downloaded independently - a failure on one database logs
// a warning and continues with the rest, preserving graceful degradation.
func Download(dataDir string) error {
	return downloadInto(geoipDir(dataDir))
}

// DownloadFromConfig fetches only the databases enabled by the server.geoip
// config tree into the operator-configured directory. It is a no-op when
// GeoIP is disabled, so the scheduler's weekly refresh task never downloads
// data the operator turned off.
func DownloadFromConfig(geo config.GeoIPConfig, dataDir string) error {
	if !geo.Enabled {
		log.Println("GeoIP: disabled by configuration, skipping database download")
		return nil
	}

	return downloadInto(ResolveDir(geo, dataDir))
}

// downloadInto fetches every enabled MMDB file into dir and reloads the
// singleton from it. Each file is downloaded independently - a failure on one
// database logs a warning and continues with the rest, preserving graceful
// degradation.
func downloadInto(dir string) error {
	defer health.Refresh()
	log.Println("GeoIP: Downloading latest databases...")

	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create geoip directory: %w", err)
	}

	var firstErr error
	downloaded := 0
	selected := 0

	for _, f := range geoipFiles {
		selected++
		if err := cleanupGeoIPStaging(dir, f); err != nil {
			log.Printf("GeoIP: failed to recover %s staging files: %v", f.name, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}

		if err := downloadWithRecovery(f, dir); err != nil {
			log.Printf("GeoIP: failed to download %s: %v", f.name, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		downloaded++
	}

	log.Printf("GeoIP: Downloaded %d/%d databases", downloaded, selected)

	if err := GetGeoIPDatabase().loadFrom(dir); err != nil {
		return err
	}

	if downloaded != selected {
		if firstErr != nil {
			return fmt.Errorf("downloaded %d of %d GeoIP databases: %w", downloaded, selected, firstErr)
		}
		return fmt.Errorf("downloaded %d of %d GeoIP databases", downloaded, selected)
	}
	return nil
}

func datasetMarkerPath(dir string, dataset dbFile) string {
	return filepath.Join(dir, dataset.id+lastUpdatedSuffix)
}

func stageDatasetMarker(dir string, dataset dbFile, updated time.Time) (path string, retErr error) {
	tmp, err := os.CreateTemp(dir, "."+dataset.id+"-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create freshness marker: %w", err)
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("secure freshness marker: %w", err)
	}
	if _, err := io.WriteString(tmp, updated.UTC().Format(time.RFC3339)+"\n"); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("write freshness marker: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("sync freshness marker: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("close freshness marker: %w", err)
	}
	return tmpPath, nil
}

func replaceDatasetAndMarker(candidate, target, markerCandidate, marker string) error {
	markerData, err := os.ReadFile(markerCandidate)
	if err != nil {
		return fmt.Errorf("read staged freshness marker: %w", err)
	}
	markerHash := sha256.Sum256(markerData)
	markerHashText := hex.EncodeToString(markerHash[:])
	backup, err := os.CreateTemp(filepath.Dir(target), ".geoip-rollback-"+filepath.Base(target)+"-"+markerHashText+"-*.tmp")
	if err != nil {
		return fmt.Errorf("create database rollback link: %w", err)
	}
	backupPath := backup.Name()
	if err := backup.Close(); err != nil {
		_ = os.Remove(backupPath)
		return fmt.Errorf("close database rollback link: %w", err)
	}
	if err := os.Remove(backupPath); err != nil {
		return fmt.Errorf("prepare database rollback link: %w", err)
	}
	hasBackup := false
	if err := os.Link(target, backupPath); err == nil {
		hasBackup = true
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("preserve previous database: %w", err)
	}
	cleanupBackup := func() { _ = os.Remove(backupPath) }
	if err := replaceFileAtomically(candidate, target); err != nil {
		cleanupBackup()
		return fmt.Errorf("replace database: %w", err)
	}
	if err := replaceFileAtomically(markerCandidate, marker); err != nil {
		var rollbackErr error
		if hasBackup {
			rollbackErr = os.Rename(backupPath, target)
		} else {
			rollbackErr = os.Remove(target)
		}
		cleanupBackup()
		return errors.Join(fmt.Errorf("replace freshness marker: %w", err), rollbackErr)
	}
	cleanupBackup()
	return nil
}

func cleanupGeoIPStaging(dir string, dataset dbFile) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	rollbackPrefix := ".geoip-rollback-" + dataset.name + "-"
	markerPrefix := "." + dataset.id + "-"
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".tmp") {
			continue
		}
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if strings.HasPrefix(name, rollbackPrefix) {
			parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(name, rollbackPrefix), ".tmp"), "-")
			if len(parts) != 2 || len(parts[0]) != 64 || !isGeoIPTempRandomPart(parts[1]) {
				continue
			}
			markerData, markerErr := os.ReadFile(datasetMarkerPath(dir, dataset))
			markerHash := sha256.Sum256(markerData)
			if markerErr == nil && hex.EncodeToString(markerHash[:]) == parts[0] {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					return err
				}
			} else if err := os.Rename(path, filepath.Join(dir, dataset.name)); err != nil && !os.IsNotExist(err) {
				return err
			}
			continue
		}
		if (strings.HasPrefix(name, ".geoip-") && isGeoIPTempRandomPart(strings.TrimSuffix(strings.TrimPrefix(name, ".geoip-"), ".tmp"))) ||
			(strings.HasPrefix(name, markerPrefix) && isGeoIPTempRandomPart(strings.TrimSuffix(strings.TrimPrefix(name, markerPrefix), ".tmp"))) {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}

func isGeoIPTempRandomPart(value string) bool {
	if len(value) < 9 || len(value) > 10 {
		return false
	}
	for _, char := range value {
		if char >= '0' && char <= '9' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' {
			continue
		}
		return false
	}
	return true
}

func downloadWithRecovery(file dbFile, dir string) error {
	target := filepath.Join(dir, file.name)
	tmpPath, err := fetchGeoIPCandidate(file, target)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmpPath) }()
	markerCandidate, err := stageDatasetMarker(dir, file, time.Now().UTC())
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(markerCandidate) }()
	return replaceDatasetAndMarker(tmpPath, target, markerCandidate, datasetMarkerPath(dir, file))
}

func fetchGeoIPCandidate(dataset dbFile, target string) (string, error) {
	response, err := geoipHTTPClient.Get(dataset.url)
	if err != nil {
		return "", fmt.Errorf("download failed: %w", err)
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			log.Printf("GeoIP: failed to close download response: %v", err)
		}
	}()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download failed with status: %d", response.StatusCode)
	}

	file, err := os.CreateTemp(filepath.Dir(target), ".geoip-*.tmp")
	if err != nil {
		return "", fmt.Errorf("failed to create temporary file: %w", err)
	}
	tmpPath := file.Name()
	keepCandidate := false
	defer func() {
		if !keepCandidate {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := file.Chmod(0600); err != nil {
		_ = file.Close()
		return "", fmt.Errorf("failed to set temporary file permissions: %w", err)
	}
	written, copyErr := io.Copy(file, response.Body)
	closeErr := file.Close()
	if copyErr != nil {
		return "", fmt.Errorf("failed to write downloaded database: %w", copyErr)
	}
	if closeErr != nil {
		return "", fmt.Errorf("failed to close downloaded database: %w", closeErr)
	}
	if written == 0 {
		return "", errors.New("downloaded database is empty")
	}
	if err := validateMMDB(tmpPath, dataset); err != nil {
		return "", fmt.Errorf("downloaded database is invalid: %w", err)
	}
	keepCandidate = true
	return tmpPath, nil
}

func validateMMDB(path string, dataset dbFile) error {
	reader, err := maxminddb.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	metadata := reader.Metadata
	if metadata.DatabaseType != dataset.databaseType {
		return fmt.Errorf("MMDB database_type is %q, expected %q", metadata.DatabaseType, dataset.databaseType)
	}
	if metadata.IPVersion != 4 && metadata.IPVersion != 6 {
		return fmt.Errorf("MMDB ip_version %d is invalid", metadata.IPVersion)
	}
	if metadata.RecordSize != 24 && metadata.RecordSize != 28 && metadata.RecordSize != 32 {
		return fmt.Errorf("MMDB record_size %d is invalid", metadata.RecordSize)
	}
	if metadata.BinaryFormatMajorVersion != 2 || metadata.BuildEpoch == 0 || time.Unix(int64(metadata.BuildEpoch), 0).After(time.Now().Add(24*time.Hour)) {
		return errors.New("MMDB format version or build_epoch is invalid")
	}
	if metadata.NodeCount == 0 {
		return errors.New("MMDB node_count is empty")
	}
	probeIP := net.ParseIP(dataset.probeIP)
	if probeIP == nil {
		return fmt.Errorf("invalid MMDB validation address %q", dataset.probeIP)
	}
	var record map[string]interface{}
	_, found, err := reader.LookupNetwork(probeIP, &record)
	if err != nil {
		return fmt.Errorf("MMDB lookup for %s failed: %w", dataset.probeIP, err)
	}
	if !found {
		return fmt.Errorf("MMDB has no record for validation address %s", dataset.probeIP)
	}
	return nil
}

// IsCountryBlocked checks if a country code is in the block list
func IsCountryBlocked(countryCode string, blocklist []string) bool {
	return containsCountry(blocklist, countryCode)
}

// containsCountry reports whether list holds countryCode, comparing
// case-insensitively with surrounding whitespace trimmed on both sides. An
// empty country code never matches.
func containsCountry(list []string, countryCode string) bool {
	normalized := strings.ToUpper(strings.TrimSpace(countryCode))
	if normalized == "" {
		return false
	}

	for _, candidate := range list {
		if strings.ToUpper(strings.TrimSpace(candidate)) == normalized {
			return true
		}
	}

	return false
}
