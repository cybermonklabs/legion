#!/usr/bin/env bash
# people-reva-base.sh BASE PACKAGE...: the failed tests of each package in this tree and in BASE, and the difference
set -uo pipefail
base=$1; shift
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q --depth=1 origin "$base"
other=$(mktemp -d)/base; git worktree add -q --detach "$other" "$base"
for tree in "$PWD" "$other"; do
  for try in 1 2; do go -C "$tree/packages/envoy" test -tags testhooks -count=1 "$@" 2>&1 | grep -E '^--- FAIL|^(ok|FAIL)' | awk '{print $1, $2, $3}' | sort -u; done | sort -u > "$other.$(basename "$tree").failed"
  echo "FAILED in $(git -C "$tree" rev-parse HEAD): $(grep -c -- '--- FAIL' "$other.$(basename "$tree").failed")"
done
echo "DIFFERENCE"; diff "$other.$(basename "$PWD").failed" "$other.base.failed"; echo "BASE_DIFF_EXIT $?"
