package proxy

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// TemplateContext holds all values used to fill the SYSTEM.md template.
type TemplateContext struct {
	WorkingDir       string
	IsGitRepo        string
	Platform         string
	Shell            string
	OSVersion        string
	ModelDisplayName string
	ModelID          string
	TodayDate        string
	UserEmail        string
	ClaudeMdProject  string
	ClaudeMdUser     string
	HostAgentName    string
}

var (
	osVersionCache string
	userEmailOnce  sync.Once
	userEmailCache string
)

func init() {
	if out, err := os.ReadFile("/proc/version"); err == nil {
		parts := strings.Fields(string(out))
		if len(parts) > 3 {
			osVersionCache = strings.Join(parts[:3], " ")
		} else {
			osVersionCache = strings.TrimSpace(string(out))
		}
	}
	if osVersionCache == "" {
		osVersionCache = strings.TrimSpace(runtime.GOOS)
	}
}

func getUserEmail() string {
	userEmailOnce.Do(func() {
		userEmailCache = readUserEmailOnce()
	})
	return userEmailCache
}

func loadSystemPromptFromPath(path string) []byte {
	if path == "" {
		return nil
	}
	expanded := expandHome(path)
	b, err := os.ReadFile(expanded)
	if err != nil {
		return nil
	}
	return b
}

var modelDisplayNames = map[string]string{
	"deepseek-v4-pro":   "DeepSeek V4 Pro",
	"deepseek-v4-flash": "DeepSeek V4 Flash",
	"deepseek-chat":     "DeepSeek Chat",
	"deepseek-reasoner": "DeepSeek Reasoner",
}

func fillSystemTemplate(tpl []byte, ctx TemplateContext) []byte {
	s := string(tpl)
	s = strings.ReplaceAll(s, "{{.WorkingDir}}", ctx.WorkingDir)
	s = strings.ReplaceAll(s, "{{.IsGitRepo}}", ctx.IsGitRepo)
	s = strings.ReplaceAll(s, "{{.Platform}}", ctx.Platform)
	s = strings.ReplaceAll(s, "{{.Shell}}", ctx.Shell)
	s = strings.ReplaceAll(s, "{{.OSVersion}}", ctx.OSVersion)
	s = strings.ReplaceAll(s, "{{.ModelDisplayName}}", ctx.ModelDisplayName)
	s = strings.ReplaceAll(s, "{{.ModelID}}", ctx.ModelID)
	s = strings.ReplaceAll(s, "{{.TodayDate}}", ctx.TodayDate)
	s = strings.ReplaceAll(s, "{{.UserEmail}}", ctx.UserEmail)
	s = strings.ReplaceAll(s, "{{.ClaudeMdProject}}", ctx.ClaudeMdProject)
	s = strings.ReplaceAll(s, "{{.ClaudeMdUser}}", ctx.ClaudeMdUser)
	s = strings.ReplaceAll(s, "{{.HostAgentName}}", ctx.HostAgentName)
	return []byte(s)
}

func isGitRepo(dir string) string {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return "true"
	}
	return "false"
}

func shellName() string {
	if sh := os.Getenv("SHELL"); sh != "" {
		return filepath.Base(sh)
	}
	return "bash"
}

func modelDisplayName(modelID string) string {
	if name, ok := modelDisplayNames[modelID]; ok {
		return name
	}
	return modelID
}

// extractSkillBlock extracts the <available_skills>...</available_skills> block from
// the first text block in req["system"] (post-translation format).
func extractSkillBlock(req map[string]any) string {
	system, _ := req["system"].([]any)
	for _, block := range system {
		b, ok := block.(map[string]any)
		if !ok {
			continue
		}
		if typ, _ := b["type"].(string); typ != "text" {
			continue
		}
		content, _ := b["text"].(string)
		start := strings.Index(content, "<available_skills>")
		if start < 0 {
			continue
		}
		end := strings.LastIndex(content, "</available_skills>")
		if end < 0 || end <= start {
			continue
		}
		return "\n\n" + content[start:end+len("</available_skills>")]
	}
	return ""
}

