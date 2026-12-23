package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pruneFixture is a cloned repo with five occupied slots, each in a different state that
// prune must tell apart.
type pruneFixture struct {
	root  string
	slots map[string]string
}

// newPruneFixture occupies slots with these branches:
//
//	merged    pushed, merged into main with a merge commit
//	squashed  pushed, squash-merged into main, then deleted on the remote
//	open      pushed, not merged
//	fresh     never pushed
//	dirty     pushed and merged, but the slot has an untracked file
func newPruneFixture(t *testing.T) *pruneFixture {
	t.Helper()

	root := cloneRepo(t)
	f := &pruneFixture{root: root, slots: map[string]string{}}

	for _, branch := range []string{"merged", "squashed", "open", "fresh", "dirty"} {
		stdout, stderr, code := runWT(t, root, "go", branch)
		if code != 0 {
			t.Fatalf("wt go %s: exit=%d stderr=%q", branch, code, stderr)
		}
		f.slots[branch] = assertSingleLinePath(t, stdout)
	}

	for _, branch := range []string{"merged", "squashed", "open", "fresh", "dirty"} {
		commitFile(t, f.slots[branch], branch+"-1.txt")
	}
	commitFile(t, f.slots["squashed"], "squashed-2.txt")

	for _, branch := range []string{"merged", "squashed", "open", "dirty"} {
		runGit(t, f.slots[branch], "push", "-u", "origin", branch)
	}

	remote := runGit(t, filepath.Join(root, "main"), "remote", "get-url", "origin")
	work := filepath.Join(t.TempDir(), "work")
	runGit(t, filepath.Dir(work), "clone", remote, work)

	runGit(t, work, "merge", "--no-ff", "-m", "merge merged", "origin/merged")
	runGit(t, work, "merge", "--no-ff", "-m", "merge dirty", "origin/dirty")
	runGit(t, work, "merge", "--squash", "origin/squashed")
	runGit(t, work, "commit", "-m", "squashed (#1)")
	runGit(t, work, "push", "origin", "main")
	runGit(t, work, "push", "origin", "--delete", "squashed")

	if err := os.WriteFile(filepath.Join(f.slots["dirty"], "scratch.txt"), []byte("wip\n"), 0o644); err != nil {
		t.Fatalf("writing scratch file: %v", err)
	}

	return f
}

func commitFile(t *testing.T, dir, name string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644); err != nil {
		t.Fatalf("writing %s: %v", name, err)
	}
	runGit(t, dir, "add", name)
	runGit(t, dir, "commit", "-m", "add "+name)
}

func (f *pruneFixture) assertOnBranch(t *testing.T, branch string) {
	t.Helper()

	head := runGit(t, f.slots[branch], "rev-parse", "--abbrev-ref", "HEAD")
	if head != branch {
		t.Fatalf("slot for %s is on %q, want it untouched on %q", branch, head, branch)
	}
}

func (f *pruneFixture) assertReleased(t *testing.T, branch string) {
	t.Helper()

	head := runGit(t, f.slots[branch], "rev-parse", "--abbrev-ref", "HEAD")
	if head != "HEAD" {
		t.Fatalf("slot for %s is on %q, want detached HEAD", branch, head)
	}
}

func (f *pruneFixture) branchExists(t *testing.T, branch string) bool {
	t.Helper()

	out := runGit(t, f.root, "branch", "--list", branch)
	return strings.TrimSpace(out) != ""
}

