#!/usr/bin/env bash
# Thin entrypoint for the list-silence part of unreachable-claims.sh; scripts/e2e/docs/unreachable-claims-list-silence.md says what it proves.
set -euo pipefail
exec bash "$(dirname "$0")/unreachable-claims.sh" --part list-silence
