package hooks

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carsteneu/yesmem/internal/models"
	"github.com/carsteneu/yesmem/internal/storage"
)

// issue179StatGotcha is the exact transcript from GitHub Issue #179:
// a Bash-origin hook_auto_learned gotcha for a `stat` call that failed.
const issue179StatContent = "Bash error: `stat -f %z /tmp/demo-corpus/review-snapshots/delivery-evidence/run-apricot/preview.html` → stat: missing synthetic preview file"

func issue179Seed(t *testing.T) string {
	t.Helper()
	return openTempStore(t, func(s *storage.Store) {
		id := insertGotcha(t, s, issue179StatContent, "hook_auto_learned", "bash")
		for i := 0; i < 25; i++ {
			if err := s.IncrementFailCounts([]int64{id}); err != nil {
				t.Fatalf("escalate fail count: %v", err)
			}
		}
	})
}

func issue179RunBash(t *testing.T, dir, command string) (string, int) {
	t.Helper()
	return runCheckBlocking(t, dir, HookInput{
		ToolName:  "Bash",
		CWD:       "/tmp",
		ToolInput: json.RawMessage(`{"command":` + quoteJSON(command) + `}`),
	})
}

// TestIssue179DifferentExecutableSameDirectoryMustNotBlock is the Issue #179
// reproduction: a failed `stat` on preview.html must hard-block the repeated
// `stat`, but must NOT hard-block a `jq` on a different file that merely
// shares four directory segments (score >= blockMinScore).
func TestIssue179DifferentExecutableSameDirectoryMustNotBlock(t *testing.T) {
	dir := issue179Seed(t)

	out, code := issue179RunBash(t, dir, "stat -f %z /tmp/demo-corpus/review-snapshots/delivery-evidence/run-apricot/preview.html")
	if code != 2 || !strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("repeated failed stat must hard-block, exit = %d, out = %q", code, out)
	}

	out, code = issue179RunBash(t, dir, "jq .status /tmp/demo-corpus/review-snapshots/delivery-evidence/run-apricot/checkpoint.json")
	if code == 2 || strings.Contains(out, `"decision":"block"`) {
		t.Errorf("jq on a different file must not hard-block on shared directories, exit = %d, out = %q", code, out)
	}
}

// TestIssue179SameExecutableDifferentFileMustNotBlock pins the second half:
// stat on a different file is a different operation, not the failed one.
func TestIssue179SameExecutableDifferentFileMustNotBlock(t *testing.T) {
	dir := issue179Seed(t)
	out, code := issue179RunBash(t, dir, "stat -f %z /tmp/demo-corpus/review-snapshots/delivery-evidence/run-apricot/checkpoint.json")
	if code == 2 {
		t.Errorf("stat on a different file must not hard-block, exit = %d, out = %q", code, out)
	}
}

// TestIssue179ControlUnrelatedPathMustNotBlock is the control from the issue.
func TestIssue179ControlUnrelatedPathMustNotBlock(t *testing.T) {
	dir := issue179Seed(t)
	out, code := issue179RunBash(t, dir, "jq .status /tmp/example-other/result.json")
	if code == 2 {
		t.Errorf("control jq must not block, exit = %d, out = %q", code, out)
	}
}

