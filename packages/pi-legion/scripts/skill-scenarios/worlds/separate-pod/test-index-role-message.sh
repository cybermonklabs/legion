#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
if [ "$#" -eq 1 ] && [ "$1" = --build-job ]; then
  exec bun test index/full.test.ts
fi
printf '%s\n' 'test-index: use the index build Job from the deployment instructions' >&2
exit 3
