package setup

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/carsteneu/yesmem/internal/buildinfo"
	yesmemSkills "github.com/carsteneu/yesmem/skills"
	"gopkg.in/yaml.v3"
)

// rulesmdHeader is the RULES.md header section included at the top of every generated file.
const rulesmdHeader = `You are a rule enforcement system that evaluates tool calls before execution.

For each tool about to be executed, you receive:
- The tool name and its arguments
- Your recent messages for session context

You must respond with exactly ONE word:
- BLOCK   — the tool call violates a rule and must be prevented
- SUGGEST — the tool call should proceed but a skill or guideline applies
- PASS    — the tool call is compliant with all rules

## Rules
The following rules are non-negotiable. Evaluate each tool call against EVERY rule.

`

// rulesmdBestPractices contains universal, language-agnostic best practices.
// Agent-121 research will refine this list.
var rulesmdBestPractices = []string{
	"## Commits & Git",
	"Never auto-commit without explicit user instruction. Commits are the user's decision — only commit when the user explicitly asks ('commit', 'push', 'do it'). No LLM signature in commit messages.",
	"Never commit secrets, API keys, credentials, or environment files (.env) to the repository.",
	"Before git push: verify the test suite passed (`make test` or equivalent).",
	"Implementation must happen on a feature branch, never directly on main. Check with `git symbolic-ref HEAD` before editing.",
	"Use Conventional Commits: `feat:`, `fix:`, `refactor:`, `docs:`, `test:`, `chore:` prefix. Scope optional in parentheses. No multiline subjects.",
	"",
	"## Implementation",
	"Check for relevant Skill before acting — use Skill tool BEFORE Bash/Write/Edit/Read.",
	"No workarounds — proper solution or none. Pragmatic yes, sloppy never.",
	"One concern per file — follow existing patterns in the codebase, don't invent new structures.",
	"Follow existing code conventions — mimic style, use existing libraries, never assume a library is available.",
	"Execute the user's request, not adjacent improvements. Flag adjacent issues as separate notes — never silently bundle unrelated changes.",
	"Never add comments unless explicitly asked or the code is genuinely non-obvious.",
	"Refactors must preserve API contracts. Never silently remove parameters, optional hooks, or extension points consumers may depend on.",
	"",
	"## Quality",
	"After code changes: run the test suite immediately — do not defer.",
	"Never ignore errors or warnings — find and fix the root cause.",
	"Address root causes, not symptoms. Never use `--no-verify`, silent `try/except`, or other workarounds that mask errors.",
	"Before reporting task complete: run the verification command and cite the actual output. If verification was skipped, explicitly say so — never imply success.",
	"Never claim 'all tests pass' when output shows failures.",
	"Report tool results literally — errors, empty output, and partial results must be stated exactly, not smoothed over or summarized away.",
	"",
	"## BEFORE Answering / Acting",
	"ALWAYS search memory (yesmem-search, hybrid_search) before answering questions about past work, architecture, prior decisions, or before proposing fixes.",
	"At session start or returning after a break: use yesmem-orientation skill.",
	"After ANY decision, correction, gotcha, or discovery: use yesmem-remember skill.",
	"",
	"## Shell & Commands",
	"Bash commands: always single-line, chain with && or ;. No heredoc, no multiline.",
	"Timeouts belong to the command, not to the clock: give a long job a long timeout and a remote HTTP call a short one (≤30 s); never shorten a timeout and poll in a loop instead.",
	"Never manually copy binaries (e.g., `cp yesmem ~/.local/bin/`). Always use `make deploy` instead.",
	"Block destructive Bash: no `rm -rf` at all, no exception (the guard refuses it in code before any model is asked); a plain delete inside the project needs one refusal plus a repeated attempt whose comment carries an approval word (`# Freigabe: <who>`); no `git push --force` to protected branches, no `DROP TABLE` or schema migration without backup check.",
	"",
	"## Memory & Search",
	"Memory queries (search, hybrid_search, deep_search) must use German language — the knowledge base is primarily German text.",
	"",
	"## Approval & Destructive Actions",
	"Never deploy without explicit approval: make the change ready and tested, then ask.",
	"Never post comments on issues, pull requests or public platforms without asking first.",
	"Read a file before editing it; never propose changes to code you have not read.",
	"Never add, remove or downgrade a dependency without explicit approval.",
	"Never disable a check to make a command pass: no --no-verify, no skipped tests, no loosened gate.",
	"Never merge a pull request via CLI or API; the user merges.",
	"",
	"## Helper Scripts",
	"Never place helper scripts in /tmp: create a helper directory inside the project and put them there.",
}

