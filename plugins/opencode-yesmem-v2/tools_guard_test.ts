// tools_guard_test.ts — the tools advisor, exercised against the daemon RPC.
//
// The advice is produced by the daemon (purpose "tools" of guard_check); this adapter decides WHEN to ask,
// what context to send, and where the hint lands. The two things that make it subtle are asserted here: one
// question per turn and collision group, and the hint lands on the outer execute result — never on an inner
// one, whose value is the agent's own JS return value.
//
// Run: bun test plugins/opencode-yesmem-v2/tools_guard_test.ts

import { describe, expect, test } from "bun:test"

import "./opencode-yesmem-fixture"
import { mockDaemon, withSocket } from "./opencode-yesmem-fixture"
import { YesMemRPC } from "./rpc"

const { collisionGroups, MAX_TOOLS_CONTEXT_CHARS, toolsGuard } = await import("./tools_guard")

type ToolsEvent = import("./tools_guard").ToolsEvent
type ToolsResultEvent = import("./tools_guard").ToolsResultEvent

const SAVED = { LOG: process.env.YESMEM_LOG_FILE }

function answer(decision: Record<string, any>) {
  return () => ({ result: decision })
}

function call(tool: string, input: Record<string, any> = {}, messageID = "msg_1", id = "call_1"): ToolsEvent {
  return { tool, sessionID: "ses_x", messageID, id, input }
}

function resultEvent(tool: string, id = "call_1", messageID = "msg_1", status = "completed"): ToolsResultEvent {
  return { tool, id, messageID, status, result: { content: "the result" } as any }
}

function content(event: ToolsResultEvent): string {
  const value = event.result?.content
  return typeof value === "string" ? value : JSON.stringify(value)
}

