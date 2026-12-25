#!/usr/bin/env bash
# Scratch kit of #13519 (INFRA-8091), not for merge: the readiness pair of fix 1.
#
# usage: readiness-pair.sh <head commit> [--rounds <n>] [--diag-2.10.29]
#
#   legion-remote-test.sh --ref <kit commit> \
#     --script scratch/infra-8091/readiness/readiness-pair.sh <head commit> [--rounds <n>]
#
# The kit is pinned to one head, and <head commit> must name it. The kit commit is that head with
# the forcing test (packages/envoy/internal/testnats/forced_order_readiness_test.go) added, so its
# packages/envoy/internal is the head arm's. In this checkout the script builds, with the head's
# packages/envoy/scripts/forced-order.sh (race on, as CI builds the forced-order binaries), the
# hooked test binary of ./internal/testnats for:
#   head    the head arm: the head with the forcing test, $head_commit, pushed as branch
#           infra-8091/scratch-13519-force-frc10-head-135e84be
#   r1      the revert arm: the head arm with r1.patch applied, $r1_commit, pushed as branch
#           infra-8091/scratch-13519-force-frc10-r1-135e84be; fix 1 is removed from Cluster.serving (no
#           leadsInOwnState check before the read, no leaderAnswers or GetMsg, no re-check of
#           agreedLead and leadsInOwnState after it), which returns the lead once lead.err is nil
#   v21029  the head arm hooked on nats-server 2.10.29, where the test skips with its reason
# Before each build it holds the working tree's packages/envoy/internal to the tree of the arm's
# pushed commit. Then it runs head, r1, head, r1, ... <n> rounds (default 3), then the 2.10.29
# binary once, and prints each run's verdict, the deciding lines, its full log and the pod.
#
# The 2.10.29 run exits 1 while the test skips: forced-order.sh fails a package none of whose
# selected tests passed or failed (each skipped), printing
#   FAIL<TAB><package><TAB>(forced-order.sh: no <test> test of the package ran: each skipped, or none matched)
#   forced-order.sh: no <test> test ran in: <package>
# and the script holds that run to exit 1 with both lines, the test's SKIP line and reason, and no
# PASS or FAIL line of the test.
#
# --diag-2.10.29 instead builds the head arm with the test's 2.10.29 skip removed, hooked on
# 2.10.29, and runs it once: a diagnostic, never a counted run.
#
# Exit 0 where every head run passed, every r1 run failed at the named assertion (the
# testwait.Quiet failure "yielded ... where it was to stay quiet") and the 2.10.29 run skipped as
# above; 1 where not; 2 where the kit could not run. In diagnostic mode, 0 once the run ends.
set -uo pipefail

base_commit=135e84be78e1e039e34e4273ae2762f3a4191369
head_commit=27cd9b7758482b030104144f82b925c08d41280d
head_tree=35c57e61eb478260129688978dcb5bfb364d08c3
r1_commit=b963dbd2b32bafaf9501c73332c4fa63136b2aa4
r1_tree=0377210b6ae9d7e32d79fa78e08c576651d2135b

die() {
  echo "readiness-pair: $*" >&2
  exit 2
}

[ $# -ge 1 ] || die "usage: readiness-pair.sh <head commit> [--rounds <n>] [--diag-2.10.29]"
head=$1
shift
[ "$head" = "$base_commit" ] ||
  die "this kit is pinned to the head $base_commit, not '$head': remake the arms and the kit for that head"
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

here="$(cd "$(dirname "$0")" && pwd)"
root="$(git -C "$here" rev-parse --show-toplevel)" || die "the kit is not in a git checkout"
module="$root/packages/envoy"
forced="$module/scripts/forced-order.sh"
test_rel=packages/envoy/internal/testnats/forced_order_readiness_test.go
test_name=TestForcedOrderAnAgreedStreamLeaderIsAwaitedUntilItServes
package=github.com/sjawhar/envoy/internal/testnats
named='yielded .* where it was to stay quiet'
skip_reason='nats-server 2.10.29: its Raft node leads (raft.Leader) from the moment it is elected'
skip_fail_line="FAIL	$package	(forced-order.sh: no $test_name test of the package ran: each skipped, or none matched)"
skip_ran_line="forced-order.sh: no $test_name test ran in: $package"

echo "== readiness pair kit"
echo "kit commit: $(git -C "$root" rev-parse HEAD)"
echo "head: $base_commit; head arm: $head_commit (packages/envoy/internal $head_tree); r1 arm: $r1_commit (packages/envoy/internal $r1_tree)"
echo "sha256:"
(cd "$root" && sha256sum "$test_rel" scratch/infra-8091/readiness/r1.patch scratch/infra-8091/readiness/readiness-pair.sh)
echo "node: hostname=$(hostname) arch=$(uname -m) nproc=$(nproc) kernel=$(uname -r)"
for var in NODE_NAME KUBERNETES_NODE_NAME GOMAXPROCS LEGION_DEADLINE_END; do
  [ -z "${!var:-}" ] || echo "node: $var=${!var}"
done
echo "go: $(go version)"

work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/readiness-pair.XXXXXX")

internal_tree() {
  local index
  index="$work/index.$RANDOM"
  GIT_INDEX_FILE="$index" git -C "$root" read-tree HEAD &&
    GIT_INDEX_FILE="$index" git -C "$root" add -A -- packages/envoy/internal &&
    GIT_INDEX_FILE="$index" git -C "$root" write-tree --prefix=packages/envoy/internal/
  rm -f -- "$index"
}

require_tree() {
  local got
  got="$(internal_tree)" || die "could not read the tree of packages/envoy/internal"
  [ "$got" = "$1" ] || die "packages/envoy/internal is tree $got, and $2 is $1"
  echo "packages/envoy/internal is tree $got, that of $2"
}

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
  local label=$1 name=$2 began=$SECONDS status=0
  RUN_LOG="$work/run-$label.log"
  bash "$forced" -C "$module" -binaries "$work/bin-$name" -tests "$test_name" ./internal/testnats >"$RUN_LOG" 2>&1 || status=$?
  RUN_SECONDS=$((SECONDS - began))
  RUN_STATUS=$status
}

