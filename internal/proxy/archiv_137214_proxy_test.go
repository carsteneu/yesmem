package proxy

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// #137214 Teil A / A4 — isolierte RED-Belege auf Basis c2856a18.
// Budgetmodell (SOLL): F = effektiver unterer Sawtooth-Zielwert (tokenFloor,
// proxy_stub.go:64-68). contentBudget = F/factor - overhead (proxy_stub.go:386-392).
// Bei Faktor 1 und overhead=0 gilt contentBudget == F exakt. Alle Messungen
// unten laufen mit genau diesem Leiter: CalcCollapseCutoff(messages, keepRecent,
// F, estimate) ist die Produktionsschnittstelle, CollapseOldMessages rendert
// das Archiv danach. estimator: tokens(text) = len(text)/4, identische Einheit
// wie estimateMessageContentTokens (content_tokens.go:79-81).

func archiv137214Estimate(text string) int { return len(text) / 4 }

func archiv137214TextMsg(role, text string) map[string]any {
	return map[string]any{"role": role, "content": text}
}

func archiv137214ToolUseMsg(id, name string) map[string]any {
	return map[string]any{"role": "assistant", "content": []any{
		map[string]any{"type": "tool_use", "id": id, "name": name,
			"input": map[string]any{"file_path": "/repo/file.go"}},
	}}
}

func archiv137214ToolResultMsg(id, text string) map[string]any {
	return map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": id, "content": text},
	}}
}

// archiv137214History baut einen Verlauf mit unterscheidbaren Markern:
//
//	[0] Einstieg (erster User-Turn) mit ENTRY-MARKER, gefolgt von seinem
//	    geschlossenen Werkzeugpaar [1] tool_use / [2] tool_result.
//	Danach nMiddle Paare assistant(tool_use)+user(tool_result); in der Mitte
//	eine Korrektur mit CORRECT-MARKER (echter User-Text, kein Werkzeug).
//	Zuletzt der jüngste Auftrag LASTORDER (Plain-User) + ein offenes Paar.
//
// Jeder Textblock trägt exakt targetTokens*4 Zeichen (estimator len/4), plus
// Overhead perMessageOverhead=4 pro Nachricht (content_tokens.go:11).
func archiv137214History(entryTokens, middlePairs, pairTokens, lastTokens int) []any {
	pad := func(marker string, target int) string {
		if target <= 0 {
			return marker
		}
		if len(marker) >= target*4 {
			return marker
		}
		return marker + strings.Repeat("x", target*4-len(marker))
	}
	msgs := []any{
		archiv137214TextMsg("user", pad("ENTRY137214-A4-original-order ", entryTokens)),
		archiv137214ToolUseMsg("toolu_entry", "Read"),
		archiv137214ToolResultMsg("toolu_entry", pad("ENTRY-RESULT ", pairTokens)),
	}
	for i := 0; i < middlePairs; i++ {
		id := fmt.Sprintf("toolu_mid_%d", i)
		if i == middlePairs/2 {
			msgs = append(msgs, archiv137214TextMsg("user",
				pad("CORRECT137214-not-that-original-order ", pairTokens)))
		}
		msgs = append(msgs,
			archiv137214ToolUseMsg(id, "Read"),
			archiv137214ToolResultMsg(id, pad(fmt.Sprintf("mid-%d ", i), pairTokens)),
		)
	}
	msgs = append(msgs,
		archiv137214TextMsg("user", pad("LASTORDER137214-current-instruction ", lastTokens)),
		archiv137214ToolUseMsg("toolu_last", "Read"),
		archiv137214ToolResultMsg("toolu_last", pad("LAST-RESULT ", pairTokens)),
	)
	return msgs
}

func archiv137214Flavors(n, eachChars int) []ArchiveSessionFlavor {
	out := make([]ArchiveSessionFlavor, n)
	for i := range out {
		out[i] = ArchiveSessionFlavor{
			Flavor:    fmt.Sprintf("phase-%d %s", i, strings.Repeat("p", eachChars)),
			CreatedAt: time.Date(2026, 12, 14, 10, i%60, 0, 0, time.UTC).Format(time.RFC3339),
			SessionID: "ses_archiv137214",
		}
	}
	return out
}

func archiv137214MessageText(m any) string {
	msg, ok := m.(map[string]any)
	if !ok {
		return ""
	}
	switch c := msg["content"].(type) {
	case string:
		return c
	case []any:
		var sb strings.Builder
		for _, b := range c {
			if bm, ok := b.(map[string]any); ok {
				if s, ok := bm["text"].(string); ok {
					sb.WriteString(s)
				}
				if s, ok := bm["content"].(string); ok {
					sb.WriteString(s)
				}
			}
		}
		return sb.String()
	}
	return ""
}

