package doctor

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRunSmoke is the in-package smoke check for the corpus: a minimal
// valid config in a temporary home produces a full findings list with the
// config checks passing. The environment-dependent checks (agent,
// autostart, daemon reachability) are only required to answer, not to
// pass - their findings depend on the machine running the test.
func TestRunSmoke(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	t.Setenv("PORTATO_SOCKET", filepath.Join(dir, "portato.sock"))

	cfgPath := filepath.Join(dir, "config", "portato", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := "defaults:\n  accept_new_hosts: true\ntubers:\n  - name: db\n    type: local\n    local: 127.0.0.1:15432\n    remote: 127.0.0.1:5432\n    ssh: test@example.com\n    enabled: false\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	rep := Run(Options{ConfigPath: cfgPath, Version: "test-ver"})

	if rep.ConfigErr != nil {
		t.Fatalf("config check failed: %v", rep.ConfigErr)
	}
	if len(rep.Findings) == 0 {
		t.Fatal("the corpus produced no findings")
	}
	var configOK, configDirOK bool
	for _, f := range rep.Findings {
		switch f.Check {
		case "config":
			configOK = f.Status == OK
		case "config dir":
			configDirOK = f.Status == OK
		}
	}
	if !configOK || !configDirOK {
		t.Fatalf("the config checks did not pass: %+v", rep.Findings)
	}
}
