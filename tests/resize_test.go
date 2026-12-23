package integration

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// slotNames returns the slot-N worktrees git reports directly under root, sorted by number.
func slotNames(t *testing.T, root string) []string {
	t.Helper()

	var numbers []int
	for _, w := range namedWorktrees(listWorktrees(t, root)) {
		var n int
		if _, err := fmt.Sscanf(filepath.Base(w.Path), "slot-%d", &n); err != nil {
			continue
		}
		if resolvePath(t, filepath.Dir(w.Path)) == resolvePath(t, root) {
			numbers = append(numbers, n)
		}
	}

	sort.Ints(numbers)

	var names []string
	for _, n := range numbers {
		names = append(names, fmt.Sprintf("slot-%d", n))
	}

	return names
}

func requireSlots(t *testing.T, root string, want ...string) {
	t.Helper()

	got := slotNames(t, root)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("slots = %v, want %v", got, want)
	}
}

func slotRange(from, to int) []string {
	var names []string
	for n := from; n <= to; n++ {
		names = append(names, fmt.Sprintf("slot-%d", n))
	}
	return names
}

func TestCloneSlotsFlag(t *testing.T) {
	remote := newRemote(t)
	parent := t.TempDir()
	dir := filepath.Join(parent, "repo")

	_, stderr, code := runWT(t, parent, "clone", "--slots", "3", remote, dir)
	if code != 0 {
		t.Fatalf("wt clone --slots 3: exit=%d stderr=%q", code, stderr)
	}

	requireSlots(t, dir, slotRange(1, 3)...)

	if n := len(readWTState(t, dir).Slots); n != 3 {
		t.Fatalf("wt.json has %d slots, want 3", n)
	}
}

func TestSlotCountBounds(t *testing.T) {
	remote := newRemote(t)
	parent := t.TempDir()
	root := cloneRepo(t)

	for _, bad := range []string{"0", "65", "-1"} {
		_, stderr, code := runWT(t, parent, "clone", "--slots", bad, remote, filepath.Join(parent, "r"+bad))
		if code != 1 {
			t.Fatalf("wt clone --slots %s: exit=%d, want 1; stderr=%q", bad, code, stderr)
		}

		_, stderr, code = runWT(t, root, "resize", "--", bad)
		if code != 1 || !strings.Contains(stderr, "between 1 and") {
			t.Fatalf("wt resize %s: exit=%d, want 1; stderr=%q", bad, code, stderr)
		}
	}

	_, _, code := runWT(t, root, "resize", "lots")
	if code != 1 {
		t.Fatalf("wt resize lots: exit=%d, want 1", code)
	}

	requireSlots(t, root, slotRange(1, 6)...)
}

func TestResizeGrow(t *testing.T) {
	root := cloneRepo(t)

	_, stderr, code := runWT(t, root, "resize", "8")
	if code != 0 {
		t.Fatalf("wt resize 8: exit=%d stderr=%q", code, stderr)
	}

	requireSlots(t, root, slotRange(1, 8)...)

	for _, w := range namedWorktrees(listWorktrees(t, root)) {
		if strings.HasPrefix(filepath.Base(w.Path), "slot-") && !w.Detached {
			t.Fatalf("%s is not detached after resize", w.Path)
		}
	}

	s := readWTState(t, root)
	for _, name := range []string{"slot-7", "slot-8"} {
		if _, ok := s.Slots[name]; !ok {
			t.Fatalf("wt.json missing %s after grow", name)
		}
	}

	// Seven branches into eight idle slots must never need to reuse an occupied one.
	for _, b := range []string{"feat-a", "feat-b", "feat-c", "feat-d", "feat-e", "feat-f", "feat-g"} {
		_, stderr, code := runWT(t, root, "go", b)
		if code != 0 {
			t.Fatalf("wt go %s: exit=%d stderr=%q", b, code, stderr)
		}
	}

	listOut, _, code := runWT(t, root, "list")
	if code != 0 {
		t.Fatalf("wt list: exit=%d", code)
	}
	if !strings.Contains(listOut, "slot-8") {
		t.Fatalf("wt list missing slot-8:\n%s", listOut)
	}
}

