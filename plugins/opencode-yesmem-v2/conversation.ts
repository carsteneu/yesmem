// conversation.ts — the conversation capture both guards share, kept per session.
//
// One plugin instance serves every session of a location (index.ts:44), and the session hook fires for all of
// them. A capture held in a single variable therefore let one session's turn steer another session's verdict:
// an agent loop saw "gate escalate" advice taken from a foreign session's DONE-gate turn (#128348). The store
// is keyed by the session id the host hands the hook, and a capture without one is dropped — there is no
// honest key to store it under, and guessing one is how the mixed context came about.
//
// The second half is the calls. The request carries the turn's own tool calls as `tool-call` parts
// (packages/ai/src/schema/messages.ts:138), and the guards read text only — so an advisor suggested a call
// that had already run in this very turn. A call travels as one line: its name and its own arguments.

export type ConversationRole = "user" | "assistant" | "tool" | "peer"

export interface ConversationEntry {
  readonly role: ConversationRole
  readonly text: string
}

/** How a role is labelled in a guard's prompt. A peer is the German the prompts are written in. */
export function entryLabel(role: ConversationRole): string {
  return role === "peer" ? "Agent message" : role
}

/**
 * The openers of a message that an agent, the daemon or the channel put into the session. The harness has no
 * role for it, so it arrives as "user" — and the guards read the last user turn as the requirement. A report
 * read as a requirement is how "the user never asked" reached an agent whose approval was two turns above it
 * (29./30.11.2026, stop_agent and move_cap).
 *
 * The list mirrors what the transports actually write: the channel header internal/channeltext/channeltext.go:57,
 * the broadcast header, the relay wrapper of an orchestrator send_to, an agent's DONE payload and the daemon's
 * directive line.
 */
export const PEER_MARKERS = [
  "📨 Von ",
  "📨 DIALOG",
  "📢 BROADCAST",
  "BROADCAST von",
  "[RELAY from=",
  "[DONE]",
  "DIRECTIVE:",
  "DIREKTIVE:",
  "⛔ DONE-GUARD",
]

/** Characters searched for an opener: a channel message puts its timestamp and its address line first. */
const MAX_OPENER_CHARS = 4096
/** Non-empty lines searched for an opener. */
const MAX_OPENER_LINES = 6
/** The line the channel transport writes above its header (internal/channeltext/channeltext.go). It carries the
 * sender's own "[channel]" tag in front: "[channel] SESSION_ID: opencode:ses_…". */
const ADDRESS_PREFIX = "SESSION_ID:"

function isAddressLine(line: string): boolean {
  return line.replace(/^\[[^\]]{1,40}\]\s*/, "").startsWith(ADDRESS_PREFIX)
}

/**
 * The opener that makes this text an injected message, or null.
 *
 * The opener counts at the start of a line — as a free substring it hits a user who quotes a channel line —
 * and it must be the message's own first line, or the channel's address line must precede it. That second
 * shape is what the transports write: the timestamp and the "SESSION_ID:" line, then "📨 Von …". A user who
 * pastes an agent reply under a sentence of their own therefore keeps the turn (#128348, 30.11.2026).
 */
export function peerMarker(text: string): string | null {
  const head = text.length > MAX_OPENER_CHARS ? text.substring(0, MAX_OPENER_CHARS) : text
  const lines: string[] = []
  for (const raw of head.split("\n")) {
    const line = raw.trim()
    if (!line) continue
    lines.push(line)
    if (lines.length >= MAX_OPENER_LINES) break
  }
  const index = lines.findIndex((line) => PEER_MARKERS.some((marker) => line.startsWith(marker)))
  if (index < 0) return null
  const marker = PEER_MARKERS.find((candidate) => lines[index].startsWith(candidate)) ?? null
  if (index === 0) return marker
  return lines.slice(0, index).some(isAddressLine) ? marker : null
}

/** Text entries per capture, user and assistant together. */
export const MAX_CONVERSATION_LINES = 6
/** Calls per capture: the recent turn's, newest last. */
export const MAX_TOOL_CALLS = 6
/** One stored entry. The daemon's larger context cap is the bound this must not exceed. */
export const MAX_ENTRY_CHARS = 10000
/** One stored call. Long enough for a call's arguments, short enough not to crowd the requirement out. */
export const MAX_TOOL_CALL_CHARS = 300
/** Per-guard line cap for a conversation entry. */
export const MAX_CONVERSATION_LINE_CHARS = 500
/** Sessions held per instance: the map must not grow for the process's lifetime. */
export const MAX_TRACKED_SESSIONS = 8

