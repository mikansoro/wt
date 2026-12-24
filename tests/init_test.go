package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitLayout(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "repo")

	stdout, stderr, code := runWT(t, parent, "init", "-b", "trunk", "repo")
	if code != 0 {
		t.Fatalf("wt init -b trunk repo: exit=%d stderr=%q", code, stderr)
	}
	if stdout != "" {
		t.Fatalf("wt init wrote to stdout: %q", stdout)
	}

	contents, err := os.ReadFile(filepath.Join(dir, ".git"))
	if err != nil {
		t.Fatalf("reading .git file: %v", err)
	}
	if got := strings.TrimSpace(string(contents)); got != "gitdir: ./.bare" {
		t.Fatalf(".git file contents = %q, want %q", got, "gitdir: ./.bare")
	}

	mainDir := filepath.Join(dir, "main")
	if head := runGit(t, mainDir, "rev-parse", "--abbrev-ref", "HEAD"); head != "trunk" {
		t.Fatalf("main is on %q, want trunk", head)
	}
	if out := runGit(t, mainDir, "status", "--porcelain"); out != "" {
		t.Fatalf("main status --porcelain not empty: %q", out)
	}
	if count := runGit(t, mainDir, "rev-list", "--count", "HEAD"); count != "1" {
		t.Fatalf("trunk has %s commits, want 1", count)
	}
	if files := runGit(t, mainDir, "ls-tree", "-r", "HEAD"); files != "" {
		t.Fatalf("first commit is not empty: %q", files)
	}

	requireSlots(t, dir, slotRange(1, 6)...)

	for _, slot := range slotRange(1, 6) {
		head := runGit(t, filepath.Join(dir, slot), "rev-parse", "--abbrev-ref", "HEAD")
		if head != "HEAD" {
			t.Fatalf("%s: expected detached HEAD, got branch %q", slot, head)
		}
	}

	if n := len(readWTState(t, dir).Slots); n != 6 {
		t.Fatalf("wt.json has %d slots, want 6", n)
	}

	if remotes := runGit(t, dir, "remote"); remotes != "" {
		t.Fatalf("wt init without --remote added remotes: %q", remotes)
	}
}

func TestInitRepoIsUsable(t *testing.T) {
	dir := t.TempDir()

	_, stderr, code := runWT(t, dir, "init", "-b", "main", "--slots", "2")
	if code != 0 {
		t.Fatalf("wt init in place: exit=%d stderr=%q", code, stderr)
	}

	requireSlots(t, dir, slotRange(1, 2)...)

	stdout, stderr, code := runWT(t, filepath.Join(dir, "main"), "go", "feat-new")
	if code != 0 {
		t.Fatalf("wt go feat-new: exit=%d stderr=%q", code, stderr)
	}
	slot := assertSingleLinePath(t, stdout)

	if head := runGit(t, slot, "rev-parse", "--abbrev-ref", "HEAD"); head != "feat-new" {
		t.Fatalf("slot is on %q, want feat-new", head)
	}

	stdout, stderr, code = runWT(t, dir, "list")
	if code != 0 || !strings.Contains(stdout, "feat-new") {
		t.Fatalf("wt list: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	_, stderr, code = runWT(t, dir, "release", "--yes", "feat-new")
	if code != 0 {
		t.Fatalf("wt release --yes feat-new: exit=%d stderr=%q", code, stderr)
	}
}

func TestInitRemote(t *testing.T) {
	base := t.TempDir()
	runGit(t, base, "init", "--bare", "-b", "main", "remote.git")

	_, stderr, code := runWT(t, base, "init", "-b", "main", "--remote", "remote.git", "repo")
	if code != 0 {
		t.Fatalf("wt init --remote: exit=%d stderr=%q", code, stderr)
	}

	dir := filepath.Join(base, "repo")
	mainDir := filepath.Join(dir, "main")

	want := resolvePath(t, filepath.Join(base, "remote.git"))
	if got := resolvePath(t, runGit(t, dir, "remote", "get-url", "origin")); got != want {
		t.Fatalf("origin url = %q, want %q", got, want)
	}

	if refs := runGit(t, filepath.Join(base, "remote.git"), "for-each-ref"); refs != "" {
		t.Fatalf("wt init pushed to the remote: %q", refs)
	}

	runGit(t, mainDir, "push", "-u", "origin", "main")

	if ref := runGit(t, mainDir, "rev-parse", "--abbrev-ref", "main@{upstream}"); ref != "origin/main" {
		t.Fatalf("main upstream = %q, want origin/main", ref)
	}
}

func TestInitRefusesNonEmptyDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("keep\n"), 0o644); err != nil {
		t.Fatalf("writing notes.txt: %v", err)
	}

	_, stderr, code := runWT(t, dir, "init")
	if code != 1 || !strings.Contains(stderr, "not empty") {
		t.Fatalf("wt init in non-empty dir: exit=%d, want 1; stderr=%q", code, stderr)
	}

	requireNotExists(t, filepath.Join(dir, ".bare"))
	requireNotExists(t, filepath.Join(dir, ".git"))
}