func TestResizeGrowFillsGaps(t *testing.T) {
	root := cloneRepo(t)

	runGit(t, root, "worktree", "remove", "slot-2")
	requireSlots(t, root, "slot-1", "slot-3", "slot-4", "slot-5", "slot-6")

	_, stderr, code := runWT(t, root, "resize", "6")
	if code != 0 {
		t.Fatalf("wt resize 6: exit=%d stderr=%q", code, stderr)
	}

	requireSlots(t, root, slotRange(1, 6)...)
}

func TestResizeNoop(t *testing.T) {
	root := cloneRepo(t)

	_, stderr, code := runWT(t, root, "resize", "6")
	if code != 0 {
		t.Fatalf("wt resize 6: exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr, "already 6 slots") {
		t.Fatalf("stderr = %q, want it to report already 6 slots", stderr)
	}
}

func TestResizeDryRun(t *testing.T) {
	root := cloneRepo(t)
	before := runGit(t, root, "worktree", "list", "--porcelain")

	_, stderr, code := runWT(t, root, "resize", "--dry-run", "8")
	if code != 0 || !strings.Contains(stderr, "would: create slot-7") {
		t.Fatalf("wt resize --dry-run 8: exit=%d stderr=%q", code, stderr)
	}

	_, stderr, code = runWT(t, root, "resize", "--dry-run", "4")
	if code != 0 || !strings.Contains(stderr, "would: remove slot-6") {
		t.Fatalf("wt resize --dry-run 4: exit=%d stderr=%q", code, stderr)
	}

	if after := runGit(t, root, "worktree", "list", "--porcelain"); after != before {
		t.Fatalf("dry run changed worktrees:\nbefore: %s\nafter:  %s", before, after)
	}
}

func TestResizeShrink(t *testing.T) {
	root := cloneRepo(t)

	makeAllSlotsRecentExcept(t, root, "slot-6")
	_, stderr, code := runWT(t, root, "go", "feat-a")
	if code != 0 {
		t.Fatalf("wt go feat-a: exit=%d stderr=%q", code, stderr)
	}

	_, stderr, code = runWT(t, root, "resize", "4")
	if code != 0 {
		t.Fatalf("wt resize 4: exit=%d stderr=%q", code, stderr)
	}

	requireSlots(t, root, slotRange(1, 4)...)
	requireNotExists(t, filepath.Join(root, "slot-5"))
	requireNotExists(t, filepath.Join(root, "slot-6"))

	s := readWTState(t, root)
	for _, name := range []string{"slot-5", "slot-6"} {
		if _, ok := s.Slots[name]; ok {
			t.Fatalf("wt.json still has %s after shrink", name)
		}
	}

	runGit(t, root, "show-ref", "--verify", "refs/heads/feat-a")
}

func TestResizeShrinkRefusesDirtySlotWithoutTTY(t *testing.T) {
	root := cloneRepo(t)

	dirty := filepath.Join(root, "slot-6", "scratch.txt")
	if err := os.WriteFile(dirty, []byte("work in progress\n"), 0o644); err != nil {
		t.Fatalf("writing %s: %v", dirty, err)
	}

	_, stderr, code := runWT(t, root, "resize", "4")
	if code != 2 {
		t.Fatalf("wt resize 4 with dirty slot-6: exit=%d, want 2; stderr=%q", code, stderr)
	}

	requireSlots(t, root, slotRange(1, 6)...)

	if _, err := os.Stat(dirty); err != nil {
		t.Fatalf("dirty file was lost: %v", err)
	}
}

func TestAdoptSlotsFlag(t *testing.T) {
	f := newAdoptFixture(t, "repo.git")

	_, stderr, code := runWT(t, f.base, "adopt", "--slots", "8")
	if code != 0 {
		t.Fatalf("wt adopt --slots 8: exit=%d stderr=%q", code, stderr)
	}

	requireSlots(t, f.base, slotRange(1, 8)...)

	_, stderr, code = runWT(t, f.base, "adopt")
	if code != 0 {
		t.Fatalf("wt adopt (default count): exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr, "nothing to do") {
		t.Fatalf("re-adopt with fewer slots than exist did not report nothing to do:\n%s", stderr)
	}

	requireSlots(t, f.base, slotRange(1, 8)...)
}

func TestShellInitCompletesDynamicSlots(t *testing.T) {
	root := cloneRepo(t)

	_, stderr, code := runWT(t, root, "resize", "8")
	if code != 0 {
		t.Fatalf("wt resize 8: exit=%d stderr=%q", code, stderr)
	}

	script, _, code := runWT(t, root, "shell-init")
	if code != 0 {
		t.Fatalf("wt shell-init: exit=%d", code)
	}

	// Source the emitted bash integration and call the slot lister the completion uses.
	cmd := exec.Command("bash", "-c", script+"\n_wt_slots")
	cmd.Dir = root
	cmd.Env = testEnv()

	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("running _wt_slots: %v", err)
	}

	got := strings.Fields(string(out))
	sort.Slice(got, func(i, j int) bool {
		var a, b int
		_, _ = fmt.Sscanf(got[i], "slot-%d", &a)
		_, _ = fmt.Sscanf(got[j], "slot-%d", &b)
		return a < b
	})

	if want := slotRange(1, 8); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("_wt_slots = %v, want %v", got, want)
	}
}

