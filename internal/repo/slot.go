package repo

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"wt/internal/git"
)

var slotNameRe = regexp.MustCompile(`^slot-([0-9]+)$`)

// SlotNumber reports whether name matches the slot-N naming scheme and, if so, its
// numeric suffix (used for LRU tie-breaking).
func SlotNumber(name string) (int, bool) {
	m := slotNameRe.FindStringSubmatch(name)
	if m == nil {
		return 0, false
	}

	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}

	return n, true
}

// Slot is one slot-N worktree that is a direct child of the repo root.
type Slot struct {
	Name     string
	Number   int
	Worktree git.Worktree
}

// Slots returns every slot-N worktree directly under root, sorted by ascending number.
// Gaps in the numbering are allowed.
//
// A slot whose directory was deleted out-of-band is still listed, with Worktree.Prunable set,
// until `git worktree prune` runs.
func Slots(root string, wts []git.Worktree) []Slot {
	var slots []Slot

	for _, wt := range wts {
		if filepath.Dir(wt.Path) != root {
			continue
		}

		name := filepath.Base(wt.Path)
		number, ok := SlotNumber(name)
		if !ok {
			continue
		}

		slots = append(slots, Slot{Name: name, Number: number, Worktree: wt})
	}

	sort.Slice(slots, func(i, j int) bool { return slots[i].Number < slots[j].Number })

	return slots
}

// PickSlot selects the least-recently-used slot to assign a branch to, considering only
// slot-* worktrees that are direct children of root (never main, never other worktrees).
// Idle (detached) slots are preferred over occupied ones; within each group, older
// last_used timestamps sort first, and slots absent from state sort as oldest. Ties break
// by ascending slot number.
func PickSlot(root string, wts []git.Worktree, s *State) (string, bool) {
	type candidate struct {
		name     string
		number   int
		lastUsed time.Time
	}

	var idle, occupied []candidate

	for _, wt := range wts {
		if filepath.Dir(wt.Path) != root {
			continue
		}

		name := filepath.Base(wt.Path)
		number, ok := SlotNumber(name)
		if !ok {
			continue
		}

		var lastUsed time.Time
		if entry, exists := s.Slots[name]; exists {
			lastUsed = entry.LastUsed
		}

		c := candidate{name: name, number: number, lastUsed: lastUsed}
		if wt.Detached {
			idle = append(idle, c)
		} else {
			occupied = append(occupied, c)
		}
	}

	byRecencyThenNumber := func(cands []candidate) (string, bool) {
		if len(cands) == 0 {
			return "", false
		}
		sort.Slice(cands, func(i, j int) bool {
			if !cands[i].lastUsed.Equal(cands[j].lastUsed) {
				return cands[i].lastUsed.Before(cands[j].lastUsed)
			}
			return cands[i].number < cands[j].number
		})
		return cands[0].name, true
	}

	if name, ok := byRecencyThenNumber(idle); ok {
		return name, true
	}

	return byRecencyThenNumber(occupied)
}

// SafetyReport is the outcome of the §6.2 safety check for one slot.
type SafetyReport struct {
	DirtyFiles      []string
	UnpushedCommits []string
	HasUpstream     bool
}

// Clean reports whether reusing this slot would be silent (no prompt). For a detached
// slot only the dirty check applies; for a slot on a branch, all three checks must pass.
func (r *SafetyReport) Clean(detached bool) bool {
	if detached {
		return len(r.DirtyFiles) == 0
	}
	return len(r.DirtyFiles) == 0 && r.HasUpstream && len(r.UnpushedCommits) == 0
}

// SlotSafetyReport runs the §6.2 safety check table against slotPath. Detached slots skip
// the upstream/unpushed checks entirely, since they have no branch to check.
func SlotSafetyReport(slotPath string, detached bool) (*SafetyReport, error) {
	report := &SafetyReport{}

	stdout, _, err := git.Run(slotPath, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return nil, err
	}
	report.DirtyFiles = git.SplitLines(stdout)

	if detached {
		return report, nil
	}

	_, _, err = git.Run(slotPath, "rev-parse", "--abbrev-ref", "@{u}")
	report.HasUpstream = err == nil

	if report.HasUpstream {
		stdout, _, err = git.Run(slotPath, "log", "@{u}..HEAD", "--oneline")
		if err != nil {
			return nil, err
		}
		report.UnpushedCommits = git.SplitLines(stdout)
	}

	return report, nil
}

// OverwritePrompt renders the §6.2 confirmation text shown before reusing a dirty or
// unpushed slot.
func OverwritePrompt(slotName, branch string, detached bool, report *SafetyReport) string {
	var b strings.Builder

	writeSafetyDetails(&b, slotName, branch, detached, report)

	fmt.Fprint(&b, "Overwrite this slot? Uncommitted/untracked work will be lost;\n")
	fmt.Fprint(&b, "the branch ref itself survives. [y/N] ")

	return b.String()
}

// RemovalReport extends the reuse safety check with what `git worktree remove` destroys
// beyond what reuse does. Reuse's `clean -fd` keeps ignored files; removal deletes them.
//
// Removal also deletes a detached slot's HEAD reflog, the only ref keeping commits made on
// that detached HEAD reachable. It deletes initialized submodules' git dirs too, which live
// under the slot's admin dir.
type RemovalReport struct {
	*SafetyReport
	IgnoredFiles    []string
	OrphanedCommits []string
	HasSubmodules   bool
}

// Clean reports whether removing this slot would lose nothing.
func (r *RemovalReport) Clean(detached bool) bool {
	return r.SafetyReport.Clean(detached) &&
		len(r.IgnoredFiles) == 0 && len(r.OrphanedCommits) == 0 && !r.HasSubmodules
}