func archiv137214Joined(msgs []any) string {
	var sb strings.Builder
	for _, m := range msgs {
		sb.WriteString(archiv137214MessageText(m))
		sb.WriteByte('\n')
	}
	return sb.String()
}

func archiv137214Tokens(msgs []any) int {
	total := 0
	for _, m := range msgs {
		if mm, ok := m.(map[string]any); ok {
			total += estimateMessageContentTokens(mm, archiv137214Estimate)
		}
	}
	return total
}

// harte Vorgabe (#137223): sichtbares Archiv <= 10% von F, Faktor 1.
// Bei F=160k sind das 16k — Beispiel, keine Festlegung auf 160k.
func TestArchiv137214Proxy_ArchiveShareExceedsTenPercentOfFloor(t *testing.T) {
	const F = 160000
	msgs := archiv137214History(100, 200, 2000, 2000)
	// KeepRecent klein, damit der Budget-Cutoff (nicht die Klemme) führt;
	// der jüngste Auftrag muss trotzdem im behaltenen Verlauf stehen.
	cutoff := CalcCollapseCutoff(msgs, 10, F, archiv137214Estimate)
	if cutoff <= 0 {
		t.Fatalf("expected a cutoff at F=%d, got %d (n=%d, tokens=%d)", F, cutoff, len(msgs), archiv137214Tokens(msgs))
	}
	// Reichlich Prosa: 40 Flavors à ~2k Zeichen rendert buildArchiveBlock
	// vollständig (collapse.go:345-359, kein Gesamtlimit) — genau der
	// unbudgetierte Block, der nach dem Cutoff obenauf kommt.
	flavors := archiv137214Flavors(40, 2000)
	result := CollapseOldMessagesBudgeted(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, flavors, archiv137214Estimate, F, "ses_archiv137214")
	if len(result) < 2 {
		t.Fatalf("collapsed result too short: %d", len(result))
	}
	// Archiv per Marker finden (nicht fest an result[1]: der Einstieg steht davor).
	_, archiveTokens, _ := archiv137214FindArchive(t, result)
	cap10 := F * 10 / 100
	t.Logf("F=%d cutoff=%d archiveTokens=%d cap10=%d share=%.1f%% finalTokens=%d",
		F, cutoff, archiveTokens, cap10, float64(archiveTokens)/float64(F)*100, archiv137214Tokens(result))
	if archiveTokens > cap10 {
		t.Errorf("visible archive %d tokens exceeds 10%% of F=%d (cap %d) — budget computed before archive (proxy_stub.go:73,81; collapse.go:331)", archiveTokens, F, cap10)
	}
}

// Zirkel: Das Archiv wird erst NACH dem Cutoff gerendert und nie vom Budget
// abgezogen. finalTokens muss deshalb über contentBudget (=F bei Faktor 1,
// overhead 0) liegen, sobald das Archiv nennenswert ist — der 20%-Sawtooth-
// Spielraum (tokenFloor..stubThreshold, proxy_stub.go:64-68) wird aufgezehrt.
func TestArchiv137214Proxy_FinalPayloadOvershootsContentBudget(t *testing.T) {
	const F = 160000
	msgs := archiv137214History(100, 200, 2000, 2000)
	cutoff := CalcCollapseCutoff(msgs, 10, F, archiv137214Estimate)
	if cutoff <= 0 {
		t.Fatalf("expected a cutoff, got %d", cutoff)
	}
	flavors := archiv137214Flavors(40, 2000)
	result := CollapseOldMessagesBudgeted(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, flavors, archiv137214Estimate, F, "ses_archiv137214")
	finalTokens := archiv137214Tokens(result)
	t.Logf("cutoff=%d finalTokens=%d contentBudget(F)=%d overshoot=%d", cutoff, finalTokens, F, finalTokens-F)
	if finalTokens > F {
		t.Errorf("final payload %d exceeds contentBudget %d by %d — archive appended after cutoff, never deducted (proxy_stub.go:73 vs :236)", finalTokens, F, finalTokens-F)
	}
}

