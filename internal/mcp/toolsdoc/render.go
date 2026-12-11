// Package toolsdoc renders the tools half of the guard prompt from the MCP registry.
//
// The catalogue used to be a hand-maintained constant, and it drifted: it named tools without their
// parameters, so the advisor recommended calls the tools reject (get_agent({agent_id}) against a required
// "to"). Rendering from RegisteredTools makes the registry the only source, and the drift test keeps the
// checked-in file in step with it.
package toolsdoc

import (
	"fmt"
	"go/format"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	mcplib "github.com/mark3labs/mcp-go/mcp"
)

// DescriptionLimit is the length of every catalogue line's description. The full registry text is 18k
// characters; the truncated catalogue is a fraction of that, and the model only needs enough to tell two
// neighbouring tools apart. internal/guard's own test asserts the same bound on the generated file.
const DescriptionLimit = 140

// areas is the catalogue's section order. It is fixed, not derived from the registry: registration order is
// an implementation detail of registerTools and would let an unrelated insertion reshuffle the prefix.
var areas = []string{
	"Memory reads",
	"Memory writes",
	"Code intelligence",
	"Caps",
	"Agents and channels",
	"Plan and scratchpad",
	"Configuration",
}

// areaByName assigns every tool of the registry to exactly one section. A tool missing here stops the
// generator: an unassigned tool would silently vanish from the catalogue the model reads.
var areaByName = map[string]string{
	"hybrid_search":        "Memory reads",
	"search":               "Memory reads",
	"deep_search":          "Memory reads",
	"query_facts":          "Memory reads",
	"get_learnings":        "Memory reads",
	"related_to_file":      "Memory reads",
	"project_summary":      "Memory reads",
	"get_session":          "Memory reads",
	"list_projects":        "Memory reads",
	"get_self_feedback":    "Memory reads",
	"get_project_profile":  "Memory reads",
	"get_compacted_stubs":  "Memory reads",
	"docs_search":          "Memory reads",
	"list_docs":            "Memory reads",
	"remember":             "Memory writes",
	"relate_learnings":     "Memory writes",
	"resolve":              "Memory writes",
	"resolve_by_text":      "Memory writes",
	"reopen":               "Memory writes",
	"pin":                  "Memory writes",
	"unpin":                "Memory writes",
	"get_pins":             "Memory writes",
	"verify_claims":        "Memory writes",
	"search_code_index":    "Code intelligence",
	"search_code":          "Code intelligence",
	"get_code_snippet":     "Code intelligence",
	"get_file_symbols":     "Code intelligence",
	"get_code_context":     "Code intelligence",
	"get_dependency_map":   "Code intelligence",
	"graph_traverse":       "Code intelligence",
	"get_coverage":         "Code intelligence",
	"get_file_index":       "Code intelligence",
	"dismiss_code_nav":     "Code intelligence",
	"skip_indexing":        "Code intelligence",
	"ingest_docs":          "Code intelligence",
	"remove_docs":          "Code intelligence",
	"get_caps":             "Caps",
	"activate_cap":         "Caps",
	"deactivate_cap":       "Caps",
	"execute_cap":          "Caps",
	"save_cap":             "Caps",
	"move_cap":             "Caps",
	"cap_store":            "Caps",
	"cap_proposal_decide":  "Caps",
	"list_cap_proposals":   "Caps",
	"register_caps":        "Caps",
	"whoami":               "Agents and channels",
	"send_to":              "Agents and channels",
	"broadcast":            "Agents and channels",
	"spawn_agent":          "Agents and channels",
	"list_agents":          "Agents and channels",
	"get_agent":            "Agents and channels",
	"relay_agent":          "Agents and channels",
	"resume_agent":         "Agents and channels",
	"stop_agent":           "Agents and channels",
	"stop_all_agents":      "Agents and channels",
	"update_agent_status":  "Agents and channels",
	"schedule":             "Agents and channels",
	"set_plan":             "Plan and scratchpad",
	"update_plan":          "Plan and scratchpad",
	"get_plan":             "Plan and scratchpad",
	"complete_plan":        "Plan and scratchpad",
	"expand_context":       "Plan and scratchpad",
	"scratchpad_read":      "Plan and scratchpad",
	"scratchpad_write":     "Plan and scratchpad",
	"scratchpad_append":    "Plan and scratchpad",
	"scratchpad_list":      "Plan and scratchpad",
	"scratchpad_delete":    "Plan and scratchpad",
	"get_config":           "Configuration",
	"set_config":           "Configuration",
	"get_persona":          "Configuration",
	"set_persona":          "Configuration",
	"quarantine_session":   "Configuration",
	"unquarantine_session": "Configuration",
	"dismiss_repl_pattern": "Configuration",
}

