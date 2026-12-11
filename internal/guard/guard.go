// Package guard is the rule guard's judgement core: one tool call in, one decision out.
//
// It owns the model resolution, the request format and the policy narrowing, and nothing else: no stdin, no
// terminal output, no CLI wiring. Two callers use it: the Claude Code hook (internal/hooks) and the daemon
// RPC guard_check, which the opencode plugin dials. Both therefore judge with the same model, the same
// prompt and the same rules.
package guard

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/carsteneu/yesmem/internal/guardmodel"
)

// Decision is the judgement. The field names are the wire format of both callers: the hook's
// hookSpecificOutput and the plugin's tool result are built from them.
type Decision struct {
	Decision   string   `json:"decision"` // BLOCK, SUGGEST, PASS, UNAVAILABLE
	Violations []string `json:"violations,omitempty"`
	Suggestion string   `json:"suggestion,omitempty"`
	// Suggest is the tools question's answer: a ready-to-use call. Kept apart from Suggestion because an
	// adapter renders a skill as an activation and a call as text.
	Suggest string `json:"suggest,omitempty"`
	Detail  string `json:"detail,omitempty"`
	// Enforceable says whether this tool may be refused at all. A BLOCK for a tool the guard may not enforce
	// carries false, and the caller renders a check instead of a rejection.
	Enforceable bool `json:"enforceable,omitempty"`
	// Model names the model that judged, so a caller can log the change instead of inferring it.
	Model string `json:"model,omitempty"`
	// Truncated says the harness's context was cut at the prompt boundary.
	Truncated bool `json:"truncated,omitempty"`
}

// Request is one tool call to judge. The shape is the orchestrator's contract for both harnesses: the hook
// reads it from Claude Code's PreToolUse payload, the RPC reads it from the plugin's call.
type Request struct {
	// Tool is the harness's own name: Bash/REPL/Edit/Write from Claude Code, shell/write/edit/patch from
	// opencode. The core maps both vocabularies onto the one block policy.
	Tool string `json:"tool"`
	// ToolInput is the call's arguments exactly as the harness holds them.
	ToolInput json.RawMessage `json:"tool_input"`
	// CWD is the project directory the call runs in.
	CWD string `json:"cwd,omitempty"`
	// SessionID names the calling session, for the log line of the caller.
	SessionID string `json:"session_id,omitempty"`
	// Context is the harness's addendum: recent conversation, a branch note, a test-file note.
	Context string `json:"context,omitempty"`
	// Rules is the RULES.md content, already filtered by the caller: the catalogue and the Decision Policy.
	Rules string `json:"-"`
	// DataDir is the installation directory (~/.claude/yesmem). Empty means the default installation.
	DataDir string `json:"-"`
	// Purpose selects the prompt template: the guard judges a call, the nudge suggests a skill, the tools
	// question suggests a tool. One RPC, one model chain, one cache for all three.
	Purpose string `json:"purpose,omitempty"`
	// Caps is the installation's capability catalogue, already rendered as "name — description" lines by the
	// caller. The tools question reads it; the core holds no store.
	Caps string `json:"-"`
	// Plan is the calling thread's active plan, already rendered by the caller. Empty when the thread has
	// none, which is the normal case outside a loop.
	Plan string `json:"-"`
	// IndexedRoots are the project roots the code index answers for. The tools question reads them: advice
	// naming a code tool for a path outside these roots sends the agent to a search that finds nothing.
	IndexedRoots []string `json:"-"`
}

// PurposeGuard is the default purpose: judge a proposed tool call against the rules.
const PurposeGuard = "guard"

// Check answers one question of the requested purpose. It always returns a decision; an unanswered call is
// PASS, never an error the caller has to translate: the guard stays out of the way when it cannot judge.
func Check(req Request) Decision {
	// One RPC, three prompt templates: the guard judges a call, the nudge suggests a skill, the tools question
	// suggests a tool. A purpose this core does not know is answered as not implemented, never judged with the
	// wrong prompt.
	switch req.Purpose {
	case "", PurposeGuard:
		return checkGuard(req)
	case PurposeNudge:
		return checkNudge(req)
	case PurposeTools:
		return checkTools(req)
	}
	return Decision{Decision: "PASS", Detail: "purpose " + req.Purpose + " is not implemented"}
}