// Der Einstieg (erste User-Nachricht) wird durch blankFirstMessage absichtlich
// auf "-" ersetzt (#59960, collapse.go:305-323). Gefordertes Soll A4: Einstieg
// sichern, nur die Mitte kollabieren. Beleg: ENTRY-MARKER fehlt im Ergebnis,
// result[0] ist der Blank. Zugleich Schutzeigenschaften, die heute schon
// gelten und grün bleiben müssen: jüngster Auftrag erhalten, Werkzeugpaare
// geschlossen (kein orphanes tool_result am Cutoff), Rollen gültig.
func TestArchiv137214Proxy_EntryBlankedButTailAndPairsIntact(t *testing.T) {
	const F = 20000
	msgs := archiv137214History(500, 60, 2000, 2000)
	cutoff := CalcCollapseCutoff(msgs, 6, F, archiv137214Estimate)
	if cutoff <= 0 {
		t.Fatalf("expected a cutoff, got %d", cutoff)
	}
	result := CollapseOldMessages(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, nil, "ses_archiv137214")
	joined := archiv137214Joined(result)
	t.Logf("cutoff=%d result0=%q", cutoff, archiv137214MessageText(result[0]))
	if !strings.Contains(joined, "ENTRY137214-A4-original-order") {
		t.Errorf("conversation entry lost: ENTRY marker absent from collapsed output (blankFirstMessage collapse.go:312)")
	}
	if !strings.Contains(joined, "LASTORDER137214-current-instruction") {
		t.Errorf("current order (LASTORDER marker) must survive collapse")
	}
	// Kein orphanes tool_result: jede tool_result-id muss ein tool_use mit
	// gleicher id in einer früheren Nachricht haben.
	seenUse := map[string]bool{}
	for _, m := range result {
		msg, _ := m.(map[string]any)
		if msg == nil {
			continue
		}
		blocks, _ := msg["content"].([]any)
		for _, b := range blocks {
			bm, _ := b.(map[string]any)
			if bm == nil {
				continue
			}
			switch bm["type"] {
			case "tool_use":
				if id, _ := bm["id"].(string); id != "" {
					seenUse[id] = true
				}
			case "tool_result":
				id, _ := bm["tool_use_id"].(string)
				if !seenUse[id] {
					t.Errorf("orphan tool_result %q kept without its tool_use", id)
				}
			}
		}
	}
}

// Überlappung: Liegt der jüngste Auftrag VOR dem Cutoff (weil der Verlauf
// fast nur aus dem aktuellen Turn besteht), darf er nicht ins Archiv fallen.
// currentTurnStartIndex schützt nur Nachrichten ab dem jüngsten Plain-User
// innerhalb keepRecent (collapse.go:127-144); CalcCollapseCutoff darf den
// Cutoff nie hinter den jüngsten Auftrag legen.
func TestArchiv137214Proxy_CurrentOrderNeverBehindCutoff(t *testing.T) {
	msgs := archiv137214History(200, 8, 1500, 1500)
	const keepRecent = 6
	for _, F := range []int{5000, 20000, 160000} {
		cutoff := CalcCollapseCutoff(msgs, keepRecent, F, archiv137214Estimate)
		if cutoff <= 0 {
			continue
		}
		result := CollapseOldMessages(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, nil, "ses_archiv137214")
		if !strings.Contains(archiv137214Joined(result), "LASTORDER137214-current-instruction") {
			t.Errorf("F=%d cutoff=%d: current order collapsed away", F, cutoff)
		}
	}
}

// Übergrößer erster Auftrag: Der Auftrag allein sprengt das Budget. Soll
// nach #137242: Diagnose statt stiller Verstümmelung — der Auftrag bleibt
// ungekürzt, kein Blank, kein willkuerliches cutoff>=0 als Erfolgssignal.
// Nachweis am realen Pfad (Ergebnis komplett prüfen).
func TestArchiv137214Proxy_OversizedFirstTurnConflictIsVisible(t *testing.T) {
	const F = 160000
	msgs := archiv137214History(180000, 4, 1000, 1000)
	cutoff := CalcCollapseCutoff(msgs, 6, F, archiv137214Estimate)
	t.Logf("oversized first turn: cutoff=%d totalTokens=%d", cutoff, archiv137214Tokens(msgs))
	// Budgetierter Pfad mit echter Diagnose-Semantik:
	result := CollapseOldMessagesBudgeted(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, nil, archiv137214Estimate, F, "ses_archiv137214")
	joined := archiv137214Joined(result)
	if !strings.Contains(joined, "ENTRY137214-A4-original-order") {
		t.Error("oversized first order discarded/blanked instead of diagnosed")
	}
	if txt := archiv137214MessageText(result[0]); txt == "-" {
		t.Error("oversized first order blanked to \"-\"")
	}
	// Aktueller Auftrag muss ebenfalls erhalten sein.
	if !strings.Contains(joined, "LASTORDER137214-current-instruction") {
		t.Error("current order lost next to oversized entry")
	}
}

