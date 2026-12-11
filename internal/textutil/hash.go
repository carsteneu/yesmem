package textutil

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var whitespaceRE = regexp.MustCompile(`\s+`)

// NormalizeForHash normalizes text for content hashing:
// lowercase, collapse all whitespace to single space, trim.
func NormalizeForHash(text string) string {
	lower := strings.ToLower(text)
	collapsed := whitespaceRE.ReplaceAllString(lower, " ")
	return strings.TrimSpace(collapsed)
}

// ContentHash returns the hex-encoded SHA-256 of the normalized text.
func ContentHash(text string) string {
	normalized := NormalizeForHash(text)
	h := sha256.Sum256([]byte(normalized))
	return fmt.Sprintf("%x", h)
}

// BodyDigest is the provenance digest of a CAP.md body. Unlike ContentHash it does
// not fold case or whitespace: inside a bash or python body "$URL" and "$url",
// "True" and "true", are different programs, and a re-indented body is a different
// program too. Only what no parser sees is normalized away — the line endings and
// the trailing newlines an editor leaves behind.
func BodyDigest(body []byte) string {
	normalized := strings.ReplaceAll(string(body), "\r\n", "\n")
	normalized = strings.TrimRight(normalized, "\n")
	h := sha256.Sum256([]byte(normalized))
	return fmt.Sprintf("%x", h)
}

// BodyDigestIgnoringExportArtifacts digests a CAP.md body without the two
// parts a daemon save rewrites on its own: the frontmatter version counter
// and the ## Database section, which the daemon regenerates from the live
// schema. It answers the installer's "same body" question only — the
// stored provenance stays BodyDigest, whose definition every manifest on
// every installation already carries. A version: line outside the leading
// frontmatter block (inside a script body, say) and a ## Database heading
// inside a fenced block are content and keep counting, as does everything
// after the Database section's own heading. The order of a script's
// metadata fields (kind, timeout, sandbox, ...) is an export artifact for
// the same reason: the daemon's writer renders them in a fixed order the
// hand-authored bundle need not share.
func BodyDigestIgnoringExportArtifacts(body []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(stripExportArtifacts(string(body)))))
}

var scriptMetaLineRE = regexp.MustCompile(`^[a-z_][a-z0-9_]*:`)

// canonicalizeScriptMetaOrder sorts each script's metadata field lines by
// field name. Only the block between a ### heading under ## Scripts and the
// following blank line or fence is touched; field values are never altered.
func canonicalizeScriptMetaOrder(lines []string) []string {
	out := make([]string, 0, len(lines))
	inFence := false
	inScripts := false
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
			out = append(out, line)
			continue
		}
		if !inFence && strings.HasPrefix(line, "## ") {
			inScripts = strings.TrimSpace(line) == "## Scripts"
			out = append(out, line)
			continue
		}
		if !inFence && inScripts && strings.HasPrefix(line, "### ") {
			out = append(out, line)
			j := i + 1
			var meta []string
			for ; j < len(lines) && scriptMetaLineRE.MatchString(lines[j]); j++ {
				meta = append(meta, lines[j])
			}
			sort.SliceStable(meta, func(a, b int) bool {
				return meta[a][:strings.IndexByte(meta[a], ':')] < meta[b][:strings.IndexByte(meta[b], ':')]
			})
			out = append(out, meta...)
			i = j - 1
			continue
		}
		out = append(out, line)
	}
	return out
}

func stripExportArtifacts(body string) string {
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	lines := canonicalizeScriptMetaOrder(strings.Split(normalized, "\n"))

	// The frontmatter version line, identified by position: between the
	// opening --- and its closing ---, never merely by appearing early.
	frontmatterEnd := -1
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		for i := 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				frontmatterEnd = i
				break
			}
		}
	}

	out := make([]string, 0, len(lines))
	inFence := false
	dropDatabase := false
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
			if dropDatabase {
				continue
			}
			out = append(out, line)
			continue
		}
		if inFence {
			if !dropDatabase {
				out = append(out, line)
			}
			continue
		}
		if dropDatabase && strings.HasPrefix(line, "## ") {
			dropDatabase = false
		}
		if dropDatabase {
			continue
		}
		if strings.TrimSpace(line) == "## Database" {
			dropDatabase = true
			continue
		}
		if frontmatterEnd > 0 && i > 0 && i < frontmatterEnd && strings.HasPrefix(line, "version:") {
			continue
		}
		out = append(out, line)
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}
