package proxy

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

const minCollapseMessages = 1

// CalcCollapseCutoff finds the cutoff index so that messages[cutoff:] retain
// at least tokenFloor tokens. Walks backwards from the end, accumulating
// token estimates. Returns -1 if no collapse is needed.
//
// A4 (#137214): the walk reserves the protected entry guide plus the capped
// archive (min(10% floor, 40000)) before filling the tail, so a direct
// CalcCollapseCutoff+CollapseOldMessages pair lands inside the budget
// instead of overshooting by the unbudgeted archive. The full rendered-size
// adjustment still happens in CollapseOldMessagesBudgeted.
func CalcCollapseCutoff(messages []any, keepRecent int, tokenFloor int, estimate TokenEstimateFunc) int {
	reserve := 0
	if tokenFloor >= 100000 {
		reserve = protectedEntryGuideTokens(tokenFloor) + archiveTokenCap(tokenFloor)
	}
	tailFloor := tokenFloor - reserve
	if tailFloor < 1 {
		tailFloor = 1
	}
	return calcCollapseCutoffWalk(messages, keepRecent, tailFloor, estimate)
}

func calcCollapseCutoffWalk(messages []any, keepRecent int, tokenFloor int, estimate TokenEstimateFunc) int {
	n := len(messages)
	if n < minCollapseMessages+keepRecent {
		return -1
	}

	// Sum tokens from the end (protected tail first)
	var kept int
	// Walk backwards from last message; stop when we've accumulated enough
	// to reach the floor. Everything before that index can be collapsed.
	// Index 0 is the original first user turn (Anthropic API has system as a
	// separate top-level field, so messages[0] is in fact a user message).
	// Skipped here so its bytes stay stable for the frozen-prefix cache;
	// CollapseOldMessages does the one-time content blanking on collapse.
	currentTurnStart := currentTurnStartIndex(messages, keepRecent)

	cutoff := -1
	oversizedAt := -1
	for i := n - 1; i >= 1; i-- {
		msg, ok := messages[i].(map[string]any)
		var msgTokens int
		if !ok {
			msgTokens = perMessageOverhead
		} else {
			msgTokens = estimateMessageContentTokens(msg, func(text string) int {
				return estimate(text)
			})
		}
		// A single message that alone exceeds the whole budget must not define
		// the kept window: keeping it would leave the payload above the floor no
		// matter how much older history is collapsed, so the stub cycle repeats
		// on every following request without ever reaching the floor. Collapse
		// past it (the archive keeps a deep_search hint) and stop. Everything
		// from currentTurnStart on stays exempt: it is what the model is
		// answering right now, and a cutoff at n would collapse it as well.
		if msgTokens >= tokenFloor && i < currentTurnStart {
			oversizedAt = i
			cutoff = i + 1
			break
		}
		kept += msgTokens
		if kept >= tokenFloor {
			cutoff = i
			break
		}
	}

	if cutoff < minCollapseMessages {
		return -1
	}

	// Never split tool_use/tool_result pairs: if messages[cutoff] is a user
	// message containing tool_result blocks, its matching tool_use sits at
	// cutoff-1 and would be collapsed — leaving an orphan tool_result.
	// Advance cutoff to include the orphan in the collapse.
	// Keeping the pair costs one message; collapsing it costs the content,
	// because validateToolPairs repairs the orphan by removing the block.
	for cutoff < n {
		msg, ok := messages[cutoff].(map[string]any)
		if !ok {
			break
		}
		if msg["role"] != "user" || !hasToolResultContent(msg["content"]) {
			break
		}
		cutoff++
	}

	// Collapsing an oversized message overrides keepRecent by design: keeping it
	// guarantees a payload above the budget, which is the state this function
	// exists to leave behind.
	if oversizedAt >= 0 {
		if cutoff >= n {
			return -1
		}
		return cutoff
	}

	// Also respect keepRecent: never collapse into the recent window
	maxCutoff := n - keepRecent
	if cutoff > maxCutoff {
		cutoff = maxCutoff

		// The clamp can pull the boundary back onto a tool_result whose
		// tool_use sits at cutoff-1 and would be collapsed (YM-140). Retreat
		// to the pairing tool_use message so both halves stay kept; advancing
		// is impossible here, it would cross into the protected window.
		for cutoff > minCollapseMessages {
			msg, ok := messages[cutoff].(map[string]any)
			if !ok {
				break
			}
			if msg["role"] != "user" || !hasToolResultContent(msg["content"]) {
				break
			}
			cutoff--
		}
	}
	if cutoff < minCollapseMessages {
		return -1
	}

	return cutoff
}

// currentTurnStartIndex returns the index of the user message that starts the
// turn the model is answering. A recent plain user message marks that start: it
// is the instruction the model is working on. An older prompt does not define a
// current turn: in an agentic session every later user message is a tool_result,
// and from that prompt on there is nothing left to protect — the collapse has to
// be able to reach a huge tool_result there, otherwise it never gets below the
// budget. Returns n-1 when no such message is inside the keepRecent window.
func currentTurnStartIndex(messages []any, keepRecent int) int {
	n := len(messages)
	recentWindowStart := n - keepRecent
	start := n - 1
	for i := n - 1; i >= 1; i-- {
		msg, ok := messages[i].(map[string]any)
		if !ok {
			continue
		}
		if msg["role"] == "user" && !hasToolResultContent(msg["content"]) {
			if i >= recentWindowStart {
				start = i
			}
			break
		}
	}
	return start
}

