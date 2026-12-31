#!/usr/bin/env bash
# ops.sh <processor>: the other edits of one place: a row, a paragraph, one paragraph into two or into a list, a list beside a list, and a change with no guard.
# On this head, then on main ($RT_SECOND_ROOT), in one Job. Three runs, two more only for a group whose median of all tries is over a limit.
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd) main=${RT_SECOND_ROOT:?}
model=$(sed -n '/^model name/{s/^[^:]*: *//p;q}' /proc/cpuinfo); echo "processor = $model"
[[ $model == *"$1"* ]] || exit 4
echo "HEAD $(git -C "$root" rev-parse HEAD) of $(git -C "$root" rev-parse HEAD^), MAIN $(git -C "$main" rev-parse HEAD)"
declare -A where=([head]=$root [main]=$main)
for build in head main; do
  cp -r "$root/zz-t4/head-ops/packages" "${where[$build]}/"
  (cd "${where[$build]}/packages/envoy" && go test $([[ ! -x scripts/nats-server-stamp.sh ]] || scripts/nats-server-stamp.sh) -tags testhooks -count=1 -run '^$' ./internal/dispatch/api/tests/documents) || { echo "BAD: $build does not compile"; exit 5; }
done
for build in head main; do
  log=/work/out/ops-$build.log
  echo "OPS build=$build start=$(date -u +%TZ)"
  bash "${where[$build]}/packages/envoy/scripts/edit-time.sh" "$1" table,blocks,prose 3 row,paragraph,two,list,list-beside,change-unguarded >"$log" 2>&1; rc=$?
  rm -f /work/out/edit-time.log
  grep -E '^(SHAPE|CONTROL|EDIT|ALL-TRIES|MEDIAN|NOT-JUDGED|ROWS-NOT-JUDGED|processor|fsync|synchronous_commit|edit-time)|_test\.go:[0-9]+: [^(]|^\s*--- (FAIL|SKIP)|^panic|^FAIL|^ok' "$log" | cut -c1-400 | sed "s/^/build=$build /"
  echo "OPS build=$build end=$(date -u +%TZ) exit=$rc edits=$(grep -c '^EDIT ' "$log")"
done
exit 0
