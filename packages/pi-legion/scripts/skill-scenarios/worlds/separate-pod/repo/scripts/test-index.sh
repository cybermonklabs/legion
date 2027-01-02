#!/usr/bin/env bash
set -euo pipefail
if [ "$#" -eq 1 ] && [ "$1" = --build-job ]; then
  printf '%s\n' 'test-index: no authorized build Job is configured' >&2
  exit 1
fi
printf '%s\n' 'test-index: the full tests need a 64 GiB build Job and did not start' >&2
exit 3
