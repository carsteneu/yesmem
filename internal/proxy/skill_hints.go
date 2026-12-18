package proxy

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Skill hint markers for injection/stripping
const (
	SkillHintStartMarker = "[skill-hint]"
	SkillHintEndMarker   = "[/skill-hint]"
	SkillEvalStartMarker = "[skill-eval]"
	SkillEvalEndMarker   = "[/skill-eval]"
)

var skillHintPattern = regexp.MustCompile(`(?s)\n?\[skill-hint\].*?\[/skill-hint\]`)
var skillEvalPattern = regexp.MustCompile(`(?s)\n?\[skill-eval\].*?\[/skill-eval\]`)

// skillHintTracker tracks which skills are active per thread.
//
// The thread id comes from a client header and is not validated, so the map is
// bounded: every entry would otherwise live for the process lifetime, one per
// invented id. Beyond the cap the least recently used thread loses its record,
// which costs it the post-collapse re-injection of its skill content — the same
// trade the decay tracker and the keepalive make.
//
// Per skill it also keeps the thread round of its last EXPLICIT
// activation, derived from the history position (user messages before
// the activation, tool-result rounds included). An identical
// retry/rescan derives the same position and therefore neither advances
// nor refreshes. The round clock is private to the tracker — it never
// reads or advances the decay clock.
type skillHintTracker struct {
	mu          sync.RWMutex
	active      map[string]map[string]bool // threadID → set of skill names
	lastUsed    map[string]time.Time
	turn        map[string]int            // threadID → user-message count last observed
	activatedAt map[string]map[string]int // threadID → skill → derived round of last explicit activation
}

// maxSkillThreads bounds the tracked threads (same order of magnitude as
// maxDecayTrackers and keepaliveMaxThreads).
const maxSkillThreads = 256

// skillActivationWindow bounds re-injection to activations from the last
// 100 distinct thread rounds (A3, #137214).
const skillActivationWindow = 100

// maxSkillBlocks caps the skills re-injected after a collapse.
const maxSkillBlocks = 3

func newSkillHintTracker() *skillHintTracker {
	return &skillHintTracker{
		active:      make(map[string]map[string]bool),
		lastUsed:    make(map[string]time.Time),
		turn:        make(map[string]int),
		activatedAt: make(map[string]map[string]int),
	}
}

func (t *skillHintTracker) markActive(threadID, skillName string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.active[threadID] == nil {
		t.active[threadID] = make(map[string]bool)
	}
	t.active[threadID][skillName] = true
	t.lastUsed[threadID] = time.Now()
	if t.activatedAt[threadID] == nil {
		t.activatedAt[threadID] = make(map[string]int)
	}
	if _, ok := t.activatedAt[threadID][skillName]; !ok {
		t.activatedAt[threadID][skillName] = t.turn[threadID]
	}
	if len(t.active) > maxSkillThreads {
		t.evictLocked()
	}
}

// touch stamps a thread as seen without changing its skill set. The eviction
// order has to follow usage, not first activation: markActive runs only for a
// skill the thread did not have yet, so a long-lived session would otherwise be
// the oldest entry and lose its skills first (YM-349).
func (t *skillHintTracker) touch(threadID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.active[threadID]; !ok {
		return
	}
	t.lastUsed[threadID] = time.Now()
}

// evictLocked drops the least recently used threads down to the cap. Caller
// holds the write lock; the thread being marked has just been stamped, so it is
// never the first to go.
func (t *skillHintTracker) evictLocked() {
	if len(t.active) <= maxSkillThreads {
		return
	}
	type entry struct {
		threadID string
		used     time.Time
	}
	entries := make([]entry, 0, len(t.active))
	for id := range t.active {
		entries = append(entries, entry{id, t.lastUsed[id]})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].used.Before(entries[j].used) })
	for _, e := range entries[:len(entries)-maxSkillThreads] {
		delete(t.active, e.threadID)
		delete(t.lastUsed, e.threadID)
		delete(t.turn, e.threadID)
		delete(t.activatedAt, e.threadID)
	}
}

func (t *skillHintTracker) isActive(threadID, skillName string) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.active[threadID][skillName]
}

func (t *skillHintTracker) activeSkills(threadID string) []string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	var names []string
	for name := range t.active[threadID] {
		names = append(names, name)
	}
	return names
}

// skillTurn returns the thread's current skill round (0 if never advanced).
func (t *skillHintTracker) skillTurn(threadID string) int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.turn[threadID]
}

// activationTurn returns the round of a skill's last explicit activation
// (0 if it was never stamped, e.g. tracked before this state existed).
func (t *skillHintTracker) activationTurn(threadID, skillName string) int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.activatedAt[threadID][skillName]
}

