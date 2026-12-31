#!/usr/bin/env bash
# turns.sh <processor|any> <rounds> <the issue whose spec it is, or ->: edits of $RT_INPUTS/given.md on this commit and on main (main.patch), in turns, in one pod
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
processor=$1 rounds=$2 spec=$3
model=$(sed -n '/^model name/{s/^[^:]*: *//p;q}' /proc/cpuinfo)
[[ $processor == any || $model == *"$processor"* ]] || { echo "processor = $model"; exit 4; }
copy=$(mktemp -d); trap 'rm -rf -- "$copy"' EXIT
tar -C "$root" --exclude=./.git --exclude=./zz-rows/main.patch -cf - . | tar -C "$copy" -xf - || exit 5
(cd "$copy" && patch -p1 --fuzz=0 --quiet <"$root/zz-rows/main.patch") || { echo "BAD: main.patch does not apply"; exit 5; }
declare -A where=([render]=$root [main]=$copy)
for build in render main; do
  (cd "${where[$build]}/packages/envoy" && go test $(scripts/nats-server-stamp.sh) -tags testhooks -count=1 -run '^$' ./internal/dispatch/api/tests/documents) || { echo "BAD: $build does not compile"; exit 5; }
done
status=0 call=0
for ((round = 1; round <= rounds; round++)); do
  order='render main'; ((round % 2)) || order='main render'
  for build in $order; do
    call=$((call + 1)); echo "TURN $call round=$round build=$build start=$(date -u +%TZ)"
    bash "${where[$build]}/zz-rows/given.sh" "$processor" 1 "$spec" turns; code=$?
    mkdir -p "/work/out/$call-$build"; mv /work/out/given* "/work/out/$call-$build/"
    echo "TURN $call round=$round build=$build ended, exit=$code"; ((code == 0)) || status=$code
  done
done
echo "TURNS done, status=$status"
exit "$status"
