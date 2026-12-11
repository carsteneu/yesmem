// tools_guard — the opencode side of the tools question (purpose "tools" of guard_check).
//
// The advice is not made here: internal/guard owns the catalogue, the prompt and the answer cache, and the
// daemon serves it. This file owns what belongs to a harness event: WHEN the question is worth asking, the
// context the daemon cannot see, and where the hint lands.
//
// Three decisions carry the design:
//
// 1. Once per turn and collision group. The question costs a model round trip (p50 ~2.3s), and the second
//    call of a group would be asked the same thing. A failed call re-opens it: an agent that just errored is
//    the one that needs the pointer.
// 2. The hint never lands on an inner Code Mode result. execute.after fires for the outer `execute` and for
//    every inner tools.yesmem.* call, and the inner result is the JS return value of the agent's own script:
//    mutating it breaks the script's JSON (codemode/tool.ts:144). Hints are collected per message and
//    delivered with the next result the model is guaranteed to read as text — the outer execute, or a direct
//    tool call.
// 3. Fail open. A transport failure or a slow daemon is PASS: the advisor may never be the reason a call
//    fails.

import { Error as ToolError } from "@opencode/plugin/promise/tool"
import { conversationStore, entryLabel, MAX_CONVERSATION_LINE_CHARS } from "./conversation"
import { debugLog } from "./log"
import type { YesMemRPC } from "./rpc"

export type ToolsDecision = {
  decision: string
  suggest?: string
  violations?: string[]
  detail?: string
  model?: string
  truncated?: boolean
}

/** The daemon's own bound for this question (internal/guard tools.go). */
export const MAX_TOOLS_CONTEXT_CHARS = 10000
/** Wider dialogue window than rule_guard (6/6), within the 10k advisor budget. */
export const MAX_TOOLS_CONVERSATION_LINES = 12
export const MAX_TOOLS_TOOL_CALLS = 10
/** Below the rule guard's 40s: the advice is worth less than the call it advises on. */
export const TOOLS_RPC_TIMEOUT_MS = 8000
/** The daemon's cap for this question, less the room the calls and the conversation need: one pasted
 * requirement may not starve them the way it once starved the rule guard's notes. */
const MAX_REQUIREMENT_CHARS = MAX_TOOLS_CONTEXT_CHARS - 3000
const MAX_HINT_CHARS = 900
const MAX_TRACKED_MESSAGES = 8

/**
 * The collision groups. Two tools in one group answer the same intent, so one hint per group per turn is the
 * whole point; a tool outside every group is never worth a round trip.
 *
 * Keys are the harness tool names: the code-mode tools carry the namespace prefix ("yesmem_hybrid_search"),
 * the direct ones do not.
 */
export const collisionGroups: Record<string, string> = {
  yesmem_hybrid_search: "memory-read",
  yesmem_search: "memory-read",
  yesmem_deep_search: "memory-read",
  yesmem_query_facts: "memory-read",
  yesmem_get_learnings: "memory-read",
  yesmem_execute_cap: "caps",
  yesmem_activate_cap: "caps",
  yesmem_get_caps: "caps",
  yesmem_cap_store: "caps",
  yesmem_set_plan: "plan",
  yesmem_update_plan: "plan",
  yesmem_get_plan: "plan",
  yesmem_complete_plan: "plan",
  yesmem_search_code_index: "code",
  yesmem_search_code: "code",
  yesmem_get_code_snippet: "code",
  yesmem_get_file_index: "code",
  yesmem_get_file_symbols: "code",
  // A shell read of indexed code is the wrong-data-source case the catalogue is there to catch.
  shell: "code-proxy",
  grep: "code-proxy",
  glob: "code-proxy",
  read: "code-proxy",
}

/**
 * Calls that cannot pick a wrong data source: bookkeeping that writes the plan or activates a skill, and the
 * code-mode wrapper itself. Everything else — including a plain read or a webfetch — is judged, because the
 * catalogue answers intents the collision groups never named.
 */
export const SKIP_TOOLS = new Set(["todowrite", "skill", "execute"])

