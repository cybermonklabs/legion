#!/usr/bin/env bash
# Real-process reader proof and pinned-writer capture. Run in CI or a build Job, never an issue
# pod. Reuses lib/live-daemon-proof.sh: loopback LEGION_TEST_PG_DSN (pgvector and CREATEDB),
# Go, Bun after bun install, git, jj, jq, tar, awk, python3 and libpq are required. No model key,
# live session database, Docker or OMP process is used. The library starts the real NATS server.
# The only available case in the reader release is readers; unavailable requests fail outright.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd -P)
pinned=4803fa099a4d9cf439f8814daa4d8f76bdf4ff65
cases=readers
cases_given=
writer=
forms=
control=
evidence=${COMPOSED_WORKFLOWS_EVIDENCE_DIR:-}
usage() {
  echo "usage: $0 [--cases readers] [--control remove-issue|drop-client-issue] [--evidence-dir DIR]" >&2
  echo "       $0 --capture-writer HASH --forms ordinary-child,held-parent --evidence-dir DIR" >&2
  exit 2
}
refuse_input() { echo "composed-workflows: $*" >&2; exit 2; }
while (($#)); do
  case "$1" in
    --cases) (($# >= 2)) || usage; cases=$2; cases_given=1; shift 2 ;;
    --capture-writer) (($# >= 2)) || usage; writer=$2; shift 2 ;;
    --forms) (($# >= 2)) || usage; forms=$2; shift 2 ;;
    --control) (($# >= 2)) || usage; control=$2; shift 2 ;;
    --evidence-dir) (($# >= 2)) || usage; evidence=$2; shift 2 ;;
    --help|-h) usage ;;
    *) usage ;;
  esac
done
if [[ -n "$writer" ]]; then
  [[ -z "$cases_given$control" && -n "$forms" ]] || usage
  [[ "$writer" == "$pinned" ]] || refuse_input "no capture implementation for producer $writer"
  [[ "$forms" != ,* && "$forms" != *, && "$forms" != *,,* ]] || usage
  IFS=, read -r -a selected_forms <<<"$forms"
  declared_forms=,
  for form in "${selected_forms[@]}"; do
    case "$form" in ordinary-child|held-parent) ;; *) refuse_input "producer $writer cannot capture form $form" ;; esac
    [[ "$declared_forms" != *",$form,"* ]] || refuse_input "duplicate form $form"
    declared_forms+="$form,"
  done
else
  [[ -z "$forms" ]] || usage
  [[ -n "$cases" && "$cases" != ,* && "$cases" != *, && "$cases" != *,,* ]] || usage
  IFS=, read -r -a selected_cases <<<"$cases"
  declared_cases=,
  for item in "${selected_cases[@]}"; do
    case "$item" in
      readers) ;;
      index|identity|needs|unplanned-takeover|handover|subset|upgrade|views|child-wait-defaults|disposition)
        refuse_input "case $item is not available in the reader release" ;;
      *) refuse_input "unknown case $item" ;;
    esac
    [[ "$declared_cases" != *",$item,"* ]] || refuse_input "duplicate case $item"
    declared_cases+="$item,"
  done
fi
git --version | grep 'git version 2.49.1'
only=$(mktemp -d "$TEST_TMPDIR/no-host-git.XXXXXXXX")
python3 - "$only" <<'PY'
import os, pathlib, sys
for directory in os.get_exec_path():
    if not os.path.isdir(directory):
        continue
    for tool in pathlib.Path(directory).iterdir():
        dst = pathlib.Path(sys.argv[1], tool.name)
        if tool.name != 'git' and not dst.is_symlink() and tool.is_file() and os.access(tool, os.X_OK):
            dst.symlink_to(tool.absolute())
