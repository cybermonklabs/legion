#!/usr/bin/env bash
# Readiness pair kit for #13519 (INFRA-8091), fix 1.
#
# usage: readiness-pair.sh <head commit> [--rounds <n>] [--diag-2.10.29]
#
# Run it through legion-remote-test with the head as the second tree:
#   legion-remote-test.sh --ref <kit commit> --second-ref <head commit> \
#     --script scratch/infra-8091/readiness/readiness-pair.sh <head commit> [--rounds <n>]
#
# In one pod it builds, with packages/envoy/scripts/forced-order.sh of the head (race on, as CI
# builds the forced-order binaries), the hooked test binary of ./internal/testnats for:
#   head    the head, with the kit's forcing test (forced_order_readiness_test.go) added
#   r1      the same tree with r1.patch applied: fix 1 reverted with every signature kept, so
#           Cluster.serving returns the agreed lead without its JetStreamIsStreamLeader and
#           GetMsg checks; every other line as at the head
#   v21029  the head tree hooked on nats-server 2.10.29, where the test skips with its reason
# Then it runs head, r1, head, r1, ... <n> rounds (default 3), then the 2.10.29 binary once,
# and prints each run's verdict, the deciding lines and the pod's node fields.
#
# --diag-2.10.29 instead builds the head test with its 2.10.29 skip removed, hooked on 2.10.29,
# and runs it once: a diagnostic of what the forcing does on that version, never a counted run.
#
# Exit 0 only when every head run passed, every r1 run failed at the named assertion (the
# testwait.Quiet failure "yielded ... where it was to stay quiet") and the 2.10.29 run skipped
# with the test's reason; in diagnostic mode, exit 0 once the run ends, whatever its verdict.
set -uo pipefail

die() {
  echo "readiness-pair: $*" >&2
  exit 2
}

[ $# -ge 1 ] || die "usage: readiness-pair.sh <head commit> [--rounds <n>] [--diag-2.10.29]"
head=$1
shift
[[ $head =~ ^[0-9a-f]{40}$ ]] || die "the head commit must be 40 lowercase hex characters, not '$head'"
rounds=3
diag=""
while [ $# -gt 0 ]; do
  case "$1" in
    --rounds)
      [ $# -ge 2 ] && [[ $2 =~ ^[1-9][0-9]*$ ]] || die "--rounds takes a positive whole number"
      rounds=$2
      shift 2
      ;;
    --diag-2.10.29)
      diag=1
      shift
      ;;
    *) die "unknown argument $1" ;;
  esac
done

kit_root=$(pwd)
kit_dir=$kit_root/scratch/infra-8091/readiness
test_rel=packages/envoy/internal/testnats/forced_order_readiness_test.go
test_name=TestForcedOrderAnAgreedStreamLeaderIsAwaitedUntilItServes
tree=${RT_SECOND_ROOT:-}
[ -n "$tree" ] && [ -d "$tree" ] || die "no second tree: run with legion-remote-test --second-ref $head"
[ -f "$kit_root/$test_rel" ] && [ -f "$kit_dir/r1.patch" ] || die "the kit checkout holds no $test_rel or r1.patch"

echo "== readiness pair kit"
echo "kit commit: $(git -C "$kit_root" rev-parse HEAD 2>/dev/null || echo unknown)"
tree_commit=$(git -C "$tree" rev-parse HEAD 2>/dev/null || echo unknown)
echo "head commit asked: $head; second tree at: $tree_commit"
[ "$tree_commit" = unknown ] || [ "$tree_commit" = "$head" ] ||
  die "the second tree is at $tree_commit, not the head $head"
echo "sha256:"
(cd "$kit_root" && sha256sum "$test_rel" scratch/infra-8091/readiness/r1.patch scratch/infra-8091/readiness/readiness-pair.sh)
echo "node: hostname=$(hostname) arch=$(uname -m) nproc=$(nproc) kernel=$(uname -r)"
echo "node: cpu=$(awk -F': ' '/^model name/ { print $2; exit }' /proc/cpuinfo 2>/dev/null)"
for var in NODE_NAME KUBERNETES_NODE_NAME MY_NODE_NAME POD_NAME HOSTNAME GOMAXPROCS LEGION_DEADLINE_END; do
  [ -z "${!var:-}" ] || echo "node: $var=${!var}"
done
echo "go: $(go version)"

if [ -f "$tree/$test_rel" ]; then
  cmp -s "$kit_root/$test_rel" "$tree/$test_rel" ||
    die "the head already holds $test_rel with other bytes than the kit's forcing test"
  echo "the head holds the forcing test with the kit's bytes"