// stubOversizedBlocks replaces an oversized message inside the window the budget
// keeps with the stub form stubify uses. Without it the oversized rule in
// CalcCollapseCutoff has only one answer — cut everything before and including
// the block — which discards history the budget covers. With the block reduced to
// its stub, the boundary walk decides on the real budget instead.
//
// The walk runs from the newest message and stops at the boundary, exactly like
// CalcCollapseCutoff: a block older than that boundary is archived anyway, and
// rewriting it would strip the archive of its record (CollapseOldMessages takes
// its stats from the same array it later collapses).
//
// A block the stub cannot bring below the budget is left untouched (an image
// block, for instance, or one whose deep_search hint is itself huge); the
// oversized rule stays the fallback that gets such a payload under the budget.
//
// The result depends on content only, never on request counters or decay state:
// the stub lands in the frozen prefix and has to stay byte-identical for
// identical input.
func stubOversizedBlocks(messages []any, keepRecent, budget int, estimate TokenEstimateFunc) int {
	if budget <= 0 {
		return 0
	}
	n := len(messages)
	currentTurnStart := currentTurnStartIndex(messages, keepRecent)
	var toolUseInfo map[string]string
	stubbed, kept := 0, 0
	for i := n - 1; i >= 1; i-- {
		msg, ok := messages[i].(map[string]any)
		if !ok {
			kept += perMessageOverhead
			if kept >= budget {
				break
			}
			continue
		}
		tokens := estimateMessageContentTokens(msg, func(text string) int { return estimate(text) })
		// Before the current turn only: the user message the model is answering
		// right now is not history, and the block it points at is what the model
		// needs to see.
		if tokens >= budget && i < currentTurnStart {
			if toolUseInfo == nil {
				toolUseInfo = buildToolUseInfo(messages)
			}
			if size, ok := stubMessageInPlace(messages, i, toolUseInfo, estimate, budget); ok {
				tokens = size
				stubbed++

				// Stub the other half of the tool pair with it. A stubbed block
				// leaves a naked tool_use or orphan tool_result behind, and
				// validateToolPairs answers that by dropping the result or
				// inventing one.
				role, _ := msg["role"].(string)
				switch {
				case role == "user" && hasToolResultContent(msg["content"]):
					if partner, ok := messages[i-1].(map[string]any); ok && hasToolUseContent(partner["content"]) {
						if _, ok := stubMessageInPlace(messages, i-1, toolUseInfo, estimate, budget); ok {
							stubbed++
						}
					}
				case role == "assistant" && hasToolUseContent(msg["content"]):
					if i+1 < n {
						if partner, ok := messages[i+1].(map[string]any); ok && hasToolResultContent(partner["content"]) {
							partnerBefore := estimateMessageContentTokens(partner, func(text string) int { return estimate(text) })
							if size, ok := stubMessageInPlace(messages, i+1, toolUseInfo, estimate, budget); ok {
								stubbed++
								// The partner sits behind us in this walk and is
								// already counted.
								kept -= partnerBefore - size
							}
						}
					}
				}
			}
		}
		kept += tokens
		if kept >= budget {
			break
		}
	}
	return stubbed
}

// stubMessageInPlace replaces messages[i]'s content with its stub form and
// reports the message's size afterwards. The stub is applied only when the
// message then lands below limit: a stub that leaves the block above the budget
// this pass exists to reach changes nothing and costs the archive its record of
// the message. A stub that drops every block leaves a marker behind — the API
// rejects an empty content array.
func stubMessageInPlace(messages []any, i int, toolUseInfo map[string]string, estimate TokenEstimateFunc, limit int) (int, bool) {
	if i < 1 || i >= len(messages) {
		return 0, false
	}
	msg, ok := messages[i].(map[string]any)
	if !ok {
		return 0, false
	}
	role, _ := msg["role"].(string)
	content, wasStubbable := stubContent(msg["content"], role, 0, nil, toolUseInfo)
	if !wasStubbable {
		return 0, false
	}
	if blocks, isBlocks := content.([]any); isBlocks && len(blocks) == 0 {
		content = []any{map[string]any{"type": "text", "text": "[…]"}}
	}
	stubbed := make(map[string]any, len(msg))
	for k, v := range msg {
		stubbed[k] = v
	}
	stubbed["content"] = content
	size := estimateMessageContentTokens(stubbed, func(text string) int { return estimate(text) })
	if size >= limit {
		return 0, false
	}
	messages[i] = stubbed
	return size, true
}

// ProtectedEntryEnd returns the exclusive end index of the protected entry
// for the legacy (uncapped-budget) path: the first user message plus its
// directly following opening messages until (but excluding) the next plain
// user message. The budgeted path uses protectedEntryEndBudgeted instead,
// which caps further early messages by the entry guide. A leading system
// message is part of the entry prefix. Returns 0 when no user message
// exists.
func ProtectedEntryEnd(messages []any) int {
	return protectedEntryEndBudgeted(messages, nil, 0)
}

// protectedEntryGuideTokens bounds entry tail beyond the first order:
// at most 10% of the effective budget and at most 30000 estimator tokens
// (guideline, only when budget is supplied).
func protectedEntryGuideTokens(budget int) int {
	if budget <= 0 {
		return 0
	}
	g := budget / 10
	if g > 30000 {
		return 30000
	}
	return g
}

// protectedEntryEndBudgeted returns the entry end with the guide applied:
// index 0..firstUser is always kept whole (the original order is never cut,
// even when oversized — callers diagnose that conflict). Following messages
// are appended only as whole closed units: a single message, or a complete
// tool_use/tool_result pair, and only while their cumulative estimator size
// stays within the guide (when a budget is supplied). A lone 50k-tool-round
// session therefore collapses right after its first pair instead of keeping
// the whole history. estimate==nil or budget<=0 keeps the legacy
// until-next-plain-user behaviour.
func protectedEntryEndBudgeted(messages []any, estimate TokenEstimateFunc, budget int) int {
	start := 0
	for start < len(messages) {
		m, ok := messages[start].(map[string]any)
		if !ok {
			start++
			continue
		}
		if m["role"] == "user" {
			break
		}
		start++
	}
	if start >= len(messages) {
		return 0
	}
	firstEnd := start + 1
	if estimate == nil || budget <= 0 {
		end := firstEnd
		for end < len(messages) {
			m, ok := messages[end].(map[string]any)
			if !ok {
				end++
				continue
			}
			if m["role"] == "user" && !hasToolResultContent(m["content"]) {
				break
			}
			end++
		}
		return end
	}
	measure := func(m any) int {
		mm, ok := m.(map[string]any)
		if !ok {
			return perMessageOverhead
		}
		return estimateMessageContentTokens(mm, func(t string) int { return estimate(t) })
	}
	guide := protectedEntryGuideTokens(budget)
	end := firstEnd
	used := 0
	for end < len(messages) {
		m, ok := messages[end].(map[string]any)
		if !ok {
			end++
			continue
		}
		// A new plain order ends the entry regardless of remaining guide.
		if m["role"] == "user" && !hasToolResultContent(m["content"]) {
			break
		}
		// Whole unit: assistant tool_use plus its following tool_result
		// message(s) must enter together or not at all.
		unitEnd := end + 1
		if m["role"] == "assistant" && hasToolUseContent(m["content"]) {
			for unitEnd < len(messages) {
				nm, ok := messages[unitEnd].(map[string]any)
				if !ok {
					unitEnd++
					continue
				}
				if nm["role"] == "user" && hasToolResultContent(nm["content"]) {
					unitEnd++
					continue
				}
				break
			}
		}
		unit := 0
		for i := end; i < unitEnd && i < len(messages); i++ {
			unit += measure(messages[i])
		}
		if used+unit > guide {
			break
		}
		used += unit
		end = unitEnd
	}
	return end
}

