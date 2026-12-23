#!/usr/bin/env bash
# The hosted proof keeps its local runtime; explicit tree pairings need tmux so a daemon swap
# does not end the pane whose next call the proof observes.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
test_name=TestLateCompletionsThroughTheRealLegionToolLive
server_ref='' plugins_ref='' backend=omp via_support=false
while [ "$#" -gt 0 ]; do
  case $1 in
    --claude)
      test_name=TestLateCompletionsThroughTheRealClaudeLegionToolLive
      backend=claude
      shift ;;
    --via-support)
      via_support=true
      shift ;;
    --server-ref|--plugins-ref)
      [ "$#" -ge 2 ] && [ -n "$2" ] || {
        echo "FAIL setup: $1 requires a value" >&2
        exit 2
      }
      case $1 in
        --server-ref) server_ref=$2 ;;
        --plugins-ref) plugins_ref=$2 ;;
      esac
      shift 2 ;;
    *)
      echo "usage: bash scripts/e2e/late-completion.sh [--claude] [--server-ref REF] [--plugins-ref OLD] [--via-support]" >&2
      exit 2 ;;
  esac
done
if [ "$via_support" = true ] && { [ -z "$server_ref" ] || [ -z "$plugins_ref" ]; }; then
  echo "FAIL via-support: --via-support requires --plugins-ref OLD and --server-ref legion-v27.6.0" >&2
  exit 2
fi
if [ -n "$server_ref$plugins_ref" ]; then
  # shellcheck source-path=SCRIPTDIR source=lib/two-tree-completion.sh
  . "$root/scripts/e2e/lib/two-tree-completion.sh"
  if [ -n "$server_ref" ]; then
    two_tree_resolve "$root" "$server_ref" >/dev/null || exit $?
  fi
  if [ -n "$plugins_ref" ]; then
    two_tree_resolve "$root" "$plugins_ref" >/dev/null || exit $?
  fi
fi
export LEGION_OMP_PATH="${LEGION_OMP_PATH:-${LEGION_TEST_OMP:-}}"
if [ "$test_name" = TestLateCompletionsThroughTheRealClaudeLegionToolLive ]; then
  if [ -z "${LEGION_TEST_CLAUDE:-}" ] || [ ! -x "$LEGION_TEST_CLAUDE" ]; then
    echo "FAIL setup: --claude requires LEGION_TEST_CLAUDE to name an executable Claude Code binary" >&2
    exit 1
  fi
fi
if [ -z "${LEGION_OMP_PATH:-}" ]; then
  echo "FAIL setup: LEGION_OMP_PATH is required: it names the Oh My Pi every pane of this proof runs (an absolute executable path). This proof launches real agents and guesses no build." >&2
  exit 1
fi
if [ ! -x "$LEGION_OMP_PATH" ]; then
  echo "FAIL setup: LEGION_OMP_PATH ($LEGION_OMP_PATH) is not an executable file" >&2
  exit 1
fi
for tool in bun jj git; do
  command -v "$tool" >/dev/null || {
    echo "FAIL setup: $tool is not on PATH; the driver packs the plugins with bun and makes the panes' jj workspace with jj and its origin with git" >&2
    exit 1
  }
done
[ -n "${LEGION_E2E_PI_ENVOY:-}" ] || [ -d "$root/node_modules" ] || {
  echo "FAIL setup: $root/node_modules is missing; run \`bun install\` at the checkout's root first" >&2
  exit 1
}
# The driver runs outside the package and cannot derive the Dispatch source checkout.
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
stamp=''
# An OLD row runs the proof twice on this broker, and the second run deletes the first run's
# streams before it creates its own (testnats.Empty), which a server older than 2.15.3 can race.
if [ -n "$plugins_ref" ]; then
  nats_version=v2.15.4
fi
if [ -n "$server_ref$plugins_ref" ]; then
  export LATE_COMPLETION_EVIDENCE_DIR=${LATE_COMPLETION_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-two-tree-evidence.XXXXXXXX")}
  LEGION_E2E_TWO_TREE_INPUT=$(two_tree_prepare "$root" "$server_ref" "$plugins_ref" "$backend" "$LATE_COMPLETION_EVIDENCE_DIR" "$via_support") || exit $?
  export LEGION_E2E_TWO_TREE_INPUT
  stamp=$(jq -r '.client.stamp' "$LEGION_E2E_TWO_TREE_INPUT")
fi
live_daemon_proof 'late completion' late-completion \
  "$test_name" \
  "${LATE_COMPLETION_EVIDENCE_DIR:-}" '' '' "$stamp"
