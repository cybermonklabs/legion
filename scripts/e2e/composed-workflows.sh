#!/usr/bin/env bash
# Real-process workflow verification and pinned-writer capture. Run in CI or a build Job, never an issue
# pod. Reuses lib/live-daemon-proof.sh: loopback LEGION_TEST_PG_DSN (pgvector and CREATEDB),
# Go, Bun after bun install, git, jj, jq, tar, awk, python3 and libpq are required. No model key,
# live session database, Docker or OMP process is used. The library starts the real NATS server.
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
  echo "usage: $0 [--cases NAME[,NAME...]] [--evidence-dir DIR]  (cases: readers, child-wait-defaults)" >&2
  echo "       $0 --cases readers --control remove-issue|drop-client-issue [--evidence-dir DIR]" >&2
  echo "       $0 --cases child-wait-defaults --control child-wait-all-prospective-starts|drop-default-child-input [--evidence-dir DIR]" >&2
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
      readers|child-wait-defaults) ;;
      index|identity|needs|unplanned-takeover|handover|subset|upgrade|views|disposition)
        refuse_input "case $item is not available in this driver" ;;
      *) refuse_input "unknown case $item" ;;
    esac
    [[ "$declared_cases" != *",$item,"* ]] || refuse_input "duplicate case $item"
    declared_cases+="$item,"
  done
fi
readers=
child_wait=
if [[ -z "$writer" ]]; then
  if [[ "$declared_cases" == *,readers,* ]]; then readers=1; fi
  if [[ "$declared_cases" == *,child-wait-defaults,* ]]; then child_wait=1; fi
fi
for tool in go bun git jj jq tar awk python3; do command -v "$tool" >/dev/null || refuse_input "$tool is required"; done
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
  control_cases=readers
  control_test=
  case "$control" in
    remove-issue)
      assertion='want since 17 and creatable_since'
      mutated_source=packages/envoy/internal/dispatch/pmdoc/schema/blocks.json ;;
    drop-client-issue)
      assertion='client dropped qualified workflow binding'
      mutated_source=packages/daemon/internal/dispatch/client.go ;;
    child-wait-all-prospective-starts)
      control_cases=child-wait-defaults
      control_test=TestComposedWorkflowsLive/child-wait-defaults/explicit
      assertion='child-wait independent start:'
      mutated_source=packages/daemon/internal/core/childwait/childwait.go ;;
    drop-default-child-input)
      control_cases=child-wait-defaults
      control_test=TestComposedWorkflowsLive/child-wait-defaults/default
      assertion='child-wait default readiness:'
      mutated_source=packages/daemon/internal/core/childwait/childwait.go ;;
    *) refuse_input "unknown control $control" ;;
  esac
  [[ "$cases" == "$control_cases" ]] || refuse_input "control $control requires --cases $control_cases"
  mkdir "$scratch/control"
  git -C "$root" archive HEAD | tar -x -C "$scratch/control"
  (cd "$scratch/control" && bun install --frozen-lockfile) >"$evidence/control-bun-install.log" 2>&1 ||
    refuse_input "bun install in the control's copy failed; see $evidence/control-bun-install.log"
  patch="$root/scripts/e2e/controls/composed-workflows/$control.patch"
  cp "$patch" "$evidence/control.patch"
  git -C "$scratch/control" apply "$patch" || refuse_input "could not apply control $control to the committed source"
  export LEGION_E2E_COMPOSED_HARNESS_REVISION
  LEGION_E2E_COMPOSED_HARNESS_REVISION=$(git -C "$root" rev-parse HEAD)
  status=0
  bash "$scratch/control/scripts/e2e/composed-workflows.sh" --cases "$cases" --evidence-dir "$evidence/run" >"$evidence/control.log" 2>&1 || status=$?
  [[ "$status" -ne 0 ]] || refuse_input "control $control passed; its behavioral assertion did not fail"
  assertion_log=$evidence/control.log
  if [[ -n "$control_test" ]]; then
    # A setup, build, timeout or plan-registration failure is not a failed behavior check.
    assertion_log=$evidence/run/proof.log
    [[ "$status" == 1 && -s "$assertion_log" ]] ||
      refuse_input "control did not reach the test driver; see $evidence/control.log"
    awk -v expected="--- FAIL: $control_test (" '
      /^panic:/ { crashed=1 }
      { sub(/^ +/, ""); if (index($0, expected) == 1) failed=1 }
      END { exit !(failed && !crashed) }
    ' "$assertion_log" || refuse_input "control did not fail $control_test; see $assertion_log"
  fi
  awk -v expected="$assertion" 'index($0, expected) { found=1 } END { exit !found }' "$assertion_log" ||
    refuse_input "control failed before its required behavioral assertion; see $assertion_log"
  sha256sum "$patch" >"$evidence/control-source.sha256"
  sha256sum "$scratch/control/$mutated_source" >>"$evidence/control-source.sha256"
  jq -n --arg control "$control" --arg assertion "$assertion" --argjson status "$status" \
    '{control:$control, assertion:$assertion, failing_status:$status, complete:true}' >"$evidence/control.json"
  echo "CONTROL $control: observed required behavioral failure (exit $status); evidence: $evidence"
  exit 0
fi