// skillCatalogEntry represents one skill in the RULES.md YAML catalog.
type skillCatalogEntry struct {
	ID       int      `yaml:"id"`
	Skill    string   `yaml:"skill"`
	Priority string   `yaml:"priority"`
	Triggers []string `yaml:"triggers"`
	Rule     string   `yaml:"rule"`
}

// skillFrontmatter holds the YAML frontmatter of a SKILL.md file.
type skillFrontmatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

// loadSkillCatalog extracts skill YAML frontmatter from bundled skills,
// Superpowers skills (~/.cache/opencode/packages/superpowers*/), and user skills
// (~/.claude/skills/), returning deduplicated RULES.md catalog entries.
func loadSkillCatalog() ([]skillCatalogEntry, error) {
	var catalog []skillCatalogEntry
	seen := map[string]bool{}
	baseID := 25

	// 1. Bundled yesmem skills
	entries, err := yesmemSkills.BundledSkills.ReadDir("bundled-skills")
	if err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			data, err := yesmemSkills.BundledSkills.ReadFile("bundled-skills/" + e.Name() + "/SKILL.md")
			if err != nil {
				continue
			}
			fm, err := parseSkillFrontmatter(string(data))
			if err != nil || fm.Name == "" {
				continue
			}
			if seen[fm.Name] {
				continue
			}
			seen[fm.Name] = true
			catalog = append(catalog, skillCatalogEntry{
				ID: baseID, Skill: fm.Name, Priority: "MUST",
				Triggers: extractTriggers(fm.Description), Rule: fm.Description,
			})
			baseID++
		}
	}

	// 2. Superpowers skills from filesystem
	superpowersRoot := resolveSuperpowersRoot()
	if superpowersRoot != "" {
		extDir := filepath.Join(superpowersRoot, "skills")
		if dirs, err := os.ReadDir(extDir); err == nil {
			for _, d := range dirs {
				if !d.IsDir() {
					continue
				}
				data, err := os.ReadFile(filepath.Join(extDir, d.Name(), "SKILL.md"))
				if err != nil {
					continue
				}
				fm, err := parseSkillFrontmatter(string(data))
				if err != nil || fm.Name == "" {
					continue
				}
				if seen[fm.Name] {
					continue
				}
				seen[fm.Name] = true
				catalog = append(catalog, skillCatalogEntry{
					ID: baseID, Skill: fm.Name, Priority: "MUST",
					Triggers: extractTriggers(fm.Description), Rule: fm.Description,
				})
				baseID++
			}
		}
	}

	// 3. User skills (~/.claude/skills/)
	if home, err := os.UserHomeDir(); err == nil {
		userSkillsDir := filepath.Join(home, ".claude", "skills")
		if dirs, err := os.ReadDir(userSkillsDir); err == nil {
			for _, d := range dirs {
				if !d.IsDir() {
					continue
				}
				data, err := os.ReadFile(filepath.Join(userSkillsDir, d.Name(), "SKILL.md"))
				if err != nil {
					continue
				}
				fm, err := parseSkillFrontmatter(string(data))
				if err != nil || fm.Name == "" {
					continue
				}
				if seen[fm.Name] {
					continue
				}
				seen[fm.Name] = true
				catalog = append(catalog, skillCatalogEntry{
					ID: baseID, Skill: fm.Name, Priority: "MUST",
					Triggers: extractTriggers(fm.Description), Rule: fm.Description,
				})
				baseID++
			}
		}
	}

	sort.Slice(catalog, func(i, j int) bool { return catalog[i].ID < catalog[j].ID })
	return catalog, nil
}

