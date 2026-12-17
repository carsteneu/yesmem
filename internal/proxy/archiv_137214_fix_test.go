package proxy

import (
	"strings"
	"testing"
	"time"
)

// Phase-5-Fixes nach Cold-Review (Stufe 3):
// F1: erreichbare Oversized-Form (langer Verlauf) muss Diagnose liefern,
//     nicht still über Budget bleiben.
// F2: Walk-Retreat darf keine invertierte/leere Archiv-Range erzeugen.

func TestArchiv137214Proxy_ReachableOversizedDiagnosed(t *testing.T) {
	const F = 160000
	// Erster Auftrag 180k > F, danach langer Verlauf -> cutoff > 0 erreichbar.
	msgs := archiv137214History(180000, 200, 2000, 2000)
	cutoff := CalcCollapseCutoff(msgs, 10, F, archiv137214Estimate)
	t.Logf("reachable oversized: cutoff=%d tokens=%d", cutoff, archiv137214Tokens(msgs))
	result := CollapseOldMessagesBudgeted(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, nil, archiv137214Estimate, F, "ses_archiv137214")
	diag, over := DiagnoseCollapseHonesty(result, archiv137214Estimate, F)
	if !strings.Contains(archiv137214Joined(result), "ENTRY137214-A4-original-order") {
		t.Fatal("oversized original order lost")
	}
	if over {
		t.Logf("diagnosis: kind=%s final=%d budget=%d entryTokens=%d entryEnd=%d", diag.Kind, diag.FinalTokens, diag.Budget, diag.EntryTokens, diag.EntryEnd)
		if diag.Kind != "oversized-entry" && diag.Kind != "over-budget" {
			t.Errorf("unknown diagnosis kind %q", diag.Kind)
		}
		if diag.EntryTokens == 0 {
			t.Error("diagnosis without entry measurement")
		}
	} else {
		// Ehrlicher Zustand: innerhalb Budget UND Auftrag erhalten.
		if archiv137214Tokens(result) > F {
			t.Error("final above budget but DiagnoseCollapseHonesty reports ok")
		}
	}
	if !strings.Contains(archiv137214Joined(result), "LASTORDER137214-current-instruction") {
		t.Error("current order lost in reachable oversized case")
	}
}

func TestArchiv137214Proxy_NoEmptyArchiveRange(t *testing.T) {
	// Slack bis an den Einstieg: Retreat darf nie eine leere Range rendern.
	for _, F := range []int{20000, 50000, 160000} {
		msgs := archiv137214History(500, 60, 2000, 2000)
		cutoff := CalcCollapseCutoff(msgs, 6, F, archiv137214Estimate)
		if cutoff <= 0 {
			continue
		}
		result := CollapseOldMessagesBudgeted(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, nil, archiv137214Estimate, F, "ses_archiv137214")
		for _, m := range result {
			tx := archiv137214MessageText(m)
			if strings.Contains(tx, "(0 msgs)") {
				t.Errorf("F=%d: empty archive range rendered: %q", F, tx[:min(120, len(tx))])
			}
		}
	}
}
