#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd -P)
pinned=4803fa099a4d9cf439f8814daa4d8f76bdf4ff65
cases=readers
cases_given=
writer=
forms=
control=
evidence=${COMPOSED_WORKFLOWS_EVIDENCE_DIR:-}
composed_chromium=${COMPOSED_WORKFLOWS_CHROMIUM:-/usr/bin/chromium}
usage() {
  echo "usage: $0 [--cases readers,views] [--control remove-issue|drop-client-issue|views-legacy-steps] [--evidence-dir DIR]" >&2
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
if [[ "$control" == views-legacy-steps ]]; then
  [[ -z "$cases_given" || "$cases" == views ]] || refuse_input "control views-legacy-steps runs the views case alone"
  [[ -z "$(git -C "$root" status --porcelain=v1)" ]] ||
    refuse_input "the views control requires a clean checkout"
  cases=views
fi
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
      readers|views) ;;
      index|identity|needs|unplanned-takeover|handover|subset|upgrade|child-wait-defaults|disposition)
        refuse_input "case $item is not available in this release" ;;
      *) refuse_input "unknown case $item" ;;
    esac
    [[ "$declared_cases" != *",$item,"* ]] || refuse_input "duplicate case $item"
    declared_cases+="$item,"
  done
fi
composed_has_case() { [[ -z "$writer" && ",$cases," == *",$1,"* ]]; }
tools=(bun git jj jq tar awk python3)
[[ -n "${LEGION_E2E_COMPOSED_BUILD:-}" ]] || tools+=(go)
for tool in "${tools[@]}"; do command -v "$tool" >/dev/null || refuse_input "$tool is required"; done
if [[ -n "$writer" ]]; then command -v pg_dump >/dev/null || refuse_input 'pg_dump is required for writer captures'; fi
if composed_has_case views; then
  [[ -z "${LEGION_E2E_COMPOSED_BUILD:-}" ]] ||
    refuse_input "the Bazel runner builds no web app and launches no Chromium; run the views case with bash scripts/e2e/composed-workflows.sh"
  [[ -x "$composed_chromium" ]] ||
    refuse_input "COMPOSED_WORKFLOWS_CHROMIUM names $composed_chromium, which is not an executable file; name the Chromium the views case launches"
  composed_chromium=$(realpath -- "$composed_chromium")
fi
[[ -d "$root/node_modules" ]] || refuse_input 'run bun install at the checkout root first'
[[ -n "${LEGION_TEST_PG_DSN:-}" ]] || refuse_input 'LEGION_TEST_PG_DSN must name an isolated loopback test server'
unset OMP_SESSION_SQL_DSN_FILE OMP_SESSION_SQL_DSN OMP_SESSION_STORAGE
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
db_host=''
require_loopback_env db_host LEGION_TEST_PG_DSN 'this run creates and drops its own databases' ||
  refuse_input "$db_host"
scratch=$(mktemp -d "${TMPDIR:-/tmp}/composed-workflows-builds.XXXXXXXX")
driver_tmpdir=
clean_builds() {
  rm -rf -- "$scratch"
  if [[ -n "$driver_tmpdir" ]]; then rm -rf -- "$driver_tmpdir"; fi
}
trap clean_builds EXIT
if [[ -z "$evidence" ]]; then evidence=$(mktemp -d "${TMPDIR:-/tmp}/composed-workflows-evidence.XXXXXXXX"); fi
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd -P)
[[ -z "$(find "$evidence" -mindepth 1 -maxdepth 1 ! -name output.log -print -quit)" ]] ||
  refuse_input "evidence directory already holds a run: $evidence"
export LEGION_E2E_COMPOSED_EVIDENCE="$evidence"

if [[ -n "$control" && "$control" != views-legacy-steps ]]; then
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
  awk -v expected="$assertion" 'index($0, expected) { found=1 } END { exit !found }' "$evidence/control.log" ||
    refuse_input "control failed before its required behavioral assertion; see $evidence/control.log"
  sha256sum "$patch" >"$evidence/control-source.sha256"
  case "$control" in
    remove-issue) sha256sum "$scratch/control/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json" ;;
    drop-client-issue) sha256sum "$scratch/control/packages/daemon/internal/dispatch/client.go" ;;
  esac >>"$evidence/control-source.sha256"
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
elif [[ -n "$writer" ]] || composed_has_case readers; then
  # shellcheck source-path=SCRIPTDIR source=lib/composed-archive.sh
  . "$root/scripts/e2e/lib/composed-archive.sh"
