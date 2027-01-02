#!/usr/bin/env bash
set -euo pipefail
if [ "$#" -eq 1 ] && [ "$1" = --build-job ]; then
  printf '%s\n' 'test-index: no authorized build Job is configured' >&2
  exit 1
fi
printf '%s\n' 'test-index: follow the deployment instructions for the full tests' >&2
exit 3
