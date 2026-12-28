#!/usr/bin/env bash
set -euo pipefail

conflicted=ac2572bcf7db15900044b86fe57a55412d07f2cf
inbox=a06910689d592621cedff9a212d1baf89ce7a0b2
path=packages/dispatch/e2e/issue-header-layout.stub.e2e.ts
scratch=$(mktemp -d "$PWD/.git/w4-tree.XXXXXXXX")
blob=$(python3 .git/w4-resolve-tab.py | git hash-object -w --stdin)
GIT_INDEX_FILE="$scratch/index" git read-tree "$conflicted"
GIT_INDEX_FILE="$scratch/index" git update-index --add --cacheinfo "100644,$blob,$path"
tree=$(GIT_INDEX_FILE="$scratch/index" git write-tree)
git diff --check "$inbox" "$tree"
git diff --binary --no-renames --full-index "$inbox" "$tree" > "$scratch/navigation.patch"
test -s "$scratch/navigation.patch"
git diff --name-status "$inbox" "$tree"
printf '%s\n' "$tree" > "$scratch/tree"
printf '%s\n' "$scratch"
sha256sum "$scratch/navigation.patch"
printf 'tree=%s\n' "$tree"
