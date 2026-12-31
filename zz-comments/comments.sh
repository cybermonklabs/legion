#!/usr/bin/env bash
# comments.sh <processor|any> [trial]: what the search for anchors costs an edit of a document with 20 open and 200 closed comments.
#   commented         today's code, the document with the comments
#   commented-without the same document, without what #10504 added to the search
#   plain             today's code, the same document without comments
# Every build prints the time of each part of the search (SEARCH lines), and nothing else differs from the timed set.
# Laid down before the run: nine calls, each build once at each place of a round; one run of each edit per call that counts.
# The row is table-no-statistics change situation=none; the rig runs the other situations too.
# The figure of a build: the average over the five edits of the median of its three counted runs.
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
processor=$1 trial=${2:-}
tests=./internal/dispatch/api/tests/documents
model=$(sed -n '/^model name/{s/^[^:]*: *//p;q}' /proc/cpuinfo)
[[ $processor == any || $model == *"$processor"* ]] || { echo "processor = $model"; exit 4; }
copies=$(mktemp -d)
trap 'rm -rf -- "$copies"' EXIT
for tree in today without-search; do
  mkdir "$copies/$tree"
  tar -C "$root" --exclude=./.git --exclude='./zz-*' -cf - . | tar -C "$copies/$tree" -xf - || exit 5
  (cd "$copies/$tree" && patch -p1 --fuzz=0 <"$root/zz-comments/$tree.patch") || { echo "BAD: $tree.patch does not apply"; exit 5; }
  (cd "$copies/$tree/packages/envoy" && go vet -tags testhooks "$tests" ./internal/dispatch/docs \
    && go test $(scripts/nats-server-stamp.sh) -tags testhooks -count=1 -run '^$' "$tests") || { echo "BAD: $tree does not compile"; exit 5; }
done
declare -A tree=([commented]=today [commented-without]=without-search [plain]=today)
declare -A comments=([commented]=yes [commented-without]=yes [plain]='')
order='commented commented-without plain commented-without plain commented plain commented commented-without'
[[ $trial != trial ]] || order='commented commented-without plain'
status=0 call=0
for build in $order; do
  call=$((call + 1))
  echo "CALL $call build=$build row=table-no-statistics:change start=$(date -u +%TZ)"
  EDIT_TIME_COMMENTS=${comments[$build]} bash "$copies/${tree[$build]}/packages/envoy/scripts/edit-time.sh" "$processor" table-no-statistics 1 change
  code=$?
  [[ ! -f /work/out/edit-time.log ]] || mv /work/out/edit-time.log "/work/out/edit-time-$call-$build.log"
  echo "CALL $call build=$build ended, exit=$code"
  ((code == 0)) || status=$code
done
echo "COMMENTED done, status=$status"
exit "$status"
