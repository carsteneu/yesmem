package skills

import (
	"os"
	"strings"
	"testing"
)

// --no-push is a delivery form the agent has to know before Phase 7, and the
// command copy is what a /yesloop invocation reads. A skill that documents the
// option while the command copy does not produces reports the gate refuses —
// the drift that stalled a whole loop in the 2026-08 quality run (#87851).
func TestBothYesloopCopiesDocumentNoPush(t *testing.T) {
	for _, path := range []string{yesloopSkillPath, los57dOpencodeCommandCopy} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		doc := string(data)
		for _, want := range []string{
			"--no-push",
			"[PUSH: no]",
			"a failed push is not a declined push",
		} {
			if !strings.Contains(doc, want) {
				t.Errorf("%s: does not name %q", path, want)
			}
		}
	}
}
