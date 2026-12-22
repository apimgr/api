package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/apimgr/api/src/common/i18n"
	"github.com/apimgr/api/src/tor"
)

// isLoopbackPeer reports whether r's true (pre-proxy-header-rewrite) TCP
// peer is 127.0.0.1 or ::1. Per AI.md PART 31.1, the /server/tor/* control
// channel is loopback-gated using the same "trusted" address concept as
// PART 12's trusted proxies, but narrower: only the literal loopback
// addresses qualify, never a private/RFC1918 range.
func isLoopbackPeer(r *http.Request) bool {
	addr := originalPeerAddr(r)
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// loopbackOnlyMiddleware rejects any request whose true TCP peer is not
// loopback with a 404 (never 403 - the endpoint must not be discoverable
// from a non-loopback caller, per AI.md PART 31.1).
func loopbackOnlyMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackPeer(r) {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func torControlMiddleware(token string) func(http.Handler) http.Handler {
	expected := sha256.Sum256([]byte(token))
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !isLoopbackPeer(r) {
				http.NotFound(w, r)
				return
			}
			provided := ""
			if authorization, ok := singleAuthorizationValue(r); ok && strings.HasPrefix(authorization, "Bearer ") {
				provided = strings.TrimPrefix(authorization, "Bearer ")
			}
			actual := sha256.Sum256([]byte(provided))
			if token == "" || subtle.ConstantTimeCompare(actual[:], expected[:]) != 1 {
				http.NotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// torStatusHandler implements GET /server/tor/status (INTERNAL, loopback
// only). It reports the live state of the process-wide Tor Manager.
func torStatusHandler(w http.ResponseWriter, r *http.Request) {
	m := tor.Get()
	if m == nil {
		writeEnvelopeOK(w, http.StatusOK, responseObject(responseField("running", false), responseField("version", ""), responseField("bootstrap_percent", 0), responseField("circuit_established", false), responseField("vanity", map[string]string{"state": "idle"})))
		return
	}

	running := m.Running()
	vanityStatus := m.VanityStatus()
	vanity := map[string]interface{}{"state": vanityStatus.State}
	if vanityStatus.State != "idle" || len(vanityStatus.Candidates) > 0 {
		vanity["prefix"] = vanityStatus.Prefix
		vanity["workers"] = vanityStatus.Workers
		vanity["attempts"] = vanityStatus.Attempts
		vanity["rate"] = vanityStatus.Rate
		vanity["elapsed_seconds"] = vanityStatus.ElapsedSeconds
		vanity["candidates"] = vanityStatus.Candidates
	}
	data := map[string]interface{}{
		"running":             running,
		"version":             "",
		"bootstrap_percent":   0,
		"circuit_established": false,
		"vanity":              vanity,
	}
	if address := m.OnionAddress(); address != "" {
		data["onion_address"] = address
	}
	if running {
		pid, version, bootstrapPercent, circuitEstablished := m.StatusDetails()
		if pid > 0 {
			data["pid"] = pid
		}
		data["version"] = version
		data["bootstrap_percent"] = bootstrapPercent
		data["circuit_established"] = circuitEstablished
	}
	writeEnvelopeOK(w, http.StatusOK, responseFieldsFromMap(data, "running", "pid", "version", "onion_address", "bootstrap_percent", "circuit_established", "vanity"))
}

// torValidateHandler implements POST /server/tor/validate (INTERNAL,
// loopback only). It sanity-checks the live Manager's configuration and,
// if running, its control-port connectivity.
func torValidateHandler(w http.ResponseWriter, r *http.Request) {
	m := tor.Get()
	if m == nil {
		writeLocalizedAPIError(w, r, http.StatusServiceUnavailable, "TOR_NOT_CONFIGURED")
		return
	}

	var issues []string
	cfg := m.ConfigSnapshot()
	if cfg.VirtualPort < 1 || cfg.VirtualPort > 65535 {
		issues = append(issues, i18n.Translate(i18n.LangFromRequest(r), "tor.validation.virtual_port_range"))
	}
	if m.Running() {
		if err := m.Ping(); err != nil {
			issues = append(issues, i18n.Translate(i18n.LangFromRequest(r), "tor.validation.control_unresponsive"))
		}
	}

	validationErrors := make([]map[string]string, 0, len(issues))
	for _, message := range issues {
		validationErrors = append(validationErrors, map[string]string{"field": "tor", "message": message})
	}
	writeEnvelopeOK(w, http.StatusOK, responseObject(responseField("valid", len(validationErrors) == 0), responseField("errors", validationErrors)))
}

// torRestartHandler implements POST /server/tor/restart (INTERNAL,
// loopback only).
func torRestartHandler(w http.ResponseWriter, r *http.Request) {
	m := tor.Get()
	if m == nil {
		writeLocalizedAPIError(w, r, http.StatusServiceUnavailable, "TOR_NOT_CONFIGURED")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	if err := m.Restart(ctx); err != nil {
		writeLocalizedAPIError(w, r, http.StatusInternalServerError, "TOR_RESTART_FAILED")
		return
	}

	writeEnvelopeOK(w, http.StatusOK, responseObject(responseField("restarted", true), responseField("onion_address", m.OnionAddress())))
}

// torRegenerateHandler implements POST /server/tor/regenerate (INTERNAL,
// loopback only).
func torRegenerateHandler(w http.ResponseWriter, r *http.Request) {
	m := tor.Get()
	if m == nil {
		writeLocalizedAPIError(w, r, http.StatusServiceUnavailable, "TOR_NOT_CONFIGURED")
		return
	}
	var req struct {
		Confirm bool `json:"confirm"`
	}
	if err := decodeTorRequest(w, r, &req); err != nil || !req.Confirm {
		writeLocalizedAPIError(w, r, http.StatusBadRequest, "VALIDATION_FAILED")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	previous := m.OnionAddress()
	address, err := m.RegenerateAddress(ctx)
	if err != nil {
		writeLocalizedAPIError(w, r, http.StatusInternalServerError, "TOR_REGENERATE_FAILED")
		return
	}

	writeEnvelopeOK(w, http.StatusOK, responseObject(responseField("onion_address", address), responseField("previous_address", previous)))
}

func decodeTorRequest(w http.ResponseWriter, r *http.Request, dst any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("request body must contain exactly one JSON value")
	}
	return nil
}

// torVanityStartRequest is the POST /server/tor/vanity/start body.
type torVanityStartRequest struct {
	Prefix  string `json:"prefix"`
	Workers *int   `json:"workers,omitempty"`
}

// torVanityStartHandler starts a background search. Candidate key material
// stays in the server's private data directory.
func torVanityStartHandler(w http.ResponseWriter, r *http.Request) {
	m := tor.Get()
	if m == nil {
		writeLocalizedAPIError(w, r, http.StatusServiceUnavailable, "TOR_NOT_CONFIGURED")
		return
	}

	var req torVanityStartRequest
	if err := decodeTorRequest(w, r, &req); err != nil {
		writeLocalizedAPIError(w, r, http.StatusBadRequest, "VALIDATION_FAILED")
		return
	}

	workers := 0
	if req.Workers != nil {
		workers = *req.Workers
		if workers == 0 {
			writeLocalizedAPIError(w, r, http.StatusBadRequest, "VALIDATION_FAILED")
			return
		}
	}
	if err := m.StartVanitySearch(req.Prefix, workers); err != nil {
		var running *tor.VanitySearchRunningError
		if errors.As(err, &running) {
			writeEnvelopeError(w, http.StatusConflict, "CONFLICT", err.Error(), responseObject(responseField("prefix", running.Prefix)))
			return
		}
		field := "workers"
		if tor.ValidateVanityPrefix(req.Prefix) != nil {
			field = "prefix"
		}
		writeEnvelopeError(w, http.StatusBadRequest, "VALIDATION_FAILED", err.Error(), responseObject(responseField("field", field)))
		return
	}
	status := m.VanityStatus()
	writeEnvelopeOK(w, http.StatusAccepted, responseObject(responseField("state", status.State), responseField("prefix", status.Prefix), responseField("workers", status.Workers)))
}

func torVanityStopHandler(w http.ResponseWriter, r *http.Request) {
	m := tor.Get()
	if m == nil {
		writeLocalizedAPIError(w, r, http.StatusServiceUnavailable, "TOR_NOT_CONFIGURED")
		return
	}
	stopped := m.StopVanity()
	status := m.VanityStatus()
	writeEnvelopeOK(w, http.StatusOK, responseObject(responseField("stopped", stopped), responseField("candidates", status.Candidates)))
}

// torVanityApplyHandler implements POST /server/tor/vanity/apply (INTERNAL,
// loopback only). It applies the candidate found by the most recent
// /server/tor/vanity/start call.
func torVanityApplyHandler(w http.ResponseWriter, r *http.Request) {
	m := tor.Get()
	if m == nil {
		writeLocalizedAPIError(w, r, http.StatusServiceUnavailable, "TOR_NOT_CONFIGURED")
		return
	}
	var req struct {
		Address string `json:"address"`
		Confirm bool   `json:"confirm"`
	}
	if err := decodeTorRequest(w, r, &req); err != nil || !req.Confirm {
		writeLocalizedAPIError(w, r, http.StatusBadRequest, "VALIDATION_FAILED")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	address, err := m.ApplyVanity(ctx, req.Address)
	if err != nil {
		var candidateErr *tor.VanityCandidateError
		if errors.As(err, &candidateErr) && candidateErr.Ambiguous {
			writeEnvelopeError(w, http.StatusConflict, "CONFLICT", err.Error(), responseObject(responseField("candidates", candidateErr.Candidates)))
			return
		}
		if errors.As(err, &candidateErr) {
			writeEnvelopeError(w, http.StatusBadRequest, "VALIDATION_FAILED", err.Error(), responseObject(responseField("field", "address"), responseField("candidates", candidateErr.Candidates)))
			return
		}
		writeLocalizedAPIError(w, r, http.StatusInternalServerError, "TOR_APPLY_FAILED")
		return
	}

	writeEnvelopeOK(w, http.StatusOK, responseObject(responseField("onion_address", address)))
}

// torImportKeysRequest is the POST /server/tor/import-keys body. KeyBlob is
// the exact base64 text the CLI read from the operator-supplied key file -
// the same base64(raw 64-byte ed25519 private key) format this project
// persists to hs_ed25519_secret_key.
type torImportKeysRequest struct {
	Path    string `json:"path"`
	Confirm bool   `json:"confirm"`
}

// torImportKeysHandler implements POST /server/tor/import-keys (INTERNAL,
// loopback only).
func torImportKeysHandler(w http.ResponseWriter, r *http.Request) {
	m := tor.Get()
	if m == nil {
		writeLocalizedAPIError(w, r, http.StatusServiceUnavailable, "TOR_NOT_CONFIGURED")
		return
	}

	var req torImportKeysRequest
	if err := decodeTorRequest(w, r, &req); err != nil || !req.Confirm {
		writeLocalizedAPIError(w, r, http.StatusBadRequest, "VALIDATION_FAILED")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	address, err := m.ApplyKeyDirectory(ctx, req.Path, "")
	if err != nil {
		var invalidDirectory *tor.InvalidKeyDirectoryError
		if errors.As(err, &invalidDirectory) {
			writeLocalizedAPIError(w, r, http.StatusBadRequest, "VALIDATION_FAILED")
			return
		}
		writeLocalizedAPIError(w, r, http.StatusInternalServerError, "TOR_IMPORT_FAILED")
		return
	}

	writeEnvelopeOK(w, http.StatusOK, responseObject(responseField("onion_address", address)))
}