else
  cp "$kit_root/$test_rel" "$tree/$test_rel"
  echo "added the kit's forcing test to the head tree"
fi

work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/readiness-pair.XXXXXX")
forced="$tree/packages/envoy/scripts/forced-order.sh"
module="$tree/packages/envoy"

build() {
  local name=$1 server=$2 began=$SECONDS
  echo "== build $name (nats-server $server)"
  if ! bash "$forced" -C "$module" -server "$server" -build-only "$work/bin-$name" ./internal/testnats >"$work/build-$name.log" 2>&1; then
    cat "$work/build-$name.log"
    die "the build of $name failed"
  fi
  echo "built $name in $((SECONDS - began)) s"
}

run() {
  local label=$1 name=$2 log began=$SECONDS status=0
  log="$work/run-$label.log"
  bash "$forced" -C "$module" -binaries "$work/bin-$name" -tests "$test_name" ./internal/testnats >"$log" 2>&1 || status=$?
  RUN_SECONDS=$((SECONDS - began))
  RUN_STATUS=$status
  RUN_LOG=$log
}

deciding() {
  grep -E -- "--- (PASS|FAIL|SKIP): $test_name|forced_order_readiness_test.go:[0-9]+:|where it was to stay quiet|gave up waiting" "$1" | cut -c1-1200
}

if [ -n "$diag" ]; then
  cp "$tree/$test_rel" "$work/test.orig"
  awk '!/^\t"2\.10\.29": /' "$work/test.orig" >"$tree/$test_rel"
  cmp -s "$work/test.orig" "$tree/$test_rel" && die "the diagnostic found no 2.10.29 entry to remove from $test_rel"
  build diag 2.10.29
  cp "$work/test.orig" "$tree/$test_rel"
  run diag diag
  echo "== diagnostic run on nats-server 2.10.29, skip removed: exit $RUN_STATUS in $RUN_SECONDS s, node $(hostname)"
  deciding "$RUN_LOG"
  echo "== diagnostic run log"
  cat "$RUN_LOG"
  exit 0
fi

build head 2.15.4
build v21029 2.10.29
patch --batch --forward --fuzz=0 --no-backup-if-mismatch -p1 -d "$tree" <"$kit_dir/r1.patch" ||
  die "r1.patch does not apply to the head $head: fix 1's files changed, so the revert arm must be remade"
build r1 2.15.4
patch --batch --reverse --fuzz=0 --no-backup-if-mismatch --quiet -p1 -d "$tree" <"$kit_dir/r1.patch" ||
  die "r1.patch did not come back off the head tree"

verdicts=()
ok=1
for round in $(seq 1 "$rounds"); do
  for arm in head r1; do
    run "$arm-$round" "$arm"
    if grep -qE -- "--- PASS: $test_name" "$RUN_LOG" && [ "$RUN_STATUS" -eq 0 ]; then
      result=PASS
    elif grep -qE -- "--- FAIL: $test_name" "$RUN_LOG"; then
      result=FAIL
    else
      result="NONE(exit $RUN_STATUS)"
    fi
    named=no
    grep -qE 'yielded .* where it was to stay quiet' "$RUN_LOG" && named=yes
    echo "== round $round arm $arm: $result, exit $RUN_STATUS, $RUN_SECONDS s, named assertion failed: $named, node $(hostname)"
    deciding "$RUN_LOG"
    case "$arm:$result:$named" in
      head:PASS:no | r1:FAIL:yes) ;;
      *) ok=0 ;;
    esac
    verdicts+=("round $round $arm $result named=$named ${RUN_SECONDS}s")
    cp "$RUN_LOG" "$work/kept-$arm-$round.log"
  done
done

run v21029 v21029
skip=no
grep -qE -- "--- SKIP: $test_name" "$RUN_LOG" && grep -q 'nats-server 2.10.29: its Raft node leads' "$RUN_LOG" && skip=yes
echo "== nats-server 2.10.29 head run: exit $RUN_STATUS, $RUN_SECONDS s, skipped with the test's reason: $skip"
deciding "$RUN_LOG"
[ "$skip" = yes ] || ok=0

echo "== summary (node $(hostname))"
printf '%s\n' "${verdicts[@]}" "2.10.29 head skipped=$skip"
for kept in "$work"/kept-*.log; do
  echo "== full log $(basename "$kept")"
  cat "$kept"
done
if [ "$ok" = 1 ]; then
  echo "readiness-pair: every head run passed, every r1 run failed at the named assertion, 2.10.29 skipped"
  exit 0
fi
echo "readiness-pair: the pair did not come out as head PASS / r1 FAIL at the named assertion / 2.10.29 SKIP"
exit 1
