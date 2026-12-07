# shellcheck shell=bash disable=SC2154 # root, slug, test_pattern, expected and expected_ok are the caller's
# What the role-behaviour checks' entry scripts (comments.sh, defect-class.sh, no-idle-merge.sh,
# task-skills.sh, fast-loop.sh, legion-skills.sh and review-text-fixes.sh) do alike around
# lib/live-rig.sh's run of their driver (packages/daemon/internal/daemon/role_scratch_live_test.go
# and the check's own test).
# Sourced, never run. The entry script sets `set -euo pipefail`, root, and:
#
#   slug           the check without its c- prefix, which names the run's files and its inputs
#                  (<SLUG>_EVIDENCE_DIR, <SLUG>_PREBUILT, <SLUG>_MINUTES, with - read as _)
#   test_pattern   the driver's -test.run
#   expected       an associative array: each negative control's name, and the FAIL lines its run
#                  must print, `<step> at <assertion>`, several joined by |
#   expected_ok    optional, the same for the steps a control's run must still pass, `<step>`
#   profiles       optional, the role profiles the check runs under (--profile), the first the
#                  default
#   gateway_controls  optional, the controls that run every pane on the model gateway as the check
#                  does, space separated; every other control runs on the stand-in
#
# and calls role_scratch_main "$@" as its last command. It takes:
#
#   (none)               the check: every pane on the model gateway, which the run names with
#                        LEGION_E2E_MODEL_KEY_COMMAND (an Oh My Pi !command that prints the key) or
#                        LEGION_E2E_MODEL_KEY_FILE, at LEGION_E2E_MODEL_BASE_URL (ANTHROPIC_BASE_URL
#                        where unset); it exits 0 only when every step passes
#   --rehearse           the stand-in playing every act the check reads, which proves the driver's
#                        plumbing and its reads, never the check; it exits 0 when every step passes
#   --control <name>     one negative control; it exits 0 only when the run fails at each line the
#                        control names and passes each step it must still pass
#   --profile <name>     where the check runs under more than one role profile
#
# A stand-in run's reader, the fresh model session that makes the judgments code cannot, runs on
# the gateway the same inputs name: the script hands them to the driver as the reader's
# (LEGION_E2E_ROLE_READER_KEY_COMMAND, LEGION_E2E_ROLE_READER_BASE_URL) and takes them from the
# rig, whose stand-in run names no key. LEGION_TEST_PG_DSN and LEGION_OMP_PATH are lib/live-rig.sh's.
# <SLUG>_PREBUILT, optional, names a directory a build Job filled from this same checkout (driver,
# legion, dispatch, envoy-listener, grants.json), as lib/live-rig.sh's LIVE_RIG_PREBUILT, so the run
# builds nothing in Go; LIVE_RIG_PREBUILT itself is read where it is unset.

# shellcheck source-path=SCRIPTDIR source=controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"

