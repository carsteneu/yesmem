package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// #137214 Teil A / A4 — /api/assemble Budget- und Briefing-Belege auf Basis
// c2856a18. Die Pipeline (assemble.go:86-120) injiziert das Briefing VOR
// Compress/Cutoff in messages[0], der Collapse blankt Slot 0, danach mergt
// remergeBriefingAfterCollapse zurück. Zu belegen: (1) Briefing genau einmal
// (Schutzeigenschaft, heute grün), (2) der ursprüngliche erste User-Text
// (Einstieg) geht im Collapse verloren (RED), (3) die geschätzten Tokens des
// Ergebnisses überschreiten token_budget nach Collapse+Remerge (RED) — der
// Cutoff sieht Weder das gerenderte Archiv noch das zurückge mergingte
// Briefing (assemble.go:106 vs :112-119).

func archiv137214AssembleMsgs(n int, chars int) []string {
	msgs := make([]string, 0, n)
	for i := 0; i < n; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		content := strings.Repeat("x", chars)
		if i == 0 {
			content = "ENTRY137214-A4-original-order " + content
		}
		if i == n-1 {
			content = "LASTORDER137214-current-instruction " + content
		}
		msgs = append(msgs, fmt.Sprintf(`{"role":%q,"content":%q}`, role, content))
	}
	return msgs
}

func archiv137214AssembleRun(t *testing.T, budget, keepRecent int, msgs []string) AssembleResponse {
	t.Helper()
	captured := &assembleBriefingCapture{}
	srv := &Server{handler: captured, logger: newTestLogger()}
	body := bytes.NewBufferString(fmt.Sprintf(`{"session_id":"ses_archiv137214","project":"/tmp/proj","token_budget":%d,"keep_recent":%d,"messages":[`, budget, keepRecent))
	body.WriteString(strings.Join(msgs, ","))
	body.WriteString(`]}`)
	req := httptest.NewRequest(http.MethodPost, "/api/assemble", body)
	w := httptest.NewRecorder()
	srv.handleAssemble(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var resp AssembleResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return resp
}

func archiv137214AssembleText(msgs []any) string {
	var sb strings.Builder
	for _, raw := range msgs {
		if msg, ok := raw.(map[string]any); ok {
			sb.WriteString(los56cMessageText(msg))
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

// Schutz: genau ein Briefing nach Collapse+Remerge (heute grün, muss in
// Phase 3 grün bleiben). Zählt nur vollständige injizierte Blöcke.
func TestArchiv137214Assemble_BriefingExactlyOnceAfterCollapse(t *testing.T) {
	resp := archiv137214AssembleRun(t, 1000, 5, archiv137214AssembleMsgs(40, 200))
	count := strings.Count(archiv137214AssembleText(resp.Messages), briefingOpen)
	// Der gefälschte Zitat-Fall ist hier nicht enthalten; jeder Marker ist injiziert.
	if count != 1 {
		t.Errorf("briefing appears %d times after collapse, want exactly once", count)
	}
	if len(resp.Messages) == 0 {
		t.Fatal("empty assembled messages")
	}
	first, _ := resp.Messages[0].(map[string]any)
	if role, _ := first["role"].(string); role != "user" {
		t.Errorf("messages[0] role = %q, want user (first-turn slot)", role)
	}
}

// RED: Der Einstieg (ursprünglicher messages[0]-Text) überlebt den Collapse
// nicht: Slot 0 wird geblankt (CollapseOldMessages) und nur das Briefing
// zurückge mergingt — der Originaltext fehlt, das Briefing bleibt.
// A4-Soll: Einstieg vor verändernden Stufen sichern, nur die Mitte kollabieren.
func TestArchiv137214Assemble_EntryLostInCollapse(t *testing.T) {
	resp := archiv137214AssembleRun(t, 1000, 5, archiv137214AssembleMsgs(40, 200))
	joined := archiv137214AssembleText(resp.Messages)
	t.Logf("messages=%d estimated=%d briefingLen=%d", len(resp.Messages), resp.EstimatedTokens, resp.BriefingLength)
	if !strings.Contains(joined, "ENTRY137214-A4-original-order") {
		t.Errorf("conversation entry lost: ENTRY marker absent after assemble collapse (slot 0 blanked, only briefing remerged)")
	}
	if !strings.Contains(joined, "LASTORDER137214-current-instruction") {
		t.Errorf("current order (LASTORDER marker) must survive assemble collapse")
	}
}

// RED: Nach Collapse liegt EstimatedTokens über token_budget. Der Cutoff
// (assemble.go:106) sieht weder das gerenderte Archiv noch das Briefing
// (mitgezählt ab Schritt 3, verloren im Blank, zurück ab Schritt 6) — die
// finale Schätzung (Schritt 10) muss deshalb über dem Budget liegen, sobald
// beides nennenswert ist. Budgetmodell wie in Phase 2: F=token_budget.
func TestArchiv137214Assemble_FinalEstimateExceedsTokenBudget(t *testing.T) {
	const budget = 1000
	resp := archiv137214AssembleRun(t, budget, 5, archiv137214AssembleMsgs(40, 200))
	t.Logf("token_budget=%d estimated=%d messages=%d", budget, resp.EstimatedTokens, len(resp.Messages))
	if resp.EstimatedTokens > budget {
		t.Errorf("assembled estimate %d exceeds token_budget %d after collapse+remerge (cutoff computed before archive+briefing remerge, assemble.go:106 vs :112-119)", resp.EstimatedTokens, budget)
	}
}

// Schutz/idempotence über Mehrfach-Assemble: füttert man das Ergebnis zurück,
// darf sich das Briefing nicht stapeln (heute durch stripBriefing gedeckt).
// RED-Kante bleibt nur die Entry/ Budget-Aussage oben.
func TestArchiv137214Assemble_BriefingIdempotentOnRefeed(t *testing.T) {
	captured := &assembleBriefingCapture{}
	srv := &Server{handler: captured, logger: newTestLogger()}
	msgs := archiv137214AssembleMsgs(40, 200)
	resp := archiv137214AssembleRun(t, 1000, 5, msgs)
	// Ergebnis als neue Eingabe (wie ein Client mit eigener History).
	body2, err := json.Marshal(map[string]any{
		"session_id":   "ses_archiv137214",
		"project":      "/tmp/proj",
		"token_budget": 1000,
		"keep_recent":  5,
		"messages":     resp.Messages,
	})
	if err != nil {
		t.Fatalf("marshal refeed: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/assemble", bytes.NewReader(body2))
	w := httptest.NewRecorder()
	srv.handleAssemble(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var resp2 AssembleResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode response2: %v", err)
	}
	count := strings.Count(archiv137214AssembleText(resp2.Messages), briefingOpen)
	if count != 1 {
		t.Errorf("briefing appears %d times after refeed, want exactly once", count)
	}
}