// Render writes the generated Go file for one registry snapshot: the catalogue constant, the parameter
// contract the guard validates suggestions against, and the file header that names the command to
// regenerate it.
func Render(tools []mcplib.Tool) (string, error) {
	byArea := map[string][]mcplib.Tool{}
	var unassigned []string
	for _, tool := range tools {
		if tool.Name == "" {
			return "", fmt.Errorf("registry carries a tool without a name")
		}
		area, ok := areaByName[tool.Name]
		if !ok {
			unassigned = append(unassigned, tool.Name)
			continue
		}
		byArea[area] = append(byArea[area], tool)
	}
	if len(unassigned) > 0 {
		sort.Strings(unassigned)
		return "", fmt.Errorf("no catalogue area for: %s", strings.Join(unassigned, ", "))
	}

	var b strings.Builder
	b.WriteString(header)
	// The catalogue is a raw string literal, so a backtick in a description would end it early. Escaping the
	// character keeps the value byte-identical instead of rewriting what the model reads.
	b.WriteString("const toolsDocCatalogue = `")
	var catalogue strings.Builder
	for _, area := range areas {
		members := byArea[area]
		if len(members) == 0 {
			continue
		}
		sort.Slice(members, func(i, j int) bool { return members[i].Name < members[j].Name })
		catalogue.WriteString("## " + area + "\n")
		for _, tool := range members {
			line, err := renderLine(tool)
			if err != nil {
				return "", err
			}
			catalogue.WriteString(line + "\n")
		}
	}
	b.WriteString(strings.ReplaceAll(catalogue.String(), "`", "` + \"`\" + `"))
	b.WriteString("`\n\n")

	b.WriteString(signatureHeader)
	sorted := make([]mcplib.Tool, len(tools))
	copy(sorted, tools)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	for _, tool := range sorted {
		b.WriteString(renderSignatureEntry(tool))
	}
	b.WriteString("}\n")
	// A generated file must read like a hand-written one: gofmt decides the map alignment, not the renderer.
	formatted, err := format.Source([]byte(b.String()))
	if err != nil {
		return "", fmt.Errorf("generated file does not parse: %w", err)
	}
	return string(formatted), nil
}

const header = `// Code generated by cmd/gentoolsdoc from the MCP registry (internal/mcp.RegisteredTools). DO NOT EDIT.
//
// Regenerate: go generate ./internal/guard/   —   or, from the repository root:
// go run ./cmd/gentoolsdoc -out internal/guard/tools_doc_gen.go
package guard

// toolsDocCatalogue is the generated half of ToolsDoc: one line per registered tool, grouped by area. The
// signature is the registry's own (a star marks a required parameter), the description the tool's own text,
// cut at 140 runes. ToolsDoc composes it with the hand-written advice that tells neighbouring tools apart.
`

const signatureHeader = `
// toolSignatures is the generated parameter contract: the names a call may carry and the ones the schema
// marks required. The tools guard checks every suggested call against it, so a suggestion cannot name a
// parameter the tool does not take or leave out one the schema requires. A rule the schema cannot express —
// "to or session_id, one of them" (resume_agent) — is not enforced here; the tool answers that itself.
var toolSignatures = map[string]toolSignature{
`

// renderLine writes one catalogue line: name and signature, then the description.
func renderLine(tool mcplib.Tool) (string, error) {
	params, err := renderParams(tool)
	if err != nil {
		return "", err
	}
	return "- " + oneLine(tool.Name) + "(" + params + ") — " + describe(tool), nil
}

// renderParams writes the parameter list in name order. Required carries a star, optional a question mark;
// the order does not depend on the registry's declaration order, so a reshuffled registration cannot shift
// the cached prefix.
func renderParams(tool mcplib.Tool) (string, error) {
	required, err := requiredSet(tool)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(tool.InputSchema.Properties))
	for name := range tool.InputSchema.Properties {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		mark := "?"
		if required[name] {
			mark = "*"
		}
		parts = append(parts, oneLine(name)+mark+": "+renderType(tool.InputSchema.Properties[name]))
	}
	return strings.Join(parts, ", "), nil
}

