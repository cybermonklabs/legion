# shellcheck shell=bash
# The issues' repository of the role-profile proofs (role-profile-kind.sh, role-profile-tmux.sh): a
# public GitHub repository, read by `git ls-remote`. Sourced, never run. The entry script defines
# `fail MESSAGE` (ends the run, naming its check) before it calls repository_head.

# shellcheck source=.github/scripts/ci-log-guard.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)/.github/scripts/ci-log-guard.sh"

# repository_head REPOSITORY sets default_branch, the branch https://github.com/REPOSITORY's HEAD
# names, and review_head, the commit that HEAD is at, from one `git ls-remote --symref`. It fails
# the run when ls-remote fails, or when its answer names no branch or no full commit id.
repository_head() {
  local symref
  symref=$(ci_log_guard_stderr git ls-remote --symref "https://github.com/$1" HEAD) || fail "git ls-remote of https://github.com/$1 failed"
  default_branch=$(awk '$1 == "ref:" && $3 == "HEAD" { sub("^refs/heads/", "", $2); print $2; exit }' <<<"$symref")
  review_head=$(awk '$1 != "ref:" && $2 == "HEAD" { print $1; exit }' <<<"$symref")
  [ -n "$default_branch" ] && [[ $review_head =~ ^[0-9a-f]{40}$ ]] || {
    ci_log_guard printf '%s\n' "$symref"
    fail "git ls-remote --symref https://github.com/$1 HEAD named no default branch and head (its answer is above)"
  }
}
