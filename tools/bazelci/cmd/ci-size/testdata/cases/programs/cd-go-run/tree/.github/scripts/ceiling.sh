#!/usr/bin/env bash
set -euo pipefail
repo_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
server=$(cd -- "$repo_root/tools" && go run ./cmd/x)
echo "$server"
