package guard

import (
	"strings"
	"testing"
)

// The advisor recommended yesmem code tools for files in the opencode fork, which is not indexed: following the
// advice found nothing. The roots are the daemon's knowledge, and without them the prompt cannot tell where the
// catalogue answers at all.
func TestToolsSubjectNamesTheIndexedRoots(t *testing.T) {
	req := Request{
		Purpose:      PurposeTools,
		IndexedRoots: []string{"/home/tester/memory/yesmem", "/var/www/html/ccm19/ccm19_webpage"},
	}

	subject := buildToolsSubject(req)
	for _, want := range []string{"INDEXED", "/home/tester/memory/yesmem", "/var/www/html/ccm19/ccm19_webpage"} {
		if !strings.Contains(subject, want) {
			t.Errorf("the subject does not mention %q:\n%s", want, subject)
		}
	}
}

// An installation with no indexed project must not carry an empty heading: a block that says "nothing" reads
// like a failure and costs tokens on every call.
func TestToolsSubjectOmitsTheRootsWhenNoneAreIndexed(t *testing.T) {
	subject := buildToolsSubject(Request{Purpose: PurposeTools})
	if strings.Contains(subject, "INDEXED") {
		t.Errorf("an empty root list still produced a block:\n%s", subject)
	}
}

// The roots sit ahead of the call, like every other "what exists" part of the subject.
func TestToolsSubjectKeepsTheCallLast(t *testing.T) {
	req := Request{
		Purpose:      PurposeTools,
		IndexedRoots: []string{"/repo"},
		Caps:         "proxy_health — proxy health report",
		Tool:         "Bash",
		ToolInput:    []byte(`{"command":"grep -r foo /repo"}`),
	}

	subject := buildToolsSubject(req)
	roots := strings.Index(subject, "INDEXED")
	call := strings.Index(subject, "PROPOSED CALL")
	if roots < 0 || call < 0 || roots > call {
		t.Fatalf("order is wrong (roots at %d, call at %d):\n%s", roots, call, subject)
	}
}
