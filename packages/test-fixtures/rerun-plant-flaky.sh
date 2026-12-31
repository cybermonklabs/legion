#!/usr/bin/env bash
# INFRA-9347 control for the re-run check (#16927): passes on every attempt. Never merge.
set -euo pipefail
sleep 3
echo "attempt ${GITHUB_RUN_ATTEMPT:-unset}: passes"
