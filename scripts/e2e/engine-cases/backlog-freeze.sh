#!/usr/bin/env bash
set -Eeuo pipefail

here=$(cd "$(dirname "$0")/.." && pwd)
exec bash "$here/single-node-acceptance.sh" --scenario backlog-freeze "$@"
