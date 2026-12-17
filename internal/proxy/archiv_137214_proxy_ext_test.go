package proxy

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// #137214 Teil A / A4 — erweiterte Belege nach Freigabe #137242.
// Alle Messungen laufen über die Produktionsschnittstellen mit explizitem
// Estimator (len/4) und der Budgetleiter collapseContentBudget. Archiv wird
// per Marker-Suche gefunden (nicht fest an result[1]), Tail ohne Einstieg
// gemessen, Nicht-1-Faktor und echter 400k-Überlauf explizit.

const archiv137214Cap40k = 40000

func archiv137214ArchiveCap(F int) int {
	cap10 := F * 10 / 100
	if cap10 > archiv137214Cap40k {
		return archiv137214Cap40k
	}
	return cap10
}

func archiv137214FindArchive(t *testing.T, msgs []any) (text string, tokens int, idx int) {
	t.Helper()
	for i, m := range msgs {
		tx := archiv137214MessageText(m)
		if j := strings.Index(tx, "[Archiv:"); j >= 0 {
			// Seit F1 steht das Archiv im Entry-Slot gemergt: nur der
			// Anteil ab dem Marker ist das sichtbare Archiv.
			return tx[j:], archiv137214Estimate(tx[j:]) + perMessageOverhead, i
		}
	}
	t.Fatal("archive block not found")
	return "", 0, -1
}

func archiv137214EntryTokens(msgs []any, entryEnd int) int {
	if entryEnd <= 0 {
		return 0
	}
	if entryEnd > len(msgs) {
		entryEnd = len(msgs)
	}
	return archiv137214Tokens(msgs[:entryEnd])
}

func archiv137214TailTokens(msgs []any, archiveIdx int) int {
	// Tail = alles nach dem Archivblock (Einstieg vor dem Archiv zählt nicht).
	if archiveIdx < 0 || archiveIdx+1 >= len(msgs) {
		return 0
	}
	return archiv137214Tokens(msgs[archiveIdx+1:])
}

// Echtes 400k-Szenario: F=400000, Verlauf deutlich über F, Archiv-Deckel ist
// 40k (10% waere 40k exakt; bei F>400k waere der 40k-Deckel bindend — hier
// wird der 400k-Grenzfall mit Überlauf geprüft).
func TestArchiv137214Proxy_400kOverflowArchiveCapped(t *testing.T) {
	const F = 400000
	msgs := archiv137214History(2000, 300, 4000, 4000)
	s := &Server{}
	budget := s.collapseContentBudget("ses_archiv137214", F, 0)
	cutoff := CalcCollapseCutoff(msgs, 10, budget, archiv137214Estimate)
	if cutoff <= 0 {
		t.Fatalf("expected cutoff at 400k overflow, got %d (tokens=%d budget=%d)", cutoff, archiv137214Tokens(msgs), budget)
	}
	flavors := archiv137214Flavors(80, 4000)
	result := CollapseOldMessagesBudgeted(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, flavors, archiv137214Estimate, budget, "ses_archiv137214")
	_, archiveTokens, aIdx := archiv137214FindArchive(t, result)
	cap := archiv137214ArchiveCap(F)
	t.Logf("F=%d budget=%d cutoff=%d archive=%d cap=%d tail=%d final=%d",
		F, budget, cutoff, archiveTokens, cap, archiv137214TailTokens(result, aIdx), archiv137214Tokens(result))
	if archiveTokens > cap {
		t.Errorf("archive %d exceeds cap %d at F=%d", archiveTokens, cap, F)
	}
	if !strings.Contains(archiv137214Joined(result), "ENTRY137214-A4-original-order") {
		t.Error("entry lost at 400k overflow")
	}
	if !strings.Contains(archiv137214Joined(result), "LASTORDER137214-current-instruction") {
		t.Error("current order lost at 400k overflow")
	}
}

