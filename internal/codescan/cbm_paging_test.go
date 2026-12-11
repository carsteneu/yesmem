package codescan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// CBM 0.12.1 pages a result at 200 rows and says so: has_more, truncation_reason
// page_limit (or output_budget), next_offset. The scanner read one page and took it
// for the answer, so a repo with 2167 files scanned as 227 and the symbol list held 24
// entries — silently, with no error. The queries now follow next_offset to the end.
func TestCBMQueryFollowsPages(t *testing.T) {
	bin := writePagingFakeCBM(t)

	rows, err := cbmQuery(bin, "proj", "MATCH (f:File) RETURN f.file_path")
	if err != nil {
		t.Fatalf("cbmQuery: %v", err)
	}

	var got []string
	for _, row := range rows {
		got = append(got, row[0].(string))
	}
	if got := strings.Join(got, ","); got != "internal/proxy/one.go,internal/proxy/two.go,internal/other/leaf.go" {
		t.Fatalf("rows = %v, want the three of both pages", got)
	}
}

// A page carries its own reference table; the ids are page-local, so a row of page two
// must resolve against page two's table and never against page one's.
func TestCBMQueryResolvesEachPagesOwnReferences(t *testing.T) {
	bin := writePagingFakeCBM(t)

	rows, err := cbmQuery(bin, "proj", "MATCH (f:File) RETURN f.file_path")
	if err != nil {
		t.Fatalf("cbmQuery: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	// The fake's second page names its path through its own table (@0 there is
	// "internal/other/"), while page one's @0 is "internal/proxy/".
	if got := rows[2][0]; got != "internal/other/leaf.go" {
		t.Fatalf("page-2 row = %v, want the page-2 prefix internal/other/leaf.go", got)
	}
}

// A page that only claims more without naming where would loop forever; the query stops
// and keeps what it has instead of hanging the caller.
func TestCBMQueryStopsWhenAPageNamesNoOffset(t *testing.T) {
	bin := writeFakeCBMScript(t, `#!/bin/bash
printf '%s\n' '{"content":[{"type":"text","text":"rows: 1  (cols: p)\n  a\nhas_more: true\n"}]}'
`)

	rows, err := cbmQuery(bin, "proj", "q")
	if err != nil {
		t.Fatalf("cbmQuery: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want the one page it could read", len(rows))
	}
}

// writePagingFakeCBM answers page one with a reference table and hands out page two.
func writePagingFakeCBM(t *testing.T) string {
	t.Helper()
	return writeFakeCBMScript(t, `#!/bin/bash
case "$*" in
*"--offset 2"*)
	printf '%s\n' '{"content":[{"type":"text","text":"rows_refs: 1  (cols: id prefix)\n  0 internal/other/\nrows_ref_rule: @N+suffix=prefix+suffix\nrows: 1  (cols: p)\n  @0+leaf.go\nhas_more: false\n"}]}'
	;;
*)
	printf '%s\n' '{"content":[{"type":"text","text":"rows_refs: 1  (cols: id prefix)\n  0 internal/proxy/\nrows_ref_rule: @N+suffix=prefix+suffix\nrows: 2  (cols: p)\n  @0+one.go\n  @0+two.go\nhas_more: true\nnext_offset: 2\n"}]}'
	;;
esac
`)
}

// writeFakeCBMScript writes an executable script and returns its path.
func writeFakeCBMScript(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "codebase-memory-mcp")
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatalf("write fake: %v", err)
	}
	return path
}
