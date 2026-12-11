// param_hint — answer the failure that proves the model brought its own parameter names.
//
// This module used to rename the keys (param_alias). That never ran: opencode's builtin repair plugin is
// registered as pre[0] and deletes every key the tool schema does not declare, so an edit that arrived as
// {path, old_string, new_string} reached validation as {path} and died with `oldString: Missing key`
// (learning #131476, live probe #131456). A plugin cannot rename what it never sees; on an unchanged
// upstream opencode the only seam left is the failure itself.
//
// That seam is enough. `execute.after` fires on the validation failure with status "error" — for a direct
// call and for a tool called inside a Code Mode program — and the host reads `event.error` AFTER the hook
// returns (packages/core/src/tool.ts:145-165 at the installed 2.3.0-patched.1; the runner then renders
// `error.message` via session/to-session-error.ts). A hint appended here is therefore the text the model
// reads on its next turn.
//
// Appended, not prepended: failure_learn.ts:36-50 keeps the first 200 characters of this message as a
// learned gotcha and searches with the first 100, and rule_guard prepends its own notice last and must
// keep the leading position (index.ts:128-145).

import { Error as ToolError } from "@opencode/plugin/promise/tool"
import { debugLog } from "./log"

/** The part of the tool-result event this module reads and writes. Structural on purpose: only execute.after sees it. */
export interface HintResultEvent {
  readonly tool?: string
  error?: any
}

// The Claude Code spelling of each key these tools declare. `path` has two: `file_path` is what Claude Code
// itself sends, `filePath` is the camelCase opencode v1 used, and a model trained on either produces either.
// Naming both is not guessing — the hint cannot tell which one this call carried.
//
// Validation can only report a REQUIRED key as missing, so `replaceAll` never produces a hint of its own; it
// stays in the table because the table states the tool's vocabulary, and the hint is driven by what the
// failure names. The canonical names are the installed fork's (edit.ts:23-33, write.ts:20-24, read.ts:22-25):
// a host that declares different ones never matches, and the hint then stays silent instead of lying.
const spellings = new Map<string, ReadonlyArray<readonly [canonical: string, ...claudeCode: string[]]>>([
  [
    "edit",
    [
      ["path", "file_path", "filePath"],
      ["oldString", "old_string"],
      ["newString", "new_string"],
      ["replaceAll", "replace_all"],
    ],
  ],
  ["write", [["path", "file_path", "filePath"]]],
  ["read", [["path", "file_path", "filePath"]]],
])

// The marker both makes the hint recognisable in a log and keeps a second pass from adding it twice. It is
// matched at the start of a line: the message repeats the model's own arguments, and a value that merely
// contains the marker must not look like the hint already being there.
const MARKER = "[params]"
const HINT_ALREADY_THERE = /^\[params\] /m

export function paramHint() {
  /** Names the canonical spelling of every key the failure reported as missing. */
  function after(event: HintResultEvent) {
    try {
      const message = typeof event.error?.message === "string" ? event.error.message : ""
      if (message === "" || HINT_ALREADY_THERE.test(message)) return
      const tool = typeof event.tool === "string" ? event.tool : ""
      const table = spellings.get(tool)
      if (!table) return
      // Only a whole issue line counts. The failure repeats the arguments it was handed, so a model-supplied
      // string is echoed back inside that block with its newline escaped — contiguous, but never at the start
      // of a line, so an anchored match cannot be talked into naming a key that was never missing.
      const missing = table.filter(([canonical]) =>
        new RegExp(`^- ${canonical}: Missing key$`, "m").test(message),
      )
      if (missing.length === 0) return
      const canonical = missing.map(([name]) => name).join(", ")
      const claudeCode = missing.flatMap(([, ...aliases]) => aliases)
      const names = claudeCode.join(", ")
      // The names are what failed; the attribution is left out because the two `path` spellings do not come
      // from the same harness (file_path is Claude Code's, filePath is opencode v1's), and a wrong reason in
      // text the model acts on is worse than no reason.
      const verb = claudeCode.length === 1 ? "is not part of this schema" : "are not part of this schema"
      const hint = `${MARKER} ${tool} takes ${canonical}; ${names} ${verb}.`
      // Replaced, not mutated, and as the tagged error: the runner catches the call's failure by tag
      // (`Effect.catchTag("Tool.Error")`, session/runner/step.ts:154), so a plain object would escape as a
      // defect instead of reaching the model. `error` and `metadata` ride along as in rule_guard's injectPrefix.
      event.error = new ToolError({
        message: `${message}\n\n${hint}`,
        ...(event.error.error === undefined ? {} : { error: event.error.error }),
        ...(event.error.metadata === undefined ? {} : { metadata: event.error.metadata }),
      })
      debugLog("params", `${tool} missing ${canonical}`)
    } catch (error: any) {
      debugLog("params", `AFTER-CRASH ${error?.message || String(error)}`)
    }
  }

  return { after }
}
