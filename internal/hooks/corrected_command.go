package hooks

import (
	"strings"
	"unicode"
)

// Issue #178: an escalated Bash-origin hook_auto_learned gotcha stores the
// failing invocation as a transcript ("Bash error: `<cmd>` → <error>"). The
// hard-block decision in RunCheck only compares keyword overlap, and
// extractKeywords drops every dash-prefixed token, so a corrected command
// that removed the offending option still scores at the block threshold and
// is blocked for the very error the caller already fixed.
//
// correctedCommandWithoutFailingOption reports whether the pending shell
// command is a correction of the failing invocation stored in g: every
// option the stored error names as invalid, and that the stored command
// visibly carried, is absent from the pending command. Only then may the
// caller suppress the hard block (and the warning) for this call. Any doubt
// — no transcript, no named option, option merely invisible (e.g. beyond a
// 120-char truncation) — keeps the block.

// failureTranscript splits a hook-learned failure transcript into the stored
// command and the error excerpt. Producers write
// "<Tool> error: `<cmd>` → <errorOutput>" (failure.go, learn.go); the stored
// command may have been truncated by truncateCmd with a "..." suffix, which
// the caller treats as incomplete evidence.
func failureTranscript(content string) (cmd, errText string, ok bool) {
	open := strings.Index(content, "`")
	if open < 0 {
		return "", "", false
	}
	closing := strings.Index(content[open+1:], "`")
	if closing < 0 {
		return "", "", false
	}
	cmd = content[open+1 : open+1+closing]
	rest := content[open+1+closing+1:]
	if i := strings.Index(rest, "→"); i >= 0 {
		errText = rest[i+len("→"):]
	} else {
		errText = rest
	}
	return cmd, errText, true
}

// commandOptions extracts the option tokens of a shell command, normalised
// and case-exact: short bundles expand per letter ("-xC" → "-x", "-C"), long
// flags keep their name without any "=value" part ("--bad-flag=v" →
// "--bad-flag"). Ordinary words are ignored. Options keep their case: shell
// options are case-sensitive, so a blamed "-C" must not fold onto a corrected
// "-c" (5.3 finding) — stored, pending and blamed spellings meet verbatim.
// Scanning stops at "--": everything behind it is an operand, not an option
// (5.2 F6), so a stored "-C" behind "--" never satisfies visibility and a
// pending quoted '-C' never counts as carrying the blamed option.
func commandOptions(cmd string) map[string]bool {
	opts := make(map[string]bool)
	for _, tok := range strings.FieldsFunc(cmd, func(r rune) bool {
		return unicode.IsSpace(r) || r == ';' || r == '|' || r == '&' || r == '(' || r == ')'
	}) {
		tok = strings.Trim(tok, `"'`)
		if tok == "--" {
			break
		}
		if !strings.HasPrefix(tok, "-") || tok == "-" {
			continue
		}
		if strings.HasPrefix(tok, "--") {
			name := tok
			if i := strings.Index(name, "="); i >= 0 {
				name = name[:i]
			}
			if len(name) > 2 {
				opts[name] = true
			}
			continue
		}
		for _, r := range tok[1:] {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				opts["-"+string(r)] = true
			}
		}
	}
	return opts
}

// failingOptionsFromError extracts the option names an error excerpt blames
// ("Unknown option: -C", "unknown option --bad-flag", "unrecognized option
// '--bad-flag'", "invalid option -- '-C'"). The parse is deliberately
// conservative: a candidate counts only when the stored command visibly
// carried that very option, which commandOptions decides on the caller side.
func failingOptionsFromError(errText string) []string {
	lower := strings.ToLower(errText)
	var found []string
	seen := make(map[string]bool)
	for i := 0; i < len(lower); {
		rel := indexOptionBlame(lower[i:])
		if rel < 0 {
			break
		}
		pos := i + rel
		// Collect EVERY dash token in the remainder of the excerpt, not
		// just an adjacent run: a second blamed option written further
		// down in prose ("Unknown option: -C and also -Z") must count,
		// or a pending command still carrying it would wrongly lift the
		// block (5.2 F5). The caller-side visibility check against the
		// stored command keeps the broad scan honest.
		for j := pos + len("option"); j < len(errText); {
			for j < len(errText) && errText[j] != '-' {
				j++
			}
			if j >= len(errText) {
				break
			}
			end := j
			for end < len(errText) && !unicode.IsSpace(rune(errText[end])) && errText[end] != '\'' && errText[end] != '"' && errText[end] != ',' && errText[end] != ':' && errText[end] != '`' {
				end++
			}
			name := errText[j:end]
			if i := strings.Index(name, "="); i >= 0 {
				name = name[:i]
			}
			name = strings.TrimRight(name, ".,;:")
			if len(name) >= 2 && !seen[name] {
				seen[name] = true
				found = append(found, name)
			}
			j = end
		}
		break
	}
	return found
}

