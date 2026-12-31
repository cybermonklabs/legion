#!/usr/bin/env bash
# timed.sh <processor> <shapes>: row (8) and the silent rows of (9) of c-edit-time, on this head and on the base in turns, in one Job.
# Three rounds, and at most two more where an edit has fewer than three runs beside quiet control writes. Every try is printed.
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd) second=${RT_SECOND_ROOT:?} processor=$1 shapes=$2
model=$(sed -n '/^model name/{s/^[^:]*: *//p;q}' /proc/cpuinfo)
echo "processor = $model"
[[ $model == *"$processor"* ]] || exit 4
echo "HEAD $(git -C "$root" rev-parse HEAD) of $(git -C "$root" rev-parse HEAD^), BASE $(git -C "$second" rev-parse HEAD)"
cp -r "$root/zz-t4/head-timed/packages" "$root/"
git -C "$second" apply "$root/zz-t4/base-counters.patch" || { echo 'BAD: the counters do not apply at the base'; exit 5; }
declare -A where=([head]=$root [base]=$second)
for build in head base; do
  (cd "${where[$build]}/packages/envoy" && go test $([[ ! -x scripts/nats-server-stamp.sh ]] || scripts/nats-server-stamp.sh) -tags testhooks -count=1 -run '^$' ./internal/dispatch/api/tests/documents) || { echo "BAD: $build does not compile"; exit 5; }
done
[[ ${3:-} != compile ]] || exit 0
for ((round = 1; round <= 5; round++)); do
  order='base head'; ((round % 2)) || order='head base'
  for build in $order; do
    echo "TURN round=$round build=$build start=$(date -u +%TZ)"
    bash "${where[$build]}/packages/envoy/scripts/edit-time.sh" "$processor" "$shapes" 1 change >"/work/out/turn-$round-$build.log" 2>&1; code=$?
    rm -f /work/out/edit-time.log
    grep -E '^(SHAPE|CONTROL|EDIT|fsync|synchronous_commit|processor)|asked the silent owner|^\s*--- (FAIL|SKIP)' "/work/out/turn-$round-$build.log" | sed "s/^/round=$round build=$build /"
    grep -q '^EDIT ' "/work/out/turn-$round-$build.log" || tail -40 "/work/out/turn-$round-$build.log" | cut -c1-400
    echo "TURN round=$round build=$build end=$(date -u +%TZ) exit=$code"
  done
  if ((round >= 3)) && python3 -I "$root/zz-t4/judge.py" /work/out enough; then break; fi
done
python3 -I "$root/zz-t4/judge.py" /work/out all | tee /work/out/judged.txt
