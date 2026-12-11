package codescan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The paging flags are what turn eleven round trips into two, and they exist only from
// 0.12. An installation that has not run the upgrade path must keep scanning, so the
// binary is asked once and the answer decides.
func TestQueryAsksForABigPageOnlyWhenTheBinaryOffersIt(t *testing.T) {
	for _, c := range []struct {
		name        string
		helpHasFlag bool
		wantFlag    bool
	}{
		{name: "0.12 knows the flag", helpHasFlag: true, wantFlag: true},
		{name: "0.10 does not", helpHasFlag: false, wantFlag: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			argsFile := filepath.Join(t.TempDir(), "args.txt")
			help := ""
			if c.helpHasFlag {
				help = `printf '%s\n' '  --max-output-tokens <integer>  Sizing hint'`
			}
			bin := writeFakeCBMScript(t, `#!/bin/bash
case "$*" in
*"--help"*)
	`+help+`
	exit 0 ;;
esac
echo "$*" >> `+argsFile+`
printf '%s\n' '{"content":[{"type":"text","text":"rows: 1  (cols: p)\n  a\nhas_more: false\n"}]}'
`)

			if _, err := cbmQuery(bin, "proj", "q"); err != nil {
				t.Fatalf("cbmQuery: %v", err)
			}
			data, err := os.ReadFile(argsFile)
			if err != nil {
				t.Fatalf("read args: %v", err)
			}
			hasFlag := strings.Contains(string(data), "--max-output-tokens")
			if hasFlag != c.wantFlag {
				t.Fatalf("--max-output-tokens passed = %v, want %v (args: %s)", hasFlag, c.wantFlag, data)
			}
		})
	}
}