/**
 * One line, capped. The conversation is the part an attacker writes: a raw newline would let an entry forge a
 * section heading ("PROPOSED CALL:") in the prompt the guard reads.
 *
 * The invisible format characters (zero-width, the bidi embeddings and overrides, the isolates, the BOM) cannot
 * forge a line, but they reorder what a human reads; the daemon's own logSafe strips the same set. They are
 * deleted rather than spaced, because they are meant to be invisible.
 */
const CONTROL_CHARS = /[\u0000-\u001f\u007f-\u009f\u2028\u2029]/g
const FORMAT_CHARS = /[\u200b-\u200f\u202a-\u202e\u2066-\u2069\ufeff]/g

function oneLine(text: string, limit: number): string {
  // Bounded before the cleaning, not after: a write call's content can be hundreds of KB, and two regex passes
  // over all of it on every context hook is work for text that the cap was going to cut anyway.
  const bounded = text.length > limit * 4 ? text.substring(0, limit * 4) : text
  const collapsed = bounded
    .replace(FORMAT_CHARS, "")
    .replace(CONTROL_CHARS, " ")
    .replace(/\s+/g, " ")
    .trim()
  return collapsed.length > limit ? collapsed.substring(0, limit) + "…" : collapsed
}

function toolCallLine(part: any): string {
  const name = typeof part?.name === "string" ? part.name : ""
  if (!name) return ""
  let args = ""
  try {
    args = JSON.stringify(part?.input ?? {})
  } catch {
    // An argument object that cannot be serialised is not a reason to lose the call's name.
    args = ""
  }
  return oneLine(`${name} ${args}`, MAX_TOOL_CALL_CHARS)
}

export interface CaptureBounds {
  readonly maxLines?: number
  readonly maxCalls?: number
}

/** The recent turns of one request, oldest first: text lines and the calls they made. */
export function collectConversation(messages: ReadonlyArray<any>, bounds?: CaptureBounds): ConversationEntry[] {
  const maxLines = bounds?.maxLines ?? MAX_CONVERSATION_LINES
  const maxCalls = bounds?.maxCalls ?? MAX_TOOL_CALLS
  const entries: ConversationEntry[] = []
  if (!Array.isArray(messages)) return entries
  let textLines = 0
  let callLines = 0
  for (let i = messages.length - 1; i >= 0 && (textLines < maxLines || callLines < maxCalls); i--) {
    const message = messages[i]
    const parts = message?.content
    if (!Array.isArray(parts)) continue
    const role = message?.role
    for (let p = parts.length - 1; p >= 0; p--) {
      const part = parts[p]
      if (part?.type === "tool-call") {
        if (callLines >= maxCalls) continue
        const line = toolCallLine(part)
        if (!line) continue
        entries.unshift({ role: "tool", text: line })
        callLines++
        continue
      }
      if (part?.type !== "text" || typeof part.text !== "string" || !part.text) continue
      if (role !== "user" && role !== "assistant") continue
      if (textLines >= maxLines) continue
      // An assistant line is read at MAX_CONVERSATION_LINE_CHARS by both guards, so it is stored at that size;
      // only the requirement is kept longer, because it is emitted whole.
      const limit = role === "user" ? MAX_ENTRY_CHARS : MAX_CONVERSATION_LINE_CHARS
      const line = oneLine(part.text, limit)
      if (!line) continue
      // Read from the raw text: oneLine has already collapsed the line breaks the opener needs.
      const peer = role === "user" ? peerMarker(part.text) : null
      entries.unshift({ role: peer ? "peer" : role, text: line })
      textLines++
    }
  }
  return entries
}

/**
 * The per-session store. `entries` answers [] for a session it never saw, which is what keeps a capture from
 * one session out of another's judgement.
 */
export function conversationStore(bounds?: CaptureBounds) {
  const sessions = new Map<string, ConversationEntry[]>()

  function capture(messages: ReadonlyArray<any>, sessionID?: string) {
    if (!sessionID) return
    try {
      const entries = collectConversation(messages, bounds)
      // A malformed or empty message list is not a reason to lose the session's previous capture.
      if (entries.length === 0) return
      // Delete before set: Map keeps insertion order, so re-setting the key would leave an active session in
      // the position of its first capture and let eight idle sessions evict it. Deleting makes the order the
      // one the eviction needs — least recently captured goes first.
      sessions.delete(sessionID)
      sessions.set(sessionID, entries)
      while (sessions.size > MAX_TRACKED_SESSIONS) {
        const oldest = sessions.keys().next()
        if (oldest.done) return
        sessions.delete(oldest.value)
      }
    } catch {
      // A capture must never fail a request.
    }
  }

  function entries(sessionID?: string): ConversationEntry[] {
    if (!sessionID) return []
    return sessions.get(sessionID) ?? []
  }

  return { capture, entries }
}
