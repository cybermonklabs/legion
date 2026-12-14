#!/usr/bin/env bash
# stalled-work.sh runs part one of the stalled-work check and its negative controls:
#
#   bash scripts/e2e/stalled-work.sh --part one                            # part one
#   bash scripts/e2e/stalled-work.sh --part one --control <tell-once|cap-multiples|notice-at-two|tester-fail-counts-none|conflict-excused>
#
# Part one feeds one issue scripted review and test events through a whole daemon from the head,
# in a scratch project with review_round_cap at its default: a request for changes by the review
# App, a tester's fail, a request for changes under the daemon's open request to merge the base
# forward, and a fourth request for changes, each one round, and reads the notices the daemon
# sends the architect after each round. Its driver is
# TestTheArchitectIsToldOfStalledWorkFromTheCapLive
# (packages/daemon/internal/daemon/stalled_work_live_test.go), on the whole-daemon harness
# (lib/live-daemon-proof.sh), with each role a session the driver plays; it runs no model.
#
# Each run exits 0 only when its expectation holds: the part passes every step, and a control
# fails at its line:
#   tell-once                FAIL round-4-sends-it-again at notice-at-4
#   cap-multiples            FAIL round-4-sends-it-again at notice-at-4
#   notice-at-two            FAIL the-tester-fail-is-round-2 at pr-blocked-at-2
#   tester-fail-counts-none  FAIL the-tester-fail-is-round-2 at rounds-at-2
#   conflict-excused         FAIL the-conflict-round-reaches-the-cap at rounds-at-3
# Each control's driver is built from a scratch copy of this checkout carrying one change to the
# daemon's count of rounds (scripts/e2e/scratch-world/mutate.mjs says which).
#
# Inputs: LEGION_TEST_PG_DSN, as lib/live-daemon-proof.sh reads it. STALLED_WORK_EVIDENCE_DIR,
# optional, is the evidence directory. STALLED_WORK_PREBUILT (or LIVE_RIG_PREBUILT), optional,
# names a build Job's directory holding driver, and driver-<control> for each control,
# each built with `go test -c -tags e2e ./internal/daemon` from this checkout or from the scratch
# copy its control's mutation was laid over.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"

part='' arm=check
declare -A one_controls=(
  [tell-once]='FAIL round-4-sends-it-again at notice-at-4'
  [cap-multiples]='FAIL round-4-sends-it-again at notice-at-4'
  [notice-at-two]='FAIL the-tester-fail-is-round-2 at pr-blocked-at-2'
  [tester-fail-counts-none]='FAIL the-tester-fail-is-round-2 at rounds-at-2'
  [conflict-excused]='FAIL the-conflict-round-reaches-the-cap at rounds-at-3'
)
while [ $# -gt 0 ]; do
  case $1 in
    --part)
      case "${2:-}" in
        one) part=$2 ;;
        *)
          echo "FAIL setup: --part takes one, not '${2:-}'" >&2
          exit 2
          ;;
      esac
      shift 2
      ;;
    --control)
      arm=${2:-}
      [ -n "${2:-}" ] || { echo "FAIL setup: --control needs a name" >&2; exit 2; }
      shift 2
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': stalled-work.sh takes --part one and, optionally, --control <name>" >&2
      exit 2
      ;;
  esac
done
[ -n "$part" ] || {
  echo "FAIL setup: name the part to run with --part" >&2
  exit 2
}
if [ "$arm" != check ] && [ -z "${one_controls[$arm]+set}" ]; then
  echo "FAIL setup: part one's --control takes one of ${!one_controls[*]}, not '$arm'" >&2
  exit 2
fi

