package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestInfoRequiresAuthentication(t *testing.T) {
	s := &Server{cfgPath: "custom.yaml", token: "test-token"}
	handler := s.routes()
	for _, tc := range []struct {
		name, authorization string
	}{
		{name: "missing token"},
		{name: "wrong token", authorization: "Bearer wrong-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/info", nil)
			if tc.authorization != "" {
				request.Header.Set("Authorization", tc.authorization)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusUnauthorized {
				t.Fatalf("GET /info status = %d, want %d", response.Code, http.StatusUnauthorized)
			}
		})
	}
}

func TestInfoReturnsProtocolAndConfigPath(t *testing.T) {
	relative, err := filepath.Abs("custom.yaml")
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	absolute := filepath.Join(t.TempDir(), "custom.yaml")
	for _, tc := range []struct {
		name, path, want string
	}{
		{name: "relative", path: "custom.yaml", want: relative},
		{name: "absolute", path: absolute, want: absolute},
		{name: "home", path: "~/.config/portato/config.yaml", want: filepath.Join(home, ".config", "portato", "config.yaml")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{cfgPath: tc.path, token: "test-token"}
			request := httptest.NewRequest(http.MethodGet, "/info", nil)
			request.Header.Set("Authorization", "Bearer test-token")
			response := httptest.NewRecorder()
			s.routes().ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("GET /info status = %d, want %d: %s", response.Code, http.StatusOK, response.Body)
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			wantPath, err := json.Marshal(tc.want)
			if err != nil {
				t.Fatal(err)
			}
			if len(body) != 2 || string(body["protocol"]) != "1" || string(body["config_path"]) != string(wantPath) {
				t.Fatalf("GET /info body = %s, want only protocol 1 and config_path %s", response.Body, wantPath)
			}
		})
	}
}
