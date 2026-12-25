#!/usr/bin/env bash
# Scratch kit of #13519, not for merge: the forced pair of fix 3, the second writer's budget against
# its held write, in TestLastSeqFaultTheRoleClaimBeforeLanding/every-copy/after-reads/envoy on the
# hooked nats-server 2.15.4.
#
# usage: pair.sh <mode>:<gap>...    mode freeze or checkhold, gap a duration such as 20ms or 500ms
#
# From this checkout, which must hold the head's packages/envoy/internal (base_tree), the script
# builds the hooked test binary of internal/lastseqfault twice: the head with forcing.patch, and the
# head with r3.patch (revert arm R3, fix 3's release step reverted) and then the same
# forcing.patch. Each build's tree is held to the tree of its pushed commit.
#
# It first runs 3 head runs with LASTSEQFAULT_FORCE_NATURAL_GAP=1s: the held write is released 1 s
# before the second writer's send deadline with no route frozen and no hold. They measure the write
# time W, how long the released write took to reach the leader's last-sequence check. Then, for each
# <mode>:<gap>, it runs the trial head, R3, head, R3, head, R3, each releasing the held write <gap>
# before the send deadline:
#   freeze      LASTSEQFAULT_FORCE_RELEASE_GAP: every route frozen from just before the release
#               until the writer answered and then either the clear restored the blocks or 500 ms
#               passed, so the released write is short of the leader, before its block's load,
#               when the send deadline and the writer's deadline fall.
#   checkhold   LASTSEQFAULT_FORCE_CHECK_HOLD_GAP: no route frozen; the released write's
#               last-sequence check is held, after its block's load, until the writer's Write
#               returned. The head's Hooks.Await returns when the check's event is recorded,
#               before the hold parks it, so the head sees the check about 1 ms after the release.
# Each run logs B, the send's budget left when the hold began, and L, the hold: L = B - gap.
#
# Expected at 135e84be, stated before any counted run. The head's release step has three named
# checks: (c) a release less than 100 ms (releaseMargin) before the send deadline; (a) the check
# ran (as the server reported it, testnats.Event.At) at or after the send deadline, whatever the
# answer; (b) a success past the give-up where the stream leader's current record is not the
# writer's alone. (a) and (b) are Rig.requireOwnAnswer's.
#   head, write-time runs: the trial passes, with harm: lost.
#   head, gap at most 100 ms, either mode: the trial fails at (c).
#   head, freeze, gap above 100 ms: the trial fails at (a).
#   head, checkhold, gap above 100 ms: the trial passes, with harm: lost.
#   R3, freeze: the trial fails at the judge's assertion that Envoy's code shows no harm where the
#     case expects harm: lost (r3_named).
#   R3, checkhold: the trial passes, with harm: lost.
# The pair holds where every run comes out as expected. It exits 0 where it does, 1 where not, 70
# where the kit could not run.
set -u

here="$(cd "$(dirname "$0")" && pwd)"
root="$(git -C "$here" rev-parse --show-toplevel)" || exit 70
envoy="$root/packages/envoy"
trial=TestLastSeqFaultTheRoleClaimBeforeLanding/every-copy/after-reads/envoy
check_c="less than 100ms before, so the write's own answer could miss the give-up"
check_a="so the fault cannot be shown to have met the write while the send waited"
check_b="and its answer after that is a success"
r3_named="Envoy's code shows no harm, and the case expects harm: lost"
margin_ms=100
base_label=135e84be
base_tree=339abaf6c939e3b5a0b709910761804a114d0cdd
head_commit=a255907e9f9b91569ed42f0829e0c74ca74d8bfe
head_tree=3b8138d3c978d7f16fbe13e177193c607735559c
r3_commit=c577b791efdb02d938bbd92d3f71bcbdaacd9061
r3_tree=5b8b295bcace3562fbabdf7de8fdc2a62133998e
natural_gap=1s

die() {
  echo "pair.sh: $*" >&2
  exit 70
}