// extractCodeModeBlock extracts the opencode Code Mode section (its header plus
// the rendered tool catalog) from the system block that the replacement
// overwrites. replaceFirstSystemBlock overwrites a whole block, and opencode
// joins its agent prompt and every instruction — the catalog among them — into
// one system message, so the catalog is gone unless it is pulled out first.
// Mirrors extractSkillBlock, except for the block scope: a catalog in another
// block survives the replacement anyway, and copying it would append it twice.
func extractCodeModeBlock(req map[string]any) string {
	return codeModeSection(opencodeSystemText(req))
}

// opencodeSystemText returns the text of the block replaceFirstSystemBlock
// rewrites, or "" when the request has no text block.
func opencodeSystemText(req map[string]any) string {
	system, _ := req["system"].([]any)
	for _, block := range system {
		b, ok := block.(map[string]any)
		if !ok {
			continue
		}
		if typ, _ := b["type"].(string); typ != "text" {
			continue
		}
		text, _ := b["text"].(string)
		return text
	}
	return ""
}

// codeModeSectionLooksBroken reports a request that talks about Code Mode but
// carries no section the extractor understands. opencode renders three shapes:
// the header with its catalog, a one-line form for an empty catalog, and nothing
// at all when Code Mode is off. A mention without either of the first two means
// the rendering changed and the catalog is being dropped — the only signal that
// shape would ever produce.
func codeModeSectionLooksBroken(req map[string]any) bool {
	text := opencodeSystemText(req)
	if !strings.Contains(text, "Code Mode") {
		return false
	}
	if strings.Contains(text, "No Code Mode tools are currently available") {
		return false
	}
	return codeModeSection(text) == ""
}

// codeModeBoundaries open the instruction parts that end the section at column 0:
// a following level-1 heading and the environment trailer. Indented lines are no
// boundary here — inside a catalog they can belong to a multi-line signature.
//
// opencode renders the catalog before its further instructions (mcp,
// references, skills, discovery, builtins — session/context.ts order), and none
// of those necessarily opens with a boundary. A part without one is carried
// along at the end of the section, which keeps its text and its place; a part
// after a boundary is dropped on replacement exactly as it was before this
// preservation, except for the skills block, which extractSkillBlock re-appends.
var codeModeBoundaries = []string{"# ", "Today's date:", "<env>"}

// skillsBlockBoundary ends the section wherever it starts. opencode renders it at
// column 0, but an indented marker must not slip into the section: it would then
// be appended a second time by extractSkillBlock.
const skillsBlockBoundary = "<available_skills>"

// codeModeSection slices the Code Mode section out of one system text. It runs
// from the "# Code Mode" line to the first line that opens a following
// instruction part (lineOpensInstructionPart), or to the end of the text when
// none follows. The catalog body carries no boundary itself: namespace and entry
// lines are "- …" and "  - …", and signature continuations start at the line
// start but never with a boundary. Lines are scanned by offset rather than
// split, because the text is the whole client system prompt.
func codeModeSection(text string) string {
	start := -1
	for off, next := 0, 0; ; off = next {
		var line string
		line, next = lineAt(text, off)
		if strings.TrimRight(line, " \t\r") == "# Code Mode" {
			start = off
			break
		}
		if next < 0 {
			return ""
		}
	}
	end := len(text)
	for off, next := start, start; ; off = next {
		line, following := lineAt(text, off)
		next = following
		if off > start && lineOpensInstructionPart(line) {
			end = off
			break
		}
		if next < 0 {
			break
		}
	}
	section := strings.TrimRight(text[start:end], " \t\r\n")
	if section == "" {
		return ""
	}
	return "\n\n" + section
}

// lineOpensInstructionPart reports whether the line starts a part opencode
// renders beside the catalog.
func lineOpensInstructionPart(line string) bool {
	for _, boundary := range codeModeBoundaries {
		if strings.HasPrefix(line, boundary) {
			return true
		}
	}
	return strings.HasPrefix(strings.TrimLeft(line, " \t"), skillsBlockBoundary)
}

