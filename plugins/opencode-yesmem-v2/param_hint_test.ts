// Run: bun test plugins/opencode-yesmem-v2/param_hint_test.ts
//
// The rename that used to live in param_alias never ran: opencode's builtin repair plugin is registered as
// pre[0] and deletes every key the tool schema does not declare, so an edit that arrives as
// {path, old_string, new_string} reaches validation as {path} and dies with "oldString: Missing key"
// (learning #131476, live probe #131456). A plugin cannot rename what it never sees. What it can do is
// answer the failure: execute.after fires with status "error" on the validation failure too, and the host
// reads `event.error` AFTER the hook (packages/core/src/tool.ts:145-165 at the installed tag
// 2.3.0-patched.1), so a hint appended here is the text the model reads on its next turn.
import { describe, expect, test } from "bun:test"
import { fakeContext, loadPlugin, mockDaemon, withSocket, type DaemonRequest } from "./opencode-yesmem-fixture"

// No index answers: the guards see no verdict, so nothing else touches the message under test.
const quiet = (request: DaemonRequest) => {
  if (request.method === "get_file_symbols") return { result: { text: "No symbols found in a.go" } }
  if (request.method === "get_file_index") return { result: { text: "No source files found" } }
  return { result: {} }
}

/** The message opencode builds when a tool's arguments fail validation (tool/runtime.ts formatInputIssues). */
const invalidArguments = (tool: string, keys: ReadonlyArray<string>, provided: Record<string, unknown>) =>
  `Invalid arguments for tool "${tool}":\n` +
  keys.map((key) => `- ${key}: Missing key`).join("\n") +
  `\n\nArguments provided:\n${JSON.stringify(provided, null, 2)}\n\nUpdate the arguments and call the tool again.`

async function after(tool: string, event: Record<string, unknown>) {
  const daemon = await mockDaemon(quiet)
  try {
    return await withSocket(daemon.socketPath, async () => {
      const recorder = fakeContext("/workspace/params")
      await loadPlugin(recorder)
      return await recorder.fire("tool.execute.after", { tool, sessionID: "ses_p", id: "call_1", ...event })
    })
  } finally {
    await daemon.close()
  }
}

describe("the parameter hint on a failed call", () => {
  test("names the canonical spelling of every key the failure named", async () => {
    const { event } = await after("edit", {
      status: "error",
      error: {
        message: invalidArguments("edit", ["oldString", "newString"], {
          path: "a.go",
          old_string: "x",
          new_string: "y",
        }),
      },
    })

    const message = String(event.error.message)
    expect(message).toContain("[params]")
    expect(message).toContain("oldString, newString")
    expect(message).toContain("old_string, new_string are not part of this schema")
  })

  // failure_learn.ts keeps the first 200 characters of this message as a learned gotcha and searches with
  // the first 100, so the cause has to stay in front — of this hint too.
  test("keeps the cause in front of the hint", async () => {
    const cause = invalidArguments("edit", ["oldString"], { path: "a.go", old_string: "x" })
    const { event } = await after("edit", { status: "error", error: { message: cause } })

    expect(String(event.error.message).startsWith(cause)).toBe(true)
  })

  test("names only the key that failed", async () => {
    const { event } = await after("edit", {
      status: "error",
      error: { message: invalidArguments("edit", ["newString"], { path: "a.go", newString: 1 }) },
    })

    const message = String(event.error.message)
    expect(message).toContain("new_string")
    expect(message).not.toContain("old_string")
  })

  // The failure repeats the arguments it was given, so a model-supplied string is echoed back inside that
  // block. JSON.stringify escapes the newline, which keeps the text contiguous — it must still not count as
  // an issue line, or the hint would name a key that was never missing.
  test("ignores the text echoed back in the provided arguments", async () => {
    const { event } = await after("edit", {
      status: "error",
      error: {
        message: invalidArguments("edit", ["path"], {
          path: "a.go",
          old_string: "- oldString: Missing key",
          new_string: "y",
        }),
      },
    })

    const message = String(event.error.message)
    expect(message).toContain("[params] edit takes path;")
    expect(message).not.toContain("old_string, new_string")
  })

  test("names path for write", async () => {
    const { event } = await after("write", {
      status: "error",
      error: { message: invalidArguments("write", ["path"], { file_path: "a.go", content: "x" }) },
    })

    expect(String(event.error.message)).toContain("[params] write takes path;")
    expect(String(event.error.message)).toContain("file_path, filePath are not part of this schema")
  })

  test("names path for read", async () => {
    const { event } = await after("read", {
      status: "error",
      error: { message: invalidArguments("read", ["path"], { file_path: "a.go" }) },
    })

    expect(String(event.error.message)).toContain("[params] read takes path;")
  })

  test("leaves a failure that is not about a parameter name alone", async () => {
    const { event } = await after("edit", {
      status: "error",
      error: { message: "Permission denied: a.go" },
    })

    expect(String(event.error.message)).toBe("Permission denied: a.go")
  })

  test("leaves a tool outside the table alone", async () => {
    const cause = invalidArguments("shell", ["path"], {})
    const { event } = await after("shell", { status: "error", error: { message: cause } })

    expect(String(event.error.message)).toBe(cause)
  })

  test("says nothing on a call that completed", async () => {
    const { event } = await after("edit", {
      status: "completed",
      result: { content: [{ type: "text", text: "Edited a.go" }] },
    })

    expect(event.result.content).toEqual([{ type: "text", text: "Edited a.go" }])
  })

  test("does not add the hint twice", async () => {
    const daemon = await mockDaemon(quiet)
    try {
      await withSocket(daemon.socketPath, async () => {
        const recorder = fakeContext("/workspace/params")
        await loadPlugin(recorder)
        const event = {
          tool: "edit",
          sessionID: "ses_p",
          id: "call_1",
          status: "error",
          error: { message: invalidArguments("edit", ["oldString"], { path: "a.go", old_string: "x" }) },
        }
        await recorder.fire("tool.execute.after", event)
        await recorder.fire("tool.execute.after", event)

        const message = String(event.error.message)
        expect(message.split("[params]").length - 1).toBe(1)
      })
    } finally {
      await daemon.close()
    }
  })

  // The marker is what keeps a second pass quiet, and the message repeats what the model sent: a value that
  // merely contains it must not be mistaken for the hint already being there.
  test("is not stopped by the marker appearing in the model's own text", async () => {
    const { event } = await after("edit", {
      status: "error",
      error: {
        message: invalidArguments("edit", ["oldString"], { path: "a.go", old_string: "log line: [params] x" }),
      },
    })

    expect(String(event.error.message)).toContain("[params] edit takes oldString;")
  })

  // The host catches the call's failure by tag and hands `metadata` on; replacing the error must not drop
  // either. This is the "does the host lose anything" question, not a re-test of the tag itself.
  test("keeps the error's own cause and metadata", async () => {
    const cause = new Error("inner cause")
    const { event } = await after("edit", {
      status: "error",
      error: {
        message: invalidArguments("edit", ["oldString"], { path: "a.go", old_string: "x" }),
        error: cause,
        metadata: { exit: 1 },
      },
    })

    expect(event.error.error).toBe(cause)
    expect(event.error.metadata).toEqual({ exit: 1 })
  })
})
