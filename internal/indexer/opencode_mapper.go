package indexer

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/carsteneu/yesmem/internal/models"
)

type opencodeDBPart struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	Tool string `json:"tool,omitempty"`
	Name string `json:"name,omitempty"`
	// ID and CallID carry the tool call identity of both part generations.
	// models.Message has no call-ID field (pairing is by adjacency, as in
	// v1), so they are parsed for provenance but currently unconsumed.
	ID        string             `json:"id,omitempty"`
	CallID    string             `json:"callID,omitempty"`
	ToolState *opencodeToolState `json:"state,omitempty"`
}

type opencodeToolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type opencodeToolState struct {
	Status   string                `json:"status"`
	Input    json.RawMessage       `json:"input"`
	Output   string                `json:"output"`
	Content  []opencodeToolContent `json:"content"`
	Metadata json.RawMessage       `json:"metadata"`
	Error    json.RawMessage       `json:"error"`
}

type opencodeDBMessage struct {
	ID        string         `json:"id"`
	SessionID string         `json:"session_id"`
	Role      string         `json:"role"`
	CreatedMs int64          `json:"time_created"`
	Part      opencodeDBPart `json:"part"`
}

type opencodeDBSession struct {
	ID        string    `json:"id"`
	Directory string    `json:"directory"`
	Title     string    `json:"title"`
	Created   time.Time `json:"time_created"`
	Updated   time.Time `json:"time_updated"`
	ParentID  string    `json:"parent_id"`
	Model     string    `json:"model"`
	Agent     string    `json:"agent"`
}

func mapOpencodeMessages(dbMsgs []opencodeDBMessage) []models.Message {
	out := make([]models.Message, 0, len(dbMsgs)*2)
	seq := 0
	for _, dm := range dbMsgs {
		switch dm.Part.Type {
		case "step-start", "step-finish":
			continue
		case "text":
			out = append(out, models.Message{
				SessionID:   dm.SessionID,
				SourceAgent: models.SourceAgentOpencode,
				Role:        dm.Role,
				MessageType: "text",
				Content:     dm.Part.Text,
				Timestamp:   time.UnixMilli(dm.CreatedMs),
				Sequence:    seq,
			})
			seq++
		case "reasoning":
			out = append(out, models.Message{
				SessionID:   dm.SessionID,
				SourceAgent: models.SourceAgentOpencode,
				Role:        "assistant",
				MessageType: "thinking",
				ContentBlob: []byte(dm.Part.Text),
				Timestamp:   time.UnixMilli(dm.CreatedMs),
				Sequence:    seq,
			})
			seq++
		case "tool":
			toolName := dm.Part.Tool
			if toolName == "" {
				toolName = dm.Part.Name
			}
			if dm.Part.ToolState == nil {
				// A stateless tool part (pending shape) still names the turn:
				// emit the tool_use without a result row instead of dropping it.
				out = append(out, models.Message{
					SessionID:   dm.SessionID,
					SourceAgent: models.SourceAgentOpencode,
					Role:        "assistant",
					MessageType: "tool_use",
					ToolName:    toolName,
					Timestamp:   time.UnixMilli(dm.CreatedMs),
					Sequence:    seq,
				})
				seq++
				continue
			}
			toolInput := formatToolInput(dm.Part.ToolState.Input)
			toolOutput := toolOutputText(dm.Part.ToolState)

			out = append(out, models.Message{
				SessionID:   dm.SessionID,
				SourceAgent: models.SourceAgentOpencode,
				Role:        "assistant",
				MessageType: "tool_use",
				ToolName:    toolName,
				Content:     toolInput,
				Timestamp:   time.UnixMilli(dm.CreatedMs),
				Sequence:    seq,
			})
			seq++

			trMsg := models.Message{
				SessionID:   dm.SessionID,
				SourceAgent: models.SourceAgentOpencode,
				Role:        "user",
				MessageType: "tool_result",
				Timestamp:   time.UnixMilli(dm.CreatedMs),
				Sequence:    seq,
			}
			if len(toolOutput) > 10240 {
				trMsg.Content = previewBytes(toolOutput, 10240)
				trMsg.ContentBlob = []byte(toolOutput)
			} else {
				trMsg.Content = toolOutput
				trMsg.ContentBlob = []byte(toolOutput)
			}
			out = append(out, trMsg)
			seq++
		}
	}
	return out
}

func formatToolInput(input json.RawMessage) string {
	if len(input) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(input, &m); err != nil {
		return string(input)
	}
	var parts []string
	for k, v := range m {
		parts = append(parts, fmt.Sprintf("%s=%v", k, v))
	}
	return strings.Join(parts, " ")
}

// toolOutputText resolves a tool part's visible output across both part JSON
// generations. The old shape carries state.output; the session_part shape
// carries state.content text entries, and its state.error is a JSON object
// ({"type":...,"message":...}) rather than a plain string.
//
// The full joined text is returned untruncated so the mapper can store it in
// the blob (the 10240 preview bound applies only to the content column, via
// previewBytes). Capping here would destroy bytes before the blob exists —
// they could never be recovered by any later read.
func toolOutputText(st *opencodeToolState) string {
	if st.Output != "" {
		return st.Output
	}
	var texts []string
	for _, c := range st.Content {
		if c.Type == "text" && c.Text != "" {
			texts = append(texts, c.Text)
		}
	}
	if len(texts) > 0 {
		return strings.Join(texts, "")
	}
	if st.Status == "error" || len(st.Error) > 0 {
		return toolErrorText(st.Error)
	}
	return ""
}

// previewBytes returns the longest valid-UTF-8 prefix of s with at most
// limit bytes. A rune straddling the limit is dropped whole, so the result
// may be shorter than the limit — that is correct, never a split rune.
func previewBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	n := limit
	for n > 0 && !utf8.ValidString(s[:n]) {
		n--
	}
	return s[:n]
}

func toolErrorText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var obj struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil && obj.Message != "" {
		return obj.Message
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}

func buildOpencodeSession(dbSess opencodeDBSession, msgs []models.Message) *models.Session {
	projectDir := dbSess.Directory
	projectShort := models.ProjectShortFromPath(projectDir)

	sessID := models.NormalizeSessionID(models.SourceAgentOpencode, dbSess.ID)
	var parentID string
	if dbSess.ParentID != "" {
		parentID = models.NormalizeSessionID(models.SourceAgentOpencode, dbSess.ParentID)
	}

	firstMsg := ""
	if len(msgs) > 0 {
		firstMsg = msgs[0].Content
	}

	return &models.Session{
		ID:              sessID,
		Project:         projectDir,
		ProjectShort:    projectShort,
		FirstMessage:    firstMsg,
		MessageCount:    len(msgs),
		StartedAt:       dbSess.Created,
		EndedAt:         dbSess.Updated,
		JSONLPath:       "",
		JSONLSize:       0,
		IndexedAt:       time.Now(),
		ParentSessionID: parentID,
		SourceAgent:     models.SourceAgentOpencode,
	}
}
