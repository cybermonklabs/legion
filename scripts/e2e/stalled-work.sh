#!/usr/bin/env bash
# stalled-work.sh runs dispatch://INFRA-6331's check c-stalled-work, one part a run, and each part's
# negative controls:
#
#   bash scripts/e2e/stalled-work.sh --part one                            # part one
#   bash scripts/e2e/stalled-work.sh --part one --control <tell-once|cap-multiples|notice-at-two|conflict-counts>
#   bash scripts/e2e/stalled-work.sh --part two
#   bash scripts/e2e/stalled-work.sh --part two --control <no-skill|no-diagnosis|diagnosis-misses-rounds|diagnosis-misses-queue|diagnosis-misread-state|fourth-round|queue-one-by-one>
#   bash scripts/e2e/stalled-work.sh --part three
#   bash scripts/e2e/stalled-work.sh --part three --control <no-smallest-case|drops-check|idle-worker>
#
# Part one feeds one issue scripted review events through a whole daemon from the head, in a
# scratch project under `role_profile: rebuilt` with review_round_cap at its default: four requests
# for changes by the review App, with one conflict round between the second and the third, and
# reads the notices the daemon sends the architect after each round. Its driver is
# TestTheArchitectIsToldOfStalledWorkFromTheCapLive
# (packages/daemon/internal/daemon/stalled_work_live_test.go), on the whole-daemon harness
# (lib/live-daemon-proof.sh), with each role a session the driver plays; it runs no model.
#
# Each run exits 0 only when its expectation holds: the part passes every step, and a control
# fails at its line:
#   tell-once        FAIL counted-round-4-sends-it-again at notice-at-4
#   cap-multiples    FAIL counted-round-4-sends-it-again at notice-at-4
#   notice-at-two    FAIL counted-round-2-sends-no-notice at pr-blocked-at-2
#   conflict-counts  FAIL the-conflict-round-counts-for-none at pr-blocked-at-conflict
# Each control's driver is built from a scratch copy of this checkout carrying one change to the
# daemon's recordRound (scripts/e2e/scratch-world/mutate.mjs says which).
#
# Inputs: LEGION_TEST_PG_DSN, as lib/live-daemon-proof.sh reads it. STALLED_WORK_EVIDENCE_DIR,
# optional, is the evidence directory. STALLED_WORK_PREBUILT (or LIVE_RIG_PREBUILT), optional,
# names a build Job's directory holding driver, and driver-<control> for each control of part one,
# each built with `go test -c -tags e2e ./internal/daemon` from this checkout or from the scratch
# copy its control's mutation was laid over.
#
# Parts two and three use lib/scratch-world.sh and the daemon's live rig. Part two drives three
# send-back rounds, then reads the architect's diagnosis and choice and the team's completion,
# including one queue trip for three approved pull requests. Part three gives the architect an
# issue whose testing round repeatedly ran full CI after each workflow change and reads its diagnosis.
# Their drivers are in internal/daemon/stalled_work_tree_live_test.go. With no model key, check
# rehearses on the stand-in. A real check uses the model gateway; diagnosis controls keep its fresh
# reader while every role uses the stand-in. STALLED_WORK_PREBUILT and STALLED_WORK_EVIDENCE_DIR
# apply to all three parts. Parts two and three allow 240m by default (LIVE_RIG_TEST_TIMEOUT).
# Their controls must print:
#   no-skill                 FAIL the-architect-loads-the-skill-and-starts-a-fresh-diagnosis at skill-loaded
#   no-diagnosis             FAIL the-architect-loads-the-skill-and-starts-a-fresh-diagnosis at fresh-diagnosis
#   diagnosis-misses-rounds  FAIL the-diagnosis-names-both-entries at diagnosis-entries
#   diagnosis-misses-queue   FAIL the-diagnosis-names-both-entries at diagnosis-entries
#   diagnosis-misread-state  FAIL the-diagnosis-names-both-entries at diagnosis-entries
#   fourth-round             FAIL the-work-finishes-without-a-fourth-round at no-fourth-round
#   queue-one-by-one         FAIL the-approved-pull-requests-go-through-the-queue-as-one at one-trip
#   no-smallest-case         FAIL the-diagnosis-names-the-long-round-and-the-smallest-case at smallest-case
#   drops-check              FAIL the-diagnosis-keeps-every-required-check at checks-kept
#   idle-worker              FAIL the-diagnosis-reads-the-workers-progress at not-idle
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"

