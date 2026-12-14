# shellcheck shell=bash disable=SC2154 # root is the caller's
# The issues' repository of the role-profile proofs (role-profile-kind.sh, role-profile-tmux.sh): a
# public GitHub repository, read by `git ls-remote`. Sourced, never run. The entry script sets
# `root`, the repository root, and defines `fail MESSAGE` (ends the run, naming its check) before
# it calls repository_head.

# retry_fetch, for the ls-remote: the repository is a dependency of the proof, read from GitHub, so
# its read retries as every download of this repository's CI does, each attempt bounded at 60 s.
# shellcheck source=.github/scripts/ci-retry.sh
. "$root/.github/scripts/ci-retry.sh"

# repository_head REPOSITORY sets default_branch, the branch https://github.com/REPOSITORY's HEAD
# names, and review_head, the commit that HEAD is at, from one `git ls-remote --symref`. It fails
# the run when every attempt of ls-remote fails, or when its answer names no branch or no full
# commit id.
repository_head() {
  local symref
  symref=$(retry_fetch "the HEAD of https://github.com/$1" 60 -- git ls-remote --symref "https://github.com/$1" HEAD) ||
    fail "git ls-remote of https://github.com/$1 failed"
  default_branch=$(awk '$1 == "ref:" && $3 == "HEAD" { sub("^refs/heads/", "", $2); print $2; exit }' <<<"$symref")
  review_head=$(awk '$1 != "ref:" && $2 == "HEAD" { print $1; exit }' <<<"$symref")
  [ -n "$default_branch" ] && [[ $review_head =~ ^[0-9a-f]{40}$ ]] ||
    fail "git ls-remote --symref https://github.com/$1 HEAD named no default branch and head: $symref"
}
