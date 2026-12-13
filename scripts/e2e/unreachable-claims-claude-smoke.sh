#!/usr/bin/env bash
# Thin entrypoint for the claude-smoke part of unreachable-claims.sh; scripts/e2e/docs/unreachable-claims-claude-smoke.md says what it proves.
set -euo pipefail
exec bash "$(dirname "$0")/unreachable-claims.sh" --part claude-smoke
