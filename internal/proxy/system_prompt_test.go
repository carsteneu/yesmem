package proxy

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestFillSystemTemplate_NewPlaceholders(t *testing.T) {
	tmpl := []byte("Date:{{.TodayDate}} Email:{{.UserEmail}} Host:{{.HostAgentName}}\n" +
		"ProjectMd:{{.ClaudeMdProject}} UserMd:{{.ClaudeMdUser}}")
	ctx := TemplateContext{
		TodayDate:       "2026-05-20",
		UserEmail:       "x@y.de",
		HostAgentName:   "Claude Code",
		ClaudeMdProject: "# Rules",
		ClaudeMdUser:    "# User Pref",
	}
	out := string(fillSystemTemplate(tmpl, ctx))
	if !strings.Contains(out, "Date:2026-05-20") {
		t.Errorf("missing TodayDate in output: %s", out)
	}
	if !strings.Contains(out, "Email:x@y.de") {
		t.Errorf("missing UserEmail in output: %s", out)
	}
	if !strings.Contains(out, "Host:Claude Code") {
		t.Errorf("missing HostAgentName in output: %s", out)
	}
	if !strings.Contains(out, "ProjectMd:# Rules") {
		t.Errorf("missing ClaudeMdProject in output: %s", out)
	}
	if !strings.Contains(out, "UserMd:# User Pref") {
		t.Errorf("missing ClaudeMdUser in output: %s", out)
	}
	if strings.Contains(out, "{{.") {
		t.Errorf("unfilled placeholder in output: %s", out)
	}
}

func TestFillSystemTemplate_EmptyFieldsLeaveNothing(t *testing.T) {
	tmpl := []byte("X{{.ClaudeMdProject}}Y{{.ClaudeMdUser}}Z")
	out := string(fillSystemTemplate(tmpl, TemplateContext{}))
	if out != "XYZ" {
		t.Errorf("expected empty fields to produce no output, got: %s", out)
	}
}

func TestFillSystemTemplate_UnknownModelOld(t *testing.T) {
	tpl := []byte("Model: {{.ModelDisplayName}}")
	got := string(fillSystemTemplate(tpl, TemplateContext{ModelID: "unknown-model", ModelDisplayName: "unknown-model"}))
	if !strings.Contains(got, "unknown-model") {
		t.Errorf("expected raw model ID for unknown model, got: %s", got)
	}
}

func TestFillSystemTemplateOld(t *testing.T) {
	tpl := []byte(`Working dir: {{.WorkingDir}}
Git: {{.IsGitRepo}}
Platform: {{.Platform}}
Shell: {{.Shell}}
OS Version: {{.OSVersion}}
Model: {{.ModelDisplayName}}
Model ID: {{.ModelID}}`)

	got := fillSystemTemplate(tpl, TemplateContext{
		WorkingDir:       "/home/test/project",
		IsGitRepo:        "false",
		Platform:         runtime.GOOS,
		Shell:            "bash",
		OSVersion:        osVersionCache,
		ModelID:          "deepseek-v4-pro",
		ModelDisplayName: "DeepSeek V4 Pro",
	})
	sgot := string(got)

	if !strings.Contains(sgot, "Working dir: /home/test/project") {
		t.Errorf("missing WorkingDir: %s", sgot)
	}
	if !strings.Contains(sgot, "Model: DeepSeek V4 Pro") {
		t.Errorf("missing ModelDisplayName: %s", sgot)
	}
	if !strings.Contains(sgot, "Model ID: deepseek-v4-pro") {
		t.Errorf("missing ModelID: %s", sgot)
	}
	if !strings.Contains(sgot, "Platform: "+runtime.GOOS) {
		t.Errorf("missing Platform: %s", sgot)
	}
	if !strings.Contains(sgot, "Git:") {
		t.Errorf("missing IsGitRepo: %s", sgot)
	}
	if !strings.Contains(sgot, "Shell:") {
		t.Errorf("missing Shell: %s", sgot)
	}
	if !strings.Contains(sgot, "OS Version:") {
		t.Errorf("missing OSVersion: %s", sgot)
	}
	if strings.Contains(sgot, "{{.") {
		t.Errorf("unfilled placeholder in output: %s", sgot)
	}
}