# Archive production bytes by hash. If a shallow checkout lacks them, fetch into a scratch Git
# repository, never into the caller's checkout or its branches. The archive is kept in evidence
# by checksum, not copied into a public fixture or an artifact with installed dependencies.
previous_source=
if [[ -n "$writer$readers" ]]; then
  previous_source=$pinned
  source_repo=$root
  if ! git -C "$root" cat-file -e "$pinned^{commit}" 2>/dev/null; then
    git init --bare "$scratch/source.git"
    git -C "$scratch/source.git" fetch --depth=1 https://github.com/cybermonklabs/legion.git "$pinned"
    source_repo=$scratch/source.git
  fi
  mkdir "$scratch/previous"
  git -C "$source_repo" archive "$pinned" >"$scratch/producer.tar"
  sha256sum "$scratch/producer.tar" | awk '{print $1}' >"$evidence/producer-archive.sha256"
  tar -xf "$scratch/producer.tar" -C "$scratch/previous"
  (cd "$scratch/previous" && bun install --frozen-lockfile --ignore-scripts)
fi
# The reader case starts the previous release's Dispatch, before and after the current one, and
# runs that release's daemon client (PlanDocument) against the current server. The client's test
# binary is compiled from the same archive with one _test.go file added after the Dispatch build;
# no production source or generated file is rewritten, and the archive hash above is of the
# unchanged producer. The overlay's own hash is recorded apart. A writer capture builds neither:
# its driver builds the producer's Dispatch from the archive itself (LEGION_E2E_REPO_ROOT).
reader_overlay=packages/daemon/internal/dispatch/composed_previous_reader_test.go
reader_overlay_sha=
if [[ -n "$readers" ]]; then
  go -C "$scratch/previous/packages/envoy" build -tags testhooks -o "$scratch/previous-dispatch" ./cmd/dispatch
  cp "$root/$reader_overlay" "$scratch/previous/$reader_overlay"
  reader_overlay_sha=$(sha256sum "$scratch/previous/$reader_overlay" | awk '{print $1}')
  go -C "$scratch/previous/packages/daemon" test -c -tags e2e -o "$scratch/previous-plan-reader.test" ./internal/dispatch
fi
harness_revision=${LEGION_E2E_COMPOSED_HARNESS_REVISION:-}
if [[ -z "$harness_revision" ]]; then harness_revision=$(git -C "$root" rev-parse HEAD); fi
harness_file=packages/daemon/internal/daemon/composed_workflows_capture_test.go
harness_sha=$(sha256sum "$root/$harness_file" | awk '{print $1}')
child_wait_file=
child_wait_sha=
if [[ -n "$child_wait" ]]; then
  child_wait_file=packages/daemon/internal/daemon/composed_workflows_child_wait_test.go
  child_wait_sha=$(sha256sum "$root/$child_wait_file" | awk '{print $1}')
fi
jq -n --arg producer "$pinned" --arg previous "$previous_source" --arg harness "$harness_revision" \
  --arg harness_file "$harness_file" --arg harness_sha "$harness_sha" \
  --arg child_wait_file "$child_wait_file" --arg child_wait_sha "$child_wait_sha" \
  --arg reader_overlay "$reader_overlay" --arg reader_overlay_sha "$reader_overlay_sha" \
  --arg cases "$cases" --arg forms "$forms" --arg writer "$writer" \
  '{production_source:(if $writer == "" then $harness else $producer end),
    previous_source:(if $previous == "" then null else $previous end),
    harness_revision:$harness, harness_file:$harness_file, harness_file_sha256:$harness_sha,
    child_wait_test:(if $child_wait_file == "" then null else {file:$child_wait_file, sha256:$child_wait_sha} end),
    previous_readers_on_current_server:(if $reader_overlay_sha != "" then {
      cli:"packages/envoy-client/bin/dispatch.ts of previous_source, unchanged, under bun",
      daemon_client:"PlanDocument of previous_source packages/daemon/internal/dispatch, unchanged",
      daemon_client_overlay:$reader_overlay, daemon_client_overlay_sha256:$reader_overlay_sha,
      daemon_client_build:"go -C PREVIOUS/packages/daemon test -c -tags e2e ./internal/dispatch",
      server:"production_source Dispatch; previous_source Dispatch also creates and migrates the database before production_source migrates it forward, and gives the DOC_NEWER_CONTENT refusal"}
      else null end),
    cases:(if $writer == "" then $cases else "" end), forms:$forms, capture_writer:$writer,
    command:(if $writer == "" then "bash scripts/e2e/composed-workflows.sh --cases " + $cases + " --evidence-dir DIR"
      else "bash scripts/e2e/composed-workflows.sh --capture-writer " + $writer + " --forms " + $forms + " --evidence-dir DIR" end),
    credentials:"isolated fixture credentials only; redacted from captures"}' >"$evidence/producer-manifest.json"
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
    if [[ -n "$readers" ]]; then
      export LEGION_E2E_COMPOSED_PREVIOUS_ROOT="$scratch/previous" LEGION_E2E_COMPOSED_PREVIOUS_DISPATCH="$scratch/previous-dispatch"
      export LEGION_E2E_COMPOSED_PREVIOUS_PLAN_READER="$scratch/previous-plan-reader.test"
      # A missing manifest row must fail the value/creation test even if the schema was installed.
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