// checkGuard judges one tool call against the rules.
func checkGuard(req Request) Decision {
	tool := canonicalTool(req.Tool)
	// The deterministic half runs first and reads no rule text. The hard pre-check bypasses the model entirely
	// and needs no credential: these patterns describe commands no plausible workflow needs (rm -rf /,
	// force-push to main, DROP TABLE), so a false positive is cheaper than a missed block. It sits ahead of the
	// rules check because it does not depend on them — an installation whose RULES.md is missing must still not
	// delete.
	if shellTools[tool] {
		if name := matchDestructivePattern(describe(req)); name != "" {
			return Decision{
				Decision:    "BLOCK",
				Violations:  []string{"destructive pattern: " + name},
				Enforceable: true,
			}
		}
		// A deletion is judged here and nowhere else. The gate is final on purpose: an approved deletion must
		// not be overturned by a model that reads rule 25 as destructive and cannot see the approval, so the
		// model is not asked.
		if decision, judged := checkDeletion(req); judged {
			return decision
		}
		// A deploy replaces the installation under every running session, so it is gated like a deletion and
		// also reads no model. On 2026-11-18 an unrequested one took the live agents with it.
		if decision, judged := checkDeployGate(req); judged {
			return decision
		}
		// A project's own shell guard is as final as the deletion gate: it reads no
		// model, and it names the rule it enforces.
		if decision, judged := checkShellBlock(req); judged {
			return decision
		}
	}
	rules := PromptRules(req.Rules)
	if strings.TrimSpace(rules) == "" {
		return Decision{Decision: "PASS", Detail: "no rules to judge against"}
	}
	resolution, err := resolve(req.DataDir)
	if err != nil || resolution.APIKey == "" {
		return shellBlockNotice(req, Decision{Decision: "PASS", Detail: "no guard credential"})
	}
	// The harness's addendum is untrusted and bounded: it must not be able to inflate the prompt.
	context, truncated := truncateContext(req.Context)
	req.Context = context
	// The verdict names the model that answered, which is the fallback one when it stepped down.
	decision := judge(resolution, req, rules)
	// A citation the prompt does not carry is a model invention and may not reject the call.
	decision = downgradeUnknownCitation(decision, rules)
	decision.Truncated = truncated
	// The block set is enforced here, once, for both harnesses: a BLOCK that names a rule the Decision Policy
	// does not class as blockable is a check, not a refusal.
	blockable := blockableRuleNumbers(installedRules(req))
	decision = downgradeUnauthorizedBlock(decision, tool, blockable)
	if decision.Decision == "BLOCK" {
		decision.Enforceable = canBlockTools[tool] || (shellTools[tool] && citesPolicyBlockRule(decision.Violations, blockable))
	}
	return shellBlockNotice(req, decision)
}

// installedRules is the installation's own rules text, the source of the enforceable set. It is read apart
// from req.Rules on purpose: the prompt may carry the project's catalogue, the enforcement may not.
func installedRules(req Request) string {
	return LoadInstalledRules(req.DataDir)
}

// canonicalTool maps a harness's tool name onto the guard's own vocabulary. The block policy is written once,
// in these names.
func canonicalTool(name string) string {
	switch strings.ToLower(name) {
	case "shell", "bash":
		return "Bash"
	case "repl":
		return "REPL"
	case "edit":
		return "Edit"
	case "write", "patch":
		// patch mutates a file exactly as a write does, and the policy treats it the same way.
		return "Write"
	}
	return name
}

// describe turns a tool input into the line the model reads. Claude Code names the command or the file path in
// a field; opencode hands a JSON object, which is capped so a long description cannot push the deciding field
// out of the excerpt.
func describe(req Request) string {
	tool := canonicalTool(req.Tool)
	// Two questions read this line for two different things: the tools advisor reads the call's shape, the
	// guard reads its payload — a secret in a write's content is what rule 2 turns on, and cutting the content
	// to the advisor's shape budget would put it out of the guard's reach.
	valueCap := maxArgChars
	if req.Purpose == PurposeTools {
		valueCap = maxArgValueChars
	}
	input := req.ToolInput
	switch tool {
	case "Bash":
		var bash struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(input, &bash) == nil && bash.Command != "" {
			// The whole command is what rule 25 turns on, and a tail must be visible. Bounded anyway: a
			// pathological command would otherwise push the prompt past what the endpoint accepts, and a
			// rejected request refuses writes for the refusal lock's lifetime.
			return "Bash: " + capText(bash.Command, maxCommandChars)
		}
	case "REPL":
		var repl struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(input, &repl) == nil && repl.Code != "" {
			return "REPL: " + repl.Code
		}
	case "Edit", "Write":
		var file struct {
			FilePath  string `json:"file_path"`
			FilePathC string `json:"filePath"`
			Path      string `json:"path"`
		}
		if json.Unmarshal(input, &file) == nil {
			// file_path first because that is the key the Claude Code hook's tools execute on; opencode's
			// tools execute on `path`, which the adapter prefers for its own skips. The full argument excerpt
			// follows the path below, so a call that carries both spellings still shows the other one.
			if path := firstNonEmpty(file.FilePath, file.FilePathC, file.Path); path != "" {
				// The path names the file, the arguments say what is written. A write is enforced on its
				// content alone, and the content is where a secret (rule 2) or an LLM signature (rule 1)
				// sits; the path alone would leave both unreachable.
				return tool + ": " + path + " " + excerpt(string(input), valueCap)
			}
		}
	}
	return req.Tool + ": " + excerpt(string(input), valueCap)
}