func TestFillSystemTemplate_UnknownModel(t *testing.T) {
	tpl := []byte("Model: {{.ModelDisplayName}}")
	got := string(fillSystemTemplate(tpl, TemplateContext{ModelID: "unknown-model", ModelDisplayName: "unknown-model"}))
	if !strings.Contains(got, "unknown-model") {
		t.Errorf("expected raw model ID for unknown model, got: %s", got)
	}
}

func TestLoadSystemPromptFromPath_Missing(t *testing.T) {
	got := loadSystemPromptFromPath("/nonexistent/path")
	if got != nil {
		t.Error("expected nil for missing file")
	}
}

func TestModelDisplayName(t *testing.T) {
	if n := modelDisplayName("deepseek-v4-pro"); n != "DeepSeek V4 Pro" {
		t.Errorf("got %q", n)
	}
	if n := modelDisplayName("unknown"); n != "unknown" {
		t.Errorf("got %q", n)
	}
}

func TestReplaceFirstSystemBlock(t *testing.T) {
	req := map[string]any{
		"system": []any{
			map[string]any{"type": "text", "text": "original system prompt"},
			map[string]any{"type": "text", "text": "second block"},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
		},
	}
	replaceFirstSystemBlock(req, "CUSTOM SYSTEM PROMPT")
	system := req["system"].([]any)
	first := system[0].(map[string]any)
	if first["text"] != "CUSTOM SYSTEM PROMPT" {
		t.Errorf("expected first block replaced, got %v", first)
	}
	second := system[1].(map[string]any)
	if second["text"] != "second block" {
		t.Errorf("expected second block unchanged, got %v", second)
	}
}

func TestReplaceFirstSystemBlock_NoSystemKey(t *testing.T) {
	req := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
		},
	}
	replaceFirstSystemBlock(req, "new prompt")
	// should not panic
}

func TestShellName(t *testing.T) {
	if n := shellName(); n == "" {
		t.Error("shellName returned empty")
	}
}

func TestIsGitRepo(t *testing.T) {
	if g := isGitRepo(""); g != "false" {
		t.Errorf("expected false for empty dir, got %s", g)
	}
	if g := isGitRepo("/nonexistent"); g != "false" {
		t.Errorf("expected false for nonexistent dir, got %s", g)
	}
}

func TestExtractSkillBlock_Found(t *testing.T) {
	req := map[string]any{
		"system": []any{
			map[string]any{"type": "text", "text": `You are an interactive agent.
<available_skills>
  <skill><name>foo</name></skill>
  <skill><name>bar</name></skill>
</available_skills>
Some more text.`},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
		},
	}
	got := extractSkillBlock(req)
	if !strings.Contains(got, "<available_skills>") {
		t.Errorf("expected skill block, got: %s", got)
	}
	if !strings.Contains(got, "<skill><name>foo</name></skill>") {
		t.Errorf("expected foo skill in block, got: %s", got)
	}
	if !strings.HasPrefix(got, "\n\n") {
		t.Errorf("expected leading newlines, got: %s", got)
	}
}

func TestExtractSkillBlock_NotFound(t *testing.T) {
	req := map[string]any{
		"system": []any{
			map[string]any{"type": "text", "text": "Just plain text, no skills here."},
		},
	}
	got := extractSkillBlock(req)
	if got != "" {
		t.Errorf("expected empty, got: %s", got)
	}
}

func TestExtractSkillBlock_NoSystemKey(t *testing.T) {
	req := map[string]any{"messages": []any{}}
	got := extractSkillBlock(req)
	if got != "" {
		t.Errorf("expected empty, got: %s", got)
	}
}

// opencodeSystemFixture is a recorded opencode 2.3.0 system text: the agent
// prompt tail, the Code Mode catalog and (shortened) the skills block, in the
// order opencode joins them. Captured from a headless `opencode run` against a
// local catch server; see the section briefing.
func opencodeSystemFixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/opencode_system_with_codemode.txt")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return string(b)
}

func systemTextRequest(text string) map[string]any {
	return map[string]any{
		"system":   []any{map[string]any{"type": "text", "text": text}},
		"messages": []any{},
	}
}

