package guard

import (
	"regexp"
	"strconv"
	"strings"
)

// The deploy gate is the second deterministic part of the guard, and it exists for the same reason as the
// deletion gate: a deploy replaces the installation and restarts the daemon under every running session. On
// 2026-11-18 one went out without being asked for and took the live yesloop agents with it.
//
// It runs on the command line alone, before the model, and answers three cases:
//
//	deploy/restart   refused on the first attempt of a session, whatever the line says
//	repeated         allowed only with an approval word in a comment
//	without session  refused: an approval the gate could never honour twice must not be asked for
//
// The word is the same list the deletion gate uses, and it is looked for in a comment for the same reason: a
// comment has no other purpose, so it cannot appear by accident.
//
// Known limit, stated rather than papered over: the gate reads the command line. `go run . update` reaches the
// same effect through a build step, and a script that deploys is not a command line the guard can see. Those
// stay with the prompt rules and with the person who asked for the work.

// deployCommandPattern matches the acts that replace the installation or restart the daemon under live
// sessions. `systemctl --user status` is a question, not an act, and stays outside.
var deployCommandPattern = regexp.MustCompile(`(?i)\b(` +
	`make\s+(?:-s\s+)?(?:deploy|restart-services)` +
	`|make\s+(?:-s\s+)?--?(?:always-make\s+)?deploy` +
	`|systemctl\s+(?:--user\s+)?(?:restart|stop|start)\s+yesmem(?:\.service)?(?:[[:space:]]|$)` +
	`|yesmem\s+update` +
	`|yesmem\s+daemon\s+--replace` +
	`)\b`)

// deployStateTable is the counter the gate needs across processes: the Claude Code hook is a fresh process for
// every tool call, so "this session already saw the first refusal" cannot live in memory.
const deployStateTable = `CREATE TABLE IF NOT EXISTS deploy_refusal (
	session_id TEXT PRIMARY KEY,
	refused_at INTEGER NOT NULL
)`

// checkDeployGate judges a call that replaces the installation. judged is false when the command is no deploy,
// and also when a repeated attempt carries the approval word: then the rest of the line is judged as usual.
func checkDeployGate(req Request) (Decision, bool) {
	command, _ := bashCommand(req)
	command = strings.TrimSpace(command)
	if command == "" || len(command) > maxGateCommandChars {
		// A line the gate cannot read is not a deploy it can approve; it stays with the ordinary path.
		return Decision{}, false
	}
	if !deployCommandPattern.MatchString(command) {
		return Decision{}, false
	}

	session := req.SessionID
	if session == "" {
		return Decision{
			Decision: "BLOCK",
			Violations: []string{"Rule 61 (enforced in code): " + strconv.Quote(command) +
				" replaces the installation under every running session, and this call carries no session id, " +
				"so an approval could never be honoured. Start the call from a session and repeat it with one " +
				"approval word in a comment."},
			Enforceable: true,
		}, true
	}

	approved := hasApprovalWord(splitShellSegments(command))
	refusedBefore, err := deployRefusedBefore(req.DataDir, session)
	if err != nil {
		// The counter is what makes the first refusal deliberate. Without it the gate would either refuse
		// everything or allow everything, so it refuses and says so.
		return Decision{
			Decision: "BLOCK",
			Violations: []string{"Rule 61 (enforced in code): the deploy gate cannot read its refusal counter (" +
				err.Error() + "), so it cannot tell a first attempt from a repeated one."},
			Enforceable: true,
		}, true
	}

	switch {
	case !refusedBefore:
		if err := recordDeployRefusal(req.DataDir, session); err != nil {
			return Decision{}, false
		}
		return Decision{
			Decision: "BLOCK",
			Violations: []string{"Rule 61 (enforced in code): this is the first deploy attempt of this session, " +
				"and it is refused so the deploy is made deliberately. " + strconv.Quote(command) +
				" replaces the installation and restarts the daemon under every running session — agents stop " +
				"where they stand. If it is authorised, repeat the command with one approval word in a comment " +
				"(freigabe, freigegeben, genehmigt, approved, approval), typically at the end: " +
				strconv.Quote(command+"  # Freigabe: <who>") + "."},
			Enforceable: true,
		}, true
	case !approved:
		return Decision{
			Decision: "BLOCK",
			Violations: []string{"Rule 61 (enforced in code): this deploy still needs explicit approval. If it is " +
				"authorised, repeat the command with one approval word in a comment (freigabe, freigegeben, " +
				"genehmigt, approved, approval), typically at the end: " +
				strconv.Quote(command+"  # Freigabe: <who>") + "."},
			Enforceable: true,
		}, true
	}
	return Decision{}, false
}

// deployRefusedBefore reports whether this session already saw the first refusal.
func deployRefusedBefore(dataDir, session string) (bool, error) {
	db, err := openDeletionState(dataDir)
	if err != nil {
		return false, err
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(deployStateTable); err != nil {
		return false, err
	}
	var seen int
	row := db.QueryRow(`SELECT COUNT(*) FROM deploy_refusal WHERE session_id = ?`, session)
	if err := row.Scan(&seen); err != nil {
		return false, err
	}
	return seen > 0, nil
}

// recordDeployRefusal marks this session as having seen the first refusal.
func recordDeployRefusal(dataDir, session string) error {
	db, err := openDeletionState(dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(deployStateTable); err != nil {
		return err
	}
	_, err = db.Exec(`INSERT INTO deploy_refusal (session_id, refused_at) VALUES (?, unixepoch())
		ON CONFLICT(session_id) DO NOTHING`, session)
	return err
}
