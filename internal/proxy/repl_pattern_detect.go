package proxy

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

type ReplPatternSuggestion struct {
	ID              int64  `json:"id"`
	Project         string `json:"project"`
	ShapeHash       string `json:"shape_hash"`
	FirstCmdExample string `json:"first_cmd_example"`
	Count           int    `json:"count"`
	DismissCount    int    `json:"dismiss_count"`
	MatchedCap      string `json:"matched_cap"`
}

type daemonQueryFunc func(method string, params map[string]any) (json.RawMessage, error)

// reShCallInJS captures the first-arg string literal of any sh() call inside a
// REPL or Code-Mode code field. Three quote styles: backtick, single, double. No
// escape unrolling — the normalizer is tolerant to residual escape sequences.
var reShCallInJS = regexp.MustCompile("(?s)\\bsh\\(\\s*(`[^`]*`|'[^']*'|\"[^\"]*\")")

// reCodeModeToolCall captures one tools.<namespace>.<tool> reference in a Code
// Mode script. Only names are kept: the arguments are the literals that would
// make two spellings of one workflow hash differently.
var reCodeModeToolCall = regexp.MustCompile(`\btools\.[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)+`)

// codeModeToolSequence reduces a Code Mode script to the tool calls it makes, in
// the order it makes them. That sequence is the script's shape. NormalizeShellCommand
// neutralises single-quoted arguments, URLs, paths and numbers only — identifiers,
// double-quoted literals and statement order survive it — so hashing the body
// would give two spellings of the same workflow two different hashes.
//
// A single call yields a one-field shape, which isTrivialShape rejects: one call
// is not a workflow and must not fire an RPC.
func codeModeToolSequence(code string) string {
	matches := reCodeModeToolCall.FindAllString(code, -1)
	if len(matches) == 0 {
		return ""
	}
	return strings.Join(matches, " -> ")
}

// isShellToolName reports whether a tool_use name carries a shell command. The
// match is case-insensitive because the dialects disagree: Claude Code sends
// "Bash", opencode lowercase names (loop_detector.go documents the classes). A
// recorder that knows one spelling goes blind the moment a client renames its
// tool, which is what the observation table shows.
func isShellToolName(name string) bool {
	switch strings.ToLower(name) {
	case "bash", "shell":
		return true
	}
	return false
}

// isRecorderToolUse reports whether a tool_use block is one the pattern recorder
// understands: the Claude Code REPL, the native shell tool of any dialect, or an
// opencode Code-Mode execute. It is the map from a dialect to the same pipeline,
// which is why no caller needs a second store or a second RPC.
func isRecorderToolUse(block map[string]any) bool {
	if block["type"] != "tool_use" {
		return false
	}
	name, _ := block["name"].(string)
	return name == "REPL" || name == "execute" || isShellToolName(name)
}

// shLiteralsInJS returns the sh('…') command literals of a code field.
func shLiteralsInJS(code string) []string {
	var out []string
	for _, match := range reShCallInJS.FindAllStringSubmatch(code, -1) {
		if len(match) < 2 || len(match[1]) < 2 {
			continue
		}
		out = append(out, match[1][1:len(match[1])-1])
	}
	return out
}

// reCapTableRef captures the cap-name from a `cap_<name>__<table>` reference
// in arbitrary text. Used to associate a recorded REPL pattern with the
// already-active cap that covers it, so the suggestion path can propose
// concrete cap_search/cap_collect calls instead of generic hints.
var reCapTableRef = regexp.MustCompile(`cap_([a-z][a-z0-9_]*?)__[a-z][a-z0-9_]*`)

const (
	// maxShapeExampleLen bounds what a recorded command contributes to the store
	// and to the hint. A command can be a whole heredoc.
	maxShapeExampleLen = 240
	redactedMark       = "***"
)

var (
	// reURLCredentials and reSecretAssignment catch the two shapes a secret
	// usually takes inside a command. This is not a DLP engine: a secret sitting
	// in a bare argument (`--token abc`) still reaches the row, which is why the
	// example is truncated as well.
	reURLCredentials   = regexp.MustCompile(`(://)[^/\s:@]+:[^/\s@]+@`)
	reSecretAssignment = regexp.MustCompile(`(?i)\b(api[_-]?key|token|password|passwd|secret|auth)(=)[^\s'"]+`)
)

