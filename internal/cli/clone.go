package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"wt/internal/git"
	"wt/internal/repo"
)

// defaultSlotCount is the slot pool size `wt clone` and `wt adopt` create when --slots is not
// given. The live count is never stored; it is however many slot-N worktrees exist.
const defaultSlotCount = 6

// maxSlotCount bounds --slots and `wt resize` so a typo can't create thousands of worktrees.
const maxSlotCount = 64

func validateSlotCount(n int) error {
	if n < 1 || n > maxSlotCount {
		return fmt.Errorf("slot count must be between 1 and %d, got %d", maxSlotCount, n)
	}

	return nil
}

type cloneOptions struct {
	url   string
	dir   string
	slots int
}

// NewCloneCommand builds `wt clone <repo-url> [dir]`.
func NewCloneCommand() *cobra.Command {
	opts := &cloneOptions{}

	cmd := &cobra.Command{
		Use:   "clone <repo-url> [dir]",
		Short: "Bare-clone a repo and create the main worktree plus the slot pool",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.url = args[0]
			if len(args) == 2 {
				opts.dir = args[1]
			}
			return opts.run(cmd)
		},
	}

	cmd.Flags().IntVar(&opts.slots, "slots", defaultSlotCount, "number of slots to create")

	return cmd
}

func (o *cloneOptions) run(cmd *cobra.Command) error {
	if err := validateSlotCount(o.slots); err != nil {
		return err
	}

	url := absLocalPath(o.url)

	dir := o.dir
	if dir == "" {
		dir = repoNameFromURL(url)
	}

	if err := os.Mkdir(dir, 0o755); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}

	root, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("resolving path for %s: %w", dir, err)
	}

	if _, _, err := git.Run(root, "clone", "--bare", url, ".bare"); err != nil {
		return err
	}

	gitPointer := filepath.Join(root, ".git")
	if err := os.WriteFile(gitPointer, []byte("gitdir: ./.bare\n"), 0o644); err != nil {
		return fmt.Errorf("writing %s: %w", gitPointer, err)
	}

	bareDir := filepath.Join(root, ".bare")

	// Bare clones don't map remote branches by default; fix the fetch refspec so ordinary
	// remote-tracking branches show up.
	if _, _, err := git.Run(bareDir, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"); err != nil {
		return err
	}
	if _, _, err := git.Run(bareDir, "fetch", "origin"); err != nil {
		return err
	}

	// A fresh bare clone has no refs/remotes/origin/HEAD symref yet; set it explicitly so
	// repo.DefaultBranch can resolve it below.
	if _, _, err := git.Run(root, "remote", "set-head", "origin", "--auto"); err != nil {
		return err
	}

	branch, err := repo.DefaultBranch(root)
	if err != nil {
		return err
	}

	if err := createPool(root, branch, o.slots); err != nil {
		return err
	}

	// The bare clone copied the default branch as a local head with no tracking config;
	// set the upstream a normal clone would have, so `wt list` reports main as clean.
	if _, _, err := git.Run(root, "branch", "--set-upstream-to", "origin/"+branch, branch); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "cloned %s into %s\n", o.url, root)

	return nil
}

// absLocalPath pins a URL that names an existing local path to its absolute form, and returns
// anything else unchanged.
//
// Every git invocation runs with -C <target-dir>, which would make git resolve a relative
// local path against the new pool directory instead of the caller's CWD.
func absLocalPath(url string) string {
	if _, err := os.Stat(url); err != nil {
		return url
	}

	abs, err := filepath.Abs(url)
	if err != nil {
		return url
	}

	return abs
}

// createPool adds the main worktree on branch and slots idle slot worktrees detached at it,
// then records every slot in wt.json.
func createPool(root, branch string, slots int) error {
	if _, _, err := git.Run(root, "worktree", "add", "main", branch); err != nil {
		return err
	}

	now := time.Now().UTC().Truncate(time.Second)
	st := &repo.State{Version: 1, Slots: map[string]repo.SlotEntry{}}

	for n := 1; n <= slots; n++ {
		slotName := fmt.Sprintf("slot-%d", n)

		if _, _, err := git.Run(root, "worktree", "add", "--detach", slotName, branch); err != nil {
			return err
		}

		st.Slots[slotName] = repo.SlotEntry{LastUsed: now}
	}

	if err := repo.SaveState(root, st); err != nil {
		return fmt.Errorf("saving slot state: %w", err)
	}

	return nil
}

func repoNameFromURL(url string) string {
	trimmed := strings.TrimRight(url, "/")
	base := filepath.Base(trimmed)

	return strings.TrimSuffix(base, ".git")
}
