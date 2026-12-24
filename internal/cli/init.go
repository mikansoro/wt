package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"wt/internal/git"
)

type initOptions struct {
	dir    string
	slots  int
	branch string
	remote string
}

// NewInitCommand builds `wt init [dir]`.
func NewInitCommand() *cobra.Command {
	opts := &initOptions{}

	cmd := &cobra.Command{
		Use:   "init [dir]",
		Short: "Create a new repo with the main worktree plus the slot pool",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				opts.dir = args[0]
			}
			return opts.run(cmd)
		},
	}

	cmd.Flags().IntVar(&opts.slots, "slots", defaultSlotCount, "number of slots to create")
	cmd.Flags().StringVarP(&opts.branch, "initial-branch", "b", "", "name of the first branch (default: git's init.defaultBranch)")
	cmd.Flags().StringVar(&opts.remote, "remote", "", "URL to add as the origin remote; nothing is pushed")

	return cmd
}

func (o *initOptions) run(cmd *cobra.Command) error {
	if err := validateSlotCount(o.slots); err != nil {
		return err
	}

	remote := absLocalPath(o.remote)

	dir := o.dir
	if dir == "" {
		dir = "."
	}

	root, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("resolving path for %s: %w", dir, err)
	}

	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("creating %s: %w", root, err)
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("reading %s: %w", root, err)
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s is not empty; wt init needs an empty or new directory", root)
	}

	initArgs := []string{"init", "--bare"}
	if o.branch != "" {
		initArgs = append(initArgs, "--initial-branch="+o.branch)
	}
	initArgs = append(initArgs, ".bare")

	if _, _, err := git.Run(root, initArgs...); err != nil {
		return err
	}

	gitPointer := filepath.Join(root, ".git")
	if err := os.WriteFile(gitPointer, []byte("gitdir: ./.bare\n"), 0o644); err != nil {
		return fmt.Errorf("writing %s: %w", gitPointer, err)
	}

	bareDir := filepath.Join(root, ".bare")

	if remote != "" {
		if _, _, err := git.Run(bareDir, "remote", "add", "--", "origin", remote); err != nil {
			return err
		}
	}

	stdout, _, err := git.Run(bareDir, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return err
	}
	branch := strings.TrimSpace(stdout)

	if err := commitEmptyRoot(bareDir, branch); err != nil {
		return err
	}

	if err := createPool(root, branch, o.slots); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "initialized %s on branch %s\n", root, branch)

	return nil
}

// commitEmptyRoot gives branch an empty first commit. Idle slots sit at detached HEAD, which
// needs a commit to point at, and a new repository has none.
//
// The commit is built with plumbing because a bare repository has no worktree to commit
// from. git reads no input here, so mktree writes the empty tree.
func commitEmptyRoot(bareDir, branch string) error {
	stdout, _, err := git.Run(bareDir, "mktree")
	if err != nil {
		return err
	}
	tree := strings.TrimSpace(stdout)

	stdout, _, err = git.Run(bareDir, "commit-tree", tree, "-m", "Initial commit")
	if err != nil {
		return err
	}
	commit := strings.TrimSpace(stdout)

	_, _, err = git.Run(bareDir, "update-ref", "refs/heads/"+branch, commit)

	return err
}
