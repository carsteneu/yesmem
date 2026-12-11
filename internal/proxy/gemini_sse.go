package proxy

// Usage and first-text reading for the Interactions SSE stream. The adapter
// forwards upstream events unchanged; this parser only feeds the token
// bookkeeping and the tool-note annotations from what passes through.

import (
	"encoding/json"
	"strings"
)

// geminiUsage is the Interactions API token report.
type geminiUsage struct {
	TotalInputTokens  int `json:"total_input_tokens"`
	TotalOutputTokens int `json:"total_output_tokens"`
	TotalCachedTokens int `json:"total_cached_tokens"`
}

// apply maps the report onto the tracker. total_input_tokens includes the cached
// part, so the cached tokens move out of InputTokens: TotalInputTokens() then
// reports the API's own number instead of counting the cache twice. Totals are
// cumulative and only grow, so a later partial report (a per-step running total)
// must not shrink them: every field keeps the larger value.
func (u *geminiUsage) apply(tracker *UsageTracker) {
	if u == nil || tracker == nil {
		return
	}
	if u.TotalInputTokens == 0 && u.TotalOutputTokens == 0 {
		return
	}
	cached := u.TotalCachedTokens
	if cached > u.TotalInputTokens {
		cached = u.TotalInputTokens
	}
	if uncached := u.TotalInputTokens - cached; uncached > tracker.InputTokens {
		tracker.InputTokens = uncached
	}
	if cached > tracker.CacheReadInputTokens {
		tracker.CacheReadInputTokens = cached
	}
	if u.TotalOutputTokens > tracker.OutputTokens {
		tracker.OutputTokens = u.TotalOutputTokens
	}
	tracker.Complete = true
}

type geminiParser struct{}

func (geminiParser) ParseUsage(usage *UsageTracker, data []byte) {
	if usage == nil || len(data) == 0 || data[0] != '{' {
		return
	}

	var event struct {
		Interaction *struct {
			Usage *geminiUsage `json:"usage"`
		} `json:"interaction"`
		// step.stop may carry a running total (agent interactions).
		Usage *geminiUsage `json:"usage"`
	}
	if json.Unmarshal(data, &event) != nil {
		return
	}
	if event.Interaction != nil && event.Interaction.Usage != nil {
		event.Interaction.Usage.apply(usage)
	}
	if event.Usage != nil {
		event.Usage.apply(usage)
	}
}

// ParseNonStreamUsage reads the usage of a single Interaction response object.
func (geminiParser) ParseNonStreamUsage(usage *UsageTracker, data []byte) {
	if usage == nil || len(data) == 0 {
		return
	}
	var resp struct {
		Usage *geminiUsage `json:"usage"`
	}
	if json.Unmarshal(data, &resp) != nil {
		return
	}
	resp.Usage.apply(usage)
}

// ParseAnnotation accumulates model_output text: the first characters become the
// note attached to every tool_use id of the turn, exactly as the OpenAI adapter
// does with its chunk text.
func (geminiParser) ParseAnnotation(data []byte, accum *strings.Builder, done *bool, maxLen int) {
	if accum == nil || done == nil || *done || len(data) == 0 || data[0] != '{' {
		return
	}
	var event struct {
		EventType string `json:"event_type"`
		Delta     struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	}
	if json.Unmarshal(data, &event) != nil {
		return
	}
	if event.EventType != "step.delta" || event.Delta.Type != "text" {
		return
	}
	accum.WriteString(event.Delta.Text)
	if accum.Len() >= maxLen {
		*done = true
	}
}
