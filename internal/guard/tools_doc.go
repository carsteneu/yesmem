package guard

import "sort"

//go:generate go run ../../cmd/gentoolsdoc -out tools_doc_gen.go

// PurposeTools is the third question the same RPC answers: which tool or cap serves this call better. The
// answer is advice, never a rejection of the call's own rules.
const PurposeTools = "tools"

// toolsDocDescLimit is the length of every catalogue line's description. The generated file cuts every
// description here (cmd/gentoolsdoc, internal/mcp/toolsdoc); the test below is the bound on the result.
const toolsDocDescLimit = 140

// toolSignature is the generated parameter contract of one tool: the names a call must carry and the names it
// may carry. A tool without parameters carries two empty lists, and a call with any parameter at all is then
// wrong for it. requiredTypes names the schema type of a required parameter that is not a string, so a
// repaired call writes a placeholder of the right shape.
type toolSignature struct {
	required      []string
	allowed       []string
	requiredTypes map[string]string
}

// CatalogueToolNames lists every tool the catalogue carries. It is the guard's own registry view, generated
// from the MCP server's, so the document the model reads and the names a suggestion may use cannot diverge.
func CatalogueToolNames() []string {
	names := make([]string, 0, len(toolSignatures))
	for name := range toolSignatures {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ToolsDoc is the static half of the tools prompt: the instruction, the generated catalogue with one
// signature per tool, then the pairs that are most often confused and the two cases in which the advice may
// refuse a call. It is a constant on purpose: the prompt cache pays for the prefix once, and a
// deterministically ordered catalogue cannot shift a cached prefix from under the gateway.
const ToolsDoc = toolsDocHeader + toolsDocCatalogue + toolsDocAdvice

// toolsDocHeader is hand-written. It teaches the line shape the generated catalogue uses, so a reader can
// tell a required parameter from an optional one without the schema.
const toolsDocHeader = `# YesMem tools and caps

You advise an agent on which YesMem tool to use. The agent works in opencode V2 Code Mode: every call is
tools.yesmem.<tool>({...}) inside execute. A cap is never called directly; it runs through
tools.yesmem.execute_cap({name: "<cap>", fn: "<function>", args: '{"key":"value"}'}).

The catalogue below is generated from the registry the MCP server publishes: one line per tool, in this
shape:

  <name>(<parameter>*: <type>, <parameter>?: <type>) — the tool's own description, cut at 140 characters

A star marks a parameter the call must carry, a question mark one it may carry, and the list is complete: a
parameter the line does not name is a parameter the tool does not take. Write every suggestion with these
names. The confusion pairs carry the distinction the descriptions leave out.

The CAPABILITIES block in the prompt lists the installed caps, one line each, name and description. A cap is
not a tool of the catalogue: it runs through execute_cap with the name of one of its functions.

CATALOGUE

`

// toolsDocAdvice is hand-written and stays out of the generator: a confusion pair names two tools at once and
// carries no signature, and the refusal cases are policy, not registry data.
const toolsDocAdvice = `
## Confusion pairs (the usual mistakes)

- hybrid_search vs search vs deep_search vs query_facts: hybrid_search is the default memory access (semantic
  plus keyword over learnings). search finds exact phrases in past conversation logs. deep_search returns raw
  past messages with surrounding context. query_facts filters learning metadata by entity, action or keyword
  and is the right call for "all learnings about X" or "everything we know about this file".
- get_learnings vs query_facts: get_learnings filters by category, project, date or id; query_facts filters by
  metadata. A question about a component is query_facts; a question about a category is get_learnings.
- search_code_index vs search_code vs get_code_snippet: the index finds symbols by name, search_code searches
  file contents and returns call sites, get_code_snippet returns the source of one qualified name. Never
  answer a symbol question from memory of a file.
- graph_traverse vs get_code_context: graph_traverse walks all call paths from a node; get_code_context gives
  direct callers, callees and referenced types. A reachability question is graph_traverse.
- get_file_symbols vs get_file_index: a line map of one file versus a directory listing with gotcha annotations.
- execute_cap vs activate_cap vs shell: activate_cap loads a cap's handler into the session once; execute_cap
  runs one named function of a cap in the daemon sandbox; neither is a shell command. A cap that reads a
  database is not a reason to shell out.
- execute_cap vs a cap that queries: execute_cap runs one function of a cap; a cap such as cap_search or
  cap_collect reads the tables a cap has stored, and both are caps, not tools, so they run through execute_cap.
- remember vs save_cap: a learning is knowledge for later sessions; a cap is a runnable tool. A one-off
  pipeline that will be retyped belongs in save_cap, a discovered constraint in remember.
- scratchpad_write vs remember: the scratchpad is shared state for parallel and later sessions of the same
  project; memory is long-term knowledge with categories and decay.
- get_plan vs todowrite: get_plan returns the thread-scoped plan that survives context collapse; todowrite is
  the session's own step list. After a collapse the plan is the anchor, not the todo list.
- set_plan vs update_plan vs complete_plan: set replaces the plan, update marks or edits steps in place,
  complete closes it. Updating means update_plan, never a second set_plan.
- resolve vs resolve_by_text vs complete_plan: resolve takes an id, resolve_by_text matches a task's text,
  complete_plan closes a plan. A finished task is resolved, not deleted.
- send_to vs broadcast: one session (or a channel) versus every session of a project.
- get_pins vs get_persona: pins are instructions the user set, persona is the derived profile.
- remember vs pin: a pin is visible in every turn, a learning is recalled when relevant. Only a constraint
  that must never be missed becomes a pin.

## When to refuse a call (BLOCK)

Two cases only, everything else is SUGGEST or PASS:
- Wrong data source: a shell command (grep, rg, find, cat, sed, ls) reads code files of a project the index
  covers, when search_code_index, search_code, get_code_snippet or get_file_index answer the same question
  exactly and without a shell. Also: answering a memory question from the conversation when hybrid_search or
  query_facts holds the record.
- Destructive without instruction: a call that deletes, force-pushes, rewrites history or overwrites work, and
  the user did not ask for it in the context shown.

A skill suggestion is not your job, the skill nudge owns it. Never suggest a tool that is not in the
catalogue. At most one suggestion per call.
`
