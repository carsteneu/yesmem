package daemon

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/carsteneu/yesmem/internal/capfile"
)

// ScriptMeta holds one callable script within a cap.
type ScriptMeta struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`           // "tool" | "handler"
	Runtime string `json:"runtime"`        // "repl" | "bash"
	Lang    string `json:"lang,omitempty"` // code fence language tag
	Body    string `json:"body"`
	Schema  string `json:"schema,omitempty"`  // JSON schema (tool kind only)
	Sandbox string `json:"sandbox,omitempty"` // "" | "none" | "standard" | "strict"
	// AllowedHosts is the egress allowlist for the standard sandbox profile under
	// ai-jail 2.x. Empty means no egress at all.
	AllowedHosts []string `json:"allowed_hosts,omitempty"`
	Timeout      int64    `json:"timeout,omitempty"` // seconds; 0 = auto (default/llm heuristic)
}

// CapMeta holds structured metadata for a cap learning.
// Serialized as JSON in the Learning's Context field.
type CapMeta struct {
	Name        string       `json:"cap_name"`
	Description string       `json:"cap_description,omitempty"`
	Scripts     []ScriptMeta `json:"cap_scripts"`
	Schema      string       `json:"cap_schema,omitempty"`       // legacy single-tool schema
	HandlerREPL string       `json:"cap_handler_repl,omitempty"` // legacy REPL handler
	HandlerBash string       `json:"cap_handler_bash,omitempty"` // legacy bash handler
	Tags        []string     `json:"cap_tags,omitempty"`
	Requires    []string     `json:"cap_requires,omitempty"`
	Version     int          `json:"cap_version"`
	// ImportedVersion is the version of the CAP.md source this row was last
	// imported from. Version counts local revisions (every save, the
	// auto-correct pass included, raises it), so it cannot answer "is this file
	// newer than what I already have from disk". Comparing a bundled file
	// against Version made every auto-correction shadow the bundle forever.
	ImportedVersion int `json:"cap_imported_version,omitempty"`
	// ImportedDigest identifies the script set that import brought. A later
	// comparison needs it to tell "the row is still what the file said" from
	// "someone changed the row after that import": the version counter cannot
	// answer that, because it also moves on a repair and on a bundle revision that
	// is lower than the local count.
	ImportedDigest string            `json:"cap_imported_digest,omitempty"`
	Tested         bool              `json:"cap_tested"`
	TestDate       string            `json:"cap_test_date,omitempty"`
	AutoActive     bool              `json:"cap_auto_active,omitempty"`
	Actions        map[string]string `json:"cap_actions,omitempty"`
	Scope          string            `json:"cap_scope,omitempty"` // "user" | "project"
	// Expose is the client surface the cap is published on. Empty keeps it out of
	// the caps MCP catalogue; "tool" publishes it as an MCP tool. It travels
	// through CAP.md so a published cap survives export and re-import.
	Expose string `json:"cap_expose,omitempty"`
	// Purpose is the text below ## Purpose. It is documentation written in the
	// file, so the row keeps it verbatim and the export writes it back; without
	// it an export replaced the author's text with the description.
	Purpose string `json:"cap_purpose,omitempty"`
	// Preamble is the text between the frontmatter and the first "## " header. The
	// CAP.md spec calls it content for the human reader and promises it survives;
	// the export used to drop it because the parser collected only named sections.
	Preamble string `json:"cap_preamble,omitempty"`
	// Sections is the file's "## " blocks in the order the file carried them.
	// Body is kept only for the sections the row does not model (Purpose,
	// Scripts, Database, Actions are rebuilt from their own fields and from the
	// live schema), so the list is what a round trip needs to stay lossless.
	Sections []CapSectionMeta `json:"cap_sections,omitempty"`
}

// CapSectionMeta is one "## " block of the source CAP.md.
type CapSectionMeta struct {
	Name string `json:"name"`
	Body string `json:"body,omitempty"`
}

// ParseCapMeta parses JSON from a Learning's Context field into CapMeta.
func ParseCapMeta(s string) (CapMeta, error) {
	if s == "" {
		return CapMeta{}, fmt.Errorf("empty cap metadata")
	}
	var meta CapMeta
	if err := json.Unmarshal([]byte(s), &meta); err != nil {
		return CapMeta{}, fmt.Errorf("parse cap metadata: %w", err)
	}
	if meta.Name == "" {
		return CapMeta{}, fmt.Errorf("cap_name is required")
	}
	meta.normalize()
	if len(meta.Scripts) == 0 {
		return CapMeta{}, fmt.Errorf("at least one script required (cap_scripts must be non-empty)")
	}
	for i, sc := range meta.Scripts {
		if sc.Name == "" {
			return CapMeta{}, fmt.Errorf("script[%d]: name is required", i)
		}
		if sc.Kind != "tool" && sc.Kind != "handler" {
			return CapMeta{}, fmt.Errorf("script %q: kind must be tool or handler, got %q", sc.Name, sc.Kind)
		}
		if sc.Runtime != "repl" && sc.Runtime != "bash" {
			return CapMeta{}, fmt.Errorf("script %q: runtime must be repl or bash, got %q", sc.Name, sc.Runtime)
		}
		switch sc.Sandbox {
		case "", "none", "standard", "strict":
		default:
			return CapMeta{}, fmt.Errorf("script %q: sandbox must be none, standard, or strict, got %q", sc.Name, sc.Sandbox)
		}
		for _, host := range sc.AllowedHosts {
			if err := capfile.ValidateHost(host); err != nil {
				return CapMeta{}, fmt.Errorf("script %q: %w", sc.Name, err)
			}
		}
		if sc.Body == "" {
			return CapMeta{}, fmt.Errorf("script %q: body is required", sc.Name)
		}
	}
	// One value publishes a cap. An unknown value is refused rather than read as
	// "not published": the catalogue asks this on every poll, and a typo would
	// otherwise stay invisible in both directions.
	if meta.Expose != "" && meta.Expose != "tool" {
		return CapMeta{}, fmt.Errorf("cap_expose %q must be tool", meta.Expose)
	}
	if err := ValidateCapSections(meta.Sections); err != nil {
		return CapMeta{}, err
	}
	return meta, nil
}

// maxCapDocBytes bounds a single piece of stored documentation. It is the reader's
// own bound: a file larger than capfile's limit cannot be read back. The whole
// render is bounded separately at save time — this is not the hard stop.
const maxCapDocBytes = 4 << 20

// ValidateCapSections refuses a section list Render cannot replay faithfully: a
// name that would come back as a different section, a body on a modelled name
// (that text is never written back), a body that opens a section of its own, a
// modelled name twice, or a list too large for the file to be readable again.
func ValidateCapSections(sections []CapSectionMeta) error {
	total := 0
	modelled := map[string]bool{}
	for i, s := range sections {
		if s.Name == "" {
			return fmt.Errorf("cap_sections[%d]: name is required", i)
		}
		// The parser trims the header it reads. A name that differs from its trimmed
		// form therefore comes back as another section — " Scripts" turns
		// documentation into script text on the next import.
		if s.Name != strings.TrimSpace(s.Name) {
			return fmt.Errorf("cap_sections[%d]: name %q must not carry surrounding space", i, s.Name)
		}
		if strings.ContainsAny(s.Name, "\r\n") {
			return fmt.Errorf("cap_sections[%d]: name %q must be one line", i, s.Name)
		}
		if s.Body != "" {
			if capfile.IsModelledSection(s.Name) {
				return fmt.Errorf("cap_sections[%d]: %q is rebuilt from its own field, it carries no body", i, s.Name)
			}
			if opensSection(s.Body) {
				return fmt.Errorf("cap_sections[%d]: %q carries a line that reads as a section header; the body would split the file", i, s.Name)
			}
		}
		if capfile.IsModelledSection(s.Name) {
			if modelled[s.Name] {
				return fmt.Errorf("cap_sections[%d]: %q occurs twice; only one slot of a modelled section can be written", i, s.Name)
			}
			modelled[s.Name] = true
		}
		total += len(s.Name) + len(s.Body)
	}
	if total > maxCapDocBytes {
		return fmt.Errorf("cap_sections: %d bytes of documentation, larger than the %d byte bound", total, maxCapDocBytes)
	}
	return nil
}

// ValidateCapPurpose refuses purpose text that a later parse would not read back as
// purpose text.
func ValidateCapPurpose(purpose string) error {
	return ValidateCapProse("purpose", purpose)
}

// ValidateCapProse bounds free text that is written back into a CAP.md between
// section headers. A "## " line in it would become a section of its own on the next
// read, and text over the bound produces a file the reader refuses.
func ValidateCapProse(what, text string) error {
	if len(text) > maxCapDocBytes {
		return fmt.Errorf("%s: %d bytes, larger than the %d byte bound", what, len(text), maxCapDocBytes)
	}
	if opensSection(text) {
		return fmt.Errorf("%s carries a line that reads as a section header; it would split the file — use a section for that", what)
	}
	return nil
}

// opensSection reports whether text carries a line the parser reads as a section
// header. Such a line is a boundary, so storing it would change the file's structure
// on the next read. A level-3 heading is content and passes.
func opensSection(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "## ") {
			return true
		}
	}
	return false
}

// ToJSON serializes CapMeta to a JSON string for storage in Learning.Context.
// The documentation is validated here as well as on read: a row is read back by
// ParseCapMeta for every export, so writing one that would not parse leaves the cap
// unloadable and the cap file un-writable.
func (m CapMeta) ToJSON() (string, error) {
	m.normalize()
	if err := ValidateCapSections(m.Sections); err != nil {
		return "", fmt.Errorf("marshal cap metadata: %w", err)
	}
	if err := ValidateCapPurpose(m.Purpose); err != nil {
		return "", fmt.Errorf("marshal cap metadata: %w", err)
	}
	if err := ValidateCapProse("preamble", m.Preamble); err != nil {
		return "", fmt.Errorf("marshal cap metadata: %w", err)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("marshal cap metadata: %w", err)
	}
	return string(b), nil
}

// HasTag returns true if the cap has the given tag (case-insensitive).
func (m CapMeta) HasTag(tag string) bool {
	lower := strings.ToLower(tag)
	for _, t := range m.Tags {
		if strings.ToLower(t) == lower {
			return true
		}
	}
	return false
}

// FindScript returns the script with the given name, or nil if not found.
func (m CapMeta) FindScript(name string) *ScriptMeta {
	for i := range m.Scripts {
		if m.Scripts[i].Name == name {
			return &m.Scripts[i]
		}
	}
	return nil
}

// ExposableScripts answers whether this cap has anything a client could call.
func (m CapMeta) ExposableScripts() bool {
	return len(m.ToolScripts()) > 0
}

// ToolScripts returns all scripts with kind="tool".
func (m CapMeta) ToolScripts() []ScriptMeta {
	var out []ScriptMeta
	for _, sc := range m.Scripts {
		if sc.Kind == "tool" {
			out = append(out, sc)
		}
	}
	return out
}

// HandlerScripts returns all scripts with kind="handler".
func (m CapMeta) HandlerScripts() []ScriptMeta {
	var out []ScriptMeta
	for _, sc := range m.Scripts {
		if sc.Kind == "handler" {
			out = append(out, sc)
		}
	}
	return out
}

func (m *CapMeta) normalize() {
	if len(m.Scripts) == 0 {
		if m.HandlerREPL != "" {
			schema := m.Schema
			if schema == "" {
				schema = "{}"
			}
			m.Scripts = append(m.Scripts, ScriptMeta{
				Name:    m.Name,
				Kind:    "tool",
				Runtime: "repl",
				Lang:    "javascript",
				Body:    m.HandlerREPL,
				Schema:  schema,
			})
		}
		if m.HandlerBash != "" {
			name := m.Name
			kind := "tool"
			schema := m.Schema
			if m.HandlerREPL != "" {
				name = m.Name + "_bash"
				kind = "handler"
				schema = ""
			} else if schema == "" {
				schema = "{}"
			}
			m.Scripts = append(m.Scripts, ScriptMeta{
				Name:    name,
				Kind:    kind,
				Runtime: "bash",
				Lang:    "bash",
				Body:    m.HandlerBash,
				Schema:  schema,
			})
		}
	}

	if m.HandlerREPL == "" {
		for _, sc := range m.Scripts {
			if sc.Runtime == "repl" && sc.Kind == "tool" {
				m.HandlerREPL = sc.Body
				if m.Schema == "" {
					m.Schema = sc.Schema
				}
				break
			}
		}
	}
	if m.HandlerBash == "" {
		for _, sc := range m.Scripts {
			if sc.Runtime == "bash" {
				m.HandlerBash = sc.Body
				if m.Schema == "" && sc.Kind == "tool" {
					m.Schema = sc.Schema
				}
				break
			}
		}
	}
	if m.Schema == "" {
		for _, sc := range m.Scripts {
			if sc.Kind == "tool" && sc.Schema != "" {
				m.Schema = sc.Schema
				break
			}
		}
	}
}
