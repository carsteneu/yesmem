// pin_tools_test.ts — the catalogue pinning, exercised against a stand-in for the host's tool domain.
//
// The host replays every registered transform from an empty state, in registration order, on every read
// (core/src/state.ts). A transform registered before the MCP provider's transform finds no tool with that id,
// and `update` on a missing id is a no-op (core/src/tool.ts). So the order is the whole feature: this file
// reproduces the host's replay and pins both directions down.
//
// Run: bun test plugins/opencode-yesmem-v2/pin_tools_test.ts

import { describe, expect, test } from "bun:test"
import { Effect } from "effect"

const { MAX_ATTEMPTS, pinTools, PINNED_TOOLS } = await import("./pin_tools")

type FakeTool = { id: string; options?: Record<string, any> }

/** The host's tool domain, reduced to what matters: ordered transforms replayed over a fresh base. */
function fakeHost() {
  const transforms: Array<(editor: any) => void> = []
  const registrations: number[] = []
  const read = () => {
    const state = new Map<string, FakeTool>()
    const editor = {
      list: () => Array.from(state.values()),
      get: (id: string) => state.get(id),
      add: (tool: FakeTool) => state.set(tool.id, { ...tool }),
      update: (id: string, update: (tool: FakeTool) => void) => {
        const current = state.get(id)
        if (!current) return
        const next = { ...current, options: { ...current.options } }
        update(next)
        state.set(id, next)
      },
    }
    for (const transform of transforms) transform(editor)
    return Array.from(state.values())
  }
  return {
    /** Registers the MCP tools the way the provider does: without `pinned`. */
    addMcpTools: () => {
      transforms.push((editor) => {
        for (const name of ["hybrid_search", "remember", "execute_cap", "search_code_index", "get_agent"])
          editor.add({ id: `yesmem_${name}`, options: { namespace: "yesmem", codemode: true } })
      })
    },
    /** Registers exactly the given ids, for a registry that is incomplete on purpose. */
    addTools: (...ids: string[]) => {
      transforms.push((editor) => {
        for (const id of ids) editor.add({ id, options: { namespace: "yesmem", codemode: true } })
      })
    },
    domain: {
      list: () => Effect.sync(() => read()),
      transform: (callback: (editor: any) => void) =>
        Effect.sync(() => {
          registrations.push(transforms.length)
          transforms.push(callback)
        }),
    },
    read,
    registrations,
  }
}

describe("pin tools", () => {
  test("pins the four tools once the registry can see them", async () => {
    const host = fakeHost()
    host.addMcpTools()

    const attempt = await Effect.runPromise(pinTools(host.domain, 0))

    expect(attempt).toBe(1)
    const pinned = host.read().filter((tool) => tool.options?.pinned === true).map((tool) => tool.id)
    expect(pinned.sort()).toEqual([...PINNED_TOOLS].sort())
    // A tool outside the list keeps its options untouched.
    expect(host.read().find((tool) => tool.id === "yesmem_get_agent")?.options?.pinned).toBeUndefined()
  })

  test("waits while the registry holds nothing yet, and pins on a later attempt", async () => {
    const host = fakeHost()
    host.addMcpTools()
    let polls = 0
    // The tools appear on the third look, the way MCP discovery finishes a moment after boot.
    const domain = {
      list: () => Effect.sync(() => (++polls < 3 ? [] : host.read())),
      transform: host.domain.transform,
    }

    const attempt = await Effect.runPromise(pinTools(domain, 0))

    expect(attempt).toBe(3)
    expect(hostregistrations(host)).toBe(1)
  })

  test("registers the transform after the provider's, which is what makes the update land", async () => {
    const host = fakeHost()
    host.addMcpTools()
    await Effect.runPromise(pinTools(host.domain, 0))
    // The MCP add occupies position 0; the pin transform must come later or it replays into an empty state.
    expect(host.registrations).toEqual([1])
  })

  test("salvages a partial registry on the last attempt instead of losing every pin", async () => {
    const host = fakeHost()
    // Two of the four exist; the other two never appear (a renamed or absent server). The salvage must pin the
    // two that are there instead of leaving all four out of the catalog.
    host.addTools("yesmem_hybrid_search", "yesmem_remember")

    const attempt = await Effect.runPromise(pinTools(host.domain, 0))

    expect(attempt).toBe(MAX_ATTEMPTS)
    const pinned = host.read().filter((tool) => tool.options?.pinned === true).map((tool) => tool.id)
    expect(pinned.sort()).toEqual(["yesmem_hybrid_search", "yesmem_remember"])
  })

  test("gives up after a bounded number of attempts instead of polling forever", async () => {
    const host = fakeHost()
    const attempt = await Effect.runPromise(pinTools(host.domain, 0))
    expect(attempt).toBe(0)
    expect(host.registrations.length).toBe(0)
    expect(MAX_ATTEMPTS).toBeGreaterThan(0)
  })

  test("pinning an absent id is a no-op on the host, so a partial registry registers nothing", async () => {
    const host = fakeHost()
    host.domain.transform((editor) => {
      editor.update("yesmem_hybrid_search", (tool: FakeTool) => {
        tool.options = { ...tool.options, pinned: true }
      })
    })
    // Nothing was added, so the transform replayed against an empty base and found nothing.
    expect(host.read()).toEqual([])
  })
})

function hostregistrations(host: ReturnType<typeof fakeHost>) {
  return host.registrations.length
}