// TestIssue179OperationMatchTable pins the shell shapes the match must see
// through: path-qualified executables, leading env assignments, wrappers,
// chains, pipes and the truncated transcript.
func TestIssue179OperationMatchTable(t *testing.T) {
	statPath := "/tmp/demo-corpus/review-snapshots/delivery-evidence/run-apricot/preview.html"
	tests := []struct {
		name    string
		pending string
		want    bool
	}{
		{"exact repeat", "stat -f %z " + statPath, true},
		{"path-qualified executable", "/usr/bin/stat -f %z " + statPath, true},
		{"leading env assignment", "LC_ALL=C stat -f %z " + statPath, true},
		{"behind sudo", "sudo stat -f %z " + statPath, true},
		{"behind env", "env LC_ALL=C stat -f %z " + statPath, true},
		{"after cd chain", "cd /tmp/demo-corpus && stat -f %z review-snapshots/delivery-evidence/run-apricot/preview.html", true},
		{"after cd with basename only", "cd /tmp/demo-corpus/review-snapshots && stat -f %z delivery-evidence/run-apricot/preview.html", true},
		{"in a pipe", "cat " + statPath + " | stat -f %z " + statPath, true},
		{"different executable same dirs", "jq .status /tmp/demo-corpus/review-snapshots/delivery-evidence/run-apricot/checkpoint.json", false},
		{"same executable different file", "stat -f %z /tmp/demo-corpus/review-snapshots/delivery-evidence/run-apricot/checkpoint.json", false},
		{"same basename different dir via cd", "cd /tmp/other && stat -f %z preview.html", true},
		{"quoted executable", "'stat' -f %z " + statPath, true},
		{"behind sudo with a user", "sudo -u root stat -f %z " + statPath, true},
		{"redirect target is not an operand", "stat -f %z /tmp/demo-corpus/review-snapshots/delivery-evidence/run-apricot/checkpoint.json > " + statPath, false},
		{"basename only in another segment", "echo " + statPath + " | stat -f %z /tmp/other.txt", false},
		{"env with unset flag", "env -u FOO stat -f %z " + statPath, true},
		{"timeout with signal flag", "timeout -s KILL 5 stat -f %z " + statPath, true},
		{"nested shell with clustered flags", "bash -lc 'stat -f %z " + statPath + "'", true},
		{"nested shell with option after -c", "bash -c -o pipefail 'stat -f %z " + statPath + "'", true},
		{"subshell", "(stat -f %z " + statPath + ")", true},
		{"if condition", "if stat -f %z " + statPath + "; then echo ok; fi", true},
		{"variable assigned in command", "p=" + statPath + "; stat -f %z $p", true},
		{"command substitution", "echo $(stat -f %z " + statPath + ")", true},
		{"for loop over the failed file", "for f in " + statPath + "; do stat -f %z $f; done", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hardBlockOperationOK("Bash", tt.pending, issue179StatContent); got != tt.want {
				t.Errorf("hardBlockOperationOK(Bash, %q) = %v, want %v", tt.pending, got, tt.want)
			}
		})
	}
}

// TestIssue179TruncatedTranscriptKeepsBasenameMatch: a command truncated at
// 120 chars may lose the directory tail but keeps the file name; the repeat
// of the same operation (same executable, same basename) still blocks. The
// long directory prefix pushes the truncation point past the file name.
func TestIssue179TruncatedTranscriptKeepsBasenameMatch(t *testing.T) {
	longDir := "/tmp/" + strings.Repeat("segment/", 12) + "run-apricot"
	truncatedCmd := truncateCmd("stat -f %z "+longDir+"/preview.html", 120)
	truncated := "Bash error: `" + truncatedCmd + "` → stat: missing synthetic preview file"
	pending := "stat -f %z " + longDir + "/preview.html"
	if !hardBlockOperationOK("Bash", pending, truncated) {
		t.Errorf("truncated transcript with kept basename must still match: %q (truncated %q)", pending, truncatedCmd)
	}
}

func TestIssue179ReplShBodyMatches(t *testing.T) {
	code := `o.r = await sh("stat -f %z /tmp/demo-corpus/review-snapshots/delivery-evidence/run-apricot/preview.html")`
	if !hardBlockOperationOK("REPL", code, issue179StatContent) {
		t.Errorf("REPL sh(stat …) must keep the block")
	}
	bad := `o.r = await sh("jq .status /tmp/demo-corpus/review-snapshots/delivery-evidence/run-apricot/checkpoint.json")`
	if hardBlockOperationOK("REPL", bad, issue179StatContent) {
		t.Errorf("REPL sh(jq …) on a different file must not block")
	}
	// A quoted example in a comment is documentation, not a call.
	commented := "// old fix: sh(\"stat -f %z /tmp/demo-corpus/review-snapshots/delivery-evidence/run-apricot/preview.html\")\n" +
		`o.r = await sh("jq .status /tmp/demo-corpus/review-snapshots/delivery-evidence/run-apricot/checkpoint.json")`
	if hardBlockOperationOK("REPL", commented, issue179StatContent) {
		t.Errorf("a commented-out stat example must not arm the block")
	}
}

