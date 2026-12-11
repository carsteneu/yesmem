package hooks

import (
	"path/filepath"
	"strings"
)

// blockOperation is a command reduced to its simple-command segments. Issue
// #179: the hard block decided on the keyword score alone, so four shared
// directory segments reached blockMinScore and blocked a different
// executable on a different file. The block now also requires the pending
// command to repeat the failed operation — same executable, same target
// file, in the same simple command.
type blockOperation struct {
	segments  []blockSegment // one per simple command; exe+targets stay together
	truncated bool           // the failed command was cut at 120 chars (failure.go:109): its last target is a prefix, not the whole path
}

// blockSegment is one simple command: the executable it runs and the files
// it runs against. Segments are never pooled across a chain or pipe —
// "echo …/preview.html | stat …/other.txt" runs stat against other.txt,
// not against what echo printed.
type blockSegment struct {
	executables []string // basenames, wrapper words peeled, lowercased; includes 2-letter names extractKeywords drops
	targets     []string // path-like operands as written (dequoted, var-expanded, home expanded), lowercased
}

// failedBlockOperation extracts the failed command from a hook_auto_learned
// transcript ("Bash error: `<cmd>` → <error>", failure.go:109, learn.go:59).
// ok=false when the content carries no parseable transcript command — the
// caller then keeps the legacy score-only verdict (unit fixtures, rows whose
// command was truncated away entirely).
func failedBlockOperation(content string) (blockOperation, bool) {
	open := strings.Index(content, "`")
	if open < 0 {
		return blockOperation{}, false
	}
	cmd := ""
	if arrow := strings.Index(content, "` → "); arrow > open {
		// The transcript ends the quoted command at "` → ", so backticks
		// inside the command itself (`stat `date` …`) stay part of it.
		cmd = strings.TrimSpace(content[open+1 : arrow])
	} else {
		rest := content[open+1:]
		closeIdx := strings.Index(rest, "`")
		if closeIdx < 0 {
			return blockOperation{}, false
		}
		cmd = strings.TrimSpace(rest[:closeIdx])
	}
	// truncateCmd (failure.go:109) appends "..." past 120 chars: the cut
	// target is a prefix of the real one, and the match below treats it so.
	truncated := strings.HasSuffix(cmd, "...")
	cmd = strings.TrimSuffix(cmd, "...")
	if cmd == "" {
		return blockOperation{}, false
	}
	op := parseBlockOperation(cmd)
	op.truncated = truncated
	return op, true
}

// parseBlockOperation reduces one shell command (a whole Bash input, one
// segment of it, or a REPL sh() body) to its operations. Chains and pipes
// contribute one segment per simple command; `cd` segments contribute none
// (they only change where relative targets resolve, and the failed target
// is matched by basename, which a cd cannot fake). Assignments are carried
// across segments like the write guard does, so "p=<path>; stat $p" names
// the same file as the literal spelling.
func parseBlockOperation(command string) blockOperation {
	command = joinLineContinuations(command)
	var op blockOperation
	vars := shellVars{}
	for _, segment := range bashSegments(command) {
		vars.record(segment)
		if seg, ok := segmentBlockOperation(segment, vars); ok {
			op.segments = append(op.segments, seg)
		}
		// A command substitution runs its body wherever it sits
		// ("echo $(stat …)"): the operations inside it count as
		// operations of this command.
		for _, body := range substitutionBodies(segment) {
			op.segments = append(op.segments, parseBlockOperation(body).segments...)
		}
	}
	return op
}

// substitutionBodies returns the bodies of the "$(…)" and backtick spans of
// one segment. Single quotes keep their content literal, so nothing inside
// them is a substitution.
func substitutionBodies(segment string) []string {
	var bodies []string
	var quote byte
	for i := 0; i < len(segment); i++ {
		c := segment[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
		case c == '\\' && i+1 < len(segment):
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '$' && i+1 < len(segment) && segment[i+1] == '(':
			end := matchingParen(segment, i+1)
			if end > i+1 {
				bodies = append(bodies, segment[i+2:end])
				i = end
			}
		case c == '`':
			end := strings.IndexByte(segment[i+1:], '`')
			if end >= 0 {
				bodies = append(bodies, segment[i+1:i+1+end])
				i += 1 + end
			}
		}
	}
	return bodies
}