role_scratch_main() {
  local upper arm=model profile='' prebuilt evidence started_at status=0 expect=pass key_command key_file base want ok missing failed name backend
  local -a wants oks
  # expected_ok is optional: an entry script that declares none holds no control to a step it passes.
  declare -p expected_ok >/dev/null 2>&1 || declare -gA expected_ok=()
  upper=$(tr 'a-z-' 'A-Z_' <<<"$slug")
  local prebuilt_var=${upper}_PREBUILT evidence_var=${upper}_EVIDENCE_DIR minutes_var=${upper}_MINUTES
  if [ -n "${profiles:-}" ]; then
    profile=${profiles%% *}
  fi
  while [ $# -gt 0 ]; do
    case $1 in
      --rehearse) arm=rehearse; shift ;;
      --control)
        [ -n "${2:-}" ] && [ -n "${expected[$2]+set}" ] || {
          echo "FAIL setup: --control takes one of: ${!expected[*]}; not '${2:-}'" >&2
          exit 2
        }
        arm=$2
        shift 2
        ;;
      --profile)
        [ -n "${profiles:-}" ] && [[ " $profiles " == *" ${2:-} "* ]] || {
          echo "FAIL setup: --profile takes one of: ${profiles:-none}; not '${2:-}'" >&2
          exit 2
        }
        profile=$2
        shift 2
        ;;
      *)
        echo "FAIL setup: unknown argument '$1': this script takes --rehearse, --control <name>${profiles:+ or --profile <name>}" >&2
        exit 2
        ;;
    esac
  done
  backend=standin
  if [ "$arm" = model ] || [[ " ${gateway_controls:-} " == *" $arm "* ]]; then
    backend=gateway
  fi
  if [ "$arm" != model ] && [ "$arm" != rehearse ]; then expect=fail; fi
  name="${slug}[$arm${profile:+ $profile}]"
  prebuilt=${!prebuilt_var:-${LIVE_RIG_PREBUILT:-}}
  if [ -n "$prebuilt" ]; then
    for want in driver legion dispatch envoy-listener grants.json; do
      [ -s "$prebuilt/$want" ] || {
        echo "FAIL setup: the prebuilt directory $prebuilt holds no $want" >&2
        exit 2
      }
    done
  fi
  evidence=${!evidence_var:-}
  [ -n "$evidence" ] || evidence=$(mktemp -d "${TMPDIR:-/tmp}/$slug-$arm-evidence.XXXXXXXX")
  mkdir -p "$evidence"
  started_at=$(date +%s)
  say() { echo "$name: $*" | tee -a "$evidence/run.log"; }
  say "evidence $evidence; head $(git -C "$root" rev-parse HEAD 2>/dev/null || echo unknown); prebuilt ${prebuilt:-none}"
  controller_rig_omp_binary

  key_command=${LEGION_E2E_MODEL_KEY_COMMAND:-}
  key_file=${LEGION_E2E_MODEL_KEY_FILE:-}
  base=${LEGION_E2E_MODEL_BASE_URL:-${ANTHROPIC_BASE_URL:-}}
  if [ "$backend" = gateway ]; then
    [ -n "$base" ] && { [ -n "$key_command" ] || [ -n "$key_file" ]; } || {
      say "FAIL setup: the check runs on the model gateway: name LEGION_E2E_MODEL_KEY_COMMAND or LEGION_E2E_MODEL_KEY_FILE, and LEGION_E2E_MODEL_BASE_URL or ANTHROPIC_BASE_URL"
      exit 2
    }
  else
    [ -z "$key_file" ] || key_command=${key_command:-"cat $key_file"}
  fi

  (
    controller_rig_unset_session
    export GOMAXPROCS=${GOMAXPROCS:-2} GOFLAGS=${GOFLAGS:--p=1}
    export LEGION_E2E_ROLE_SCRATCH_ARM=$arm LEGION_E2E_ROLE_SCRATCH_PROFILE=$profile
    export LEGION_E2E_ROLE_SCRATCH_BACKEND=$backend
    export LEGION_E2E_ROLE_SCRATCH_MINUTES=${!minutes_var:-}
    export LIVE_RIG_TEST_TIMEOUT=${LIVE_RIG_TEST_TIMEOUT:-6h}
    if [ "$backend" = standin ]; then
      # The stand-in's run names no key to the rig, which refuses one it would not read; its reader
      # takes the gateway under names of its own.
      export LEGION_E2E_ROLE_READER_KEY_COMMAND=$key_command LEGION_E2E_ROLE_READER_BASE_URL=$base
      export LEGION_E2E_ROLE_READER_MODEL=${LEGION_E2E_MODEL:-}
      unset LEGION_E2E_MODEL_KEY_COMMAND LEGION_E2E_MODEL_KEY_FILE
    fi
    controller_rig_prebuilt "$prebuilt" "$root"
    # lib/live-daemon-proof.sh, which lib/live-rig.sh sources, empties `evidence` as it loads.
    rig_evidence=$evidence
    # shellcheck source-path=SCRIPTDIR source=live-rig.sh
    . "$root/scripts/e2e/lib/live-rig.sh"
    live_rig_proof "$name" "$slug-$arm" "$test_pattern" "$rig_evidence" "$expect" "$backend"
  ) || status=$?
  say "the rig's run exited $status (its transcript: $evidence/transcript.log)"
  failed=$(grep -E '^FAIL [a-z0-9-]+ at ' "$evidence/proof.log" 2>/dev/null || true)
  say "the steps that failed: ${failed:-none}"

  if [ "$expect" = fail ]; then
    missing=''
    IFS='|' read -r -a wants <<<"${expected[$arm]}"
    for want in "${wants[@]}"; do
      grep -qF -- "FAIL $want (" "$evidence/proof.log" 2>/dev/null || missing="$missing; no line \"FAIL $want\""
    done
    if [ -n "${expected_ok[$arm]:-}" ]; then
      IFS='|' read -r -a oks <<<"${expected_ok[$arm]}"
      for ok in "${oks[@]}"; do
        grep -qE -- "^ok $ok \\(" "$evidence/proof.log" 2>/dev/null || missing="$missing; no line \"ok $ok\""
      done
    fi
    [ -z "$missing" ] || {
      say "FAIL the control $arm did not fail where it must${missing}; see $evidence/proof.log"
      exit 1
    }
    say "PASS ($arm): the run failed where the control must: ${failed//$'\n'/; }"
    exit 0
  fi
  [ "$status" -eq 0 ] || {
    say "FAIL the rig's run failed ($status); see $evidence/proof.log"
    exit "$status"
  }
  say "PASS ($arm) in $(($(date +%s) - started_at))s; evidence $evidence"
}
