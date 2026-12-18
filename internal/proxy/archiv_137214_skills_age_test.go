package proxy

import (
	"fmt"
	"sync/atomic"
	"testing"
)

// A3 (#137214) — age is derived from history position, not from counting
// skill calls: the round of an activation = number of user messages
// before it (tool-result rounds included). Ordinary Read/Edit result
// rounds age a skill out; an identical retry/rescan derives the same
// position and changes nothing, also after >100 rounds; an explicit
// reactivation (new tool-call id at a later position) refreshes the
// stamp without any re-injection; the late sync reuses the same
// derivation and never counts again. Rank is read from the tracker.

func TestArchiv137214_OrdinaryRoundsAgeOutSkillAtWindow(t *testing.T) {
	var calls int64
	s := archivSkillsServer(t, &calls)
	const threadID = "ses_archiv137214_green_age100"
	proj := "/home/tester/memory/yesmem"

	// Round 1: explicit activation of archiv-alpha.
	hist := []any{
		archivUser("start"), archivAnthropicSkillMsg("tu_age_alpha", "archiv-alpha"),
	}
	s.observeSkillRound(hist, threadID)

	// 99 ordinary rounds (user tool_result + assistant read): round 100.
	for i := 0; i < 99; i++ {
		hist = archivHist(hist, i)
		s.observeSkillRound(hist, threadID)
	}
	if got := s.skillTracker.skillTurn(threadID); got != 100 {
		t.Fatalf("skillTurn at 99 ordinary rounds = %d, want 100", got)
	}
	if got := archivBlockNames(s.buildSkillBlocksForThread(proj, threadID)); fmt.Sprint(got) != "[archiv-alpha]" {
		t.Fatalf("at round 100 selection = %v, want [archiv-alpha] (still inside window)", got)
	}

	// One more ordinary round: round 101 — alpha (round 1) leaves the
	// 100-round window exactly.
	hist = archivHist(hist, 99)
	s.observeSkillRound(hist, threadID)
	if got := s.skillTracker.skillTurn(threadID); got != 101 {
		t.Fatalf("skillTurn = %d, want 101", got)
	}
	if got := archivBlockNames(s.buildSkillBlocksForThread(proj, threadID)); len(got) != 0 {
		t.Fatalf("at round 101 selection = %v, want [] (aged out)", got)
	}

	// Identical rescan of the full history must not resurrect it.
	for i := 0; i < 5; i++ {
		s.observeSkillRound(hist, threadID)
	}
	if got := archivBlockNames(s.buildSkillBlocksForThread(proj, threadID)); len(got) != 0 {
		t.Fatalf("after identical rescan selection = %v, want [] (no resurrection)", got)
	}
	if got := s.skillTracker.activationTurn(threadID, "archiv-alpha"); got != 1 {
		t.Errorf("alpha stamp = %d, want 1 (position-derived, never refreshed by rescan)", got)
	}
}

func TestArchiv137214_IdenticalRetryDoesNotAdvanceOrRefresh(t *testing.T) {
	var calls int64
	s := archivSkillsServer(t, &calls)
	const threadID = "ses_archiv137214_green_retry"

	hist := []any{
		archivUser("start"), archivAnthropicSkillMsg("tu_retry_alpha", "archiv-alpha"),
	}
	s.observeSkillRound(hist, threadID)
	turnAfter := s.skillTracker.skillTurn(threadID)

	for i := 0; i < 150; i++ {
		s.observeSkillRound(hist, threadID)
	}
	if got := s.skillTracker.skillTurn(threadID); got != turnAfter {
		t.Errorf("skillTurn after 150 identical retries = %d, want %d", got, turnAfter)
	}
	if got := s.skillTracker.activationTurn(threadID, "archiv-alpha"); got != 1 {
		t.Errorf("alpha stamp = %d, want 1", got)
	}
}

