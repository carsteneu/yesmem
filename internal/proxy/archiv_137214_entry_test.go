package proxy

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// #137214 A4 Korrektur (Orchestrator 19:36): Eine autonome Session kann aus
// genau EINEM Auftrag + nu-hundreds Werkzeugrunden bestehen. Der Einstieg
// darf NICHT pauschal bis zum nächsten Plain-User bewahren. Geschützt ist
// nur der erste Auftrag ungekürzt; weitere frühe Nachrichten nur bei Platz
// bis zum Leitwert (Entry-Guide) und in geschlossenen Paaren. Echte
// Übergröße des ersten Auftrags selbst -> Diagnose-Pfad (unverändert
// zurückgeben, nichts still kürzen).

func archiv137214SingleOrderHistory(orderTokens, rounds int) []any {
	pad := strings.Repeat("o", orderTokens*4)
	msgs := []any{
		archiv137214TextMsg("user", "ENTRY137214-A4-original-order "+pad),
	}
	for i := 0; i < rounds; i++ {
		id := fmt.Sprintf("toolu_single_%d", i)
		msgs = append(msgs,
			archiv137214ToolUseMsg(id, "Read"),
			archiv137214ToolResultMsg(id, fmt.Sprintf("round-%d ", i)+strings.Repeat("r", 2000)),
		)
	}
	msgs = append(msgs, archiv137214TextMsg("user", "LASTORDER137214-current-instruction "+strings.Repeat("l", 2000)))
	return append(msgs, archiv137214ToolUseMsg("toolu_single_last", "Read"),
		archiv137214ToolResultMsg("toolu_single_last", "LAST-RESULT "+strings.Repeat("r", 2000)))
}

// Ein Auftrag + viele Runden: Einstieg endet nach wenigen Paaren (Guide),
// nicht erst am jüngsten Auftrag. Der erste Auftrag bleibt vollstaendig.
func TestArchiv137214Proxy_SingleOrderManyToolRoundsEntryCapped(t *testing.T) {
	const F = 160000
	msgs := archiv137214SingleOrderHistory(100, 400)
	cutoff := CalcCollapseCutoff(msgs, 10, F, archiv137214Estimate)
	if cutoff <= 0 {
		t.Fatalf("expected cutoff, got %d (tokens=%d)", cutoff, archiv137214Tokens(msgs))
	}
	result := CollapseOldMessagesBudgeted(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, nil, archiv137214Estimate, F, "ses_archiv137214")
	if !strings.Contains(archiv137214Joined(result), "ENTRY137214-A4-original-order") {
		t.Fatal("original order lost in single-order session")
	}
	// Budgetierter Einstieg am ORIGINAL: Guide deckelt die frühen Paare,
	// der erste Auftrag bleibt vollstaendig. (ProtectedEntryEnd ohne Budget
	// waere die Legacy-Semantik bis zum naechsten Plain-User und wuerde hier
	// die ganze Session umfassen — F4: nur der budgetierte Pfad ist massgeblich.)
	end := protectedEntryEndBudgeted(msgs, archiv137214Estimate, F)
	// Guide = min(10%*160k, 30k) = 16k Estimator-Tokens nach dem Auftrag.
	// Entry-Ende muss weit vor dem juengsten Auftrag liegen (naechster
	// Plain-User ist erst am Ende) und einen kleinen Bruchteil der
	// 804 Nachrichten ausmachen.
	if end >= 100 {
		t.Errorf("budgeted entry end = %d for single-order session, want capped by guide (<<100, not until next plain user at end)", end)
	}
	if end < 1 {
		t.Fatalf("budgeted entry end = %d, want at least the first order", end)
	}
	// Paar geschlossen: Einstieg darf nicht mit tool_use ohne tool_result enden.
	if end > 0 && end < len(msgs) {
		last := msgs[end-1]
		if mm, ok := last.(map[string]any); ok && hasToolUseContent(mm["content"]) {
			t.Errorf("entry ends on unclosed tool_use at %d (index %d)", end, end-1)
		}
	}
	// Juengster Auftrag noch da?
	joined := archiv137214Joined(result)
	if !strings.Contains(joined, "LASTORDER137214-current-instruction") {
		t.Error("current order lost in single-order session")
	}
	if _, n := validateToolPairs(result, nil); n != 0 {
		t.Errorf("validateToolPairs repairs=%d, want 0", n)
	}
}

// Echte Übergröße: Erster Auftrag allein > Budget. Collapse gibt unveraendert
// zurueck (Diagnose-Pfad); der Auftrag wird weder geblankt noch gekuerzt.
func TestArchiv137214Proxy_OversizedOriginalOrderDiagnosedNotCut(t *testing.T) {
	const F = 160000
	msgs := archiv137214SingleOrderHistory(180000, 5)
	cutoff := CalcCollapseCutoff(msgs, 6, F, archiv137214Estimate)
	t.Logf("oversized original order: cutoff=%d tokens=%d", cutoff, archiv137214Tokens(msgs))
	// Nachweis am realen Pfad: cutoff>=0 allein ist kein Signal.
	// Erlaubt ist nur: entweder kein Collapse (unveraendert) oder Collapse,
	// der den Auftrag vollstaendig enthaelt. Still gekuerzt/geblankt ist FAIL.
	result := CollapseOldMessagesBudgeted(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, nil, archiv137214Estimate, F, "ses_archiv137214")
	joined := archiv137214Joined(result)
	if !strings.Contains(joined, "ENTRY137214-A4-original-order") {
		t.Error("oversized original order was discarded/blanked instead of diagnosed")
	}
	if len(result) == len(msgs) {
		// Diagnose-Pfad: unveraendert. Explizit festhalten statt still:
		t.Logf("diagnosis path: collapse returned input unchanged (oversized entry kept whole, no silent cut)")
		// Der Auftragstext muss im Slot 0 vollstaendig sein (nicht "-").
		if txt := archiv137214MessageText(result[0]); txt == "-" || len(txt) < 1000 {
			t.Errorf("oversized entry slot 0 rewritten: len=%d prefix=%q", len(txt), truncateStrSmart(txt, 40))
		}
	}
}

func truncateStrSmart(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