// lineAt returns the line starting at off, without its line break, and the
// offset of the following line, or -1 when off is in the last line.
func lineAt(text string, off int) (string, int) {
	if i := strings.IndexByte(text[off:], '\n'); i >= 0 {
		return strings.TrimSuffix(text[off:off+i], "\r"), off + i + 1
	}
	return text[off:], -1
}

func replaceFirstSystemBlock(req map[string]any, content string) {
	system, _ := req["system"].([]any)
	for i, block := range system {
		b, ok := block.(map[string]any)
		if !ok {
			continue
		}
		if typ, _ := b["type"].(string); typ == "text" {
			system[i] = map[string]any{
				"type": "text",
				"text": content,
			}
			return
		}
	}
}

// --- helpers ---

func expandHome(path string) string {
	if path == "" {
		return ""
	}
	if strings.HasPrefix(path, "~/") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, path[2:])
	}
	if path == "~" {
		home, _ := os.UserHomeDir()
		return home
	}
	return path
}

func readUserEmailOnce() string {
	out, err := exec.Command("git", "config", "--global", "user.email").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func readFileSafe(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readOSVersion() string {
	return osVersionCache
}

// buildSystemContextOpts configures buildSystemContext.
type buildSystemContextOpts struct {
	WorkingDir       string
	ModelID          string
	ModelDisplayName string
	HostAgentName    string
}

// buildSystemContext assembles a TemplateContext from runtime values.
func buildSystemContext(opts buildSystemContextOpts) TemplateContext {
	if opts.HostAgentName == "" {
		opts.HostAgentName = "OpenCode"
	}
	ctx := TemplateContext{
		WorkingDir:       opts.WorkingDir,
		ModelID:          opts.ModelID,
		ModelDisplayName: opts.ModelDisplayName,
		HostAgentName:    opts.HostAgentName,
		TodayDate:        time.Now().Format("2006-01-02"),
		Platform:         runtime.GOOS,
		Shell:            shellName(),
		OSVersion:        osVersionCache,
		UserEmail:        getUserEmail(),
		IsGitRepo:        isGitRepo(opts.WorkingDir),
	}
	if opts.WorkingDir != "" {
		ctx.ClaudeMdProject = readFileSafe(filepath.Join(opts.WorkingDir, "CLAUDE.md"))
	}
	ctx.ClaudeMdUser = readFileSafe(expandHome("~/.claude/CLAUDE.md"))
	return ctx
}

// resolveSystemTemplate selects the appropriate template for a model.
// Checks modelTemplates for substring match (longest key first), falls back to default.
func (s *Server) resolveSystemTemplate(model string) []byte {
	if s.modelTemplates == nil || len(s.modelTemplates) == 0 {
		return s.customSystemPrompt
	}
	modelLower := strings.ToLower(model)
	var bestKey string
	for key := range s.modelTemplates {
		if strings.Contains(modelLower, strings.ToLower(key)) {
			if len(key) > len(bestKey) {
				bestKey = key
			}
		}
	}
	if bestKey != "" {
		if tpl, ok := s.modelTemplates[bestKey]; ok && tpl != nil {
			return tpl
		}
	}
	return s.customSystemPrompt
}

// projectSystemPromptPath returns the project-local system prompt template path.
func projectSystemPromptPath(projectDir string) string {
	return filepath.Join(projectDir, ".yesmem", "SYSTEM.md")
}

// resolveSystemTemplateForDir selects the appropriate template for a model,
// preferring a project-local .yesmem/SYSTEM.md override when present.
func (s *Server) resolveSystemTemplateForDir(projectDir, model string) []byte {
	if projectDir != "" {
		if tpl := loadSystemPromptFromPath(projectSystemPromptPath(projectDir)); tpl != nil {
			return tpl
		}
	}
	return s.resolveSystemTemplate(model)
}