func TestInitRejectsBadArguments(t *testing.T) {
	parent := t.TempDir()

	_, stderr, code := runWT(t, parent, "init", "--slots", "0", "zero")
	if code != 1 || !strings.Contains(stderr, "between 1 and") {
		t.Fatalf("wt init --slots 0: exit=%d, want 1; stderr=%q", code, stderr)
	}
	requireNotExists(t, filepath.Join(parent, "zero"))

	_, stderr, code = runWT(t, parent, "init", "-b", "bad..name", "badbranch")
	if code != 1 {
		t.Fatalf("wt init -b bad..name: exit=%d, want 1; stderr=%q", code, stderr)
	}
}

// brokenSigningEnv turns commit signing on with a signer that always fails, which makes
// the first commit fail after the bare repo already exists.
var brokenSigningEnv = []string{
	"GIT_CONFIG_COUNT=2",
	"GIT_CONFIG_KEY_0=commit.gpgsign",
	"GIT_CONFIG_VALUE_0=true",
	"GIT_CONFIG_KEY_1=gpg.program",
	"GIT_CONFIG_VALUE_1=false",
}

func TestInitFailureLeavesNothingBehind(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "repo")

	_, stderr, code := runWTEnv(t, parent, brokenSigningEnv, "init", "-b", "main", "repo")
	if code != 1 {
		t.Fatalf("wt init with a failing signer: exit=%d, want 1; stderr=%q", code, stderr)
	}
	requireNotExists(t, dir)

	_, stderr, code = runWT(t, parent, "init", "-b", "main", "repo")
	if code != 0 {
		t.Fatalf("wt init retry: exit=%d stderr=%q", code, stderr)
	}
	requireSlots(t, dir, slotRange(1, 6)...)
}

func TestInitFailureInPlaceKeepsDirectory(t *testing.T) {
	dir := t.TempDir()

	_, stderr, code := runWTEnv(t, dir, brokenSigningEnv, "init", "-b", "main")
	if code != 1 {
		t.Fatalf("wt init with a failing signer: exit=%d, want 1; stderr=%q", code, stderr)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading %s: %v", dir, err)
	}
	if len(entries) != 0 {
		t.Fatalf("failed wt init left %d entries behind, first is %q", len(entries), entries[0].Name())
	}
}

func TestInitRemoteSetsOriginHead(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "repo")

	_, stderr, code := runWT(t, parent, "init", "-b", "main", "--remote", "/nonexistent/remote.git", "repo")
	if code != 0 {
		t.Fatalf("wt init --remote: exit=%d stderr=%q", code, stderr)
	}

	if ref := runGit(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD"); ref != "refs/remotes/origin/main" {
		t.Fatalf("origin/HEAD = %q, want refs/remotes/origin/main", ref)
	}

	stdout, stderr, code := runWT(t, filepath.Join(dir, "main"), "go", "feat-new")
	if code != 0 {
		t.Fatalf("wt go feat-new: exit=%d stderr=%q", code, stderr)
	}
	assertSingleLinePath(t, stdout)
}
