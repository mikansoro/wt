package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"wt/internal/git"
	"wt/internal/prompt"
	"wt/internal/repo"
)

type resizeOptions struct {
	count  int
	dryRun bool
}

// NewResizeCommand builds `wt resize <count>`.
func NewResizeCommand() *cobra.Command {
	opts := &resizeOptions{}

	cmd := &cobra.Command{
		Use:   "resize <count>",
		Short: "Grow or shrink the slot pool to count slots",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := strconv.Atoi(args[0])
			if err != nil {
				return fmt.Errorf("invalid slot count '%s'", args[0])
			}
			opts.count = n

			return opts.run(cmd)
		},
	}

	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "show what would change without changing anything")

	return cmd
}

// removal is one slot resize will take out of git's worktree list.
type removal struct {
	slot  repo.Slot
	force bool
}

func (o *resizeOptions) run(cmd *cobra.Command) error {
	if err := validateSlotCount(o.count); err != nil {
		return err
	}

	root, err := repo.FindRepoRoot()
	if err != nil {
		return err
	}

	wts, err := git.GetWorktrees(root)
	if err != nil {
		return err
	}

	// A slot deleted out-of-band is still registered with git. Left alone, it inflates the
	// count, fails the safety report, and blocks re-adding a worktree at its path, so resize
	// always unregisters it and counts only the slots that exist.
	var present, missing []repo.Slot
	for _, s := range repo.Slots(root, wts) {
		if !s.Worktree.Prunable {
			present = append(present, s)
			continue
		}

		// git also marks a worktree prunable when its directory exists but lost its .git file,
		// e.g. after a tool recreated a deleted slot. `git worktree remove` refuses that case.
		if _, err := os.Lstat(s.Worktree.Path); err == nil {
			return fmt.Errorf("%s exists but is no longer a git worktree; move %s aside and retry",
				s.Name, s.Worktree.Path)
		}

		missing = append(missing, s)
	}

	var victims []repo.Slot
	if o.count < len(present) {
		victims = present[o.count:]
	}

	if err := refuseCWDInside(victims); err != nil {
		return err
	}

	// Every prompt is answered before anything changes, so declining any one of them leaves
	// the pool exactly as it was.
	unregisters, err := o.confirmMissing(cmd, root, missing)
	if err != nil {
		return err
	}

	removals, err := o.confirmVictims(cmd, victims)
	if err != nil {
		return err
	}

	growBy := o.count - len(present)
	names := newSlotNames(present, growBy)

	if o.dryRun {
		for _, name := range names {
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "would: create %s\n", name)
		}
		if len(names) == 0 && len(removals) == 0 && len(unregisters) == 0 {
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "already %d slots\n", len(present))
		}
		return nil
	}

	if err := o.unregister(cmd, root, unregisters); err != nil {
		return err
	}

	switch {
	case len(names) > 0:
		return o.grow(cmd, root, names)
	case len(removals) > 0:
		return o.remove(cmd, root, removals)
	default:
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "already %d slots\n", len(present))
		return nil
	}
}

// newSlotNames picks n slot names at the lowest unused numbers, so gaps left by out-of-band
// removal are filled before the pool extends past its highest slot.
func newSlotNames(present []repo.Slot, n int) []string {
	taken := map[int]bool{}
	for _, s := range present {
		taken[s.Number] = true
	}

	var names []string
	for k := 1; len(names) < n; k++ {
		if !taken[k] {
			names = append(names, fmt.Sprintf("slot-%d", k))
		}
	}

	return names
}

// confirmMissing checks each missing slot's registration, which may still hold its HEAD's
// commits and its submodule git dirs, and prompts for any that does.
func (o *resizeOptions) confirmMissing(cmd *cobra.Command, root string, missing []repo.Slot) ([]repo.Slot, error) {
	stderr := cmd.ErrOrStderr()

	for _, s := range missing {
		report, err := repo.SlotMissingReport(root, s.Worktree)
		if err != nil {
			return nil, err
		}

		if o.dryRun {
			if report.Clean() {
				_, _ = fmt.Fprintf(stderr, "would: unregister %s, whose directory is missing\n", s.Name)
			} else {
				_, _ = fmt.Fprintf(stderr, "would: unregister %s, whose directory is missing (needs confirmation)\n", s.Name)
				_, _ = fmt.Fprint(stderr, repo.MissingSlotDetails(s.Name, report))
			}
			continue
		}

		if report.Clean() {
			continue
		}

		proceed, err := prompt.Confirm(repo.MissingSlotPrompt(s.Name, report))
		if err != nil {
			return nil, err
		}
		if !proceed {
			return nil, prompt.ErrAborted
		}
	}

	return missing, nil
}

