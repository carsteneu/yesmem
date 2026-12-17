package proxy

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// Sweep parameters mirror runStubCycle (proxy_stub.go:64-73): tokenFloor =
// 80% of the effective threshold, contentBudget = floor - overhead at
// estimate factor 1.0 (collapseContentBudget). F is the effective lower
// sawtooth target from the plan (#137223: archive <= 10% of F).
const (
	archivStubThreshold = 40000
	archivFloor         = archivStubThreshold * 80 / 100 // F
	archivKeepRecent    = 10
)

// archivBytesPerToken is the estimator used ONLY for this synthetic sweep.
// It is a documented stand-in for the production tokenizer (bytes/4) so the
// fixture is self-contained and identical across runs; the percentages and
// the archive/F ratio are what the A5 acceptance reads, not absolute truths.
func archivBytesPerToken(s string) int {
	return len(s) / 4
}

func archivEstimate(s string) int {
	return archivBytesPerToken(s)
}

// archivMessageTokens estimates one message exactly as CalcCollapseCutoff
// does (perMessageOverhead included).
func archivMessageTokens(msg any) int {
	m, ok := msg.(map[string]any)
	if !ok {
		return perMessageOverhead
	}
	return estimateMessageContentTokens(m, archivEstimate)
}

func archivTotalTokens(msgs []any) int {
	total := 0
	for _, m := range msgs {
		total += archivMessageTokens(m)
	}
	return total
}

func archivJSONBytes(msgs []any) int {
	data, err := json.Marshal(msgs)
	if err != nil {
		return -1
	}
	return len(data)
}

// archivProse is deterministic filler prose: a fixed word list repeated to a
// length derived from the index, so messages scale without huge allocations
// and identical indices always produce identical text.
var archivWords = []string{
	"collapse", "budget", "archive", "history", "thread", "marker",
	"prose", "sawtooth", "turn", "payload", "cutoff", "region",
}

func archivProse(seed string, words int) string {
	var sb strings.Builder
	sb.Grow(words * 8)
	for i := 0; i < words; i++ {
		if i > 0 {
			sb.WriteByte(' ')
		}
		sb.WriteString(archivWords[(i+len(seed))%len(archivWords)])
	}
	return sb.String()
}

// archivMsgN is the zero-padded message counter used in markers.
func archivN(i int) string {
	return fmt.Sprintf("%06d", i)
}

