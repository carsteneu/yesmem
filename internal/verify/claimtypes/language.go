package claimtypes

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/carsteneu/yesmem/internal/verify/engine"
)

// DefaultLanguages is the language data the quality claims work with when the
// caller brings no catalog of its own.
//
// The data lives in languages.yaml and is compiled in; this function is its gate
// view, every entry except the ones that are only a proposal (node). Every entry
// names its test file pattern and its build-error patterns: without them a test
// file would be mutated and a build failure would be counted as a killed mutant,
// which is the one error a quality claim must never make.
//
// A language is added as data, in the operator's catalog or in a project's
// .yesmem/verify.yaml. Nothing here has to know its name.
func DefaultLanguages() []engine.Language {
	return Catalog{Entries: BuiltinCatalog()}.Languages()
}

// languages is the language data a quality claim works with: the profile's, or
// the defaults when the caller supplied none.
func languages(ctx *engine.Ctx) []engine.Language {
	if len(ctx.Languages) > 0 {
		return ctx.Languages
	}
	return DefaultLanguages()
}

// languageRules is one language with its patterns compiled: the claims run once
// per report, the patterns are compiled once per claim.
type languageRules struct {
	// index is the position in the profile: it is the identity of a language,
	// because two entries may carry the same name.
	index       int
	language    engine.Language
	testFile    []*regexp.Regexp
	buildErrors []*regexp.Regexp
}

func compileLanguages(languages []engine.Language) languageRulesSet {
	compiled := make(languageRulesSet, 0, len(languages))
	for index, language := range languages {
		rules := languageRules{index: index, language: language}
		for _, pattern := range language.TestFilePatterns {
			rules.testFile = append(rules.testFile, regexp.MustCompile(pattern))
		}
		for _, pattern := range language.BuildErrorPatterns {
			rules.buildErrors = append(rules.buildErrors, regexp.MustCompile(pattern))
		}
		compiled = append(compiled, rules)
	}
	return compiled
}

// forFile picks the language that covers a path by its extension.
//
// No fallback: a file no profile covers is reported by the claim, never guessed
// into one language or another.
func (set languageRulesSet) forFile(name string) (languageRules, bool) {
	extension := strings.ToLower(filepath.Ext(name))
	for _, rules := range set {
		for _, candidate := range rules.language.Extensions {
			if extension == strings.ToLower(candidate) {
				return rules, true
			}
		}
	}
	return languageRules{}, false
}

type languageRulesSet []languageRules

// isTestFile reports whether a path names a test file of this language.
func (r languageRules) isTestFile(name string) bool {
	base := filepath.Base(name)
	for _, pattern := range r.testFile {
		if pattern.MatchString(base) {
			return true
		}
	}
	return false
}

// showsBuildFailure reports whether an output is a failed build rather than a
// failing test.
func (r languageRules) showsBuildFailure(output string) bool {
	for _, pattern := range r.buildErrors {
		if pattern.MatchString(output) {
			return true
		}
	}
	return false
}
