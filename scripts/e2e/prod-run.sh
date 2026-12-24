#!/usr/bin/env bash
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

usage() {
  printf '%s\n' 'usage: prod-run.sh --scenario rehearsal --build-ref COMMIT --evidence-dir DIR'
}
refuse_input() { printf 'prod-run: %s\n' "$*" >&2; exit 2; }
scenario='' build_ref='' output=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --help) usage; exit 0 ;;
    --scenario|--build-ref|--evidence-dir)
      [ "$#" -ge 2 ] || refuse_input "$1 needs a value"
      case "$1" in
        --scenario) scenario=$2 ;;
        --build-ref) build_ref=$2 ;;
        --evidence-dir) output=$2 ;;
      esac
      shift 2 ;;
    *) refuse_input "unknown argument: $1" ;;
  esac
done
[ "$scenario" = rehearsal ] || refuse_input 'only rehearsal uses the local GitHub stand-in; it cannot attest a protected merge'
[[ $build_ref =~ ^[0-9a-f]{40}$ ]] || refuse_input '--build-ref needs a full main commit'
[ -n "$output" ] || refuse_input '--evidence-dir is required'
root=$(cd -- "$(dirname -- "$0")/../.." && pwd)
git -C "$root" merge-base --is-ancestor "$build_ref" origin/main || refuse_input 'the build commit is not in origin/main'
kit=${LIVE_RIG_PREBUILT:-}
[ -d "$kit" ] || refuse_input 'LIVE_RIG_PREBUILT must name an off-box build kit'
kit=$(realpath -- "$kit")
for binary in legion dispatch driver envoy-listener; do
  [ -x "$kit/$binary" ] || refuse_input "build kit has no executable $binary"
done
for binary in legion dispatch driver; do
  info=$(go version -m "$kit/$binary") || refuse_input "cannot read $binary build information"
  [[ $info == *$'\tbuild\tvcs.revision='"$build_ref"$'\n'* ]] || refuse_input "$binary was not built at $build_ref"
  if [ "$binary" != driver ]; then
    [[ $info == *$'\tbuild\tvcs.modified=false'* ]] || refuse_input "$binary was built from a modified source tree"
  fi
done
mkdir -- "$output" || refuse_input '--evidence-dir must be new, with an existing parent'
output=$(realpath -- "$output")
{
  printf 'scenario: %s (not protected-merge acceptance)\n' "$scenario"
  printf 'source: %s\n' "$build_ref"
  printf 'started: %s\n' "$(date -u +%FT%TZ)"
  go version -m "$kit/legion" "$kit/dispatch" "$kit/driver" "$kit/envoy-listener"
  sha256sum "$kit/legion" "$kit/dispatch" "$kit/driver" "$kit/envoy-listener"
} >"$output/build-info.txt"
export LIVE_RIG_PREBUILT=$kit LEGION_E2E_LEGION_BINARY=$kit/legion LEGION_E2E_PREBUILT_ENVOY=$kit
export LEGION_E2E_CHECKOUT_ROOT=$root LEGION_E2E_REPO_ROOT=$root
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"
live_rig_proof 'prod run rehearsal' prod-run '^TestProdRunRehearsalLive$' "$output" pass gateway
