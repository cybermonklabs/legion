#!/usr/bin/env bash
# run-host-acceptance.sh – Real-host acceptance tests for host-abi.
#
# Runs the acceptance.test.ts test suite which exercises:
#   - Build input verification (pin files, binary versions, fixture manifests)
#   - Real Claude Code host-spawned plugins (PID ancestry, pointer file discovery)
#   - Real Codex host (MCP configuration, multi-thread, sibling walk)
#   - Wrong host / unrelated caller refusal (genuine binary PIDs)
#   - Unknown session and wrong major refusal
#   - Missing fixture is fatal
#
# Binary resolution (same priority as acceptance.test.ts):
#   CLAUDE_BIN / CODEX_BIN (env override)
#   > LEGION_TEST_CLAUDE / LEGION_TEST_CODEX (Bazel runner)
#   > claude / codex on PATH
#
# Usage:
#   bash plugins/host-abi/scripts/run-host-acceptance.sh
#   CLAUDE_BIN=/path/to/claude CODEX_BIN=/path/to/codex bash plugins/host-abi/scripts/run-host-acceptance.sh
#
# The script does NOT push or deploy anything.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
PLUGIN_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
REPO_ROOT="$(cd "${PLUGIN_DIR}/../.." && pwd)"

# Resolve binaries: env override > runner env > PATH.
if [ -z "${CLAUDE_BIN:-}" ]; then
  if [ -n "${LEGION_TEST_CLAUDE:-}" ] && [ -x "${LEGION_TEST_CLAUDE}" ]; then
    export CLAUDE_BIN="${LEGION_TEST_CLAUDE}"
  elif command -v claude >/dev/null 2>&1; then
    export CLAUDE_BIN="$(command -v claude)"
  else
    echo "error: Claude Code binary not found. Set CLAUDE_BIN, LEGION_TEST_CLAUDE, or add claude to PATH." >&2
    exit 1
  fi
fi

if [ -z "${CODEX_BIN:-}" ]; then
  if [ -n "${LEGION_TEST_CODEX:-}" ] && [ -x "${LEGION_TEST_CODEX}" ]; then
    export CODEX_BIN="${LEGION_TEST_CODEX}"
  elif command -v codex >/dev/null 2>&1; then
    export CODEX_BIN="$(command -v codex)"
  else
    echo "error: Codex binary not found. Set CODEX_BIN, LEGION_TEST_CODEX, or add codex to PATH." >&2
    exit 1
  fi
fi

echo "=== host-abi acceptance tests ==="
echo "repo:        ${REPO_ROOT}"
echo "plugin:      ${PLUGIN_DIR}"
echo "claude bin:  ${CLAUDE_BIN}"
echo "codex bin:   ${CODEX_BIN}"
echo ""

cd "${REPO_ROOT}"

# Run the full acceptance test suite with extended timeout for real host tests.
exec bun test \
  --timeout 60000 \
  "${PLUGIN_DIR}/test/host/acceptance.test.ts"
