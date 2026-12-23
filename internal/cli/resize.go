package cli

import (
	"fmt"
	"strconv"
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

	slots := repo.Slots(root, wts)

	slots, err = o.unregisterMissing(cmd, root, slots)
	if err != nil {
		return err
	}

	switch {
	case o.count > len(slots):
		return o.grow(cmd, root, slots)
	case o.count < len(slots):
		return o.shrink(cmd, root, slots)
	default:
		fmt.Fprintf(cmd.ErrOrStderr(), "already %d slots\n", len(slots))
		return nil
	}
}

// grow adds slots at the lowest unused numbers, so gaps left by out-of-band removal are
// filled before the pool extends past its highest slot.
func (o *resizeOptions) grow(cmd *cobra.Command, root string, slots []repo.Slot) error {
	stderr := cmd.ErrOrStderr()

	present := map[int]bool{}
	for _, s := range slots {
		present[s.Number] = true
	}

	var names []string
	for n := 1; len(names) < o.count-len(slots); n++ {
		if !present[n] {
			names = append(names, fmt.Sprintf("slot-%d", n))
		}
	}

	if o.dryRun {
		for _, name := range names {
			fmt.Fprintf(stderr, "would: create %s\n", name)
		}
		return nil
	}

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
		fmt.Fprintf(stderr, "created %s\n", name)
	}

	if err := repo.SaveState(root, st); err != nil {
		return fmt.Errorf("saving slot state: %w", err)
	}

	return nil
}

// shrink removes the highest-numbered slots. Every prompt is answered before any slot is
// removed, so declining one leaves the pool untouched.
func (o *resizeOptions) shrink(cmd *cobra.Command, root string, slots []repo.Slot) error {
	stderr := cmd.ErrOrStderr()

	victims := slots[o.count:]
	force := make([]bool, len(victims))

	for i, s := range victims {
		report, err := repo.SlotRemovalReport(s.Worktree.Path, s.Worktree.Detached)
		if err != nil {
			return err
		}

		force[i] = report.NeedsForce()

		if report.Clean(s.Worktree.Detached) {
			if o.dryRun {
				fmt.Fprintf(stderr, "would: remove %s\n", s.Name)
			}
			continue
		}

		if o.dryRun {
			fmt.Fprintf(stderr, "would: remove %s (needs confirmation)\n", s.Name)
			continue
		}

		proceed, err := prompt.Confirm(repo.RemovePrompt(s.Name, s.Worktree.Branch, s.Worktree.Detached, report))
		if err != nil {
			return err
		}
		if !proceed {
			return prompt.ErrAborted
		}
	}

	if o.dryRun {
		return nil
	}

	st, err := repo.LoadState(root)
	if err != nil {
		return err
	}

	for i, s := range victims {
		args := []string{"worktree", "remove"}
		if force[i] {
			args = append(args, "--force")
		}
		args = append(args, s.Worktree.Path)

		if _, _, err := git.Run(root, args...); err != nil {
			return err
		}

		delete(st.Slots, s.Name)
		fmt.Fprintf(stderr, "removed %s\n", s.Name)
	}

	if err := repo.SaveState(root, st); err != nil {
		return fmt.Errorf("saving slot state: %w", err)
	}

	return nil
}

// unregisterMissing drops git's registration for each slot whose directory was deleted
// out-of-band. Left alone, such a slot inflates the count, fails the safety report, and
// blocks re-adding a worktree at its path.
//
// It removes slots one at a time rather than running `git worktree prune`, which would also
// unregister non-slot worktrees whose directory is only temporarily missing.
//
// A missing detached slot's registration still holds its HEAD, which may be the only ref to
// commits made there. Every such prompt is answered before anything is unregistered.
func (o *resizeOptions) unregisterMissing(cmd *cobra.Command, root string, slots []repo.Slot) ([]repo.Slot, error) {
	stderr := cmd.ErrOrStderr()

	var kept, missing []repo.Slot
	for _, s := range slots {
		if s.Worktree.Prunable {
			missing = append(missing, s)
		} else {
			kept = append(kept, s)
		}
	}

	for _, s := range missing {
		var orphaned []string
		if s.Worktree.Detached && s.Worktree.Head != "" {
			var err error
			orphaned, err = repo.CommitsOnNoBranch(root, s.Worktree.Head)
			if err != nil {
				return nil, err
			}
		}

		if o.dryRun {
			if len(orphaned) > 0 {
				fmt.Fprintf(stderr, "would: unregister %s, whose directory is missing (needs confirmation)\n", s.Name)
			} else {
				fmt.Fprintf(stderr, "would: unregister %s, whose directory is missing\n", s.Name)
			}
			continue
		}

		if len(orphaned) == 0 {
			continue
		}

		proceed, err := prompt.Confirm(repo.MissingSlotPrompt(s.Name, orphaned))
		if err != nil {
			return nil, err
		}
		if !proceed {
			return nil, prompt.ErrAborted
		}
	}

	if o.dryRun {
		return kept, nil
	}

	for _, s := range missing {
		if _, _, err := git.Run(root, "worktree", "remove", s.Worktree.Path); err != nil {
			return nil, err
		}
		fmt.Fprintf(stderr, "unregistered %s, whose directory is missing\n", s.Name)
	}

	return kept, nil
}
