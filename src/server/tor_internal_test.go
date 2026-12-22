package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/tor"
	"github.com/stretchr/testify/require"
)

func TestTorControlMiddlewareConcealsLoopbackAndTokenRejections(t *testing.T) {
	handler := torControlMiddleware("operator-secret")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	tests := []struct {
		name        string
		remoteAddr  string
		token       string
		secondToken string
		wantStatus  int
	}{
		{name: "authorized loopback", remoteAddr: "127.0.0.1:12345", token: "operator-secret", wantStatus: http.StatusNoContent},
		{name: "repeated Authorization fields", remoteAddr: "127.0.0.1:12345", token: "operator-secret", secondToken: "wrong", wantStatus: http.StatusNotFound},
		{name: "missing token", remoteAddr: "127.0.0.1:12345", wantStatus: http.StatusNotFound},
		{name: "wrong token", remoteAddr: "[::1]:12345", token: "wrong", wantStatus: http.StatusNotFound},
		{name: "non-loopback", remoteAddr: "192.0.2.5:12345", token: "operator-secret", wantStatus: http.StatusNotFound},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/server/tor/status", nil)
			req.RemoteAddr = test.remoteAddr
			if test.token != "" {
				req.Header.Set("Authorization", "Bearer "+test.token)
			}
			if test.secondToken != "" {
				req.Header.Add("Authorization", "Bearer "+test.secondToken)
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, req)
			require.Equal(t, test.wantStatus, recorder.Code)
		})
	}
}

func TestTorVanityStartRejectsExplicitZeroWorkers(t *testing.T) {
	previous := tor.Get()
	manager := tor.NewManager(tor.DefaultConfig(), t.TempDir(), t.TempDir())
	tor.Set(manager)
	t.Cleanup(func() {
		_ = manager.Close()
		tor.Set(previous)
	})

	request := httptest.NewRequest(http.MethodPost, "/server/tor/vanity/start", strings.NewReader(`{"prefix":"a","workers":0}`))
	request.RemoteAddr = "127.0.0.1:12345"
	request.Header.Set("Authorization", "Bearer operator-secret")
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	torControlMiddleware("operator-secret")(http.HandlerFunc(torVanityStartHandler)).ServeHTTP(recorder, request)
	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Equal(t, "idle", manager.VanityStatus().State)
}

func TestInternalControlServerDoesNotExposeOtherRoutes(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Token = "operator-secret"
	handler := NewInternalControlServer(cfg).Handler

	for _, test := range []struct {
		method string
		path   string
	}{
		{method: http.MethodGet, path: "/server/tor/status"},
		{method: http.MethodPost, path: "/server/tor/status"},
		{method: http.MethodGet, path: "/api/v1/server/healthz"},
		{method: http.MethodGet, path: "/"},
	} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(test.method, test.path, nil))
		require.Equal(t, http.StatusNotFound, recorder.Code, test.method+" "+test.path)
	}
}

func TestDecodeTorRequestRejectsUnknownAndTrailingFields(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "unknown field", body: `{"confirm":true,"extra":true}`},
		{name: "trailing JSON", body: `{"confirm":true}{}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/server/tor/regenerate", strings.NewReader(test.body))
			var input struct {
				Confirm bool `json:"confirm"`
			}
			require.Error(t, decodeTorRequest(httptest.NewRecorder(), req, &input))
		})
	}
}