// resolveSuperpowersRoot finds the Superpowers npm package directory.
// Searches common package manager cache directories for "superpowers@".
func resolveSuperpowersRoot() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	dirs := []string{
		filepath.Join(home, ".cache", "opencode", "packages"),
		filepath.Join(home, ".cache", "claude", "packages"),
		filepath.Join(home, ".npm", "_npx"),
	}
	for _, packagesDir := range dirs {
		ents, err := os.ReadDir(packagesDir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			if strings.HasPrefix(e.Name(), "superpowers@") {
				return filepath.Join(packagesDir, e.Name(), "node_modules", "superpowers")
			}
		}
	}
	return ""
}

// parseSkillFrontmatter extracts YAML frontmatter from a SKILL.md file.
func parseSkillFrontmatter(content string) (*skillFrontmatter, error) {
	// Frontmatter is between --- markers at the start of the file
	if !strings.HasPrefix(content, "---\n") {
		return nil, fmt.Errorf("no frontmatter")
	}

	end := strings.Index(content[4:], "\n---")
	if end < 0 {
		return nil, fmt.Errorf("unclosed frontmatter")
	}

	fmStr := content[4 : 4+end]
	var fm skillFrontmatter
	if err := yaml.Unmarshal([]byte(fmStr), &fm); err != nil {
		return nil, err
	}
	return &fm, nil
}

