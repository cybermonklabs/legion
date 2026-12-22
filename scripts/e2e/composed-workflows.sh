#!/usr/bin/env bash
# Real-process reader proof. Run in CI or a build Job, never an issue
# pod. Reuses lib/live-daemon-proof.sh: loopback LEGION_TEST_PG_DSN (pgvector and CREATEDB),
# Go, Bun after bun install, git, jj, jq, tar, awk, python3 and libpq are required. No model key,
# live session database, Docker or OMP process is used. The library starts the real NATS server.
# The only available case in the reader release is readers; unavailable requests fail outright.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd -P)
pinned=4803fa099a4d9cf439f8814daa4d8f76bdf4ff65
cases=readers
control=
evidence=${COMPOSED_WORKFLOWS_EVIDENCE_DIR:-}
usage() {
  echo "usage: $0 [--cases readers] [--control remove-issue|drop-client-issue] [--evidence-dir DIR]" >&2
  exit 2
}
refuse_input() { echo "composed-workflows: $*" >&2; exit 2; }
while (($#)); do
  case "$1" in
    --cases) (($# >= 2)) || usage; cases=$2; shift 2 ;;
    --control) (($# >= 2)) || usage; control=$2; shift 2 ;;
    --evidence-dir) (($# >= 2)) || usage; evidence=$2; shift 2 ;;
    --help|-h) usage ;;
    *) usage ;;
  esac
done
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
for tool in go bun git jj jq tar awk python3; do command -v "$tool" >/dev/null || refuse_input "$tool is required"; done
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

# Archive production bytes by hash. If a shallow checkout lacks them, fetch into a scratch Git
# repository, never into the caller's checkout or its branches. The archive is kept in evidence
# by checksum, not copied into a public fixture or an artifact with installed dependencies.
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
# The reader case starts the previous release's Dispatch, before and after the current one, and
# runs that release's daemon client (PlanDocument) against the current server. The client's test
# binary is compiled from the same archive with one _test.go file added after the Dispatch build;
# no production source or generated file is rewritten, and the archive hash above is of the
# unchanged producer. The overlay's own hash is recorded apart.
reader_overlay=packages/daemon/internal/dispatch/composed_previous_reader_test.go
go -C "$scratch/previous/packages/envoy" build -tags testhooks -o "$scratch/previous-dispatch" ./cmd/dispatch
cp "$root/$reader_overlay" "$scratch/previous/$reader_overlay"
reader_overlay_sha=$(sha256sum "$scratch/previous/$reader_overlay" | awk '{print $1}')
go -C "$scratch/previous/packages/daemon" test -c -tags e2e -o "$scratch/previous-plan-reader.test" ./internal/dispatch
harness_revision=${LEGION_E2E_COMPOSED_HARNESS_REVISION:-}
if [[ -z "$harness_revision" ]]; then harness_revision=$(git -C "$root" rev-parse HEAD); fi
harness_file=packages/daemon/internal/daemon/composed_workflows_capture_test.go
harness_sha=$(sha256sum "$root/$harness_file" | awk '{print $1}')
jq -n --arg producer "$pinned" --arg harness "$harness_revision" \
  --arg harness_file "$harness_file" --arg harness_sha "$harness_sha" \
  --arg reader_overlay "$reader_overlay" --arg reader_overlay_sha "$reader_overlay_sha" \
  --arg cases "$cases" \
  '{production_source:$harness, previous_source:$producer,
    harness_revision:$harness, harness_file:$harness_file, harness_file_sha256:$harness_sha,
    previous_readers_on_current_server:{
      cli:"packages/envoy-client/bin/dispatch.ts of previous_source, unchanged, under bun",
      daemon_client:"PlanDocument of previous_source packages/daemon/internal/dispatch, unchanged",
      daemon_client_overlay:$reader_overlay, daemon_client_overlay_sha256:$reader_overlay_sha,
      daemon_client_build:"go -C PREVIOUS/packages/daemon test -c -tags e2e ./internal/dispatch",
      server:"production_source Dispatch; previous_source Dispatch also creates and migrates the database before production_source migrates it forward, and gives the DOC_NEWER_CONTENT refusal"},
    cases:$cases,
    command:"bash scripts/e2e/composed-workflows.sh --cases readers --evidence-dir DIR",
    credentials:"isolated fixture credentials only; redacted from captures"}' >"$evidence/producer-manifest.json"
proof_evidence=$evidence

# The shared run (lib/live-daemon-proof.sh) is made in a subshell, whose last command it is, since
# the script then reads each named case's own line and completion record. That cases
# check is this script's, and the script's last statement calls run_end (lib/run-verdict.sh), so
# finish prints PASS only for a run that reached it.
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
evidence=$proof_evidence
composed_label='composed workflows'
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
  export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_COMPOSED_CASES="$cases"
  export LEGION_E2E_COMPOSED_PREVIOUS_ROOT="$scratch/previous" LEGION_E2E_COMPOSED_PREVIOUS_DISPATCH="$scratch/previous-dispatch"
  export LEGION_E2E_COMPOSED_PREVIOUS_PLAN_READER="$scratch/previous-plan-reader.test"
  # A missing manifest row must fail its real value/creation test, not be hidden by an already
  # installed store's schema nodes. The process proof below independently reads the stored row.
  go -C "$root/packages/envoy" test -count=1 -v -run '^TestTheTaskIssueIsReadAtNAndCreatedFromALaterVersion$' ./internal/dispatch/pmdoc 2>&1 | tee "$evidence/manifest.log"
  missing=$(go_tests_passed "$evidence/manifest.log" TestTheTaskIssueIsReadAtNAndCreatedFromALaterVersion) || fail "manifest case did not run: $missing"
  require_dispatch_cli
  live_daemon_proof "$composed_label" composed-workflows TestComposedWorkflowsLive "$evidence"
)
run_status=$?
set -e
# The lib's refusal of an input of the caller's is this script's, with its status.
[[ "$run_status" -ne 2 ]] || exit 2
[[ "$run_status" -eq 0 ]] || fail "the run failed (status $run_status); its FAIL line is above"

begin cases
awk '{sub(/^ +/, ""); print}' "$evidence/proof.log" >"$evidence/case-results.log"
for item in "${selected_cases[@]}"; do
  missing=$(go_tests_passed "$evidence/case-results.log" "TestComposedWorkflowsLive/$item") || fail "case did not run: $missing"
  jq -e '.complete == true' "$evidence/$item-complete.json" >/dev/null || fail "incomplete case $item"
done
pass
run_end
