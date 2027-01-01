#!/usr/bin/env bash
# people-ends-flake.sh BASE COUNT PACKAGE TEST: how often TEST of PACKAGE fails in COUNT tries, eight at a time, on BASE and on this tree
set -uo pipefail
base=$1 count=$2 package=$3 name=$4; work=$(mktemp -d); other=$work/base; here=$PWD
git worktree add -q --detach "$other" "$base" || exit 1
for side in base here; do
  root=$here; [ "$side" = here ] || root=$other
  go -C "$root/packages/envoy" test -tags testhooks -c -o "$work/$side.test" "$package" || exit 1
  mkdir "$work/$side"
  (cd "$root/packages/envoy/$package" && seq "$count" | GOMAXPROCS=2 xargs -P 8 -I{} sh -c "'$work/$side.test' -test.timeout 5m -test.run '$name' > '$work/$side/{}.log' 2>&1 && echo ok >> '$work/$side.ok' || echo red >> '$work/$side.red'")
  printf 'ENDS_FLAKE %s %s: passed %d, failed %d of %d\n' "$side" "$(git -C "$root" rev-parse --short=12 HEAD)" "$(cat "$work/$side.ok" 2>/dev/null | wc -l)" "$(cat "$work/$side.red" 2>/dev/null | wc -l)" "$count"
  cat "$work/$side"/*.log | grep -aE '_test\.go:[0-9]+: |^panic' | cut -c1-200 | sort | uniq -c | head -5
done
git worktree remove --force "$other"