// CollapseOldMessages replaces the middle before cutoffIdx with a single
// archive summary block while the protected entry (see ProtectedEntryEnd)
// is kept verbatim. The first user order is never blanked or truncated.
// Original messages are used for stats extraction, modified for the kept
// bytes. Returns [entry..., archive_block, messages[cutoffIdx:]...]; when
// cutoffIdx falls inside the entry there is nothing to collapse and the
// input is returned unchanged (callers surface this as an oversized-entry
// diagnosis instead of a silent cut).
func CollapseOldMessages(modified, original []any, cutoffIdx int, sessionStart, sessionEnd time.Time, learnings []ArchiveLearning, flavors []ArchiveSessionFlavor, threadID ...string) []any {
	return collapseOldMessagesBudgeted(modified, original, cutoffIdx, sessionStart, sessionEnd, learnings, flavors, nil, 0, threadID...)
}

// CollapseOldMessagesBudgeted is CollapseOldMessages with an explicit
// estimator-space budget: the visible archive (header, markers, stats and
// prose included) never exceeds min(10% of budget, 40000) estimator tokens.
// The budget is the caller's contentBudget (already factor-corrected), so
// the 10% share is measured in the same unit the cutoff walk used. When
// estimate is nil or budget <= 0 the legacy uncapped render applies.
func CollapseOldMessagesBudgeted(modified, original []any, cutoffIdx int, sessionStart, sessionEnd time.Time, learnings []ArchiveLearning, flavors []ArchiveSessionFlavor, estimate TokenEstimateFunc, budget int, threadID ...string) []any {
	return collapseOldMessagesBudgeted(modified, original, cutoffIdx, sessionStart, sessionEnd, learnings, flavors, estimate, budget, threadID...)
}

func collapseOldMessagesBudgeted(modified, original []any, cutoffIdx int, sessionStart, sessionEnd time.Time, learnings []ArchiveLearning, flavors []ArchiveSessionFlavor, estimate TokenEstimateFunc, budget int, threadID ...string) []any {
	if cutoffIdx < minCollapseMessages || cutoffIdx >= len(modified) {
		return modified
	}
	entryEnd := protectedEntryEndBudgeted(modified, estimate, budget)
	if entryEnd == 0 {
		entryEnd = 1
	}
	if cutoffIdx <= entryEnd {
		// Cutoff inside the protected entry: collapsing the middle would
		// destroy the original order. Keep everything and let the caller
		// diagnose; never blank or cut the entry to fit.
		return modified
	}

	tid := "thread_id"
	if len(threadID) > 0 && threadID[0] != "" {
		tid = threadID[0]
	}
	currentFlavors := selectCurrentSessionFlavors(flavors, threadID)

	renderAt := func(cut int) []any {
		stats := extractStatsFromMessages(original, entryEnd, cut-1)
		stats.SessionStart = sessionStart
		stats.SessionEnd = sessionEnd
		stats.Learnings = learnings
		stats.Flavors = currentFlavors
		stats.Digests = extractTimeline(original, entryEnd, cut-1)
		stats.Commits = extractGitCommits(original, entryEnd, cut-1)
		archiveContent := buildArchiveBlockBudgeted(entryEnd, cut-1, stats, tid, estimate, budget)
		result := make([]any, 0, entryEnd+1+len(modified)-cut)
		// F1 (Phase-5 consequence): never emit user(entry-tail) -> user(archive)
		// adjacency. When the entry tail ends on a user message, merge the
		// archive text into a COPY of that message (original bytes untouched)
		// instead of inserting a second consecutive user turn.
		if entryEnd > 0 {
			if last, ok := modified[entryEnd-1].(map[string]any); ok && last["role"] == "user" {
				merged := mergeArchiveTextIntoUser(last, archiveContent)
				result = append(result, modified[:entryEnd-1]...)
				result = append(result, merged)
				result = append(result, modified[cut:]...)
				return result
			}
		}
		result = append(result, modified[:entryEnd]...)
		result = append(result, map[string]any{
			"role":    "user",
			"content": archiveContent,
		})
		result = append(result, modified[cut:]...)
		return result
	}

	result := renderAt(cutoffIdx)
	if estimate == nil || budget <= 0 {
		return result
	}
	// One adjustment pass with rendered sizes (no repeated daemon RPCs):
	// the archive was rendered above, so its true size is known. Move the
	// cutoff by whole pair-closed units until the final estimator total
	// fits the budget, or give slack back to the tail when the caller
	// reserved more (cap+guide) than the render actually used. The current
	// order (last plain user message) is never collapsed over.
	measure := func(msgs []any) int {
		total := 0
		for _, m := range msgs {
			if mm, ok := m.(map[string]any); ok {
				total += estimateMessageContentTokens(mm, func(t string) int { return estimate(t) })
			} else {
				total += perMessageOverhead
			}
		}
		return total
	}
	msgTokens := func(m any) int {
		mm, ok := m.(map[string]any)
		if !ok {
			return perMessageOverhead
		}
		return estimateMessageContentTokens(mm, func(t string) int { return estimate(t) })
	}
	currentOrder := lastPlainUserIndex(modified)
	cut := cutoffIdx
	// Bounded adjustment: at most 3 re-renders beyond the first render.
	// Repeated full rescans of a huge history are a proxy-wide DoS vector;
	// beyond the bound the diagnosis path reports honesty instead.
	for iter := 0; iter < 3; iter++ {
		final := measure(result)
		if final == budget {
			break
		}
		if final > budget {
			overshoot := final - budget
			advanced := false
			acc := 0
			for cut < len(modified) && acc < overshoot {
				next := advanceCutoffPastPair(modified, cut)
				if next <= cut {
					break
				}
				if currentOrder >= 0 && next > currentOrder {
					break
				}
				for i := cut; i < next; i++ {
					acc += msgTokens(modified[i])
				}
				cut = next
				advanced = true
			}
			if !advanced {
				break
			}
			result = renderAt(cut)
			continue
		}
		// final < budget: give free space back to the tail by moving the
		// cutoff backwards over whole units that fit the slack. The
		// re-render below (next iteration) prices any archive growth from
		// the wider range; overshoot then walks forward again, bounded.
		slack := budget - final
		moved := false
		acc := 0
		for cut > entryEnd {
			prev := retreatCutoffBeforePair(modified, cut)
			if prev >= cut || prev <= entryEnd {
				break
			}
			unit := 0
			for i := prev; i < cut; i++ {
				unit += msgTokens(modified[i])
			}
			if acc+unit > slack {
				break
			}
			acc += unit
			cut = prev
			moved = true
		}
		if !moved {
			break
		}
		result = renderAt(cut)
	}
	return result
}

