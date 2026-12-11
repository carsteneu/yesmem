package guard

import (
	"sort"
	"strings"
)

// The tools advice ends in a call the agent runs verbatim, so the call is checked against the generated
// registry signature before it leaves this package. The case that forced it is on record (#129888): the
// advisor recommended tools.yesmem.get_agent({agent_id}) and the tool answered "to: Missing key".
//
// Two outcomes:
//   - repairable → the call is rewritten to the registry's own parameter list, keeping the arguments the
//     tool does take and the model's reason. A call the agent can run beats a hint it cannot.
//   - not repairable → the suggestion is dropped and the answer passes with a reason, which the daemon logs.
//
// A dropped or rewritten suggestion carries a Detail starting with "suggest": that prefix is the daemon's
// marker for its log line (internal/daemon/handler_guard.go).

// suggestArg is one argument of a suggested call, kept as the model wrote it: values are text, not JSON.
type suggestArg struct {
	key   string
	value string
}

// placeholderFor is the value written for a required parameter the model left out. The guard knows the name
// and the schema type, never the value, so the shape follows the type: a number where the tool takes a
// number, so the repaired call is one the tool accepts rather than one it rejects one layer later. The number
// case is not visibly empty — the agent has to notice the "0" and supply its own id.
func placeholderFor(paramType string) string {
	switch paramType {
	case "number", "integer":
		return "0"
	case "boolean":
		return "true"
	case "array":
		return "[]"
	case "object":
		return "{}"
	}
	return `"…"`
}

const suggestCallPrefix = "tools.yesmem"

// validateSuggest checks one suggested call against the generated signature table. An empty repaired call
// means the original is usable as written; a non-empty one replaces it. ok=false means drop the suggestion.
func validateSuggest(call string) (repaired, detail string, ok bool) {
	name, args, end, readable, found := parseSuggestCall(call)
	if !found {
		return "", "suggest carries no catalogued tools call", false
	}
	signature, known := toolSignatures[name]
	if !known {
		return "", "suggest names a tool the registry does not carry: " + name, false
	}
	if !readable {
		return repairSuggest(name, signature, nil,
			"suggest repaired: "+name+" takes an object of named parameters",
			whyText(call, end),
			"the call was rewritten to the registry signature")
	}

	allowed := setOf(signature.allowed)
	var problems []string
	for _, arg := range args {
		if !allowed[arg.key] {
			problems = append(problems, "takes no parameter "+arg.key)
		}
	}
	provided := setOf(keysOf(args))
	for _, want := range signature.required {
		if !provided[want] {
			problems = append(problems, "missing required parameter "+want)
		}
	}
	if len(problems) == 0 {
		return "", "", true
	}
	sort.Strings(problems)
	correction := strings.Join(problems, "; ")
	return repairSuggest(name, signature, args, "suggest repaired: "+name+" "+correction, whyText(call, end), correction)
}

// repairSuggest writes the call with the registry's parameter list: the arguments the tool does take, kept in
// name order, and a placeholder for every required parameter the model left out. The correction travels with
// the hint, not only with the log: the agent reads the suggestion, and a silently dropped argument is a
// differently behaving call.
func repairSuggest(name string, signature toolSignature, args []suggestArg, detail, why, correction string) (string, string, bool) {
	allowed := setOf(signature.allowed)
	values := map[string]string{}
	for _, arg := range args {
		if !allowed[arg.key] {
			continue
		}
		if _, seen := values[arg.key]; !seen {
			values[arg.key] = arg.value
		}
	}
	for _, want := range signature.required {
		if _, ok := values[want]; !ok {
			values[want] = placeholderFor(signature.requiredTypes[want])
		}
	}
	names := make([]string, 0, len(values))
	for key := range values {
		names = append(names, key)
	}
	sort.Strings(names)
	pairs := make([]string, 0, len(names))
	for _, key := range names {
		value := values[key]
		if value == "" {
			value = placeholderFor(signature.requiredTypes[key])
		}
		pairs = append(pairs, key+": "+value)
	}
	call := suggestCallPrefix + "." + name + "({" + strings.Join(pairs, ", ") + "})"
	return call + why + " (corrected: " + correction + ")", detail, true
}

