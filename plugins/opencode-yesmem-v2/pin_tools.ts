// pin_tools — the four tools the agent needs before it knows the catalogue, kept in the Code Mode catalog.
//
// The catalog shows a namespace's tools in path order until its 2,000-token budget is spent
// (core/src/codemode/catalog.ts). A pinned tool is listed first and always, which is the only lever a plugin
// has for "this one must be visible" (core/src/codemode/tool.ts reads `options.pinned`).
//
// The lever has an order dependency that decides whether it works at all: the host rebuilds its tool state by
// replaying every registered transform from an empty base, in registration order (core/src/state.ts), and
// `update` on an id that does not exist yet is a no-op (core/src/tool.ts). A plugin transform registered
// during boot runs before the MCP provider has finished discovering its servers — that discovery waits on an
// external process — so its update finds nothing and the pin never lands. The pinning program therefore waits
// for the tools to be present and registers afterwards.

import { Effect } from "effect"

import { debugLog } from "./log"

/** The tools a session cannot afford to miss. Four is the budget's ceiling, not a preference. */
export const PINNED_TOOLS = ["yesmem_hybrid_search", "yesmem_remember", "yesmem_execute_cap", "yesmem_search_code_index"]

/** How often the program looks for the registry before it gives up for this boot. */
export const MAX_ATTEMPTS = 20
/** The wait between attempts. MCP discovery is a process start plus a tools/list. */
export const RETRY_DELAY_MS = 1500

type Editor = {
  update: (id: string, update: (tool: any) => void) => void
}

export type ToolDomain = {
  list: () => Effect.Effect<ReadonlyArray<{ id: string; options?: Record<string, any> }>>
  transform: (callback: (editor: Editor) => void) => Effect.Effect<unknown>
}

/**
 * Pins the four tools as soon as the registry holds them. The returned effect is meant to be forked into the
 * plugin's scope at activation: it is bookkeeping, and nothing may wait on it.
 */
export function pinTools(tools: ToolDomain, delayMs = RETRY_DELAY_MS) {
  return Effect.gen(function* () {
    for (let attempt = 1; attempt <= MAX_ATTEMPTS; attempt++) {
      const present = yield* tools.list().pipe(
        Effect.map((list) => new Set(list.map((tool) => tool.id))),
        Effect.orElseSucceed(() => new Set<string>()),
      )
      const available = PINNED_TOOLS.filter((id) => present.has(id))
      // All four is the normal case: the provider registers a server's tools together. A partial registry is
      // salvaged on the last attempt instead of losing the pins that could have been set — a renamed tool must
      // not cost the other three their place in the catalog.
      const complete = available.length === PINNED_TOOLS.length
      const lastAttempt = attempt === MAX_ATTEMPTS
      if (complete || (lastAttempt && available.length > 0)) {
        yield* tools.transform((editor) => {
          for (const id of available) {
            editor.update(id, (tool) => {
              // `codemode` stays as the provider set it; only the pin is added. The cast is for the option
              // union, which spells `pinned` only on the variant with `codemode: true`; MCP tools carry a
              // boolean and the host reads the flag without consulting the variant.
              tool.options = { ...tool.options, pinned: true } as typeof tool.options
            })
          }
        })
        const missing = PINNED_TOOLS.filter((id) => !present.has(id))
        debugLog(
          "pin",
          missing.length === 0
            ? `pinned ${available.length}/${PINNED_TOOLS.length}`
            : `pinned ${available.length}/${PINNED_TOOLS.length}, missing ${missing.join(",")}`,
        )
        return attempt
      }
      if (!lastAttempt) yield* Effect.sleep(delayMs)
    }
    // Silence here used to hide a renamed or absent MCP server: the catalog then shows none of the four and
    // nothing said why.
    debugLog("pin", `gave up after ${MAX_ATTEMPTS} attempts, no tool of ${PINNED_TOOLS.join(",")} registered`)
    return 0
  })
}