// archivBuildHistory builds a synthetic Anthropic-shape history with exactly
// n messages. Layout: [0] original task (marker ORIGINAL_TASK), then
// repeating blocks of user prose / assistant tool pair (Edit on a rotating
// file) / user prose, ending with an identical tail: latest assignment
// (marker LATEST_TASK), a correction (marker CORRECTION), then 15 closed
// Read pairs (markers TAIL_READ_01..15). The tail is byte-identical for
// every total length; only the middle filler differs. Every assistant
// message carries exactly one tool_use and the following user message is
// its matching tool_result, so pairs are always closed.
func archivBuildHistory(n int) []any {
	if n < 40 {
		n = 40
	}
	const tailLen = 32 // LATEST_TASK + CORRECTION + 15x(Read pair) = 2 + 15*2
	midEnd := n - tailLen

	msgs := make([]any, 0, n)

	addToolPair := func(toolName, argKey, argVal, resultText, marker string) {
		// ID derives from the current position, not a running counter, so
		// the same index yields the same ID in every total length.
		toolID := fmt.Sprintf("toolu_archiv_%s_%06d", marker, len(msgs))
		msgs = append(msgs, map[string]any{
			"role": "assistant",
			"content": []any{
				map[string]any{"type": "tool_use", "id": toolID, "name": toolName,
					"input": map[string]any{argKey: argVal}},
			},
		})
		msgs = append(msgs, map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": toolID, "content": resultText},
			},
		})
	}
	addUserProse := func(i int) {
		// Deterministic length in [8, 40] words, scales with the run without
		// allocating huge strings (max ~320 bytes per message).
		words := 8 + (i*7)%33
		msgs = append(msgs, map[string]any{
			"role":    "user",
			"content": fmt.Sprintf("[SYN-USER-%s] %s", archivN(i), archivProse(archivN(i), words)),
		})
	}

	// [0] original task turn — the opening the plan protects verbatim.
	msgs = append(msgs, map[string]any{
		"role":    "user",
		"content": "[SYN-ORIGINAL_TASK-000000] " + archivProse("orig", 24),
	})

	// Fill the middle until exactly midEnd messages exist. Count messages,
	// not iterations: a tool pair adds two. Pairs are only added when both
	// halves fit, so every tool_use stays closed.
	for len(msgs) < midEnd {
		i := len(msgs)
		if i%3 == 2 && len(msgs)+2 <= midEnd {
			file := fmt.Sprintf("/synthetic/pkg/file_%03d.go", i%24)
			addToolPair("Edit", "file_path", file,
				fmt.Sprintf("[SYN-EDITRES-%s] edited %s", archivN(i), file),
				"mid")
		} else {
			addUserProse(i)
		}
	}

	addToolPairID := func(toolID, toolName, argKey, argVal, resultText string) {
		msgs = append(msgs, map[string]any{
			"role": "assistant",
			"content": []any{
				map[string]any{"type": "tool_use", "id": toolID, "name": toolName,
					"input": map[string]any{argKey: argVal}},
			},
		})
		msgs = append(msgs, map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": toolID, "content": resultText},
			},
		})
	}

	// Identical tail: latest assignment, a correction, 15 closed Read pairs.
	// Tool IDs are constant per read slot so the tail is byte-identical for
	// every total length (only the middle filler differs).
	msgs = append(msgs, map[string]any{
		"role":    "user",
		"content": "[SYN-LATEST_TASK-TAIL] " + archivProse("latest", 20),
	})
	msgs = append(msgs, map[string]any{
		"role":    "user",
		"content": "[SYN-CORRECTION-TAIL] " + archivProse("correction", 16),
	})
	for r := 1; r <= 15; r++ {
		file := fmt.Sprintf("/synthetic/pkg/file_%03d.go", (r*7)%24)
		marker := fmt.Sprintf("TAIL_READ_%02d", r)
		addToolPairID(fmt.Sprintf("toolu_archiv_%s", marker), "Read", "file_path", file,
			fmt.Sprintf("[SYN-%s] contents of %s %s", marker, file, archivProse(marker, 20)))
	}
	// Safety: the builder is deterministic; this documents the contract.
	// n here is the CLAMPED value (n<40 already raised to 40 above), so small
	// inputs clamp instead of panicking against the original argument.
	if len(msgs) != n {
		panic(fmt.Sprintf("archivBuildHistory produced %d messages, want %d (clamped)", len(msgs), n))
	}
	return msgs
}

func archivTextBlocks(msg any) []string {
	m := msg.(map[string]any)
	if text, ok := m["content"].(string); ok {
		return []string{text}
	}
	var texts []string
	blocks, _ := m["content"].([]any)
	for _, block := range blocks {
		b, _ := block.(map[string]any)
		if text, ok := b["text"].(string); ok && b["type"] == "text" {
			texts = append(texts, text)
		}
	}
	return texts
}

func archivCollapse(msgs []any, flavors []ArchiveSessionFlavor) (result []any, cutoff int, archiveText string) {
	cutoff = CalcCollapseCutoff(msgs, archivKeepRecent, archivFloor, archivEstimate)
	if cutoff < 0 {
		return msgs, -1, ""
	}
	result = CollapseOldMessagesBudgeted(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, flavors, archivEstimate, archivFloor, "synthetic-thread")
	// Rendering can shift the cut and place the archive inside the last entry message.
	for i, msg := range result {
		for _, text := range archivTextBlocks(msg) {
			if strings.Contains(text, "[Archiv:") {
				return result, len(msgs) - (len(result) - i - 1), text
			}
		}
	}
	return result, -1, ""
}

// archivMetrics holds one measured row of the sweep.
type archivMetrics struct {
	N              int
	FlavorVariant  string
	Cutoff         int
	RawTokens      int // history tokens before collapse (incl. per-msg frame)
	FinalTokens    int // collapsed payload estimate (incl. frame)
	FinalJSONBytes int
	OpeningTokens  int
	ArchiveTokens  int
	TailTokens     int
	ArchiveShareF  float64
	// Archive breakdown (tokens, read from the rendered archive text):
	ArchHeader   int // "[Archiv: Messages ...]" header line
	ArchStats    int // "Tools:/Files:" counters
	ArchFlavors  int // "Sessions:" section (flavor prose)
	ArchTimeline int // "Timeline:" fallback (only when no flavors)
	ArchCommits  int // "Commits:" plus learnings sections (diagnostic only)
	ReadsToNext  int // OBSERVED: read pairs appended to the COLLAPSED payload until the next cutoff fires; -1 = cap (200) reached without firing
	ReadsRecomp  int
}

