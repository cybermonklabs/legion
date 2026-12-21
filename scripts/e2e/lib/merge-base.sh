# shellcheck shell=bash
# Sourced by broker-boot-recovery.sh, cache-remake-kind.sh, dispatch-openapi-document.sh,
# dispatch-served-addresses.sh, issue-create-clients.sh, issue-create-receiver.sh and
# issue-pod-start-kind.sh; no settings are read here.

# shellcheck source=.github/scripts/ci-log-guard.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)/.github/scripts/ci-log-guard.sh"

# merge_base_with_main ROOT HEAD WORK prints the merge base of commit HEAD with main, as git reads
# it from the commits alone. It fetches main's history and HEAD's, without trees or files
# (--filter=tree:0), from ROOT's origin into a bare repository of its own, WORK/merge-base.git, and
# leaves the checkout at ROOT unchanged, shallow or not. HEAD must be on origin. A failed fetch or
# merge-base leaves git's words on stderr, prints nothing on stdout and returns git's status.
merge_base_with_main() {
  local root=$1 head=$2 repo=$3/merge-base.git remote
  remote=$(git -C "$root" remote get-url origin) || return
  git init -q --bare "$repo" || return
  ci_log_guard git -C "$repo" fetch -q --no-tags --filter=tree:0 "$remote" '+refs/heads/main:refs/heads/main' "$head" || return
  git -C "$repo" merge-base refs/heads/main "$head"
}

# fetch_base_commit ROOT SHA leaves the checkout ROOT untouched when it already has the commit
# SHA. Otherwise it fetches SHA from origin: one commit deep into a shallow checkout, and with its
# history into a full one, which stays full. It returns the fetch's status.
fetch_base_commit() {
  local root=$1 sha=$2
  git -C "$root" cat-file -e "$sha^{commit}" 2>/dev/null || {
    if [ "$(git -C "$root" rev-parse --is-shallow-repository)" = true ]; then
      ci_log_guard git -C "$root" fetch --depth=1 origin "$sha"
    else
      ci_log_guard git -C "$root" fetch origin "$sha"
    fi
  }
}