func firstSystemText(req map[string]any) string {
	system, _ := req["system"].([]any)
	for _, block := range system {
		b, _ := block.(map[string]any)
		if text, ok := b["text"].(string); ok {
			return text
		}
	}
	return ""
}

func TestExtractCodeModeBlock_Found(t *testing.T) {
	got := extractCodeModeBlock(systemTextRequest(opencodeSystemFixture(t)))

	if !strings.HasPrefix(got, "\n\n# Code Mode\n") {
		t.Errorf("expected the section to start with two newlines and the header, got: %.120q", got)
	}
	for _, want := range []string{
		"## Code Mode tools (call only inside `execute`)",
		"- yesmem (74 tools, 6 shown)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("section misses %q", want)
		}
	}
	if strings.Contains(got, "<available_skills>") {
		t.Error("section must stop before the skills block")
	}
	if strings.Contains(got, "# Your Model") {
		t.Error("section must not include the agent prompt ahead of it")
	}
}

func TestExtractCodeModeBlock_NotFound(t *testing.T) {
	got := extractCodeModeBlock(systemTextRequest("Just plain text, no catalog here."))
	if got != "" {
		t.Errorf("expected empty, got: %.120q", got)
	}
}

func TestExtractCodeModeBlock_NoSystemKey(t *testing.T) {
	got := extractCodeModeBlock(map[string]any{"messages": []any{}})
	if got != "" {
		t.Errorf("expected empty, got: %.120q", got)
	}
}

func TestExtractCodeModeBlock_StopsAtNextLevelOneHeading(t *testing.T) {
	text := "# Code Mode\n\nintro\n\n## Code Mode tools (call only inside `execute`)\n" +
		"- ns (2 tools)\n  - tools.a.b(): void // x\n\n# Next Section\nbody\n"
	got := extractCodeModeBlock(systemTextRequest(text))

	if strings.Contains(got, "# Next Section") {
		t.Errorf("section ran past the next heading: %.200q", got)
	}
	if !strings.Contains(got, "tools.a.b(): void") {
		t.Errorf("section lost the catalog body: %.200q", got)
	}
}

func TestExtractCodeModeBlock_IgnoresBlocksTheReplacementKeeps(t *testing.T) {
	req := map[string]any{
		"system": []any{
			map[string]any{"type": "text", "text": "# Agent prompt\nno catalog here\n"},
			map[string]any{"type": "text", "text": "# Code Mode\n\nintro\n\n## Code Mode tools\n- yesmem (74 tools, 6 shown)\n"},
		},
	}
	if got := extractCodeModeBlock(req); got != "" {
		t.Errorf("section from a block the replacement keeps would be appended twice, got: %.120q", got)
	}
}

func TestExtractCodeModeBlock_StopsAtEnvTrailer(t *testing.T) {
	text := "# Code Mode\n\nintro\n\n## Code Mode tools (call only inside `execute`)\n" +
		"- ns (1 tools)\n  - tools.a.b(): void\n\n" +
		"Today's date: Wed Nov 25 2026\n\nHere is some useful information about the environment you are running in:\n" +
		"<env>\n  Working directory: /p\n</env>\n"
	got := extractCodeModeBlock(systemTextRequest(text))

	for _, unwanted := range []string{"Today's date", "<env>", "Working directory"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("env trailer dragged into the section (%q): %.200q", unwanted, got)
		}
	}
	if !strings.Contains(got, "tools.a.b(): void") {
		t.Errorf("section lost the catalog body: %.200q", got)
	}
}

func TestExtractCodeModeBlock_IndentedHeadingInsideCatalogDoesNotEndIt(t *testing.T) {
	text := "# Code Mode\n\nintro\n\n## Code Mode tools (call only inside `execute`)\n" +
		"- ns (2 tools)\n  - tools.a.b({\n    # hidden\n  }): void\n  - tools.a.c(): void\n" +
		"- other (1 tools)\n  - tools.other.d(): void\n"
	got := extractCodeModeBlock(systemTextRequest(text))

	if !strings.Contains(got, "tools.other.d()") {
		t.Errorf("an indented heading-like catalog line truncated the section: %.220q", got)
	}
}