export interface ToolsEvent {
  readonly tool?: string
  readonly sessionID?: string
  readonly messageID?: string
  readonly id?: string
  input?: unknown
}

export interface ToolsResultEvent {
  readonly tool?: string
  readonly id?: string
  readonly messageID?: string
  readonly status?: string
  result?: any
  error?: any
}

/**
 * toolArguments is what the advisor sees of a call: the tool's own arguments.
 *
 * The MCP proxy injects its own bookkeeping into every yesmem call (_cwd, _session_id, _source_agent,
 * _caller_pid). They are not parameters, and an advisor that reads them recommends calls that cannot work —
 * observed 2026-11-19, when a suggestion carried all three of them next to the real argument.
 */
export function toolArguments(input: unknown): Record<string, any> {
  const args: Record<string, any> = {}
  if (!input || typeof input !== "object") return args
  for (const [key, value] of Object.entries(input as Record<string, any>)) {
    if (key.startsWith("_")) continue
    args[key] = value
  }
  return args
}

/** Collapses model text before it reaches the agent: the advice carries repository content. */
function hintText(text: string): string {
  const collapsed = text
    .replace(/[\u0000-\u001f\u007f-\u009f\u2028\u2029]/g, " ")
    .replace(/\s+/g, " ")
    .trim()
  return collapsed.length > MAX_HINT_CHARS ? collapsed.substring(0, MAX_HINT_CHARS) + "…" : collapsed
}

/** The harness tool name the daemon, the groups and the catalogue all speak. */
export function catalogueName(toolName: string): string {
  return toolName.startsWith("yesmem_") ? toolName.substring("yesmem_".length) : toolName
}