// segmentBlockOperation reduces one simple command: assignments and wrappers
// are peeled (LC_ALL=C stat …, sudo -u root stat …, /usr/bin/stat), a nested
// shell body (bash -lc '…') is judged by the command it runs, and the
// remaining operands that look like paths become the targets. A leading
// "cd" segment carries no operation.
func segmentBlockOperation(segment string, vars shellVars) (blockSegment, bool) {
	raw := rawSegmentWords(segment)
	if len(raw) == 0 {
		return blockSegment{}, false
	}
	subst := func(word string) string { return vars.substitute(word) }

	idx := 0
	isTimeout := commandName(shellDequote(subst(raw[0]))) == "timeout"
	for idx < len(raw) {
		word := shellDequote(subst(raw[idx]))
		if shellLeadingKeywords[word] && idx == 0 {
			// A leading shell keyword only governs what follows in this
			// segment ("if stat …; then …", "do stat …").
			idx++
			continue
		}
		if !isWrapperPrefixWord(word, idx) {
			break
		}
		// A value flag's operand is not the command either ("sudo -u root
		// stat …", "env -u FOO stat …", "timeout -s KILL 5 stat …"): the
		// write guard peels the known sudo value flags the same way
		// (protected_write.go); a flag whose value is a separate word is
		// consumed whenever the flag word itself is a wrapper word.
		if bashWrapperValueFlags[word] || (isTimeout && word == "-s") {
			idx++
		}
		idx++
	}
	// A "for f in <words>" header binds the loop variable to its words for
	// the segments that follow ("for f in <path>; do stat $f; done"): the
	// words count as targets of the governed command, carried via vars.
	if len(raw) >= 2 && shellDequote(subst(raw[0])) == "for" && isAssignableName(shellDequote(subst(raw[1]))) {
		list := raw[2:]
		if len(list) > 0 && shellDequote(subst(list[0])) == "in" {
			list = list[1:]
		}
		for _, w := range list {
			word := strings.TrimSuffix(shellDequote(subst(w)), ";")
			if isPathLikeOperand(word) {
				vars[shellDequote(subst(raw[1]))] = word
			}
		}
		// The header itself runs no operation; the governed segments do.
		return blockSegment{}, false
	}
	if idx >= len(raw) {
		return blockSegment{}, false
	}
	exeWord := shellDequote(subst(raw[idx]))
	if exeWord == "" {
		return blockSegment{}, false
	}
	exe := commandName(exeWord)
	rest := raw[idx+1:]

	// bash -lc 'stat …' runs the inner command; judge that one. The body
	// index reuses the write guard's flag walk (clustered options, options
	// after -c, -o values).
	if bashShells[exe] {
		if bodyIdx := shellCommandBodyIndex(raw, vars, idx+1); bodyIdx > idx {
			body := strings.Trim(nestedShellBody(segment, bodyIdx), "\"'`")
			return firstCompletedSegment(parseBlockOperation(body))
		}
		return blockSegment{executables: []string{exe}}, true
	}

	if exe == "cd" {
		return blockSegment{}, false
	}
	seg := blockSegment{executables: []string{exe}}
	redirectWords := segmentRedirectWords(segment, raw, idx)
	for i, w := range rest {
		if redirectWords[i] {
			continue
		}
		word := strings.TrimSuffix(strings.TrimSuffix(shellDequote(subst(w)), ";"), ",")
		word = strings.TrimPrefix(word, "(")
		word = strings.TrimSuffix(word, ")")
		if word == "" || strings.HasPrefix(word, "-") {
			continue
		}
		if isPathLikeOperand(word) {
			seg.targets = append(seg.targets, strings.ToLower(expandHomeTokens(word)))
		}
	}
	return seg, true
}

