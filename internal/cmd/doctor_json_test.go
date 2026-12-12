package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/portuber/portato/internal/doctor"
)

// withDoctorJSON flips the --json flag for one test (restored on cleanup),
// mirroring withDoctorProbe.
func withDoctorJSON(t *testing.T) {
	t.Helper()
	saved := doctorJSON
	doctorJSON = true
	t.Cleanup(func() { doctorJSON = saved })
}

func TestDoctorJSON_ParsesHealthy(t *testing.T) {
	dir := t.TempDir()
	cfgPath := writeMinimalConfig(t, dir)
	withDoctorJSON(t)

	out, err := runDoctor(t, cfgPath)
	if err != nil {
		t.Fatalf("doctor --json should pass on a healthy config, got err=%v\n%s", err, out)
	}
	var rep doctorJSONReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("doctor --json output does not parse: %v\n%s", err, out)
	}
	if rep.Failed != 0 {
		t.Errorf("failed = %d, want 0 (a healthy config)\n%s", rep.Failed, out)
	}
	if len(rep.Findings) == 0 {
		t.Fatalf("no findings emitted\n%s", out)
	}
	if rep.Version == "" {
		t.Errorf("version = %q, want the binary identity", rep.Version)
	}
	// The config check must be there with status ok.
	var configOK bool
	for _, f := range rep.Findings {
		if f.Check == "config" && f.Status == doctor.OK {
			configOK = true
		}
	}
	if !configOK {
		t.Errorf("no ok config finding in %+v", rep.Findings)
	}
	// The text stream must not leak into the JSON document.
	for _, leak := range []string{"✓", "·", "✗", "checks passed"} {
		if strings.Contains(out, leak) {
			t.Errorf("text marker %q leaked into --json output:\n%s", leak, out)
		}
	}
}

func TestDoctorJSON_CarriesFailures(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	body := "defaults:\n  identity: " + filepath.Join(dir, "nope") + "\ntubers:\n  - name: t1\n    type: local\n    local: \"20002\"\n    remote: 127.0.0.1:5432\n    ssh: user@127.0.0.1:2222\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	withDoctorJSON(t)

	out, err := runDoctor(t, cfgPath)
	if err == nil {
		t.Fatalf("doctor --json must still exit non-zero on failures\n%s", out)
	}
	var rep doctorJSONReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("doctor --json output does not parse: %v\n%s", err, out)
	}
	if rep.Failed == 0 {
		t.Errorf("failed = 0, want at least the missing identity\n%s", out)
	}
	var identityFail bool
	for _, f := range rep.Findings {
		if f.Check == "identity" && f.Status == doctor.Fail {
			identityFail = true
		}
	}
	if !identityFail {
		t.Errorf("no fail identity finding in %+v", rep.Findings)
	}
}

func TestDoctorJSON_BadConfigStillEmitsDocument(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("tubers:\n  - name: x\n    type: bogus\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	withDoctorJSON(t)

	out, err := runDoctor(t, cfgPath)
	if err == nil || !strings.Contains(err.Error(), "config check failed") {
		t.Fatalf("err = %v, want the config-check failure", err)
	}
	var rep doctorJSONReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("a failed config must still yield a parseable document: %v\n%s", err, out)
	}
	var configFail bool
	for _, f := range rep.Findings {
		if f.Check == "config" && f.Status == doctor.Fail {
			configFail = true
		}
	}
	if !configFail || rep.Failed != 1 {
		t.Errorf("config finding = %+v, failed = %d; want one fail", rep.Findings, rep.Failed)
	}
}

func TestDoctorJSON_SkipsConsentAsk(t *testing.T) {
	// --json is a machine surface: a green doctor must not ask the consent
	// question, which would corrupt the document. Wire the ask to fail the
	// test if it fires.
	saved := consentAskInteractive
	consentAskInteractive = func() bool {
		t.Error("the consent ask fired under --json")
		return false
	}
	t.Cleanup(func() { consentAskInteractive = saved })

	dir := t.TempDir()
	cfgPath := writeMinimalConfig(t, dir)
	withDoctorJSON(t)
	if _, err := runDoctor(t, cfgPath); err != nil {
		t.Fatalf("doctor --json should pass: %v", err)
	}
}