func TestArchiv137214_ExplicitReactivationRanksFirst(t *testing.T) {
	var calls int64
	s := archivSkillsServer(t, &calls)
	const threadID = "ses_archiv137214_green_reactivate"
	proj := "/home/tester/memory/yesmem"

	hist := []any{
		archivUser("one"), archivAnthropicSkillMsg("tu_react_alpha_1", "archiv-alpha"),
	}
	s.observeSkillRound(hist, threadID)
	hist = append(hist, archivUser("two"), archivAnthropicSkillMsg("tu_react_beta_1", "archiv-beta"))
	s.observeSkillRound(hist, threadID)
	// Explicit reactivation of alpha at a later position, fresh id.
	hist = append(hist, archivUser("three"), archivAnthropicSkillMsg("tu_react_alpha_2", "archiv-alpha"))
	s.observeSkillRound(hist, threadID)

	want := []string{"archiv-alpha", "archiv-beta"}
	got := s.skillTracker.selectionForThread(threadID, s.skillTracker.skillTurn(threadID))
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("selectionForThread = %v, want %v (reactivation ranks first)", got, want)
	}
	if got := archivBlockNames(s.buildSkillBlocksForThread(proj, threadID)); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("buildSkillBlocksForThread = %v, want %v", got, want)
	}
	count := 0
	for _, n := range got {
		if n == "archiv-alpha" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("archiv-alpha selections = %d, want 1", count)
	}
	if got := s.skillTracker.activationTurn(threadID, "archiv-alpha"); got != 3 {
		t.Errorf("alpha stamp = %d, want 3 (third user round)", got)
	}
}

func TestArchiv137214_RescanAfterManyActivationsIsStable(t *testing.T) {
	var calls int64
	s := archivSkillsServer(t, &calls)
	const threadID = "ses_archiv137214_green_rescan"
	proj := "/home/tester/memory/yesmem"

	var hist []any
	for i := 0; i < 150; i++ {
		hist = append(hist,
			archivUser(fmt.Sprintf("u%d", i)),
			archivAnthropicSkillMsg(fmt.Sprintf("tu_rescan_%03d", i), fmt.Sprintf("archiv-skill-%03d", i)),
		)
	}
	s.observeSkillRound(hist, threadID)
	turn := s.skillTracker.skillTurn(threadID)
	if turn != 150 {
		t.Fatalf("skillTurn = %d, want 150", turn)
	}
	before := archivBlockNames(s.buildSkillBlocksForThread(proj, threadID))

	// Identical full-history rescans (same positions) change nothing.
	for i := 0; i < 10; i++ {
		s.observeSkillRound(hist, threadID)
	}
	if got := s.skillTracker.skillTurn(threadID); got != turn {
		t.Errorf("skillTurn after rescans = %d, want %d", got, turn)
	}
	if got := archivBlockNames(s.buildSkillBlocksForThread(proj, threadID)); fmt.Sprint(got) != fmt.Sprint(before) {
		t.Fatalf("selection after rescans = %v, want %v", got, before)
	}
	// Newest three rounds win (rounds 148,149,150), newest first.
	want := []string{"archiv-skill-149", "archiv-skill-148", "archiv-skill-147"}
	if fmt.Sprint(before) != fmt.Sprint(want) {
		t.Fatalf("selection = %v, want %v", before, want)
	}
}

func TestArchiv137214_ThreadIsolationOfRoundsAndSelection(t *testing.T) {
	var calls int64
	s := archivSkillsServer(t, &calls)
	const threadA = "ses_archiv137214_green_iso_a"
	const threadB = "ses_archiv137214_green_iso_b"

	histA := []any{
		archivUser("one"), archivAnthropicSkillMsg("tu_iso_green_a1", "archiv-alpha"),
		archivUser("two"), archivAnthropicSkillMsg("tu_iso_green_b1", "archiv-beta"),
	}
	s.observeSkillRound(histA, threadA)
	turnA := s.skillTracker.skillTurn(threadA)

	var histB []any
	for i := 0; i < 60; i++ {
		histB = append(histB,
			archivUser(fmt.Sprintf("b%d", i)),
			archivOpenAISkillMsg(fmt.Sprintf("call_iso_green_b_%02d", i), "archiv-b-skill"),
		)
		s.observeSkillRound(histB, threadB)
	}
	if got := s.skillTracker.skillTurn(threadA); got != turnA {
		t.Errorf("thread A skillTurn = %d after B volume, want %d", got, turnA)
	}
	selA := archivNameSet(s.skillTracker.selectionForThread(threadA, turnA))
	if len(selA) != 2 || !selA["archiv-alpha"] || !selA["archiv-beta"] {
		t.Errorf("thread A selection = %v, want exactly {archiv-alpha, archiv-beta}", selA)
	}
	if s.skillTracker.isActive(threadA, "archiv-b-skill") {
		t.Error("thread B skill leaked into thread A")
	}
}