func TestExtractCodeModeBlock_IndentedSkillsMarkerEndsTheBlock(t *testing.T) {
	text := "# Code Mode\n\nintro\n\n## Code Mode tools (call only inside `execute`)\n" +
		"- ns (2 tools)\n  - tools.a.b(): void // x\n\n  <available_skills>\n  <skill><name>a</name></skill>\n  </available_skills>\n"
	got := extractCodeModeBlock(systemTextRequest(text))

	if strings.Contains(got, "<available_skills>") || strings.Contains(got, "</available_skills>") {
		t.Errorf("indented skills marker did not end the section: %.200q", got)
	}
}

func TestExtractCodeModeBlock_CRLFHeaderIsRecognized(t *testing.T) {
	text := strings.ReplaceAll("# Code Mode\n\nintro\n\n## Code Mode tools (call only inside `execute`)\n- ns (2 tools)\n", "\n", "\r\n")
	got := extractCodeModeBlock(systemTextRequest(text))

	if !strings.Contains(got, "## Code Mode tools (call only inside `execute`)") {
		t.Errorf("CRLF line endings hide the section: %.200q", got)
	}
}

func TestCodeModeSectionLooksBroken(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{
			name: "no mention at all means code mode is off",
			text: "# Agent\nbody\n",
			want: false,
		},
		{
			name: "empty catalog has its own one-line form",
			text: "# Agent\n\nNo Code Mode tools are currently available. Later Code Mode catalog updates may add or remove tools.\n",
			want: false,
		},
		{
			name: "rendered catalog is understood",
			text: "# Code Mode\n\nintro\n\n## Code Mode tools (call only inside `execute`)\n- ns (1 tools)\n",
			want: false,
		},
		{
			name: "a mention without a section is a rendering break",
			text: "# Agent\n\nCode Mode tools are available below.\n## Code Mode Tools\n- ns (1 tools)\n",
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := codeModeSectionLooksBroken(systemTextRequest(tc.text)); got != tc.want {
				t.Errorf("looksBroken = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestApplyOpenCodeSystemPrompt_PreservesCodeModeAndSkills(t *testing.T) {
	s := &Server{
		cfg:                Config{CustomSystemPrompt: CustomSystemPromptConfig{EnabledOpenCode: true}},
		customSystemPrompt: []byte("TEMPLATE-MARKER"),
	}
	req := systemTextRequest(opencodeSystemFixture(t))

	total, codeMode, skills := s.applyOpenCodeSystemPrompt(req, "fake")
	got := firstSystemText(req)

	if !strings.HasPrefix(got, "TEMPLATE-MARKER") {
		t.Errorf("template text missing at the start, got: %.120q", got)
	}
	if total != len(got) || codeMode == 0 || skills == 0 {
		t.Errorf("reported sizes total=%d codeMode=%d skills=%d do not match output len=%d", total, codeMode, skills, len(got))
	}
	for _, want := range []string{
		"## Code Mode tools (call only inside `execute`)",
		"- yesmem (74 tools, 6 shown)",
		"<available_skills>",
	} {
		if n := strings.Count(got, want); n != 1 {
			t.Errorf("%q occurs %d times, want exactly 1", want, n)
		}
	}
	if n := strings.Count(got, "# Code Mode\n"); n != 1 {
		t.Errorf("Code Mode header occurs %d times, want exactly 1", n)
	}
}

func TestApplyOpenCodeSystemPrompt_WithoutCodeModeSectionKeepsOldOutput(t *testing.T) {
	s := &Server{
		cfg:                Config{CustomSystemPrompt: CustomSystemPromptConfig{EnabledOpenCode: true}},
		customSystemPrompt: []byte("TEMPLATE-MARKER"),
	}
	text := "# Your Model\n- Name: x\n\n<available_skills>\n  <skill><name>a</name></skill>\n</available_skills>\n"
	req := systemTextRequest(text)

	_, codeMode, skills := s.applyOpenCodeSystemPrompt(req, "m")
	got := firstSystemText(req)

	want := "TEMPLATE-MARKER" + "\n\n<available_skills>\n  <skill><name>a</name></skill>\n</available_skills>"
	if got != want {
		t.Errorf("output without a Code Mode section changed.\ngot:  %q\nwant: %q", got, want)
	}
	if codeMode != 0 {
		t.Errorf("codeMode bytes = %d, want 0", codeMode)
	}
	if skills == 0 {
		t.Error("skill block was not reported")
	}
}

func TestBuildSystemContext_FillsHostAndDate(t *testing.T) {
	ctx := buildSystemContext(buildSystemContextOpts{
		WorkingDir:       "/tmp/test",
		ModelID:          "deepseek-v4-pro",
		ModelDisplayName: "DeepSeek V4 Pro",
		HostAgentName:    "OpenCode",
	})
	if ctx.HostAgentName != "OpenCode" {
		t.Errorf("expected HostAgentName=OpenCode, got %q", ctx.HostAgentName)
	}
	if ctx.TodayDate == "" {
		t.Error("expected TodayDate to be set")
	}
	if ctx.ModelID != "deepseek-v4-pro" {
		t.Errorf("expected ModelID=deepseek-v4-pro, got %q", ctx.ModelID)
	}
	if ctx.ModelDisplayName != "DeepSeek V4 Pro" {
		t.Errorf("expected ModelDisplayName=DeepSeek V4 Pro, got %q", ctx.ModelDisplayName)
	}
	if ctx.Platform == "" {
		t.Error("expected Platform to be set")
	}
	if ctx.Shell == "" {
		t.Error("expected Shell to be set")
	}
}

func TestBuildSystemContext_EmptyWorkingDir(t *testing.T) {
	ctx := buildSystemContext(buildSystemContextOpts{
		WorkingDir:    "",
		ModelID:       "unknown",
		HostAgentName: "Claude Code",
	})
	if ctx.ClaudeMdProject != "" {
		t.Errorf("expected empty ClaudeMdProject for empty dir, got %q", ctx.ClaudeMdProject)
	}
	if ctx.IsGitRepo != "false" {
		t.Errorf("expected IsGitRepo=false for empty dir, got %q", ctx.IsGitRepo)
	}
	if ctx.HostAgentName != "Claude Code" {
		t.Errorf("expected HostAgentName=Claude Code, got %q", ctx.HostAgentName)
	}
}

func TestExpandHome(t *testing.T) {
	got := expandHome("~/test")
	if !strings.HasPrefix(got, "/") {
		t.Errorf("expected absolute path, got %q", got)
	}
	if !strings.HasSuffix(got, "/test") {
		t.Errorf("expected suffix /test, got %q", got)
	}
	got2 := expandHome("/absolute/path")
	if got2 != "/absolute/path" {
		t.Errorf("expected /absolute/path unchanged, got %q", got2)
	}
}

func TestReadFileSafe_Missing(t *testing.T) {
	got := readFileSafe("/nonexistent/file/xyz123.md")
	if got != "" {
		t.Errorf("expected empty string for missing file, got %q", got)
	}
}

func TestReadOSVersion(t *testing.T) {
	ver := readOSVersion()
	if ver == "" {
		t.Error("expected non-empty OS version")
	}
}

func TestResolveSystemTemplate_NilModelTemplates(t *testing.T) {
	s := &Server{
		customSystemPrompt: []byte("default"),
		modelTemplates:     nil,
	}
	got := s.resolveSystemTemplate("codex")
	if string(got) != "default" {
		t.Errorf("expected default template, got %q", string(got))
	}
}

func TestResolveSystemTemplateForDir_ProjectOverrides(t *testing.T) {
	workDir := t.TempDir()
	projDir := filepath.Join(workDir, ".yesmem")
	if err := os.MkdirAll(projDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "SYSTEM.md"), []byte("project tpl"), 0644); err != nil {
		t.Fatal(err)
	}

	s := &Server{
		customSystemPrompt: []byte("default"),
		modelTemplates:     map[string][]byte{"codex": []byte("codex tpl")},
	}
	got := s.resolveSystemTemplateForDir(workDir, "codex")
	if string(got) != "project tpl" {
		t.Errorf("expected project template to win, got %q", string(got))
	}
}

func TestResolveSystemTemplateForDir_FallsBackToModel(t *testing.T) {
	workDir := t.TempDir() // no .yesmem/SYSTEM.md

	s := &Server{
		customSystemPrompt: []byte("default"),
		modelTemplates:     map[string][]byte{"codex": []byte("codex tpl")},
	}
	got := s.resolveSystemTemplateForDir(workDir, "codex")
	if string(got) != "codex tpl" {
		t.Errorf("expected model template fallback, got %q", string(got))
	}
}

func TestResolveSystemTemplateForDir_EmptyWorkDirUsesDefault(t *testing.T) {
	s := &Server{
		customSystemPrompt: []byte("default"),
		modelTemplates:     nil,
	}
	got := s.resolveSystemTemplateForDir("", "codex")
	if string(got) != "default" {
		t.Errorf("expected default template, got %q", string(got))
	}
}

func TestResolveSystemTemplate_EmptyModelTemplates(t *testing.T) {
	s := &Server{
		customSystemPrompt: []byte("default"),
		modelTemplates:     map[string][]byte{},
	}
	got := s.resolveSystemTemplate("codex")
	if string(got) != "default" {
		t.Errorf("expected default template, got %q", string(got))
	}
}

func TestResolveSystemTemplate_NoMatch(t *testing.T) {
	s := &Server{
		customSystemPrompt: []byte("default"),
		modelTemplates: map[string][]byte{
			"claude": []byte("claude tpl"),
		},
	}
	got := s.resolveSystemTemplate("codex")
	if string(got) != "default" {
		t.Errorf("expected default template for no match, got %q", string(got))
	}
}

func TestResolveSystemTemplate_ExactMatch(t *testing.T) {
	s := &Server{
		customSystemPrompt: []byte("default"),
		modelTemplates: map[string][]byte{
			"codex": []byte("codex tpl"),
		},
	}
	got := s.resolveSystemTemplate("codex")
	if string(got) != "codex tpl" {
		t.Errorf("expected codex template, got %q", string(got))
	}
}

func TestResolveSystemTemplate_SubstringMatch(t *testing.T) {
	s := &Server{
		customSystemPrompt: []byte("default"),
		modelTemplates: map[string][]byte{
			"codex": []byte("codex tpl"),
		},
	}
	got := s.resolveSystemTemplate("codex-cli-1.2")
	if string(got) != "codex tpl" {
		t.Errorf("expected codex template for substring match, got %q", string(got))
	}
}

func TestResolveSystemTemplate_CaseInsensitive(t *testing.T) {
	s := &Server{
		customSystemPrompt: []byte("default"),
		modelTemplates: map[string][]byte{
			"Codex": []byte("codex tpl"),
		},
	}
	got := s.resolveSystemTemplate("CODEX-cli")
	if string(got) != "codex tpl" {
		t.Errorf("expected codex template for case-insensitive match, got %q", string(got))
	}
}

func TestResolveSystemTemplate_LongestKeyWins(t *testing.T) {
	s := &Server{
		customSystemPrompt: []byte("default"),
		modelTemplates: map[string][]byte{
			"codex":    []byte("generic codex"),
			"codex-v2": []byte("codex v2"),
		},
	}
	got := s.resolveSystemTemplate("codex-v2-rc1")
	if string(got) != "codex v2" {
		t.Errorf("expected longest key match (codex-v2), got %q", string(got))
	}
}

func TestResolveSystemTemplate_FallbackToDefaultWhenNilMatch(t *testing.T) {
	s := &Server{
		customSystemPrompt: []byte("default"),
		modelTemplates: map[string][]byte{
			"codex": nil,
		},
	}
	got := s.resolveSystemTemplate("codex-cli")
	if string(got) != "default" {
		t.Errorf("expected fallback to default when match is nil, got %q", string(got))
	}
}

func TestResolveSystemTemplate_GPT5Match(t *testing.T) {
	s := &Server{
		customSystemPrompt: []byte("default"),
		modelTemplates: map[string][]byte{
			"gpt-5": []byte("gpt-5 tpl"),
		},
	}
	got := s.resolveSystemTemplate("gpt-5.4")
	if string(got) != "gpt-5 tpl" {
		t.Errorf("expected gpt-5 template for gpt-5.4, got %q", string(got))
	}
}
