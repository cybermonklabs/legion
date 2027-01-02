#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd -P)
arm=all
case "${1:-}" in
  '') ;;
  --receiver-only) arm=receiver; shift ;;
  --kind-only) arm=kind; shift ;;
  *) printf 'usage: bash scripts/e2e/issue-create-scope.sh [--receiver-only|--kind-only]\n' >&2; exit 2 ;;
esac
[ "$#" -eq 0 ] || exit 2
evidence=${ISSUE_CREATE_SCOPE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-${RUNNER_TEMP:-/tmp}}/issue-create-scope-evidence.XXXXXXXX")}
mkdir -p "$evidence"
{
  printf 'commit=%s\n' "$(git -C "$root" rev-parse HEAD)"
  printf 'go=%s\n' "$(go version)"
  printf 'bazel-pin=%s\n' "$(<"$root/.bazelversion")"
  printf 'worker-image=%s\n' "${LEGION_E2E_IMAGE:-resolved by kind launcher}"
} >"$evidence/environment.txt"
receiver_rc=skipped kind_rc=skipped
if [ "$arm" != kind ]; then
  receiver_rc=0
  ISSUE_CREATE_EVIDENCE_DIR="$evidence/receiver" bash "$root/scripts/e2e/issue-create-receiver.sh" --scope \
    >"$evidence/receiver.log" 2>&1 || receiver_rc=$?
fi
if [ "$arm" != receiver ]; then
  kind_rc=0
  ISSUE_CREATE_PRODUCTION_EVIDENCE_DIR="$evidence/kind" bash "$root/scripts/e2e/issue-create-production-kind.sh" --scope \
    >"$evidence/kind.log" 2>&1 || kind_rc=$?
fi
printf 'receiver=%s\nkind=%s\n' "$receiver_rc" "$kind_rc" >"$evidence/exits.txt"
[[ $receiver_rc = 0 || $receiver_rc = skipped ]] && [[ $kind_rc = 0 || $kind_rc = skipped ]]
