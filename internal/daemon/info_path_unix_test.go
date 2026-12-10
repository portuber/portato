//go:build unix

package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/portuber/portato/internal/config"
)

func TestInfoReportsPathToLoadedConfigThroughSymlink(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	target := filepath.Join(root, "profiles", "active")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	active := filepath.Join(root, "profiles", "custom.yaml")
	if err := os.WriteFile(active, []byte("tubers: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	decoy := filepath.Join(root, "custom.yaml")
	if err := os.WriteFile(decoy, []byte("tubers: [invalid]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	activeInfo, err := os.Stat(active)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, path string }{
		{name: "relative", path: "link/../custom.yaml"},
		{name: "absolute", path: root + "/link/../custom.yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(tc.path)
			if err != nil {
				t.Fatalf("load selected config: %v", err)
			}
			s := &Server{cfg: cfg, cfgPath: tc.path}
			response := httptest.NewRecorder()
			s.routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/info", nil))
			if response.Code != http.StatusOK {
				t.Fatalf("GET /info status = %d, want %d: %s", response.Code, http.StatusOK, response.Body)
			}
			var body struct {
				ConfigPath string `json:"config_path"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if !filepath.IsAbs(body.ConfigPath) {
				t.Fatalf("GET /info config_path = %q, want an absolute path", body.ConfigPath)
			}
			reported, err := os.Stat(body.ConfigPath)
			if err != nil {
				t.Fatal(err)
			}
			if !os.SameFile(reported, activeInfo) {
				t.Fatalf("GET /info config_path = %q, want a path to %q", body.ConfigPath, active)
			}
		})
	}
}
