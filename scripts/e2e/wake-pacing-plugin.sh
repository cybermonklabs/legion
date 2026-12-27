#!/usr/bin/env bash
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

[ "$#" -eq 0 ] || refuse 'this script takes no arguments; configure its documented environment inputs'
[ -d "${TMPDIR:-}" ] || refuse 'TMPDIR must name an existing scratch directory'
TMPDIR=$(realpath "$TMPDIR")
export TMPDIR
export XDG_CACHE_HOME="$TMPDIR/wake-pacing-plugin-cache"
old_root=${LEGION_E2E_OLD_PLUGIN_ROOT:-${RT_SECOND_ROOT:-}}
[ -d "$old_root" ] || refuse 'LEGION_E2E_OLD_PLUGIN_ROOT (or RT_SECOND_ROOT) must name the clean f7705423a455c87742034d80b5b62f0f02a56b96 checkout'
old_root=$(realpath "$old_root")
[ -d "$old_root/node_modules" ] || refuse 'install the old checkout dependencies with bun install --frozen-lockfile before running'
export LEGION_E2E_OLD_PLUGIN_ROOT="$old_root"
export LEGION_E2E_REPO_ROOT="$root"
evidence_dir=${WAKE_PACING_PLUGIN_EVIDENCE_DIR:-}
if [ -n "$evidence_dir" ]; then
  evidence_dir=$(realpath -m "$evidence_dir")
  case "$evidence_dir/" in
    "$TMPDIR/"*) ;;
    *) refuse 'WAKE_PACING_PLUGIN_EVIDENCE_DIR must be under the caller TMPDIR' ;;
  esac
fi
pattern='^TestWakePacingAndLoadedPluginCutoverLive$'
case_name=${WAKE_PACING_PLUGIN_CASE:-}
if [ -n "$case_name" ]; then
  [[ $case_name =~ ^[a-z0-9-]+$ ]] || refuse 'WAKE_PACING_PLUGIN_CASE must be one case name of lower-case letters, digits and -'
  pattern+="/^${case_name}\$"
fi
settings_dir=${LEGION_E2E_WAKE_SETTINGS_DIR:-}
if [ -z "$case_name" ] || [ "$case_name" = first-start-settings-copies ]; then
  [ -n "$settings_dir" ] || refuse 'LEGION_E2E_WAKE_SETTINGS_DIR must name the private directory of the four settings copies: the full proof and first-start-settings-copies read it'
fi
if [ -n "$settings_dir" ]; then
  [ -d "$settings_dir" ] || refuse 'LEGION_E2E_WAKE_SETTINGS_DIR must name a directory holding SOURCE and {infra,bet,ossv,linux}-legion.yaml'
  LEGION_E2E_WAKE_SETTINGS_DIR=$(realpath "$settings_dir")
  export LEGION_E2E_WAKE_SETTINGS_DIR
fi

live_rig_proof 'wake pacing and loaded plugin' wake-pacing-plugin "$pattern" "$evidence_dir" pass standin
