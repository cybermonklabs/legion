#!/usr/bin/env bash
# Thin entrypoint for the controller-job part of unreachable-claims.sh; scripts/e2e/docs/unreachable-claims-controller-job.md says what it proves.
set -euo pipefail
exec bash "$(dirname "$0")/unreachable-claims.sh" --part controller-job
