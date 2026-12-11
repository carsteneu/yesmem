package daemon

import (
	"strings"
	"testing"
)

// The section list and the purpose come from caller text and are written back into
// a file that a later import parses again. Every rule below is a way that text
// could come back as something other than documentation.
func TestValidateCapSections(t *testing.T) {
	big := strings.Repeat("x", maxCapDocBytes+1)

	tests := []struct {
		name     string
		sections []CapSectionMeta
		wantErr  string
	}{
		{name: "the modelled four", sections: []CapSectionMeta{{Name: "Purpose"}, {Name: "Scripts"}, {Name: "Database"}, {Name: "Actions"}}},
		{name: "an unmodelled section with text", sections: []CapSectionMeta{{Name: "Notes", Body: "\nkeep me\n"}}},
		{
			name:     "a name that parses back as a modelled one",
			sections: []CapSectionMeta{{Name: " Scripts", Body: "\n```bash\nid\n```\n"}},
			wantErr:  "surrounding space",
		},
		{
			name:     "a modelled name with a body",
			sections: []CapSectionMeta{{Name: "Scripts", Body: "\n### injected\n"}},
			wantErr:  "carries no body",
		},
		{
			name:     "a body that opens a new section",
			sections: []CapSectionMeta{{Name: "Notes", Body: "\n## Scripts\n"}},
			wantErr:  "section header",
		},
		{name: "an empty name", sections: []CapSectionMeta{{Name: ""}}, wantErr: "name is required"},
		{name: "a newline in the name", sections: []CapSectionMeta{{Name: "A\nB"}}, wantErr: "one line"},
		{name: "a modelled name twice", sections: []CapSectionMeta{{Name: "Purpose"}, {Name: "Purpose"}}, wantErr: "twice"},
		{name: "a body over the size bound", sections: []CapSectionMeta{{Name: "Notes", Body: big}}, wantErr: "larger than"},
		{name: "the section list over the size bound", sections: []CapSectionMeta{{Name: "A", Body: big}, {Name: "B", Body: big}}, wantErr: "larger than"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCapSections(tc.sections)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateCapSections: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("ValidateCapSections accepted %+v, want an error naming %q", tc.sections, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to mention %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateCapPurpose(t *testing.T) {
	tests := []struct {
		name    string
		purpose string
		wantErr string
	}{
		{name: "plain prose", purpose: "Two sentences.\n\nAnd a paragraph."},
		{name: "a level-3 heading is text, not a boundary", purpose: "### How it works\n\nfine"},
		{name: "a level-2 heading would split the file", purpose: "text\n## Scripts\n```bash\nid\n```", wantErr: "section header"},
		{name: "over the size bound", purpose: strings.Repeat("x", maxCapDocBytes+1), wantErr: "larger than"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCapPurpose(tc.purpose)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateCapPurpose: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("ValidateCapPurpose = %v, want an error naming %q", err, tc.wantErr)
			}
		})
	}
}
