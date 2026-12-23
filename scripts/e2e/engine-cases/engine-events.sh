#!/usr/bin/env bash
set -euo pipefail

here=$(cd "$(dirname "$0")/.." && pwd)
exec bash "$here/single-node-acceptance.sh" --scenario engine-events "$@"
