#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
: "${IMAGE_DRIFT_EVIDENCE_DIR:?}" "${LEGION_E2E_IMAGE:?}"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"

run_live() {
  local name=$1 case
  shift
  local out="$IMAGE_DRIFT_EVIDENCE_DIR/live"
  if ! AUTOMATIC_UPGRADE_KIND_EVIDENCE_DIR="$out" bash "$root/scripts/e2e/automatic-upgrade-kind.sh" --test "$name"; then
    printf 'FAIL kind %s: the installed run did not finish successfully\n' "$name" >&2
    return 1
  fi
  local log="$out/$name/proof.log"
  go_tests_passed "$log" "$name" || return 1
  for case in "$@"; do
    if ! awk -v want="--- PASS: $case (" '
      { sub(/^\026/, ""); sub(/^[[:space:]]+/, "") }
      index($0, want) == 1 { passes++ }
      END { exit passes != 1 }
    ' "$log"; then
      printf 'FAIL kind %s: no complete observation for %s\n' "$name" "$case" >&2
      return 1
    fi
  done
}

if [[ ${1:-} == --admission-only && $# == 1 ]]; then
  run_live TestInstalledEvictionAdmissionKind TestInstalledEvictionAdmissionKind
  exit
fi
if (( $# != 0 )); then
  printf 'usage: %s [--admission-only]\n' "$0" >&2
  exit 2
fi

run_live TestImageDriftKind \
  TestImageDriftKind/published \
  TestImageDriftKind/dirty \
  TestImageDriftKind/unpushed \
  TestImageDriftKind/issue-completion \
  TestImageDriftKind/project-release
