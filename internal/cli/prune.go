package cli

import (
	"fmt"
	"io"
	"path/filepath"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"wt/internal/git"
	"wt/internal/prompt"
	"wt/internal/repo"
)

type pruneOptions struct {
	dryRun       bool
	yes          bool
	noFetch      bool
	deleteBranch bool
}

// pruneCandidate is one occupied slot and the verdict prune reached for it. Only a slot
// with an empty skip reason is released.
type pruneCandidate struct {
	name   string
	path   string
	branch string
	skip   string
}

// NewPruneCommand builds `wt prune`.
func NewPruneCommand() *cobra.Command {
	opts := &pruneOptions{}

	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Release slots whose branches are merged on the remote",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return opts.run(cmd)
		},
	}

	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "show what would be released without changing anything")
	cmd.Flags().BoolVarP(&opts.yes, "yes", "y", false, "skip the confirmation prompt")
	cmd.Flags().BoolVar(&opts.noFetch, "no-fetch", false, "don't fetch from origin before checking")
	cmd.Flags().BoolVar(&opts.deleteBranch, "delete-branch", false, "also delete each released branch")

	return cmd
}

func (o *pruneOptions) run(cmd *cobra.Command) error {
	root, err := repo.FindRepoRoot()
	if err != nil {
		return err
	}

	if !o.noFetch {
		if _, _, err := git.Run(root, "fetch", "--prune", "origin"); err != nil {
			return err
		}
	}

	base, err := repo.DefaultBranch(root)
	if err != nil {
		return err
	}
	target := "origin/" + base

	wts, err := git.GetWorktrees(root)
	if err != nil {
		return err
	}

	candidates, err := classifySlots(root, wts, base, target)
	if err != nil {
		return err
	}

	stderr := cmd.ErrOrStderr()

	if len(candidates) == 0 {
		_, _ = fmt.Fprintln(stderr, "no occupied slots")
		return nil
	}

	var releasable []pruneCandidate
	for _, c := range candidates {
		if c.skip == "" {
			releasable = append(releasable, c)
		}
	}

	if err := writePruneTable(stderr, candidates, target); err != nil {
		return err
	}

	if len(releasable) == 0 {
		_, _ = fmt.Fprintln(stderr, "nothing to prune")
		return nil
	}

	if o.dryRun {
		return nil
	}

	if !o.yes {
		proceed, err := prompt.Confirm(o.confirmText(len(releasable)))
		if err != nil {
			return err
		}
		if !proceed {
			return prompt.ErrAborted
		}
	}

	var released []string
	for _, c := range releasable {
		if _, _, err := git.Run(c.path, "checkout", "--detach", base); err != nil {
			return err
		}
		released = append(released, c.name)

		if o.deleteBranch {
			if _, _, err := git.Run(root, "branch", "-D", c.branch); err != nil {
				return err
			}
		}

		_, _ = fmt.Fprintf(stderr, "released %s\n", c.name)
	}

	return recordRelease(root, released...)
}

func (o *pruneOptions) confirmText(n int) string {
	if o.deleteBranch {
		return fmt.Sprintf("Release %d merged slot(s) and delete their branches? [y/N] ", n)
	}

	return fmt.Sprintf("Release %d merged slot(s)? [y/N] ", n)
}

// classifySlots decides, for every occupied slot-* worktree under root, whether prune may
// release it. A slot qualifies only when its branch has an upstream configured, every
// change on the branch is already in target, and the worktree has no uncommitted or
// untracked files. Merge status is checked against the branch tip, so commits added after
// the merge keep the slot out.
func classifySlots(root string, wts []git.Worktree, base, target string) ([]pruneCandidate, error) {
	var candidates []pruneCandidate

	for _, wt := range wts {
		if !repo.IsRootChild(root, wt.Path) || wt.Detached {
			continue
		}

		name := filepath.Base(wt.Path)
		if _, ok := repo.SlotNumber(name); !ok {
			continue
		}

		c := pruneCandidate{name: name, path: wt.Path, branch: wt.Branch}

		pushed, err := repo.HasUpstreamConfig(root, wt.Branch, base)
		if err != nil {
			return nil, err
		}
		if !pushed {
			c.skip = "never pushed"
			candidates = append(candidates, c)
			continue
		}

		merged, err := repo.IsMerged(root, wt.Branch, target)
		if err != nil {
			return nil, err
		}
		if !merged {
			c.skip = "not merged"
			candidates = append(candidates, c)
			continue
		}

		status, err := repo.QuickStatus(wt.Path, false)
		if err != nil {
			return nil, err
		}
		if status.Dirty {
			c.skip = "merged, but dirty"
		}

		candidates = append(candidates, c)
	}

	return candidates, nil
}

func writePruneTable(out io.Writer, candidates []pruneCandidate, target string) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "SLOT\tBRANCH\tSTATUS (vs %s)\n", target)

	for _, c := range candidates {
		status := "merged"
		if c.skip != "" {
			status = c.skip + ", skipped"
		}

		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", c.name, c.branch, status)
	}

	return w.Flush()
}
