# Adopting an existing bare+worktrees repo

`wt clone` builds its layout from scratch. A repo you already maintain as a bare checkout with worktrees
can be converted in place with `wt adopt`, or by hand using the recipe below — both produce the same
result, and the manual recipe is what `wt adopt` runs internally.

## `wt adopt`

```bash
wt adopt --dry-run   # from the directory that will become the repo root, or pass a path
wt adopt
```

Run `--dry-run` first; it prints every step it would take (as `would: ...` lines on stderr) without
touching anything, and exits 0 whether or not there's work to do. Running it for real converts the repo
in place and is safe to re-run: an already-adopted repo reports "nothing to do" instead of repeating work.

Converting a repo creates `slot-1` through `slot-6`; pass `--slots N` for a different count. On a repo already in
wt's layout, adopt creates no slots unless `--slots N` is given, because `wt resize` owns the pool size. With
`--slots N` it ensures `slot-1` through `slot-N` exist, and slots numbered above N are kept. If a conversion fails
partway, fix the cause and re-run with `--slots N` to finish the pool.

A few things `wt adopt` deliberately does not do:

- It never touches worktrees that aren't named `main` or `slot-N`. A branch-named worktree keeps working
  exactly as described below; adopt does not rename it or fold it into the slot pool.
- It refuses a bare-as-root layout (worktrees living inside the bare repository itself) outright — see
  "Converting an existing repo by hand" below for that case, since only the manual recipe handles it.
- It assumes the remote is named `origin` unless told otherwise with `--remote <name>`. A repo with no
  remotes at all is supported and adopts with no remote-tracking setup; a repo whose only remote has some
  other name needs the flag, or adopt refuses to half-convert it.

## The layout wt requires

`wt` recognizes a repo root by one fingerprint: a directory containing both a `.bare/` bare repository and
a `.git` regular file pointing at it. No other layout is recognized, from any working directory.

```
myrepo/                       ← repo root (plain directory, NOT itself a worktree)
├── .bare/                    ← the bare repository
├── .git                      ← regular FILE containing: gitdir: ./.bare
├── main/                     ← worktree checked out to the default branch
├── slot-1/ … slot-N/         ← detached worktrees forming the slot pool
```

## Converting an existing repo by hand

This is the manual fallback: it's what `wt adopt` does under the hood, and it's the only path for a
bare-as-root layout, which `wt adopt` refuses to touch. Run these from the directory that will become the
repo root.

1. Rename the bare repository to `.bare` if it is named anything else:

   ```bash
   mv repo.git .bare
   ```

   If the bare repo currently *is* the root directory, with worktrees living inside it, create a wrapping
   directory first. Move the bare repo into it as `.bare`, then move each worktree out to be a sibling.

2. Write the pointer file:

   ```bash
   printf 'gitdir: ./.bare\n' > .git
   ```

3. Repair the worktree links. This step is mandatory after any rename or move. Git stores absolute paths
   in both directions, so every existing worktree is broken until repaired:

   ```bash
   git -C .bare worktree repair /abs/path/to/each/worktree ...
   ```

4. Fix the remote-tracking configuration. Do this before creating any slots:

   ```bash
   git -C .bare config remote.origin.fetch '+refs/heads/*:refs/remotes/origin/*'
   git -C .bare fetch origin
   git remote set-head origin --auto
   ```

   Do not skip this. A plain bare clone maps no remote-tracking branches. Without the refspec fix,
   `wt go some-branch` on a branch pushed after the clone silently creates a new local branch cut from
   the default branch: a same-named shadow branch with none of the real history, and no warning.

5. Create the slot pool, detached so no branch is consumed:

   ```bash
   for n in 1 2 3 4 5 6; do git worktree add --detach slot-$n <default-branch>; done
   ```

6. Ensure a `main/` worktree exists, either by renaming an existing default-branch worktree (repair
   again after the rename) or by creating one:

   ```bash
   git worktree add main <default-branch>
   ```

## What to expect afterward

- `wt` manages only `main` and `slot-*` worktrees. Extra branch-named worktrees keep working:
  `wt go <branch>` still routes to them. `wt list` and LRU selection ignore them, and `wt release`
  refuses them.
- `.bare/wt.json` does not need to be seeded. It is created on first use, and missing entries are fine.
- Partial pools work. Fewer than six `slot-N` worktrees, or more, are all picked up automatically.

## Sharp edges

- A `wt list` that prints only the header row usually means broken worktree links. Run
  `git -C .bare worktree repair` with the worktree paths.
- The remote is assumed to be named `origin`. `wt adopt --remote <name>` picks a different one; `wt go`
  handles any remote name fine once the repo is adopted, but `wt clone` itself still assumes `origin` for
  a fresh checkout. Converting by hand, a remote with another name still leaves the local HEAD fallback
  working, just without a resolvable remote default branch.
- A repo with no remote at all works, but every reuse of an occupied slot prompts for confirmation,
  because no branch can ever have an upstream.
