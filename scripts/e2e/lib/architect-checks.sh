# shellcheck shell=bash
# What the drivers of dispatch://INFRA-6331's architect checks do alike: pre-design.sh,
# rule-conflicts.sh, mode-switch.sh, found-work.sh and strategy.sh. Sourced, never run.
#
# The entry script sets, then calls arch_check_main "$@" as its last command:
#
#   root          the checkout
#   arch_name     the script's name and evidence prefix (rule-conflicts)
#   arch_prefix   its variables' prefix (RULE_CONFLICTS: RULE_CONFLICTS_EVIDENCE_DIR, _PREBUILT)
#   arch_pattern  the driver's -test.run
#   arch_arm_env  the variable the driver reads the arm from
#   arch_expect   an associative array: each control's name, and the FAIL lines its run must
#                 print, each `<step> at <assertion>`, separated by `|`
#   arch_models   an associative array: each arm's model, `either` (the gateway when the run
#                 names a key, the stand-in otherwise) or `standin` (a planted record, which the
#                 stand-in plays on every run); an arm it does not name is `either`
#   arch_mutated  an associative array: each control that runs from a scratch copy of the checkout
#                 with its one mutation (<arch_name>/mutate.py <copy> <control>), the value `plugin`
#                 where the mutation is of what the panes load, or `daemon` where it is of the
#                 daemon the driver runs, whose prebuilt driver is then driver.<control>
#
# Each run exits 0 only when its expectation holds: the check's run passes every step, and a
# control's run prints each FAIL line arch_expect names for it. Inputs: LEGION_TEST_PG_DSN and
# LEGION_OMP_PATH, as lib/live-rig.sh reads them; the model gateway as lib/live-rig.sh reads it
# (LEGION_E2E_MODEL_KEY_COMMAND or LEGION_E2E_MODEL_KEY_FILE, LEGION_E2E_MODEL_BASE_URL,
# LEGION_E2E_MODEL); <PREFIX>_EVIDENCE_DIR, optional; <PREFIX>_PREBUILT or LIVE_RIG_PREBUILT,
# optional, a directory a build Job filled from this same checkout (driver, legion, dispatch,
# dev-oidc-issuer, envoy-listener, grants.json, and driver.<control> for each control that mutates
# the daemon), so the run builds nothing in Go.

