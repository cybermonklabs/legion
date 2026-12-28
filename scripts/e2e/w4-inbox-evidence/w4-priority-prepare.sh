#!/usr/bin/env bash
set -euo pipefail
inbox=69f18c3114267217aa2f18e621f6b4a6926381c1
path=packages/dispatch/e2e/list-parts.e2e.ts
out=${1:?output directory}
mkdir -p "$out"
blob=$(python3 .git/w4-retarget-priority.py | git hash-object -w --stdin)
GIT_INDEX_FILE="$out/index" git read-tree "$inbox"
GIT_INDEX_FILE="$out/index" git update-index --add --cacheinfo "100644,$blob,$path"
tree=$(GIT_INDEX_FILE="$out/index" git write-tree)
git diff --check "$inbox" "$tree"
test "$(git diff --name-only "$inbox" "$tree")" = "$path"
git diff --binary --no-renames --full-index "$inbox" "$tree" > "$out/priority-test.patch"
printf '%s\n' "$tree" | tee "$out/tree"
sha256sum "$out/priority-test.patch"