// excerpt bounds the argument text that reaches the prompt. The command and the working directory carry a
// shell decision, so they are written first.
//
// Every key is written in full — escaped, as JSON requires — and only the values are bounded. A key that
// disappears is not a shorter excerpt, it is a different call: on 30.11.2026 a scratchpad_write with a
// multi-KB `content` reached the tools advisor as `{"content":"…"}` because the object was cut after its
// alphabetically first, longest field, and the advisor told the agent that project and section were missing
// while the call set both.
//
// The total stays bounded: an argument that does not fit is left out BY NAME COUNT ("3 further arguments
// omitted"), never silently. An excerpt without a limit is a prompt a hostile argument object can grow until
// the endpoint refuses it, and a refused guard request is a guard that does not answer.
func excerpt(args string, valueCap int) string {
	fields, ok := orderedFields(args)
	if !ok {
		return capText(args, maxArgChars)
	}
	ordered := promptOrder(fields)

	// Greedy against the real, escaped length of each part: a value that fits costs what it is worth, not its
	// share, so a call with one long field still shows the others beside it.
	budget := maxArgChars - braceAndTrailerChars
	var parts []string
	for _, field := range ordered {
		name := quotedName(field[0])
		separator := 0
		if len(parts) > 0 {
			separator = 1
		}
		full := name + ":" + boundedValue(field[1], valueCap)
		if separator+len(full) <= budget {
			parts = append(parts, full)
			budget -= separator + len(full)
			continue
		}
		// Only a value that has to be cut pays for the suffix that announces the cut.
		room := budget - separator - len(name) - 1 - elisionReserveChars
		if room < minArgValueChars {
			break
		}
		if room > valueCap {
			room = valueCap
		}
		part := name + ":" + boundedValue(field[1], room)
		if separator+len(part) > budget {
			break
		}
		parts = append(parts, part)
		budget -= separator + len(part)
	}

	out := "{" + strings.Join(parts, ",") + "}"
	if omitted := len(ordered) - len(parts); omitted > 0 {
		noun := " arguments"
		if omitted == 1 {
			noun = " argument"
		}
		out += " (" + strconv.Itoa(omitted) + " further" + noun + " omitted)"
	}
	return out
}

// promptOrder decides which arguments survive a tight budget, in three groups:
//
//  1. command and workdir — a shell decision is read off them;
//  2. the payload the rules are enforced on (a write's content, an edit's new text, a REPL's code);
//  3. everything else in the order the caller wrote it.
//
// The order is priority, not decoration: a long `oldString` used to spend the budget and push the `newString`
// out, so rule 2 was looking at the text being replaced instead of the text being written.
var promptLeadKeys = []string{"command", "workdir", "content", "newString", "new_string", "code"}

func promptOrder(fields [][2]string) [][2]string {
	ordered := make([][2]string, 0, len(fields))
	taken := make([]bool, len(fields))
	for _, lead := range promptLeadKeys {
		for index, field := range fields {
			if field[0] == lead {
				ordered = append(ordered, field)
				taken[index] = true
			}
		}
	}
	for index, field := range fields {
		if !taken[index] {
			ordered = append(ordered, field)
		}
	}
	return ordered
}

// quotedName writes one key as JSON, bounded. Escaping is not decoration: the key is caller text, and an
// unescaped quote or newline would let an argument forge the prompt's own section headings — exactly what
// json.Marshal used to prevent when the excerpt was a map.
func quotedName(key string) string {
	encoded, err := json.Marshal(cutRunes(key, maxArgNameChars))
	if err != nil {
		return `""`
	}
	return string(encoded)
}