func TestPrune(t *testing.T) {
	t.Run("dry run reports without changing anything", func(t *testing.T) {
		f := newPruneFixture(t)

		stdout, stderr, code := runWT(t, f.root, "prune", "--dry-run")
		if code != 0 {
			t.Fatalf("wt prune --dry-run: exit=%d stderr=%q", code, stderr)
		}
		if stdout != "" {
			t.Fatalf("wt prune wrote to stdout: %q", stdout)
		}

		for _, want := range []string{"never pushed", "not merged", "merged, but dirty"} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("stderr missing %q:\n%s", want, stderr)
			}
		}

		for branch := range f.slots {
			f.assertOnBranch(t, branch)
		}
	})

	t.Run("without a terminal the prompt aborts", func(t *testing.T) {
		f := newPruneFixture(t)

		_, stderr, code := runWT(t, f.root, "prune")
		if code != 2 {
			t.Fatalf("wt prune: exit=%d, want 2; stderr=%q", code, stderr)
		}

		for branch := range f.slots {
			f.assertOnBranch(t, branch)
		}
	})

	t.Run("yes releases merged and squashed slots only", func(t *testing.T) {
		f := newPruneFixture(t)

		_, stderr, code := runWT(t, f.root, "prune", "--yes")
		if code != 0 {
			t.Fatalf("wt prune --yes: exit=%d stderr=%q", code, stderr)
		}

		f.assertReleased(t, "merged")
		f.assertReleased(t, "squashed")
		f.assertOnBranch(t, "open")
		f.assertOnBranch(t, "fresh")
		f.assertOnBranch(t, "dirty")

		if !f.branchExists(t, "merged") || !f.branchExists(t, "squashed") {
			t.Fatalf("branches were deleted without --delete-branch")
		}
	})

	t.Run("delete-branch removes released branches", func(t *testing.T) {
		f := newPruneFixture(t)

		_, stderr, code := runWT(t, f.root, "prune", "--yes", "--delete-branch")
		if code != 0 {
			t.Fatalf("wt prune --yes --delete-branch: exit=%d stderr=%q", code, stderr)
		}

		if f.branchExists(t, "merged") || f.branchExists(t, "squashed") {
			t.Fatalf("merged branches still exist after --delete-branch")
		}
		if !f.branchExists(t, "open") || !f.branchExists(t, "dirty") {
			t.Fatalf("unmerged or skipped branches were deleted")
		}
	})

	t.Run("branch tracking the default branch is not merged", func(t *testing.T) {
		root := cloneRepo(t)

		stdout, stderr, code := runWT(t, root, "go", "holder")
		if code != 0 {
			t.Fatalf("wt go holder: exit=%d stderr=%q", code, stderr)
		}
		slot := assertSingleLinePath(t, stdout)
		runGit(t, slot, "checkout", "-b", "tracking", "--track", "origin/main")

		_, stderr, code = runWT(t, root, "prune", "--yes", "--delete-branch")
		if code != 0 {
			t.Fatalf("wt prune --yes --delete-branch: exit=%d stderr=%q", code, stderr)
		}

		if head := runGit(t, slot, "rev-parse", "--abbrev-ref", "HEAD"); head != "tracking" {
			t.Fatalf("slot is on %q, want it untouched on tracking; stderr=%q", head, stderr)
		}
	})

	t.Run("tag named like the branch does not hide unmerged commits", func(t *testing.T) {
		root := cloneRepo(t)

		stdout, stderr, code := runWT(t, root, "go", "v2")
		if code != 0 {
			t.Fatalf("wt go v2: exit=%d stderr=%q", code, stderr)
		}
		slot := assertSingleLinePath(t, stdout)

		commitFile(t, slot, "v2-1.txt")
		runGit(t, slot, "push", "-u", "origin", "refs/heads/v2")
		runGit(t, slot, "tag", "v2", "origin/main")

		_, stderr, code = runWT(t, root, "prune", "--yes", "--delete-branch")
		if code != 0 {
			t.Fatalf("wt prune --yes --delete-branch: exit=%d stderr=%q", code, stderr)
		}

		if head := runGit(t, slot, "symbolic-ref", "HEAD"); head != "refs/heads/v2" {
			t.Fatalf("slot is on %q, want it untouched on refs/heads/v2; stderr=%q", head, stderr)
		}
	})
}
