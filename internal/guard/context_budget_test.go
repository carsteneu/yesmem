package guard

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
)

// The adapter builds the context, the core truncates it. Two constants that must be equal: while the core sat
// at 4000 against the adapter's 10000, every tools question silently lost 60 % of its context — including the
// user message that the verdict is judged against — and the only trace was a "truncated" flag.
func TestContextBudgetMatchesTheAdapter(t *testing.T) {
	path := filepath.Join("..", "..", "plugins", "opencode-yesmem-v2", "tools_guard.ts")
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the adapter: %v", err)
	}
	match := regexp.MustCompile(`MAX_TOOLS_CONTEXT_CHARS\s*=\s*(\d+)`).FindSubmatch(source)
	if match == nil {
		t.Fatalf("the adapter no longer declares MAX_TOOLS_CONTEXT_CHARS")
	}
	adapterBudget, err := strconv.Atoi(string(match[1]))
	if err != nil {
		t.Fatalf("parse the adapter budget: %v", err)
	}

	if maxContextChars != adapterBudget {
		t.Fatalf("core budget = %d, adapter budget = %d: one of them truncates the other's work",
			maxContextChars, adapterBudget)
	}
	if maxContextChars < 10000 {
		t.Errorf("context budget = %d, want at least 10000: a requirement sentence does not fit in less",
			maxContextChars)
	}
}

// truncateContext still has to cut, or the untrusted addendum can inflate the prompt.
func TestTruncateContextStillCutsAtTheBudget(t *testing.T) {
	long := ""
	for i := 0; i < maxContextChars; i++ {
		long += "x"
	}
	long += "TAIL"

	got, truncated := truncateContext(long)
	if !truncated {
		t.Fatal("truncated = false although the input exceeds the budget")
	}
	if len(got) != maxContextChars {
		t.Fatalf("kept %d characters, want %d", len(got), maxContextChars)
	}
}
