#!/usr/bin/env bash
# Scratch kit of #13519, not for merge: the forced pair of fix 3, the second writer's budget against
# its held write, in TestLastSeqFaultTheRoleClaimBeforeLanding/every-copy/after-reads/envoy on the
# hooked nats-server 2.15.4.
#
# usage: pair.sh <gap>...
#
# From this checkout, which must hold 346a4cb0's packages/envoy/internal, the script builds the
# hooked test binary of internal/lastseqfault twice: the head with forcing.patch, and the head with
# r3.patch (revert arm R3, fix 3 reverted) and then the same forcing.patch. Each build's tree is held
# to the tree of its pushed commit. Then, for each gap, it runs the trial head, R3, head, R3, head,
# R3 with LASTSEQFAULT_FORCE_RELEASE_GAP=<gap>: the held write is released <gap> before the second
# writer's deadline, with every route frozen from just before the release until the writer answered
# and then either the clear restored the blocks or 500 ms passed. The pair holds where each head run
# passes and each R3 run fails at the judge's assertion that Envoy's code shows no harm where the
# case expects harm: lost. It exits 0 where the pair holds for every gap, 1 where not, 70 where the
# kit could not run.
set -u

here="$(cd "$(dirname "$0")" && pwd)"
root="$(git -C "$here" rev-parse --show-toplevel)" || exit 70
envoy="$root/packages/envoy"
trial=TestLastSeqFaultTheRoleClaimBeforeLanding/every-copy/after-reads/envoy
named="Envoy's code shows no harm, and the case expects harm: lost"
base_tree=ccfe89adbf7e2fe19feec51f040e75d619d52d52
head_commit=6d49cd5211b677d44242701a499ee6d166e84089
head_tree=821b17f4bf7d0319be733d510685f37fe8a021ab
r3_commit=9512fb8762bb216120bc6d62f153afacb573abef
r3_tree=cd4037688563855c98ac0119ab24b99b24bce00a

die() {
  echo "pair.sh: $*" >&2
  exit 70
}

[ $# -ge 1 ] || die "usage: pair.sh <gap>..., each gap a duration such as 500ms or 1.5s, above 0 and at most 2s"
for gap in "$@"; do
  [[ $gap =~ ^[0-9]+(\.[0-9]+)?(ms|s)$ ]] || die "gap '$gap' is no duration such as 500ms or 1.5s"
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
  die "this commit's packages/envoy/internal is not 346a4cb0's ($base_tree)"
require_tree "$base_tree" "the head 346a4cb0"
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
run() {
  local arm=$1 gap=$2 commit=$head_commit status verdict out report
  [ "$arm" = head ] || commit=$r3_commit
  n=$((n + 1))
  out="$work/run-$n-$arm.log"
  report="$work/report-$n-$arm.jsonl"
  echo "pair.sh: ===== run $n: $arm ($commit), gap $gap, started $(date -u +%H:%M:%SZ) ====="
  (cd "$envoy" && LASTSEQFAULT_REPORT="$report" LASTSEQFAULT_HEAD="$commit" LASTSEQFAULT_REQUIRE=1 LASTSEQFAULT_FORCE_RELEASE_GAP="$gap" \
    scripts/forced-order.sh -timeout 5m -tests "$trial" -binaries "$work/$arm" ./internal/lastseqfault/) >"$out" 2>&1
  status=$?
  cat "$out"
  if [ "$arm" = head ]; then
    if [ "$status" -eq 0 ] && grep -q -- "--- PASS: $trial " "$out"; then verdict="passed"; else verdict="DID NOT PASS"; holds=0; fi
  else
    if [ "$status" -ne 0 ] && grep -qF -- "$named" "$out"; then verdict="failed at the named assertion"; else verdict="DID NOT FAIL AT THE NAMED ASSERTION"; holds=0; fi
  fi
  summary+=("run $n: $arm, gap $gap, exit $status: $verdict")
  while IFS= read -r line; do
    summary+=("    ${line:0:700}")
  done < <(grep -E -- "forcing:|Envoy's code shows|answered before its held write|to report an event at|--- (PASS|FAIL): $trial" "$out")
  if [ -s "$report" ]; then
    summary+=("    report: $(jq -c '{head, interpreted, harm, lost, answers, faulted_calls, stored}' "$report" | cut -c1-900)")
  fi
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
