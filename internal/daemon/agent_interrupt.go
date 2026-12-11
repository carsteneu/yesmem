package daemon

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/carsteneu/yesmem/internal/opencode"
	"github.com/carsteneu/yesmem/internal/storage"
)

// An opencode session lives in the opencode server, not in the TUI process the
// daemon started. A stop that only signals the process therefore leaves the
// session working (incident 18.10.2026: a session ran ~70 minutes and made six
// commits after its TUI was killed). These constants bound the answer to that:
// the session is interrupted through the service API, and its subagent sessions
// with it.

// stopInterruptTimeout bounds one interrupt pass — the session and its children.
// It does NOT bound the service lookup: opencodeV2Service() -> FirstLiveService
// takes no context and caps each registration probe at probeTimeout (1s), the
// same bounded probe the residual read already pays. A caller that stops a whole
// tree therefore resolves the client once and hands it to every call, so the
// lookup is paid once per pass and not once per session.
//
// The budget is deliberately small: the heartbeat stops agents inside the
// supervision tick, whose goroutine also carries relay delivery, crash recovery
// and restart decisions. A service that accepts the connection and then stalls
// costs this budget per stopped session, and no more.
const stopInterruptTimeout = 1500 * time.Millisecond

// interruptChildLimit is how many children one level of the tree may return. A
// session with more subagents than this is a runaway, and the residual probe
// still reports that work continues.
const interruptChildLimit = 1000

// maxInterruptDepth bounds the child walk. Subagents nest (an agent that spawns
// agents), but the daemon interrupts one stop at a time and the service holds
// the sessions of a single machine, so four levels cover the trees a loop
// creates without letting a malformed parent link turn into a cycle.
const maxInterruptDepth = 4

// stopInterruptPassBudget caps one whole pass — stop_all_agents and the cascade.
// Each session keeps its own stopInterruptTimeout (derived from the pass), so a
// single stalled call cannot eat the pass; this is the ceiling that keeps a
// stalled service from costing 1.5s per session of a long list inside the
// supervision tick.
const stopInterruptPassBudget = 10 * time.Second

func stopInterruptPassContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), stopInterruptPassBudget)
}

// stopInterruptResolver resolves the service at most once per stop pass. The
// lookup probes every registered service (FirstLiveService, up to 1s per
// stalled registration), so a pass that stops a tree must not repeat it per
// session — and a pass over agents that have no opencode session must not pay
// it at all, which is why the result is fetched lazily.
func stopInterruptResolver() func() *opencode.Client {
	var client *opencode.Client
	resolved := false
	return func() *opencode.Client {
		if !resolved {
			client, resolved = opencodeV2Service(), true
		}
		return client
	}
}

// interruptAgentSession asks the service to stop the backend session of a and
// returns what the stop reports as session_interrupted: nil when the agent has
// no opencode session (the key is then absent), true/false after a call the
// service answered, and "error: ..." when it could not be reached.
//
// resolve comes from stopInterruptResolver: one lookup per stop pass, none for
// an agent that has no opencode session. parent is the pass's context: the pass
// caps the whole run (stopInterruptPassContext), this call adds its own
// stopInterruptTimeout on top, and the child walk stays inside both.
//
// It is called regardless of whether the caller keeps the residual report: an
// interrupt is the stop itself, not a probe — the same reason the SIGTERM
// escalation is not gated on the report. A failure here never prevents the
// process signals; the caller records it and carries on.
func (h *Handler) interruptAgentSession(parent context.Context, resolve func() *opencode.Client, a storage.Agent) any {
	if a.Backend != "opencode" || a.OpencodeSessionID == "" {
		return nil
	}
	client := resolve()
	if client == nil {
		// A v1-only install has no v2 registration at all — there is no service in
		// which to interrupt anything, and recording a failure on every stop of such
		// an install would be a permanent false alarm. Registrations that exist but
		// do not answer are a real gap and stay an error.
		if home, err := os.UserHomeDir(); err == nil && len(opencode.DiscoverServices(home)) == 0 {
			return nil
		}
		return "error: no live opencode service"
	}
	ctx, cancel := context.WithTimeout(parent, stopInterruptTimeout)
	defer cancel()
	interrupted, err := client.InterruptSession(ctx, a.OpencodeSessionID)
	if err != nil {
		// safeAgentText: the service body is untrusted text that ends up in the
		// response an orchestrator reads and in the daemon log.
		log.Printf("[stop_agent] agent %s (%s) session %s: interrupt failed: %s",
			safeAgentText(a.ID), safeAgentText(a.Section), safeAgentText(a.OpencodeSessionID), safeAgentText(err.Error()))
		return "error: " + safeAgentText(err.Error())
	}
	log.Printf("[stop_agent] agent %s (%s) session %s: interrupt confirmed=%v",
		safeAgentText(a.ID), safeAgentText(a.Section), safeAgentText(a.OpencodeSessionID), interrupted)
	h.interruptChildSessions(ctx, client, a.OpencodeSessionID, 0)
	return interrupted
}

// interruptChildSessions interrupts the subagent sessions below parentID,
// depth-first, inside the budget of the parent's interrupt pass. The service's
// interrupt stops one session and leaves the tree running, so a stopped parent
// would otherwise leave its review agents working — the same defect one level
// down.
//
// Failures per child are logged and do not abort the walk: the parent's
// interrupt already landed, and stopping as many children as reachable is the
// point.
func (h *Handler) interruptChildSessions(ctx context.Context, client *opencode.Client, parentID string, depth int) {
	if depth >= maxInterruptDepth {
		log.Printf("[stop_agent] session %s: child tree deeper than %d levels — not walking further",
			safeAgentText(parentID), maxInterruptDepth)
		return
	}
	children, err := client.ChildSessions(ctx, parentID, interruptChildLimit)
	if err != nil {
		// An unreadable child list is not a stop failure: the session itself was
		// interrupted, and the residual probe still reports activity that continues.
		log.Printf("[stop_agent] session %s: child sessions unreadable: %s", safeAgentText(parentID), safeAgentText(err.Error()))
		return
	}
	for _, child := range children {
		// A self-link would recurse on the same id; the service never returns one,
		// but the walk must not depend on that.
		if child.ID == "" || child.ID == parentID {
			continue
		}
		interrupted, err := client.InterruptSession(ctx, child.ID)
		if err != nil {
			log.Printf("[stop_agent] child session %s of %s: interrupt failed: %s",
				safeAgentText(child.ID), safeAgentText(parentID), safeAgentText(err.Error()))
			continue
		}
		log.Printf("[stop_agent] child session %s of %s: interrupt confirmed=%v",
			safeAgentText(child.ID), safeAgentText(parentID), interrupted)
		h.interruptChildSessions(ctx, client, child.ID, depth+1)
	}
}