// confirmVictims checks each slot shrink would remove and prompts for any whose removal
// would lose work.
func (o *resizeOptions) confirmVictims(cmd *cobra.Command, victims []repo.Slot) ([]removal, error) {
	stderr := cmd.ErrOrStderr()

	var removals []removal
	for _, s := range victims {
		report, err := repo.SlotRemovalReport(s.Worktree.Path, s.Worktree.Detached)
		if err != nil {
			return nil, err
		}

		removals = append(removals, removal{slot: s, force: report.NeedsForce()})

		if report.Clean(s.Worktree.Detached) {
			if o.dryRun {
				_, _ = fmt.Fprintf(stderr, "would: remove %s\n", s.Name)
			}
			continue
		}

		if o.dryRun {
			_, _ = fmt.Fprintf(stderr, "would: remove %s (needs confirmation)\n", s.Name)
			_, _ = fmt.Fprint(stderr, repo.RemoveDetails(s.Name, s.Worktree.Branch, s.Worktree.Detached, report))
			continue
		}

		proceed, err := prompt.Confirm(repo.RemovePrompt(s.Name, s.Worktree.Branch, s.Worktree.Detached, report))
		if err != nil {
			return nil, err
		}
		if !proceed {
			return nil, prompt.ErrAborted
		}
	}

	return removals, nil
}

// unregister drops each missing slot's registration one at a time. `git worktree prune`
// would also unregister non-slot worktrees whose directory is only temporarily missing.
func (o *resizeOptions) unregister(cmd *cobra.Command, root string, missing []repo.Slot) error {
	if len(missing) == 0 {
		return nil
	}

	st, err := repo.LoadState(root)
	if err != nil {
		return err
	}

	for _, s := range missing {
		if _, _, err := git.Run(root, "worktree", "remove", s.Worktree.Path); err != nil {
			return err
		}

		delete(st.Slots, s.Name)
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "unregistered %s, whose directory is missing\n", s.Name)
	}

	if err := repo.SaveState(root, st); err != nil {
		return fmt.Errorf("saving slot state: %w", err)
	}

	return nil
}

func (o *resizeOptions) grow(cmd *cobra.Command, root string, names []string) error {
	base, err := repo.DefaultBranch(root)
	if err != nil {
		return err
	}

	st, err := repo.LoadState(root)
	if err != nil {
		return err
	}

	now := time.Now().UTC().Truncate(time.Second)

	for _, name := range names {
		if _, _, err := git.Run(root, "worktree", "add", "--detach", name, base); err != nil {
			return err
		}

		st.Slots[name] = repo.SlotEntry{LastUsed: now}
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "created %s\n", name)
	}

	if err := repo.SaveState(root, st); err != nil {
		return fmt.Errorf("saving slot state: %w", err)
	}

	return nil
}

func (o *resizeOptions) remove(cmd *cobra.Command, root string, removals []removal) error {
	st, err := repo.LoadState(root)
	if err != nil {
		return err
	}

	for _, r := range removals {
		args := []string{"worktree", "remove"}
		if r.force {
			args = append(args, "--force")
		}
		args = append(args, r.slot.Worktree.Path)

		if _, _, err := git.Run(root, args...); err != nil {
			return err
		}

		delete(st.Slots, r.slot.Name)
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "removed %s\n", r.slot.Name)
	}

	if err := repo.SaveState(root, st); err != nil {
		return fmt.Errorf("saving slot state: %w", err)
	}

	return nil
}

// refuseCWDInside fails when the current directory is inside a slot resize would remove.
// Removing it would leave the user's shell in a deleted directory, where the next git or wt
// command fails with a confusing getwd error.
func refuseCWDInside(victims []repo.Slot) error {
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("getting working directory: %w", err)
	}

	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return fmt.Errorf("resolving working directory: %w", err)
	}

	for _, s := range victims {
		slotPath, err := filepath.EvalSymlinks(s.Worktree.Path)
		if err != nil {
			continue
		}

		if cwd == slotPath || strings.HasPrefix(cwd, slotPath+string(filepath.Separator)) {
			return fmt.Errorf("current directory is inside %s, which resize would remove; cd out of it first", s.Name)
		}
	}

	return nil
}
