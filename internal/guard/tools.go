package guard

import (
	"strings"
)

// maxToolsContextChars bounds the harness addendum for the tools question. It is larger than the rule guard's
// because the caller sends the recent turns alongside the plan; the risk profile is the same, so the cap is
// the only difference.
const maxToolsContextChars = 10000

// toolsSystemPrompt is the static half of the tools question: instruction, catalogue, answer shape. All three
// are constant, so the gateway's prefix cache pays for them once per conversation instead of per call.
const toolsSystemPrompt = "You advise an agent on which YesMem tool to use. Output ONLY valid JSON. Do not " +
	"reason, explain, or think. No explanation.\n\n" + ToolsDoc + toolsResponseOptions

const toolsResponseOptions = `
Response options:
- SUGGEST: another tool or cap serves the intent better → {"decision":"SUGGEST","suggest":"tools.yesmem.<tool>({...}) — one line why"}
- BLOCK: only when the call reads from the wrong data source or performs a destructive act the user did not ask for → {"decision":"BLOCK","violations":["<what is wrong>"]}
- PASS: the call is fine → {"decision":"PASS"}

For SUGGEST, the suggest field MUST contain the call itself, written exactly as the agent would type it, with the
tool's own parameter names and nothing else — no fields the harness injected. For BLOCK, the violation MUST name
the wrong data source or the unrequested destructive act.

A code tool is only an option for a path inside the INDEXED PROJECTS block. For a path outside it, say nothing:
a suggestion the index cannot answer costs the agent a search that finds nothing.`

// checkTools answers the third question of the RPC: which tool or cap serves this call better. Nothing here
// is enforced by the core — the answer is advice, and the caller decides how to render it.
func checkTools(req Request) Decision {
	resolution, err := resolve(req.DataDir)
	if err != nil || resolution.APIKey == "" {
		return Decision{Decision: "PASS", Detail: "no guard credential"}
	}
	context, truncated := truncateContextFor(req.Purpose, req.Context)
	req.Context = context
	// The catalogue is the "rules" of this question: static, passed to the cache key, and the only part of
	// the prompt a second call can reuse.
	decision := judge(resolution, req, ToolsDoc)
	decision.Truncated = truncated
	return decision
}

// truncateContextFor bounds the harness addendum per question. The two purposes carry different amounts of
// text and therefore different caps; the guard stays at the bound its prompt has always used.
func truncateContextFor(purpose, context string) (string, bool) {
	if purpose != PurposeTools {
		return truncateContext(context)
	}
	if len(context) <= maxToolsContextChars {
		return context, false
	}
	return context[:maxToolsContextChars], true
}

// buildToolsSubject is the variable half of the tools prompt, in a fixed order: what exists, what was said,
// what is planned, then the call under judgement. The call comes last because it is the question.
func buildToolsSubject(req Request) string {
	var b strings.Builder
	// The indexed roots come first: they bound where the code tools answer at all, and advice that ignores the
	// bound sends the agent to a search that finds nothing (2026-11-19: a file in the opencode fork).
	if len(req.IndexedRoots) > 0 {
		b.WriteString("INDEXED PROJECTS (the code tools answer only inside these roots):\n")
		for _, root := range req.IndexedRoots {
			b.WriteString("  " + root + "\n")
		}
		b.WriteString("\n")
	}
	if caps := strings.TrimSpace(req.Caps); caps != "" {
		b.WriteString("CAPABILITIES (name — description; run through execute_cap):\n")
		b.WriteString(caps)
		b.WriteString("\n\n")
	}
	if context := strings.TrimSpace(req.Context); context != "" {
		b.WriteString("CONTEXT (recent conversation):\n")
		b.WriteString(context)
		b.WriteString("\n\n")
	}
	if plan := strings.TrimSpace(req.Plan); plan != "" {
		b.WriteString("ACTIVE PLAN:\n")
		b.WriteString(plan)
		b.WriteString("\n\n")
	}
	b.WriteString("PROPOSED CALL:\n")
	b.WriteString(describe(req))
	return b.String()
}

// normalizeToolsDecision keeps the answer inside the tools decision set. A suggestion without a call is not
// advice an agent can act on, and a block without a named violation is model text posing as the template's
// two refusal cases; both become PASS with a reason, which the caller retries rather than caches.
func normalizeToolsDecision(d Decision) Decision {
	switch d.Decision {
	case "SUGGEST":
		if call := strings.TrimSpace(d.Suggest); call != "" {
			// The call form is the contract (tools.yesmem.<tool>(...)). A skill name in this field would be an
			// activation the caller cannot perform, and the skill nudge owns that question. The named tool must
			// be one the registry carries, and the call must fit its parameter list: a suggestion the tool
			// rejects is an instruction the agent cannot follow.
			repaired, detail, ok := validateSuggest(call)
			if !ok {
				return Decision{Decision: "PASS", Detail: detail}
			}
			if repaired != "" {
				return Decision{Decision: "SUGGEST", Suggest: repaired, Detail: detail}
			}
			return Decision{Decision: "SUGGEST", Suggest: call}
		}
	case "BLOCK":
		if len(d.Violations) > 0 {
			return Decision{Decision: "BLOCK", Violations: d.Violations}
		}
	}
	if d.Decision == "PASS" {
		return Decision{Decision: "PASS"}
	}
	return Decision{Decision: "PASS", Detail: "answer outside the tools decision set"}
}