[ $# -ge 1 ] || die "usage: pair.sh <mode>:<gap>..., mode freeze or checkhold, gap a duration such as 20ms or 500ms"
for spec in "$@"; do
  [[ $spec =~ ^(freeze|checkhold):[0-9]+(\.[0-9]+)?(us|ms|s)$ ]] || die "'$spec' is no <mode>:<gap> such as freeze:500ms or checkhold:20ms"
done

work="$(mktemp -d)"
echo "pair.sh: node: host $(hostname), NODE_NAME ${NODE_NAME:-unset}, $(uname -m), $(nproc) CPUs, kit commit $(git -C "$root" rev-parse HEAD), work $work"

internal_tree() {
  local index
  index="$(mktemp -d)/index"
  GIT_INDEX_FILE="$index" git -C "$root" read-tree HEAD &&
    GIT_INDEX_FILE="$index" git -C "$root" add -A -- packages/envoy/internal &&
    GIT_INDEX_FILE="$index" git -C "$root" write-tree --prefix=packages/envoy/internal/
}

require_tree() {
  local got
  got="$(internal_tree)" || die "could not read the tree of packages/envoy/internal"
  [ "$got" = "$1" ] || die "packages/envoy/internal is tree $got, and $2 is $1"
  echo "pair.sh: packages/envoy/internal is tree $got, that of $2"
}

build() {
  echo "pair.sh: building $1"
  (cd "$envoy" && scripts/forced-order.sh -server 2.15.4 -norace -tests TestLastSeqFaultTheRoleClaimBeforeLanding -build-only "$work/$1" ./internal/lastseqfault/) ||
    die "the build of $1 failed"
}

[ "$(git -C "$root" rev-parse HEAD:packages/envoy/internal)" = "$base_tree" ] ||
  die "this commit's packages/envoy/internal is not $base_label's ($base_tree)"
require_tree "$base_tree" "the head $base_label"
git -C "$root" apply "$here/forcing.patch" || die "forcing.patch does not apply to the head"
require_tree "$head_tree" "the head with the forcing, $head_commit"
build head
git -C "$root" apply -R "$here/forcing.patch" || die "forcing.patch does not come off the head"
git -C "$root" apply "$here/r3.patch" || die "r3.patch does not apply to the head"
git -C "$root" apply "$here/forcing.patch" || die "forcing.patch does not apply to R3"
require_tree "$r3_tree" "R3 with the forcing, $r3_commit"
build r3

summary=()
holds=1
n=0
w_min=""
measured() {
  sed -n 's/.*forcing: measure: send_budget_left_at_hold_ms=\([0-9.]*\) hold_ms=\([0-9.]*\) send_deadline_after_release_ms=\([0-9.-]*\) deadline_after_release_ms=\([0-9.-]*\) check_after_release_ms=\([0-9.]*\|none\) mode=.*/\1 \2 \3 \4 \5/p' "$1" | head -n 1
}
trial_run() {
  local arm=$1 knob=$2 gap=$3 out=$4 report=$5 commit=$head_commit
  [ "$arm" = head ] || commit=$r3_commit
  (cd "$envoy" && env LASTSEQFAULT_REPORT="$report" LASTSEQFAULT_HEAD="$commit" LASTSEQFAULT_REQUIRE=1 "$knob=$gap" \
    scripts/forced-order.sh -timeout 5m -tests "$trial" -binaries "$work/$arm" ./internal/lastseqfault/) >"$out" 2>&1
}
deciding() {
  while IFS= read -r line; do
    summary+=("    ${line:0:700}")
  done < <(grep -E -- "forcing:|Envoy's code shows|answered before its held write|send gave up|send gives up|budget ran out|writer's last-sequence check|to report an event at|--- (PASS|FAIL): $trial" "$1")
  if [ -s "$2" ]; then
    summary+=("    report: $(jq -c '{head, interpreted, harm, lost, answers, faulted_calls, stored}' "$2" | cut -c1-900)")
  fi
}

for k in 1 2 3; do
  n=$((n + 1))
  out="$work/run-$n-calibrate.log"
  report="$work/report-$n-calibrate.jsonl"
  echo "pair.sh: ===== run $n: write time, head ($head_commit), natural gap $natural_gap, started $(date -u +%H:%M:%SZ) ====="
  trial_run head LASTSEQFAULT_FORCE_NATURAL_GAP "$natural_gap" "$out" "$report"
  status=$?
  cat "$out"
  read -r b l s d w < <(measured "$out")
  if [ "$status" -eq 0 ] && grep -q -- "--- PASS: $trial " "$out"; then verdict="passed, as expected"; else verdict="DID NOT PASS"; holds=0; fi
  summary+=("run $n: write time W, head, natural gap $natural_gap, exit $status: $verdict; W = ${w:-none} ms (B ${b:-?} ms, L ${l:-?} ms, send deadline ${s:-?} ms after the release)")
  deciding "$out" "$report"
  if [[ ${w:-none} =~ ^[0-9.]+$ ]] && { [ -z "$w_min" ] || awk -v a="$w" -v b="$w_min" 'BEGIN { exit !(a < b) }'; }; then
    w_min=$w
  fi
done
[ -n "$w_min" ] || die "no calibration run measured the write time"
echo "pair.sh: the least write time measured: W = $w_min ms"

gap_ms() {
  awk -v g="$1" 'BEGIN { n = g + 0; if (g ~ /us$/) n /= 1000; else if (g ~ /ms$/) n += 0; else n *= 1000; print n }'
}
run() {
  local arm=$1 mode=$2 gap=$3 knob status verdict out report inside expect expected
  knob=LASTSEQFAULT_FORCE_RELEASE_GAP
  [ "$mode" = freeze ] || knob=LASTSEQFAULT_FORCE_CHECK_HOLD_GAP
  n=$((n + 1))
  out="$work/run-$n-$arm.log"
  report="$work/report-$n-$arm.jsonl"
  echo "pair.sh: ===== run $n: $arm, $mode:$gap, started $(date -u +%H:%M:%SZ) ====="
  trial_run "$arm" "$knob" "$gap" "$out" "$report"
  status=$?
  cat "$out"
  if [ "$arm" = r3 ]; then
    [ "$mode" = freeze ] && expect=judge || expect=pass
  elif awk -v g="$(gap_ms "$gap")" -v m="$margin_ms" 'BEGIN { exit !(g <= m) }'; then
    expect=c
  else
    [ "$mode" = freeze ] && expect=a || expect=pass
  fi
  case $expect in
    c) expected="$check_c" ;;
    a) expected="$check_a" ;;
    judge) expected="$r3_named" ;;
  esac
  if [ "$expect" = pass ]; then
    if [ "$status" -eq 0 ] && grep -q -- "--- PASS: $trial " "$out"; then verdict="passed, as expected"; else verdict="DID NOT PASS"; holds=0; fi
  elif [ "$status" -ne 0 ] && grep -qF -- "$expected" "$out" && ! grep -qF -- "$check_b" "$out"; then
    verdict="failed at ($expect) as expected"
    [ "$expect" = judge ] && verdict="failed at the judge's assertion, as expected"
  elif [ "$status" -eq 0 ]; then
    verdict="PASSED WHERE ($expect) WAS EXPECTED"
    holds=0
  else
    verdict="DID NOT FAIL AT ($expect)"
    holds=0
  fi
  read -r b l s d w < <(measured "$out")
  inside="unmeasured"
  if [[ ${s:-} =~ ^[0-9.]+$ ]]; then
    if awk -v s="$s" -v w="$w_min" 'BEGIN { exit !(s > 0 && s < w) }'; then inside="inside (B - W, B)"; else inside="below B - W"; fi
  fi
  summary+=("run $n: $arm, $mode:$gap, exit $status: $verdict; B ${b:-?} ms, L ${l:-?} ms, send deadline ${s:-?} ms and deadline ${d:-?} ms after the release, check ${w:-?} ms after it; with W = $w_min ms, L is $inside")
  deciding "$out" "$report"
}

for spec in "$@"; do
  for _ in 1 2 3; do
    run head "${spec%%:*}" "${spec#*:}"
    run r3 "${spec%%:*}" "${spec#*:}"
  done
done

echo "pair.sh: ===== summary, node host $(hostname), NODE_NAME ${NODE_NAME:-unset} ====="
printf '%s\n' "${summary[@]}"
if [ "$holds" -eq 1 ]; then
  echo "pair.sh: the pair holds: every run came out as expected"
  exit 0
fi
echo "pair.sh: the pair does not hold"
exit 1