// shapeExampleText makes a recorded command safe to persist and to render into a
// system-reminder. Credentials are redacted, the text is truncated, and the two
// things that would let it forge structure — a closing reminder tag and embedded
// CR/LF — are neutralised. The shape hash is computed from the command's own
// normalized form before this, so redaction does not change which rows group.
//
// The recording is passive and its example is replayed into a later session's
// prompt: without this, a command carrying `</system-reminder>` plus instructions
// would arrive there with system-reminder authority (review finding, 09.12.2026).
func shapeExampleText(cmd string) string {
	s := reURLCredentials.ReplaceAllString(cmd, "${1}"+redactedMark+"@")
	s = reSecretAssignment.ReplaceAllString(s, "${1}${2}"+redactedMark)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "</system-reminder", `<\/system-reminder`)
	// By rune, not by byte: a command can carry umlauts, and cutting mid-rune
	// would store invalid UTF-8.
	if r := []rune(s); len(r) > maxShapeExampleLen {
		s = string(r[:maxShapeExampleLen]) + " ..."
	}
	return s
}

// extractMatchedCap returns the first cap name referenced via the
// cap_<name>__<table> naming convention in cmd, or "" if none.
func extractMatchedCap(cmd string) string {
	m := reCapTableRef.FindStringSubmatch(cmd)
	if m == nil {
		return ""
	}
	return m[1]
}

// extractShellCommandsFromMessages returns the pattern inputs of the newest
// assistant message: shell commands of the REPL and of the native shell tool, and
// the tool-call sequence of a Code-Mode script. Only that turn is read: each turn
// is already seen by the request that follows it, so re-reading the whole history
// recorded the same command again on every later request and fired one synchronous
// daemon RPC per historical command (YM-147).
func extractShellCommandsFromMessages(messages []any) []string {
	for i := len(messages) - 1; i >= 0; i-- {
		msg, ok := messages[i].(map[string]any)
		if !ok || msg["role"] != "assistant" {
			continue
		}
		return patternInputsInMessage(msg)
	}
	return nil
}

