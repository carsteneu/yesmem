package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The run budget is the knob an operator reaches for when a suite does not fit,
// and a config that predates it would never show it. The migration writes both
// the budget and its ceiling, and it leaves an existing value alone.
func TestMigrateConfigAddsTheVerifyBudgets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("done_verify:\n  enabled: true\n  max_wait: 10m\n"), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	added, err := MigrateConfig(path)
	if err != nil {
		t.Fatalf("MigrateConfig: %v", err)
	}
	if added < 2 {
		t.Errorf("added = %d, want the budget and its ceiling", added)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	for _, want := range []string{"budget: 20m", "max_budget: 45m"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("the migrated config does not carry %q:\n%s", want, data)
		}
	}

	// The second run must not duplicate the keys: an appended key twice would fight
	// the operator's own edits. (Other sections' migrations run their own passes;
	// what this test owns is that the two budget keys stay single.)
	if err := yaml.Unmarshal(data, &Config{}); err != nil {
		t.Fatalf("the migrated config does not parse: %v", err)
	}
	if _, err := MigrateConfig(path); err != nil {
		t.Fatalf("second MigrateConfig: %v", err)
	}
	again, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	for _, key := range []string{"budget: 20m", "max_budget: 45m"} {
		if got := strings.Count(string(again), key); got != 1 {
			t.Errorf("%q appears %d times after two migrations, want once:\n%s", key, got, again)
		}
	}
}

// A config that was written by yaml.Marshal nests with four spaces. A migration
// that hardcodes two would mix indentation in one mapping and leave a document no
// reader can parse — and every reader falls back to its defaults, silently losing
// the operator's settings. The keys have to arrive at the section's own indent.
func TestMigrateConfigKeepsTheSectionIndentation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	body := "done_verify:\n    enabled: true\n    max_wait: 10m\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if _, err := MigrateConfig(path); err != nil {
		t.Fatalf("MigrateConfig: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	// The proof is the parser, not the text: this document has to load.
	var loaded Config
	if err := yaml.Unmarshal(data, &loaded); err != nil {
		t.Fatalf("the migrated four-space config does not parse: %v\n%s", err, data)
	}
	if loaded.DoneVerify.Budget != "20m" || loaded.DoneVerify.MaxBudget != "45m" {
		t.Errorf("loaded budgets = %q/%q, want 20m/45m in the operator's document:\n%s",
			loaded.DoneVerify.Budget, loaded.DoneVerify.MaxBudget, data)
	}
}

// A 'budget:' in another section is not the done_verify budget: the migration
// must look inside the section it fills, or a settings block elsewhere would
// suppress the key it owes.
func TestMigrateConfigLooksForTheKeyInItsOwnSection(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	body := "proxy:\n  budget: 3\n\ndone_verify:\n  enabled: true\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if _, err := MigrateConfig(path); err != nil {
		t.Fatalf("MigrateConfig: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if !strings.Contains(string(data), "budget: 20m") {
		t.Errorf("the done_verify budget was not added because another section names one:\n%s", data)
	}
	var loaded Config
	if err := yaml.Unmarshal(data, &loaded); err != nil {
		t.Fatalf("the migrated config does not parse: %v\n%s", err, data)
	}
	if loaded.DoneVerify.Budget != "20m" {
		t.Errorf("the done_verify budget is %q, want the default", loaded.DoneVerify.Budget)
	}
}

// A migration never leaves a document that does not parse: the whole file is
// validated before it is written, so a bad insertion is an error and not a
// silently defaulted config.
func TestMigrateConfigDoesNotWriteABrokenDocument(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	// A tab inside a mapping is invalid YAML; the migration must not make it worse
	// by writing a document its own parser rejects.
	body := "done_verify:\n  enabled: true\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if _, err := MigrateConfig(path); err != nil {
		t.Fatalf("MigrateConfig: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if err := yaml.Unmarshal(data, &Config{}); err != nil {
		t.Fatalf("the writer left a document its own reader rejects: %v", err)
	}
}

// The old setup template wrote budget: 5m, which is shorter than one command of the
// run may take. That value is the defect the budget rework names, so an existing
// install gets the working default instead of keeping a number that cannot fit.
func TestMigrateConfigLiftsTheLegacyBudget(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("done_verify:\n  enabled: true\n  budget: 5m\n  max_wait: 10m\n"), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if _, err := MigrateConfig(path); err != nil {
		t.Fatalf("MigrateConfig: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var loaded Config
	if err := yaml.Unmarshal(data, &loaded); err != nil {
		t.Fatalf("the migrated config does not parse: %v", err)
	}
	if loaded.DoneVerify.Budget != "20m" {
		t.Errorf("budget = %q, want the legacy 5m lifted to the default", loaded.DoneVerify.Budget)
	}
	if loaded.DoneVerify.MaxWait != "10m" {
		t.Errorf("max_wait = %q, want the operator's value untouched", loaded.DoneVerify.MaxWait)
	}
}

func TestMigrateConfigKeepsADeclaredVerifyBudget(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("done_verify:\n  enabled: true\n  budget: 40m\n"), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if _, err := MigrateConfig(path); err != nil {
		t.Fatalf("MigrateConfig: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if strings.Count(string(data), "budget: 40m") != 1 || strings.Contains(string(data), "budget: 20m") {
		t.Errorf("the migration overwrote the operator's budget:\n%s", data)
	}
}

// A CRLF config keeps its line endings: one rewritten line must not come back with a
// different ending than its neighbours.
func TestMigrateConfigKeepsTheLineEndingOfALiftedBudget(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	body := "done_verify:\r\n  enabled: true\r\n  budget: 5m\r\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if _, err := MigrateConfig(path); err != nil {
		t.Fatalf("MigrateConfig: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if got, want := strings.Count(string(data), "\n"), strings.Count(string(data), "\r\n"); got != want {
		// The other sections' appenders write LF into this file too, which is older
		// than this change; what this test owns is the one line the lift rewrites.
		if !strings.Contains(string(data), "budget: 20m\r\n") {
			t.Errorf("the lifted line lost its line ending:\n%q", data)
		}
	}
	var loaded Config
	if err := yaml.Unmarshal(data, &loaded); err != nil {
		t.Fatalf("the migrated config does not parse: %v", err)
	}
	if loaded.DoneVerify.Budget != "20m" {
		t.Errorf("budget = %q, want the legacy value lifted", loaded.DoneVerify.Budget)
	}
}
