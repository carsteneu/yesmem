package proxy

import (
	"encoding/json"
	"regexp"
	"strings"
)

// skillBlock holds a skill's name and full content for re-injection after collapse.
type skillBlock struct {
	Name    string
	Content string
}

// skillBlockPattern matches [skill:name]...[/skill:name] blocks in messages.
var skillBlockPattern = regexp.MustCompile(`\[skill:([^\]]+)\]`)

// injectSkillsAfterArchive inserts active skill blocks as a user message + assistant ack
// after the archive block (Option B). Returns messages unchanged if no skills or no archive.
func injectSkillsAfterArchive(messages []any, skills []skillBlock) []any {
	if len(skills) == 0 {
		return messages
	}

	// Find archive block (user message containing "[Archiv:")
	archiveIdx := -1
	for i, m := range messages {
		msg, ok := m.(map[string]any)
		if !ok || msg["role"] != "user" {
			continue
		}
		text := extractTextFromContent(msg["content"])
		if strings.Contains(text, "[Archiv:") {
			archiveIdx = i
			break
		}
	}

	if archiveIdx < 0 {
		return messages // no archive block — nothing to inject after
	}

	// Insert after archive block: [system, archive, SKILL, ACK, recent...]
	extra := skillInjectionMessages(skills)
	insertIdx := archiveIdx + 1
	result := make([]any, 0, len(messages)+len(extra))
	result = append(result, messages[:insertIdx]...)
	result = append(result, extra...)
	result = append(result, messages[insertIdx:]...)
	return result
}

// skillInjectionMessages builds the user/assistant pair injectSkillsAfterArchive
// adds. The collapse budget reserves its token cost before the cut is chosen.
func skillInjectionMessages(skills []skillBlock) []any {
	if len(skills) == 0 {
		return nil
	}
	var sb strings.Builder
	for i, sk := range skills {
		if i > 0 {
			sb.WriteString("\n\n")
		}
		sb.WriteString(buildSkillInjectionBlock(sk.Name, sk.Content))
	}
	return []any{
		map[string]any{
			"role":    "user",
			"content": sb.String(),
		},
		map[string]any{
			"role":    "assistant",
			"content": "Skills loaded.",
		},
	}
}

// detectExistingSkillBlocks scans messages for [skill:name] markers and returns
// the set of skill names already present. Used to avoid duplicate injection.
func detectExistingSkillBlocks(messages []any) map[string]bool {
	names := make(map[string]bool)
	for _, m := range messages {
		msg, ok := m.(map[string]any)
		if !ok {
			continue
		}
		text := ""
		switch c := msg["content"].(type) {
		case string:
			text = c
		case []any:
			for _, block := range c {
				if b, ok := block.(map[string]any); ok {
					if t, ok := b["text"].(string); ok {
						text += t
					}
				}
			}
		}
		for _, match := range skillBlockPattern.FindAllStringSubmatch(text, -1) {
			if len(match) > 1 {
				// Only count opening tags (not closing [/skill:name])
				name := match[1]
				if !strings.HasPrefix(name, "/") {
					names[name] = true
				}
			}
		}
	}
	return names
}

// buildSkillBlocksForThread returns skill blocks for the thread's selected
// skills: deterministic top-3 by explicit activation round (name ascending
// on ties), windowed to the last 100 rounds, selected BEFORE any daemon
// RPC. This wrapper keeps the pre-A3 signature and behaviour for existing
// callers that cannot pass a dedupe set.
func (s *Server) buildSkillBlocksForThread(project, threadID string) []skillBlock {
	if s.skillTracker == nil {
		return nil
	}
	return s.buildSkillBlocksForThreadEx(project, threadID, s.skillTracker.skillTurn(threadID), nil)
}

// buildSkillBlocksForThreadEx is the dedupe-aware variant: names already
// present in the kept tail (present, from detectExistingSkillBlocks) are
// excluded from selection and loading, so no skill text is sent twice and
// no RPC is spent on a block that is already there. Skills whose content
// the daemon does not return drop out without backfilling a 4th skill —
// the selection stays the contract, not the load outcome.
func (s *Server) buildSkillBlocksForThreadEx(project, threadID string, turn int, present map[string]bool) []skillBlock {
	if s.skillTracker == nil {
		return nil
	}
	selected := s.skillTracker.selectionForThread(threadID, turn)
	if len(selected) == 0 {
		return nil
	}

	var blocks []skillBlock
	for _, name := range selected {
		if present[name] {
			continue
		}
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
		blocks = append(blocks, skillBlock{Name: name, Content: resp.Content})
	}

	if s.logger != nil && len(selected) > len(blocks) {
		s.logger.Printf("%s[skill-collapse] selected %d skills, loaded %d (present=%v)%s",
			colorOrange, len(selected), len(blocks), present != nil, colorReset)
	}

	return blocks
}