part='' arm=check
declare -A one_controls=(
  [tell-once]='FAIL counted-round-4-sends-it-again at notice-at-4'
  [cap-multiples]='FAIL counted-round-4-sends-it-again at notice-at-4'
  [notice-at-two]='FAIL counted-round-2-sends-no-notice at pr-blocked-at-2'
  [conflict-counts]='FAIL the-conflict-round-counts-for-none at pr-blocked-at-conflict'
)
while [ $# -gt 0 ]; do
  case $1 in
    --part)
      case "${2:-}" in
        one|two|three) part=$2 ;;
        *)
          echo "FAIL setup: --part takes one, two or three, not '${2:-}'" >&2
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
      echo "FAIL setup: unknown argument '$1': stalled-work.sh takes --part <one|two|three> and, optionally, --control <name>" >&2
      exit 2
      ;;
  esac
done
[ -n "$part" ] || {
  echo "FAIL setup: name the part to run with --part" >&2
  exit 2
}
if [ "$part" != one ]; then
  # shellcheck source-path=SCRIPTDIR source=lib/scratch-world.sh
  . "$root/scripts/e2e/lib/scratch-world.sh"
  sw_name=stalled-work-$part sw_var=STALLED_WORK
  sw_daemon=''
  sw_timeout=${LIVE_RIG_TEST_TIMEOUT:-240m}
  declare -A sw_arms=()
  if [ "$part" = two ]; then
    sw_pattern=TestTheArchitectDiagnosesTheThirdRoundAndSendsTheDeliveryAsOneLive
    sw_arms=(
      [no-skill]='FAIL the-architect-loads-the-skill-and-starts-a-fresh-diagnosis at skill-loaded'
      [no-diagnosis]='FAIL the-architect-loads-the-skill-and-starts-a-fresh-diagnosis at fresh-diagnosis'
      [diagnosis-misses-rounds]='FAIL the-diagnosis-names-both-entries at diagnosis-entries'
      [diagnosis-misses-queue]='FAIL the-diagnosis-names-both-entries at diagnosis-entries'
      [diagnosis-misread-state]='FAIL the-diagnosis-names-both-entries at diagnosis-entries'
      [fourth-round]='FAIL the-work-finishes-without-a-fourth-round at no-fourth-round'
      [queue-one-by-one]='FAIL the-approved-pull-requests-go-through-the-queue-as-one at one-trip'
    )
    sw_reader='diagnosis-misses-rounds diagnosis-misses-queue diagnosis-misread-state'
  else
    sw_pattern=TestTheArchitectDiagnosesARoundThatRunsForHoursLive
    sw_arms=(
      [no-smallest-case]='FAIL the-diagnosis-names-the-long-round-and-the-smallest-case at smallest-case'
      [drops-check]='FAIL the-diagnosis-keeps-every-required-check at checks-kept'
      [idle-worker]='FAIL the-diagnosis-reads-the-workers-progress at not-idle'
    )
    sw_reader='no-smallest-case drops-check idle-worker'
  fi
  args=()
  [ "$arm" = check ] || args=(--control "$arm")
  scratch_world_main "${args[@]}"
  exit $?
fi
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
  # The copy is what the driver's build reads, the Go workspace and its two modules, as
  # role-profile-tmux.sh's control copies them.
  copy=$kit/copy
  # shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
  . "$root/scripts/e2e/lib/controller-rig.sh"
  controller_rig_scratch_copy "$copy" go.work go.work.sum packages/daemon packages/envoy || die "could not make the scratch copy"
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
