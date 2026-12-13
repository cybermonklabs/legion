#!/usr/bin/env bash
# Thin entrypoint for the rig-teardown part of unreachable-claims.sh; scripts/e2e/docs/unreachable-claims-rig-teardown.md says what it proves.
set -euo pipefail
exec bash "$(dirname "$0")/unreachable-claims.sh" --part rig-teardown