evidence=${STALLED_WORK_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/stalled-work-$part-$arm-evidence.XXXXXXXX")}
mkdir -p "$evidence"
kit=$(mktemp -d "${TMPDIR:-/tmp}/stalled-work-kit.XXXXXXXX")
trap 'rm -rf "$kit"' EXIT
log=$evidence/run.log
say() { echo "stalled-work[$part $arm]: $*" | tee -a "$log"; }
die() {
  say "FAIL $1"
  exit "${2:-1}"
}
started_at=$(date +%s)
prebuilt=${STALLED_WORK_PREBUILT:-${LIVE_RIG_PREBUILT:-}}
say "evidence $evidence; head $(git -C "$root" rev-parse HEAD 2>/dev/null || echo unknown); prebuilt ${prebuilt:-none}"

# The driver: the checkout's, a control's prebuilt one, or one built here from a scratch copy that
# carries the control's mutation.
driver=''
if [ -n "$prebuilt" ]; then
  name=driver
  [ "$arm" = check ] || name=driver-$arm
  [ -s "$prebuilt/$name" ] || die "STALLED_WORK_PREBUILT or LIVE_RIG_PREBUILT names $prebuilt, which holds no $name" 2
  cp "$prebuilt/$name" "$kit/driver" && chmod 0755 "$kit/driver" || die "could not take the prebuilt $name"
  driver=$kit/driver
elif [ "$arm" != check ]; then
  # Keep the canonical workspace, checksums and every module go.work uses at the same relative
  # paths, so the control's build uses the checkout's dependency versions.
  copy=$kit/copy
  # shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
  . "$root/scripts/e2e/lib/controller-rig.sh"
  go -C "$root" work edit -json "$root/go.work" >"$kit/workspace.json" || die "could not read the Go workspace"
  jq -j '.Use[].DiskPath + "\u0000"' "$kit/workspace.json" >"$kit/workspace-paths" ||
    die "could not read the Go workspace's module paths"
  mapfile -d '' -t workspace_paths <"$kit/workspace-paths"
  controller_rig_scratch_copy "$copy" go.work go.work.sum "${workspace_paths[@]}" || die "could not make the scratch copy"
  bun "$root/scripts/e2e/scratch-world/mutate.mjs" "$copy" "$arm" | tee -a "$log" || die "the $arm mutation did not apply"
  diff -ru "$root/packages/daemon/internal" "$copy/packages/daemon/internal" >"$evidence/mutation.diff" || true
  say "the scratch copy carries the $arm mutation ($(grep -c '^[-+][^-+]' "$evidence/mutation.diff") changed lines; $evidence/mutation.diff)"
  go -C "$copy/packages/daemon" test -c -tags e2e -vet=off -o "$kit/driver" ./internal/daemon >>"$log" 2>&1 ||
    die "the $arm control's driver did not build from the scratch copy; see $log"
  driver=$kit/driver
fi

status=0
(
  # lib/live-daemon-proof.sh empties `evidence` and `driver` as it loads.
  proof_evidence=$evidence proof_driver=${driver:-}
  # shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
  . "$root/scripts/e2e/lib/live-daemon-proof.sh"
  live_daemon_proof "stalled work part one $arm" "stalled-work-one-$arm" TestTheArchitectIsToldOfStalledWorkFromTheCapLive \
    "$proof_evidence" 20m "$proof_driver"
) || status=$?
say "the run exited $status (its transcript: $evidence/transcript.log)"
steps=$(grep -E '^(ok|FAIL) [a-z0-9-]+ ' "$evidence/proof.log" 2>/dev/null || true)
say "the driver's steps: ${steps//$'\n'/; }"
if [ "$arm" != check ]; then
  want=${one_controls[$arm]}
  if grep -qF -- "$want (" "$evidence/proof.log" 2>/dev/null; then
    say "PASS ($arm): the run failed where the control must: $(grep -F -- "$want (" "$evidence/proof.log" | head -1)"
    exit 0
  fi
  die "the control $arm did not fail where it must: no line \"$want\" in $evidence/proof.log"
fi
[ "$status" -eq 0 ] || die "part one failed ($status); see $evidence/proof.log" "$status"
say "PASS (part one) in $(($(date +%s) - started_at))s; evidence $evidence"