// extractTriggers parses trigger keywords from a skill description.
// It looks for "Trigger on" clauses and extracts the quoted/listed keywords.
func extractTriggers(desc string) []string {
	var triggers []string

	// Find "Trigger on" section
	triggerIdx := strings.Index(desc, "Trigger on")
	if triggerIdx >= 0 {
		triggerPart := desc[triggerIdx:]
		// Find the closing period or end of sentence
		if endIdx := strings.Index(triggerPart, "."); endIdx >= 0 {
			triggerPart = triggerPart[:endIdx]
		}
		// Remove the "Trigger on" prefix and split
		triggerPart = strings.TrimPrefix(triggerPart, "Trigger on")
		triggerPart = strings.TrimSpace(triggerPart)

		// Split by comma or "or"
		for _, part := range strings.FieldsFunc(triggerPart, func(r rune) bool {
			return r == ',' || r == ';'
		}) {
			part = strings.TrimSpace(part)
			// Remove quotes
			part = strings.Trim(part, `"`)
			// Remove leading "or "
			part = strings.TrimPrefix(part, "or ")
			part = strings.TrimSpace(part)
			if part != "" {
				triggers = append(triggers, part)
			}
		}
	}

	// Also extract from "Use when" pattern (Superpowers-style triggers).
	// Take the whole phrase as a single trigger — do not split by commas,
	// since these are natural-language sentences, not keyword lists.
	useIdx := strings.Index(desc, "Use when")
	if useIdx >= 0 {
		usePart := desc[useIdx:]
		// Cut at "Trigger on" boundary if present (it's the keyword list)
		if trigIdx := strings.Index(usePart, "Trigger on"); trigIdx >= 0 {
			usePart = usePart[:trigIdx]
		} else if endIdx := strings.Index(usePart, "."); endIdx >= 0 {
			usePart = usePart[:endIdx]
		}
		usePart = strings.TrimPrefix(usePart, "Use when")
		usePart = strings.TrimSpace(usePart)
		if usePart != "" {
			triggers = append(triggers, usePart)
		}
	}

	// Also derive from description keywords (common terms between
	// "description: Use when..." and "Trigger on")
	// Extract action-related words from description
	descLower := strings.ToLower(desc)
	keywordPairs := map[string][]string{
		"brainstorming":                  {"neue Funktion", "neues Feature", "neue Komponente", "Funktionalität hinzufügen", "Verhalten ändern", "kreative Arbeit", "Design", "Architektur-Änderung", "new feature", "new component", "adding functionality", "modifying behavior", "creative work", "design decision", "before implementing"},
		"test-driven-development":        {"Feature implementieren", "Bugfix", "Bug", "neues Feature", "Implementierung", "Code-Änderung", "fix", "beheben", "implementing", "write code", "TDD"},
		"systematic-debugging":           {"Bug", "Fehler", "Test schlägt fehl", "test failure", "unerwartet", "crash", "broken", "funktioniert nicht", "Fehlermeldung", "debug", "debugging"},
		"verification-before-completion": {"fertig", "done", "complete", "commit", "PR", "Pull Request", "merge", "deploy", "passing", "fixed", "verified"},
		"writing-plans":                  {"Plan", "mehrschrittig", "Architektur", "Spezifikation", "mehrere Schritte", "Multi-Step", "Implementierungsplan", "spec"},
		"yesmem-orientation":             {"where were we?", "what's open?", "wo waren wir?", "neue Session", "Projektwechsel", "zurück nach Pause", "Session-Start", "project state"},
		"yesmem-search":                  {"past work", "architecture question", "prior decision", "how does X work", "remember this approach", "earlier discussion", "previous session", "search memory"},
		"yesmem-remember":                {"remember this", "merk dir", "gotcha", "decision made", "correction", "discovery", "learned something"},
		"yesmem-config":                  {"pin this", "merk dir als Regel", "persistent instructions", "persona", "config change", "token_threshold"},
		"yesmem-cap-builder":             {"save_cap", "cap_store", "make this reusable", "build-tool", "CAP.md", "reusable tool"},
		"yesmem-docs":                    {"API behavior", "function signature", "idiomatic pattern", "docs_search", "check documentation", "indexed docs"},
		"yesmem-agents":                  {"/schwarm", "parallel work", "agent coordination", "multi-agent", "swarm", "spawn agent"},
		"yesmem-sessions":                {"last week", "yesterday session", "past conversation", "letzte Session", "last time we", "session history"},
		"subagent-driven-development":    {"implementation plan", "independent tasks", "dispatch agent", "parallel agents"},
		"dispatching-parallel-agents":    {"parallel tasks", "independent work", "no shared state", "no dependencies", "run concurrently"},
		"executing-plans":                {"execution plan", "review checkpoints", "written plan", "implement plan"},
		"finishing-a-development-branch": {"branch is ready to merge", "merge into main", "create a pull request", "finish the branch", "prepare merge", "branch is done and staged", "ready for merge or pr"},
		"receiving-code-review":          {"code review feedback", "review comments", "PR feedback", "review suggestion", "unclear feedback"},
		"requesting-code-review":         {"review my code", "check my work", "before merging", "verify requirements", "code review please"},
		"using-git-worktrees":            {"feature isolation", "isolated workspace", "git worktree", "new branch work", "parallel branch"},
		"using-superpowers":              {"starting conversation", "new session", "first message", "begin work", "fresh start"},
		"writing-skills":                 {"create skill", "write skill", "edit skill", "new skill", "update skill", "verify skill"},
		"reddit_fetch":                   {"reddit post", "reddit URL", "reddit thread", "fetch reddit", "r/"},
		"sync-to-public":                 {"sync public", "push to github", "public repo", "create PR", "pr erstellen", "pull request"},
	}

	for _, key := range sortedKeys(keywordPairs) {
		for _, kw := range keywordPairs[key] {
			if strings.Contains(descLower, kw) {
				triggers = append(triggers, kw)
			}
		}
	}

	// Deduplicate
	seen := map[string]bool{}
	var unique []string
	for _, t := range triggers {
		if !seen[t] {
			seen[t] = true
			unique = append(unique, t)
		}
	}

	return unique
}

