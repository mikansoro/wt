package repo

import (
	"errors"
	"os/exec"
	"strings"

	"wt/internal/git"
)

// HasUpstreamConfig reports whether branch has an upstream configured, whether or not that
// upstream ref still exists. A branch that was never pushed cannot have been merged on the
// remote, and a fresh branch cut from the default branch would otherwise look merged
// because its tip is an ancestor of the default branch.
//
// An upstream that points at defaultBranch does not count. `git switch -c topic origin/main`
// sets one, and the branch has still never been pushed.
func HasUpstreamConfig(root, branch, defaultBranch string) (bool, error) {
	stdout, _, err := git.Run(root, "config", "--get", "branch."+branch+".merge")
	if err == nil {
		return strings.TrimSpace(stdout) != "refs/heads/"+defaultBranch, nil
	}

	if exitCode(err) == 1 {
		return false, nil
	}

	return false, err
}

// IsMerged reports whether every change on branch is already in target, usually
// origin/<default>.
//
// A merge commit or fast-forward leaves the branch tip as an ancestor of target. Squash and
// rebase merges don't, so the fallback builds a throwaway commit holding the branch's whole
// diff against its merge-base and asks `git cherry` whether target has a patch-equivalent
// commit. That fallback is a heuristic: a squash edited at merge time, or one whose context
// lines changed on target before the merge, will not match.
func IsMerged(root, branch, target string) (bool, error) {
	// A bare name resolves to a tag of the same name before the branch, which would check
	// the wrong commit.
	ref := "refs/heads/" + branch

	_, _, err := git.Run(root, "merge-base", "--is-ancestor", ref, target)
	if err == nil {
		return true, nil
	}
	if exitCode(err) != 1 {
		return false, err
	}

	stdout, _, err := git.Run(root, "merge-base", target, ref)
	if err != nil {
		if exitCode(err) == 1 {
			return false, nil
		}
		return false, err
	}
	base := strings.TrimSpace(stdout)

	stdout, _, err = git.Run(root, "rev-parse", ref+"^{tree}", base+"^{tree}")
	if err != nil {
		return false, err
	}
	trees := git.SplitLines(stdout)
	if len(trees) != 2 || trees[0] == trees[1] {
		return false, nil
	}

	// The probe commit is never referenced, so gc reclaims it. A fixed identity keeps
	// commit-tree from failing for users without user.name or user.email configured.
	stdout, _, err = git.Run(root,
		"-c", "user.name=wt", "-c", "user.email=wt@localhost",
		"commit-tree", trees[0], "-p", base, "-m", "wt prune squash probe")
	if err != nil {
		return false, err
	}
	probe := strings.TrimSpace(stdout)

	stdout, _, err = git.Run(root, "cherry", target, probe)
	if err != nil {
		return false, err
	}

	return cherryAllUpstream(stdout), nil
}

// cherryAllUpstream parses `git cherry` output. Each line is "- <sha>" when target already
// has a patch-equivalent commit, or "+ <sha>" when it does not. Empty output means there
// was nothing to compare, which is not treated as merged.
func cherryAllUpstream(output string) bool {
	lines := git.SplitLines(output)
	if len(lines) == 0 {
		return false
	}

	for _, line := range lines {
		if !strings.HasPrefix(line, "- ") {
			return false
		}
	}

	return true
}

func exitCode(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}

	return -1
}