// firstCompletedSegment returns the first segment of an inner shell body:
// the operation the shell runs first is the one to judge.
func firstCompletedSegment(op blockOperation) (blockSegment, bool) {
	if len(op.segments) == 0 {
		return blockSegment{}, false
	}
	return op.segments[0], true
}

// segmentRedirectWords marks the operand words of one segment that are a
// redirect operator or its target: they are not files the executable runs
// against ("stat …/checkpoint.json > …/preview.html" stats the first file).
// The mask keeps quoted ">" bytes inert, like the write guard (YM-383).
func segmentRedirectWords(segment string, raw []string, verbIdx int) []bool {
	rest := raw[verbIdx+1:]
	marks := make([]bool, len(rest))
	masked := maskWords(segment)
	if len(masked) != len(raw) {
		return marks
	}
	for i := range raw {
		off := i - verbIdx - 1
		if off < 0 || off >= len(marks) {
			continue
		}
		if _, nextWord, redirect := redirectTargets(masked[i], raw[i]); redirect {
			marks[off] = true
			if nextWord && off+1 < len(marks) {
				marks[off+1] = true
			}
		}
	}
	return marks
}

// rawSegmentWords splits a segment on whitespace keeping quoted spans in
// their word, like the shell does for the shapes the block cares about.
func rawSegmentWords(segment string) []string {
	var words []string
	for i := 0; i < len(segment); {
		for i < len(segment) && (segment[i] == ' ' || segment[i] == '\t' || segment[i] == '\n' || segment[i] == '\r') {
			i++
		}
		if i >= len(segment) {
			break
		}
		start := i
		var quote byte
		for i < len(segment) {
			c := segment[i]
			if quote != 0 {
				if c == quote {
					quote = 0
				}
				i++
				continue
			}
			if c == '\'' || c == '"' || c == '`' {
				quote = c
				i++
				continue
			}
			if c == '\\' && i+1 < len(segment) {
				i += 2
				continue
			}
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				break
			}
			i++
		}
		words = append(words, segment[start:i])
	}
	return words
}

// shellLeadingKeywords are the words a shell reads before the simple command
// they govern ("if stat …; then …", "for f in …; do stat …; done"). They are
// peeled like wrappers so the governed command is the segment's operation.
var shellLeadingKeywords = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "fi": true,
	"for": true, "while": true, "until": true, "do": true, "done": true,
	"case": true, "esac": true, "in": true, "!": true, "time": true,
}

// isPathLikeOperand reports whether a word names something the command runs
// against: it carries a path separator, a dot (file name), or a home anchor.
// Flag values like the "%z" of stat or the ".status" filter of jq are not
// targets — ".status" has no separator and no second dot, so it stays out.
func isPathLikeOperand(word string) bool {
	if strings.Contains(word, "/") || strings.HasPrefix(word, "~/") || strings.HasPrefix(word, "$HOME") || strings.HasPrefix(word, "${HOME}") {
		return true
	}
	// A bare file name ("preview.html", "notes.txt"): a dot that is neither
	// leading-only nor trailing, and no leading dash survived above.
	return strings.LastIndex(word, ".") > 0 && !strings.HasSuffix(word, ".")
}

