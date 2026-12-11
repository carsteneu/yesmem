package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The project-scope sandbox lock is off unless the operator turns it on: a
// config.yaml without the key must not silently enforce a rule the decision of
// 2026-11-27 made optional.
func TestCapsEnforceProjectSandboxDefaultsOff(t *testing.T) {
	if Default().Caps.EnforceProjectSandbox {
		t.Error("config.Default() enables caps.enforce_project_sandbox, want off")
	}

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("proxy:\n  enabled: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Caps.EnforceProjectSandbox {
		t.Error("a config without the key reads as enforcing, want off")
	}
}

// The switch is read from its own section, so it is one value and not a
// top-level neighbour of default_sandbox_profile.
func TestCapsEnforceProjectSandboxReadsTheSwitch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("caps:\n  enforce_project_sandbox: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Caps.EnforceProjectSandbox {
		t.Error("caps.enforce_project_sandbox: true did not reach the config")
	}
}

// MigrateConfig has to write the switch so an upgraded install carries it
// visibly, and a second run must not add it twice.
func TestMigrateConfigAddsTheCapsSandboxSwitch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("proxy:\n  enabled: true\n"), 0600); err != nil {
		t.Fatal(err)
	}

	if _, err := MigrateConfig(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, "caps:") || !strings.Contains(content, "enforce_project_sandbox: false") {
		t.Fatalf("migration did not write the caps switch:\n%s", content)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Caps.EnforceProjectSandbox {
		t.Error("the migrated switch reads as on, want the documented default off")
	}

	added, err := MigrateConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if added != 0 {
		t.Errorf("second migration added %d entries, want 0 (not idempotent)", added)
	}
}