// renderType writes one property's type as the schema declares it: the base type and, for an array, its item
// type. The registry's schemas carry no enum today; when one appears, this is where its values would go.
func renderType(property any) string {
	schema, ok := property.(map[string]any)
	if !ok {
		return "any"
	}
	base, _ := schema["type"].(string)
	if base == "" {
		base = "any"
	}
	if base == "array" {
		if items, ok := schema["items"].(map[string]any); ok {
			if itemType, ok := items["type"].(string); ok && itemType != "" {
				return "array<" + itemType + ">"
			}
		}
		return "array"
	}
	return base
}

// describe writes the tool's own description, collapsed to one line and cut at DescriptionLimit with the cut
// marked. Line breaks become spaces: a catalogue line must stay one line, or a description could forge a
// section heading in the prompt.
func describe(tool mcplib.Tool) string {
	description := strings.Join(strings.Fields(tool.Description), " ")
	if description == "" {
		description = "(no description)"
	}
	if utf8.RuneCountInString(description) <= DescriptionLimit {
		return description
	}
	cut := []rune(description)[:DescriptionLimit-len("...")]
	return strings.TrimRight(string(cut), " ") + "..."
}

// renderSignatureEntry writes one line of the parameter contract. A tool without parameters gets an empty
// contract, which the guard reads as "no parameter is allowed here". Names are quoted (strconv.Quote), never
// pasted: a quote in a schema name would otherwise build a different value than the schema declares.
func renderSignatureEntry(tool mcplib.Tool) string {
	required := make([]string, 0, len(tool.InputSchema.Required))
	required = append(required, tool.InputSchema.Required...)
	sort.Strings(required)
	allowed := make([]string, 0, len(tool.InputSchema.Properties))
	for name := range tool.InputSchema.Properties {
		allowed = append(allowed, name)
	}
	sort.Strings(allowed)
	requiredTypes := map[string]string{}
	for _, name := range required {
		property, ok := tool.InputSchema.Properties[name].(map[string]any)
		if !ok {
			continue
		}
		if propertyType, ok := property["type"].(string); ok && propertyType != "" && propertyType != "string" {
			requiredTypes[name] = propertyType
		}
	}
	if len(required) == 0 && len(allowed) == 0 {
		return "\t" + strconv.Quote(oneLine(tool.Name)) + ": {},\n"
	}
	entry := "\t" + strconv.Quote(oneLine(tool.Name)) + ": {"
	if len(required) > 0 {
		entry += "required: " + stringList(required)
	}
	if len(allowed) > 0 {
		if len(required) > 0 {
			entry += ", "
		}
		entry += "allowed: " + stringList(allowed)
	}
	if len(requiredTypes) > 0 {
		types := make([]string, 0, len(requiredTypes))
		for name := range requiredTypes {
			types = append(types, name)
		}
		sort.Strings(types)
		pairs := make([]string, 0, len(types))
		for _, name := range types {
			pairs = append(pairs, strconv.Quote(oneLine(name))+": "+strconv.Quote(requiredTypes[name]))
		}
		entry += ", requiredTypes: map[string]string{" + strings.Join(pairs, ", ") + "}"
	}
	return entry + "},\n"
}

func stringList(values []string) string {
	quoted := make([]string, 0, len(values))
	for _, value := range values {
		quoted = append(quoted, strconv.Quote(oneLine(value)))
	}
	return "[]string{" + strings.Join(quoted, ", ") + "}"
}

// oneLine collapses whitespace so no schema value can end the catalogue line it sits in: the catalogue is a
// static prompt prefix carried by every call, and a forged line would be read as another tool.
func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// requiredSet reads the schema's required list. A name listed as required but absent from the properties is
// a registry defect the generator must not paper over: the guard would demand a parameter the tool cannot
// document.
func requiredSet(tool mcplib.Tool) (map[string]bool, error) {
	required := make(map[string]bool, len(tool.InputSchema.Required))
	for _, name := range tool.InputSchema.Required {
		if _, ok := tool.InputSchema.Properties[name]; !ok {
			return nil, fmt.Errorf("tool %s requires %q, which is not a property", tool.Name, name)
		}
		required[name] = true
	}
	return required, nil
}