// NeedsForce reports whether `git worktree remove` will refuse this slot without --force.
func (r *RemovalReport) NeedsForce() bool {
	return len(r.DirtyFiles) > 0 || r.HasSubmodules
}

// SlotRemovalReport runs the reuse safety check plus the removal-only checks against
// slotPath. Ignored directories are reported once, not file by file.
func SlotRemovalReport(slotPath string, detached bool) (*RemovalReport, error) {
	base, err := SlotSafetyReport(slotPath, detached)
	if err != nil {
		return nil, err
	}

	report := &RemovalReport{SafetyReport: base}

	stdout, _, err := git.Run(slotPath, "status", "--porcelain", "--untracked-files=normal", "--ignored")
	if err != nil {
		return nil, err
	}
	for _, line := range git.SplitLines(stdout) {
		if path, ok := strings.CutPrefix(line, "!! "); ok {
			report.IgnoredFiles = append(report.IgnoredFiles, path)
		}
	}

	if detached {
		report.OrphanedCommits, err = CommitsOnNoBranch(slotPath, "HEAD")
		if err != nil {
			return nil, err
		}
	}

	// git refuses to remove a worktree whose admin dir holds a modules/ directory, which is
	// where `git submodule update --init` puts each submodule's git dir.
	stdout, _, err = git.Run(slotPath, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(strings.TrimSpace(stdout), "modules")); err == nil {
		report.HasSubmodules = true
	}

	return report, nil
}

// CommitsOnNoBranch lists the commits reachable from rev that no local or remote-tracking
// branch reaches, one `--oneline` entry each. dir is any directory inside the repo.
func CommitsOnNoBranch(dir, rev string) ([]string, error) {
	stdout, _, err := git.Run(dir, "rev-list", "--oneline", rev, "--not", "--branches", "--remotes")
	if err != nil {
		return nil, err
	}

	return git.SplitLines(stdout), nil
}

// RemovePrompt renders the confirmation text shown before `wt resize` deletes a slot whose
// RemovalReport is not clean.
func RemovePrompt(slotName, branch string, detached bool, report *RemovalReport) string {
	var b strings.Builder

	if detached {
		fmt.Fprintf(&b, "%s is idle but holds work that removing it would delete\n", slotName)
	} else {
		fmt.Fprintf(&b, "%s currently holds branch '%s'\n", slotName, branch)
	}

	writeSafetyLines(&b, detached, report.SafetyReport)

	if len(report.IgnoredFiles) > 0 {
		fmt.Fprintf(&b, "  - %d ignored paths (%s)\n", len(report.IgnoredFiles), strings.Join(report.IgnoredFiles, ", "))
	}
	if len(report.OrphanedCommits) > 0 {
		fmt.Fprintf(&b, "  - %d commit(s) on no branch: %s\n",
			len(report.OrphanedCommits), strings.Join(report.OrphanedCommits, "; "))
	}
	if report.HasSubmodules {
		fmt.Fprint(&b, "  - initialized submodules; their git dirs and any unpushed submodule commits\n")
	}

	fmt.Fprint(&b, "Remove this slot? Uncommitted, untracked, and ignored files will be lost,\n")
	fmt.Fprint(&b, "as will commits on no branch; branch refs survive. [y/N] ")

	return b.String()
}

// MissingSlotPrompt renders the confirmation text shown before `wt resize` unregisters a
// slot whose directory is already gone but whose HEAD still holds commits on no branch.
func MissingSlotPrompt(slotName string, orphaned []string) string {
	var b strings.Builder

	fmt.Fprintf(&b, "%s was deleted, but its HEAD keeps commits that are on no branch\n", slotName)
	fmt.Fprintf(&b, "  - %d commit(s): %s\n", len(orphaned), strings.Join(orphaned, "; "))
	fmt.Fprint(&b, "Unregister it? Those commits become unreachable. [y/N] ")

	return b.String()
}

func writeSafetyDetails(b *strings.Builder, slotName, branch string, detached bool, report *SafetyReport) {
	if detached {
		fmt.Fprintf(b, "%s is idle but has uncommitted changes\n", slotName)
	} else {
		fmt.Fprintf(b, "%s currently holds branch '%s'\n", slotName, branch)
	}

	writeSafetyLines(b, detached, report)
}

func writeSafetyLines(b *strings.Builder, detached bool, report *SafetyReport) {
	if len(report.DirtyFiles) > 0 {
		fmt.Fprintf(b, "  - %d uncommitted files (%s)\n", len(report.DirtyFiles), strings.Join(report.DirtyFiles, ", "))
	}

	if !detached {
		if !report.HasUpstream {
			fmt.Fprint(b, "  - branch has no upstream\n")
		} else if len(report.UnpushedCommits) > 0 {
			fmt.Fprintf(b, "  - %d unpushed commit(s): %s\n", len(report.UnpushedCommits), strings.Join(report.UnpushedCommits, "; "))
		}
	}
}

// DeleteBranchPrompt renders the confirmation text for --delete-branch when the branch has
// no upstream or carries commits the remote doesn't have.
func DeleteBranchPrompt(branch string, report *SafetyReport) string {
	var b strings.Builder

	fmt.Fprintf(&b, "branch '%s' ", branch)

	switch {
	case !report.HasUpstream && len(report.UnpushedCommits) > 0:
		fmt.Fprintf(&b, "has no upstream and %d unpushed commit(s)", len(report.UnpushedCommits))
	case !report.HasUpstream:
		fmt.Fprint(&b, "has no upstream")
	default:
		fmt.Fprintf(&b, "has %d unpushed commit(s)", len(report.UnpushedCommits))
	}

	fmt.Fprint(&b, "\nDelete it anyway? This cannot be undone. [y/N] ")

	return b.String()
}