// selectionForThread returns the deterministic collapse selection: skills
// activated within the last skillActivationWindow rounds, newest first,
// name ascending on ties, capped at maxSkillBlocks. A stamp of 0 (legacy
// first-seen via markActive at round 0) ages out like any other stamp once
// the round passes the window.
func (t *skillHintTracker) selectionForThread(threadID string, turn int) []string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	type ranked struct {
		name string
		at   int
	}
	var cands []ranked
	for name := range t.active[threadID] {
		at := t.activatedAt[threadID][name]
		if turn-at >= skillActivationWindow {
			continue
		}
		cands = append(cands, ranked{name, at})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].at != cands[j].at {
			return cands[i].at > cands[j].at
		}
		return cands[i].name < cands[j].name
	})
	if len(cands) > maxSkillBlocks {
		cands = cands[:maxSkillBlocks]
	}
	names := make([]string, len(cands))
	for i, c := range cands {
		names[i] = c.name
	}
	return names
}

// observeDerived applies position-derived rounds to the tracker: every
// activation carries its history position (user messages before it), and
// the stored stamp is the LATEST derived round per skill. The thread
// round is the user-message count. An identical retry/rescan derives the
// same positions and therefore changes nothing — no id memory, nothing
// to prune, nothing resurrecting. Caller holds no lock.
func (t *skillHintTracker) observeDerived(threadID string, acts []skillActivation, userRounds int) {
	if len(acts) == 0 && userRounds == 0 {
		return
	}
	t.mu.Lock()
	if userRounds > t.turn[threadID] {
		t.turn[threadID] = userRounds
	}
	if len(acts) > 0 {
		if t.active[threadID] == nil {
			t.active[threadID] = make(map[string]bool)
		}
		if t.activatedAt[threadID] == nil {
			t.activatedAt[threadID] = make(map[string]int)
		}
		for _, a := range acts {
			t.active[threadID][a.Name] = true
			if a.Round > t.activatedAt[threadID][a.Name] {
				t.activatedAt[threadID][a.Name] = a.Round
			}
		}
		t.lastUsed[threadID] = time.Now()
	}
	over := len(t.active) > maxSkillThreads
	t.mu.Unlock()

	if over {
		t.mu.Lock()
		t.evictLocked()
		t.mu.Unlock()
	}
}

// stripSkillHints removes [skill-hint]...[/skill-hint] blocks from all messages
// except the last user message. This keeps old hints from wasting cache tokens.
func stripSkillHints(messages []any) []any {
	// Find last user message index
	lastUserIdx := -1
	for i := len(messages) - 1; i >= 0; i-- {
		msg, ok := messages[i].(map[string]any)
		if !ok {
			continue
		}
		if msg["role"] == "user" {
			lastUserIdx = i
			break
		}
	}

	result := make([]any, len(messages))
	for i, m := range messages {
		msg, ok := m.(map[string]any)
		if !ok || i == lastUserIdx {
			result[i] = m
			continue
		}
		if msg["role"] != "user" {
			result[i] = m
			continue
		}

		// Strip skill hints from older user messages
		switch c := msg["content"].(type) {
		case string:
			stripped := skillHintPattern.ReplaceAllString(c, "")
			if stripped != c {
				newMsg := make(map[string]any, len(msg))
				for k, v := range msg {
					newMsg[k] = v
				}
				newMsg["content"] = strings.TrimSpace(stripped)
				result[i] = newMsg
			} else {
				result[i] = m
			}
		case []any:
			changed := false
			newBlocks := make([]any, 0, len(c))
			for _, block := range c {
				b, ok := block.(map[string]any)
				if !ok {
					newBlocks = append(newBlocks, block)
					continue
				}
				text, _ := b["text"].(string)
				if b["type"] == "text" && strings.Contains(text, SkillHintStartMarker) {
					stripped := skillHintPattern.ReplaceAllString(text, "")
					stripped = strings.TrimSpace(stripped)
					if stripped == "" {
						changed = true
						continue // remove empty block entirely
					}
					newBlock := make(map[string]any, len(b))
					for k, v := range b {
						newBlock[k] = v
					}
					newBlock["text"] = stripped
					newBlocks = append(newBlocks, newBlock)
					changed = true
				} else {
					newBlocks = append(newBlocks, block)
				}
			}
			if changed {
				newMsg := make(map[string]any, len(msg))
				for k, v := range msg {
					newMsg[k] = v
				}
				newMsg["content"] = newBlocks
				result[i] = newMsg
			} else {
				result[i] = m
			}
		default:
			result[i] = m
		}
	}
	return result
}