func archivMeasure(n int, flavorVariant string, flavors []ArchiveSessionFlavor) archivMetrics {
	msgs := archivBuildHistory(n)
	result, cutoff, archiveText := archivCollapse(msgs, flavors)

	m := archivMetrics{N: n, FlavorVariant: flavorVariant, Cutoff: cutoff}
	m.RawTokens = archivTotalTokens(msgs)
	m.FinalTokens = archivTotalTokens(result)
	m.FinalJSONBytes = archivJSONBytes(result)
	tailStart := 1
	if cutoff > 0 {
		tailStart = len(result) - (len(msgs) - cutoff)
		m.ArchiveTokens = archivEstimate(archiveText)
		m.ArchiveShareF = float64(m.ArchiveTokens) / float64(archivFloor)
	}
	m.OpeningTokens = archivTotalTokens(result[:tailStart]) - m.ArchiveTokens
	m.TailTokens = archivTotalTokens(result[tailStart:])
	// Breakdown read from the rendered archive text (header line plus the
	// named sections), so the row shows WHY the archive is large.
	m.ArchHeader, m.ArchStats, m.ArchFlavors, m.ArchTimeline, m.ArchCommits =
		archivArchiveBreakdown(archiveText)

	trigger := NewSawtoothTrigger(time.Hour, archivStubThreshold, archivFloor)
	trigger.UpdateAfterResponse("synthetic-thread", m.FinalTokens, len(result), cutoff > 0)
	m.ReadsToNext = -1
	extended := append([]any(nil), result...)
	tailPairTokens := 0
	for r := 0; r < 200; r++ {
		toolID := fmt.Sprintf("toolu_archiv_probe_%06d", r)
		file := fmt.Sprintf("/synthetic/pkg/file_%03d.go", (r*7)%24)
		pair := []any{
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": toolID, "name": "Read",
					"input": map[string]any{"file_path": file}},
			}},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": toolID,
					"content": fmt.Sprintf("[SYN-PROBE_READ_%02d] %s", r, archivProse("probe", 20))},
			}},
		}
		if r == 0 {
			tailPairTokens = archivMessageTokens(pair[0]) + archivMessageTokens(pair[1])
		}
		extended = append(extended, pair...)
		if trigger.ShouldTrigger("synthetic-thread", archivTotalTokens(extended), archivStubThreshold) != TriggerNone {
			m.ReadsToNext = r + 1
			break
		}
	}
	if tailPairTokens > 0 && m.FinalTokens >= 0 {
		m.ReadsRecomp = max(0, archivStubThreshold-m.FinalTokens)/tailPairTokens + 1
	}
	return m
}

// archivArchiveBreakdown splits the rendered archive text into its named
// sections (header line plus Sessions:/Timeline:/Commits:/learnings) and
// estimates each in tokens with the sweep estimator, so the printed row
// shows WHY the archive is large instead of one opaque total. NOTE: this
// diagnostic keys on buildArchiveBlock's literal section headers; if Part A
// changes the archive format, unmatched lines fall into the previous
// bucket and the Arch* columns mislead (the acceptance ratio ArchiveShareF
// does not depend on this breakdown).
func archivArchiveBreakdown(archiveText string) (header, stats, flavors, timeline, commits int) {
	if archiveText == "" {
		return 0, 0, 0, 0, 0
	}
	section := "header"
	for _, line := range strings.Split(archiveText, "\n") {
		switch {
		case strings.HasPrefix(line, "[Archiv:"):
			section = "header"
		case strings.HasPrefix(line, "Tools:"), strings.HasPrefix(line, "Files:"):
			section = "stats"
		case strings.HasPrefix(line, "Sessions:"):
			section = "flavors"
		case strings.HasPrefix(line, "Timeline:"):
			section = "timeline"
		case strings.HasPrefix(line, "Commits:"):
			section = "commits"
		case strings.HasPrefix(line, "Wendepunkte:"), strings.HasPrefix(line, "Gotchas:"),
			strings.HasPrefix(line, "Offen:"):
			section = "learnings"
		}
		toks := archivEstimate(line)
		switch section {
		case "header":
			header += toks
		case "stats":
			stats += toks
		case "flavors":
			flavors += toks
		case "timeline":
			timeline += toks
		case "commits":
			commits += toks
		case "learnings":
			commits += toks // learnings bucket folded into commits column (diagnostic only)
		}
	}
	return header, stats, flavors, timeline, commits
}

