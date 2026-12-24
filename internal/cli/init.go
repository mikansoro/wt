package cli

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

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

	if o.branch != "" {
		if _, _, err := git.Run(".", "check-ref-format", "--branch", o.branch); err != nil {
			return err
		}
	}

	remote, err := absRemote(o.remote)
	if err != nil {
		return err
	}

	dir := o.dir
	if dir == "" {
		dir = "."
	}

	root, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("resolving path for %s: %w", dir, err)
	}

	_, statErr := os.Stat(root)
	createdRoot := os.IsNotExist(statErr)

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

	// With the signals caught, an interrupt no longer kills wt before it can clean up. The
	// terminal sends the same signal to the running git child, which makes build fail.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)

	branch, err := o.build(root, remote)

	select {
	case <-sigs:
		err = errInitInterrupted
	default:
	}

	if err != nil {
		removePartialInit(root, createdRoot)
		return err
	}

	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "initialized %s on branch %s\n", root, branch)

	return nil
}

// build lays the repo out inside the empty directory root and returns the first branch's
// name. On error it leaves whatever it had created so far for the caller to remove.
func (o *initOptions) build(root, remote string) (string, error) {
	initArgs := []string{"init", "--bare"}
	if o.branch != "" {
		initArgs = append(initArgs, "--initial-branch="+o.branch)
	}
	initArgs = append(initArgs, ".bare")

	if _, _, err := git.Run(root, initArgs...); err != nil {
		return "", err
	}

	gitPointer := filepath.Join(root, ".git")
	if err := os.WriteFile(gitPointer, []byte("gitdir: ./.bare\n"), 0o644); err != nil {
		return "", fmt.Errorf("writing %s: %w", gitPointer, err)
	}

	bareDir := filepath.Join(root, ".bare")

	stdout, _, err := git.Run(bareDir, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return "", err
	}
	branch := strings.TrimSpace(stdout)

	if remote != "" {
		if err := addOrigin(bareDir, remote, branch); err != nil {
			return "", err
		}
	}

	if err := commitEmptyRoot(bareDir, branch); err != nil {
		return "", err
	}

	if err := createPool(root, branch, o.slots); err != nil {
		return "", err
	}

	return branch, nil
}

// removePartialInit undoes a failed init so that a retry is not refused as non-empty.
//
// root was verified empty before anything was written, so everything in it is init's own.
// root itself goes too when init created it. Removal is best effort: the error that caused
// the failure is the one worth reporting.
func removePartialInit(root string, createdRoot bool) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}

	for _, entry := range entries {
		_ = os.RemoveAll(filepath.Join(root, entry.Name()))
	}

	if createdRoot {
		_ = os.Remove(root)
	}
}

// addOrigin adds remote as origin and points origin/HEAD at branch.
//
// Nothing has been fetched, so the symref dangles until the first push. It still has to
// exist: without it every default-branch lookup asks the remote, which costs a network
// round trip per command and hangs when the remote is unreachable.
func addOrigin(bareDir, remote, branch string) error {
	if _, _, err := git.Run(bareDir, "remote", "add", "--", "origin", remote); err != nil {
		return err
	}

	_, _, err := git.Run(bareDir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/"+branch)

	return err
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

	commitArgs := []string{"commit-tree"}

	// commit-tree ignores commit.gpgsign, which `git commit` would have honored.
	signing, _, _ := git.Run(bareDir, "config", "--get", "--type=bool", "commit.gpgsign")
	if strings.TrimSpace(signing) == "true" {
		commitArgs = append(commitArgs, "-S")
	}

	commitArgs = append(commitArgs, tree, "-m", "Initial commit")

	stdout, _, err = git.Run(bareDir, commitArgs...)
	if err != nil {
		return err
	}
	commit := strings.TrimSpace(stdout)

	_, _, err = git.Run(bareDir, "update-ref", "refs/heads/"+branch, commit)

	return err
}

var errInitInterrupted = errors.New("interrupted; removed the partial repo")

// absRemote pins a local-path remote to its absolute form, whether or not the path exists
// yet, and returns URLs and scp-style host:path remotes unchanged.
//
// git resolves a relative remote against the repository that uses it, so a path typed
// relative to the caller's directory would point somewhere else from inside the new repo.
func absRemote(remote string) (string, error) {
	if remote == "" || strings.Contains(remote, "://") {
		return remote, nil
	}

	// git reads host:path as scp-style only when no slash comes before the first colon.
	if colon := strings.Index(remote, ":"); colon > 0 && !strings.Contains(remote[:colon], "/") {
		return remote, nil
	}

	abs, err := filepath.Abs(remote)
	if err != nil {
		return "", fmt.Errorf("resolving path for %s: %w", remote, err)
	}

	return abs, nil
}
