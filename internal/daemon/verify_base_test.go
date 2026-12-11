package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carsteneu/yesmem/internal/verify/claimtypes"
)

// baseFixture builds a repository whose integration line is neither main nor
// master: two lines left a common ancestor, and the branch under test was cut
// from the line that is not the remote's own HEAD. That is the shape that made a
// worktree's diff span a whole migration history.
type baseFixture struct {
	repo   string
	root   string
	origin string // the commit the branch under test was cut from
	head   string
	run    func(dir string, args ...string) string
}

func newBaseFixture(t *testing.T) *baseFixture {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	remote := filepath.Join(root, "remote.git")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(),
		"HOME="+filepath.Join(root, "home"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_DEFAULT_HASH=sha1",
		"GIT_AUTHOR_NAME=Base", "GIT_AUTHOR_EMAIL=base@example.com",
		"GIT_COMMITTER_NAME=Base", "GIT_COMMITTER_EMAIL=base@example.com",
	)
	if err := os.MkdirAll(filepath.Join(root, "home"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(dir, name, body string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	run(root, "git", "init", "-q", "--bare", remote)
	run(repo, "git", "init", "-q", "-b", "master")
	write(repo, "common.txt", "base\n")
	run(repo, "git", "add", "-A")
	run(repo, "git", "commit", "-q", "-m", "common ancestor")
	common := run(repo, "git", "rev-parse", "HEAD")

	// The far line: many files, none of them in the plan.
	run(repo, "git", "checkout", "-q", "-b", "masterline")
	for _, name := range []string{"m1.txt", "m2.txt", "m3.txt", "m4.txt"} {
		write(repo, name, "master line\n")
	}
	run(repo, "git", "add", "-A")
	run(repo, "git", "commit", "-q", "-m", "master line work")

	// The line the branch is actually cut from.
	run(repo, "git", "checkout", "-q", "-b", "integration", common)
	write(repo, "shared.txt", "integration\n")
	run(repo, "git", "add", "-A")
	run(repo, "git", "commit", "-q", "-m", "integration work")
	origin := run(repo, "git", "rev-parse", "HEAD")

	run(repo, "git", "checkout", "-q", "-b", "topic")
	write(repo, "planned.txt", "the work\n")
	run(repo, "git", "add", "-A")
	run(repo, "git", "commit", "-q", "-m", "the work")
	head := run(repo, "git", "rev-parse", "HEAD")

	run(repo, "git", "remote", "add", "origin", remote)
	run(repo, "git", "push", "-q", "origin", "master", "masterline", "integration", "topic")
	// Deliberately no refs/remotes/origin/HEAD: a clone that never recorded it
	// is the state the loop was in when the base fell back to origin/master.
	run(repo, "git", "fetch", "-q", "origin")

	return &baseFixture{repo: repo, root: root, origin: origin, head: head, run: run}
}

// The base of a worktree is the point the branch left its line, not whichever
// ref happens to be named first. Two candidates with different distances: the
// choice must not depend on the order of the names.
func TestMergeBasePicksTheNearestCandidate(t *testing.T) {
	fixture := newBaseFixture(t)

	base := verifyMergeBase(fixture.repo, "")
	if base != fixture.origin {
		t.Fatalf("base = %s, want the fork point %s", short7(base), short7(fixture.origin))
	}
}

// A project whose integration line is neither main nor master declares it once.
// The declaration comes from the commit, so the report cannot choose it.
func TestMergeBaseHonoursTheProfileDeclaration(t *testing.T) {
	fixture := newBaseFixture(t)
	fixture.run(fixture.repo, "git", "checkout", "-q", "topic")
	write := func(name, body string) {
		path := filepath.Join(fixture.repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".yesmem/verify.yaml", "diff_base: integration\nlanguages:\n  - name: go\n")
	fixture.run(fixture.repo, "git", "add", "-A")
	fixture.run(fixture.repo, "git", "commit", "-q", "-m", "declare the base")
	fixture.head = fixture.run(fixture.repo, "git", "rev-parse", "HEAD")

	if base := verifyMergeBase(fixture.repo, ""); base != fixture.origin {
		t.Fatalf("base without a declaration = %s, want %s", short7(base), short7(fixture.origin))
	}
	profile, found := claimtypes.CommittedProfile(fixture.repo)
	if !found {
		t.Fatal("the committed profile was not read")
	}
	if profile.DiffBase != "integration" {
		t.Fatalf("profile declares %q, want integration", profile.DiffBase)
	}
	if base := verifyMergeBase(fixture.repo, profile.DiffBase); base == fixture.origin {
		t.Fatalf("the declared base was ignored: still the heuristic %s", short7(base))
	}
}

func short7(hash string) string {
	if len(hash) > 7 {
		return hash[:7]
	}
	return hash
}
