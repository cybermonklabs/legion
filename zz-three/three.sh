#!/usr/bin/env bash
# three.sh <processor|any> [trial]: times two edits on three builds of one commit in one pod, in turns.
#   today           the commit as it is
#   without-repair  the list statements as they were in the last timed set (without-repair.patch)
#   without-search  an edit without the search for anchors that #10504 added (without-search.patch):
#                   no read of the closed anchors, and no two walks over the tree for marks
# Laid down before the run:
#   - Nine calls, each build once at each place of a round. One run of each edit per call that counts.
#   - The rows judged: blocks-no-statistics list-beside situation=write, table-no-statistics change situation=none.
#     The rig runs the other situations too; they are printed beside the two.
#   - The figure of a build in a row: the average over the five edits of the median of its three counted runs,
#     for hold and for request. A build is faster than today's when its figure is 5% lower or more.
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
processor=$1 trial=${2:-}
tests=./internal/dispatch/api/tests/documents
model=$(sed -n '/^model name/{s/^[^:]*: *//p;q}' /proc/cpuinfo)
[[ $processor == any || $model == *"$processor"* ]] || { echo "processor = $model"; exit 4; }
copies=$(mktemp -d)
trap 'rm -rf -- "$copies"' EXIT
declare -A where=([today]=$root)
for build in without-repair without-search; do
  where[$build]=$copies/$build
  mkdir "${where[$build]}"
  tar -C "$root" --exclude=./.git --exclude=./zz-three -cf - . | tar -C "${where[$build]}" -xf - || exit 5
  (cd "${where[$build]}" && patch -p1 --fuzz=0 <"$root/zz-three/$build.patch") || { echo "BAD: $build.patch does not apply"; exit 5; }
  diff -rq "$root/packages/envoy" "${where[$build]}/packages/envoy"
done
for build in today without-repair without-search; do
  (cd "${where[$build]}/packages/envoy" && go vet -tags testhooks "$tests" ./internal/dispatch/docs ./internal/dispatch/refs \
    && go test $(scripts/nats-server-stamp.sh) -tags testhooks -count=1 -run '^$' "$tests") || { echo "BAD: $build does not compile"; exit 5; }
done
order='today without-repair without-search without-repair without-search today without-search today without-repair'
[[ $trial != trial ]] || order='without-search without-repair today'
status=0 call=0
for build in $order; do
  call=$((call + 1))
  for row in blocks-no-statistics:list-beside table-no-statistics:change; do
    echo "CALL $call build=$build row=$row start=$(date -u +%TZ)"
    bash "${where[$build]}/packages/envoy/scripts/edit-time.sh" "$processor" "${row%:*}" 1 "${row#*:}"
    code=$?
    [[ ! -f /work/out/edit-time.log ]] || mv /work/out/edit-time.log "/work/out/edit-time-$call-$build-${row#*:}.log"
    echo "CALL $call build=$build row=$row ended, exit=$code"
    ((code == 0)) || status=$code
  done
done
echo "THREE done, status=$status"
exit "$status"
