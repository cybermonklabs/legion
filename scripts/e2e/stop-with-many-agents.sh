#!/usr/bin/env bash
set -euo pipefail

usage="usage: $0 [--stand-ins <n>] [--control drop-stop|no-stand-ins]"
standins=903
control=''
while [ $# -gt 0 ]; do
  case "$1 ${2:-}" in
    '--stand-ins '[0-9]*) standins=$2 ;;
    '--control drop-stop' | '--control no-stand-ins') control=$2 ;;
    *)
      echo "$usage" >&2
      exit 2
      ;;
  esac
  shift 2
done

root=$(cd "$(dirname "$0")/../.." && pwd)

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

evidence=${STOP_WITH_MANY_AGENTS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-stop-with-many-agents-evidence.XXXXXXXX")}
export LEGION_E2E_REPO_ROOT=$root LEGION_E2E_STOP_STANDINS=$standins LEGION_E2E_STOP_CONTROL=$control

set +e
(
  set -e
  live_daemon_proof 'stop with many agents' stop-with-many-agents \
    TestAPersonsStopEndsTwoAgentsOfADaemonThatHoldsManyLive "$evidence" 40m
)
status=$?
set -e
[ -n "$control" ] || exit "$status"

case "$control" in
  drop-stop) red='job-writes grew after the move' ;;
  no-stand-ins) red='UNKNOWN: the daemon holds 2 live claims' ;;
esac
if [ "$status" -ne 0 ] && said=$(grep -F -m 1 "$red" "$evidence/proof.log"); then
  echo "control $control: the case failed as it must: ${said#"${said%%[![:space:]]*}"}"
  exit 0
fi
echo "control $control: FAIL: the case answered $status, and its log has no line with \"$red\" that it must fail with; see $evidence/proof.log" >&2
exit 1
