package cli

// wrapperFunction is the §8 shell function. A subprocess can't change its parent shell's
// working directory, so `wt go` only prints the target path; this function captures it
// and does the actual `cd`. Captured output that isn't a directory (cobra intercepts
// --help/-h before RunE and prints usage on stdout, exit 0) is echoed instead of handed
// to cd. It works identically in bash and zsh, and also matches the `g` alias that the
// completion scripts advertise.
const wrapperFunction = `wt() {
  if [[ "$1" == "go" || "$1" == "g" ]]; then
    local target
    target="$(command wt "$@")" || return $?  # stderr (chatter) passes through
    if [[ -d "$target" ]]; then
      cd "$target"
    elif [[ -n "$target" ]]; then
      printf '%s\n' "$target"  # not a path: --help/usage text
    fi
  else
    command wt "$@"
  fi
}
`

// wtBranchListCmd is the pipeline used by both completion scripts to enumerate branch
// names, run through git so it works from anywhere inside the repo (see agent-plan.md §8).
const wtBranchListCmd = `git for-each-ref --format='%(refname:short)' refs/heads refs/remotes 2>/dev/null | sed 's|^origin/||' | sort -u`

// wtSlotListCmd enumerates the repo's slot-N worktrees, since the pool size varies per repo.
const wtSlotListCmd = `git worktree list --porcelain 2>/dev/null | sed -n 's|^worktree .*/\(slot-[0-9][0-9]*\)$|\1|p'`

const bashCompletion = `_wt() {
  local cur cmd
  cur="${COMP_WORDS[COMP_CWORD]}"
  cmd="${COMP_WORDS[1]}"

  if [[ ${COMP_CWORD} -eq 1 ]]; then
    COMPREPLY=( $(compgen -W "adopt clone go g init list ls status prune release free resize shell-init version" -- "${cur}") )
    return 0
  fi

  case "${cmd}" in
    go|g)
      COMPREPLY=( $(compgen -W "$(_wt_branches)" -- "${cur}") )
      ;;
    release|free)
      COMPREPLY=( $(compgen -W "$(_wt_branches) main $(_wt_slots)" -- "${cur}") )
      ;;
    *)
      COMPREPLY=()
      ;;
  esac
}

_wt_branches() {
  ` + wtBranchListCmd + `
}

_wt_slots() {
  ` + wtSlotListCmd + `
}

# complete is missing from bash builds without programmable completion (e.g. nixpkgs'
# non-interactive bash); the wrapper must still be safe to eval there.
if command -v complete >/dev/null 2>&1; then
  complete -F _wt wt
fi
`

const zshCompletion = `_wt() {
  local -a subcommands
  subcommands=(adopt clone go g init list ls status prune release free resize shell-init version)

  if (( CURRENT == 2 )); then
    compadd -a subcommands
    return
  fi

  case "${words[2]}" in
    go|g)
      compadd -- $(_wt_branches)
      ;;
    release|free)
      compadd -- $(_wt_branches) main $(_wt_slots)
      ;;
  esac
}

_wt_branches() {
  ` + wtBranchListCmd + `
}

_wt_slots() {
  ` + wtSlotListCmd + `
}

# compdef only exists once compinit has run; if shell-init is eval'd earlier in .zshrc,
# skip registration rather than erroring.
if command -v compdef >/dev/null 2>&1; then
  compdef _wt wt
fi
`
