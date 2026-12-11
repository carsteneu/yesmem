package capfile

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type CapFile struct {
	Name        string
	Description string
	Version     int
	Tags        []string
	Scope       string // "user" | "project"
	Tested      bool
	AutoActive  bool
	// Expose names the client surface a cap is published on. Empty means the
	// cap is reachable only through execute_cap and the scheduler; "tool" is
	// the one value that publishes it as an MCP tool (yesmem_caps).
	Expose  string
	Purpose string
	// Preamble is the text between the frontmatter and the first "## " header. The
	// spec calls it content for the human reader and promises it is preserved; the
	// export used to drop it because the parser only collected named sections.
	Preamble    string
	Scripts     []Script
	DatabaseSQL string
	Requires    []string
	Actions     map[string]string
	// Sections is every "## " block of the file in the order the file carried
	// them. Only Purpose, Scripts, Database and Actions are modelled as fields;
	// the rest survive verbatim, because a cap's documentation is written in the
	// file and an export that regenerates the others deletes it (the reddit and
	// telegram CAP.md lost their Purpose text exactly that way).
	Sections   []Section
	SourcePath string
}

// Section is one "## " block. Body is the raw text below the header, as read;
// Render ignores it for the modelled names — those come from their fields, and
// ## Database is regenerated from the live schema.
type Section struct {
	Name string
	Body string
}

// IsModelledSection reports whether Render rebuilds this section from a field
// instead of writing the text the file carried.
func IsModelledSection(name string) bool {
	switch name {
	case "Purpose", "Scripts", "Database", "Actions":
		return true
	}
	return false
}

type Script struct {
	Name    string
	Kind    string // "tool" | "handler"
	Runtime string // "repl" | "bash"
	Lang    string // raw code-fence language tag
	Body    string
	Schema  string // JSON schema (tool kind only)
	Sandbox string // "none" | "standard" | "strict" | "" (inherit)
	// AllowedHosts is the script's egress allowlist for the standard sandbox
	// profile under ai-jail 2.x (comma-separated in the metadata block). Empty
	// means no egress at all.
	AllowedHosts []string
	Timeout      int64 // seconds; 0 = auto (default/llm heuristic)
}

type frontmatter struct {
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Version     int      `yaml:"version"`
	Tags        []string `yaml:"tags"`
	Scope       string   `yaml:"scope"`
	Requires    []string `yaml:"requires"`
	Tested      bool     `yaml:"tested"`
	AutoActive  bool     `yaml:"auto_active"`
	Expose      string   `yaml:"expose"`
}