// blockOperationMatches reports whether the pending input repeats the failed
// operation: some pending segment runs the same executable against the
// failed target file (same segment — operands from another segment of a
// pipe or chain do not count). The target matches by basename — a truncated
// transcript keeps the file name even when the directory is cut, and a cd
// chain in the pending command resolves to the same basename.
//
// When the failed command names no target file at all (truncated before the
// operand, or a command like `make deploy`), the executable match alone
// decides. When it names no executable either (path-only transcripts such as
// "rm -rf ~/.claude/yesmem", whose verbs extractKeywords drops), the caller
// keeps the legacy score verdict — that class is deliberate (YM-310).
func blockOperationMatches(pending blockOperation, failed blockOperation) bool {
	if len(failed.segments) == 0 || len(pending.segments) == 0 {
		return false
	}
	for _, fs := range failed.segments {
		for _, ps := range pending.segments {
			if !segmentExeMatch(fs, ps) {
				continue
			}
			if len(fs.targets) == 0 {
				return true
			}
			for _, ft := range fs.targets {
				if segmentTargetMatch(ft, ps.targets, failed.truncated) {
					return true
				}
			}
		}
	}
	return false
}

// segmentExeMatch reports whether two segments run the same executable.
func segmentExeMatch(failed, pending blockSegment) bool {
	for _, fe := range failed.executables {
		for _, pe := range pending.executables {
			if fe == pe {
				return true
			}
		}
	}
	return false
}

// segmentTargetMatch reports whether the failed target is among the pending
// segment's targets: exact path, basename (cd chains, truncated directory),
// or — for a truncated transcript — a >=20-char prefix of the pending path.
func segmentTargetMatch(failedTarget string, pendingTargets []string, truncated bool) bool {
	fBase := filepath.Base(failedTarget)
	if fBase == "." || fBase == "/" || fBase == "" {
		return false
	}
	for _, pt := range pendingTargets {
		if pt == failedTarget || filepath.Base(pt) == fBase {
			return true
		}
		// Truncated transcript: the failed target is a prefix of the
		// pending one (cut before the basename). A prefix match on a
		// path of at least 20 chars is specific enough to name the
		// operation the failure came from.
		if truncated && len(pt) > len(failedTarget) && strings.HasPrefix(pt, failedTarget) && len(failedTarget) >= 20 {
			return true
		}
	}
	return false
}

// pendingBlockOperation builds the pending side for a tool call: a Bash input
// is the command itself, a REPL input contributes its sh() bodies (the same
// extraction the protected-write guard uses).
func pendingBlockOperation(toolName, inputStr string) blockOperation {
	switch toolName {
	case "Bash":
		return parseBlockOperation(inputStr)
	case "REPL":
		var op blockOperation
		for _, cmd := range los31eReplShellCommands(inputStr) {
			op.segments = append(op.segments, parseBlockOperation(cmd).segments...)
		}
		return op
	}
	return blockOperation{}
}

// firstBlockableGotcha returns the first blockable match whose failed
// operation the pending call repeats. A candidate the operation gate turns
// away must not shadow the next one: with two escalated gotchas live, the
// pending jq must still block on the jq gotcha even when the stat gotcha
// (higher score, first in line) does not match this operation.
func firstBlockableGotcha(matches []matchedGotcha, toolName, inputStr string) *matchedGotcha {
	for i := range matches {
		got := findBlockableGotcha(matches[i : i+1])
		if got == nil {
			continue
		}
		if hardBlockOperationOK(toolName, inputStr, got.learning.Content) {
			return got
		}
	}
	return nil
}

// hardBlockOperationOK decides whether an escalated gotcha may hard-block the
// pending call. It applies to shell inputs only (Bash, REPL): a file op or
// WebFetch is not the failed shell operation, and any block there was
// already gated by the admission in RunCheck (#151) — the operation gate
// must not silently downgrade an admitted file-op block to a warning. For
// shell inputs, a parseable failed operation must match the pending one;
// without a transcript there is nothing to compare, and the score verdict
// stands (existing unit fixtures and legacy rows).
func hardBlockOperationOK(toolName, inputStr string, gContent string) bool {
	if toolName != "Bash" && toolName != "REPL" {
		return true
	}
	failed, ok := failedBlockOperation(gContent)
	if !ok || len(failed.segments) == 0 {
		return true
	}
	return blockOperationMatches(pendingBlockOperation(toolName, inputStr), failed)
}