PY
git_dir=$(dirname "$(command -v git)")
case "$git_dir" in /usr/*|/bin|/opt/*) exit 1 ;; esac
export PATH=$git_dir:$only
echo "control: only Git is $(command -v git)"
tools=(bun git jj jq tar awk python3)
[[ -n "${LEGION_E2E_COMPOSED_BUILD:-}" ]] || tools+=(go)
for tool in "${tools[@]}"; do command -v "$tool" >/dev/null || refuse_input "$tool is required"; done
if [[ -n "$writer" ]]; then command -v pg_dump >/dev/null || refuse_input 'pg_dump is required for writer captures'; fi
[[ -d "$root/node_modules" ]] || refuse_input 'run bun install at the checkout root first'
[[ -n "${LEGION_TEST_PG_DSN:-}" ]] || refuse_input 'LEGION_TEST_PG_DSN must name an isolated loopback test server'
# These are never read, copied or handed to a child, even if the caller is a live agent pane.
unset OMP_SESSION_SQL_DSN_FILE OMP_SESSION_SQL_DSN OMP_SESSION_STORAGE
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
db_host=''
require_loopback_env db_host LEGION_TEST_PG_DSN 'this run creates and drops its own databases' ||
  refuse_input "$db_host"
scratch=$(mktemp -d "${TMPDIR:-/tmp}/composed-workflows-builds.XXXXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
if [[ -z "$evidence" ]]; then evidence=$(mktemp -d "${TMPDIR:-/tmp}/composed-workflows-evidence.XXXXXXXX"); fi
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd -P)
[[ -z "$(find "$evidence" -mindepth 1 -maxdepth 1 ! -name output.log -print -quit)" ]] ||
  refuse_input "evidence directory already holds a run: $evidence"
export LEGION_E2E_COMPOSED_EVIDENCE="$evidence"

# Controls change one cause in a disposable copy of the exact committed head. They run the same
# case and require its specific behavioral failure; compilation or setup failure is not evidence.
if [[ -n "$control" ]]; then
  case "$control" in
    remove-issue) assertion='want since 17 and creatable_since' ;;
    drop-client-issue) assertion='client dropped qualified workflow binding' ;;
    *) refuse_input "unknown control $control" ;;
  esac
  mkdir "$scratch/control"
  git -C "$root" archive HEAD | tar -x -C "$scratch/control"
  (cd "$scratch/control" && bun install --frozen-lockfile) >"$evidence/control-bun-install.log" 2>&1 ||
    refuse_input "bun install in the control's copy failed; see $evidence/control-bun-install.log"
  patch="$root/scripts/e2e/controls/composed-workflows/$control.patch"
  cp "$patch" "$evidence/control.patch"
  git -C "$scratch/control" apply "$patch"
  export LEGION_E2E_COMPOSED_HARNESS_REVISION
  LEGION_E2E_COMPOSED_HARNESS_REVISION=$(git -C "$root" rev-parse HEAD)
  status=0
  bash "$scratch/control/scripts/e2e/composed-workflows.sh" --cases "$cases" --evidence-dir "$evidence/run" >"$evidence/control.log" 2>&1 || status=$?
  [[ "$status" -ne 0 ]] || refuse_input "control $control passed; its behavioral assertion did not fail"
  # Fixed text, never a source-file assertion. This is the test's actual value/creatability failure.
  awk -v expected="$assertion" 'index($0, expected) { found=1 } END { exit !found }' "$evidence/control.log" ||
    refuse_input "control failed before its required behavioral assertion; see $evidence/control.log"
  sha256sum "$patch" >"$evidence/control-source.sha256"
  if [[ "$control" == remove-issue ]]; then
    sha256sum "$scratch/control/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json" >>"$evidence/control-source.sha256"
  else
    sha256sum "$scratch/control/packages/daemon/internal/dispatch/client.go" >>"$evidence/control-source.sha256"
  fi
  jq -n --arg control "$control" --arg assertion "$assertion" --argjson status "$status" \
    '{control:$control, assertion:$assertion, failing_status:$status, complete:true}' >"$evidence/control.json"
  echo "CONTROL $control: observed required behavioral failure (exit $status); evidence: $evidence"
  exit 0
fi

if [[ -n "${LEGION_E2E_COMPOSED_BUILD:-}" ]]; then
  build=$TEST_SRCDIR/$LEGION_E2E_COMPOSED_BUILD
  mkdir -p "$scratch/previous/packages/daemon/internal/dispatch" "$scratch/previous/packages/envoy"
  tar -xf "$build/cli.tar" -C "$scratch/previous"
  ln -s "$build/previous-dispatch" "$scratch/previous-dispatch"
  ln -s "$build/previous-plan-reader.test" "$scratch/previous-plan-reader.test"
else
  # shellcheck source-path=SCRIPTDIR source=lib/composed-archive.sh
  . "$root/scripts/e2e/lib/composed-archive.sh"
fi
proof_evidence=$evidence

# The shared run (lib/live-daemon-proof.sh) is made in a subshell, whose last command it is, since
# the script then reads each named case's or form's own line and completion record. That cases
# check is this script's, and the script's last statement calls run_end (lib/run-verdict.sh), so
# finish prints PASS only for a run that reached it.
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
evidence=$proof_evidence
composed_label='composed workflows'
if [[ -n "$writer" ]]; then composed_label='composed workflow writer capture'; fi
composed_started=$SECONDS
finish() {
  local status=$?
  rm -rf -- "$scratch"
  run_verdict "$status" \
    "$composed_label cases: PASS in $((SECONDS - composed_started))s (evidence: $evidence)" \
    "$composed_label cases: FAIL at $check after $((SECONDS - composed_started))s (evidence: $evidence)"
}
trap finish EXIT

check=run
set +e
(
  set -e
  if [[ -n "$writer" ]]; then
    cp "$root/$harness_file" "$scratch/previous/$harness_file"
    # Only a _test.go overlay is added. No production source or generated file is rewritten.
    root=$scratch/previous
    export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_COMPOSED_WRITER="$writer" LEGION_E2E_COMPOSED_FORMS="$forms"
    live_daemon_proof "$composed_label" composed-workflows-capture TestComposedWorkflowsCaptureWriter "$evidence"
  else
    export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_COMPOSED_CASES="$cases"
    export LEGION_E2E_COMPOSED_PREVIOUS_ROOT="$scratch/previous" LEGION_E2E_COMPOSED_PREVIOUS_DISPATCH="$scratch/previous-dispatch"
    export LEGION_E2E_COMPOSED_PREVIOUS_PLAN_READER="$scratch/previous-plan-reader.test"
    # Bazel already runs the manifest check in pmdoc_test. Keep it in the
    # manual driver, including its remove-issue mutation.
    if [[ -z "${LEGION_E2E_COMPOSED_BUILD:-}" ]]; then
      go -C "$root/packages/envoy" test -count=1 -v -run '^TestTheTaskIssueIsReadAtNAndCreatedFromALaterVersion$' ./internal/dispatch/pmdoc 2>&1 | tee "$evidence/manifest.log"
      missing=$(go_tests_passed "$evidence/manifest.log" TestTheTaskIssueIsReadAtNAndCreatedFromALaterVersion) || fail "manifest case did not run: $missing"
    fi
    require_dispatch_cli
    live_daemon_proof "$composed_label" composed-workflows TestComposedWorkflowsLive "$evidence"
  fi
)
run_status=$?
set -e
# The lib's refusal of an input of the caller's is this script's, with its status.
[[ "$run_status" -ne 2 ]] || exit 2
[[ "$run_status" -eq 0 ]] || fail "the run failed (status $run_status); its FAIL line is above"

begin cases
awk '{sub(/^ +/, ""); print}' "$evidence/proof.log" >"$evidence/case-results.log"
if [[ -n "$writer" ]]; then
  for form in "${selected_forms[@]}"; do
    missing=$(go_tests_passed "$evidence/case-results.log" "TestComposedWorkflowsCaptureWriter/$form") || fail "capture form did not run: $missing"
    jq -e '.complete == true' "$evidence/$form-operations.json" >/dev/null || fail "incomplete capture form $form"
    sha256sum "$evidence/$form-daemon.dump" "$evidence/$form-dispatch.dump" >"$evidence/$form-dumps.sha256"
  done
else
  for item in "${selected_cases[@]}"; do
    missing=$(go_tests_passed "$evidence/case-results.log" "TestComposedWorkflowsLive/$item") || fail "case did not run: $missing"
    jq -e '.complete == true' "$evidence/$item-complete.json" >/dev/null || fail "incomplete case $item"
  done
fi
pass
run_end
