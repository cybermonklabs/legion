# shellcheck shell=bash

merge_base_with_main() {
  local root=$1 head=$2 repo=$3/merge-base.git remote
  remote=$(git -C "$root" remote get-url origin) || return
  git init -q --bare "$repo" || return
  git -C "$repo" fetch -q --no-tags --filter=tree:0 "$remote" '+refs/heads/main:refs/heads/main' "$head" || return
  git -C "$repo" merge-base refs/heads/main "$head"
}

fetch_base_commit() {
  local root=$1 sha=$2
  git -C "$root" cat-file -e "$sha^{commit}" 2>/dev/null || {
    if [ "$(git -C "$root" rev-parse --is-shallow-repository)" = true ]; then
      git -C "$root" fetch --depth=1 origin "$sha"
    else
      git -C "$root" fetch origin "$sha"
    fi
  }
}