// The late sync must not count again: it reuses the same derivation, so a
// request observed pre-collapse and synced afterwards keeps identical
// rounds/stamps and injects nothing for the already-active skills; an
// identical resync also loads nothing (0 RPCs). Only names that were
// never observed are loaded by a sync (first-seen path, see
// TestArchiv137214_LateSyncLoadsUnobserved).
func TestArchiv137214_LateSyncDoesNotCountAgain(t *testing.T) {
	var calls int64
	s := archivSkillsServer(t, &calls)
	const threadID = "ses_archiv137214_green_sync"
	proj := "/home/tester/memory/yesmem"

	hist := []any{
		archivUser("one"), archivAnthropicSkillMsg("tu_sync_1", "archiv-alpha"),
		archivUser("two"), archivOpenAISkillMsg("call_sync_2", "archiv-beta"),
	}
	s.observeSkillRound(hist, threadID) // pre-collapse observation (A4 wiring)
	turnObserved := s.skillTracker.skillTurn(threadID)
	alphaStamp := s.skillTracker.activationTurn(threadID, "archiv-alpha")

	if got := s.syncSkillActivations(hist, proj, threadID); got != "" {
		t.Fatalf("late sync after pre-collapse observation returned %q, want \"\" (already active, no recount, no re-injection)", got)
	}
	if got := s.skillTracker.skillTurn(threadID); got != turnObserved {
		t.Errorf("skillTurn after late sync = %d, want %d (no recount)", got, turnObserved)
	}
	if got := s.skillTracker.activationTurn(threadID, "archiv-alpha"); got != alphaStamp {
		t.Errorf("alpha stamp after late sync = %d, want %d", got, alphaStamp)
	}

	atomic.StoreInt64(&calls, 0)
	if got := s.syncSkillActivations(hist, proj, threadID); got != "" {
		t.Errorf("identical resync returned %q, want \"\"", got)
	}
	if n := atomic.LoadInt64(&calls); n != 0 {
		t.Errorf("identical resync RPCs = %d, want 0", n)
	}
}

// First-seen path: a sync WITHOUT a preceding pre-collapse observation
// loads the newly active skills once and stamps them; an identical resync
// afterwards loads nothing and changes neither round nor stamp.
func TestArchiv137214_LateSyncLoadsUnobserved(t *testing.T) {
	var calls int64
	s := archivSkillsServer(t, &calls)
	const threadID = "ses_archiv137214_green_sync_first"
	proj := "/home/tester/memory/yesmem"

	hist := []any{
		archivUser("one"), archivAnthropicSkillMsg("tu_syncfirst_1", "archiv-alpha"),
		archivUser("two"), archivOpenAISkillMsg("call_syncfirst_2", "archiv-beta"),
	}
	if got := s.syncSkillActivations(hist, proj, threadID); got == "" {
		t.Fatal("first sync loaded nothing, want injection of the two new skills")
	}
	turn := s.skillTracker.skillTurn(threadID)
	if turn != 2 {
		t.Fatalf("skillTurn after first sync = %d, want 2 (user-message count)", turn)
	}
	if got := s.skillTracker.activationTurn(threadID, "archiv-alpha"); got != 1 {
		t.Errorf("alpha stamp = %d, want 1", got)
	}
	if got := s.skillTracker.activationTurn(threadID, "archiv-beta"); got != 2 {
		t.Errorf("beta stamp = %d, want 2", got)
	}

	atomic.StoreInt64(&calls, 0)
	if got := s.syncSkillActivations(hist, proj, threadID); got != "" {
		t.Errorf("identical resync returned %q, want \"\"", got)
	}
	if n := atomic.LoadInt64(&calls); n != 0 {
		t.Errorf("identical resync RPCs = %d, want 0", n)
	}
	if got := s.skillTracker.skillTurn(threadID); got != turn {
		t.Errorf("skillTurn after resync = %d, want %d", got, turn)
	}
}
