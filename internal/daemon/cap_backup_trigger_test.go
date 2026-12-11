package daemon

import (
	"errors"
	"testing"

	"github.com/carsteneu/yesmem/internal/capfile"
)

// capFileDropsContent is the only thing standing between a rewrite and text the
// row cannot bring back. Each case below is a loss it has to catch, or a harmless
// difference it must not fire on (a backup on every routine export would bury the
// real ones).
func TestCapFileDropsContent(t *testing.T) {
	next := &capfile.CapFile{
		Purpose:  "the row's text",
		Sections: []capfile.Section{{Name: "Purpose"}, {Name: "Scripts"}},
	}
	withNotes := &capfile.CapFile{
		Purpose:  "the row's text",
		Sections: []capfile.Section{{Name: "Purpose"}, {Name: "Scripts"}, {Name: "Notes", Body: "\nkeep me\n"}},
	}

	tests := []struct {
		name      string
		diskData  []byte
		disk      *capfile.CapFile
		parseErr  error
		wantDrops bool
	}{
		{name: "no file, nothing to lose", diskData: nil, wantDrops: false},
		{name: "the file the row renders", diskData: []byte("x"), disk: next, wantDrops: false},
		{name: "unparseable file", diskData: []byte("x"), disk: nil, parseErr: errors.New("bad frontmatter"), wantDrops: true},
		{name: "purpose the row lacks", diskData: []byte("x"), disk: &capfile.CapFile{Purpose: "hand written", Sections: next.Sections}, wantDrops: true},
		{name: "extra section", diskData: []byte("x"), disk: withNotes, wantDrops: true},
		{name: "different order", diskData: []byte("x"), disk: &capfile.CapFile{Purpose: "the row's text", Sections: []capfile.Section{{Name: "Scripts"}, {Name: "Purpose"}}}, wantDrops: true},
		{name: "unmodelled body changed", diskData: []byte("x"), disk: &capfile.CapFile{Purpose: "the row's text", Sections: []capfile.Section{{Name: "Purpose"}, {Name: "Scripts"}, {Name: "Notes", Body: "\nsomething else\n"}}}, wantDrops: true},
		{
			name:     "modelled body is rebuilt, not compared",
			diskData: []byte("x"),
			// The parsed file carries the script text in its Scripts body; the row's
			// CapFile carries a name only, because the text lives in cap_scripts.
			disk:      &capfile.CapFile{Purpose: "the row's text", Sections: []capfile.Section{{Name: "Purpose"}, {Name: "Scripts", Body: "\n### run\n```bash\necho hi\n```\n"}}},
			wantDrops: false,
		},
		{name: "preamble the row lacks", diskData: []byte("x"), disk: &capfile.CapFile{Purpose: "the row's text", Preamble: "hand written intro", Sections: next.Sections}, wantDrops: true},
		{
			name:     "a Database section the row has no DDL for",
			diskData: []byte("x"),
			// Render drops the section when the live schema reports nothing, and the
			// stored row keeps only the slot — the DDL text would go without a copy.
			disk:      &capfile.CapFile{Purpose: "the row's text", Sections: []capfile.Section{{Name: "Purpose"}, {Name: "Scripts"}, {Name: "Database", Body: "\n```sql\nCREATE TABLE old (id TEXT);\n```\n"}}},
			wantDrops: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := capFileDropsContent(tc.diskData, tc.disk, tc.parseErr, next)
			if got != tc.wantDrops {
				t.Errorf("capFileDropsContent = %v, want %v", got, tc.wantDrops)
			}
		})
	}
}