// mergeArchiveTextIntoUser returns a copy of msg with archiveText appended
// as a text block (string content becomes [text, archive]; block content
// gains a trailing text block). The original message is never mutated, so
// frozen-prefix bytes outside the seam stay identical.
func mergeArchiveTextIntoUser(msg map[string]any, archiveText string) map[string]any {
	out := make(map[string]any, len(msg))
	for k, v := range msg {
		out[k] = v
	}
	switch c := msg["content"].(type) {
	case string:
		out["content"] = []any{
			map[string]any{"type": "text", "text": c},
			map[string]any{"type": "text", "text": archiveText},
		}
	case []any:
		blocks := make([]any, 0, len(c)+1)
		blocks = append(blocks, c...)
		blocks = append(blocks, map[string]any{"type": "text", "text": archiveText})
		out["content"] = blocks
	default:
		out["content"] = []any{
			c,
			map[string]any{"type": "text", "text": archiveText},
		}
	}
	return out
}

func lastPlainUserIndex(messages []any) int {
	for i := len(messages) - 1; i >= 0; i-- {
		m, ok := messages[i].(map[string]any)
		if ok && m["role"] == "user" && !hasToolResultContent(m["content"]) {
			return i
		}
	}
	return -1
}

func collapseIsToolResultMessage(m any) bool {
	mm, ok := m.(map[string]any)
	return ok && mm["role"] == "user" && hasToolResultContent(mm["content"])
}

// advanceCutoffPastPair moves cut one whole unit forward: at least one
// message, plus any following tool_result messages (their tool_use stays
// behind the new cutoff, so the kept tail never starts with an orphan).
func advanceCutoffPastPair(messages []any, cut int) int {
	next := cut + 1
	for next < len(messages) && collapseIsToolResultMessage(messages[next]) {
		next++
	}
	return next
}

// retreatCutoffBeforePair moves cut one whole unit backward: the new tail
// starts at a tool_use (or plain message), never at a tool_result whose
// tool_use would be left behind in the archive.
func retreatCutoffBeforePair(messages []any, cut int) int {
	prev := cut - 1
	for prev >= 1 && collapseIsToolResultMessage(messages[prev]) {
		prev--
	}
	return prev
}

// selectCurrentSessionFlavors keeps only flavors belonging to the current
// session (fail-closed when a thread id is known). A2 delivers chronological
// session flavors in the existing format; A4 must not assign another
// session's prose by timestamp. Wildcard entries (empty SessionID, e.g.
// pulse recaps merged upstream) stay: they carry no competing assignment.
func selectCurrentSessionFlavors(flavors []ArchiveSessionFlavor, threadID []string) []ArchiveSessionFlavor {
	tid := ""
	if len(threadID) > 0 {
		tid = threadID[0]
	}
	if tid == "" {
		return flavors
	}
	out := flavors[:0:0]
	for _, f := range flavors {
		if sessionIDMatch(f.SessionID, tid) {
			out = append(out, f)
		}
	}
	return out
}

// sessionIDMatch folds the agent prefix onto the bare ses_ id: storage echoes
// the stored session_id verbatim, and a flavor may be stored bare while the
// thread id carries "opencode:". Storage's sessionIDForms applies the same rule.
func sessionIDMatch(a, b string) bool {
	if a == b {
		return true
	}
	strip := func(s string) string {
		if i := strings.Index(s, "ses_"); i >= 0 {
			return s[i:]
		}
		return s
	}
	sa, sb := strip(a), strip(b)
	return sa != "" && sa == sb
}

// archiveTokenCap bounds the visible archive in estimator tokens:
// at most 10% of the effective budget, at most 40000. Returns 0 when
// uncapped (no budget supplied).
func archiveTokenCap(budget int) int {
	if budget <= 0 {
		return 0
	}
	cap10 := budget / 10
	if cap10 > 40000 {
		return 40000
	}
	return cap10
}

// buildArchiveBlockBudgeted renders buildArchiveBlock and, when a cap
// applies and the full render exceeds it, re-renders with whole-entry
// selection (drop optional stats first, then oldest prose) until the
// rendered size in estimator units fits. Entries are dropped whole, never
// cut mid-entry; the header/marker always stays.
func buildArchiveBlockBudgeted(start, end int, stats compactionStats, threadID string, estimate TokenEstimateFunc, budget int) string {
	full := buildArchiveBlock(start, end, stats, threadID)
	capTok := archiveTokenCap(budget)
	if capTok == 0 || estimate == nil {
		return full
	}
	measure := func(s string) int {
		return estimate(s) + perMessageOverhead
	}
	if measure(full) <= capTok {
		return full
	}
	// Whole-entry selection by size accounting, not by re-rendering the
	// whole block per dropped entry (unbounded flavors would otherwise
	// multiply render cost). Estimate each entry's rendered cost once,
	// drop oldest-first until the sum fits, render exactly once.
	entryCost := func(line string) int { return estimate(line) + 1 }
	cost := 0
	for _, f := range stats.Flavors {
		cost += entryCost(f.Flavor)
	}
	for _, d := range stats.Digests {
		cost += entryCost(d)
	}
	for _, c := range stats.Commits {
		cost += entryCost(c.Message)
	}
	for _, l := range stats.Learnings {
		cost += entryCost(l.Content)
	}
	// Header+framing+stats reserve estimated from the full render minus
	// prose: keep dropping oldest prose until prose cost fits what is left.
	framing := measure(full) - cost
	if framing < 0 {
		framing = measure(full)
	}
	remaining := cost - (capTok - framing)
	trimmed := stats
	drop := func() bool {
		if trimmed.ToolStats != "" {
			remaining -= entryCost(trimmed.ToolStats)
			trimmed.ToolStats = ""
			return true
		}
		if trimmed.FileStats != "" {
			remaining -= entryCost(trimmed.FileStats)
			trimmed.FileStats = ""
			return true
		}
		if len(trimmed.Flavors) > 0 {
			remaining -= entryCost(trimmed.Flavors[0].Flavor)
			trimmed.Flavors = trimmed.Flavors[1:]
			return true
		}
		if len(trimmed.Digests) > 0 {
			remaining -= entryCost(trimmed.Digests[0])
			trimmed.Digests = trimmed.Digests[1:]
			return true
		}
		if len(trimmed.Commits) > 0 {
			remaining -= entryCost(trimmed.Commits[0].Message)
			trimmed.Commits = trimmed.Commits[1:]
			return true
		}
		if len(trimmed.Learnings) > 0 {
			remaining -= entryCost(trimmed.Learnings[0].Content)
			trimmed.Learnings = trimmed.Learnings[1:]
			return true
		}
		return false
	}
	for remaining > 0 && !isMinimalArchiveStats(trimmed) {
		if !drop() {
			break
		}
	}
	rendered := buildArchiveBlock(start, end, trimmed, threadID)
	if measure(rendered) <= capTok {
		return rendered
	}
	// Accounting is approximate (headers/dates per entry vary); fall back to
	// further whole-entry drops with re-render, bounded by entry count
	// (each render is O(kept prose), drops shrink it — no unbounded loop).
	for !isMinimalArchiveStats(trimmed) {
		trimmed = trimOneArchiveEntry(trimmed)
		rendered = buildArchiveBlock(start, end, trimmed, threadID)
		if measure(rendered) <= capTok {
			return rendered
		}
	}
	minimal := compactionStats{SessionStart: stats.SessionStart, SessionEnd: stats.SessionEnd}
	return buildArchiveBlock(start, end, minimal, threadID)
}