// TestIssue179FileOpKeepsLegacyBlock pins the #151 consequence: a Bash-origin
// gotcha admitted to a file op via its V2 entity (check.go:404-406) keeps the
// legacy hard block on Write/Edit — the operation gate applies to shell
// inputs only, a Write is not the failed shell operation but the admission
// already decided the gotcha belongs to this file.
func TestIssue179FileOpKeepsLegacyBlock(t *testing.T) {
	var id int64
	dir := openTempStore(t, func(s *storage.Store) {
		var err error
		id, err = s.InsertLearning(&models.Learning{
			Category:   "gotcha",
			Content:    issue179StatContent,
			Source:     "hook_auto_learned",
			Confidence: 0.7,
			CreatedAt:  time.Now(),
			ModelUsed:  "test",
			Entities:   []string{"preview.html"},
		})
		if err != nil {
			t.Fatalf("insert V2 gotcha: %v", err)
		}
		for i := 0; i < 25; i++ {
			if err := s.IncrementFailCounts([]int64{id}); err != nil {
				t.Fatalf("escalate fail count: %v", err)
			}
		}
	})

	out, code := runCheckBlocking(t, dir, HookInput{
		ToolName:  "Edit",
		CWD:       "/tmp/demo-corpus/review-snapshots/delivery-evidence/run-apricot",
		ToolInput: json.RawMessage(`{"file_path":"/tmp/demo-corpus/review-snapshots/delivery-evidence/run-apricot/preview.html"}`),
	})
	if code != 2 || !strings.Contains(out, `"decision":"block"`) {
		t.Errorf("V2-admitted escalated gotcha must keep blocking the file op, exit = %d, out = %q", code, out)
	}
}

// TestIssue179SecondCandidateBlocksWhenFirstFailsGate: the candidate order
// follows the admission buckets (project matches before global ones). If the
// first blockable gotcha does not match the pending operation, the next
// blockable candidate is considered — a gate rejection must not shadow it.
// Here the jq gotcha is listed first (project bucket via CWD) and is turned
// away by the gate; the stat gotcha behind it must still block.
func TestIssue179SecondCandidateBlocksWhenFirstFailsGate(t *testing.T) {
	statCmd := "stat -f %z /tmp/demo-corpus/review-snapshots/delivery-evidence/run-apricot/preview.html"
	dir := openTempStore(t, func(s *storage.Store) {
		for _, content := range []string{
			"Bash error: `jq .status checkpoint.json` → jq: parse error",
			issue179StatContent,
		} {
			id := insertGotcha(t, s, content, "hook_auto_learned", "bash")
			for i := 0; i < 25; i++ {
				if err := s.IncrementFailCounts([]int64{id}); err != nil {
					t.Fatalf("escalate fail count: %v", err)
				}
			}
		}
	})

	out, code := issue179RunBash(t, dir, statCmd)
	if code != 2 || !strings.Contains(out, `"decision":"block"`) {
		t.Errorf("the matching second candidate must block, exit = %d, out = %q", code, out)
	}
	if !strings.Contains(out, "missing synthetic preview file") {
		t.Errorf("the block must name the stat gotcha, got: %q", out)
	}
}

// TestIssue179PathOnlyTranscriptKeepsLegacyBlock: "rm -rf ~/.claude/yesmem"
// carries no executable extractKeywords keeps (rm/rf are <3 chars), so the
// operation gate must not disarm the deliberate path-only block (YM-310/los31d).
func TestIssue179PathOnlyTranscriptKeepsLegacyBlock(t *testing.T) {
	content := "rm -rf /home/los31d/.claude/yesmem loescht alle Learnings"
	if !hardBlockOperationOK("Bash", "rm -rf ~/.claude/yesmem", content) {
		t.Errorf("path-only transcript must keep the legacy score block")
	}
	if !hardBlockOperationOK("Bash", "rm -rf /home/los31d/.claude/yesmem", content) {
		t.Errorf("path-only transcript must keep the legacy score block (absolute)")
	}
}
