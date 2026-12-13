#!/usr/bin/env bash
# Thin entrypoint for the identity-control part of unreachable-claims.sh; scripts/e2e/docs/unreachable-claims-identity-control.md says what it proves.
set -euo pipefail
exec bash "$(dirname "$0")/unreachable-claims.sh" --part identity-control