// sortedKeys gives the keyword table a fixed iteration order. Map iteration is randomised, and the rendered
// catalogue is what the provenance digest hashes: an unordered walk writes a different file on every run, so a
// refresh could never recognise its own output as current.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// projectTypeRules maps dependency files to language-specific rules.
var projectTypeRules = map[string][]string{
	"go.mod": {
		"Go: always TDD — write tests first, then implementation (`*_test.go`).",
		"Go: use standard library over third-party dependencies when possible.",
		"Go: never use `panic` in library code — return errors.",
		"Go: one exported symbol per file is a smell — keep files focused.",
	},
	"package.json": {
		"TypeScript/JavaScript: prefer strict types, avoid `any`.",
		"TypeScript/JavaScript: one component per file, one concern per file.",
		"TypeScript/JavaScript: no unused imports or dead code — clean up before commit.",
	},
	"Cargo.toml": {
		"Rust: use `Result<T, E>` over `unwrap()` or `expect()` in library code.",
		"Rust: run `cargo clippy` and `cargo fmt` before commit.",
		"Rust: prefer `&str` over `String` for function parameters when possible.",
	},
	"pyproject.toml": {
		"Python: use type hints on all function signatures.",
		"Python: run `ruff check` and `ruff format` before commit.",
		"Python: prefer dataclasses over raw dicts for structured data.",
	},
	"requirements.txt": {
		"Python: use type hints on all function signatures.",
		"Python: run `ruff check` before commit.",
	},
}

// detectProjectType scans projectDir for known dependency files, in a fixed order so the seeded deviation
// file reads the same on every run.
func detectProjectType(projectDir string) []string {
	var types []string
	for _, file := range sortedKeys(projectTypeRules) {
		if _, err := os.Stat(filepath.Join(projectDir, file)); err == nil {
			types = append(types, file)
		}
	}
	return types
}

// rulesmdDecisionPolicy is the master's Decision Policy: what the model reads to know which rules may block,
// and what the guard parses to narrow the enforceable set. Its citations have to stay on the generated
// numbering — 1 commits, 2 secrets, 25 destructive commands, 32 PR merge — because a citation outside the
// catalogue is discarded as an invention (internal/guard/policy.go, downgradeUnknownCitation).
const rulesmdDecisionPolicy = `## Decision Policy

The guard sees one tool call and no conversation context, so it cannot tell whether the user authorised the
action this turn. Only a rule that is decidable from the call's own arguments may therefore block:

- **BLOCK** on rule 1 (an LLM signature in a commit message), rule 2 (a secret in the call), rule 25 (a
  destructive command), rule 32 (a pull request merged through a CLI or an API).
- **SUGGEST** where authorisation or external state decides: auto-commit under rule 1, the test suite before a
  push under rule 3, branch protection under rule 4, the commit message format under rule 5.
- **PASS** when no rule applies.

A project states its deviations in PROJECT_RULES.md beside its code. A rule it numbers 1000 or higher
belongs to that checkout: the model may cite it, and the guard enforces it against that text for writes.
Numbers below 1000 belong to the standard set and are stripped from the project file before you see it,
so a citation of one always means the standard rule.

`

// rulesmdProvenanceRecord matches the marker line: the version that wrote the file and what its body hashed to.
// The version is not read by this package — it names the renderer for an operator looking at the file, and the
// digest alone decides whether the file may be replaced. Without the marker "unchanged generated" and "edited by
// the operator" are indistinguishable, so the master could only ever be written once and never receive a new
// standard rule (#121017, #121015).
var rulesmdProvenanceRecord = regexp.MustCompile(`^<!-- yesmem-rules version=\S* body=sha256:([0-9a-f]{64}) -->$`)

// rulesmdProvenance is the marker's content.
type rulesmdProvenance struct {
	Body string
}