func isMinimalArchiveStats(s compactionStats) bool {
	return s.ToolStats == "" && s.FileStats == "" &&
		len(s.Flavors) == 0 && len(s.Digests) == 0 &&
		len(s.Commits) == 0 &&
		len(s.Learnings) == 0
}

// trimOneArchiveEntry drops exactly one optional unit, oldest first:
// Tools, then Files, then the oldest flavor, then the oldest digest
// (timeline fallback), then the oldest commit, then the oldest learning.
func trimOneArchiveEntry(s compactionStats) compactionStats {
	if s.ToolStats != "" {
		s.ToolStats = ""
		return s
	}
	if s.FileStats != "" {
		s.FileStats = ""
		return s
	}
	if len(s.Flavors) > 0 {
		s.Flavors = s.Flavors[1:]
		return s
	}
	if len(s.Digests) > 0 {
		s.Digests = s.Digests[1:]
		return s
	}
	if len(s.Commits) > 0 {
		s.Commits = s.Commits[1:]
		return s
	}
	if len(s.Learnings) > 0 {
		s.Learnings = s.Learnings[1:]
		return s
	}
	return s
}

// CollapseDiagnosis describes why a budgeted collapse could not bring the
// payload inside the budget on the real path. The caller logs it; tests
// assert on it. Kinds: "oversized-entry" (protected original order alone
// too large), "over-budget" (final still above budget after the walk).
type CollapseDiagnosis struct {
	Kind        string
	EntryEnd    int
	FinalTokens int
	Budget      int
	EntryTokens int
}

// DiagnoseCollapseHonesty reports whether msgs still exceed budget after a
// collapse attempt (used by tests and the oversized-diagnosis path).
func DiagnoseCollapseHonesty(msgs []any, estimate TokenEstimateFunc, budget int) (CollapseDiagnosis, bool) {
	if estimate == nil || budget <= 0 {
		return CollapseDiagnosis{}, false
	}
	total := 0
	for _, m := range msgs {
		if mm, ok := m.(map[string]any); ok {
			total += estimateMessageContentTokens(mm, func(t string) int { return estimate(t) })
		} else {
			total += perMessageOverhead
		}
	}
	if total <= budget {
		return CollapseDiagnosis{}, false
	}
	entryEnd := protectedEntryEndBudgeted(msgs, estimate, budget)
	entryTok := 0
	for _, m := range msgs[:entryEnd] {
		if mm, ok := m.(map[string]any); ok {
			entryTok += estimateMessageContentTokens(mm, func(t string) int { return estimate(t) })
		} else {
			entryTok += perMessageOverhead
		}
	}
	kind := "over-budget"
	if entryTok >= budget {
		kind = "oversized-entry"
	}
	return CollapseDiagnosis{Kind: kind, EntryEnd: entryEnd, FinalTokens: total, Budget: budget, EntryTokens: entryTok}, true
}

