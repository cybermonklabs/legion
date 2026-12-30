#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
PLUGIN_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
REPO_ROOT="$(cd "${PLUGIN_DIR}/../.." && pwd)"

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

exec bun test \
  --timeout 60000 \
  "${PLUGIN_DIR}/test/host/acceptance.test.ts"