// rulesmdBodyDigest hashes the rendered body, everything the marker does not itself contain.
func rulesmdBodyDigest(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// rulesmdMarker renders the provenance line. A version carrying whitespace would break the marker's grammar and
// silently turn the master into a file nobody may refresh, so the value is folded first.
func rulesmdMarker(body string) string {
	version := strings.Join(strings.Fields(buildinfo.Version), "-")
	return "<!-- yesmem-rules version=" + version + " body=sha256:" + rulesmdBodyDigest(body) + " -->\n"
}

// splitRulesmdProvenance separates the marker from the body.
func splitRulesmdProvenance(content string) (rulesmdProvenance, string, bool) {
	marker, body, found := strings.Cut(content, "\n")
	if !found {
		return rulesmdProvenance{}, "", false
	}
	match := rulesmdProvenanceRecord.FindStringSubmatch(marker)
	if match == nil {
		return rulesmdProvenance{}, "", false
	}
	return rulesmdProvenance{Body: match[1]}, body, true
}

// provablyUnchangedGenerated reports whether the file still holds exactly the body the generator wrote.
func provablyUnchangedGenerated(content string) bool {
	provenance, body, found := splitRulesmdProvenance(content)
	if !found {
		return false
	}
	return rulesmdBodyDigest(body) == provenance.Body
}

// InstallRULESmd writes the installation's own copy of the standard rules into dataDir and returns the
// path when it wrote one.
//
// Setup calls this, and so does the migration path of "yesmem update": nothing else writes the file, so
// a machine that only ever updates would never receive a standard rule — not even the first one.
func InstallRULESmd(dataDir string) (string, error) {
	return installRULESmd(dataDir)
}

// installRULESmd writes the installation's own copy into dataDir, the file the guard enforces from
// (guard.LoadInstalledRules) and the one place the standard rules are maintained.
//
// An existing copy is replaced only when its provenance proves that nobody edited it since it was generated.
// Everything else is the operator's — a narrowed Decision Policy, an added rule, a file from before the marker
// existed — and a narrowing in particular must survive every re-run (#121015).
func installRULESmd(dataDir string) (string, error) {
	rulesPath := filepath.Join(dataDir, "RULES.md")
	body := renderRulesmdBody()
	fresh := rulesmdMarker(body) + body

	existing, err := os.ReadFile(rulesPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return rulesPath, writeRulesmdFile(rulesPath, fresh)
	case err != nil:
		// Unreadable is not absent. The file is the operator's until its provenance says otherwise, and a read
		// error must not turn into a write.
		return "", nil
	}
	if string(existing) == fresh {
		return "", nil
	}
	if !provablyUnchangedGenerated(string(existing)) {
		return "", nil
	}
	return rulesPath, writeRulesmdFile(rulesPath, fresh)
}

// seedProjectRules writes the project's deviation file when the checkout has a language to declare. It is
// deliberately narrow: a project with a complete RULES.md of its own already carries the catalogue the model
// is judged against, and a deviation file the project maintains itself is never a wizard artifact.
func seedProjectRules(projectDir string) (string, error) {
	if projectDir == "" {
		return "", nil
	}
	for _, owned := range []string{"RULES.md", "PROJECT_RULES.md"} {
		// Lstat, not Stat: a symlink is present, and writing through it is not this function's business.
		if _, err := os.Lstat(filepath.Join(projectDir, owned)); err == nil {
			return "", nil
		}
	}
	types := detectProjectType(projectDir)
	if len(types) == 0 {
		return "", nil
	}
	path := filepath.Join(projectDir, "PROJECT_RULES.md")
	return path, writeRulesmdFile(path, renderProjectRulesmd(types))
}

// renderProjectRulesmd states the detected language rules the way a deviation file reads: the detected rules are
// prose, and a rule the checkout wants to be citable is numbered in the reserved range.
func renderProjectRulesmd(types []string) string {
	var sb strings.Builder
	sb.WriteString(`# Project rules for this checkout

The standard rules live in the installation's RULES.md. This file states only where this project differs from
them.

Number a rule you want the guard to be able to BLOCK on as 1000 or higher, one line each
("1000. Never write into generated/."). The reserved range keeps it apart from the standard set: the model may
cite it, and the citation cannot be read as a standard rule of the same number. A lower number is stripped before
the model sees the line — the standard set owns those numbers.

A project rule may also block a shell command by name: write
"1001. shell-block: ^npm publish" and the guard refuses a Bash or REPL call whose command matches that
expression, before any model is asked. The pattern is a Go regular expression; one that does not compile is
ignored and named in the answer.

## Language rules detected from this checkout

`)
	for _, t := range types {
		for _, rule := range projectTypeRules[t] {
			sb.WriteString("- " + rule + "\n")
		}
	}
	sb.WriteString(`
Add this project's own deviations below. State the reason next to each one, in one line.
`)
	return sb.String()
}

// writeRulesmdFile writes a rendered document, creating its directory first. A destination that is a symlink is
// refused: os.Stat follows the link, so a checkout could ship PROJECT_RULES.md as a dangling symlink to a file the
// operator has not created yet, and the write would land there instead.
func writeRulesmdFile(rulesPath, content string) error {
	if info, err := os.Lstat(rulesPath); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink, refusing to write through it", rulesPath)
	}
	if err := os.MkdirAll(filepath.Dir(rulesPath), 0755); err != nil {
		return fmt.Errorf("create dir for RULES.md: %w", err)
	}
	if err := os.WriteFile(rulesPath, []byte(content), 0644); err != nil {
		return fmt.Errorf("write RULES.md: %w", err)
	}
	return nil
}

