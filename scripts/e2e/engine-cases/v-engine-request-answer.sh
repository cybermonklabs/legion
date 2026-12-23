#!/usr/bin/env bash
set -euo pipefail

here=$(cd "$(dirname "$0")/.." && pwd)
exec bash "$here/lib/run-engine-daemon-case.sh" v-engine-request-answer "$@"
