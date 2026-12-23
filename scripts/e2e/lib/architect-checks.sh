# shellcheck shell=bash
# What mode-switch.sh does around the rig's run. Sourced, never run.
#
# The entry script sets, then calls arch_check_main "$@" as its last command:
#
#   root          the checkout
#   arch_name     the script's name and evidence prefix (mode-switch)
#   arch_prefix   its variables' prefix (MODE_SWITCH: MODE_SWITCH_EVIDENCE_DIR, _PREBUILT)
#   arch_evidence the optional evidence directory, otherwise a fresh directory
#   arch_prebuilt the optional prebuilt directory, otherwise LIVE_RIG_PREBUILT
#   arch_pattern  the driver's -test.run
#   arch_arm_env  the variable the driver reads the arm from
#   arch_mutated  an associative array: each control, which runs from a scratch copy of the
#                 checkout with its one mutation (<arch_name>/mutate.py <copy> <control>), the
#                 value `daemon` where the mutation is of the daemon the driver runs, whose
#                 prebuilt driver is then driver.<control>
#
# Each run captures texts that no model reads: the person or agent who runs the check reads them.
# The check's run captures them from this checkout, and a control's run from its mutated copy. A
# run exits 0 when its driver passed every step, each of which fails only where the run could not
# capture its text, and its last line says CAPTURED, never PASS. Every pane runs on the driver's
# scripted stand-in, so the run unsets any model key it is given. Inputs: LEGION_TEST_PG_DSN and
# LEGION_OMP_PATH, as lib/live-rig.sh reads them; <PREFIX>_EVIDENCE_DIR, optional; <PREFIX>_PREBUILT or
# LIVE_RIG_PREBUILT, optional, a directory a build Job filled from this same checkout (driver,
# legion, legiond, dispatch, dev-oidc-issuer, envoy-listener, grants.json, and driver.<control> for
# each control that mutates the daemon), so the run builds nothing in Go.

# arch_check_main ARGS: the whole run.
arch_check_main() {
  local arm=check
  while [ $# -gt 0 ]; do
    case $1 in
      --control)
        if [ -z "${2:-}" ] || [ -z "${arch_mutated[${2:-none}]+set}" ]; then
          echo "FAIL setup: --control takes one of ${!arch_mutated[*]}, not '${2:-}'" >&2
          exit 2
        fi
        arm=$2
        shift 2
        ;;
      *)
        echo "FAIL setup: unknown argument '$1': this script takes --control <name>" >&2
        exit 2
        ;;
    esac
  done
  local prebuilt_var=${arch_prefix}_PREBUILT
  local evidence=${arch_evidence:-}
  [ -n "$evidence" ] || evidence=$(mktemp -d "${TMPDIR:-/tmp}/$arch_name-$arm-evidence.XXXXXXXX")
  mkdir -p "$evidence"
  local prebuilt=${arch_prebuilt:-${LIVE_RIG_PREBUILT:-}}
  local mutated=${arch_mutated[$arm]:-}
  arch_evidence=$evidence arch_arm=$arm
  arch_kit=$(mktemp -d "${TMPDIR:-/tmp}/$arch_name-kit.XXXXXXXX")
  trap 'rm -rf "$arch_kit"' EXIT
  arch_say "evidence $evidence; head $(git -C "$root" rev-parse HEAD 2>/dev/null || echo unknown); model standin; prebuilt ${prebuilt:-none}; mutation ${mutated:-none}"
  if [ -n "$prebuilt" ]; then
    local name
    for name in driver legion legiond dispatch dev-oidc-issuer envoy-listener grants.json; do
      [ -s "$prebuilt/$name" ] || arch_die "$prebuilt_var names $prebuilt, which holds no $name" 2
    done
  fi
  # shellcheck source-path=SCRIPTDIR source=controller-rig.sh
  . "$root/scripts/e2e/lib/controller-rig.sh"
  controller_rig_omp_binary

  local run_root=$root
  if [ -n "$mutated" ]; then
    run_root=$arch_kit/copy
    arch_copy "$run_root" || arch_die "could not make the scratch copy of the checkout"
    python3 "$root/scripts/e2e/$arch_name/mutate.py" "$run_root" "$arm" >"$evidence/mutation.diff" ||
      arch_die "the $arm mutation did not apply; see $evidence/mutation.diff"
    arch_say "the scratch copy $run_root carries the $arm mutation ($(grep -c '^[-+][^-+]' "$evidence/mutation.diff") changed lines; $evidence/mutation.diff)"
    if [ -n "$prebuilt" ] && [ "$mutated" = daemon ]; then
      [ -s "$prebuilt/driver.$arm" ] || arch_die "$prebuilt_var names $prebuilt, which holds no driver.$arm, the driver built from the $arm copy" 2
      mkdir -p "$arch_kit/prebuilt"
      for name in "$prebuilt"/*; do ln -s "$name" "$arch_kit/prebuilt/$(basename "$name")"; done
      rm -f "$arch_kit/prebuilt/driver"
      ln -s "$prebuilt/driver.$arm" "$arch_kit/prebuilt/driver"
      prebuilt=$arch_kit/prebuilt
    fi
  fi

  local status=0
  (
    controller_rig_unset_session
    unset LEGION_E2E_MODEL_KEY_COMMAND LEGION_E2E_MODEL_KEY_FILE
    export GOMAXPROCS=${GOMAXPROCS:-2}
    export "$arch_arm_env=$arm"
    controller_rig_prebuilt "$prebuilt" "$run_root"
    # lib/live-daemon-proof.sh, which lib/live-rig.sh sources, empties `evidence` as it loads.
    rig_evidence=$evidence
    export LEGION_E2E_REPO_ROOT=$run_root
    # The controls mutate daemon code and role text, not these libraries.
    # shellcheck source-path=SCRIPTDIR source=live-rig.sh
    . "$root/scripts/e2e/lib/live-rig.sh"
    root=$run_root
    live_rig_proof "$arch_name $arm capture" "$arch_name-$arm" "$arch_pattern" "$rig_evidence" pass standin
  ) || status=$?
  arch_say "the rig's run exited $status (its transcript: $evidence/transcript.log)"
  local failed
  failed=$(grep -E '^FAIL [a-z0-9-]+ at ' "$evidence/proof.log" 2>/dev/null || true)
  [ -z "$failed" ] || arch_say "the steps that failed: ${failed//$'\n'/; }"
  [ "$status" -eq 0 ] || arch_die "the $arm run did not capture its texts ($status); see $evidence/proof.log" "$status"
  arch_say "CAPTURED ($arm): the texts and report.json are in $evidence, for the person or agent who runs the check to read; no model read them"
}

# arch_copy DIR: a scratch copy of the checkout (lib/controller-rig.sh's controller_rig_scratch_copy)
# with its packages installed afresh, which the control's mutation then changes.
arch_copy() {
  controller_rig_scratch_copy "$1" &&
    (cd "$1" && bun install --frozen-lockfile) >>"$arch_evidence/run.log" 2>&1
}

arch_say() { echo "${arch_name}[$arch_arm]: $*" | tee -a "$arch_evidence/run.log"; }

arch_die() {
  arch_say "FAIL $1"
  exit "${2:-1}"
}

# say is what lib/controller-rig.sh's helpers write through.
say() { arch_say "$@"; }