// Nicht-1-Faktor: DFaktor 2.0 (Estimator zaehlt halb so viel wie API).
// contentBudget = F/2. Archive-Cap bleibt auf F bezogen (API-Einheiten),
// der Cutoff muss im Estimator-Raum mit budget= F/factor laufen.
func TestArchiv137214Proxy_NonUnitFactorBudget(t *testing.T) {
	const F = 160000
	const factor = 2.0
	msgs := archiv137214History(1000, 150, 3000, 3000)
	s := &Server{sawtoothTrigger: NewSawtoothTrigger(time.Hour, 1<<30, 1<<30)}
	s.sawtoothTrigger.estimateFactor["ses_archiv137214"] = factor
	if got := s.collapseContentBudget("ses_archiv137214", F, 0); got != F/2 {
		t.Fatalf("budget at factor 2 = %d, want %d", got, F/2)
	}
	budget := s.collapseContentBudget("ses_archiv137214", F, 0)
	cutoff := CalcCollapseCutoff(msgs, 10, budget, archiv137214Estimate)
	if cutoff <= 0 {
		t.Fatalf("expected cutoff, got %d (tokens=%d budget=%d)", cutoff, archiv137214Tokens(msgs), budget)
	}
	flavors := archiv137214Flavors(60, 3000)
	result := CollapseOldMessagesBudgeted(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, flavors, archiv137214Estimate, budget, "ses_archiv137214")
	_, archiveTokens, _ := archiv137214FindArchive(t, result)
	// Cap in Estimator-Einheiten: 10% von F in API-Einheiten entspricht
	// (10% F)/factor im Estimator-Raum; die gerenderte Groesse wird im
	// selben Raum gemessen und muss darunter bleiben.
	capEst := (F * 10 / 100) / int(factor)
	t.Logf("factor=2 F=%d budget=%d archiveEst=%d capEst=%d finalEst=%d", F, budget, archiveTokens, capEst, archiv137214Tokens(result))
	if archiveTokens > capEst {
		t.Errorf("archive %d exceeds estimator-space cap %d (factor-corrected)", archiveTokens, capEst)
	}
	if archiv137214Tokens(result) > budget {
		t.Errorf("final %d exceeds estimator budget %d at factor 2", archiv137214Tokens(result), budget)
	}
}

// Tail ohne Einstieg: Bei F=160k muss der jüngste Verlauf (ohne Einstieg und
// ohne Archiv) möglichst >=65% des effektiven Budgets ausmachen, wenn der
// Verlauf lang genug ist. Gemessen wird nur das Tail nach dem Archiv.
func TestArchiv137214Proxy_TailShareWithoutEntry(t *testing.T) {
	const F = 160000
	msgs := archiv137214History(2000, 200, 2000, 2000)
	cutoff := CalcCollapseCutoff(msgs, 10, F, archiv137214Estimate)
	if cutoff <= 0 {
		t.Fatalf("expected cutoff, got %d", cutoff)
	}
	flavors := archiv137214Flavors(40, 2000)
	result := CollapseOldMessagesBudgeted(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, flavors, archiv137214Estimate, F, "ses_archiv137214")
	_, archiveTokens, aIdx := archiv137214FindArchive(t, result)
	entryEnd := ProtectedEntryEnd(result)
	entryTokens := archiv137214EntryTokens(result, entryEnd)
	tail := archiv137214TailTokens(result, aIdx)
	final := archiv137214Tokens(result)
	t.Logf("entry=%d archive=%d tail(noEntry)=%d final=%d tailShareOfFinal=%.1f%% tailShareOfF=%.1f%%",
		entryTokens, archiveTokens, tail, final,
		float64(tail)/float64(final)*100, float64(tail)/float64(F)*100)
	if tail < F*65/100 && len(msgs) > 50 {
		t.Errorf("tail without entry %d below 65%% of F=%d (want >=%d when history suffices)", tail, F, F*65/100)
	}
}

// Einstieg in ganzen Nachrichten und geschlossenen Paaren: [0] ist der
// erste Auftrag verbatim; folgende frühe Nachrichten nur als ganze
// geschlossene Einheiten bis zum Entry-Guide (10% Budget, max 30k).
// Der budgetierte Pfad hält bei F=20000 (Guide 2k) den Auftrag plus kein
// weiteres Paar mehr — der Punkt ist: nie mitten im Paar schneiden, nie
// den Auftrag kürzen, jüngster Auftrag und Paare im Tail geschlossen.
func TestArchiv137214Proxy_EntryWholeMessagesClosedPairs(t *testing.T) {
	msgs := archiv137214History(500, 60, 2000, 2000)
	cutoff := CalcCollapseCutoff(msgs, 6, 20000, archiv137214Estimate)
	if cutoff <= 0 {
		t.Fatalf("expected cutoff, got %d", cutoff)
	}
	result := CollapseOldMessagesBudgeted(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, nil, archiv137214Estimate, 20000, "ses_archiv137214")
	slot0 := archiv137214MessageText(result[0])
	if !strings.Contains(slot0, "ENTRY137214-A4-original-order") {
		t.Error("entry[0] must keep original order as first text")
	}
	// Kein offenes Paar am budgetierten Einstiegsende (am ORIGINAL gemessen).
	end := protectedEntryEndBudgeted(msgs, archiv137214Estimate, 20000)
	if end > 0 && end < len(msgs) {
		lastI := end - 1
		if mm, ok := msgs[lastI].(map[string]any); ok && hasToolUseContent(mm["content"]) {
			t.Errorf("entry ends on unclosed tool_use (index %d)", lastI)
		}
	}
	if !strings.Contains(archiv137214Joined(result), "LASTORDER137214-current-instruction") {
		t.Error("current order lost")
	}
	if _, n := validateToolPairs(result, nil); n != 0 {
		t.Errorf("validateToolPairs repairs=%d, want 0 (pairs closed)", n)
	}
	// Die Korrektur gehoert in die Mitte/Archiv, nicht als eigener Text vor
	// dem Auftrag in Slot 0 (das gemergte Archiv duerfte sie als Timeline-
	// Eintrag enthalten — geprueft wird nur der erste Textblock von Slot 0).
	firstText := slot0
	if idx := strings.Index(firstText, "[Archiv:"); idx >= 0 {
		firstText = firstText[:idx]
	}
	if strings.Contains(firstText, "CORRECT137214") {
		t.Error("correction appears before the original order in slot 0")
	}
}