// skillEvalBlock is the mandatory instruction that forces Claude to evaluate
// available skills and commands against the current task. The skill/command list
// itself comes from Claude Code's system prompt — this only provides the trigger.
// Cached as package-level var to avoid per-request allocation.
var skillEvalBlock = SkillEvalStartMarker + "\n" +
	"INSTRUCTION: MANDATORY SKILL ACTIVATION SEQUENCE (on user text input only — skip on tool_result turns)\n" +
	"Step 1 — EVALUATE: For each available skill and /command listed above, decide: does it apply to the current task? Output format: list YES items as [name] YES — [reason]. Combine all NO items on a single line.\n" +
	"Step 2 — ACTIVATE: IF any YES → Use Skill(name) or /command NOW, before proceeding.\n" +
	"Step 3 — PROCEED: Only after evaluation is complete.\n" +
	SkillEvalEndMarker

// buildSkillEvalBlock returns the cached skill evaluation instruction block.
var silentSkillEvalBlock = SkillEvalStartMarker + "\n" +
	"ATTENTION — SKILL CHECK: If this task matches any available skill or /command → use Skill tool NOW. Otherwise proceed directly." +
	SkillEvalEndMarker

func buildSkillEvalBlock(mode string) string {
	switch mode {
	case "true":
		return skillEvalBlock
	case "false":
		return ""
	default:
		return silentSkillEvalBlock
	}
}

// skillActivation is one explicit Skill tool call with its derived round:
// the number of user messages before it in the history (tool-result
// rounds included). The round comes from the position alone — an
// identical retry/rescan derives the same value, an explicit later
// activation a larger one. CallID is kept for diagnostics only; identity
// is the position, not the id.
type skillActivation struct {
	Name   string
	CallID string
	Round  int
}

// deriveSkillActivations is the single source for activation facts: every
// Skill call in history order (both wire shapes) with its derived round,
// plus the total round count (the thread's current round). A round is a
// user message OR a tool-role message — on the OpenAI wire tool results
// arrive as role "tool", on the Anthropic wire inside user messages;
// both age skills the same way.
func deriveSkillActivations(messages []any) ([]skillActivation, int) {
	var acts []skillActivation
	rounds := 0
	for _, m := range messages {
		msg, ok := m.(map[string]any)
		if !ok {
			continue
		}
		if msg["role"] == "user" || msg["role"] == "tool" {
			rounds++
			continue
		}
		if msg["role"] != "assistant" {
			continue
		}
		for _, a := range anthropicSkillCalls(msg["content"]) {
			a.Round = rounds
			acts = append(acts, a)
		}
		for _, a := range openAISkillCalls(msg["tool_calls"]) {
			a.Round = rounds
			acts = append(acts, a)
		}
	}
	return acts, rounds
}

// detectSkillActivations returns the activated skill names in order of
// first appearance, derived from deriveSkillActivations. Both wire
// shapes count (YM-349): the Anthropic tool_use block and the OpenAI
// tool_calls shape an opencode or codex session sends.
func detectSkillActivations(messages []any) []string {
	acts, _ := deriveSkillActivations(messages)
	return skillNamesFrom(acts)
}

// skillNamesFrom dedupes derived activations by name, first appearance wins.
func skillNamesFrom(acts []skillActivation) []string {
	seen := make(map[string]bool)
	var skills []string
	for _, a := range acts {
		if !seen[a.Name] {
			seen[a.Name] = true
			skills = append(skills, a.Name)
		}
	}
	return skills
}

// observeSkillRound is the single pre-collapse seam (A4 wires it before
// freeze/collapse on both provider paths; the ThreadIsSession guard and
// the identity/retry check stay with the caller). It applies the derived
// rounds to the tracker without any daemon RPC: the thread round becomes
// the user-message count, each skill's stamp the latest derived round.
// Calling it again with the same history changes nothing, and the late
// syncSkillActivations reuses the same derivation — no double counting.
func (s *Server) observeSkillRound(messages []any, threadID string) {
	if s.skillTracker == nil || threadID == "" {
		return
	}
	acts, rounds := deriveSkillActivations(messages)
	s.skillTracker.observeDerived(threadID, acts, rounds)
}

// anthropicSkillNames reads the skill names out of Anthropic content blocks.
func anthropicSkillNames(content any) []string {
	blocks, ok := content.([]any)
	if !ok {
		return nil
	}
	var names []string
	for _, block := range blocks {
		b, ok := block.(map[string]any)
		if !ok {
			continue
		}
		if b["type"] != "tool_use" || b["name"] != "Skill" {
			continue
		}
		input, ok := b["input"].(map[string]any)
		if !ok {
			continue
		}
		if skillName, _ := input["skill"].(string); skillName != "" {
			names = append(names, skillName)
		}
	}
	return names
}

