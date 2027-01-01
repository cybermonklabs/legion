#!/usr/bin/env bash
# real.sh <processor> <archive>: row (8) of c-edit-time on the real documents, on this head and on main (main.patch) in turns.
# On another processor it runs one turn of the head, which only shows that the rig works, and exits 4.
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd) processor=$1 real=$2
model=$(sed -n '/^model name/{s/^[^:]*: *//p;q}' /proc/cpuinfo)
echo "processor = $model"
echo "HEAD $(git -C "$root" rev-parse HEAD) of $(git -C "$root" rev-parse HEAD^)"
main=$(mktemp -d)
tar -C "$root" --exclude=./.git -cf - . | tar -C "$main" -xf - || exit 5
(cd "$main" && patch -p1 --fuzz=0 --quiet <zz-t4/main.patch) || { echo 'BAD: main.patch does not apply'; exit 5; }
for tree in "$root" "$main"; do cp -r "$root/zz-t4/head-real/packages" "$tree/"; done
declare -A where=([head]=$root [main]=$main)
builds='head main'; [[ $model == *"$processor"* ]] || builds=head
for build in $builds; do
  (cd "${where[$build]}/packages/envoy" && go test $([[ ! -x scripts/nats-server-stamp.sh ]] || scripts/nats-server-stamp.sh) -tags testhooks -count=1 -run '^$' ./internal/dispatch/api/tests/documents) || { echo "BAD: $build does not compile"; exit 5; }
done
rows=$(mktemp -d) inputs=$(mktemp -d)
tar -xzf "$RT_INPUTS/$real" -C "$rows" || exit 5
for file in "$rows"/*.v*.bin; do mv "$file" "${file%.v*.bin}.bin"; done
tar -czf "$inputs/real.tar.gz" -C "$rows" . || exit 5
export RT_INPUTS=$inputs
turn() { # <round> <build> <processor>
  local log="/work/out/turn-$1-$2-real.log" code
  echo "TURN round=$1 build=$2 start=$(date -u +%TZ)"
  bash "${where[$2]}/packages/envoy/scripts/edit-time.sh" "$3" real.tar.gz 1 change >"$log" 2>&1; code=$?
  rm -f /work/out/edit-time.log
  grep -E '^(REAL|SHAPE|CONTROL|EDIT|fsync|synchronous_commit|processor)|asked the silent owner|^\s*--- (FAIL|SKIP)' "$log" | awk '!seen[$0]++' | sed "s/^/round=$1 build=$2 /"
  grep -E '^ +[a-z_]+_test\.go:[0-9]+: (the shape|the document has|prepare|edit [0-9]|the edit was)' "$log" | sed 's/"[^"]*"/"…"/g' | cut -c1-300 | sort | uniq -c
  echo "TURN round=$1 build=$2 end=$(date -u +%TZ) exit=$code edits=$(grep -c '^EDIT ' "$log")"
  for n in 1 2 3; do grep -q "^EDIT shape=real-$n " "$log" || { echo "BAD: round $1 of $2 timed no edit of real document $n"; bad=1; }; done
}
bad=0
if [[ $builds == head ]]; then turn 1 head any; ((bad == 0)) || exit 6; exit 4; fi
for ((round = 1; round <= 5; round++)); do
  order='main head'; ((round % 2)) || order='head main'
  for build in $order; do turn "$round" "$build" "$processor"; ((bad == 0)) || exit 6; done
  if ((round >= 3)) && python3 -I "$root/zz-t4/judge.py" /work/out enough; then break; fi
done
echo 'JUDGED, the real documents'
python3 -I "$root/zz-t4/judge.py" /work/out all | tee /work/out/judged.txt
