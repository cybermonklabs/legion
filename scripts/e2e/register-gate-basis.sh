#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
tool_root=$(cd "${REGISTER_GATE_BASIS_TOOL_ROOT:-$root}" && pwd) || {
  echo "FAIL prerequisites: REGISTER_GATE_BASIS_TOOL_ROOT=${REGISTER_GATE_BASIS_TOOL_ROOT:-$root} is not a directory" >&2
  exit 1
}
dispatch_root=$(cd "${REGISTER_GATE_BASIS_DISPATCH_ROOT:-$root}" && pwd) || {
  echo "FAIL prerequisites: REGISTER_GATE_BASIS_DISPATCH_ROOT=${REGISTER_GATE_BASIS_DISPATCH_ROOT:-$root} is not a directory" >&2
  exit 1
}
dispatch_real=$(cd -- "$dispatch_root" && pwd -P)
dispatch_mod=$([ -d "$dispatch_real/packages/envoy" ] && GOWORK=off go -C "$dispatch_real/packages/envoy" env GOMOD 2>/dev/null) &&
  [ -f "$dispatch_mod" ] && [[ "$dispatch_mod" == "$dispatch_real/"* ]] || {
  echo "FAIL prerequisites: $dispatch_root has no Go module for packages/envoy, so no Dispatch is built from it" >&2
  exit 1
}
case "${REGISTER_GATE_BASIS_ACROSS_PROJECTS:-}" in
  '') unset LEGION_E2E_ACROSS_PROJECTS ;;
  1) export LEGION_E2E_ACROSS_PROJECTS=1 ;;
  *)
    echo "FAIL prerequisites: REGISTER_GATE_BASIS_ACROSS_PROJECTS=$REGISTER_GATE_BASIS_ACROSS_PROJECTS is neither 1 nor empty" >&2
    exit 2
    ;;
esac
case "${REGISTER_GATE_BASIS_LINK:-route}" in
  route) unset LEGION_E2E_PARENT_LINK ;;
  sql)
    [ "${REGISTER_GATE_BASIS_ACROSS_PROJECTS:-}" = 1 ] || {
      echo "FAIL prerequisites: REGISTER_GATE_BASIS_LINK=sql sets a parent of another project, so it needs REGISTER_GATE_BASIS_ACROSS_PROJECTS=1" >&2
      exit 2
    }
    export LEGION_E2E_PARENT_LINK=sql
    ;;
  *)
    echo "FAIL prerequisites: REGISTER_GATE_BASIS_LINK=$REGISTER_GATE_BASIS_LINK is neither route nor sql" >&2
    exit 2
    ;;
esac
command -v bun >/dev/null || {
  echo "FAIL prerequisites: bun is not on PATH; the legion tool the proof drives runs under it" >&2
  exit 1
}
first_bun=$(command -v bun)
mise_bin=$(command -v mise || true)
if [ "$(head -c 2 "$first_bun")" = "#!" ] || {
  [ -n "$mise_bin" ] && [ "$(readlink -f "$first_bun")" = "$(readlink -f "$mise_bin")" ]
}; then
  real_bun=$(mise which bun) || {
    echo "FAIL prerequisites: the first bun on PATH, $first_bun, is a script or mise itself, and \`mise which bun\` names no bun" >&2
    exit 1
  }
  PATH="$(dirname "$real_bun"):$PATH"
fi
[ -d "$root/node_modules" ] || {
  echo "FAIL prerequisites: $root/node_modules is missing; run \`bun install\` at the checkout's root first" >&2
  exit 1
}
[ -d "$tool_root/node_modules" ] || {
  echo "FAIL prerequisites: $tool_root/node_modules is missing; run \`bun install\` at the root of REGISTER_GATE_BASIS_TOOL_ROOT first" >&2
  exit 1
}
[ -f "$tool_root/packages/pi-legion/test/register-gate-basis-driver.ts" ] || {
  echo "FAIL prerequisites: $tool_root has no packages/pi-legion/test/register-gate-basis-driver.ts; copy this checkout's into it" >&2
  exit 1
}
export LEGION_E2E_REPO_ROOT="$root"
export LEGION_E2E_DISPATCH_ROOT="$dispatch_root"
export LEGION_E2E_TOOL_ROOT="$tool_root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'register gate basis' register-gate-basis TestRegisterGateBasisToolLive \
  "${REGISTER_GATE_BASIS_EVIDENCE_DIR:-}"
