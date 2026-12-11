package hooks

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/storage"
)

// Issue #178: an escalated Bash-origin hook_auto_learned gotcha must keep
// hard-blocking a repeat of the failing invocation, but must NOT hard-block a
// corrected command after the offending option was removed or replaced.
//
// The seeded gotcha mirrors the exact transcript learnFromAnyFailure writes:
//
//	Bash error: `<cmd[:120]>` → <errorOutput[:200]>
const issue178FailingCommand = "python3 -C /tmp/wordcount_demo.py --document sample_chapter.txt --format summary"
const issue178CorrectedCommand = "python3 -I -B /tmp/wordcount_demo.py --document sample_chapter.txt --format summary"
const issue178GotchaContent = "Bash error: `" + issue178FailingCommand + "` → Unknown option: -C"

func seedIssue178Gotcha(t *testing.T) string {
	t.Helper()
	return openTempStore(t, func(s *storage.Store) {
		id := insertGotcha(t, s, issue178GotchaContent, "hook_auto_learned", "")
		for i := 0; i < 6; i++ {
			if err := s.IncrementFailCounts([]int64{id}); err != nil {
				t.Fatalf("escalate fail count: %v", err)
			}
		}
	})
}

func runIssue178Check(t *testing.T, dataDir, command string) (string, int) {
	t.Helper()
	return runCheckBlocking(t, dataDir, HookInput{
		ToolName:  "Bash",
		CWD:       "/tmp",
		ToolInput: json.RawMessage(`{"command":` + quoteJSON(command) + `}`),
	})
}

// TestIssue178CorrectedCommandIsNotHardBlocked is the exact reproduction from
// issue #178: the original command must still hard-block (exit 2), the
// corrected command (invalid -C removed, valid -I -B added) must exit 0, and
// an unrelated control command must exit 0.
func TestIssue178CorrectedCommandIsNotHardBlocked(t *testing.T) {
	dir := seedIssue178Gotcha(t)

	origOut, origCode := runIssue178Check(t, dir, issue178FailingCommand)
	if origCode != 2 || !strings.Contains(origOut, `"decision":"block"`) {
		t.Fatalf("harness precondition: the original failing command must hard-block, exit = %d, out = %q", origCode, origOut)
	}

	corrOut, corrCode := runIssue178Check(t, dir, issue178CorrectedCommand)
	if corrCode == 2 {
		t.Errorf("corrected command must NOT hard-block, exit = %d, out = %q", corrCode, corrOut)
	}
	if strings.Contains(corrOut, `"decision":"block"`) {
		t.Errorf("corrected command must not carry a block decision, got: %q", corrOut)
	}

	ctrlOut, ctrlCode := runIssue178Check(t, dir, "printf hello")
	if ctrlCode != 0 {
		t.Errorf("control command must exit 0, exit = %d, out = %q", ctrlCode, ctrlOut)
	}
}

// TestIssue178RemovedLongFlagIsNotHardBlocked covers the general option rule
// beyond short flags: --bad-flag removed from the repeat is a correction.
// The command carries four non-flag keywords (toolname, input file, output
// file, plus the long-flag values) so the original reaches blockMinScore.
func TestIssue178RemovedLongFlagIsNotHardBlocked(t *testing.T) {
	content := "Bash error: `wordcount --bad-flag --document sample_chapter.txt --format summary --mode detailed` → unknown option --bad-flag"
	dir := openTempStore(t, func(s *storage.Store) {
		id := insertGotcha(t, s, content, "hook_auto_learned", "")
		for i := 0; i < 6; i++ {
			if err := s.IncrementFailCounts([]int64{id}); err != nil {
				t.Fatalf("escalate fail count: %v", err)
			}
		}
	})

	origOut, origCode := runIssue178Check(t, dir, "wordcount --bad-flag --document sample_chapter.txt --format summary --mode detailed")
	if origCode != 2 {
		t.Fatalf("harness precondition: original must hard-block, exit = %d, out = %q", origCode, origOut)
	}

	corrOut, corrCode := runIssue178Check(t, dir, "wordcount --document sample_chapter.txt --format summary --mode detailed")
	if corrCode == 2 || strings.Contains(corrOut, `"decision":"block"`) {
		t.Errorf("long flag removed: must NOT hard-block, exit = %d, out = %q", corrCode, corrOut)
	}
}

