package claimtypes

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/carsteneu/yesmem/internal/verify/engine"
)

// pushMarkerRe matches [PUSH: <status token>].
var pushMarkerRe = regexp.MustCompile(`\[PUSH:([^\]\[]*)\]`)

// pushStatusValues are the report values of a [PUSH] marker that name a
// delivery decision instead of a branch: the run declined to push. Like the
// merge status tokens they name no ref the verifier could derive.
var pushStatusValues = map[string]bool{
	"no": true, "none": true, "-": true,
}

// MatchPush parses the push marker.
//
// An empty body stays a claim. The marker was written, and dropping it would
// turn a malformed line into an absent one: the report would read as "no
// delivery class" and send the agent to the template instead of to the line it
// got wrong.
func MatchPush(line string) []engine.Claim {
	var claims []engine.Claim
	for _, match := range pushMarkerRe.FindAllStringSubmatch(line, -1) {
		claims = append(claims, engine.Claim{Kind: "push", Push: trimQuotes(match[1])})
	}
	return claims
}

// CheckPush judges a [PUSH: <token>] claim.
//
// A status token states that the run did not push. The verifier cannot prove
// that negative from the repository: a branch missing from the local origin
// refs may be published all the same. The verdict therefore stays unverifiable
// and the caller's policy decides, exactly as with the merge status tokens — a
// --no-push run would otherwise be blocked by the very claim that describes it
// honestly.
//
// Any other value names no verifiable form. The only provable statement about a
// push is [BRANCH: <name>], which the verifier derives; a bare branch name here
// would read as a checked push that nobody checked.
func CheckPush(claim engine.Claim, _ *engine.Ctx) engine.Verdict {
	value := strings.TrimSpace(claim.Push)
	if pushStatusValues[strings.ToLower(value)] {
		return engine.Unverifiable(fmt.Sprintf("the claim names no push to check: %q", value))
	}
	return engine.Unverifiable(fmt.Sprintf(
		"%q is not a push status; a pushed branch is reported with [BRANCH: <name>], "+
			"a declined push with [PUSH: no]", value)).WithClass(engine.ClassDefect)
}