// patternInputsInMessage turns one assistant turn into pattern inputs, one per
// shell command or workflow.
func patternInputsInMessage(msg map[string]any) []string {
	content, ok := msg["content"].([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, c := range content {
		block, ok := c.(map[string]any)
		if !ok {
			continue
		}
		if block["type"] != "tool_use" {
			continue
		}
		name, _ := block["name"].(string)
		input, ok := block["input"].(map[string]any)
		if !ok {
			continue
		}
		switch {
		case name == "REPL":
			if code, ok := input["code"].(string); ok {
				out = append(out, shLiteralsInJS(code)...)
			}
		case isShellToolName(name):
			// The command itself is the pattern; extracting sh() from it would
			// read the text of a command as if it were code.
			if cmd, ok := input["command"].(string); ok && strings.TrimSpace(cmd) != "" {
				out = append(out, cmd)
			}
		case name == "execute":
			if code, ok := input["code"].(string); ok {
				if seq := codeModeToolSequence(code); seq != "" {
					out = append(out, seq)
				}
				out = append(out, shLiteralsInJS(code)...)
			}
		}
	}
	return out
}

// hasRecentREPLActivity reports whether any of the last `window` messages
// contain an assistant-role tool_use block the recorder understands (REPL, the
// shell tool of any dialect, Code-Mode execute). When there has been none, the
// whole detection stage can early-exit before touching the daemon (Phase 5
// activity gate: keeps pure text sessions and non-shell work free of
// pattern-detection overhead).
func hasRecentREPLActivity(messages []any, window int) bool {
	start := 0
	if len(messages) > window {
		start = len(messages) - window
	}
	for i := start; i < len(messages); i++ {
		msg, ok := messages[i].(map[string]any)
		if !ok {
			continue
		}
		if msg["role"] != "assistant" {
			continue
		}
		content, ok := msg["content"].([]any)
		if !ok {
			continue
		}
		for _, c := range content {
			block, ok := c.(map[string]any)
			if !ok {
				continue
			}
			if isRecorderToolUse(block) {
				return true
			}
		}
	}
	return false
}

func detectReplPatternSuggestion(messages []any, project string, call daemonQueryFunc) *ReplPatternSuggestion {
	if project == "" || call == nil {
		return nil
	}
	if !hasRecentREPLActivity(messages, 20) {
		return nil
	}
	cmds := extractShellCommandsFromMessages(messages)
	if len(cmds) == 0 {
		return nil
	}
	recorded := 0
	for _, cmd := range cmds {
		if isTrivialShape(NormalizeShellCommand(cmd)) {
			continue
		}
		hash := ShellCommandHash(cmd)
		_, _ = call("record_repl_pattern", map[string]any{
			"project":     project,
			"shape_hash":  hash,
			"example":     shapeExampleText(cmd),
			"matched_cap": extractMatchedCap(cmd),
		})
		recorded++
	}
	if recorded == 0 {
		return nil
	}
	// Suggestion-Fetch+Inject lebt in caps_inject.go:injectReplPatternSuggestionIfReady,
	// damit detect() weiterhin record-only nil-Return ist (len(m.calls)==1 in detect-Tests).
	return nil
}

func injectReminderIntoLastUserMessage(req map[string]any, body string) bool {
	msgsRaw, ok := req["messages"]
	if !ok {
		return false
	}
	msgs, ok := msgsRaw.([]any)
	if !ok {
		return false
	}
	lastIdx := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		m, ok := msgs[i].(map[string]any)
		if !ok {
			continue
		}
		if role, _ := m["role"].(string); role == "user" {
			lastIdx = i
			break
		}
	}
	if lastIdx == -1 {
		return false
	}
	last := msgs[lastIdx].(map[string]any)
	reminder := "<system-reminder>\n" + body + "\n</system-reminder>"
	switch c := last["content"].(type) {
	case string:
		last["content"] = c + "\n\n" + reminder
	case []any:
		last["content"] = append(c, map[string]any{
			"type": "text",
			"text": "\n\n" + reminder,
		})
	default:
		return false
	}
	return true
}

func formatReplPatternSuggestion(s ReplPatternSuggestion, project string) string {
	cap := s.MatchedCap
	return fmt.Sprintf("REPL-Pattern wiederholt sich (%d Mal) — moeglicherweise vereinfacht ein bestehender Cap das.\n\nBeispiel: %s\nShape-Hash: %s\nWahrscheinlicher Cap: %s\n\nPruefen: cap_search(name=\"%s\")\nFalls irrelevant: dismiss_repl_pattern(project=\"%s\", shape_hash=\"%s\")",
		s.Count, shapeExampleText(s.FirstCmdExample), shapeExampleText(s.ShapeHash), cap, cap, shapeExampleText(project), shapeExampleText(s.ShapeHash))
}

// formatBuildCapSuggestion is the no-match branch: the shape repeats and no
// active cap covers it, so the move is to build one. It names the concrete shape
// and how often it ran — a generic "you could build a cap" would be noise.
//
// Two wordings, one per dialect: a REPL or shell session writes a bash body, a
// Code-Mode session writes a JS handler and reaches save_cap through
// tools.yesmem, so the call it is told to make is the one it can actually make.
func formatBuildCapSuggestion(s ReplPatternSuggestion, project string, codeMode bool) string {
	example := shapeExampleText(s.FirstCmdExample)
	if codeMode {
		return fmt.Sprintf("Code-Mode-Ablauf wiederholt sich (%d Mal), kein aktiver Cap deckt ihn ab — bau einen Cap daraus.\n\nAblauf: %s\nShape-Hash: %s\n\nCap bauen: tools.yesmem.save_cap(name=\"<name>\", description=\"<was er tut>\", scripts=[{name:\"<fn>\", kind:\"tool\", sandbox:\"standard\", body:\"async (args) => { ... }\"}])\nFalls irrelevant: tools.yesmem.dismiss_repl_pattern(project=\"%s\", shape_hash=\"%s\")",
			s.Count, example, shapeExampleText(s.ShapeHash), shapeExampleText(project), shapeExampleText(s.ShapeHash))
	}
	return fmt.Sprintf("Ablauf wiederholt sich (%d Mal), kein aktiver Cap deckt ihn ab — bau einen Cap daraus.\n\nAblauf: %s\nShape-Hash: %s\n\nCap bauen: save_cap(name=\"<name>\", description=\"<was er tut>\", scripts=[{name:\"<fn>\", kind:\"tool\", runtime:\"bash\", body:\"<der Ablauf als Skript>\"}])\nFalls irrelevant: dismiss_repl_pattern(project=\"%s\", shape_hash=\"%s\")",
		s.Count, example, shapeExampleText(s.ShapeHash), shapeExampleText(project), shapeExampleText(s.ShapeHash))
}