// TestIssue178BundledShortFlagWithBadLetterIsNotHardBlocked: -xC carries the
// failing letter C bundled with a good one; dropping the bundle is a correction.
func TestIssue178BundledShortFlagWithBadLetterIsNotHardBlocked(t *testing.T) {
	content := "Bash error: `wordcount -xC --document sample_chapter.txt --format summary --mode detailed` → Unknown option: -C"
	dir := openTempStore(t, func(s *storage.Store) {
		id := insertGotcha(t, s, content, "hook_auto_learned", "")
		for i := 0; i < 6; i++ {
			if err := s.IncrementFailCounts([]int64{id}); err != nil {
				t.Fatalf("escalate fail count: %v", err)
			}
		}
	})

	origOut, origCode := runIssue178Check(t, dir, "wordcount -xC --document sample_chapter.txt --format summary --mode detailed")
	if origCode != 2 {
		t.Fatalf("harness precondition: original must hard-block, exit = %d, out = %q", origCode, origOut)
	}

	corrOut, corrCode := runIssue178Check(t, dir, "wordcount -x --document sample_chapter.txt --format summary --mode detailed")
	if corrCode == 2 || strings.Contains(corrOut, `"decision":"block"`) {
		t.Errorf("bundled bad letter removed: must NOT hard-block, exit = %d, out = %q", corrCode, corrOut)
	}
}

// TestIssue178SameOptionStillHardBlocks guards the other direction: a repeat
// that still carries the failing option must keep blocking. The keyword score
// is kept at the block threshold by retaining the four keywords of the
// reproduction (python3, script, document, summary) while the document value
// itself changes — the option is what repeats, not the value.
func TestIssue178SameOptionStillHardBlocks(t *testing.T) {
	dir := seedIssue178Gotcha(t)

	out, code := runIssue178Check(t, dir, "python3 -C /tmp/wordcount_demo.py --document sample_chapter.txt --format summary --verbose")
	if code != 2 || !strings.Contains(out, `"decision":"block"`) {
		t.Errorf("repeat still carrying -C must hard-block, exit = %d, out = %q", code, out)
	}
}

// TestIssue178TruncatedStoredCommandStillBlocksTheRepeat: the stored command
// was truncated at 120 chars ("..." suffix). A repeat whose visible prefix
// still carries the failing option must keep blocking; the truncation must
// not turn absence-of-evidence into a correction.
func TestIssue178TruncatedStoredCommandStillBlocksTheRepeat(t *testing.T) {
	longTail := "--alpha one --beta two --gamma three --delta four --epsilon five --zeta six --eta seven --theta eight"
	failing := "python3 -C /tmp/wordcount_demo.py " + longTail
	content := "Bash error: `" + truncateCmd(failing, 120) + "` → Unknown option: -C"
	if !strings.HasSuffix(truncateCmd(failing, 120), "...") {
		t.Fatalf("harness precondition: stored command must be truncated, got %q", truncateCmd(failing, 120))
	}
	dir := openTempStore(t, func(s *storage.Store) {
		id := insertGotcha(t, s, content, "hook_auto_learned", "")
		for i := 0; i < 6; i++ {
			if err := s.IncrementFailCounts([]int64{id}); err != nil {
				t.Fatalf("escalate fail count: %v", err)
			}
		}
	})

	out, code := runIssue178Check(t, dir, failing)
	if code != 2 || !strings.Contains(out, `"decision":"block"`) {
		t.Errorf("repeat of a truncated stored command still carrying -C must hard-block, exit = %d, out = %q", code, out)
	}
}

// TestIssue178CaseDistinctOptionCorrectionIsNotBlocked guards the 5.3
// case-folding finding: shell options are case-sensitive, so replacing the
// blamed "-C" with a different letter ("-c") is a correction and must not
// hard-block (options are compared case-exactly).
func TestIssue178CaseDistinctOptionCorrectionIsNotBlocked(t *testing.T) {
	dir := seedIssue178Gotcha(t)

	out, code := runIssue178Check(t, dir, "python3 -c /tmp/wordcount_demo.py --document sample_chapter.txt --format summary")
	if code == 2 || strings.Contains(out, `"decision":"block"`) {
		t.Errorf("-C replaced by -c: must NOT hard-block, exit = %d, out = %q", code, out)
	}
}

// TestIssue178ReplGluedEmbeddingStillBlocks guards the 5.3 REPL finding: the
// correction only applies when the tool input IS the command (Bash). A REPL
// body that merely embeds the corrected command in a string must keep the
// hard block.
func TestIssue178ReplGluedEmbeddingStillBlocks(t *testing.T) {
	dir := seedIssue178Gotcha(t)

	out, code := runCheckBlocking(t, dir, HookInput{
		SessionID: "issue178-repl",
		CWD:       "/tmp",
		ToolName:  "REPL",
		ToolInput: json.RawMessage(`{"code":` + quoteJSON(`sh("python3 -I -B /tmp/wordcount_demo.py --document sample_chapter.txt --format summary")`) + `}`),
	})
	if code != 2 || !strings.Contains(out, `"decision":"block"`) {
		t.Errorf("REPL embedding must keep the hard block, exit = %d, out = %q", code, out)
	}
}

