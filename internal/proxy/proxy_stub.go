package proxy

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// runStubCycle executes the full stub pipeline: strip reminders, compress context,
// stubify, compact, collapse, narrative, re-expand. Used by both sawtooth and legacy paths.
// decayIdx is this thread's own request clock (DecayTracker.Tick), the unit the
// decay ages are measured in; reqIdx stays the proxy-wide counter for logging.
func (s *Server) runStubCycle(messages []any, req map[string]any, reqIdx, decayIdx int, proj string, projDir string, threadID string, overhead int, totalTokens int, userQuery string, isRetryReq bool) StubResult {
	// Get annotations snapshot
	s.mu.RLock()
	annSnapshot := make(map[string]string, len(s.annotations))
	for k, v := range s.annotations {
		annSnapshot[k] = v
	}
	s.mu.RUnlock()

	// Get pivot moments from daemon (cached, best-effort)
	pivotTexts := s.getPivotMoments()

	// Update narrative before stubbing (skip on retry)
	if !isRetryReq {
		narrative := s.getNarrative(threadID)
		narrative.Update(messages)
		if len(pivotTexts) > 0 {
			narrative.SetPivotMoments(pivotTexts)
		}
	}

	// Strip redundant system-reminders from older messages (biggest token saver)
	messages = StripReminders(messages)

	// Strip old skill hints from previous turns (before cache calculation)
	messages = stripSkillHints(messages)

	// Calculate stub threshold for messages
	estimateFn := TokenEstimateFunc(func(jsonText string) int {
		return s.countTokens(jsonText)
	})
	model, _ := req["model"].(string)
	stubThreshold := s.effectiveTokenThreshold(threadID, model) - overhead
	if stubThreshold < 30000 {
		stubThreshold = 30000
	}

	// Phase 0: Drop old thinking blocks, compress old tool_results (see CompressContext)
	compressResult := CompressContext(messages, s.cfg.KeepRecent, threadID, estimateFn)
	if compressResult.TokensSaved > 0 {
		s.logger.Printf("[req %d] COMPRESS: %d thinking dropped, %d tool_results compressed, ~%dk tokens saved",
			reqIdx, compressResult.ThinkingDropped, compressResult.ToolResultsCompressed, compressResult.TokensSaved/1000)
	}

	// === Phase 1: Budget-based cutoff ===
	// Calculate how many tokens we have for message content.
	// The target must stay below the trigger threshold of this model: a floor
	// above it (e.g. global floor 400k with a sonnet threshold of 180k) makes
	// every next request invalidate the prefix it just froze and re-collapse.
	tokenFloor := s.cfg.TokenMinimumThreshold
	maxFloor := stubThreshold * 80 / 100
	if tokenFloor == 0 || tokenFloor > maxFloor {
		tokenFloor = maxFloor
	}
	// Budget so the API-actual after the collapse lands near tokenFloor.
	// The measured actual/estimate ratio of the thread corrects a systematic
	// undercount; it replaces the old stored "injection delta", which in fact
	// held the previous cycle's collapse saving.
	contentBudget := s.collapseContentBudget(threadID, tokenFloor, overhead)
	s.logger.Printf("[req %d] FLOOR: tokenFloor=%dk, overhead=%dk, estimateFactor=%.2f, contentBudget=%dk",
		reqIdx, tokenFloor/1000, overhead/1000, s.estimateFactor(threadID), contentBudget/1000)

	// Skills and rules are injected after the collapse and were not part of the
	// walk, so they pushed the rendered request past tokenFloor. Reserve their
	// cost here; the same blocks are reused below without another RPC.
	var skillBlocks []skillBlock
	var formattedRules string
	if CalcCollapseCutoff(messages, s.cfg.KeepRecent, contentBudget, estimateFn) > 0 {
		skillBlocks = s.buildSkillBlocksForThread(daemonProject(proj, projDir), threadID)
		if isFeatureEnabled(&s.cfg, model, "rules_reminder") {
			if rb := s.peekRulesAfterCollapse(threadID, daemonProject(proj, projDir)); rb != "" {
				formattedRules = s.formatRulesReminder(rb, daemonProject(proj, projDir), false)
			}
		}
		reserve := s.countMessageTokens(skillInjectionMessages(skillBlocks))
		if formattedRules != "" {
			reserve += s.countTokens("\n" + formattedRules)
		}
		if reserve > 0 {
			contentBudget -= reserve
			if contentBudget < minContentBudget {
				contentBudget = minContentBudget
			}
			s.logger.Printf("[req %d] RESERVE: skills+rules=%dk, contentBudget=%dk", reqIdx, reserve/1000, contentBudget/1000)
		}
	}

	// Calculate cutoff: walk from recent→old until budget exhausted.
	// On the sawtooth path the decision is held per thread (YM-411): the budget
	// moves with the measured estimate factor, and a boundary that walks
	// backwards re-opens a tool pair the previous request had collapsed.
	cutoff, cutoffHeld := s.collapseCutoffFor(threadID, messages, contentBudget, estimateFn)
	s.logger.Printf("[req %d] BUDGET-SPLIT: len(msgs)=%d, budget=%dk, cutoff=%d held=%t",
		reqIdx, len(messages), contentBudget/1000, cutoff, cutoffHeld)

	// === Phase 2: Collapse everything before cutoff into archive ===
	finalMessages := messages
	var stubResult StubResult

	// Fetch relevant learnings (used by both Collapse and Compress-only path)
	var archiveLearnings []ArchiveLearning
	var archiveFlavors []ArchiveSessionFlavor
	// Query daemon for actual session start from DB (handles resumed sessions correctly)
	sessionStart := time.Now().Add(-24 * time.Hour)
	if threadID != "" {
		if raw, err := s.queryDaemon("get_session_start", map[string]any{"session_id": threadID}); err == nil && raw != nil {
			var resp struct {
				StartedAt string `json:"started_at"`
			}
			if json.Unmarshal(raw, &resp) == nil && resp.StartedAt != "" {
				if t, err := time.Parse(time.RFC3339, resp.StartedAt); err == nil {
					sessionStart = t.Add(-24 * time.Hour)
				}
			}
		}
	}
	{
		// Fetch learnings — resolve project_short via daemon (handles renames/moves)
		resolveResult, _ := s.queryDaemon("resolve_project", map[string]any{"project_dir": projDir})
		projShort := proj
		if resolveResult != nil {
			var resolved struct {
				ProjectShort string `json:"project_short"`
			}
			if json.Unmarshal(resolveResult, &resolved) == nil && resolved.ProjectShort != "" {
				projShort = resolved.ProjectShort
			}
		}
		result, err := s.queryDaemon("get_learnings_since", map[string]any{
			"project": daemonProject(projShort, projDir),
			"since":   sessionStart.Format(time.RFC3339),
			"limit":   20,
		})
		if err != nil {
			s.logger.Printf("[req %d] learnings fetch failed: %v", reqIdx, err)
		} else if result != nil {
			var items []struct {
				Category  string `json:"category"`
				Content   string `json:"content"`
				CreatedAt string `json:"created_at"`
			}
			if json.Unmarshal(result, &items) == nil {
				for _, item := range items {
					ts, _ := time.Parse(time.RFC3339, item.CreatedAt)
					archiveLearnings = append(archiveLearnings, ArchiveLearning{
						Category:  item.Category,
						Content:   item.Content,
						CreatedAt: ts,
					})
				}
			}
		}

		// Fetch session flavors from other sessions (grouped by session_id)
		flavorResult, err := s.queryDaemon("get_session_flavors_since", map[string]any{
			"project": daemonProject(projShort, projDir),
			"since":   sessionStart.Format(time.RFC3339),
			"limit":   20,
		})
		if err != nil {
			s.logger.Printf("[req %d] flavors fetch failed: %v", reqIdx, err)
		} else if flavorResult != nil {
			var items []struct {
				SessionFlavor string `json:"session_flavor"`
				CreatedAt     string `json:"created_at"`
				SessionID     string `json:"session_id"`
			}
			if json.Unmarshal(flavorResult, &items) == nil {
				for _, item := range items {
					archiveFlavors = append(archiveFlavors, ArchiveSessionFlavor{
						Flavor:    item.SessionFlavor,
						CreatedAt: item.CreatedAt,
						SessionID: item.SessionID,
					})
				}
			}
		}

		// Fetch ALL flavors for the CURRENT session (not grouped - shows phase evolution)
		if threadID != "" {
			currentFlavorResult, err := s.queryDaemon("get_session_flavors_for_session", map[string]any{
				"session_id": threadID,
			})
			if err != nil {
				s.logger.Printf("[req %d] current session flavors fetch failed: %v", reqIdx, err)
			} else if currentFlavorResult != nil {
				var items []struct {
					SessionFlavor string `json:"session_flavor"`
					CreatedAt     string `json:"created_at"`
					SessionID     string `json:"session_id"`
				}
				if json.Unmarshal(currentFlavorResult, &items) == nil && len(items) > 0 {
					// The session timeline supersedes the grouped summary; A–B–A is three phases.
					archiveFlavors = archiveFlavors[:0]
					for _, item := range items {
						archiveFlavors = append(archiveFlavors, ArchiveSessionFlavor{
							Flavor:    item.SessionFlavor,
							CreatedAt: item.CreatedAt,
							SessionID: item.SessionID,
						})
					}
				}
			}
		}

		// Fetch pulse learnings (CC recaps) and merge into timeline
		pulseResult, err := s.queryDaemon("get_pulse_learnings_since", map[string]any{
			"project": daemonProject(projShort, projDir),
			"since":   sessionStart.Format(time.RFC3339),
			"limit":   20,
		})
		if err != nil {
			s.logger.Printf("[req %d] pulse fetch failed: %v", reqIdx, err)
		} else if pulseResult != nil {
			var items []struct {
				Content   string `json:"content"`
				CreatedAt string `json:"created_at"`
				SessionID string `json:"session_id"`
			}
			if json.Unmarshal(pulseResult, &items) == nil {
				for _, item := range items {
					archiveFlavors = append(archiveFlavors, ArchiveSessionFlavor{
						Flavor:    "[recap] " + item.Content,
						CreatedAt: item.CreatedAt,
						SessionID: item.SessionID,
					})
				}
			}
		}

		// Sort merged timeline chronologically
		sort.SliceStable(archiveFlavors, func(i, j int) bool {
			return archiveFlavors[i].CreatedAt < archiveFlavors[j].CreatedAt
		})
	}

	if cutoff > 0 {
		beforeLen := len(finalMessages)
		finalMessages = CollapseOldMessagesBudgeted(finalMessages, messages, cutoff, sessionStart, time.Now(), archiveLearnings, archiveFlavors, estimateFn, contentBudget, threadID)
		// Honest diagnosis on the real path: never treat cutoff>=0 as
		// success. Whether the middle collapsed or the oversized entry
		// was kept whole, the final measured payload decides.
		if diag, over := DiagnoseCollapseHonesty(finalMessages, estimateFn, contentBudget); over {
			s.logger.Printf("[req %d] ARCHIV-DIAGNOSE: kind=%s final=%d budget=%d entry=%d/%d — kept whole, no silent cut", reqIdx, diag.Kind, diag.FinalTokens, diag.Budget, diag.EntryTokens, diag.EntryEnd)
		}
		s.logger.Printf("[req %d] COLLAPSE: %d -> %d messages (learnings=%d flavors=%d proj=%s since=%s)", reqIdx, beforeLen, len(finalMessages), len(archiveLearnings), len(archiveFlavors), journalToken(proj), sessionStart.Format(time.RFC3339))

		// Re-inject active skills after archive block (Option B)
		if len(skillBlocks) > 0 {
			finalMessages = injectSkillsAfterArchive(finalMessages, skillBlocks)
			s.logger.Printf("%s[req %d] COLLAPSE: re-injected %d skill blocks after archive%s", colorBlue, reqIdx, len(skillBlocks), colorReset)
		}

		// Re-inject rules after collapse (counter reset, immediate injection)
		if formattedRules != "" {
			if rulesBlock := s.rulesInjectAfterCollapse(threadID, daemonProject(proj, projDir)); rulesBlock != "" {
				// Keep the reminder with the last user message even when it contains only tool results.
				finalMessages = injectAssociativeContext(finalMessages, formattedRules, true)
				s.logger.Printf("%s[req %d] COLLAPSE: re-injected rules reminder%s", colorBlue, reqIdx, colorReset)
			}
		}

		// Analyze fixation in collapsed messages and persist ratio
		analysis := AnalyzeFixation(messages[:cutoff])
		if analysis.Ratio > 0 {
			s.logger.Printf("%s[req %d] FIXATION: ratio=%.1f%% (%d/%d msgs, %d total)%s",
				colorOrange, reqIdx, analysis.Ratio*100, analysis.FixationMessages, cutoff, analysis.TotalMessages, colorReset)
			go s.persistFixationRatio(threadID, analysis.Ratio)
		}
	} else {
		// Inject learnings even without collapse (compress-only path)
		if len(archiveLearnings) > 0 && compressResult.ToolResultsCompressed > 0 {
			var sb strings.Builder
			sb.WriteString("[Metamemory: relevant learnings from this session]\n")
			for _, l := range archiveLearnings {
				content := l.Content
				if len(content) > 120 {
					content = content[:120] + "..."
				}
				content = strings.ReplaceAll(content, "\n", " ")
				fmt.Fprintf(&sb, "  [%s, %s] %s\n", strings.ToUpper(l.Category), l.CreatedAt.Format("15:04"), content)
			}
			// Append as system-context in the first user message's content
			injectMetamemoryBlock(finalMessages, sb.String())
			s.logger.Printf("[req %d] METAMEMORY: injected %d learnings (compress-only path)", reqIdx, len(archiveLearnings))
		}

		// Fallback: if no collapse needed but still over threshold, use StubifyWithTotal
		// Use actual-based totalTokens for threshold check instead of re-counting
		if totalTokens > stubThreshold {
			dt := s.decayFor(threadID)
			dt.SetPinnedPaths(s.getNarrative(threadID).ActivePaths())
			stubResult = StubifyWithTotal(messages, stubThreshold, s.cfg.KeepRecent, decayIdx, annSnapshot, pivotTexts, estimateFn, totalTokens, dt)
			finalMessages = stubResult.Messages
			s.logger.Printf("[req %d] STUBIFY fallback: %d stubs, %dk→%dk",
				reqIdx, stubResult.StubCount, stubResult.TokensBefore/1000, stubResult.TokensAfter/1000)
		}
	}

	// Narrative inject removed: narrative is now part of the cached briefing text
	// (see composeBriefingText in proxy_briefing.go). ReplaceSystemBlock per
	// request burned the system-prefix cache because narrative content drifts
	// between stub cycles. Baking narrative into the briefing turn-pair keeps
	// the injected bytes stable until sawtooth triggers invalidateThreadCaches,
	// which calls refreshBriefing → loadBriefing → composeBriefingText and
	// re-renders fresh narrative state into the new cached snapshot.

	// Strip old narrative messages from stream (defensive cleanup for any legacy
	// narrative-as-user-message content that may still live in older sessions).
	finalMessages = StripOldNarratives(finalMessages)

	// Smart re-expansion: restore stubs matching user's query
	finalMessages = s.reexpandStubsFor(finalMessages, s.effectiveTokenThreshold(threadID, model), userQuery, daemonProject(proj, projDir))

	req["messages"] = finalMessages

	// Final TTL upgrade: catch blocks injected after the early-path upgrade (narrative, metamemory)
	if n := NormalizeCacheTTL(req, s.cfg.CacheTTL); n > 0 {
		s.logger.Printf("[req %d %s] cache TTL final pass: %d blocks", reqIdx, journalToken(proj), n)
	}
	if n := EnforceCacheBreakpointLimit(req, maxCacheBreakpoints); n > 0 {
		s.logger.Printf("[req %d %s] prompt cache: trimmed %d surplus breakpoints (final)", reqIdx, journalToken(proj), n)
	}

	// Recalculate actual tokens after all transformations
	actualMsgTokens := s.countMessageTokens(finalMessages)
	actualTotalTokens := actualMsgTokens + overhead
	finalColor := colorLightGreen
	if compressResult.TokensSaved > 0 || cutoff > 0 {
		finalColor = colorGreen
	}
	s.logger.Printf("%s[req %d %s tid=%s] FINAL: %d msgs, %dk msg-tokens, %dk total, compress=-%dk, stubs=%d%s",
		finalColor, reqIdx, journalToken(proj), journalToken(threadID), len(finalMessages),
		actualMsgTokens/1000, actualTotalTokens/1000,
		compressResult.TokensSaved/1000, stubResult.StubCount, colorReset)

	// Record the estimate of the payload we are about to send: the next API
	// response turns it into this thread's actual/estimate ratio.
	if s.sawtoothTrigger != nil {
		s.sawtoothTrigger.SetSentEstimate(threadID, actualTotalTokens)
	}

	// Track archived topics in narrative (skip on retry)
	if stubResult.StubCount > 0 && !isRetryReq {
		topic := extractArchivedTopic(stubResult.Archived, reqIdx)
		if topic != nil {
			s.getNarrative(threadID).AddArchivedTopic(*topic)
		}
	}

	// Record stats for /health endpoint
	s.stats.RecordRequest(stubResult.StubCount, stubResult.TokensBefore, stubResult.TokensAfter)

	return stubResult
}