// blankFirstMessage is retained only for callers that still reference the
// pre-#137242 contract in tests; production collapse no longer blanks the
// first order (#137242: protected entry verbatim).
func blankFirstMessage(m any) any {
	src, ok := m.(map[string]any)
	if !ok {
		return m
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	out["content"] = "-"
	return out
}

// buildArchiveBlock creates the summary text for collapsed messages.
// Uses session flavors + git commits + learnings when available,
// falls back to mechanical timeline when no extraction data exists.
//
// Archive format: [Archiv: Messages X-Y (N msgs) — get_compacted_stubs('T', X, Y) zum Reinzoomen]
// The daemon parses this format in handler_state.go:archivePattern when reading frozen stubs.
func buildArchiveBlock(start, end int, stats compactionStats, threadID string) string {
	msgCount := end - start + 1
	var sb strings.Builder

	fmt.Fprintf(&sb, "[Archiv: Messages %d-%d (%d msgs) — get_compacted_stubs('%s', %d, %d) zum Reinzoomen]", start, end, msgCount, threadID, start, end)

	if stats.ToolStats != "" {
		fmt.Fprintf(&sb, "\nTools: %s", stats.ToolStats)
	}
	if stats.FileStats != "" {
		fmt.Fprintf(&sb, "\nFiles: %s", stats.FileStats)
	}

	// --- Sessions (from extraction flavors) ---
	if len(stats.Flavors) > 0 {
		sb.WriteString("\n\nSessions:")
		lastDate := ""
		for _, f := range stats.Flavors {
			ts, _ := time.Parse(time.RFC3339, f.CreatedAt)
			date := ts.Format("2006-01-02")
			timeStr := ts.Format("15:04")

			if date != lastDate {
				fmt.Fprintf(&sb, "\n  (%s):", date)
				lastDate = date
			}
			fmt.Fprintf(&sb, "\n  [%s] %s", timeStr, f.Flavor)
		}
	}

	// --- Commits (from git commit tool_use blocks) ---
	if len(stats.Commits) > 0 {
		sb.WriteString("\n\nCommits:")
		lastDate := ""
		for _, c := range stats.Commits {
			date := c.Date
			if date == "" {
				// Fallback: use session start date
				if !stats.SessionStart.IsZero() {
					date = stats.SessionStart.Format("2006-01-02")
				}
			}
			if date != lastDate && date != "" {
				fmt.Fprintf(&sb, "\n  (%s):", date)
				lastDate = date
			}
			hashStr := ""
			if c.Hash != "" {
				hashStr = c.Hash + " "
			}
			timeStr := ""
			if c.Time != "" {
				timeStr = c.Time + " "
			}
			msg := c.Message
			if len(msg) > 80 {
				msg = msg[:80] + "..."
			}
			if timeStr != "" {
				fmt.Fprintf(&sb, "\n  [%s] %s%s", timeStr, hashStr, msg)
			} else {
				fmt.Fprintf(&sb, "\n  %s%s", hashStr, msg)
			}
		}
	}

	// --- Learnings: Pivots + Gotchas + Unfinished ---
	var pivots, gotchas, unfinished []ArchiveLearning
	for _, l := range stats.Learnings {
		switch l.Category {
		case "pivot_moment":
			pivots = append(pivots, l)
		case "gotcha":
			gotchas = append(gotchas, l)
		case "unfinished":
			unfinished = append(unfinished, l)
		}
	}

	if len(pivots) > 0 {
		sb.WriteString("\n\nWendepunkte:")
		for _, p := range pivots {
			content := strings.ReplaceAll(p.Content, "\n", " ")
			fmt.Fprintf(&sb, "\n  - %s", content)
		}
	}

	if len(gotchas) > 0 {
		sb.WriteString("\n\nGotchas:")
		for _, g := range gotchas {
			content := strings.ReplaceAll(g.Content, "\n", " ")
			fmt.Fprintf(&sb, "\n  - %s", content)
		}
	}

	if len(unfinished) > 0 {
		sb.WriteString("\n\nOffen:")
		for _, u := range unfinished {
			content := strings.ReplaceAll(u.Content, "\n", " ")
			fmt.Fprintf(&sb, "\n  - %s", content)
		}
	}

	// --- Fallback: mechanical timeline when no flavors available ---
	if len(stats.Flavors) == 0 && len(stats.Digests) > 0 {
		sb.WriteString("\n\nTimeline:\n")
		for _, d := range stats.Digests {
			sb.WriteString(d)
			sb.WriteByte('\n')
		}
	}

	return sb.String()
}

// extractTimeline builds an event-based timeline from collapsed messages.
// Replaces the old extractDigests (first 120 chars of long messages) with
// meaningful events: user messages, tool actions, git commits.
// User messages are ALWAYS included (they're the steering signals).
// Assistant text-only responses are skipped (fragments are useless without context).
func extractTimeline(messages []any, start, end int) []string {
	var events []string

	for i := start; i <= end && i < len(messages); i++ {
		msg, ok := messages[i].(map[string]any)
		if !ok {
			continue
		}
		role, _ := msg["role"].(string)

		// User messages: always include (they're decisions/steering)
		if role == "user" {
			text := extractTextFromMessage(msg)
			if text == "" || strings.HasPrefix(text, "[") {
				continue // skip system-reminders, task-notifications
			}
			text = strings.TrimSpace(text)
			if len(text) > 200 {
				text = text[:200] + "..."
			}
			events = append(events, fmt.Sprintf("  [%d] U: %s", i, text))
			continue
		}

		// Assistant messages: extract tool_use events, skip raw text
		if role == "assistant" {
			toolEvents := extractToolEvents(msg, i)
			events = append(events, toolEvents...)
		}
	}

	// Budget: max 120 events to stay within token limits
	if len(events) > 120 {
		// Keep first 20 + last 100 (recent context is more important)
		kept := make([]string, 0, 121)
		kept = append(kept, events[:20]...)
		kept = append(kept, fmt.Sprintf("  [...%d events omitted...]", len(events)-120))
		kept = append(kept, events[len(events)-100:]...)
		events = kept
	}

	// Deduplicate consecutive identical-type events (SSH spam, deploy runs, builds)
	events = deduplicateEvents(events)

	return events
}

// deduplicateEvents collapses consecutive same-type events into one line.
// "deploy" x3 → "deploy (3x)", "ssh host: ..." x8 → "ssh host (8x)"
func deduplicateEvents(events []string) []string {
	if len(events) <= 1 {
		return events
	}

	var result []string
	i := 0
	for i < len(events) {
		eventType := classifyEvent(events[i])
		if eventType == "" {
			result = append(result, events[i])
			i++
			continue
		}

		// Count consecutive events of the same type
		count := 1
		for i+count < len(events) && classifyEvent(events[i+count]) == eventType {
			count++
		}

		if count <= 2 {
			// Keep individual events
			for j := 0; j < count; j++ {
				result = append(result, events[i+j])
			}
		} else {
			// Collapse: keep first, note count
			result = append(result, fmt.Sprintf("%s (%dx)", events[i], count))
		}
		i += count
	}
	return result
}

// classifyEvent returns a dedup key for events that should be collapsed.
// Returns "" for events that should never be collapsed.
func classifyEvent(event string) string {
	// Never collapse user messages or git commits
	if strings.Contains(event, "] U:") || strings.Contains(event, "git commit:") {
		return ""
	}
	// Collapse by prefix type
	if strings.Contains(event, "] deploy") {
		return "deploy"
	}
	if strings.Contains(event, "] build") {
		return "build"
	}
	if strings.Contains(event, "] ssh ") {
		// Group by host
		parts := strings.SplitN(event, "ssh ", 2)
		if len(parts) == 2 {
			hostEnd := strings.Index(parts[1], ":")
			if hostEnd > 0 {
				return "ssh:" + parts[1][:hostEnd]
			}
			return "ssh"
		}
	}
	return ""
}

// extractToolEvents extracts meaningful events from assistant tool_use blocks.
func extractToolEvents(msg map[string]any, msgIdx int) []string {
	content, ok := msg["content"].([]any)
	if !ok {
		return nil
	}

	var events []string
	for _, block := range content {
		b, ok := block.(map[string]any)
		if !ok {
			continue
		}
		if b["type"] != "tool_use" {
			continue
		}

		name, _ := b["name"].(string)
		input, _ := b["input"].(map[string]any)
		if input == nil {
			continue
		}

		event := formatToolEvent(name, input, msgIdx)
		if event != "" {
			events = append(events, event)
		}
	}
	return events
}

// formatToolEvent creates a concise one-line description of a tool action.
func formatToolEvent(toolName string, input map[string]any, msgIdx int) string {
	switch toolName {
	case "Edit":
		fp, _ := input["file_path"].(string)
		return fmt.Sprintf("  [%d] Edit: %s", msgIdx, basePath(fp))

	case "Write":
		fp, _ := input["file_path"].(string)
		return fmt.Sprintf("  [%d] Write: %s", msgIdx, basePath(fp))

	case "Read":
		// Skip reads — too noisy, not actionable
		return ""

	case "Bash":
		cmd, _ := input["command"].(string)
		return formatBashEvent(cmd, msgIdx)

	case "Grep", "Glob":
		// Skip search operations — noisy
		return ""

	default:
		// MCP tools and others — include with short name
		if strings.HasPrefix(toolName, "mcp__yesmem__") {
			short := strings.TrimPrefix(toolName, "mcp__yesmem__")
			return fmt.Sprintf("  [%d] yesmem:%s", msgIdx, short)
		}
		if strings.HasPrefix(toolName, "mcp__") {
			return "" // skip other MCP tools
		}
		return fmt.Sprintf("  [%d] %s", msgIdx, toolName)
	}
}

// formatBashEvent extracts meaningful info from bash commands.
func formatBashEvent(cmd string, msgIdx int) string {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return ""
	}

	// Git commits — extract message (handles both simple -m and heredoc format)
	if strings.Contains(cmd, "git commit") {
		msg := extractGitCommitMessage(cmd)
		if msg != "" {
			if len(msg) > 100 {
				msg = msg[:100] + "..."
			}
			return fmt.Sprintf("  [%d] git commit: %s", msgIdx, msg)
		}
		return fmt.Sprintf("  [%d] git commit", msgIdx)
	}

	// Deployments
	if strings.Contains(cmd, "make deploy") || (strings.Contains(cmd, "scp ") && strings.Contains(cmd, "yesmem")) {
		return fmt.Sprintf("  [%d] deploy", msgIdx)
	}

	// SSH commands
	if strings.HasPrefix(cmd, "ssh ") {
		return formatSSHEvent(cmd, msgIdx)
	}

	// Build commands
	if strings.Contains(cmd, "make build") || strings.Contains(cmd, "go build") {
		return fmt.Sprintf("  [%d] build", msgIdx)
	}

	// Service management
	if strings.Contains(cmd, "systemctl") {
		return fmt.Sprintf("  [%d] %s", msgIdx, truncateCmd(cmd, 80))
	}

	// Git operations (non-commit)
	if strings.HasPrefix(cmd, "git ") {
		return fmt.Sprintf("  [%d] %s", msgIdx, truncateCmd(cmd, 80))
	}

	// Skip everything else (tests, cat, ls, etc.) — too noisy
	return ""
}

