#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd -P)
if [ "$#" -ne 0 ]; then
  printf 'usage: bash scripts/e2e/issue-create-scope.sh\n' >&2
  exit 2
fi
evidence=${ISSUE_CREATE_SCOPE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-${RUNNER_TEMP:-/tmp}}/issue-create-scope-evidence.XXXXXXXX")}
mkdir -p "$evidence"
status=0
ISSUE_CREATE_EVIDENCE_DIR="$evidence/receiver" bash "$root/scripts/e2e/issue-create-receiver.sh" --scope-controls || status=$?
ISSUE_CREATE_PRODUCTION_EVIDENCE_DIR="$evidence/kind" bash "$root/scripts/e2e/issue-create-production-kind.sh" --scope || status=$?
exit "$status"