# arch_check_main ARGS: the whole run.
arch_check_main() {
  local arm=check
  # arch_passes, optional: an associative array of the check's own further arms, each run with
  # --arm <name> and held to pass as the check is.
  declare -p arch_passes >/dev/null 2>&1 || declare -gA arch_passes=()
  while [ $# -gt 0 ]; do
    case $1 in
      --control)
        if [ -z "${2:-}" ] || [ -z "${arch_expect[${2:-none}]+set}" ]; then
          echo "FAIL setup: --control takes one of ${!arch_expect[*]}, not '${2:-}'" >&2
          exit 2
        fi
        arm=$2
        shift 2
        ;;
      --arm)
        # An arm of the check's own that must pass, as the check does (arch_passes).
        if [ -z "${2:-}" ] || [ -z "${arch_passes[${2:-none}]+set}" ]; then
          echo "FAIL setup: --arm takes one of ${!arch_passes[*]}, not '${2:-}'" >&2
          exit 2
        fi
        arm=$2
        shift 2
        ;;
      *)
        echo "FAIL setup: unknown argument '$1': this script takes --control <name> or --arm <name>" >&2
        exit 2
        ;;
    esac
  done
  local evidence_var=${arch_prefix}_EVIDENCE_DIR prebuilt_var=${arch_prefix}_PREBUILT
  local evidence=${!evidence_var:-}
  [ -n "$evidence" ] || evidence=$(mktemp -d "${TMPDIR:-/tmp}/$arch_name-$arm-evidence.XXXXXXXX")
  mkdir -p "$evidence"
  local prebuilt=${!prebuilt_var:-${LIVE_RIG_PREBUILT:-}}
  local model=${arch_models[$arm]:-either}
  local mutated=${arch_mutated[$arm]:-}
  arch_evidence=$evidence arch_arm=$arm
  arch_kit=$(mktemp -d "${TMPDIR:-/tmp}/$arch_name-kit.XXXXXXXX")
  trap 'rm -rf "$arch_kit"' EXIT
  arch_say "evidence $evidence; head $(git -C "$root" rev-parse HEAD 2>/dev/null || echo unknown); model $model; prebuilt ${prebuilt:-none}; mutation ${mutated:-none}"
  if [ -n "$prebuilt" ]; then
    local name
    for name in driver legion dispatch dev-oidc-issuer envoy-listener grants.json; do
      [ -s "$prebuilt/$name" ] || arch_die "$prebuilt_var names $prebuilt, which holds no $name" 2
    done
  fi
  # shellcheck source-path=SCRIPTDIR source=controller-rig.sh
  . "$root/scripts/e2e/lib/controller-rig.sh"
  controller_rig_omp_binary
  if [ "$model" = standin ]; then
    # A planted record is the stand-in's to play on every run, so the key goes from this run.
    unset LEGION_E2E_MODEL_KEY_FILE LEGION_E2E_MODEL_KEY_COMMAND
  fi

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

  local expect=pass status=0 passes=no
  if [ "$arm" = check ] || [ -n "${arch_passes[$arm]+set}" ]; then passes=yes; else expect=fail; fi
  (
    controller_rig_unset_session
    export GOMAXPROCS=${GOMAXPROCS:-2}
    export "$arch_arm_env=$arm"
    if [ -n "$prebuilt" ]; then
      export LIVE_RIG_PREBUILT=$prebuilt LEGION_E2E_LEGION_BINARY=$prebuilt/legion LEGION_E2E_PREBUILT_ENVOY=$prebuilt
      export LEGION_E2E_CHECKOUT_ROOT=$run_root LEGION_E2E_NATS_BIN=${LEGION_E2E_NATS_BIN:-$(command -v nats-server)}
    fi
    # lib/live-daemon-proof.sh, which lib/live-rig.sh sources, empties `evidence` as it loads.
    root=$run_root rig_evidence=$evidence
    export LEGION_E2E_REPO_ROOT=$run_root
    # shellcheck source-path=SCRIPTDIR source=live-rig.sh
    . "$root/scripts/e2e/lib/live-rig.sh"
    live_rig_proof "$arch_name $arm" "$arch_name-$arm" "$arch_pattern" "$rig_evidence" "$expect" "$model"
  ) || status=$?
  arch_say "the rig's run exited $status (its transcript: $evidence/transcript.log)"
  local failed
  failed=$(grep -E '^FAIL [a-z0-9-]+ at ' "$evidence/proof.log" 2>/dev/null || true)
  arch_say "the steps that failed: ${failed//$'\n'/; }"
  if [ "$passes" = yes ]; then
    [ "$status" -eq 0 ] || arch_die "the $arm run failed ($status); see $evidence/proof.log" "$status"
    arch_say "PASS ($arm); evidence $evidence"
    return 0
  fi
  local want line
  IFS='|' read -r -a want <<<"${arch_expect[$arm]}"
  for line in "${want[@]}"; do
    grep -qF -- "FAIL $line (" "$evidence/proof.log" 2>/dev/null ||
      arch_die "the control $arm did not fail where it must: no line \"FAIL $line\" in $evidence/proof.log"
  done
  arch_say "PASS ($arm): the run failed where the control must: ${arch_expect[$arm]//|/; }"
}

# arch_copy DIR: a scratch copy of the checkout, the working tree as it stands with no
# node_modules, and its packages installed afresh, which the control's mutation then changes.
arch_copy() {
  mkdir -p "$1" &&
    tar -C "$root" --exclude=./.git --exclude='./node_modules' --exclude='*/node_modules' -cf - . | tar -C "$1" -xf - &&
    (cd "$1" && bun install --frozen-lockfile) >>"$arch_evidence/run.log" 2>&1
}

arch_say() { echo "${arch_name}[$arch_arm]: $*" | tee -a "$arch_evidence/run.log"; }

arch_die() {
  arch_say "FAIL $1"
  exit "${2:-1}"
}

# say is what lib/controller-rig.sh's helpers write through.
say() { arch_say "$@"; }
