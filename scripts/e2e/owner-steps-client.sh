#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
command -v bun >/dev/null || {
  echo "FAIL prerequisites: bun is not on PATH; the plugin's client runs under it" >&2
  exit 1
}
[ -d "$root/node_modules" ] || {
  echo "FAIL prerequisites: $root/node_modules is missing; run \`bun install\` at the checkout's root first" >&2
  exit 1
}
for tool in git tar; do
  command -v "$tool" >/dev/null || {
    echo "FAIL prerequisites: $tool is not on PATH; the driver builds the plugin of the release before with it" >&2
    exit 1
  }
done
export LEGION_E2E_REPO_ROOT="$root"
fetch=(git -C "$root" fetch --quiet --no-tags --filter=blob:none)
if [ "$(git -C "$root" rev-parse --is-shallow-repository)" = true ]; then
  fetch+=(--unshallow origin "$(git -C "$root" rev-parse HEAD)" refs/heads/main:refs/remotes/origin/main)
else
  fetch+=(origin refs/heads/main:refs/remotes/origin/main)
fi
"${fetch[@]}" || {
  echo "FAIL prerequisites: ${fetch[*]} failed; the driver's merge order and its release before read the history of HEAD and of main" >&2
  exit 1
}
stamp=$(cd "$root" && bash scripts/daemon-contract-order.sh --stamp HEAD) || {
  echo "FAIL prerequisites: scripts/daemon-contract-order.sh --stamp HEAD failed, so the driver has no merge order to carry" >&2
  exit 1
}
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'owner steps client' owner-steps-client TestOwnerStepsClientLive "${OWNER_STEPS_CLIENT_EVIDENCE_DIR:-}" '' '' "$stamp"
