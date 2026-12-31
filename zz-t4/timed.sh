#!/usr/bin/env bash
# timed.sh <processor> <shapes> <archive of the real documents, or ->: row (8) and the silent rows of (9) of c-edit-time, on this head and on main (main.patch) in turns, in one Job.
# Three rounds, and at most two more where an edit has fewer than three runs beside quiet control writes. Every try is printed.
# Then one round on the check's base ($RT_SECOND_ROOT), which is its negative control.
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd) second=${RT_SECOND_ROOT:?} processor=$1 shapes=$2 real=$3
model=$(sed -n '/^model name/{s/^[^:]*: *//p;q}' /proc/cpuinfo)
echo "processor = $model"
[[ $model == *"$processor"* ]] || exit 4
echo "HEAD $(git -C "$root" rev-parse HEAD) of $(git -C "$root" rev-parse HEAD^), BASE $(git -C "$second" rev-parse HEAD)"
main=$(mktemp -d)
tar -C "$root" --exclude=./.git -cf - . | tar -C "$main" -xf - || exit 5
(cd "$main" && patch -p1 --fuzz=0 --quiet <zz-t4/main.patch) || { echo 'BAD: main.patch does not apply'; exit 5; }
for tree in "$root" "$main"; do cp -r "$root/zz-t4/head-timed/packages" "$tree/"; done
git -C "$second" apply "$root/zz-t4/base-counters.patch" || { echo 'BAD: the counters do not apply at the base'; exit 5; }
declare -A where=([head]=$root [main]=$main [base]=$second)
for build in head main base; do
  (cd "${where[$build]}/packages/envoy" && go test $([[ ! -x scripts/nats-server-stamp.sh ]] || scripts/nats-server-stamp.sh) -tags testhooks -count=1 -run '^$' ./internal/dispatch/api/tests/documents) || { echo "BAD: $build does not compile"; exit 5; }
done
if [[ $real != - ]]; then
  # The archive names a row <document>.<n>.v<version>.bin, and edit-time.sh takes only <document>.<n>.bin.
  rows=$(mktemp -d) inputs=$(mktemp -d)
  tar -xzf "$RT_INPUTS/$real" -C "$rows" || exit 5
  for file in "$rows"/*.v*.bin; do mv "$file" "${file%.v*.bin}.bin"; done
  tar -czf "$inputs/real.tar.gz" -C "$rows" . || exit 5
  export RT_INPUTS=$inputs
fi
turn() { # <round> <build> <shapes> <name of the log>
  local log="/work/out/turn-$1-$2-$4.log" code
  echo "TURN round=$1 build=$2 $4 start=$(date -u +%TZ)"
  bash "${where[$2]}/packages/envoy/scripts/edit-time.sh" "$processor" "$3" 1 change >"$log" 2>&1; code=$?
  rm -f /work/out/edit-time.log
  grep -E '^(SHAPE|CONTROL|EDIT|fsync|synchronous_commit|processor)|asked the silent owner|^\s*--- (FAIL|SKIP)' "$log" | sed "s/^/round=$1 build=$2 /"
  grep -oE '^ +[a-z_]+_test\.go:[0-9]+' "$log" | sort | uniq -c | sed "s/^/round=$1 build=$2 said at/"
  grep -q '^EDIT ' "$log" || { echo "BAD: round $1 of $2 timed no edit of $4"; [[ $4 == real ]] || exit 6; }
  echo "TURN round=$1 build=$2 $4 end=$(date -u +%TZ) exit=$code"
}
for ((round = 1; round <= 5; round++)); do
  order='main head'; ((round % 2)) || order='head main'
  for build in $order; do
    turn "$round" "$build" "$shapes" made
    [[ $real == - ]] || turn "$round" "$build" real.tar.gz real
  done
  if ((round >= 3)) && python3 -I "$root/zz-t4/judge.py" /work/out enough; then break; fi
done
python3 -I "$root/zz-t4/judge.py" /work/out all
turn 1 base "$shapes" made
echo 'JUDGED again, with the base'
python3 -I "$root/zz-t4/judge.py" /work/out all | tee /work/out/judged.txt