// minContentBudget is the lower bound for the collapse budget: below it the
// fresh tail would be too small to keep working at all.
const minContentBudget = 10000

// frozenStubFor returns the frozen prefix of a thread, recounting a prefix that
// was restored from persisted state. Such an entry carries the token count of the
// process that froze it — a count from a previous estimator generation after an
// upgrade — and that number becomes the numerator of every following calibration
// sample: with a 658k count for 12 messages the thread's ratio stays pinned at
// ~0.1 long after the counter itself was fixed, and its collapse budget is ten
// times too large in units that are accurate again.
func (s *Server) frozenStubFor(threadID string, messages []any) *FrozenResult {
	if s.frozenStubs == nil {
		return nil
	}
	frozen := s.frozenStubs.Get(threadID, messages)
	if frozen == nil || !frozen.LoadedTokens {
		return frozen
	}
	frozen.Tokens = s.countMessageTokens(frozen.Messages)
	s.frozenStubs.AdoptTokens(threadID, frozen.Tokens)
	return frozen
}

// estimateFactor returns the measured actual/estimate ratio for a thread
// (1.0 when no sample exists yet).
func (s *Server) estimateFactor(threadID string) float64 {
	if s.sawtoothTrigger == nil {
		return 1
	}
	return s.sawtoothTrigger.estimateFactorFor(threadID)
}

// collapseContentBudget returns how many message tokens the collapse may keep
// so that the API-actual after the collapse lands near tokenFloor. The budget
// is expressed in our own estimate units, so a thread whose count runs below
// the API's must get a proportionally smaller budget.
func (s *Server) collapseContentBudget(threadID string, tokenFloor, overhead int) int {
	budget := int(float64(tokenFloor)/s.estimateFactor(threadID)) - overhead
	if budget < minContentBudget {
		budget = minContentBudget
	}
	return budget
}
