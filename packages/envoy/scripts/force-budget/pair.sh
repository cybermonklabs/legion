#!/usr/bin/env bash
# Scratch kit of #13519, not for merge: the forced pair of fix 3, the second writer's budget against
# its held write, in TestLastSeqFaultTheRoleClaimBeforeLanding/every-copy/after-reads/envoy on the
# hooked nats-server 2.15.4.
#
# usage: pair.sh <gap>...
#
# From this checkout, which must hold ef2f1a31's packages/envoy/internal, the script builds the
# hooked test binary of internal/lastseqfault twice: the head with forcing.patch, and the head with
# r3.patch (revert arm R3, fix 3's release step reverted) and then the same forcing.patch. Each
# build's tree is held to the tree of its pushed commit.
#
# It first measures the write time W: 3 head runs with LASTSEQFAULT_FORCE_NATURAL_GAP=1s release the
# held write 1 s before the second writer's deadline with no route frozen, and log how long the
# released write took to reach the leader's last-sequence check. Then, for each gap, it runs the
# trial head, R3, head, R3, head, R3 with LASTSEQFAULT_FORCE_RELEASE_GAP=<gap>: the held write is
# released <gap> before the writer's deadline, with every route frozen from just before the release
# until the writer answered and then either the clear restored the blocks or 500 ms passed. Each run
# logs B, the budget left when the hold began, and L, the hold; L = B - gap. L lies inside
# (B - W, B) where gap is below the least W measured: the writer's deadline then falls while an
# unfrozen released write would still be on its way to the check.
#
# The pair holds where each head run passes and each R3 run fails at the judge's assertion that
# Envoy's code shows no harm where the case expects harm: lost. It exits 0 where the pair holds for
# every gap, 1 where not, 70 where the kit could not run.
set -u

here="$(cd "$(dirname "$0")" && pwd)"
root="$(git -C "$here" rev-parse --show-toplevel)" || exit 70
envoy="$root/packages/envoy"
trial=TestLastSeqFaultTheRoleClaimBeforeLanding/every-copy/after-reads/envoy
named="Envoy's code shows no harm, and the case expects harm: lost"
base_tree=04188e48bbab6253344fba014de658489639db82
head_commit=5998a555d6a70a36f437f5445c6a8fb5ceecde3f
head_tree=3cb12e7e3cb42ed982ede12caa36daa156058b68
r3_commit=1338a4419e930fc9975dcae6ca0f92885bbb33ed
r3_tree=83570a6c2cf10537838c585bd7af1eaa0e88a193
natural_gap=1s

die() {
  echo "pair.sh: $*" >&2
  exit 70
}

[ $# -ge 1 ] || die "usage: pair.sh <gap>..., each gap a duration such as 1ms or 500ms, above 0 and at most 1.98s"
for gap in "$@"; do
  [[ $gap =~ ^[0-9]+(\.[0-9]+)?(us|ms|s)$ ]] || die "gap '$gap' is no duration such as 1ms or 500ms"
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
  die "this commit's packages/envoy/internal is not ef2f1a31's ($base_tree)"
require_tree "$base_tree" "the head ef2f1a31"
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
  sed -n 's/.*forcing: measure: budget_left_at_hold_ms=\([0-9.]*\) hold_ms=\([0-9.]*\) deadline_after_release_ms=\([0-9.-]*\) check_after_release_ms=\([0-9.]*\|none\) frozen=.*/\1 \2 \3 \4/p' "$1" | head -n 1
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
  done < <(grep -E -- "forcing:|Envoy's code shows|answered before its held write|budget ran out|send's own bound|released write's last-sequence check|to report an event at|--- (PASS|FAIL): $trial" "$1")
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
  read -r b l d w < <(measured "$out")
  summary+=("run $n: write time W, head, natural gap $natural_gap, exit $status: W = ${w:-none} ms (B ${b:-?} ms, L ${l:-?} ms, deadline ${d:-?} ms after the release)")
  deciding "$out" "$report"
  if [[ ${w:-none} =~ ^[0-9.]+$ ]] && { [ -z "$w_min" ] || awk -v a="$w" -v b="$w_min" 'BEGIN { exit !(a < b) }'; }; then
    w_min=$w
  fi
done
[ -n "$w_min" ] || die "no calibration run measured the write time"
echo "pair.sh: the least write time measured: W = $w_min ms"

run() {
  local arm=$1 gap=$2 status verdict out report inside
  n=$((n + 1))
  out="$work/run-$n-$arm.log"
  report="$work/report-$n-$arm.jsonl"
  echo "pair.sh: ===== run $n: $arm, gap $gap, started $(date -u +%H:%M:%SZ) ====="
  trial_run "$arm" LASTSEQFAULT_FORCE_RELEASE_GAP "$gap" "$out" "$report"
  status=$?
  cat "$out"
  if [ "$arm" = head ]; then
    if [ "$status" -eq 0 ] && grep -q -- "--- PASS: $trial " "$out"; then verdict="passed"; else verdict="DID NOT PASS"; holds=0; fi
  else
    if [ "$status" -ne 0 ] && grep -qF -- "$named" "$out"; then verdict="failed at the named assertion"; else verdict="DID NOT FAIL AT THE NAMED ASSERTION"; holds=0; fi
  fi
  read -r b l d w < <(measured "$out")
  inside="unmeasured"
  if [[ ${d:-} =~ ^[0-9.]+$ ]]; then
    if awk -v d="$d" -v w="$w_min" 'BEGIN { exit !(d > 0 && d < w) }'; then inside="inside (B - W, B)"; else inside="below B - W"; fi
  fi
  summary+=("run $n: $arm, gap $gap, exit $status: $verdict; B ${b:-?} ms, L ${l:-?} ms, deadline ${d:-?} ms after the release, check ${w:-?} ms after it; with W = $w_min ms, L is $inside")
  deciding "$out" "$report"
}

for gap in "$@"; do
  for _ in 1 2 3; do
    run head "$gap"
    run r3 "$gap"
  done
done

echo "pair.sh: ===== summary, node host $(hostname), NODE_NAME ${NODE_NAME:-unset} ====="
printf '%s\n' "${summary[@]}"
if [ "$holds" -eq 1 ]; then
  echo "pair.sh: the pair holds: each head run passed, and each R3 run failed at: $named"
  exit 0
fi
echo "pair.sh: the pair does not hold"
exit 1