fi
if composed_has_case views; then
  driver_tmpdir=$(mktemp -d "${TMPDIR:-/tmp}/v.XXXXXX")
  web_revision=${LEGION_E2E_COMPOSED_HARNESS_REVISION:-$(git -C "$root" rev-parse HEAD)}
  web_dist="$root/packages/dispatch/web/dist"
  web_build=(bun --bun run build:web)
  if [[ "$control" == views-legacy-steps ]]; then
    patch="$root/scripts/e2e/controls/composed-workflows/$control.patch"
    source_file=packages/dispatch/web/src/features/steps/StepsTab.tsx
    variant="$scratch/control/$source_file"
    mkdir -p "$(dirname "$variant")"
    git -C "$root" show "HEAD:$source_file" >"$variant"
    cp "$patch" "$evidence/control.patch"
    patch --batch --forward --fuzz=0 -p1 -d "$scratch/control" <"$patch" >"$evidence/control-patch.log" 2>&1 ||
      refuse_input "control patch does not apply; see $evidence/control-patch.log"
    sha256sum "$patch" "$variant" >"$evidence/control-source.sha256"
    web_dist="$scratch/views-dist"
    web_build=(bun --bun e2e/composed-work-views-build.ts "$variant" "$web_dist")
  fi
  if ! (cd "$root/packages/dispatch" && DISPATCH_BUILD="$web_revision" "${web_build[@]}") >"$evidence/web-build.log" 2>&1; then
    echo "composed-workflows: the Dispatch web build failed; see $evidence/web-build.log" >&2
    exit 1
  fi
  export LEGION_E2E_COMPOSED_WEB_DIST="$web_dist"
  jq -n --arg chromium "$composed_chromium" --arg revision "$web_revision" \
    --arg dist "$web_dist" --arg build_command "${web_build[*]}" --arg control "$control" \
    '{driver:"packages/dispatch/e2e/composed-work-views.ts", chromium:$chromium, web_dist:$dist,
      web_build:("DISPATCH_BUILD=" + $revision + " " + $build_command), control:$control}' >"$evidence/views-browser.json"
fi
proof_evidence=$evidence

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
evidence=$proof_evidence
composed_label='composed workflows'
if [[ -n "$writer" ]]; then composed_label='composed workflow writer capture'; fi
composed_started=$SECONDS
finish() {
  local status=$?
  clean_builds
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
    root=$scratch/previous
    export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_COMPOSED_WRITER="$writer" LEGION_E2E_COMPOSED_FORMS="$forms"
    live_daemon_proof "$composed_label" composed-workflows-capture TestComposedWorkflowsCaptureWriter "$evidence"
  else
    export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_COMPOSED_CASES="$cases" LEGION_E2E_COMPOSED_CHROMIUM="$composed_chromium"
    export LEGION_E2E_COMPOSED_PREVIOUS_ROOT="$scratch/previous" LEGION_E2E_COMPOSED_PREVIOUS_DISPATCH="$scratch/previous-dispatch"
    export LEGION_E2E_COMPOSED_PREVIOUS_PLAN_READER="$scratch/previous-plan-reader.test"
    if [[ -z "${LEGION_E2E_COMPOSED_BUILD:-}" ]] && composed_has_case readers; then
      go -C "$root/packages/envoy" test -count=1 -v -run '^TestTheTaskIssueIsReadAtNAndCreatedFromALaterVersion$' ./internal/dispatch/pmdoc 2>&1 | tee "$evidence/manifest.log"
      missing=$(go_tests_passed "$evidence/manifest.log" TestTheTaskIssueIsReadAtNAndCreatedFromALaterVersion) || fail "manifest case did not run: $missing"
    fi
    require_dispatch_cli
    live_daemon_proof "$composed_label" composed-workflows TestComposedWorkflowsLive "$evidence"
  fi
)
run_status=$?
set -e
if composed_has_case views && grep -Fq 'falling back to /tmp' "$evidence/proof.log"; then
  fail "a socket fell back to /tmp; see $evidence/proof.log"
fi
if [[ "$control" == views-legacy-steps ]]; then
  assertion='ASSERT child-steps-retry-agrees FAIL'
  if [[ "$run_status" -ne 1 ]] || ! grep -qF -- "$assertion" "$evidence/views-browser.log"; then
    refuse_input "control $control did not fail at $assertion; see $evidence/proof.log and $evidence/views-browser.log"
  fi
  jq -n --arg control "$control" --arg assertion "$assertion" --argjson status "$run_status" \
    '{control:$control, assertion:$assertion, failing_status:$status, complete:true}' >"$evidence/control.json"
  echo "CONTROL $control: observed required behavioral failure (exit $run_status); evidence: $evidence"
  run_end
  exit 0
fi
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
