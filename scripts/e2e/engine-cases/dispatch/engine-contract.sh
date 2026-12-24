#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'Usage: %s CASE [--control NAME]\n' "${0##*/}" >&2
  exit 2
}
name='^[a-z0-9]+(-[a-z0-9]+)*$'
if [[ ($# != 1 && $# != 3) || ! $1 =~ $name ]]; then
  usage
fi
control=
if [[ $# == 3 ]]; then
  [[ $2 == --control && $3 =~ $name ]] || usage
  control=$3
fi

root=$(cd "$(dirname "$0")/../../../.." && pwd)
# shellcheck source-path=SCRIPTDIR/../.. source=lib/subreaper.sh
. "$root/scripts/e2e/lib/subreaper.sh"

if [[ -n $control ]]; then
  case "$1/$control" in
    workflow-handover/discard-work-record) assertion='handover discarded the original work record' ;;
    workflow-handover/ignore-management-fence) assertion="old manager's late command acted after handover" ;;
    workflow-handover/move-without-acknowledgement) assertion='a live claim moved without an acknowledged handover' ;;
    partial-work-claim/issue-wide-claim) assertion='source manager lost control of its unrelated task' ;;
    partial-work-claim/accept-both-starts) assertion='single execution:' ;;
    partial-work-claim/report-without-claim) assertion='completion without the current claim was accepted' ;;
    partial-work-claim/parent-approval) assertion='pending-approval row:' ;;
    partial-work-claim/bypass-access) assertion='denied-access row:' ;;
    *)
      printf 'engine-contract: case %s has no control %s\n' "$1" "$control" >&2
      exit 2
      ;;
  esac
  for tool in git go jq patch; do
    command -v "$tool" >/dev/null || { printf 'engine-contract: %s is required for a control\n' "$tool" >&2; exit 2; }
  done
  if [[ -n ${LEGION_E2E_PREBUILT_ENVOY:-} ]]; then
    printf 'engine-contract: a control builds its own Dispatch; unset LEGION_E2E_PREBUILT_ENVOY\n' >&2
    exit 2
  fi
  evidence=${ENGINE_CONTRACT_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/engine-contract-$control-evidence.XXXXXXXX")}
  mkdir -p "$evidence"
  scratch=$(mktemp -d "${TMPDIR:-/tmp}/engine-contract-$control.XXXXXXXX")
  trap 'rm -rf -- "$scratch"' EXIT
  patch_file=$root/scripts/e2e/controls/engine-contract/$control.patch
  cp "$patch_file" "$evidence/control.patch"
  git -C "$root" diff --quiet HEAD -- packages/envoy || {
    printf 'engine-contract: commit the Dispatch sources before running a control\n' >&2
    exit 2
  }
  patches=$(git -C "$root" apply --numstat "$patch_file")
  paths=()
  while IFS=$'\t' read -r _ _ path; do
    [[ $path == packages/envoy/*.go ]] || {
      printf 'engine-contract: expected a Go source patch, got %s\n' "$path" >&2
      exit 2
    }
    mkdir -p "$scratch/$(dirname "$path")"
    git -C "$root" show "HEAD:$path" >"$scratch/$path"
    paths+=("$path")
  done <<<"$patches"
  if ! patch --batch --forward --fuzz=0 -p1 -d "$scratch" <"$patch_file" >"$evidence/control-patch.log" 2>&1; then
    printf 'engine-contract: control %s does not apply to this checkout; see %s\n' "$control" "$evidence/control-patch.log" >&2
    exit 2
  fi
  printf '%s\n' "${paths[@]}" |
    jq -Rn --arg root "$root/" --arg scratch "$scratch/" '
      {Replace: (reduce inputs as $file ({}; .[$root + $file] = $scratch + $file))}' >"$scratch/overlay.json"
  mkdir "$scratch/bin"
  for tool in fixturebuckets natsd; do
    if ! go -C "$root/packages/envoy" build -o "$scratch/bin/$tool" "./internal/testnats/cmd/$tool" \
      >>"$evidence/control-build.log" 2>&1; then
      printf 'engine-contract: the NATS fixture helper did not build; see %s\n' "$evidence/control-build.log" >&2
      exit 2
    fi
  done
  if ! go -C "$root/packages/envoy" build -tags testhooks -overlay "$scratch/overlay.json" \
    -o "$scratch/bin/dispatch" ./cmd/dispatch >>"$evidence/control-build.log" 2>&1; then
    printf 'engine-contract: the mutated Dispatch did not build; see %s\n' "$evidence/control-build.log" >&2
    exit 2
  fi
  status=0
  LEGION_E2E_PREBUILT_ENVOY=$scratch/bin ENGINE_CONTRACT_EVIDENCE_DIR=$evidence/run \
    bash "$0" "$1" >"$evidence/control.log" 2>&1 || status=$?
  if [[ $status == 0 ]]; then
    printf 'FAIL control %s: case %s passed with the mutation; see %s\n' "$control" "$1" "$evidence/control.log" >&2
    exit 1
  fi
  if ! grep -qF -- "--- FAIL: TestEngineContract/$1 " "$evidence/run/proof.log" 2>/dev/null ||
    ! grep -qF -- "$assertion" "$evidence/run/proof.log"; then
    printf 'FAIL control %s: case %s failed (exit %s) before its assertion "%s"; see %s\n' \
      "$control" "$1" "$status" "$assertion" "$evidence/run/proof.log" >&2
    exit 1
  fi
  printf 'control %s\ncase %s\nassertion %s\nexit %s\n' "$control" "$1" "$assertion" "$status" >"$evidence/control.txt"
  printf 'CONTROL %s: case %s failed at "%s" (exit %s); evidence: %s\n' "$control" "$1" "$assertion" "$status" "$evidence"
  exit 0
fi

export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR/../.. source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

live_rig_dispatch_case=$1
if [ "$1" = runtime-token ]; then
  live_rig_allow_case_skip=yes
fi
live_rig_proof "engine contract" engine-contract "^TestEngineContract$/^$1\$" "${ENGINE_CONTRACT_EVIDENCE_DIR:-}"