deciding() {
  grep -E -- "--- (PASS|FAIL|SKIP): $test_name|forced_order_readiness_test.go:[0-9]+:|where it was to stay quiet|gave up waiting|forced-order.sh: no " "$1" | cut -c1-1200
}

full_log() {
  echo "-- full log of $1 (exit $RUN_STATUS):"
  cat "$RUN_LOG"
  echo "-- end of the log of $1"
}

[ "$(git -C "$root" rev-parse HEAD:packages/envoy/internal)" = "$head_tree" ] ||
  die "this commit's packages/envoy/internal is not the head arm's ($head_tree)"

if [ -n "$diag" ]; then
  require_tree "$head_tree" "the head arm $head_commit"
  cp "$root/$test_rel" "$work/test.orig"
  awk '!/^\t"2\.10\.29": /' "$work/test.orig" >"$root/$test_rel"
  cmp -s "$work/test.orig" "$root/$test_rel" && die "the diagnostic found no 2.10.29 entry to remove from $test_rel"
  echo "diagnostic: the head arm with the 2.10.29 skip removed, packages/envoy/internal tree $(internal_tree)"
  build diag 2.10.29
  cp "$work/test.orig" "$root/$test_rel"
  run diag diag
  echo "== diagnostic run on nats-server 2.10.29, skip removed: exit $RUN_STATUS in $RUN_SECONDS s, node $(hostname)"
  deciding "$RUN_LOG"
  full_log "the diagnostic run"
  exit 0
fi

require_tree "$head_tree" "the head arm $head_commit"
build head 2.15.4
require_tree "$head_tree" "the head arm $head_commit"
build v21029 2.10.29
git -C "$root" apply "$here/r1.patch" || die "r1.patch does not apply to the head arm"
require_tree "$r1_tree" "the r1 arm $r1_commit"
build r1 2.15.4
git -C "$root" apply -R "$here/r1.patch" || die "r1.patch does not come off the r1 arm"
require_tree "$head_tree" "the head arm $head_commit"

verdicts=()
ok=1
for round in $(seq 1 "$rounds"); do
  for arm in head r1; do
    commit=$head_commit
    [ "$arm" = head ] || commit=$r1_commit
    run "$arm-$round" "$arm"
    if [ "$RUN_STATUS" -eq 0 ] && grep -qE -- "--- PASS: $test_name " "$RUN_LOG"; then
      result=PASS
    elif grep -qE -- "--- FAIL: $test_name " "$RUN_LOG"; then
      result=FAIL
    else
      result="NONE"
    fi
    named_failed=no
    grep -qE -- "$named" "$RUN_LOG" && named_failed=yes
    echo "== round $round arm $arm ($commit): $result, exit $RUN_STATUS, $RUN_SECONDS s, named assertion failed: $named_failed, node $(hostname)"
    deciding "$RUN_LOG"
    full_log "round $round arm $arm"
    case "$arm:$result:$named_failed:$RUN_STATUS" in
      head:PASS:no:0) ;;
      r1:FAIL:yes:[1-9]*) ;;
      *) ok=0 ;;
    esac
    verdicts+=("round $round $arm ($commit): $result, exit $RUN_STATUS, named=$named_failed, ${RUN_SECONDS}s")
  done
done

run v21029 v21029
skip=yes
why=()
[ "$RUN_STATUS" -eq 1 ] || { skip=no; why+=("exit $RUN_STATUS, not 1"); }
grep -qE -- "--- SKIP: $test_name " "$RUN_LOG" || { skip=no; why+=("no SKIP line"); }
grep -qF -- "$skip_reason" "$RUN_LOG" || { skip=no; why+=("no skip reason"); }
grep -qxF -- "$skip_fail_line" "$RUN_LOG" || { skip=no; why+=("no line: $skip_fail_line"); }
grep -qxF -- "$skip_ran_line" "$RUN_LOG" || { skip=no; why+=("no line: $skip_ran_line"); }
grep -qE -- "--- (PASS|FAIL): $test_name " "$RUN_LOG" && { skip=no; why+=("a PASS or FAIL line of the test"); }
echo "== nats-server 2.10.29 head arm ($head_commit): exit $RUN_STATUS, $RUN_SECONDS s, skipped with the test's reason and forced-order.sh's no-test-ran exit 1: $skip${why[*]:+ (${why[*]})}"
deciding "$RUN_LOG"
full_log "the nats-server 2.10.29 run"
[ "$skip" = yes ] || ok=0
verdicts+=("2.10.29 head ($head_commit): exit $RUN_STATUS, skipped as expected=$skip")

echo "== summary (node $(hostname))"
printf '%s\n' "${verdicts[@]}"
if [ "$ok" = 1 ]; then
  echo "readiness-pair: every head run passed, every r1 run failed at the named assertion, 2.10.29 skipped and exited 1 for forced-order.sh's no-test-ran rule"
  exit 0
fi
echo "readiness-pair: the pair did not come out as head PASS / r1 FAIL at the named assertion / 2.10.29 SKIP with exit 1"
exit 1