// parseSuggestCall reads the call forms the prompt allows: tools.yesmem.<tool>({...}) and
// tools.yesmem["<tool>"]({...}). found reports whether a call form is there at all; readable whether its
// argument list is an object literal. A call without an object (get_agent("x")) is found but not readable,
// which is a repair, not a pass. end is the offset just past the call's closing parenthesis, so the model's
// reason can be cut where the call really ends.
func parseSuggestCall(call string) (name string, args []suggestArg, end int, readable, found bool) {
	at := strings.Index(call, suggestCallPrefix)
	if at < 0 {
		return "", nil, 0, false, false
	}
	rest := call[at+len(suggestCallPrefix):]
	switch {
	case strings.HasPrefix(rest, "."):
		name = takeIdentifier(rest[1:])
		rest = rest[1+len(name):]
	case strings.HasPrefix(rest, `["`), strings.HasPrefix(rest, `['`):
		quote := rest[1]
		closing := strings.IndexByte(rest[2:], quote)
		if closing < 0 || !strings.HasPrefix(rest[2+closing+1:], "]") {
			return "", nil, 0, false, true
		}
		name = rest[2 : 2+closing]
		rest = rest[2+closing+1+1:]
	default:
		return "", nil, 0, false, true
	}
	trimmed := strings.TrimLeft(rest, " \t\n")
	if !strings.HasPrefix(trimmed, "(") {
		return name, nil, 0, false, true
	}
	parenAt := len(call) - len(trimmed)
	inside := strings.TrimLeft(trimmed[1:], " \t\n")
	if strings.HasPrefix(inside, ")") {
		// Past the closing parenthesis, not on it: the spaces between the two are part of what was skipped.
		return name, nil, parenAt + len(trimmed) - len(inside) + 1, true, true
	}
	if !strings.HasPrefix(inside, "{") {
		return name, nil, 0, false, true
	}
	objectAt := len(call) - len(inside)
	body, closedAt, ok := balancedObject(inside, objectAt)
	if !ok {
		return name, nil, 0, false, true
	}
	// The closing parenthesis follows the object literal; anything else is not the call shape.
	tail := strings.TrimLeft(call[closedAt:], " \t\n")
	if !strings.HasPrefix(tail, ")") {
		return name, nil, 0, false, true
	}
	return name, parseArgs(body), len(call) - len(tail) + 1, true, true
}

// whyText keeps the model's reason after the call: a repaired call is still advice, and the reason is the
// part that tells the agent when it applies. It starts at the call's end, never at the first parenthesis in
// the text — an argument value may carry one.
func whyText(call string, end int) string {
	if end <= 0 || end >= len(call) {
		return ""
	}
	why := strings.TrimSpace(call[end:])
	if why == "" {
		return ""
	}
	if strings.HasPrefix(why, "—") || strings.HasPrefix(why, "-") {
		return " " + why
	}
	return " — " + why
}

// takeIdentifier reads a tool name: letters, digits, underscores.
func takeIdentifier(text string) string {
	end := 0
	for end < len(text) {
		c := text[end]
		if c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			end++
			continue
		}
		break
	}
	return text[:end]
}

// balancedObject returns the text inside the object literal that starts text, and the offset just past its
// closing brace in the caller's own coordinates (offset + position). Strings are honoured, so a JSON document
// passed as an argument value cannot end the object.
func balancedObject(text string, offset int) (string, int, bool) {
	depth := 0
	var quote byte
	for i := 0; i < len(text); i++ {
		c := text[i]
		if quote != 0 {
			if c == '\\' {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'', '`':
			quote = c
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return text[1:i], offset + i + 1, true
			}
		}
	}
	return "", 0, false
}

// parseArgs splits an argument object into its top-level pairs. Commas and colons inside a value (a nested
// array, a JSON string) stay in the value.
func parseArgs(body string) []suggestArg {
	var args []suggestArg
	for _, part := range splitTopLevel(body, ',') {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, value, found := splitOnce(part, ':')
		if !found {
			// JavaScript shorthand: the name is the argument, the value is the model's business.
			args = append(args, suggestArg{key: trimKey(part)})
			continue
		}
		args = append(args, suggestArg{key: trimKey(key), value: strings.TrimSpace(value)})
	}
	return args
}

// splitTopLevel splits on a separator outside strings and outside braces, brackets and parentheses.
func splitTopLevel(text string, separator byte) []string {
	var parts []string
	depth := 0
	var quote byte
	start := 0
	for i := 0; i < len(text); i++ {
		c := text[i]
		if quote != 0 {
			if c == '\\' {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'', '`':
			quote = c
		case '{', '[', '(':
			depth++
		case '}', ']', ')':
			depth--
		default:
			if c == separator && depth == 0 {
				parts = append(parts, text[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, text[start:])
}

// splitOnce cuts at the first top-level separator.
func splitOnce(text string, separator byte) (string, string, bool) {
	parts := splitTopLevel(text, separator)
	if len(parts) < 2 {
		return text, "", false
	}
	return parts[0], strings.Join(parts[1:], string(separator)), true
}

func trimKey(key string) string {
	return strings.Trim(strings.TrimSpace(key), `"'`)
}

func setOf(values []string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}
	return set
}

func keysOf(args []suggestArg) []string {
	keys := make([]string, 0, len(args))
	for _, arg := range args {
		keys = append(keys, arg.key)
	}
	return keys
}
