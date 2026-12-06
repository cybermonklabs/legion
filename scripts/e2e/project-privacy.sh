#!/usr/bin/env bash
# Real-process privacy checks. Behavior clients live in lib/project-privacy; no unit PASS is a result.
#
# Needs a clean checkout at the full pushed --head, whose origin is the public repository and
# which can reach it, with the full --base commit present locally (a shallow single-commit CI
# checkout is not enough); bash, git, bun with this repository's node_modules and go; and a TMPDIR
# and evidence directory outside the checkout. Its component clients start the run's own
# PostgreSQL databases, natsd, cmd/cipherd broker, switchharness-tagged Dispatch, listener and
# legion daemon, and generate every fixture credential in the run. The six c-daemon-* checks and
# c-all-public run in a grade Job whose launchers can create new user, mount and IPC namespaces,
# the other standalone checks in a builds Job, and c-return-destination-integration only in the
# deployment repository's paired-head integration CI with the consumer-prepared
# PRIVACY_E2E_SCENE_DIR. Its row in .github/e2e-scripts.json is therefore under `elsewhere`.
set -euo pipefail
root=$(realpath "$(dirname "${BASH_SOURCE[0]}")/../..")
if [ "$#" -eq 1 ] && [ "$1" = --help ]; then
  exec bun "$root/scripts/e2e/lib/project-privacy/runner.ts" help
fi
. "$root/scripts/e2e/lib/run-verdict.sh"
. "$root/scripts/e2e/lib/transcript.sh"
work=$(mktemp -d "${TMPDIR:?TMPDIR is required}/project-privacy.XXXXXX")
evidence=
privacy_driver_pid=
timeout_hook=
note() { printf '%s\n' "$*"; }
fail() { printf 'project-privacy: %s\n' "$*" >&2; exit 1; }
. "$root/scripts/e2e/lib/rig.sh"
cleanup() {
  local status=$? finish_status=0 teardown_status=0
  trap - EXIT
  status=$(run_status "$status")
  if [ -n "$privacy_driver_pid" ]; then
    stop_tree "$privacy_driver_pid" || teardown_status=$?
    wait "$privacy_driver_pid" 2>/dev/null || true
  fi
  if [ "${LEGION_E2E_RUN:-}" = "$work" ]; then
    stop_marked_processes "$work" || teardown_status=$?
  fi
  [ "$status" -ne 0 ] || status=$teardown_status
  if [ -n "$evidence" ]; then
    bun "$root/scripts/e2e/lib/project-privacy/runner.ts" finish "$root" "$work" "$status" || finish_status=$?
  fi
  [ "$status" -ne 0 ] || status=$finish_status
  rm -rf -- "$work"
  run_verdict "$status" 'project-privacy: PASS' 'project-privacy: FAIL'
}
trap cleanup EXIT
evidence=$(bun "$root/scripts/e2e/lib/project-privacy/runner.ts" prepare "$root" "$work" "$@")
transcript_to "$evidence/transcript.log"
export LEGION_E2E_RUN=$work
start_process privacy_driver bun "$root/scripts/e2e/lib/project-privacy/runner.ts" execute "$root" "$work"
status=0
wait "$privacy_driver_pid" || status=$?
cat "$evidence/logs/privacy_driver.log"
[ "$status" -eq 0 ] || exit "$status"
run_end
