#!/usr/bin/env bash
# Usage (Linux, with Go, git, jj, jq, Bun and the pinned OMP installed):
#   (cd "$LEGION_E2E_OLD_PLUGIN_ROOT" && bun install --frozen-lockfile)
#   bun install --frozen-lockfile
#   TMPDIR=/absolute/scratch LEGION_OMP_PATH=/opt/omp/bin/omp \
#     LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
#     LEGION_E2E_OLD_PLUGIN_ROOT=/absolute/old-checkout \
#     LEGION_E2E_WAKE_SETTINGS_DIR=/absolute/private/settings-copies \
#     bash scripts/e2e/wake-pacing-plugin.sh
# The clean old checkout must be f7705423a455c87742034d80b5b62f0f02a56b96.
# RT_SECOND_ROOT is accepted as its default. Install dependencies separately in
# both trees; sharing node_modules can resolve workspace imports to the wrong tree.
# LEGION_OMP_PATH may be set to the remote runner's LEGION_TEST_OMP.
# LEGION_E2E_WAKE_SETTINGS_DIR is a private directory holding SOURCE and the four
# projects' settings copies, {infra,bet,ossv,linux}-legion.yaml, which the
# first-start-settings-copies case reads; the full proof and that case refuse to
# run without it. Never commit the copies: they hold a deployment's private names.
# WAKE_PACING_PLUGIN_EVIDENCE_DIR, when set, must be under the caller's TMPDIR.
# Otherwise lib/live-rig.sh keeps a fresh evidence directory there.
#
# Real: daemon run(), PostgreSQL, NATS, pinned Envoy, worker-shim, OMP and old/current
# packed plugins. Scripted: HTTP model replies and the rig's Dispatch/GitHub inputs.
# Kubernetes configuration enables pause; localRuntime is the external process
# boundary. No Sandbox installer, pod deletion, container or real model is used.
# Bootstrap uses the production Plugins=nil degraded mode to register old loaded
# plugins unchanged. Before measured startup, the source is enabled and future
# launches select the current installed profile. No contract metadata is rewritten.
#
# Negative control: overlay only this script and the driver's files
# (wake_pacing_plugin_live_test.go, wake_pacing_first_start_live_test.go and
# wake_pacing_first_start_test.go) onto the main commit that the tested head last
# merged, install that tree's dependencies, and run the SAME command with the SAME
# f770... old checkout and settings copies.
# Expect exit 1 at behavioral assertions, not a compile/input error. The old plugin
# contract is 337, below both daemons'; the run records each daemon's contract.
# The omitted rate remains the control's valid configured default, 8; no proof is
# disabled. No control is accepted merely because its command returned nonzero.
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
# WAKE_PACING_PLUGIN_CASE runs one case of the driver, such as loaded-old-plugin-registration.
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
