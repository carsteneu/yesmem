package guard

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// shellBlockLine is a project rule that carries its own matcher:
//
//  1000. shell-block: ^npm publish
//
// The number is the rule the model may cite, the text after the keyword is a Go
// regular expression matched against the shell command.
var shellBlockLine = regexp.MustCompile(`(?m)^[ \t]*(\d+)\.[ \t]*shell-block:[ \t]*(.+?)[ \t]*$`)

// shellBlockRule is one compiled line of a project's own shell guard.
type shellBlockRule struct {
	Number  int
	Pattern string
	expr    *regexp.Regexp
}

// shellBlockPatterns reads the project's own shell guards out of its rule text.
//
// A line is skipped, never guessed, when its number lies below the reserved floor
// (such a line is prose, and the model is told so) or when its pattern does not
// compile. Both cases are returned as problems: a guard that silently stops
// guarding is worse than one that was never written.
func shellBlockPatterns(projectRules string) ([]shellBlockRule, []string) {
	if strings.TrimSpace(projectRules) == "" {
		return nil, nil
	}
	var rules []shellBlockRule
	var problems []string
	for _, match := range shellBlockLine.FindAllStringSubmatch(projectRules, -1) {
		number, err := strconv.Atoi(match[1])
		if err != nil || number < projectRuleNumberFloor {
			problems = append(problems, fmt.Sprintf(
				"rule %s: shell-block sits below the reserved numbering and is ignored", match[1]))
			continue
		}
		pattern := strings.TrimSpace(match[2])
		expr, err := regexp.Compile(pattern)
		if err != nil {
			problems = append(problems, fmt.Sprintf(
				"rule %d: shell-block pattern does not compile and is ignored: %v", number, err))
			continue
		}
		rules = append(rules, shellBlockRule{Number: number, Pattern: pattern, expr: expr})
	}
	return rules, problems
}

// shellCommand is the text a project's shell guard matches: the command for Bash,
// the code for REPL, nothing for a tool the guard does not run. It is deliberately
// not describe(): that line is written for the model and carries a prefix, and a
// project's "^npm publish" would never match it.
func shellCommand(req Request) string {
	switch canonicalTool(req.Tool) {
	case "Bash":
		var bash struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(req.ToolInput, &bash) == nil {
			return bash.Command
		}
	case "REPL":
		var repl struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(req.ToolInput, &repl) == nil {
			return repl.Code
		}
	}
	return ""
}

// shellBlockNotice attaches the reason a project's shell guard stayed silent to a
// decision that let the call through. A pattern that does not compile is dropped
// on purpose — a typo must not stop the session — but a guard that quietly stops
// guarding is worse than one that was never written, so the drop travels with the
// answer.
func shellBlockNotice(req Request, decision Decision) Decision {
	if decision.Decision != "PASS" {
		return decision
	}
	if _, problems := shellBlockPatterns(projectBlockBody(req.Rules)); len(problems) > 0 {
		notice := "shell-block ignored: " + strings.Join(problems, "; ")
		if decision.Detail == "" {
			return Decision{Decision: decision.Decision, Detail: notice}
		}
		decision.Detail = strings.TrimSpace(decision.Detail) + "; " + notice
	}
	return decision
}

// checkShellBlock is the project's own shell guard, asked before the model and
// answered by the project's word alone. It reads the deviations only: a standard
// rule states what every installation must do, and a repository must not be able
// to widen or narrow that from its own file.
func checkShellBlock(req Request) (Decision, bool) {
	projectRules := projectBlockBody(req.Rules)
	if strings.TrimSpace(projectRules) == "" {
		return Decision{}, false
	}
	rules, _ := shellBlockPatterns(projectRules)
	if len(rules) == 0 {
		return Decision{}, false
	}
	command := shellCommand(req)
	if command == "" {
		return Decision{}, false
	}
	for _, rule := range rules {
		if !rule.expr.MatchString(command) {
			continue
		}
		return Decision{
			Decision: "BLOCK",
			Violations: []string{fmt.Sprintf(
				"rule %d forbids this command: shell-block %q matches %q",
				rule.Number, rule.Pattern, excerpt(command, maxArgChars))},
			Enforceable: true,
		}, true
	}
	return Decision{}, false
}
