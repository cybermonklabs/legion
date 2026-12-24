#!/usr/bin/env bash
set -euo pipefail

here=$(cd "$(dirname "$0")/.." && pwd)
if [[ ${1:-} == --legacy-main ]]; then
  shift
  exec bash "$here/lib/run-feed-burst-legacy.sh" "$@"
fi
exec bash "$here/lib/run-engine-daemon-case.sh" feed-burst "$@"