var (
	namePattern         = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	dangerousSQLPattern = regexp.MustCompile(`(?i)\b(DROP|ALTER|INSERT|UPDATE|DELETE|GRANT|REVOKE|ATTACH|DETACH|PRAGMA|VACUUM)\b`)
	safeSQLPattern      = regexp.MustCompile(`(?i)^\s*CREATE\s+(TABLE|INDEX|VIEW|TRIGGER)\s+(IF\s+NOT\s+EXISTS\s+)?`)
	metadataLinePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*:.*$`)
)

var knownMetadataKey = map[string]bool{
	"kind":          true,
	"runtime":       true,
	"schema":        true,
	"sandbox":       true,
	"allowed_hosts": true,
	"timeout":       true,
}

// SplitHostList parses a comma-separated egress allowlist. Empty entries are
// dropped, so an unset field yields no hosts (= no egress).
func SplitHostList(value string) []string {
	var hosts []string
	for _, part := range strings.Split(value, ",") {
		if host := strings.TrimSpace(part); host != "" {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

// ValidateHost rejects values ai-jail's --allow-host would not take as a host:
// it matches a hostname and its subdomains, not a URL. The accepted character
// set is deliberately narrow — a host is a hostname, never a scheme, port or
// path.
func ValidateHost(host string) error {
	if host == "" {
		return fmt.Errorf("empty allowed host")
	}
	if strings.HasPrefix(host, "-") || strings.Contains(host, "..") {
		return fmt.Errorf("invalid allowed host %q: expected a hostname", host)
	}
	for _, r := range host {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '-', r == '_':
		default:
			return fmt.Errorf("invalid allowed host %q: expected a hostname (letters, digits, '.', '-', '_'), without scheme, port, or path", host)
		}
	}
	return nil
}

// Parse reads a CAP.md with the shareable scope default.
func Parse(data []byte) (*CapFile, error) {
	return ParseWithOptions(data, Options{DefaultScope: "user"})
}

// Options carries the policies a caller resolves from configuration, so the
// package stays free of a config dependency and every call site states which
// policy it applies.
type Options struct {
	// DefaultScope is the scope a CAP.md without a scope field gets. It follows
	// from the file's location; must be "user" or "project".
	DefaultScope string
	// EnforceProjectSandbox refuses a sandbox: none script on a project-scoped
	// CAP.md (config caps.enforce_project_sandbox). Off by default.
	EnforceProjectSandbox bool
}

// ParseWithDefaultScope is Parse with an explicit default for a CAP.md that
// omits the scope field. The scope is part of the file's location, so the
// scanner passes "project" for the project directory — a scope-less file there
// is project-bound.
//
// defaultScope must be "user" or "project"; anything else is refused rather
// than stored, because an unknown default would load a scope-less file below
// the project directory project-agnostic.
func ParseWithDefaultScope(data []byte, defaultScope string) (*CapFile, error) {
	return ParseWithOptions(data, Options{DefaultScope: defaultScope})
}

// ParseWithOptions is Parse with the caller's policies: the default scope for a
// file that omits one, and whether the project-scope sandbox lock applies.
func ParseWithOptions(data []byte, opts Options) (*CapFile, error) {
	defaultScope := opts.DefaultScope
	if defaultScope != "user" && defaultScope != "project" {
		return nil, fmt.Errorf("default scope must be user or project, got %q", defaultScope)
	}
	fm, body, err := splitFrontmatter(data)
	if err != nil {
		return nil, err
	}

	var meta frontmatter
	if err := yaml.Unmarshal([]byte(fm), &meta); err != nil {
		return nil, fmt.Errorf("parse frontmatter: %w", err)
	}

	if meta.Name == "" {
		return nil, fmt.Errorf("frontmatter: name is required")
	}
	if !namePattern.MatchString(meta.Name) {
		return nil, fmt.Errorf("frontmatter: name %q must match [a-z][a-z0-9_]*", meta.Name)
	}
	if meta.Description == "" {
		return nil, fmt.Errorf("frontmatter: description is required")
	}
	if meta.Version < 0 {
		return nil, fmt.Errorf("frontmatter: version %d must not be negative", meta.Version)
	}
	if meta.Version == 0 {
		meta.Version = 1
	}
	if meta.Scope == "" {
		meta.Scope = defaultScope
	}
	// The scope decides whether the sandbox lock below applies, so an unknown
	// value must not pass as "not project": a typo would load the cap
	// project-agnostic with sandbox=none left standing.
	if meta.Scope != "user" && meta.Scope != "project" {
		return nil, fmt.Errorf("frontmatter: scope %q must be user or project", meta.Scope)
	}
	// Publishing a cap as a tool is an explicit act with exactly one value.
	// An unknown value must not read as "not published": that would hide the
	// typo behind the default and the cap would stay unreachable on purpose.
	if meta.Expose != "" && meta.Expose != "tool" {
		return nil, fmt.Errorf("frontmatter: expose %q must be tool", meta.Expose)
	}

	sections, preamble, err := parseSections(body)
	if err != nil {
		return nil, err
	}
	byName := make(map[string]string, len(sections))
	for _, s := range sections {
		byName[s.Name] = s.Body
	}

	scriptsRaw, ok := byName["Scripts"]
	if !ok {
		return nil, fmt.Errorf("Scripts section missing")
	}
	scripts, err := parseScriptsSection(scriptsRaw)
	if err != nil {
		return nil, err
	}
	if len(scripts) == 0 {
		return nil, fmt.Errorf("Scripts section: at least one ### <name> subsection required")
	}
	if err := validateScripts(scripts); err != nil {
		return nil, err
	}

	var dbSQL string
	if dbContent, ok := byName["Database"]; ok && strings.TrimSpace(dbContent) != "" {
		dbSQL, _, _, err = extractFirstCodeBlock(dbContent)
		if err != nil {
			return nil, fmt.Errorf("Database section: %w", err)
		}
		if dbSQL != "" {
			if err := validateSQL(dbSQL); err != nil {
				return nil, fmt.Errorf("Database section: %w", err)
			}
		}
	}

	requires := meta.Requires
	if len(requires) == 0 {
		requires = detectRequiresFromScripts(scripts)
	}

	if opts.EnforceProjectSandbox && meta.Scope == "project" {
		for _, sc := range scripts {
			if sc.Sandbox == "none" {
				// sc.Name included directly — this error returns from ParseWithOptions, not via parseScriptsSection's flush wrapper.
				return nil, fmt.Errorf("script %q: sandbox=none not allowed on scope=project caps (use scope=user)", sc.Name)
			}
		}
	}

	return &CapFile{
		Name:        meta.Name,
		Description: meta.Description,
		Version:     meta.Version,
		Tags:        meta.Tags,
		Scope:       meta.Scope,
		Tested:      meta.Tested,
		AutoActive:  meta.AutoActive,
		Expose:      meta.Expose,
		Purpose:     strings.TrimSpace(byName["Purpose"]),
		Preamble:    strings.TrimSpace(preamble),
		Scripts:     scripts,
		DatabaseSQL: dbSQL,
		Requires:    requires,
		Actions:     parseActions(byName["Actions"]),
		Sections:    sections,
	}, nil
}

func splitFrontmatter(data []byte) (string, string, error) {
	s := string(data)
	if !strings.HasPrefix(s, "---") {
		return "", "", fmt.Errorf("missing frontmatter (must start with ---)")
	}
	rest := s[3:]
	idx := strings.Index(rest, "\n---")
	if idx < 0 {
		return "", "", fmt.Errorf("missing frontmatter closing ---")
	}
	fm := strings.TrimSpace(rest[:idx])
	body := rest[idx+4:]
	return fm, body, nil
}

// parseSections splits the body into its "## " blocks, in file order. The list
// (not a map) is what makes an export reproducible: a section the parser does not
// model keeps its place and its text, and a name that occurs twice stays visible
// instead of being folded away.
//
// The text before the first header is returned separately: it belongs to the
// document, not to any section, and dropping it silently deleted whatever a human
// had written there.
func parseSections(body string) ([]Section, string, error) {
	var sections []Section
	var preamble strings.Builder
	var current *Section
	var buf strings.Builder

	flush := func() {
		if current != nil {
			current.Body = buf.String()
			sections = append(sections, *current)
		}
	}

	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "## ") {
			flush()
			current = &Section{Name: strings.TrimSpace(strings.TrimPrefix(line, "## "))}
			buf.Reset()
			continue
		}
		if current != nil {
			buf.WriteString(line)
			buf.WriteByte('\n')
			continue
		}
		preamble.WriteString(line)
		preamble.WriteByte('\n')
	}
	flush()
	return sections, preamble.String(), nil
}

func parseScriptsSection(content string) ([]Script, error) {
	var scripts []Script
	var currentName string
	var buf []string

	flush := func() error {
		if currentName == "" {
			return nil
		}
		sc, err := parseScriptSubsection(currentName, strings.Join(buf, "\n"))
		if err != nil {
			return fmt.Errorf("script %q: %w", currentName, err)
		}
		scripts = append(scripts, sc)
		return nil
	}

	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "### ") {
			if err := flush(); err != nil {
				return nil, err
			}
			currentName = strings.TrimSpace(strings.TrimPrefix(line, "### "))
			buf = nil
			continue
		}
		if currentName != "" {
			buf = append(buf, line)
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return scripts, nil
}

func parseScriptSubsection(name, content string) (Script, error) {
	if !namePattern.MatchString(name) {
		return Script{}, fmt.Errorf("invalid name %q: must match [a-z][a-z0-9_]*", name)
	}

	lines := strings.Split(content, "\n")
	metadata := map[string]string{}
	metaEnd := 0

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			metaEnd = i + 1
			break
		}
		if strings.HasPrefix(trimmed, "```") {
			metaEnd = i
			break
		}
		if !metadataLinePattern.MatchString(trimmed) {
			metaEnd = i
			break
		}
		kv := strings.SplitN(trimmed, ":", 2)
		key := strings.TrimSpace(kv[0])
		val := strings.TrimSpace(kv[1])
		if !knownMetadataKey[key] {
			return Script{}, fmt.Errorf("unknown metadata key %q (allowed: kind, runtime, schema, sandbox, allowed_hosts, timeout)", key)
		}
		metadata[key] = val
		metaEnd = i + 1
	}

	rest := strings.Join(lines[metaEnd:], "\n")
	body, lang, fenceCount, err := extractFirstCodeBlock(rest)
	if err != nil {
		return Script{}, err
	}
	if fenceCount == 0 {
		return Script{}, fmt.Errorf("missing code fence")
	}
	if fenceCount > 1 {
		return Script{}, fmt.Errorf("multiple code fences (only one body code block allowed per script)")
	}

	sc := Script{
		Name: name,
		Lang: lang,
		Body: body,
	}

	sc.Kind = metadata["kind"]
	if sc.Kind == "" {
		sc.Kind = "tool"
	}
	if sc.Kind != "tool" && sc.Kind != "handler" {
		return Script{}, fmt.Errorf("invalid kind %q (allowed: tool, handler)", sc.Kind)
	}

	explicitRuntime := metadata["runtime"]
	derivedRuntime := deriveRuntime(lang)
	if explicitRuntime != "" {
		if explicitRuntime != "repl" && explicitRuntime != "bash" {
			return Script{}, fmt.Errorf("invalid runtime %q (allowed: repl, bash)", explicitRuntime)
		}
		if derivedRuntime != "" && derivedRuntime != explicitRuntime {
			return Script{}, fmt.Errorf("runtime mismatch: code fence language %q implies runtime %q, but explicit runtime is %q", lang, derivedRuntime, explicitRuntime)
		}
		sc.Runtime = explicitRuntime
	} else {
		if derivedRuntime == "" {
			return Script{}, fmt.Errorf("cannot derive runtime from code fence language %q (set runtime: explicitly)", lang)
		}
		sc.Runtime = derivedRuntime
	}

	sc.Schema = metadata["schema"]
	if sc.Kind == "handler" {
		if sc.Schema != "" {
			return Script{}, fmt.Errorf("handlers cannot have a schema")
		}
	} else { // tool
		if sc.Schema == "" {
			if sc.Runtime == "repl" {
				sc.Schema = DeriveSchema(sc.Body)
			} else { // bash tool with no schema
				return Script{}, fmt.Errorf("kind: tool with runtime: bash requires explicit schema")
			}
		}
	}

	sc.Sandbox = metadata["sandbox"]
	switch sc.Sandbox {
	case "", "none", "standard", "strict":
		// ok
	default:
		return Script{}, fmt.Errorf("invalid sandbox %q (allowed: none, standard, strict)", sc.Sandbox)
	}

	sc.AllowedHosts = SplitHostList(metadata["allowed_hosts"])
	for _, host := range sc.AllowedHosts {
		if err := ValidateHost(host); err != nil {
			return Script{}, fmt.Errorf("script %q: %w", name, err)
		}
	}

	if to := strings.TrimSpace(metadata["timeout"]); to != "" {
		secs, err := strconv.ParseInt(to, 10, 64)
		if err != nil || secs <= 0 {
			return Script{}, fmt.Errorf("invalid timeout %q (must be a positive integer number of seconds)", metadata["timeout"])
		}
		sc.Timeout = secs
	}

	return sc, nil
}