func TestResizeAfterOutOfBandRemoval(t *testing.T) {
	root := cloneRepo(t)

	if err := os.RemoveAll(filepath.Join(root, "slot-4")); err != nil {
		t.Fatalf("removing slot-4: %v", err)
	}

	_, stderr, code := runWT(t, root, "resize", "6")
	if code != 0 {
		t.Fatalf("wt resize 6 after rm -rf slot-4: exit=%d stderr=%q", code, stderr)
	}

	requireSlots(t, root, slotRange(1, 6)...)
	requireDirExists(t, filepath.Join(root, "slot-4"))

	if err := os.RemoveAll(filepath.Join(root, "slot-6")); err != nil {
		t.Fatalf("removing slot-6: %v", err)
	}

	_, stderr, code = runWT(t, root, "resize", "3")
	if code != 0 {
		t.Fatalf("wt resize 3 after rm -rf slot-6: exit=%d stderr=%q", code, stderr)
	}

	requireSlots(t, root, slotRange(1, 3)...)
}

func TestResizeShrinkRefusesIgnoredFilesWithoutTTY(t *testing.T) {
	root := cloneRepo(t)

	// info/exclude lives in the shared .bare, so the ignore rule needs no commit on the slot.
	exclude := filepath.Join(root, ".bare", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(exclude), 0o755); err != nil {
		t.Fatalf("creating info dir: %v", err)
	}
	if err := os.WriteFile(exclude, []byte(".env\n"), 0o644); err != nil {
		t.Fatalf("writing %s: %v", exclude, err)
	}

	slot := filepath.Join(root, "slot-6")

	secret := filepath.Join(slot, ".env")
	if err := os.WriteFile(secret, []byte("TOKEN=1\n"), 0o644); err != nil {
		t.Fatalf("writing %s: %v", secret, err)
	}

	_, stderr, code := runWT(t, root, "resize", "5")
	if code != 2 {
		t.Fatalf("wt resize 5 with ignored .env in slot-6: exit=%d, want 2; stderr=%q", code, stderr)
	}

	if _, err := os.Stat(secret); err != nil {
		t.Fatalf("ignored file was lost: %v", err)
	}
}

func TestResizeShrinkKeepsOutsideMissingWorktree(t *testing.T) {
	root := cloneRepo(t)

	outside := filepath.Join(t.TempDir(), "elsewhere")
	runGit(t, root, "worktree", "add", "--detach", outside, "main")
	if err := os.RemoveAll(outside); err != nil {
		t.Fatalf("removing %s: %v", outside, err)
	}
	if err := os.RemoveAll(filepath.Join(root, "slot-6")); err != nil {
		t.Fatalf("removing slot-6: %v", err)
	}

	_, stderr, code := runWT(t, root, "resize", "4")
	if code != 0 {
		t.Fatalf("wt resize 4: exit=%d stderr=%q", code, stderr)
	}

	requireSlots(t, root, slotRange(1, 4)...)

	found := false
	for _, w := range listWorktrees(t, root) {
		if resolvePath(t, filepath.Dir(w.Path)) == resolvePath(t, filepath.Dir(outside)) {
			found = true
		}
	}
	if !found {
		t.Fatalf("resize unregistered the non-slot worktree %s", outside)
	}
}

func TestResizeShrinkRefusesDetachedCommitsWithoutTTY(t *testing.T) {
	root := cloneRepo(t)

	slot := filepath.Join(root, "slot-6")
	runGit(t, slot, "commit", "--allow-empty", "-m", "work on detached HEAD")

	_, stderr, code := runWT(t, root, "resize", "5")
	if code != 2 {
		t.Fatalf("wt resize 5 with a commit on detached slot-6: exit=%d, want 2; stderr=%q", code, stderr)
	}

	requireSlots(t, root, slotRange(1, 6)...)
}

