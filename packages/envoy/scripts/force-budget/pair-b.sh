#!/usr/bin/env bash
# Scratch kit of #13519, not for merge: the forced case of the head's check (b), a success that
# arrives past the send's give-up after a check seen before it, in
# TestLastSeqFaultTheRoleClaimBeforeLanding/transient/envoy (row A4, before landing) on the hooked
# nats-server 2.15.4.
#
# usage: pair-b.sh
#
# From this checkout, which must hold the head's packages/envoy/internal (base_tree), the script
# builds the hooked test binary of internal/lastseqfault twice: the head with forcing-b.patch, and
# the head with rb.patch (revert arm R(b): only the (b) clause of release()'s post-answer switch
# removed) and then the same forcing-b.patch. Each build's tree is held to the tree of its pushed
# commit. Then it runs the trial head, R(b), head, R(b), head, R(b) with
# LASTSEQFAULT_FORCE_APPLY_HOLD=1. On the stream leader, member 0, the released write's apply
# (stream.apply, between its check and its acknowledgement) is held, so the writer's send gives up;
# the writer's cleanup read of its claim, a $JS.API.STREAM.MSG.GET at member 0's API worker
# (api.worker), is held too. Once that read is held the apply is let go, and once member 0 stored
# the write the read is let go, so it reads the writer's own claim and the claim answers success.
#
# Expected, stated before any counted run (README-b.md):
#   head: the trial fails at (b), "… and its answer after that is a success, which Envoy's
#     read-back of the record gives whether or not the write landed" (head_named).
#   R(b): the trial does not fail at (b), and comes out as rb_expect says: pass, fail, or record.
# The pair holds where every run comes out as expected. It exits 0 where it does, 1 where not, 70
# where the kit could not run.
set -u

here="$(cd "$(dirname "$0")" && pwd)"
root="$(git -C "$here" rev-parse --show-toplevel)" || exit 70
envoy="$root/packages/envoy"
trial=TestLastSeqFaultTheRoleClaimBeforeLanding/transient/envoy
head_named="and its answer after that is a success, which Envoy's read-back of the record gives whether or not the write landed"
rb_expect=record
base_label=d00aca34
base_tree=bec22280bad2754e1d6dd01e309ebdbfccdf0e7a
head_commit=53842928d062f40303cdc1e606cebef29f3e45bc
head_tree=1e2529c383a075b1291405465072a06f8e925e91
rb_commit=6ef24d56346087d0fc40722c80ed76bf6e92017f
rb_tree=e6a9747dc53dc909b9918479ac869569de628b46

die() {
  echo "pair-b.sh: $*" >&2
  exit 70
}

[ $# -eq 0 ] || die "usage: pair-b.sh"

work="$(mktemp -d)"
echo "pair-b.sh: node: host $(hostname), NODE_NAME ${NODE_NAME:-unset}, $(uname -m), $(nproc) CPUs, kit commit $(git -C "$root" rev-parse HEAD), work $work"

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
  echo "pair-b.sh: packages/envoy/internal is tree $got, that of $2"
}

build() {
  echo "pair-b.sh: building $1"
  (cd "$envoy" && scripts/forced-order.sh -server 2.15.4 -norace -tests TestLastSeqFaultTheRoleClaimBeforeLanding -build-only "$work/$1" ./internal/lastseqfault/) ||
    die "the build of $1 failed"
}

[ "$(git -C "$root" rev-parse HEAD:packages/envoy/internal)" = "$base_tree" ] ||
  die "this commit's packages/envoy/internal is not $base_label's ($base_tree)"
require_tree "$base_tree" "the head $base_label"
git -C "$root" apply "$here/forcing-b.patch" || die "forcing-b.patch does not apply to the head"
require_tree "$head_tree" "the head with the (b) forcing, $head_commit"
build head
git -C "$root" apply -R "$here/forcing-b.patch" || die "forcing-b.patch does not come off the head"
git -C "$root" apply "$here/rb.patch" || die "rb.patch does not apply to the head"
git -C "$root" apply "$here/forcing-b.patch" || die "forcing-b.patch does not apply to R(b)"
require_tree "$rb_tree" "R(b) with the (b) forcing, $rb_commit"
build rb

summary=()
holds=1
n=0
run() {
  local arm=$1 commit=$head_commit status verdict out report
  [ "$arm" = head ] || commit=$rb_commit
  n=$((n + 1))
  out="$work/run-$n-$arm.log"
  report="$work/report-$n-$arm.jsonl"
  echo "pair-b.sh: ===== run $n: $arm ($commit), started $(date -u +%H:%M:%SZ) ====="
  (cd "$envoy" && LASTSEQFAULT_REPORT="$report" LASTSEQFAULT_HEAD="$commit" LASTSEQFAULT_REQUIRE=1 LASTSEQFAULT_FORCE_APPLY_HOLD=1 \
    scripts/forced-order.sh -timeout 5m -tests "$trial" -binaries "$work/$arm" ./internal/lastseqfault/) >"$out" 2>&1
  status=$?
  cat "$out"
  if [ "$arm" = head ]; then
    if [ "$status" -ne 0 ] && grep -qF -- "$head_named" "$out"; then verdict="failed at (b), as expected"; else verdict="DID NOT FAIL AT (b)"; holds=0; fi
  elif grep -qF -- "$head_named" "$out"; then
    verdict="FAILED AT (b), WHICH R(b) HAS NOT"
    holds=0
  else
    case $rb_expect in
      pass) if [ "$status" -eq 0 ] && grep -q -- "--- PASS: $trial " "$out"; then verdict="passed, as expected"; else verdict="DID NOT PASS"; holds=0; fi ;;
      fail) if [ "$status" -ne 0 ]; then verdict="failed, as expected"; else verdict="DID NOT FAIL"; holds=0; fi ;;
      *) verdict="outcome recorded, exit $status (no expectation set)" ;;
    esac
  fi
  summary+=("run $n: $arm, exit $status: $verdict")
  while IFS= read -r line; do
    summary+=("    ${line:0:700}")
  done < <(grep -E -- "forcing:|Envoy's code shows|answered before its held write|send gave up|send gives up|released write's last-sequence check|to report an event at|lastseqfault.go:[0-9]+:|--- (PASS|FAIL): $trial" "$out")
  if [ -s "$report" ]; then
    summary+=("    report: $(jq -c '{head, interpreted, harm, two_holders, lost, answers, faulted_the_check, stored}' "$report" | cut -c1-900)")
  fi
}

for _ in 1 2 3; do
  run head
  run rb
done

echo "pair-b.sh: ===== summary, node host $(hostname), NODE_NAME ${NODE_NAME:-unset} ====="
printf '%s\n' "${summary[@]}"
if [ "$holds" -eq 1 ]; then
  echo "pair-b.sh: the pair holds: each head run failed at (b), and no R(b) run did"
  exit 0
fi
echo "pair-b.sh: the pair does not hold"
exit 1