export function toolsGuard(rpc: YesMemRPC, directory: string) {
  // Per session: one instance serves every session of a location (index.ts:44), and a shared capture let a
  // foreign session's turn decide this call (#128348).
  const conversation = conversationStore({
    maxLines: MAX_TOOLS_CONVERSATION_LINES,
    maxCalls: MAX_TOOLS_TOOL_CALLS,
  })
  const asked = new Map<string, Set<string>>()
  const hintsDelivered = new Map<string, number>()
  const pending = new Map<string, string[]>()
  // A failed call re-opens the question once per turn. Tracked as a set, not a flag: an unconditional
  // "lastFailed = status === error" is cleared by the next successful result of the same turn, and a parallel
  // round is the normal case in opencode V2 — the re-open would be silently dropped.
  const failedTurns = new Set<string>()
  const reopened = new Set<string>()
  // The outer execute is in flight: its inner calls share its call id, and their results are the agent's own
  // JS return values, so a hint must wait for the outer result. A direct yesmem_ call has an id of its own.
  const codeModeCalls = new Set<string>()

  function turnKey(event: ToolsEvent): string {
    return event.messageID || event.id || ""
  }

  /** Keeps the per-message maps from growing for the life of the session. */
  function trim(map: Map<string, unknown> | Set<string>) {
    while (map.size > MAX_TRACKED_MESSAGES) {
      const oldest = map.keys().next()
      if (oldest.done) return
      map.delete(oldest.value)
    }
  }

  /** Read-only capture of this session's recent conversation and its calls, as the rule guard does it. */
  function capture(messages: ReadonlyArray<any>, sessionID?: string) {
    conversation.capture(messages, sessionID)
  }

  /**
   * What the advisor reads of the session, in the order that survives the daemon's tail cut: the requirement
   * the call is judged against, then the calls already made this turn, then the assistant's own lines.
   */
  function buildContext(sessionID?: string): string {
    const parts: string[] = []
    const captured = conversation.entries(sessionID)
    // The requirement first: the daemon truncates the tail of this string, and the requirement must survive
    // the cut — the conversation history is what may fall off. It is bounded so the calls and the history keep
    // their room: a pasted multi-KB requirement is not a reason to advise blind.
    //
    // Only a genuine user turn is the requirement. An injected agent or daemon message carries the role "user"
    // too, and read as the requirement it produced "the user never asked" while the approval sat above it
    // (29./30.11.2026). Those turns are context, labelled as such further down.
    const requirement = [...captured].reverse().find((entry) => entry.role === "user")
    if (requirement) {
      const text =
        requirement.text.length > MAX_REQUIREMENT_CHARS
          ? requirement.text.substring(0, MAX_REQUIREMENT_CHARS) + "…"
          : requirement.text
      parts.push(`[user]: ${text}`)
    } else if (captured.some((entry) => entry.role === "peer")) {
      // Without this line an empty requirement reads as "nobody asked". It claims nothing about who wrote the
      // rest — the peer entries below carry their own label.
      parts.push("[user]: no message from the user in the recent turns")
    }
    const calls = captured.filter((entry) => entry.role === "tool")
    if (calls.length > 0) {
      parts.push(`Recent tool calls:\n${calls.map((entry) => `[tool]: ${entry.text}`).join("\n")}`)
    }
    const lines = captured
      .filter((entry) => entry !== requirement && entry.role !== "tool")
      .map((entry) => `[${entryLabel(entry.role)}]: ${entry.text.substring(0, MAX_CONVERSATION_LINE_CHARS)}`)
    if (lines.length > 0) parts.push(`Recent conversation:\n${lines.join("\n")}`)
    return parts.join("\n").substring(0, MAX_TOOLS_CONTEXT_CHARS)
  }

  async function judge(toolName: string, args: Record<string, any>, sessionID?: string): Promise<ToolsDecision> {
    const started = Date.now()
    const response = await rpc.call(
      "guard_check",
      {
        tool: catalogueName(toolName),
        tool_input: args,
        cwd: directory,
        session_id: sessionID || "",
        // The plan store is keyed by the thread id the MCP proxy derives from _session_id, which carries the
        // harness prefix. The guard's own session id does not, so both are sent.
        thread_id: sessionID ? `opencode:${sessionID}` : "",
        context: buildContext(sessionID),
        purpose: "tools",
      },
      { timeoutMs: TOOLS_RPC_TIMEOUT_MS },
    )
    const elapsed = Date.now() - started
    if (!response.ok) {
      debugLog("tools", `RPC-FAILED ${elapsed}ms ${JSON.stringify(response.error || "no answer")}`)
      return { decision: "PASS", detail: response.error || "no answer" }
    }
    const decision = (response.result ?? {}) as ToolsDecision
    // The duration is the number that decides synchronous versus batched: every judged call pays it, and the
    // count of judged calls per turn is now every tool call, not one per collision group.
    debugLog(
      "tools",
      `${decision.decision} ${elapsed}ms${decision.truncated ? " (context truncated)" : ""}${
        decision.suggest ? ` ${JSON.stringify(hintText(decision.suggest))}` : ""
      }`,
    )
    return decision
  }

  /**
   * Asks the question when the call is worth it and records the hint. Advice only: nothing here can refuse a
   * call. The rule guard owns refusals, and it has the gates (read-only skip, Decision Policy citation,
   * user-intent note) that make one enforceable; a tools verdict has none of them, and a refused shell call
   * takes the session's ability to recover with it.
   */
  async function before(event: ToolsEvent): Promise<void> {
    try {
      const toolName = (event.tool || "").toString()
      if (toolName === "execute" && event.id) {
        codeModeCalls.add(event.id)
        trim(codeModeCalls)
      }
      // Every call that can pick a wrong data source or a wrong tool is judged. The collision groups stay as a
      // tie-breaker for the per-turn budget, not as a gate: the catalogue answers more intents than any group
      // list names, and a webfetch where docs_search belongs never collided with anything.
      if (SKIP_TOOLS.has(toolName)) return
      const group = collisionGroups[toolName] ?? `tool:${toolName}`
      const turn = turnKey(event)
      // One re-open per failed turn: the first call after a failure is asked about even when the turn already
      // had its hint.
      const reopens = failedTurns.has(turn) && !reopened.has(turn)
      const askedThisTurn = asked.get(turn) ?? new Set<string>()
      if (askedThisTurn.has(group) && !reopens) return
      // One question at a time per turn: a hint that is pending but not yet delivered must not be doubled by a
      // second group, or the turn pays two round trips for one turn's advice.
      if ((pending.get(turn)?.length ?? 0) > 0 && !reopens) return
      if ((hintsDelivered.get(turn) ?? 0) >= 1 && !reopens) return
      askedThisTurn.add(group)
      asked.set(turn, askedThisTurn)
      trim(asked)
      if (reopens) {
        reopened.add(turn)
        trim(reopened)
      }

      const args = toolArguments(event.input)
      const decision = await judge(toolName, args, event.sessionID)

      if (decision.decision === "BLOCK") {
        const violations = (decision.violations || []).map(hintText).filter(Boolean)
        if (violations.length === 0) return
        // Nothing on this path can refuse a call, so the wording may not claim one: an agent that reads "STOP"
        // and sees the call run anyway learns that the hints are noise (29./30.11.2026). The signal stays loud on
        // purpose (Carsten 30.11.2026): a wrong data source must not read like an ordinary tip.
        queue(turn, `MANDATORY - ATTENTION - PLEASE NOTE: ${violations.join("; ")}`)
        return
      }
      if (decision.decision === "SUGGEST" && decision.suggest) {
        queue(turn, `Tip: ${hintText(decision.suggest)}`)
      }
      return
    } catch (error: any) {
      debugLog("tools", `CRASH ${error?.message || String(error)}`)
      return
    }
  }

  function queue(turn: string, hint: string) {
    const list = pending.get(turn) ?? []
    if (!list.includes(hint)) list.push(hint)
    pending.set(turn, list)
    trim(pending)
  }

  /** Prefixes the tool result (or its error) with the pending hints of this turn. */
  function after(event: ToolsResultEvent) {
    try {
      const toolName = (event.tool || "").toString()
      const turn = event.messageID || event.id || ""
      if (event.status === "error" && turn) {
        failedTurns.add(turn)
        trim(failedTurns)
      }
      if (toolName === "execute" && event.id) codeModeCalls.delete(event.id)
      // An inner Code Mode result is the agent's own JS return value: touching it breaks the script's JSON.
      // The hint waits for the outer execute, whose result is text the model reads. A direct yesmem_ call
      // carries its own result text, so it is delivered like any other tool.
      if (toolName.startsWith("yesmem_") && event.id && codeModeCalls.has(event.id)) return
      const list = pending.get(turn)
      if (!list || list.length === 0) return
      const prefix = list.map((hint) => `[tools] ${hint}`).join("\n") + "\n\n"
      if (event.status === "error" && event.error) {
        // The same wrapper the rule guard builds (rule_guard.ts:422-428): the structured subfields are what
        // the agent needs to recover, and a plain object would drop them.
        event.error = new ToolError({
          message: prefix + (event.error.message || ""),
          ...(event.error.error === undefined ? {} : { error: event.error.error }),
          ...(event.error.metadata === undefined ? {} : { metadata: event.error.metadata }),
        })
      } else if (event.result) {
        const content = event.result.content
        if (Array.isArray(content)) event.result.content = [{ type: "text", text: prefix }, ...content]
        else event.result.content = prefix + (typeof content === "string" ? content : "")
      } else {
        // Nothing to attach to: the hint stays pending for the next result instead of being counted as
        // delivered and disappearing.
        return
      }
      // Counted at delivery, not at queue time: a hint that never reaches the model must not spend the turn's
      // budget.
      pending.delete(turn)
      hintsDelivered.set(turn, (hintsDelivered.get(turn) ?? 0) + 1)
      trim(hintsDelivered)
    } catch (error: any) {
      debugLog("tools", `AFTER-CRASH ${error?.message || String(error)}`)
    }
  }

  /** Test seam: forgets the per-turn bookkeeping. */
  function reset() {
    asked.clear()
    hintsDelivered.clear()
    pending.clear()
    failedTurns.clear()
    reopened.clear()
    codeModeCalls.clear()
  }

  return { before, after, capture, reset }
}