func archivFormatRow(m archivMetrics) string {
	// Readable archive line: the archive block is broken down so the
	// orchestrator can see WHY it grows (flavors vs. fallback timeline)
	// instead of one opaque token total. Breakdown fields are populated in
	// archivMeasure from the rendered archive text.
	return fmt.Sprintf("n=%-6d flavors=%-8s cutoff=%-7d raw=%-8d final=%-8d jsonB=%-9d opening=%-6d archive=%-7d (%.4f of F) [header=%d stats=%d flavors=%d timeline=%d commits=%d] tail=%-8d readsToNext(obs)=%d readsRecomp=%d",
		m.N, m.FlavorVariant, m.Cutoff, m.RawTokens, m.FinalTokens, m.FinalJSONBytes,
		m.OpeningTokens, m.ArchiveTokens, m.ArchiveShareF,
		m.ArchHeader, m.ArchStats, m.ArchFlavors, m.ArchTimeline, m.ArchCommits,
		m.TailTokens, m.ReadsToNext, m.ReadsRecomp)
}

// archivSyntheticFlavors returns five deterministic session flavors in the
// shape runStubCycle injects. Each flavor is ~300 words of prose so the
// variant actually stresses the archive budget: on the base the flavors are
// rendered in full with no cap. Measured on c2856a18 the 5x300-word variant
// lands at 0.0895-0.0896 of F — just UNDER the 10% plan cap, so the A5 RED
// on base comes from the blanked opening, not from archive overshoot. A
// production-scale flavor load (hundreds of flavors) would exceed the cap;
// that scaling is the finding the post-integration run must check with
// realistic flavor counts from the orchestrator's own fixture.
func archivSyntheticFlavors() []ArchiveSessionFlavor {
	flavors := make([]ArchiveSessionFlavor, 0, 5)
	for i := 0; i < 5; i++ {
		flavors = append(flavors, ArchiveSessionFlavor{
			Flavor:    fmt.Sprintf("[SYN-FLAVOR-%d] %s", i, archivProse(fmt.Sprintf("flavor%d", i), 300)),
			CreatedAt: fmt.Sprintf("2026-12-%02dT10:%02d:00Z", i+1, i*7),
			SessionID: "synthetic-thread",
		})
	}
	return flavors
}

// archivToolPairsClosed reports whether every tool pair is closed adjacently:
// each tool_use is answered by a tool_result with the same id in the
// immediately following message, no orphan tool_result (result without a
// preceding use), no duplicate use, and no id left pending at the end.
func archivToolPairsClosed(msgs []any) bool {
	seenUse := map[string]bool{}
	seenResult := map[string]bool{}
	for i := 0; i < len(msgs); i++ {
		msg, ok := msgs[i].(map[string]any)
		if !ok {
			continue
		}
		blocks, _ := msg["content"].([]any)
		for _, b := range blocks {
			bm, ok := b.(map[string]any)
			if !ok {
				continue
			}
			switch bm["type"] {
			case "tool_use":
				id, _ := bm["id"].(string)
				if id == "" || seenUse[id] {
					return false // duplicate or missing id
				}
				seenUse[id] = true
				// Adjacency: the next message must answer this use.
				if i+1 >= len(msgs) {
					return false
				}
				next, ok := msgs[i+1].(map[string]any)
				if !ok {
					return false
				}
				nextBlocks, _ := next["content"].([]any)
				found := false
				for _, nb := range nextBlocks {
					nbMap, ok := nb.(map[string]any)
					if !ok {
						continue
					}
					if nbMap["type"] == "tool_result" {
						if rid, _ := nbMap["tool_use_id"].(string); rid == id {
							found = true
						}
					}
				}
				if !found {
					return false
				}
			case "tool_result":
				id, _ := bm["tool_use_id"].(string)
				if id == "" || seenResult[id] {
					return false // duplicate result
				}
				seenResult[id] = true
				if !seenUse[id] {
					return false // orphan result without a preceding use
				}
			}
		}
	}
	// Every use must have exactly one result (adjacency already checked
	// forward; this catches a use whose result was counted elsewhere).
	for id := range seenUse {
		if !seenResult[id] {
			return false
		}
	}
	return true
}