// extractGitCommitMessage extracts the commit message from various git commit formats:
// - git commit -m "message"
// - git commit -m "$(cat <<'EOF'\nmessage\nEOF\n)"
// - git commit -m 'message'
func extractGitCommitMessage(cmd string) string {
	// Heredoc format: cat <<'EOF'\n...\nEOF
	if strings.Contains(cmd, "<<") {
		// Find content between first newline after << and the EOF marker
		parts := strings.SplitN(cmd, "\n", 3)
		if len(parts) >= 3 {
			// parts[1] is the start of the message, parts[2] has the rest
			rest := parts[1] + "\n" + parts[2]
			// Find EOF marker
			for _, marker := range []string{"EOF", "COMMIT_MSG"} {
				if eofIdx := strings.Index(rest, "\n"+marker); eofIdx >= 0 {
					msg := strings.TrimSpace(rest[:eofIdx])
					// Take first line as summary
					if nlIdx := strings.Index(msg, "\n"); nlIdx > 0 {
						return strings.TrimSpace(msg[:nlIdx])
					}
					return msg
				}
			}
			// No EOF found, take first meaningful line
			firstLine := strings.TrimSpace(parts[1])
			if firstLine != "" && firstLine != "'EOF'" && firstLine != "EOF" {
				return firstLine
			}
		}
	}

	// Simple -m "message" format
	if idx := strings.Index(cmd, "-m "); idx >= 0 {
		rest := cmd[idx+3:]
		rest = strings.TrimSpace(rest)
		// Strip outer quotes
		if len(rest) > 1 {
			if rest[0] == '"' && strings.Contains(rest[1:], "\"") {
				end := strings.Index(rest[1:], "\"")
				return rest[1 : end+1]
			}
			if rest[0] == '\'' && strings.Contains(rest[1:], "'") {
				end := strings.Index(rest[1:], "'")
				return rest[1 : end+1]
			}
		}
		// No quotes — take until end of line or next flag
		if nlIdx := strings.IndexAny(rest, "\n"); nlIdx > 0 {
			return strings.TrimSpace(rest[:nlIdx])
		}
		return strings.TrimSpace(rest)
	}

	return ""
}

// formatSSHEvent formats an SSH command concisely.
func formatSSHEvent(cmd string, msgIdx int) string {
	// Extract host from "ssh user@host ..."
	parts := strings.Fields(cmd)
	host := "remote"
	if len(parts) >= 2 {
		host = parts[1]
		if at := strings.LastIndex(host, "@"); at >= 0 {
			host = host[at+1:]
		}
	}

	// Extract remote command (after the host, usually in quotes)
	if qIdx := strings.Index(cmd, "\""); qIdx >= 0 {
		remoteCmd := cmd[qIdx+1:]
		if endQ := strings.LastIndex(remoteCmd, "\""); endQ > 0 {
			remoteCmd = remoteCmd[:endQ]
		}
		if len(remoteCmd) > 60 {
			remoteCmd = remoteCmd[:60] + "..."
		}
		return fmt.Sprintf("  [%d] ssh %s: %s", msgIdx, host, remoteCmd)
	}

	return fmt.Sprintf("  [%d] ssh %s", msgIdx, host)
}