// TestIssue178SecondBlamedOptionStillPresentKeepsBlock guards the 5.2 F5
// finding: the flipped case — an error excerpt that blames two options
// across prose must count BOTH; a pending command that still carries the
// second one keeps failing and must keep the hard block, while removing
// both lifts it.
func TestIssue178SecondBlamedOptionStillPresentKeepsBlock(t *testing.T) {
	content := "Bash error: `wordcount -C -Z --document sample_chapter.txt --format summary --mode detailed` → Unknown option: -C and also -Z"
	dir := openTempStore(t, func(s *storage.Store) {
		id := insertGotcha(t, s, content, "hook_auto_learned", "")
		for i := 0; i < 6; i++ {
			if err := s.IncrementFailCounts([]int64{id}); err != nil {
				t.Fatalf("escalate fail count: %v", err)
			}
		}
	})

	out, code := runIssue178Check(t, dir, "wordcount -Z --document sample_chapter.txt --format summary --mode detailed")
	if code != 2 || !strings.Contains(out, `"decision":"block"`) {
		t.Errorf("pending still carrying the second blamed option -Z must hard-block, exit = %d, out = %q", code, out)
	}

	out, code = runIssue178Check(t, dir, "wordcount --document sample_chapter.txt --format summary --mode detailed")
	if code == 2 || strings.Contains(out, `"decision":"block"`) {
		t.Errorf("pending with both blamed options removed must NOT hard-block, exit = %d, out = %q", code, out)
	}
}

// TestIssue178OperandAfterDashDashIsNotAnOption guards the 5.2 F6 finding:
// "-C" behind "--" is an operand, not an option, so it cannot satisfy the
// stored-visibility side of the correction rule and the block stays.
func TestIssue178OperandAfterDashDashIsNotAnOption(t *testing.T) {
	if got := commandOptions("prog -- -C file"); got["-C"] {
		t.Errorf("option after -- must not be collected: %v", got)
	}
	if got := commandOptions("prog -C -- file"); !got["-C"] {
		t.Errorf("option before -- must be collected: %v", got)
	}
}

// TestIssue178InvisibleBlamedOptionStillPresentKeepsBlock guards the 5.4
// invisible-blame finding: an option the error names but the stored command
// does not visibly carry (e.g. beyond the 120-char truncation) must still be
// checked against the pending command. A pending command that removed the
// visible blamed option but still runs the invisible one keeps the block.
func TestIssue178InvisibleBlamedOptionStillPresentKeepsBlock(t *testing.T) {
	content := "Bash error: `wordcount -C --document sample_chapter.txt --format summary --mode detailed` → Unknown option: -C; unknown option --bad"
	dir := openTempStore(t, func(s *storage.Store) {
		id := insertGotcha(t, s, content, "hook_auto_learned", "")
		for i := 0; i < 6; i++ {
			if err := s.IncrementFailCounts([]int64{id}); err != nil {
				t.Fatalf("escalate fail count: %v", err)
			}
		}
	})

	out, code := runIssue178Check(t, dir, "wordcount --bad --document sample_chapter.txt --format summary --mode detailed")
	if code != 2 || !strings.Contains(out, `"decision":"block"`) {
		t.Errorf("pending still carrying the invisible blamed --bad must hard-block, exit = %d, out = %q", code, out)
	}

	out, code = runIssue178Check(t, dir, "wordcount --document sample_chapter.txt --format summary --mode detailed")
	if code == 2 || strings.Contains(out, `"decision":"block"`) {
		t.Errorf("pending with every blamed option removed must NOT hard-block, exit = %d, out = %q", code, out)
	}
}

// TestIssue178ExpansionConstructsRefuseCorrection guards the 5.4 expansion
// finding: $-expansion, brace expansion and backslash-newline continuations
// can produce the blamed option at runtime while the lexical option set
// stays empty, so the correction verdict must refuse fail-closed.
func TestIssue178ExpansionConstructsRefuseCorrection(t *testing.T) {
	for _, pending := range []string{
		"python3 -$X /tmp/wordcount_demo.py --document sample_chapter.txt --format summary",
		"python3 {-C,-I} /tmp/wordcount_demo.py --document sample_chapter.txt --format summary",
		"python3 -\\\nC /tmp/wordcount_demo.py --document sample_chapter.txt --format summary",
	} {
		if correctedCommandWithoutFailingOption(issue178GotchaContent, pending) {
			t.Errorf("pending %q uses an expansion construct and must refuse the correction verdict", pending)
		}
	}
}

// TestIssue178CorrectedCommandStillWarnsButDoesNotBlock documents the
// decided warning behaviour: a corrected command is not hard-blocked, and the
// escalated gotcha is suppressed for the call (no reminder spam about an
// option the user already removed). The call proceeds silently (exit 0).
func TestIssue178CorrectedCommandStillWarnsButDoesNotBlock(t *testing.T) {
	dir := seedIssue178Gotcha(t)

	out, code := runIssue178Check(t, dir, issue178CorrectedCommand)
	if code != 0 {
		t.Fatalf("corrected command must exit 0, exit = %d, out = %q", code, out)
	}
	if strings.Contains(out, "Unknown option: -C") {
		t.Errorf("corrected command must be suppressed, not warned about the removed option, got: %q", out)
	}
}