// indexOptionBlame returns the offset of the next blame phrase naming an
// option in s, or -1. The phrases cover the wordings common CLIs print for a
// rejected option; missing one only keeps today's blocking behaviour.
func indexOptionBlame(s string) int {
	best := -1
	for _, phrase := range []string{"unknown option", "unrecognized option", "unrecognised option", "invalid option", "unsupported option", "no such option", "bad option"} {
		if i := strings.Index(s, phrase); i >= 0 && (best < 0 || i < best) {
			best = i
		}
	}
	return best
}

// correctedCommandWithoutFailingOption reports whether pending is a
// correction of the failing invocation stored in content. It is true only
// when the error excerpt names at least one option, the stored command
// visibly carried at least one named option, and the pending command carries
// NONE of the named options — including ones invisible in the stored
// command (e.g. beyond the 120-char producer truncation): a pending command
// that still runs an invisible blamed option fails and keeps the block
// (5.4 MEDIUM). A truncated stored command ("..." suffix) is still honoured
// when a named option is visible in the stored prefix; fully invisible
// evidence never counts as a correction. Expansion constructs can produce
// an option at runtime that lexical scanning cannot see, so their presence
// refuses the verdict fail-closed (5.4 LOW).
func correctedCommandWithoutFailingOption(content, pending string) bool {
	storedCmd, errText, ok := failureTranscript(content)
	if !ok || storedCmd == "" || pending == "" {
		return false
	}
	if hasExpansionConstruct(pending) {
		return false
	}
	blamed := failingOptionsFromError(errText)
	if len(blamed) == 0 {
		return false
	}
	storedOpts := commandOptions(storedCmd)
	pendingOpts := commandOptions(pending)
	visible := 0
	for _, name := range blamed {
		for opt := range expandOptionName(name) {
			// Every blamed option must be absent from pending, visible
			// in the stored command or not (5.4 MEDIUM).
			if pendingOpts[opt] {
				return false
			}
			if storedOpts[opt] {
				visible++
			}
		}
	}
	return visible > 0
}

// hasExpansionConstruct reports whether cmd can produce words at runtime
// that lexical scanning cannot see: $-expansion, brace expansion and
// backslash-newline continuations. A plain quoted option ('-C') stays
// visible to the tokenizer and needs no refusal.
func hasExpansionConstruct(cmd string) bool {
	return strings.ContainsAny(cmd, "${}") || strings.Contains(cmd, "\\\n")
}

// expandOptionName expands a blamed option name into the option set
// commandOptions would produce for it ("-xc" → {"-x", "-c"}).
func expandOptionName(name string) map[string]bool {
	out := make(map[string]bool)
	if strings.HasPrefix(name, "--") {
		if i := strings.Index(name, "="); i >= 0 {
			name = name[:i]
		}
		out[name] = true
		return out
	}
	for _, r := range name[1:] {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			out["-"+string(r)] = true
		}
	}
	return out
}

// isCorrectedBashCommand reports whether pending corrects the Bash failure
// stored in g. It applies only to Bash/REPL shell calls carrying a command:
// a file op never runs the stored command, and an error excerpt without a
// blamed option gives no evidence of a correction.
func isCorrectedBashCommand(gContent, pending string) bool {
	if pending == "" {
		return false
	}
	return correctedCommandWithoutFailingOption(gContent, pending)
}