// extractTextFromMessage gets the text content from a message, handling both
// string content and structured content arrays.
func extractTextFromMessage(msg map[string]any) string {
	switch c := msg["content"].(type) {
	case string:
		return c
	case []any:
		for _, block := range c {
			if b, ok := block.(map[string]any); ok {
				if b["type"] == "text" {
					if t, ok := b["text"].(string); ok {
						return t
					}
				}
			}
		}
	}
	return ""
}

// basePath returns the last 2 path components for readability.
func basePath(fp string) string {
	if fp == "" {
		return "?"
	}
	parts := strings.Split(fp, "/")
	if len(parts) <= 2 {
		return fp
	}
	return strings.Join(parts[len(parts)-2:], "/")
}

// truncateCmd shortens a command string.
func truncateCmd(cmd string, maxLen int) string {
	cmd = strings.TrimSpace(cmd)
	cmd = strings.ReplaceAll(cmd, "\n", " ")
	if len(cmd) > maxLen {
		return cmd[:maxLen] + "..."
	}
	return cmd
}

// --- Timestamp parsing ---

var timestampRe = regexp.MustCompile(`\[(\d{1,2}:\d{2}:\d{2})\]`)
var dateRe = regexp.MustCompile(`\[(\d{4}-\d{2}-\d{2})\s`)

// extractTimestamp parses [HH:MM:SS] and optionally [YYYY-MM-DD HH:MM:SS] from message text.
// Returns time string "HH:MM" and date string "YYYY-MM-DD" (empty if not found).
func extractTimestamp(msg map[string]any) (timeStr, dateStr string) {
	text := extractTextFromMessage(msg)
	if text == "" {
		return "", ""
	}
	if m := timestampRe.FindStringSubmatch(text); len(m) > 1 {
		// Return HH:MM (drop seconds for compactness)
		parts := strings.SplitN(m[1], ":", 3)
		if len(parts) >= 2 {
			timeStr = parts[0] + ":" + parts[1]
		}
	}
	if m := dateRe.FindStringSubmatch(text); len(m) > 1 {
		dateStr = m[1]
	}
	return
}

// --- Git commit extraction ---

// GitCommit represents a commit found in collapsed messages.
type GitCommit struct {
	Hash    string // short hash (e.g. "15f3db1")
	Message string // first line of commit message
	MsgIdx  int    // message index
	Time    string // HH:MM if available
	Date    string // YYYY-MM-DD if available
}

var commitHashRe = regexp.MustCompile(`\[(?:main|master|HEAD|feature/[^\]]+)\s+([0-9a-f]{7,12})\]`)

// extractGitCommits finds git commits in collapsed messages by matching
// Bash tool_use (git commit) with the next tool_result containing the commit hash.
func extractGitCommits(messages []any, start, end int) []GitCommit {
	var commits []GitCommit

	for i := start; i <= end && i < len(messages); i++ {
		msg, ok := messages[i].(map[string]any)
		if !ok {
			continue
		}
		role, _ := msg["role"].(string)

		if role == "assistant" {
			content, ok := msg["content"].([]any)
			if !ok {
				continue
			}
			for _, block := range content {
				b, ok := block.(map[string]any)
				if !ok || b["type"] != "tool_use" || b["name"] != "Bash" {
					continue
				}
				input, _ := b["input"].(map[string]any)
				if input == nil {
					continue
				}
				cmd, _ := input["command"].(string)
				if !strings.Contains(cmd, "git commit") {
					continue
				}

				commitMsg := extractGitCommitMessage(cmd)
				toolUseID, _ := b["id"].(string)

				// Find the matching tool_result to get the commit hash
				hash := findCommitHash(messages, i+1, end, toolUseID)

				// Get timestamp from surrounding user messages
				ts, date := findNearestTimestamp(messages, i, start)

				commits = append(commits, GitCommit{
					Hash:    hash,
					Message: commitMsg,
					MsgIdx:  i,
					Time:    ts,
					Date:    date,
				})
			}
		}
	}
	return commits
}

// findCommitHash looks for a tool_result matching the tool_use_id and extracts
// the commit hash from output like "[main 15f3db1] fix: message"
func findCommitHash(messages []any, start, end int, toolUseID string) string {
	if toolUseID == "" {
		return ""
	}
	for i := start; i <= end && i < len(messages); i++ {
		msg, ok := messages[i].(map[string]any)
		if !ok {
			continue
		}
		content, ok := msg["content"].([]any)
		if !ok {
			continue
		}
		for _, block := range content {
			b, ok := block.(map[string]any)
			if !ok || b["type"] != "tool_result" {
				continue
			}
			if id, _ := b["tool_use_id"].(string); id != toolUseID {
				continue
			}
			// Extract commit hash from result text
			resultText := ""
			switch c := b["content"].(type) {
			case string:
				resultText = c
			case []any:
				for _, rb := range c {
					if rbb, ok := rb.(map[string]any); ok {
						if t, ok := rbb["text"].(string); ok {
							resultText = t
							break
						}
					}
				}
			}
			if m := commitHashRe.FindStringSubmatch(resultText); len(m) > 1 {
				return m[1]
			}
			return ""
		}
	}
	return ""
}

// findNearestTimestamp looks backwards from msgIdx to find the nearest user message with a timestamp.
func findNearestTimestamp(messages []any, msgIdx, start int) (timeStr, dateStr string) {
	for i := msgIdx; i >= start; i-- {
		msg, ok := messages[i].(map[string]any)
		if !ok {
			continue
		}
		if role, _ := msg["role"].(string); role != "user" {
			continue
		}
		ts, date := extractTimestamp(msg)
		if ts != "" {
			return ts, date
		}
	}
	return "", ""
}

// --- Session flavor data for archive block ---

// ArchiveSessionFlavor represents a session summary for the archive block.
type ArchiveSessionFlavor struct {
	Flavor    string
	CreatedAt string // RFC3339
	SessionID string
}

// injectMetamemoryBlock appends a metamemory text block to the last user message.
// Used in the compress-only path when no collapse happens.
func injectMetamemoryBlock(messages []any, text string) {
	// Find last user message
	for i := len(messages) - 1; i >= 0; i-- {
		msg, ok := messages[i].(map[string]any)
		if !ok || msg["role"] != "user" {
			continue
		}
		content, ok := msg["content"].([]any)
		if !ok {
			continue
		}
		// Append as text block
		content = append(content, map[string]any{
			"type": "text",
			"text": text,
		})
		msg["content"] = content
		return
	}
}
