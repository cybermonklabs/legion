#!/usr/bin/env bash
# Scratch kit of #13519, not for merge: the delayed-first-landing control of fix 3 at the head, in
# TestLastSeqFaultTheRoleClaimBeforeLanding/every-copy/after-reads/envoy on the hooked nats-server
# 2.15.4.
#
# usage: control.sh <late>
#
# From this checkout, which must hold d00aca34's packages/envoy/internal, the script builds the
# hooked test binary of internal/lastseqfault from the head with forcing.patch, held to the tree of
# its pushed commit, and runs the trial 3 times with LASTSEQFAULT_FORCE_LATE_LANDING=<late>: the
# first write starts only once the second writer answered and <late> after its deadline, so the
# writer's send gives up during the hold, before the release. The control holds where each run
# fails at the head's named check (c), made just after the release, that the held write was released
# less than 100 ms before the send's give-up. It exits 0 where the control holds, 1 where not, 70
# where the kit could not run.
set -u

here="$(cd "$(dirname "$0")" && pwd)"
root="$(git -C "$here" rev-parse --show-toplevel)" || exit 70
envoy="$root/packages/envoy"
trial=TestLastSeqFaultTheRoleClaimBeforeLanding/every-copy/after-reads/envoy
named="less than 100ms before, so the write's own answer could miss the give-up"
base_tree=bec22280bad2754e1d6dd01e309ebdbfccdf0e7a
head_commit=1c5842e67ad07a31b0aeaebe7d59892451313185
head_tree=6e5fd0a8f4a2dc6ea1bfa983afe48160cc00ff70

die() {
  echo "control.sh: $*" >&2
  exit 70
}

[ $# -eq 1 ] || die "usage: control.sh <late>, a duration such as 1s"
late=$1
[[ $late =~ ^[0-9]+(\.[0-9]+)?(ms|s)$ ]] || die "late '$late' is no duration such as 500ms or 1s"

work="$(mktemp -d)"
echo "control.sh: node: host $(hostname), NODE_NAME ${NODE_NAME:-unset}, $(uname -m), $(nproc) CPUs, kit commit $(git -C "$root" rev-parse HEAD), work $work"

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
  echo "control.sh: packages/envoy/internal is tree $got, that of $2"
}

[ "$(git -C "$root" rev-parse HEAD:packages/envoy/internal)" = "$base_tree" ] ||
  die "this commit's packages/envoy/internal is not d00aca34's ($base_tree)"
require_tree "$base_tree" "the head d00aca34"
git -C "$root" apply "$here/forcing.patch" || die "forcing.patch does not apply to the head"
require_tree "$head_tree" "the head with the forcing, $head_commit"
echo "control.sh: building head"
(cd "$envoy" && scripts/forced-order.sh -server 2.15.4 -norace -tests TestLastSeqFaultTheRoleClaimBeforeLanding -build-only "$work/head" ./internal/lastseqfault/) ||
  die "the build of head failed"

summary=()
holds=1
for n in 1 2 3; do
  out="$work/run-$n.log"
  echo "control.sh: ===== run $n: head ($head_commit), late $late, started $(date -u +%H:%M:%SZ) ====="
  (cd "$envoy" && LASTSEQFAULT_REPORT="$work/report-$n.jsonl" LASTSEQFAULT_HEAD="$head_commit" LASTSEQFAULT_REQUIRE=1 LASTSEQFAULT_FORCE_LATE_LANDING="$late" \
    scripts/forced-order.sh -timeout 5m -tests "$trial" -binaries "$work/head" ./internal/lastseqfault/) >"$out" 2>&1
  status=$?
  cat "$out"
  if [ "$status" -ne 0 ] && grep -qF -- "$named" "$out"; then verdict="failed at the named assertion"; else verdict="DID NOT FAIL AT THE NAMED ASSERTION"; holds=0; fi
  summary+=("run $n: head, late $late, exit $status: $verdict")
  while IFS= read -r line; do
    summary+=("    ${line:0:700}")
  done < <(grep -E -- "forcing:|answered before its held write|send gave up|send gives up|budget ran out|released write's last-sequence check|Envoy's code shows|--- (PASS|FAIL): $trial" "$out")
done

echo "control.sh: ===== summary, node host $(hostname), NODE_NAME ${NODE_NAME:-unset} ====="
printf '%s\n' "${summary[@]}"
if [ "$holds" -eq 1 ]; then
  echo "control.sh: the control holds: each run failed at: $named"
  exit 0
fi
echo "control.sh: the control does not hold"
exit 1
