#!/usr/bin/env bash
set -euo pipefail

export LEGION_SCAN_TYPESCRIPT="${TEST_SRCDIR:?}/${2:?}"

bash scripts/no-sandbox-git-reads/check.sh --runfiles --source-links "${TEST_SRCDIR:?}/${1:?}"
bash scripts/no-sandbox-git-reads/check.sh --runfiles --self-test