// archivMessageText renders a message's visible text for marker checks.
func archivMessageText(msg any) string {
	m, ok := msg.(map[string]any)
	if !ok {
		return ""
	}
	switch c := m["content"].(type) {
	case string:
		return c
	case []any:
		var sb strings.Builder
		for _, b := range c {
			bm, ok := b.(map[string]any)
			if !ok {
				continue
			}
			if t, ok := bm["text"].(string); ok {
				sb.WriteString(t)
			}
			if inner, ok := bm["content"].(string); ok {
				sb.WriteString(inner)
			}
		}
		return sb.String()
	}
	return ""
}

// TestArchiv137214LangFixtureIntegrity is the small representative
// regression: it always runs and asserts fixture invariants only (closed
// pairs, exact sizes, identical tail, markers) — never measured Istwerte.
func TestArchiv137214LangFixtureIntegrity(t *testing.T) {
	sizes := []int{500, 5000}
	histories := make(map[int][]any, len(sizes))
	for _, n := range sizes {
		msgs := archivBuildHistory(n)
		if len(msgs) != n {
			t.Fatalf("n=%d: built %d messages", n, len(msgs))
		}
		if !archivToolPairsClosed(msgs) {
			t.Errorf("n=%d: unclosed tool pairs in fixture", n)
		}
		if txt := archivMessageText(msgs[0]); !strings.Contains(txt, "SYN-ORIGINAL_TASK-000000") {
			t.Errorf("n=%d: opening marker missing in msg[0]: %q", n, txt)
		}
		histories[n] = msgs
	}

	// The tail (latest task, correction, 15 reads) must be byte-identical
	// across sizes: compare the last 32 messages (2 task + 15 pairs).
	const tailLen = 32
	a, b := histories[500], histories[5000]
	ja, _ := json.Marshal(a[len(a)-tailLen:])
	jb, _ := json.Marshal(b[len(b)-tailLen:])
	if string(ja) != string(jb) {
		t.Errorf("tail differs between n=500 and n=5000 (JSON %d vs %d bytes)", len(ja), len(jb))
	}
	// All 15 tail-read markers present in both.
	for r := 1; r <= 15; r++ {
		marker := fmt.Sprintf("SYN-TAIL_READ_%02d", r)
		found := false
		for _, m := range b[len(b)-tailLen:] {
			if strings.Contains(archivMessageText(m), marker) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("tail read marker %s not found", marker)
		}
	}
}

// TestArchiv137214LangCollapseInvariants always runs and asserts only
// structural invariances of the production collapse on the fixture (no
// hard-coded defective Istwerte): archive marker present, kept window
// byte-identical, tool pairs still closed, opening slot present.
func TestArchiv137214LangCollapseInvariants(t *testing.T) {
	msgs := archivBuildHistory(5000)
	result, cutoff, archiveText := archivCollapse(msgs, nil)
	if cutoff <= 0 {
		t.Fatalf("expected a collapse cutoff > 0 for n=5000, got %d", cutoff)
	}
	if !strings.Contains(archiveText, "[Archiv:") {
		t.Fatalf("archive marker missing, got %q", archiveText[:min(len(archiveText), 80)])
	}
	if !strings.Contains(archiveText, "get_compacted_stubs") {
		t.Errorf("archive retrieval hint missing")
	}
	if blocks := archivTextBlocks(result[0]); len(blocks) == 0 || blocks[0] != archivMessageText(msgs[0]) {
		t.Fatal("original task changed")
	}
	// Kept window preserved verbatim (CalcCollapseCutoff walks backwards and
	// only re-aligns to tool pairs; CollapseOldMessages copies the tail as-is).
	for i := cutoff; i < len(msgs); i++ {
		want, _ := json.Marshal(msgs[i])
		got, _ := json.Marshal(result[len(result)-(len(msgs)-i)])
		if string(want) != string(got) {
			t.Fatalf("kept message %d changed by collapse", i)
		}
	}
	if !archivToolPairsClosed(result) {
		t.Errorf("tool pairs not closed after collapse (cutoff=%d)", cutoff)
	}
	// Latest task + correction survive in the kept window at this size.
	tailText := archivMessageText(result[len(result)-32]) + archivMessageText(result[len(result)-31])
	if !strings.Contains(tailText, "SYN-LATEST_TASK-TAIL") || !strings.Contains(tailText, "SYN-CORRECTION-TAIL") {
		t.Errorf("latest task/correction not in kept tail")
	}
}