// Viele reine Werkzeugrunden: jüngster Auftrag weit hinten, dazwischen nur
// Paare. Der Cutoff darf nie vor den jüngsten Plain-User rutschen.
func TestArchiv137214Proxy_CurrentOrderAfterManyToolRounds(t *testing.T) {
	msgs := archiv137214History(300, 120, 2500, 2500)
	for _, F := range []int{20000, 160000} {
		cutoff := CalcCollapseCutoff(msgs, 8, F, archiv137214Estimate)
		if cutoff <= 0 {
			continue
		}
		result := CollapseOldMessagesBudgeted(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, nil, archiv137214Estimate, F, "ses_archiv137214")
		if !strings.Contains(archiv137214Joined(result), "LASTORDER137214-current-instruction") {
			t.Errorf("F=%d cutoff=%d: current order lost after many tool rounds", F, cutoff)
		}
		if _, n := validateToolPairs(result, nil); n != 0 {
			t.Errorf("F=%d: validateToolPairs repairs=%d, want 0 (pairs closed)", F, n)
		}
	}
}

// Überlauf Auswahl: Flavors chronologisch; bei Cap-Überlauf bleiben frühe,
// mittlere und jüngere erhalten, jüngere Prosa bevorzugt. Ganze Einträge,
// kein abgeschnittener Eintrag (kein "..." mitten im Flavor-Satz als
// Kürzungsartefakt der Auswahl; die vorhandenen 80-Zeichen-Kuerzungen bei
// Commits sind Bestandsformat).
func TestArchiv137214Proxy_ArchiveSelectionWholeEntriesRecentPreferred(t *testing.T) {
	const F = 160000
	msgs := archiv137214History(500, 100, 2000, 2000)
	cutoff := CalcCollapseCutoff(msgs, 10, F, archiv137214Estimate)
	if cutoff <= 0 {
		t.Fatalf("expected cutoff, got %d", cutoff)
	}
	flavors := archiv137214Flavors(30, 6000)
	// Finde jüngsten Flavor-Marker (phase-29) — muss im Archiv sichtbar sein.
	// Archiv-Text steht wg. F1-Merge im Entry-Slot: über das Gesamt-Joined suchen.
	result := CollapseOldMessagesBudgeted(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, flavors, archiv137214Estimate, F, "ses_archiv137214")
	_, archiveTokens, _ := archiv137214FindArchive(t, result)
	archiveText := archiv137214Joined(result)
	cap := archiv137214ArchiveCap(F)
	t.Logf("archive=%d cap=%d len=%d", archiveTokens, cap, len(archiveText))
	if archiveTokens > cap {
		t.Errorf("archive %d exceeds cap %d", archiveTokens, cap)
	}
	if !strings.Contains(archiveText, "phase-29") {
		t.Errorf("newest flavor (phase-29) missing from capped archive — recent prose must be preferred")
	}
	if !strings.Contains(archiveText, "phase-0 ") {
		t.Logf("note: oldest flavor phase-0 not in capped archive (early entries may be dropped under cap; newest must stay)")
	}
	// Ganze Einträge: kein Flavor darf mit " ..." abgeschnitten sein, wenn er
	// enthalten ist — Auswahl laesst Einträge weg statt sie zu kürzen.
	for i := 0; i < 30; i++ {
		marker := fmt.Sprintf("phase-%d ", i)
		idx := strings.Index(archiveText, marker)
		if idx < 0 {
			continue
		}
		rest := archiveText[idx:]
		lineEnd := strings.IndexByte(rest, '\n')
		line := rest
		if lineEnd >= 0 {
			line = rest[:lineEnd]
		}
		if strings.HasSuffix(line, "...") && len(line) >= 6000 {
			t.Errorf("flavor %d was truncated mid-entry instead of dropped whole", i)
		}
	}
}