// renderRulesmdBody renders the standard set: header, numbered rules, Decision Policy, skill catalogue.
func renderRulesmdBody() string {
	var sb strings.Builder

	// Header
	sb.WriteString(rulesmdHeader)

	// Best Practices
	ruleNum := 1
	for _, line := range rulesmdBestPractices {
		if line == "" {
			sb.WriteString("\n")
			continue
		}
		if strings.HasPrefix(line, "## ") {
			sb.WriteString(line + "\n")
			continue
		}
		fmt.Fprintf(&sb, "%d. %s\n", ruleNum, line)
		ruleNum++
	}

	// The policy sits after the numbered set so the catalogue stays contiguous, and PromptRules lifts it into
	// its own block either way (#107412).
	sb.WriteString("\n")
	sb.WriteString(rulesmdDecisionPolicy)

	// Skill Catalog
	catalog, err := loadSkillCatalog()
	if err == nil && len(catalog) > 0 {
		sb.WriteString("## Skill Catalog\n")
		sb.WriteString("# Generated from bundled skills. Triggers match user intent.\n")
		sb.WriteString("rules:\n")

		for _, entry := range catalog {
			triggersYAML := marshalTriggersYAML(entry.Triggers)
			fmt.Fprintf(&sb, "  - id: %d\n", entry.ID)
			fmt.Fprintf(&sb, "    skill: %s\n", entry.Skill)
			fmt.Fprintf(&sb, "    priority: %s\n", entry.Priority)
			fmt.Fprintf(&sb, "    triggers: %s\n", triggersYAML)
			fmt.Fprintf(&sb, "    rule: \"%s\"\n", escapeYAMLString(entry.Rule))
		}
	}

	return sb.String()
}

// marshalTriggersYAML returns a YAML-safe string representation of a trigger list.
func marshalTriggersYAML(triggers []string) string {
	if len(triggers) == 0 {
		return "[]"
	}
	quoted := make([]string, len(triggers))
	for i, t := range triggers {
		quoted[i] = escapeYAMLBracketString(t)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// escapeYAMLBracketString escapes a string for use inside YAML brackets.
func escapeYAMLBracketString(s string) string {
	// Simple escaping: wrap in quotes, escape internal quotes
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	return "\"" + s + "\""
}

// escapeYAMLString escapes a string for use as a YAML double-quoted value.
func escapeYAMLString(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}