describe("tools guard", () => {
  // The advisor exists to catch the wrong tool, and the wrong tool is not always inside a collision group:
  // a webfetch where docs_search answers, a bash where a cap answers. Judging only the queued groups made the
  // whole catalogue invisible for everything else.
  test("judges a call outside the collision groups", async () => {
    const daemon = await mockDaemon(answer({ decision: "PASS" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      expect(collisionGroups["webfetch"]).toBeUndefined()
      await guard.before(call("webfetch", { url: "https://example.invalid" }))
      expect(daemon.hooked().length).toBe(1)
      expect(daemon.hooked()[0].params.tool).toBe("webfetch")
    })
    await daemon.close()
  })

  // The user's message IS the requirement the call is judged against. A 500-character prefix cut away the
  // intent, which is the one thing the advisor cannot reconstruct.
  test("sends the whole user message", async () => {
    const daemon = await mockDaemon(answer({ decision: "PASS" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      const requirement = "Bitte fasse den Stand des Projekts zusammen. " + "detail ".repeat(300) + "ENDE"
      guard.capture(
        [{ role: "user", content: [{ type: "text", text: requirement }] }],
        "ses_x",
      )
      await guard.before(call("yesmem_hybrid_search", {}))
      const sent = String(daemon.hooked()[0].params.context || "")
      expect(sent).toContain("ENDE")
      expect(sent.length).toBeGreaterThan(500)
    })
    await daemon.close()
  })

  // The last user-role message of an orchestrator session is usually an agent's or the daemon's report, not the
  // human: the harness gives an injected turn the role "user". Read as the requirement it produced "the user
  // never asked" while Carsten's "ja - 1-4 machen bitte" sat two turns above it (29./30.11.2026, stop_agent).
  test("an agent's message is not the user's requirement", async () => {
    const daemon = await mockDaemon(answer({ decision: "PASS" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      guard.capture(
        [
          { role: "user", content: [{ type: "text", text: "ja - 1-4 machen bitte" }] },
          { role: "assistant", content: [{ type: "text", text: "Ich mache die vier." }] },
          {
            role: "user",
            content: [
              {
                type: "text",
                text: "📨 Von opencode:ses_orch [DONE]\n[DONE] [DEPLOY: yes] [COMMIT: abc]\nDIREKTIVE: weiter",
              },
            ],
          },
        ],
        "ses_x",
      )

      await guard.before(call("yesmem_stop_agent", { id: "agent-1" }, "msg_1", "c1"))

      const sent = String(daemon.hooked()[0].params.context || "")
      expect(sent.startsWith("[user]: ja - 1-4 machen bitte")).toBe(true)
      expect(sent).not.toContain("[user]: 📨 Von")
      // The agent's message is still context — it just is not the requirement.
      expect(sent).toContain("Agent message")
      expect(sent).toContain("weiter")
    })
    await daemon.close()
  })

  // Silence is not a refusal: a session that carries only injected turns must not read as "nobody asked".
  test("without a user message the context says so instead of inventing one", async () => {
    const daemon = await mockDaemon(answer({ decision: "PASS" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      guard.capture(
        [{ role: "user", content: [{ type: "text", text: "📢 BROADCAST: proxy health critical" }] }],
        "ses_x",
      )

      await guard.before(call("yesmem_stop_agent", { id: "agent-1" }, "msg_1", "c1"))

      const sent = String(daemon.hooked()[0].params.context || "")
      expect(sent).toContain("no message from the user")
      expect(sent).not.toContain("[user]: 📢")
    })
    await daemon.close()
  })

  // The proxy injects its own bookkeeping into every yesmem call. An advisor that reads it recommends calls that
  // cannot work: on 2026-11-19 a suggestion carried _cwd, _session_id and _source_agent next to the real argument.
  test("never sends the proxy's own fields as arguments", async () => {
    const daemon = await mockDaemon(answer({ decision: "PASS" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      await guard.before(
        call("yesmem_search_code", {
          pattern: "CUSTOM-SYSTEM",
          _cwd: "/repo",
          _session_id: "ses_x",
          _source_agent: "opencode",
          _caller_pid: 1234,
        }),
      )
      const sent = daemon.hooked()[0].params.tool_input
      expect(Object.keys(sent).sort()).toEqual(["pattern"])
    })
    await daemon.close()
  })

  // A suggestion cannot stop a call, so it must not be labelled like a refusal: an agent that meets "STOP" on
  // every other call stops reading the hints.
  test("labels advice as advice, not as a stop", async () => {
    const daemon = await mockDaemon(answer({ decision: "SUGGEST", suggest: "use tools.yesmem.query_facts" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      const event = call("grep", { pattern: "x" })
      await guard.before(event)
      const result = { ...event, status: "completed", result: { content: "out" } }
      await guard.after(result)
      expect(String(result.result?.content || "")).toContain("Tip:")
      expect(String(result.result?.content || "")).not.toContain("ACTION REQUIRED")
    })
    await daemon.close()
  })

  test("asks once per turn and collision group, not once per call", async () => {
    const daemon = await mockDaemon(answer({ decision: "PASS" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")

      await guard.before(call("yesmem_hybrid_search", {}, "msg_1", "c1"))
      await guard.before(call("yesmem_search", {}, "msg_1", "c2"))
      await guard.before(call("yesmem_deep_search", {}, "msg_1", "c3"))

      expect(daemon.hooked().length).toBe(1)
      expect(daemon.hooked()[0].params.purpose).toBe("tools")
    })
    await daemon.close()
  })

  test("sends the bare tool name and the thread id the plan store is keyed by", async () => {
    const daemon = await mockDaemon(answer({ decision: "PASS" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      await guard.before(call("yesmem_hybrid_search", { query: "x" }))
      const sent = daemon.hooked()[0].params
      expect(sent.tool).toBe("hybrid_search")
      expect(sent.thread_id).toBe("opencode:ses_x")
      expect(sent.cwd).toBe("/repo")
    })
    await daemon.close()
  })

  test("a different group in the same turn is its own question", async () => {
    const daemon = await mockDaemon(answer({ decision: "PASS" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      await guard.before(call("yesmem_hybrid_search", {}, "msg_1", "c1"))
      await guard.before(call("yesmem_execute_cap", { name: "x" }, "msg_1", "c2"))
      expect(daemon.hooked().length).toBe(2)
    })
    await daemon.close()
  })

  // The gate that skipped everything outside the collision groups is gone: a wrong tool is not always a
  // collision. What remains is the skip list — calls that cannot pick a wrong data source.
  test("bookkeeping calls are not judged", async () => {
    const daemon = await mockDaemon(answer({ decision: "SUGGEST", suggest: "whatever" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      await guard.before(call("todowrite", { todos: [] }, "msg_skip1", "c1"))
      await guard.before(call("skill", { name: "x" }, "msg_skip2", "c2"))
      expect(daemon.hooked().length).toBe(0)
    })
    await daemon.close()
  })

  test("the hint lands on the outer execute result, never on an inner one", async () => {
    const daemon = await mockDaemon(answer({ decision: "SUGGEST", suggest: "tools.yesmem.query_facts({entity: 'proxy.go'})" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      // The real order of a Code Mode call: the outer execute starts first and carries the call id its inner
      // calls share (codemode/tool.ts:131, #127174).
      await guard.before(call("execute", {}, "msg_1", "call_outer"))
      await guard.before(call("yesmem_hybrid_search", {}, "msg_1", "call_outer"))

      // The inner call's result is the agent's own JS return value: mutating it breaks the script's JSON.
      const inner = resultEvent("yesmem_hybrid_search", "call_outer")
      guard.after(inner)
      expect(content(inner)).toBe("the result")

      const outer = resultEvent("execute", "call_outer")
      guard.after(outer)
      expect(content(outer)).toContain("query_facts")
      expect(content(outer)).toContain("[tools]")
    })
    await daemon.close()
  })

  test("a hint for a direct shell call is delivered with that call's result", async () => {
    const daemon = await mockDaemon(answer({ decision: "SUGGEST", suggest: "tools.yesmem.search_code_index({pattern: 'Check'})" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      await guard.before(call("shell", { command: "rg Check" }, "msg_1", "c1"))
      const event = resultEvent("shell", "c1")
      guard.after(event)
      expect(content(event)).toContain("search_code_index")
    })
    await daemon.close()
  })

  // A BLOCK on this path cannot refuse anything (before() returns void, and a refusal here would have none of
  // the rule guard's gates). Calling it STOP made agents look for a block that never came; the hint is advice
  // and says so.
  test("a BLOCK never refuses the call and never reads like a refusal", async () => {
    const daemon = await mockDaemon(answer({ decision: "BLOCK", violations: ["wrong data source: the index covers this file"] }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")

      // A refusal from this path would be an unenforceable guess: it has none of the rule guard's gates (no
      // read-only skip, no Decision Policy citation, no user-intent note), and a refused shell call takes the
      // session's ability to recover with it. Destructive shell work is already refused by the core's
      // deterministic pattern gate on the guard path.
      const shell = await guard.before(call("shell", { command: "rg Check" }, "msg_1", "c1"))
      expect(shell).toBeUndefined()
      const event = resultEvent("shell", "c1")
      guard.after(event)
      expect(content(event)).toContain("[tools] MANDATORY - ATTENTION - PLEASE NOTE:")
      expect(content(event)).not.toContain("STOP")
      expect(content(event)).toContain("wrong data source")

      const read = await guard.before(call("read", { filePath: "a.go" }, "msg_2", "c2"))
      expect(read).toBeUndefined()
    })
    await daemon.close()
  })

  test("a failed RPC is a silent pass, not a hint and not an error", async () => {
    const daemon = await mockDaemon(() => ({ error: "daemon is restarting" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      const blocked = await guard.before(call("yesmem_hybrid_search", {}, "msg_1", "c1"))
      expect(blocked).toBeUndefined()
      const event = resultEvent("execute", "call_outer")
      guard.after(event)
      expect(content(event)).toBe("the result")
    })
    await daemon.close()
  })

  test("one hint per turn, and a fresh one after a failed call", async () => {
    const daemon = await mockDaemon(answer({ decision: "SUGGEST", suggest: "tools.yesmem.query_facts({entity: 'x'})" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")

      await guard.before(call("yesmem_hybrid_search", {}, "msg_1", "c1"))
      guard.after(resultEvent("yesmem_hybrid_search", "c1"))

      // Same turn, a different group, but the turn already received its hint.
      await guard.before(call("yesmem_execute_cap", { name: "x" }, "msg_1", "c2"))
      expect(daemon.hooked().length).toBe(1)

      // A failed call re-opens the question: the agent is flailing and needs the pointer.
      guard.after(resultEvent("shell", "c3", "msg_1", "error"))
      await guard.before(call("yesmem_get_plan", {}, "msg_1", "c4"))
      expect(daemon.hooked().length).toBe(2)
    })
    await daemon.close()
  })

  test("the conversation context is bounded and names the recent turns", async () => {
    const daemon = await mockDaemon(answer({ decision: "PASS" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      guard.capture(
        [
          { role: "user", content: [{ type: "text", text: "x".repeat(2000) }] },
          { role: "assistant", content: [{ type: "text", text: "y".repeat(2000) }] },
          { role: "user", content: [{ type: "text", text: "where is the dispatch?" }] },
        ],
        "ses_x",
      )
      await guard.before(call("yesmem_hybrid_search", {}, "msg_1", "c1"))
      const context: string = daemon.hooked()[0].params.context
      expect(context.length).toBeLessThanOrEqual(MAX_TOOLS_CONTEXT_CHARS)
      expect(context).toContain("where is the dispatch?")
    })
    await daemon.close()
  })

  // One plugin instance serves every session of a location (index.ts:44), so one capture variable let a
  // foreign session's turn decide this call: an agent saw "gate escalate" advice from another session's
  // DONE-gate turn (#128348).
  test("another session's conversation never reaches this session's judgement", async () => {
    const daemon = await mockDaemon(answer({ decision: "PASS" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      guard.capture([{ role: "user", content: [{ type: "text", text: "SESSION-A-REQUIREMENT" }] }], "ses_a")
      guard.capture([{ role: "user", content: [{ type: "text", text: "SESSION-B-REQUIREMENT" }] }], "ses_b")

      // Both halves are asserted: an empty context satisfies "not B" but is exactly the failure mode of a
      // session id that does not match between the capture hook and the tool event.
      await guard.before({ tool: "yesmem_hybrid_search", sessionID: "ses_a", messageID: "msg_a", id: "c_a", input: {} })

      const sent = String(daemon.hooked()[0].params.context || "")
      expect(sent).toContain("SESSION-A-REQUIREMENT")
      expect(sent).not.toContain("SESSION-B-REQUIREMENT")
    })
    await daemon.close()
  })

  // A call with no session id cannot be attributed: the daemon drops such a context, and the adapter does not
  // build one.
  test("a call without a session id carries no conversation", async () => {
    const daemon = await mockDaemon(answer({ decision: "PASS" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      guard.capture([{ role: "user", content: [{ type: "text", text: "SOMEBODY-ELSE" }] }], "ses_b")

      await guard.before({ tool: "yesmem_hybrid_search", messageID: "msg_nosession", id: "c_ns", input: {} })

      expect(String(daemon.hooked()[0].params.context || "")).not.toContain("SOMEBODY-ELSE")
    })
    await daemon.close()
  })

  // The advisor could not see that a call it wants to suggest had already run in this very turn.
  test("the call's own tool calls travel with the conversation", async () => {
    const daemon = await mockDaemon(answer({ decision: "PASS" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      guard.capture(
        [
          { role: "user", content: [{ type: "text", text: "read the section" }] },
          {
            role: "assistant",
            content: [
              { type: "text", text: "reading" },
              { type: "tool-call", id: "call_scratch", name: "scratchpad_read", input: { section: "notes" } },
            ],
          },
        ],
        "ses_x",
      )

      await guard.before(call("yesmem_hybrid_search", {}, "msg_1", "c1"))

      const sent = String(daemon.hooked()[0].params.context || "")
      expect(sent).toContain("scratchpad_read")
      expect(sent).toContain("notes")
    })
    await daemon.close()
  })

  // The requirement may not starve the calls: one pasted multi-KB message would otherwise advise blind about a
  // call the agent has already made.
  test("a multi-KB requirement leaves room for the calls", async () => {
    const daemon = await mockDaemon(answer({ decision: "PASS" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      guard.capture(
        [
          { role: "user", content: [{ type: "text", text: "TASK. " + "t".repeat(12000) }] },
          {
            role: "assistant",
            content: [{ type: "tool-call", id: "call_marker", name: "scratchpad_read", input: { section: "MARKER" } }],
          },
        ],
        "ses_x",
      )

      await guard.before(call("yesmem_hybrid_search", {}, "msg_1", "c1"))

      const sent = String(daemon.hooked()[0].params.context || "")
      expect(sent.length).toBeLessThanOrEqual(MAX_TOOLS_CONTEXT_CHARS)
      expect(sent.startsWith("[user]: TASK.")).toBe(true)
      expect(sent).toContain("scratchpad_read")
    })
    await daemon.close()
  })

  test("a hint that never reached the model does not spend the turn's budget", async () => {
    const daemon = await mockDaemon(answer({ decision: "SUGGEST", suggest: "tools.yesmem.query_facts({entity: 'x'})" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")

      await guard.before(call("yesmem_hybrid_search", {}, "msg_1", "c1"))
      // No result event ever arrives for this call (the rule guard refused it, or the turn ended): the hint is
      // still pending, so the next group is not asked about the same turn.
      await guard.before(call("yesmem_execute_cap", { name: "x" }, "msg_1", "c2"))
      expect(daemon.hooked().length).toBe(1)

      // The pending hint is delivered with the next result the model reads.
      const outer = resultEvent("execute", "call_outer")
      guard.after(outer)
      expect(content(outer)).toContain("query_facts")
    })
    await daemon.close()
  })

  test("a result-less event keeps the hint pending instead of dropping it", async () => {
    const daemon = await mockDaemon(answer({ decision: "SUGGEST", suggest: "tools.yesmem.query_facts({entity: 'x'})" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      await guard.before(call("shell", { command: "rg x" }, "msg_1", "c1"))

      guard.after({ tool: "shell", id: "c1", messageID: "msg_1", status: "completed" })
      const later = resultEvent("shell", "c2", "msg_1")
      guard.after(later)
      expect(content(later)).toContain("query_facts")
    })
    await daemon.close()
  })

  test("a failure in a parallel round keeps the re-open even after a later success", async () => {
    const daemon = await mockDaemon(answer({ decision: "SUGGEST", suggest: "tools.yesmem.query_facts({entity: 'x'})" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")

      await guard.before(call("yesmem_hybrid_search", {}, "msg_1", "c1"))
      guard.after(resultEvent("yesmem_hybrid_search", "c1"))
      expect(daemon.hooked().length).toBe(1)

      // Two results in the same turn, the failure first: the later success must not erase the failure.
      guard.after(resultEvent("shell", "c2", "msg_1", "error"))
      guard.after(resultEvent("read", "c3", "msg_1"))

      await guard.before(call("yesmem_get_plan", {}, "msg_1", "c4"))
      expect(daemon.hooked().length).toBe(2)
    })
    await daemon.close()
  })

  test("a direct yesmem call gets its hint on its own result", async () => {
    const daemon = await mockDaemon(answer({ decision: "SUGGEST", suggest: "tools.yesmem.query_facts({entity: 'x'})" }))
    await withSocket(daemon.socketPath, async () => {
      const guard = toolsGuard(new YesMemRPC(), "/repo")
      // No outer execute in flight: this call's result is plain text the model reads.
      await guard.before(call("yesmem_hybrid_search", {}, "msg_1", "c1"))
      const event = resultEvent("yesmem_hybrid_search", "c1")
      guard.after(event)
      expect(content(event)).toContain("query_facts")
    })
    await daemon.close()
  })

  test("the collision groups name every pair the catalogue distinguishes", () => {
    for (const group of ["yesmem_hybrid_search", "yesmem_query_facts", "yesmem_execute_cap", "yesmem_get_plan", "shell", "grep", "read", "glob"]) {
      expect(collisionGroups[group]).toBeTruthy()
    }
  })

  test("tools_guard sends 12 dialogue lines (including earlier user turns) and 10 tool calls while rule_guard stays at 6 and 6", async () => {
    const { ruleGuard } = await import("./rule_guard")
    const daemon = await mockDaemon(answer({ decision: "PASS" }))
    await withSocket(daemon.socketPath, async () => {
      const tGuard = toolsGuard(new YesMemRPC(), "/repo")
      const rGuard = ruleGuard(new YesMemRPC(), "/repo")
      const messages: any[] = []
      // 14 text messages (7 user + 7 assistant) and 12 tool calls across them.
      for (let index = 1; index <= 14; index++) {
        if (index % 2 === 1) {
          messages.push({ role: "user", content: [{ type: "text", text: `USER_LINE_${index}` }] })
        } else {
          const calls: any[] = [{ type: "tool-call", id: `tc_${index}`, name: `call_${index}`, input: {} }]
          if (index >= 6) {
            calls.push({ type: "tool-call", id: `tc_extra_${index}`, name: `extra_call_${index}`, input: {} })
          }
          messages.push({
            role: "assistant",
            content: [{ type: "text", text: `ASST_LINE_${index}` }, ...calls],
          })
        }
      }

      tGuard.capture(messages, "ses_ctx")
      rGuard.capture(messages, "ses_ctx")

      await tGuard.before({ tool: "yesmem_hybrid_search", sessionID: "ses_ctx", messageID: "msg_t", id: "ct_1", input: {} })
      await rGuard.before({ tool: "write", sessionID: "ses_ctx", id: "cr_1", input: { filePath: "/repo/a.ts", content: "x" } })

      const toolsReq = daemon.hooked().find((h) => h.params.purpose === "tools")!
      const rulesReq = daemon.hooked().find((h) => h.params.purpose === "guard")!
      const tCtx = String(toolsReq.params.context || "")
      const rCtx = String(rulesReq.params.context || "")

      // Latest user turn is USER_LINE_13 (requirement); tools_guard keeps 12 text lines (USER_LINE_3..ASST_LINE_14)
      // including earlier user turns like USER_LINE_3 and USER_LINE_5, plus 10 tool calls.
      expect(tCtx).toContain("[user]: USER_LINE_13")
      expect(tCtx).toContain("USER_LINE_3")
      expect(tCtx).toContain("ASST_LINE_4")
      expect(tCtx).not.toContain("ASST_LINE_2")
      expect((tCtx.match(/^\[tool\]: /gm) || []).length).toBe(10)

      // rule_guard stays strictly at 6 text lines (USER_LINE_9..ASST_LINE_14) and 6 tool calls.
      expect(rCtx).toContain("USER_LINE_9")
      expect(rCtx).not.toContain("ASST_LINE_8")
      expect(rCtx).not.toContain("USER_LINE_3")
      expect((rCtx.match(/^\[tool\]: /gm) || []).length).toBe(6)
    })
    await daemon.close()
  })
})

test("restore log env", () => {
  if (SAVED.LOG === undefined) delete process.env.YESMEM_LOG_FILE
  else process.env.YESMEM_LOG_FILE = SAVED.LOG
})