// Richtwerte an harten Grenzen gehaertet: Archiv <= min(10% F, 40k) und
// final <= Budget (bei hinreichender Historie) muessen gelten; Tail-Anteil
// wird nur berichtet. Bei F=400000 muss der Verlauf ueberlaufen (echter
// 400k-Überlauf statt stillem continue).
func TestArchiv137214Proxy_BudgetSharesReport(t *testing.T) {
	for _, F := range []int{160000, 400000} {
		msgs := archiv137214History(4000, 60, 3000, 3000)
		if F == 400000 {
			// Echter 400k-Ueberlauf: mehr Historie, damit ein Cutoff faellt.
			msgs = archiv137214History(4000, 300, 4000, 4000)
		}
		cutoff := CalcCollapseCutoff(msgs, 10, F, archiv137214Estimate)
		if cutoff <= 0 {
			t.Fatalf("F=%d: no cutoff (n=%d tokens=%d)", F, len(msgs), archiv137214Tokens(msgs))
		}
		flavors := archiv137214Flavors(60, 3000)
		result := CollapseOldMessagesBudgeted(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, flavors, archiv137214Estimate, F, "ses_archiv137214")
		_, archiveTokens, _ := archiv137214FindArchive(t, result)
		finalTokens := archiv137214Tokens(result)
		cap := archiv137214ArchiveCap(F)
		tailTokens := finalTokens - archiveTokens
		t.Logf("F=%d cutoff=%d archive=%d (%.1f%% von F, Deckel40k=%v) tail=%d (%.1f%% final) final=%d entryBlank=%v",
			F, cutoff, archiveTokens, float64(archiveTokens)/float64(F)*100, archiveTokens <= 40000,
			tailTokens, float64(tailTokens)/float64(finalTokens)*100, finalTokens,
			archiv137214MessageText(result[0]) == "-")
		if archiveTokens > cap {
			t.Errorf("F=%d archive %d exceeds cap %d", F, archiveTokens, cap)
		}
		if finalTokens > F {
			t.Errorf("F=%d final %d exceeds budget", F, finalTokens)
		}
		if strings.Contains(archiv137214MessageText(result[0]), "ENTRY137214") && archiv137214MessageText(result[0]) == "-" {
			t.Error("entry blanked")
		}
	}
}

// Faktorkalibrierung: collapseContentBudget bei Faktor 1 (kein Sample)
// muss exakt F-overhead liefern (proxy_stub.go:373-392). Das ist die
// Kalibrierbasis aller obigen RED-Belege: kein versteckter Faktor.
func TestArchiv137214Proxy_ContentBudgetAtFactorOne(t *testing.T) {
	s := &Server{}
	if got := s.estimateFactor("ses_archiv137214"); got != 1 {
		t.Fatalf("estimateFactor without sample = %v, want 1", got)
	}
	for _, F := range []int{160000, 400000} {
		if got := s.collapseContentBudget("ses_archiv137214", F, 0); got != F {
			t.Errorf("collapseContentBudget(F=%d, overhead=0) = %d, want %d at factor 1", F, got, F)
		}
	}
}

// compress_context schützt messages[0] (compress_context.go:56-60), aber
// CollapseOldMessages schreibt danach trotzdem "-" in Slot 0. Beleg die
// Reihenfolge: CompressContext lässt den Einstieg unverändert, der Collapse
// löscht ihn — die "Sicherung vor verändernden Stufen" (A4-Soll) fehlt.
func TestArchiv137214Proxy_CompressProtectsEntryCollapseBlanksIt(t *testing.T) {
	msgs := archiv137214History(500, 60, 2000, 2000)
	orig := make([]any, len(msgs))
	copy(orig, msgs)
	estimateFn := TokenEstimateFunc(archiv137214Estimate)
	res := CompressContext(msgs, 6, "ses_archiv137214", estimateFn)
	_ = res
	if !strings.Contains(archiv137214MessageText(orig[0]), "ENTRY137214-A4-original-order") {
		t.Fatal("fixture broken: entry marker missing before compress")
	}
	if !strings.Contains(archiv137214MessageText(msgs[0]), "ENTRY137214-A4-original-order") {
		t.Error("CompressContext must leave messages[0] untouched (compress_context.go:57)")
	}
	cutoff := CalcCollapseCutoff(msgs, 6, 8000, archiv137214Estimate)
	if cutoff <= 0 {
		t.Fatalf("expected a cutoff, got %d", cutoff)
	}
	result := CollapseOldMessages(msgs, orig, cutoff, time.Time{}, time.Time{}, nil, nil, "ses_archiv137214")
	if strings.Contains(archiv137214Joined(result), "ENTRY137214-A4-original-order") {
		t.Log("entry preserved after collapse — A4 entry protection present")
	} else {
		t.Errorf("entry blanked by collapse after compress protected it — no entry securing before mutating stages")
	}
}