func TestResizeShrinkIgnoresShowUntrackedFilesConfig(t *testing.T) {
	root := cloneRepo(t)

	runGit(t, root, "config", "status.showUntrackedFiles", "no")

	notes := filepath.Join(root, "slot-6", "notes.txt")
	if err := os.WriteFile(notes, []byte("draft\n"), 0o644); err != nil {
		t.Fatalf("writing %s: %v", notes, err)
	}

	_, stderr, code := runWT(t, root, "resize", "5")
	if code != 2 {
		t.Fatalf("wt resize 5 with untracked file hidden by config: exit=%d, want 2; stderr=%q", code, stderr)
	}

	if _, err := os.Stat(notes); err != nil {
		t.Fatalf("untracked file was lost: %v", err)
	}
}

func TestResizeRefusesOrphaningDeletedDetachedSlotWithoutTTY(t *testing.T) {
	root := cloneRepo(t)

	slot := filepath.Join(root, "slot-6")
	runGit(t, slot, "commit", "--allow-empty", "-m", "work on detached HEAD")
	if err := os.RemoveAll(slot); err != nil {
		t.Fatalf("removing slot-6: %v", err)
	}

	_, stderr, code := runWT(t, root, "resize", "6")
	if code != 2 {
		t.Fatalf("wt resize 6 with orphan commits on deleted slot-6: exit=%d, want 2; stderr=%q", code, stderr)
	}

	requireSlots(t, root, slotRange(1, 6)...)
}

// submoduleRepo is a wt repo whose default branch carries a submodule at "sub".
type submoduleRepo struct {
	root   string
	subURL string
}

func newSubmoduleRepo(t *testing.T, slots int) submoduleRepo {
	t.Helper()

	base := t.TempDir()

	sub := filepath.Join(base, "sub.git")
	subWork := filepath.Join(base, "sub-work")
	runGit(t, base, "init", "--bare", "-b", "main", sub)
	runGit(t, base, "init", "-b", "main", subWork)
	runGit(t, subWork, "commit", "--allow-empty", "-m", "sub initial")
	runGit(t, subWork, "push", sub, "main")

	remote := filepath.Join(base, "remote.git")
	work := filepath.Join(base, "work")
	runGit(t, base, "init", "--bare", "-b", "main", remote)
	runGit(t, base, "init", "-b", "main", work)
	runGit(t, work, "-c", "protocol.file.allow=always", "submodule", "add", sub, "sub")
	runGit(t, work, "commit", "-m", "add submodule")
	runGit(t, work, "push", remote, "main")

	root := filepath.Join(base, "repo")
	_, stderr, code := runWT(t, base, "clone", "--slots", fmt.Sprint(slots), remote, root)
	if code != 0 {
		t.Fatalf("wt clone: exit=%d stderr=%q", code, stderr)
	}

	return submoduleRepo{root: root, subURL: sub}
}

func TestResizeShrinkRefusesSubmoduleSlotWithoutTTY(t *testing.T) {
	r := newSubmoduleRepo(t, 3)

	runGit(t, filepath.Join(r.root, "slot-3"), "-c", "protocol.file.allow=always", "submodule", "update", "--init")

	_, stderr, code := runWT(t, r.root, "resize", "1")
	if code != 2 {
		t.Fatalf("wt resize 1 with submodules in slot-3: exit=%d, want 2; stderr=%q", code, stderr)
	}

	requireSlots(t, r.root, slotRange(1, 3)...)
}

func TestResizeShrinkRefusesEmbeddedSubmoduleWithoutTTY(t *testing.T) {
	r := newSubmoduleRepo(t, 3)

	// A submodule cloned in place keeps its git dir at sub/.git, so the slot's own git dir
	// has no modules/ entry. git still refuses to remove the slot without --force.
	slot := filepath.Join(r.root, "slot-3")
	if err := os.Remove(filepath.Join(slot, "sub")); err != nil {
		t.Fatalf("removing empty submodule dir: %v", err)
	}
	runGit(t, slot, "clone", "-q", r.subURL, "sub")

	_, stderr, code := runWT(t, r.root, "resize", "1")
	if code != 2 {
		t.Fatalf("wt resize 1 with embedded submodule in slot-3: exit=%d, want 2; stderr=%q", code, stderr)
	}

	requireSlots(t, r.root, slotRange(1, 3)...)
}