func validateScripts(scripts []Script) error {
	seen := map[string]bool{}
	for _, sc := range scripts {
		if seen[sc.Name] {
			return fmt.Errorf("duplicate script name %q", sc.Name)
		}
		seen[sc.Name] = true
	}
	return nil
}

// ValidateScriptName rejects a script name that no catalog row and no
// execute_cap call can carry. The alphabet is the parser's own (namePattern), so
// a CAP.md that parses also saves through the API and vice versa; the gap this
// closes is the API path, which checked only for emptiness while
// parseScriptSubsection already refused anything outside the set.
func ValidateScriptName(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("invalid script name %q: must match [a-z][a-z0-9_]*", name)
	}
	return nil
}

func extractFirstCodeBlock(content string) (string, string, int, error) {
	lines := strings.Split(content, "\n")
	var body strings.Builder
	var lang string
	inBlock := false
	captured := false
	completedBlocks := 0

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inBlock && strings.HasPrefix(trimmed, "```") {
			inBlock = true
			if !captured {
				lang = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
			}
			continue
		}
		if inBlock && trimmed == "```" {
			inBlock = false
			completedBlocks++
			captured = true
			continue
		}
		if inBlock && !captured {
			body.WriteString(line)
			body.WriteByte('\n')
		}
	}
	if inBlock {
		return "", "", 0, fmt.Errorf("unterminated code fence")
	}
	return strings.TrimRight(body.String(), "\n"), lang, completedBlocks, nil
}