// TestArchiv137214LangA5Sweep is the env-gated A5 acceptance probe. It runs
// only with YESMEM_ARCHIV137214_A5=1, so ordinary go test stays fast. It
// asserts the plan criteria (archiv-137214-plan): archive <= 10% of F, the
// original task preserved verbatim in the opening, tool pairs closed. On
// the c2856a18 base this probe FAILS by design (opening blanked to "-",
// archive unbounded) — that failure is the unadorned before-measurement the
// orchestrator diffs against the post-integration run. No Istwerte are
// hard-coded as expectations; every row is printed.
func TestArchiv137214LangA5Sweep(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: A5 sweep is opt-in (YESMEM_ARCHIV137214_A5=1 or -benchtime=1x benchmark)")
	}
	if os.Getenv("YESMEM_ARCHIV137214_A5") != "1" {
		t.Skip("set YESMEM_ARCHIV137214_A5=1 to run the A5 sweep (see BenchmarkArchiv137214LangSweep)")
	}
	sizes := []int{500, 5000, 10000, 50000}
	variants := []struct {
		name    string
		flavors []ArchiveSessionFlavor
	}{
		{"none", nil},
		{"synth5", archivSyntheticFlavors()},
	}
	for _, n := range sizes {
		for _, v := range variants {
			m := archivMeasure(n, v.name, v.flavors)
			t.Log(archivFormatRow(m))

			msgs := archivBuildHistory(n)
			result, _, _ := archivCollapse(msgs, v.flavors)
			if len(result) < 1 {
				t.Fatalf("n=%d %s: empty result", n, v.name)
			}
			opening := archivTextBlocks(result[0])
			if len(opening) == 0 || opening[0] != "[SYN-ORIGINAL_TASK-000000] "+archivProse("orig", 24) {
				t.Errorf("n=%d %s: original task changed", n, v.name)
			}
			if m.FinalTokens > archivFloor || (n >= 5000 && (m.Cutoff <= 0 || m.ArchiveTokens == 0)) {
				t.Errorf("invalid collapse: %s", archivFormatRow(m))
			}
			if m.ReadsRecomp <= 200 && m.ReadsToNext != m.ReadsRecomp {
				t.Errorf("trigger mismatch: %s", archivFormatRow(m))
			}
			if m.ArchiveShareF > 0.10 {
				t.Errorf("n=%d %s: archive %.4f of F exceeds plan cap 0.10 (archive=%d, F=%d)",
					n, v.name, m.ArchiveShareF, m.ArchiveTokens, archivFloor)
			}
			if !archivToolPairsClosed(result) {
				t.Errorf("n=%d %s: tool pairs open after collapse", n, v.name)
			}
			// Guideline (reported only, not asserted): tail >= 65% of F when
			// the history is long enough to fill it. The plan's hard
			// acceptance criteria above are the 10%-of-F archive cap and the
			// verbatim opening; a post-integration tail below 65% is a
			// number for the orchestrator to judge, not an automatic RED.
			// n=500 is below the fill level by construction, so only n>=5000
			// is reported.
			if n >= 5000 && archivFloor > 0 {
				share := float64(m.TailTokens) / float64(archivFloor)
				t.Logf("n=%d %s: tail share of F = %.4f (guideline >= 0.65, reported only)", n, v.name, share)
			}
		}
	}
}

// BenchmarkArchiv137214LangSweep is the explicit size sweep with
// -benchtime=1x: fixture construction happens outside the timer, then one
// collapse + measure runs inside (reported allocs included). CONTRACT: the
// same msgs slice is reused across iterations, which relies on
// CollapseOldMessages NOT mutating its input (it builds a fresh result;
// blankFirstMessage copies the first map). If a future integration stubs in
// place, this benchmark must rebuild the fixture per iteration or the
// pre/post comparison compounds silently. Run:
//
//	go test -run '^$' -bench 'BenchmarkArchiv137214LangSweep' -benchtime=1x ./internal/proxy/
func BenchmarkArchiv137214LangSweep(b *testing.B) {
	sizes := []int{500, 5000, 10000, 50000}
	for _, n := range sizes {
		msgs := archivBuildHistory(n) // outside the timer
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				archivCollapse(msgs, nil)
			}
		})
	}
}