func TestResizeRefusesDroppingDeletedSlotSubmodulesWithoutTTY(t *testing.T) {
	r := newSubmoduleRepo(t, 3)

	slot := filepath.Join(r.root, "slot-3")
	runGit(t, slot, "-c", "protocol.file.allow=always", "submodule", "update", "--init")
	if err := os.RemoveAll(slot); err != nil {
		t.Fatalf("removing slot-3: %v", err)
	}

	_, stderr, code := runWT(t, r.root, "resize", "3")
	if code != 2 {
		t.Fatalf("wt resize 3 with submodule git dirs under deleted slot-3: exit=%d, want 2; stderr=%q", code, stderr)
	}

	requireSlots(t, r.root, slotRange(1, 3)...)
}

func TestResizeThroughSymlinkedRoot(t *testing.T) {
	root := cloneRepo(t)

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatalf("symlinking %s: %v", root, err)
	}

	// Go's os.Getwd only reports the symlinked path when $PWD names it, as a shell sets it.
	_, stderr, code := runWTEnv(t, link, []string{"PWD=" + link}, "resize", "4")
	if code != 0 {
		t.Fatalf("wt resize 4 via symlink: exit=%d stderr=%q", code, stderr)
	}

	requireSlots(t, root, slotRange(1, 4)...)
}

func TestResizeAfterRepoMovedBehindSymlink(t *testing.T) {
	root := cloneRepo(t)

	// git keeps each worktree path as spelled at add time. Moving the repo and leaving a
	// symlink at the old spot keeps those paths valid, but they no longer resolve to the
	// directory the root is found at.
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(root, moved); err != nil {
		t.Fatalf("moving repo: %v", err)
	}
	if err := os.Symlink(moved, root); err != nil {
		t.Fatalf("symlinking old path: %v", err)
	}

	_, stderr, code := runWTEnv(t, moved, []string{"PWD=" + moved}, "resize", "4")
	if code != 0 {
		t.Fatalf("wt resize 4 from moved root: exit=%d stderr=%q", code, stderr)
	}

	requireSlots(t, root, slotRange(1, 4)...)
}

func TestResizeRelativeWorktreePathsKeepSubmoduleCheck(t *testing.T) {
	r := newSubmoduleRepo(t, 2)

	// With relative paths, git writes each registration's gitdir file relative to itself
	// while porcelain still reports absolute worktree paths.
	runGit(t, r.root, "config", "worktree.useRelativePaths", "true")

	_, stderr, code := runWT(t, r.root, "resize", "3")
	if code != 0 {
		t.Fatalf("wt resize 3: exit=%d stderr=%q", code, stderr)
	}

	gitdir, err := os.ReadFile(filepath.Join(r.root, ".bare", "worktrees", "slot-3", "gitdir"))
	if err != nil {
		t.Fatalf("reading slot-3 gitdir: %v", err)
	}
	if filepath.IsAbs(strings.TrimSpace(string(gitdir))) {
		t.Skip("this git does not support worktree.useRelativePaths")
	}

	slot := filepath.Join(r.root, "slot-3")
	runGit(t, slot, "-c", "protocol.file.allow=always", "submodule", "update", "--init")
	if err := os.RemoveAll(slot); err != nil {
		t.Fatalf("removing slot-3: %v", err)
	}

	_, stderr, code = runWT(t, r.root, "resize", "3")
	if code != 2 {
		t.Fatalf("wt resize 3 with relative gitdir and submodules under deleted slot-3: exit=%d, want 2; stderr=%q",
			code, stderr)
	}

	// An unmatched registration also exits 2, so check the registration was found and read.
	if !strings.Contains(stderr, "submodule git dirs") || strings.Contains(stderr, "could not be found") {
		t.Fatalf("resize did not find slot-3's registration through its relative gitdir; stderr=%q", stderr)
	}
}