func deriveRuntime(lang string) string {
	switch strings.ToLower(lang) {
	case "javascript", "js":
		return "repl"
	case "bash", "sh", "shell":
		return "bash"
	default:
		return ""
	}
}

func validateSQL(sql string) error {
	stmts := strings.Split(sql, ";")
	for _, stmt := range stmts {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" {
			continue
		}
		if dangerousSQLPattern.MatchString(stmt) {
			return fmt.Errorf("dangerous SQL statement: %s", truncate(stmt, 60))
		}
		if !safeSQLPattern.MatchString(stmt) {
			return fmt.Errorf("only CREATE TABLE/INDEX/VIEW/TRIGGER IF NOT EXISTS allowed: %s", truncate(stmt, 60))
		}
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

var paramPattern = regexp.MustCompile(`(?:async\s+)?(?:function\s+\w+|)\s*\(\s*\{([^}]*)\}`)

var knownAdapters = []string{"file", "store", "web"}

// DetectRequires scans a single script body for adapter primitive calls.
// Kept as a package-level helper for callers that need it on a raw script string.
func DetectRequires(script string) []string {
	var found []string
	for _, name := range knownAdapters {
		if strings.Contains(script, name+"(") {
			found = append(found, name)
		}
	}
	if len(found) == 0 {
		return nil
	}
	return found
}

func detectRequiresFromScripts(scripts []Script) []string {
	seen := map[string]bool{}
	var out []string
	for _, sc := range scripts {
		for _, name := range knownAdapters {
			if !seen[name] && strings.Contains(sc.Body, name+"(") {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// DeriveSchema extracts a JSON Schema from a JavaScript function signature.
// A default literal names the parameter's type; a parameter without a default is
// required. An MCP client builds its tool call from exactly these two facts, so a
// schema that names neither leaves the model guessing.
func DeriveSchema(script string) string {
	m := paramPattern.FindStringSubmatch(script)
	if m == nil {
		return "{}"
	}
	params := splitSignatureParams(m[1])
	props := map[string]any{}
	required := []string{}
	for _, p := range params {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		parts := strings.SplitN(p, "=", 2)
		name := strings.TrimSpace(parts[0])
		if name == "" {
			continue
		}
		prop := map[string]any{}
		if len(parts) == 2 {
			applyParamDefault(prop, strings.TrimSpace(parts[1]))
		} else {
			required = append(required, name)
		}
		props[name] = prop
	}
	if len(props) == 0 {
		return "{}"
	}
	schema := map[string]any{
		"type":       "object",
		"properties": props,
		"required":   required,
	}
	out, err := json.Marshal(schema)
	if err != nil {
		// Unreachable with the literals applyParamDefault admits, but an empty
		// string would be a schema no caller can read.
		return "{}"
	}
	return string(out)
}

// deriveSchemaBeforeTypes is the derivation older binaries applied: a default became
// the property's value, with no type and no required list. It exists only to
// recognise a schema that was auto-derived back then. A row written by such a binary
// carries that string; comparing it against today's derivation alone would make
// Render emit a schema: line the CAP.md never had — and pin the weaker derivation
// into the file for good.
func deriveSchemaBeforeTypes(script string) string {
	m := paramPattern.FindStringSubmatch(script)
	if m == nil {
		return "{}"
	}
	props := map[string]any{}
	for _, p := range strings.Split(m[1], ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		parts := strings.SplitN(p, "=", 2)
		name := strings.TrimSpace(parts[0])
		prop := map[string]any{}
		if len(parts) == 2 {
			defStr := strings.TrimSpace(parts[1])
			if v, err := strconv.Atoi(defStr); err == nil {
				prop["default"] = v
			} else {
				prop["default"] = defStr
			}
		}
		props[name] = prop
	}
	if len(props) == 0 {
		return "{}"
	}
	schema := map[string]any{
		"type":       "object",
		"properties": props,
	}
	out, _ := json.Marshal(schema)
	return string(out)
}

// splitSignatureParams splits a destructuring list on the commas that separate
// parameters — not on the commas inside a string, array or object default. A
// naive split turned `{tags = [1, 2]}` into a second parameter named "2]", and
// since a parameter without a default is required, that phantom landed in the
// schema a client validates against.
func splitSignatureParams(list string) []string {
	var parts []string
	var current strings.Builder
	depth := 0
	var quote rune
	escaped := false

	for _, r := range list {
		switch {
		case quote != 0:
			if escaped {
				escaped = false
			} else if r == '\\' {
				escaped = true
			} else if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"' || r == '`':
			quote = r
		case r == '(' || r == '[' || r == '{':
			depth++
		case r == ')' || r == ']' || r == '}':
			if depth > 0 {
				depth--
			}
		case r == ',' && depth == 0:
			parts = append(parts, current.String())
			current.Reset()
			continue
		}
		current.WriteRune(r)
	}
	parts = append(parts, current.String())
	return parts
}

// applyParamDefault reads a JS default literal into the property: the literal's
// kind is the property type, its value the default. A default the deriver cannot
// read (an expression, a reference to another binding) keeps its raw text and
// claims no type — a guess would be worse than the omission.
func applyParamDefault(prop map[string]any, defStr string) {
	if defStr == "" {
		return
	}
	switch defStr {
	case "true", "false":
		prop["type"] = "boolean"
		prop["default"] = defStr == "true"
		return
	}
	if v, err := strconv.Atoi(defStr); err == nil {
		prop["type"] = "integer"
		prop["default"] = v
		return
	}
	if v, err := strconv.ParseFloat(defStr, 64); err == nil && !math.IsInf(v, 0) && !math.IsNaN(v) {
		prop["type"] = "number"
		prop["default"] = v
		return
	}
	if unquoted, ok := unquoteJSLiteral(defStr); ok {
		prop["type"] = "string"
		prop["default"] = unquoted
		return
	}
	prop["default"] = defStr
}

// unquoteJSLiteral unwraps a single- or double-quoted string literal. Both quote
// styles occur in cap scripts, and a JSON schema default has to be the string
// itself, not the source text that produced it.
func unquoteJSLiteral(s string) (string, bool) {
	if len(s) < 2 {
		return "", false
	}
	switch s[0] {
	case '"':
		if v, err := strconv.Unquote(s); err == nil {
			return v, true
		}
		return "", false
	case '\'':
		if s[len(s)-1] != '\'' {
			return "", false
		}
		inner := s[1 : len(s)-1]
		inner = strings.ReplaceAll(inner, `\'`, `'`)
		inner = strings.ReplaceAll(inner, `\\`, `\`)
		return inner, true
	}
	return "", false
}

func parseActions(raw string) map[string]string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	actions := map[string]string{}
	var currentKey string
	var currentLines []string

	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(line, "### ") {
			if currentKey != "" {
				actions[currentKey] = strings.TrimSpace(strings.Join(currentLines, "\n"))
			}
			currentKey = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(line, "### ")))
			currentLines = nil
			continue
		}
		if currentKey != "" {
			currentLines = append(currentLines, line)
		}
	}
	if currentKey != "" {
		actions[currentKey] = strings.TrimSpace(strings.Join(currentLines, "\n"))
	}
	if len(actions) == 0 {
		return nil
	}
	return actions
}

// FindScript returns the first script with the given name, or nil if not found.
func (cf *CapFile) FindScript(name string) *Script {
	for i := range cf.Scripts {
		if cf.Scripts[i].Name == name {
			return &cf.Scripts[i]
		}
	}
	return nil
}

// ToolScripts returns all scripts with kind="tool".
func (cf *CapFile) ToolScripts() []Script {
	var out []Script
	for _, sc := range cf.Scripts {
		if sc.Kind == "tool" {
			out = append(out, sc)
		}
	}
	return out
}

// HandlerScripts returns all scripts with kind="handler".
func (cf *CapFile) HandlerScripts() []Script {
	var out []Script
	for _, sc := range cf.Scripts {
		if sc.Kind == "handler" {
			out = append(out, sc)
		}
	}
	return out
}
