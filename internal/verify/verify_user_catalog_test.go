package verify

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/verify/claimtypes"
	"github.com/carsteneu/yesmem/internal/verify/engine"
)

// catalogDir is a throwaway data directory: the operator's catalog lives beside
// the daemon's own state, and a test must not write into the real one.
func catalogDir(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

func writeUserCatalog(t *testing.T, dataDir, body string) {
	t.Helper()
	path := claimtypes.CatalogPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write catalog: %v", err)
	}
}

// rustCatalog is the example the docs show: a language nobody wrote Go code
// for, added as data. It is deliberately the only definition of .rs in the
// binary.
const rustCatalog = `languages:
  - name: rust
    source_extensions: [".rs"]
    test_file_patterns: ["_test\\.rs$"]
    test_command: cargo test --offline
    build_error_patterns: ["(?m)^error\\[E\\d+\\]"]
`

// The catalog is what makes a new language work without a release: the gate
// covers the files, and the claim names the language instead of reporting that
// no profile covers them.
func TestAUserCatalogCoversTheFilesWithoutAProfile(t *testing.T) {
	repo, base, head := profileRepo(t, "catalog-covers",
		map[string]string{"src/lib.rs": "pub fn limit() -> i32 { 2 }\n"},
		map[string]string{"src/lib.rs": "pub fn limit() -> i32 { 1 }\n"},
	)
	dataDir := catalogDir(t)
	writeUserCatalog(t, dataDir, rustCatalog)

	report, err := Verify(context.Background(), Request{
		Repo:    repo,
		Base:    base,
		Report:  "[COMMIT: " + head + "]\n[COVERAGE: changed-lines]\n",
		TmpDir:  profileRepoDir(t, "catalog-covers-tmp"),
		Sandbox: engine.SandboxOff,
		DataDir: dataDir,
	})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	coverage := verdictOfKind(t, report, "coverage_delta")
	if !strings.Contains(coverage.Reason, "rust") {
		t.Fatalf("reason = %q, want it to name the catalogued language", coverage.Reason)
	}
	if strings.Contains(coverage.Reason, "no language profile covers") {
		t.Fatalf("the catalogued language did not reach the claim: %q", coverage.Reason)
	}

	// The control run shows that the catalog is what changed the answer: without
	// a data directory the same files are covered by nothing.
	plain, err := Verify(context.Background(), Request{
		Repo:    repo,
		Base:    base,
		Report:  "[COMMIT: " + head + "]\n[COVERAGE: changed-lines]\n",
		TmpDir:  profileRepoDir(t, "catalog-covers-plain"),
		Sandbox: engine.SandboxOff,
	})
	if err != nil {
		t.Fatalf("Verify without a catalog: %v", err)
	}
	if plainCoverage := verdictOfKind(t, plain, "coverage_delta"); !strings.Contains(plainCoverage.Reason, "no language profile covers") {
		t.Fatalf("the control run covered .rs without a catalog: %q", plainCoverage.Reason)
	}
}

// An operator's typo is theirs to fix, not the repository's to suffer: the
// finding names the file and the entry, and the run's outcome does not change.
func TestABrokenCatalogEntryIsReportedWithoutChangingTheVerdict(t *testing.T) {
	repo, base, head := profileRepo(t, "catalog-broken",
		map[string]string{"internal/app/app.go": "package app\n\nvar Limit = 2\n"},
		map[string]string{"internal/app/app.go": "package app\n\nvar Limit = 1\n"},
	)
	dataDir := catalogDir(t)
	writeUserCatalog(t, dataDir, `languages:
  - name: rust
    source_extensions: ["rs"]
    test_file_patterns: ["_test\\.rs$"]
    test_command: cargo test
`)
	request := Request{
		Repo:    repo,
		Base:    base,
		Report:  "[COMMIT: " + head + "]\n[COVERAGE: changed-lines]\n",
		TmpDir:  profileRepoDir(t, "catalog-broken-tmp"),
		Sandbox: engine.SandboxOff,
		DataDir: dataDir,
	}
	withCatalog, err := Verify(context.Background(), request)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	// The control run drops the data directory: comparing against the same broken
	// catalog would compare a run with itself.
	request.DataDir = ""
	request.TmpDir = profileRepoDir(t, "catalog-broken-plain")
	plain, err := Verify(context.Background(), request)
	if err != nil {
		t.Fatalf("Verify without a catalog: %v", err)
	}

	finding := verdictOfKind(t, withCatalog, "catalog")
	if finding.Status != StatusConfirmed {
		t.Fatalf("catalog finding status = %s, want a report of what was skipped", finding.Status)
	}
	for _, want := range []string{claimtypes.CatalogFileName, "rust", "source_extension"} {
		if !strings.Contains(finding.Reason, want) {
			t.Errorf("catalog finding %q does not name %q", finding.Reason, want)
		}
	}
	if withCatalog.ExitCode != plain.ExitCode {
		t.Errorf("a broken operator entry changed the exit code: %d with, %d without",
			withCatalog.ExitCode, plain.ExitCode)
	}
	if withCatalog.Decision.Kind != plain.Decision.Kind {
		t.Errorf("a broken operator entry changed the decision: %q with, %q without",
			withCatalog.Decision.Kind, plain.Decision.Kind)
	}
}

// A catalog entry that is applied changes what the gate decides, so the report
// has to name it: two runs over one commit must not differ without the verdict
// saying why. And a finding the verifier authored is no claim the report proved.
func TestAnAppliedCatalogEntryIsNamedAndNotCountedAsProven(t *testing.T) {
	repo, base, head := profileRepo(t, "catalog-applied",
		map[string]string{"internal/app/app.go": "package app\n\nvar Limit = 2\n"},
		map[string]string{"internal/app/app.go": "package app\n\nvar Limit = 1\n"},
	)
	report := "[COMMIT: " + head + "]\n[COVERAGE: changed-lines]\n"

	plain, err := Verify(context.Background(), Request{
		Repo: repo, Base: base, Report: report,
		TmpDir: profileRepoDir(t, "catalog-applied-plain"), Sandbox: engine.SandboxOff,
	})
	if err != nil {
		t.Fatalf("Verify without a catalog: %v", err)
	}

	dataDir := catalogDir(t)
	writeUserCatalog(t, dataDir, `languages:
  - name: go
    test_command: go test -count=1 ./...
`)
	applied, err := Verify(context.Background(), Request{
		Repo: repo, Base: base, Report: report,
		TmpDir: profileRepoDir(t, "catalog-applied"), Sandbox: engine.SandboxOff,
		DataDir: dataDir,
	})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}

	finding := verdictOfKind(t, applied, "catalog")
	if !strings.Contains(finding.Reason, "overrides the language \"go\"") {
		t.Errorf("finding = %q, want it to name the overridden entry", finding.Reason)
	}
	if applied.Summary[StatusConfirmed] != plain.Summary[StatusConfirmed] {
		t.Errorf("summary counts the catalog finding as a proven claim: %d with, %d without",
			applied.Summary[StatusConfirmed], plain.Summary[StatusConfirmed])
	}
}

func verdictOfKind(t *testing.T, report Report, kind string) Verdict {
	t.Helper()
	for _, verdict := range report.Verdicts {
		if verdict.Kind == kind {
			return verdict
		}
	}
	t.Fatalf("no %q verdict in %+v", kind, report.Verdicts)
	return Verdict{}
}