func TestResizeRefusesPrunableSlotThatStillExists(t *testing.T) {
	root := cloneRepo(t)

	// A tool recreating a deleted slot leaves a plain directory git still lists as prunable.
	slot := filepath.Join(root, "slot-6")
	if err := os.RemoveAll(slot); err != nil {
		t.Fatalf("removing slot-6: %v", err)
	}
	if err := os.MkdirAll(slot, 0o755); err != nil {
		t.Fatalf("recreating slot-6: %v", err)
	}

	for _, args := range [][]string{{"resize", "--dry-run", "6"}, {"resize", "6"}} {
		_, stderr, code := runWT(t, root, args...)
		if code != 1 || !strings.Contains(stderr, "no longer a git worktree") {
			t.Fatalf("wt %v: exit=%d, want 1 naming the stale slot; stderr=%q", args, code, stderr)
		}
	}

	requireDirExists(t, slot)
}

func TestGoThroughSymlinkedRootKeepsUnpushedCheck(t *testing.T) {
	remote := newRemote(t)
	parent := t.TempDir()
	root := filepath.Join(parent, "repo")

	_, stderr, code := runWT(t, parent, "clone", "--slots", "1", remote, root)
	if code != 0 {
		t.Fatalf("wt clone: exit=%d stderr=%q", code, stderr)
	}

	_, stderr, code = runWT(t, root, "go", "feat-a")
	if code != 0 {
		t.Fatalf("wt go feat-a: exit=%d stderr=%q", code, stderr)
	}
	runGit(t, filepath.Join(root, "slot-1"), "commit", "--allow-empty", "-m", "unpushed")

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatalf("symlinking %s: %v", root, err)
	}

	_, stderr, code = runWTEnv(t, link, []string{"PWD=" + link}, "go", "feat-b")
	if code != 2 {
		t.Fatalf("wt go feat-b via symlink over unpushed slot-1: exit=%d, want 2; stderr=%q", code, stderr)
	}

	if branch := runGit(t, filepath.Join(root, "slot-1"), "branch", "--show-current"); branch != "feat-a" {
		t.Fatalf("slot-1 is on %q, want feat-a", branch)
	}
}

func TestResizeRefusesWhenCWDInsideVictim(t *testing.T) {
	root := cloneRepo(t)

	_, stderr, code := runWT(t, filepath.Join(root, "slot-6"), "resize", "4")
	if code != 1 || !strings.Contains(stderr, "inside slot-") {
		t.Fatalf("wt resize 4 from slot-6: exit=%d, want 1 naming the slot; stderr=%q", code, stderr)
	}

	requireSlots(t, root, slotRange(1, 6)...)
}

func TestResizeExplainsWhatWouldBeLost(t *testing.T) {
	root := cloneRepo(t)

	_, stderr, code := runWT(t, root, "resize", "--dry-run", "6")
	if code != 0 || !strings.Contains(stderr, "already 6 slots") {
		t.Fatalf("wt resize --dry-run 6: exit=%d stderr=%q", code, stderr)
	}

	dirty := filepath.Join(root, "slot-6", "notes.txt")
	if err := os.WriteFile(dirty, []byte("draft\n"), 0o644); err != nil {
		t.Fatalf("writing %s: %v", dirty, err)
	}

	_, stderr, code = runWT(t, root, "resize", "--dry-run", "5")
	if code != 0 || !strings.Contains(stderr, "notes.txt") {
		t.Fatalf("wt resize --dry-run 5 should list notes.txt: exit=%d stderr=%q", code, stderr)
	}

	_, stderr, code = runWT(t, root, "resize", "5")
	if code != 2 || !strings.Contains(stderr, "notes.txt") {
		t.Fatalf("wt resize 5 without a TTY should name notes.txt: exit=%d stderr=%q", code, stderr)
	}
}

func TestAdoptKeepsResizedPool(t *testing.T) {
	root := cloneRepo(t)

	_, stderr, code := runWT(t, root, "resize", "3")
	if code != 0 {
		t.Fatalf("wt resize 3: exit=%d stderr=%q", code, stderr)
	}

	runGit(t, root, "worktree", "remove", "slot-2")

	_, stderr, code = runWT(t, root, "adopt")
	if code != 0 {
		t.Fatalf("wt adopt: exit=%d stderr=%q", code, stderr)
	}

	// Without --slots, adopt must leave the pool size alone, gap included.
	requireSlots(t, root, "slot-1", "slot-3")

	_, stderr, code = runWT(t, root, "adopt", "--slots", "4")
	if code != 0 {
		t.Fatalf("wt adopt --slots 4: exit=%d stderr=%q", code, stderr)
	}

	requireSlots(t, root, slotRange(1, 4)...)
}
