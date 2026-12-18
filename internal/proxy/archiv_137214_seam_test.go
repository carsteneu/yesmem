package proxy

import (
	"strings"
	"testing"
	"time"
)

// Phase-5 F1 (consequence): consecutive-user alternation at the archive
// seam. OpenAI-shaped history with parallel tool batches must not emit
// user(entry) -> user(archive) adjacency.

func TestArchiv137214Proxy_NoConsecutiveUserAtArchiveSeam(t *testing.T) {
	const F = 160000
	msgs := []any{
		archiv137214TextMsg("system", "sys"),
		archiv137214TextMsg("user", "ENTRY137214-A4-original-order "+strings.Repeat("e", 800)),
		archiv137214ToolUseMsg("toolu_p1", "Read"),
		archiv137214ToolResultMsg("toolu_p1", strings.Repeat("r", 4000)),
	}
	for i := 0; i < 300; i++ {
		id := "toolu_seq"
		_ = id
		msgs = append(msgs,
			archiv137214ToolUseMsg("toolu_seq", "Read"),
			archiv137214ToolResultMsg("toolu_seq", strings.Repeat("s", 6000)),
		)
	}
	msgs = append(msgs,
		archiv137214TextMsg("user", "LASTORDER137214-current-instruction "+strings.Repeat("l", 2000)),
		archiv137214ToolUseMsg("toolu_last2", "Read"),
		archiv137214ToolResultMsg("toolu_last2", strings.Repeat("r", 2000)),
	)
	cutoff := CalcCollapseCutoff(msgs, 10, F, archiv137214Estimate)
	if cutoff <= 0 {
		t.Fatalf("expected cutoff, got %d", cutoff)
	}
	result := CollapseOldMessagesBudgeted(msgs, msgs, cutoff, time.Time{}, time.Time{}, nil, nil, archiv137214Estimate, F, "ses_archiv137214")
	joined := archiv137214Joined(result)
	if !strings.Contains(joined, "ENTRY137214-A4-original-order") {
		t.Fatal("entry lost")
	}
	if !strings.Contains(joined, "[Archiv:") {
		t.Fatal("archive missing")
	}
	for i := 1; i < len(result); i++ {
		prev, _ := result[i-1].(map[string]any)
		curr, _ := result[i].(map[string]any)
		if prev != nil && curr != nil && prev["role"] == curr["role"] {
			// F1 is about the archive SEAM: a separate archive user block
			// directly after the entry tail. Original-history consecutive
			// users (parallel batches already merged upstream by the
			// client) are not introduced by the collapse; only flag a
			// pair where the second message IS the archive block or the
			// first carries the merged archive text.
			if strings.Contains(archiv137214MessageText(result[i]), "[Archiv:") {
				t.Errorf("separate archive block at %d directly after %v (F1 seam)", i, prev["role"])
			}
			if strings.Contains(archiv137214MessageText(result[i-1]), "[Archiv:") && curr["role"] == "user" {
				t.Errorf("user directly after merged-archive entry at %d,%d (F1 seam)", i-1, i)
			}
		}
	}
	if !strings.Contains(joined, "LASTORDER137214-current-instruction") {
		t.Error("current order lost")
	}
}