// orderedFields reads the argument object as its keys are written. A map would sort them, and the sort is
// what put the long field first in the first place.
func orderedFields(args string) ([][2]string, bool) {
	dec := json.NewDecoder(strings.NewReader(args))
	tok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, false
	}
	var fields [][2]string
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, false
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, false
		}
		fields = append(fields, [2]string{key, string(raw)})
	}
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	// An argument string that only starts with an object ("{\"a\":1} | jq .") is not an argument object: its
	// tail would be dropped silently, which is the old code's cut in a new dress.
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return fields, true
}

// boundedValue cuts one value and says what it holds back. A text value stays a JSON string either way: the
// prompt is read as a call, and a value that turns into prose reads as a different argument.
func boundedValue(raw string, limit int) string {
	var text string
	if json.Unmarshal([]byte(raw), &text) == nil {
		// len(raw) is the escaped size, and the escaped size is what the budget counts.
		if len(raw) <= limit {
			return raw
		}
		return quotedCut(text, limit)
	}
	// A structured or numeric value keeps its own shape, compacted: the raw bytes carry the caller's
	// whitespace and newlines, and a newline inside the prompt is a forged line.
	if compacted, err := compactJSON(raw); err == nil {
		raw = compacted
	}
	if len(raw) <= limit {
		return raw
	}
	return cutRunes(raw, limit)
}

// quotedCut bounds a text value, escaping included: a value full of control characters escapes to six times
// its length, so the head shrinks until the encoded form fits the room the field was given.
func quotedCut(text string, limit int) string {
	suffix := " (" + strconv.Itoa(utf8.RuneCountInString(text)) + " chars)"
	for head := limit; head >= minArgValueChars/4; head /= 2 {
		encoded, err := json.Marshal(cutRunes(text, head) + suffix)
		if err == nil && len(encoded) <= limit+elisionReserveChars {
			return string(encoded)
		}
	}
	encoded, err := json.Marshal("…" + suffix)
	if err != nil {
		return `""`
	}
	return string(encoded)
}

// compactJSON removes the whitespace a caller's own encoding carried.
func compactJSON(raw string) (string, error) {
	var out bytes.Buffer
	if err := json.Compact(&out, []byte(raw)); err != nil {
		return "", err
	}
	return out.String(), nil
}

// cutRunes bounds text at a rune boundary: the prompt is UTF-8, and half a rune is not a character the model
// can read. Bytes are the budget because the budget is what the endpoint counts.
func cutRunes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…"
}

// maxArgChars is the argument cap the prompt has always used.
const maxArgChars = 300

// maxArgValueChars is the room one value gets in the tools question, where there is room for it. Above it the
// value's own content stops being what the advisor needs: it picks a tool from the call's shape.
const maxArgValueChars = 160

// maxArgNameChars bounds one key. A real parameter name is far shorter; the cap is here for the argument
// object that writes a paragraph into a key to grow the prompt.
const maxArgNameChars = 48

// minArgValueChars is the floor a value keeps even when many keys compete for the budget: a key whose value
// is empty would read as an argument without content.
const minArgValueChars = 16

// elisionReserveChars covers the suffix a cut value carries ("… (4500 chars)" and its quotes) in the budget
// of its field.
const elisionReserveChars = 24

// braceAndTrailerChars is the two braces. The note that names omitted arguments is NOT reserved here: it is
// only written when arguments are omitted, and reserving it unconditionally would starve the call that fits.
const braceAndTrailerChars = 2

// omittedNoteChars is how far past maxArgChars the "N further arguments omitted" note may extend the excerpt.
// The note is the honest part of the bound: without it, fewer arguments would read as fewer arguments.
const omittedNoteChars = 40

// maxCommandChars bounds the described command. Far above any real command line, far below a prompt the
// endpoint would refuse.
const maxCommandChars = 4000

func capText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit] + "…"
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// resolve finds the credential and the model for one call through guardmodel, the same resolution setup
// reads: one source for the guard and for the installation report.
func resolve(dataDir string) (*guardmodel.Resolution, error) {
	home, err := homeDir()
	if err != nil {
		return nil, err
	}
	if dataDir == "" {
		dataDir = defaultDataDir(home)
	}
	return guardmodel.Resolve(home, dataDir)
}

// Resolve exposes the core's own resolution. The installation report reads it so that the model it names is
// the model the guard asks, not a second derivation that can drift from it.
func Resolve(dataDir string) (*guardmodel.Resolution, error) {
	return resolve(dataDir)
}
