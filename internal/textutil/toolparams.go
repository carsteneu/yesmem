package textutil

import (
	"regexp"
	"strings"
)

// annotationMarker is what an already annotated name carries directly after it.
// Its presence is the idempotency test: a second pass must not stack a second
// pair of names onto the first.
const annotationMarker = " (Claude Code)"

// opencodeNames maps a Claude Code tool parameter to the name the opencode tool
// expects for the same argument.
var opencodeNames = map[string]string{
	"old_string":  "oldString",
	"new_string":  "newString",
	"replace_all": "replaceAll",
	"file_path":   "path",
}

// toolParamRE matches the Claude Code parameter names. Underscores count as word
// characters in RE2, so the boundaries keep names such as my_old_string_var and
// old_strings out of the match.
var toolParamRE = regexp.MustCompile(`\b(old_string|new_string|replace_all|file_path)\b`)

// AnnotateToolParamNames names both spellings of a tool parameter, so a reader
// on either harness sees the name its tools accept:
//
//	old_string -> old_string (Claude Code) / oldString (opencode)
//
// The rewrite runs on stored learnings: a model trained on the Claude Code
// schema copies old_string into an opencode edit call, where the key is dropped
// and the call fails. Fenced code blocks stay untouched — there the text is a
// code sample, and rewriting it would falsify the sample. Inline code is
// annotated, because an inline parameter name is exactly what a model copies;
// no backtick is inserted, so the surrounding markup stays balanced.
func AnnotateToolParamNames(content string) string {
	if content == "" {
		return content
	}
	lines := strings.Split(content, "\n")
	inFence := false
	for i, line := range lines {
		if isFenceLine(line) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		lines[i] = annotateLine(line)
	}
	return strings.Join(lines, "\n")
}

func isFenceLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	// A line that opens and closes a span (```name```) is inline code, not a
	// fence: counting only one marker keeps that line annotatable and stops it
	// from swallowing everything after it.
	return strings.Count(trimmed, "```")+strings.Count(trimmed, "~~~") == 1
}

// skipAsCode reports whether the match sits in something other than prose: a path
// segment, a file extension, or a JSON key. Annotating those turns a filename into
// nonsense and a JSON object into invalid JSON.
func skipAsCode(before, after string) bool {
	if strings.HasSuffix(before, "/") || strings.HasPrefix(after, ".") {
		return true
	}
	return strings.HasSuffix(before, `"`) && strings.HasPrefix(after, `":`)
}

// alreadyAnnotated tolerates spacing a foreign writer left between the name and
// the marker.
func alreadyAnnotated(after string) bool {
	return strings.HasPrefix(strings.TrimLeft(after, " \t\n"), "(Claude Code)")
}

func annotateLine(line string) string {
	matches := toolParamRE.FindAllStringIndex(line, -1)
	if len(matches) == 0 {
		return line
	}
	var b strings.Builder
	b.Grow(len(line) + len(matches)*len(" / oldString (opencode)"))
	last := 0
	for _, m := range matches {
		b.WriteString(line[last:m[0]])
		name := line[m[0]:m[1]]
		after := line[m[1]:]
		b.WriteString(name)
		if alreadyAnnotated(after) || skipAsCode(line[:m[0]], after) {
			last = m[1]
			continue
		}
		b.WriteString(annotationMarker)
		b.WriteString(" / ")
		b.WriteString(opencodeNames[name])
		b.WriteString(" (opencode)")
		last = m[1]
	}
	b.WriteString(line[last:])
	return b.String()
}