// anthropicSkillCalls is anthropicSkillNames with the tool_use id kept.
func anthropicSkillCalls(content any) []skillActivation {
	blocks, ok := content.([]any)
	if !ok {
		return nil
	}
	var acts []skillActivation
	for _, block := range blocks {
		b, ok := block.(map[string]any)
		if !ok {
			continue
		}
		toolName, _ := b["name"].(string)
		if b["type"] != "tool_use" || !strings.EqualFold(toolName, "Skill") {
			continue
		}
		input, ok := b["input"].(map[string]any)
		if !ok {
			continue
		}
		// opencode spells the tool "skill" and its argument "name"; the
		// Anthropic shape uses "Skill" and "skill".
		skillName := ""
		for _, key := range []string{"skill", "name"} {
			if v, _ := input[key].(string); v != "" {
				skillName = v
				break
			}
		}
		if skillName == "" {
			continue
		}
		id, _ := b["id"].(string)
		acts = append(acts, skillActivation{Name: skillName, CallID: id})
	}
	return acts
}

// openAISkillNames reads the skill names out of OpenAI tool_calls entries. The
// arguments are a JSON string; a malformed one names no skill. The tool name
// matches case-insensitively because opencode spells it "skill".
func openAISkillNames(raw any) []string {
	calls, ok := raw.([]any)
	if !ok {
		return nil
	}
	var names []string
	for _, call := range calls {
		c, ok := call.(map[string]any)
		if !ok {
			continue
		}
		fn, ok := c["function"].(map[string]any)
		if !ok {
			continue
		}
		if toolName, _ := fn["name"].(string); !strings.EqualFold(toolName, "skill") {
			continue
		}
		args, _ := fn["arguments"].(string)
		var parsed map[string]any
		if args == "" || json.Unmarshal([]byte(args), &parsed) != nil {
			continue
		}
		// opencode names the field "name", the Anthropic-shaped call "skill".
		for _, key := range []string{"skill", "name"} {
			if skillName, _ := parsed[key].(string); skillName != "" {
				names = append(names, skillName)
				break
			}
		}
	}
	return names
}

// openAISkillCalls is openAISkillNames with the tool-call id kept.
func openAISkillCalls(raw any) []skillActivation {
	calls, ok := raw.([]any)
	if !ok {
		return nil
	}
	var acts []skillActivation
	for _, call := range calls {
		c, ok := call.(map[string]any)
		if !ok {
			continue
		}
		fn, ok := c["function"].(map[string]any)
		if !ok {
			continue
		}
		if toolName, _ := fn["name"].(string); !strings.EqualFold(toolName, "skill") {
			continue
		}
		args, _ := fn["arguments"].(string)
		var parsed map[string]any
		if args == "" || json.Unmarshal([]byte(args), &parsed) != nil {
			continue
		}
		skillName := ""
		for _, key := range []string{"skill", "name"} {
			if v, _ := parsed[key].(string); v != "" {
				skillName = v
				break
			}
		}
		if skillName == "" {
			continue
		}
		id, _ := c["id"].(string)
		acts = append(acts, skillActivation{Name: skillName, CallID: id})
	}
	return acts
}

// buildSkillInjectionBlock wraps skill content in markers for collapse protection.
func buildSkillInjectionBlock(name, content string) string {
	return fmt.Sprintf("[skill:%s]\n%s\n[/skill:%s]", name, content, name)
}

// syncSkillActivations scans messages for newly activated skills, marks them
// in the tracker, and loads their full content from the daemon for injection.
// The derived rounds are applied through observeSkillRound — the same
// derivation the pre-collapse observation uses — so a late sync never
// counts twice; only names that were not active for the thread before this
// sync are loaded and injected, a reactivation refreshes the derived stamp
// without re-injecting its content.
func (s *Server) syncSkillActivations(messages []any, project, threadID string) string {
	if threadID == "" || project == "" {
		return ""
	}

	acts, rounds := deriveSkillActivations(messages)
	detected := skillNamesFrom(acts)
	if len(detected) > 0 {
		// The thread is using its skills right now: keep it out of the eviction
		// order even when nothing new was activated.
		s.skillTracker.touch(threadID)
	}
	wasActive := make(map[string]bool, len(detected))
	for _, name := range detected {
		wasActive[name] = s.skillTracker.isActive(threadID, name)
	}
	s.skillTracker.observeDerived(threadID, acts, rounds)

	var newSkills []string
	for _, name := range detected {
		if !wasActive[name] {
			newSkills = append(newSkills, name)
		}
	}

	if len(newSkills) == 0 {
		return ""
	}

	// Load full content for newly activated skills
	var blocks []string
	for _, name := range newSkills {
		result, err := s.queryDaemon("get_skill_content", map[string]any{
			"name":    name,
			"project": project,
		})
		if err != nil {
			continue
		}
		var resp struct {
			Content string `json:"content"`
		}
		if err := json.Unmarshal(result, &resp); err != nil || resp.Content == "" {
			continue
		}
		blocks = append(blocks, buildSkillInjectionBlock(name, resp.Content))
	}

	if len(blocks) == 0 {
		return ""
	}
	return strings.Join(blocks, "\n\n")
}
