#!/usr/bin/env bash
# Runs the task-form and drawing rows, progress-rule fixtures, writer comparisons and Go
# excerpt rows that the production check repeats, from this checkout, never a deployed server.
# Needs a Linux build Job or Linux host with go, bun/bunx, git, jq, tar, GNU coreutils/findutils,
# PostgreSQL 18 binaries with vector and pg_textsearch, Chromium's system libraries, network
# access to the public origin and package/browser downloads, and disk for the checkout, caches
# and pinned builds; --rows writers or all requires --writers-base: main at the pull request's
# merge base for a pull request run, the merge's first parent for a production rerun.
# The Job only checks out the tested commit and invokes this driver; deployment values stay
# outside this repository. See docs/dispatch-task-form-rows.md for inputs and evidence.
set -euo pipefail

dispatch_task_form_usage() {
  cat <<'EOF'
Usage: dispatch-task-form-rows.sh --out <dir> [--rows task-form|drawing|writers|go-excerpts|all]
       [--pinned <commit>] [--writers-base <commit>] [--grep <pattern>] [--pg-bin <dir>]
       [--allow-dirty]
--rows writers and --rows all require --writers-base: main at the pull request's merge base,
or the merge's first parent for a production rerun.
DISPATCH_TASK_FORM_JOB labels task-form records (default: the output directory's name).
DISPATCH_TEST_DATABASE_URL, when set, supplies an isolated database for the Go rows only.
EOF
}
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-driver.sh
. "$root/scripts/e2e/lib/dispatch-driver.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
out= rows=all pinned=f6e969538d9747d457ad3cf40e39593b7e7e07c6 writers_base= pattern=
pg_bin=${DISPATCH_E2E_PG_BIN:-} allow_dirty=0
while (($#)); do
  case "$1" in
    --out|--rows|--pinned|--writers-base|--grep|--pg-bin)
      (($# >= 2)) || dispatch_driver_refuse dispatch-task-form-rows "$1 needs a value"
      case "$1" in
        --out) out=$2 ;; --rows) rows=$2 ;; --pinned) pinned=$2 ;;
        --writers-base) writers_base=$2 ;; --grep) pattern=$2 ;; --pg-bin) pg_bin=$2 ;;
      esac
      shift 2 ;;
    --allow-dirty) allow_dirty=1; shift ;;
    --help|-h) dispatch_task_form_usage; exit 0 ;;
    *) dispatch_task_form_usage >&2; dispatch_driver_refuse dispatch-task-form-rows "unknown argument $1" ;;
  esac
done
[[ -n $out ]] || dispatch_driver_refuse dispatch-task-form-rows '--out is required'
case "$rows" in task-form|drawing|writers|go-excerpts|all) ;; *) dispatch_driver_refuse dispatch-task-form-rows "unknown --rows $rows" ;; esac
if [[ $rows == writers || $rows == all ]]; then
  [[ -n $writers_base ]] || dispatch_driver_refuse dispatch-task-form-rows "--rows $rows requires --writers-base (main at the pull request's merge base; the merge's first parent for a production rerun)"
fi
dispatch_driver_record scripts/e2e/dispatch-task-form-rows.sh
go_database=${DISPATCH_TEST_DATABASE_URL:-}
dispatch_driver_isolate_work
unset DISPATCH_E2E_WITNESS
export DISPATCH_TASK_FORM_JOB=${DISPATCH_TASK_FORM_JOB:-$(basename -- "$out")}
export DISPATCH_TASK_FORM_COMMIT="$commit"
printf 'rows=%s\npinned=%s\nwriters_base=%s\ngrep=%s\ntask_form_job=%s\ntask_form_commit=%s\n' \
  "$rows" "$pinned" "$writers_base" "$pattern" "$DISPATCH_TASK_FORM_JOB" "$commit" > "$out/inputs.txt"
failed=0
: > "$out/statuses"
dispatch_task_form_check() {
  local rc=0
  dispatch_driver_log_check "$@" || rc=$?
  if ((rc != 0)); then failed=1; fi
  return 0
}
dispatch_task_form_selected() { [[ $rows == all || $rows == "$1" ]]; }
dispatch_task_form_keep_results() {
  dispatch_driver_keep_results "$root/packages/dispatch" "$out/results/$1"
}
dispatch_task_form_playwright() {
  local name=$1 project=$2 file=$3 fixed=${4:-} chosen=$pattern
  if [[ -n $fixed ]]; then
    if [[ -n $chosen ]]; then chosen="(?=.*(?:$chosen))(?=.*(?:$fixed))"
    else chosen=$fixed; fi
  fi
  dispatch_driver_playwright "$root/packages/dispatch" "$out/$name-report.json" "$project" "$file" "$chosen"
}
dispatch_task_form_no_go_skips() { ! grep -E '^\s*--- SKIP: ' "$1"; }
dispatch_task_form_go_rows() {
  local name=$1 package=$2 run_pattern; shift 2
  run_pattern=$(IFS='|'; printf '%s' "$*")
  dispatch_task_form_check "$name" dispatch_driver_in_dir "$root/packages/envoy" go test "$package" -count=1 -v -run "^($run_pattern)\$"
  dispatch_task_form_check "$name-passed" go_tests_passed "$out/$name.log" "$@"
  dispatch_task_form_check "$name-no-skips" dispatch_task_form_no_go_skips "$out/$name.log"
}
pg_started=0
dispatch_task_form_stop_pg() {
  if ((pg_started)); then
    dispatch_task_form_check postgres-stop "$pg_bin/pg_ctl" -D "$work/pgdata" -m fast -w stop
    if [[ $failed != 0 ]]; then return 1; fi
  fi
}
trap dispatch_task_form_stop_pg EXIT
dispatch_task_form_start_pg() {
  if [[ -n $go_database ]]; then
    export DISPATCH_TEST_DATABASE_URL="$go_database"
  else
    mkdir -p "$work/pg-socket"
    "$pg_bin/initdb" -D "$work/pgdata" -U postgres --auth=trust --no-sync -E UTF8 || return
    pg_started=1
    "$pg_bin/pg_ctl" -D "$work/pgdata" -l "$out/postgres-server.log" -w \
      -o "-c listen_addresses= -k \"$work/pg-socket\" -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c pg_textsearch.compress_segments=off" start || return
    local socket
    socket=$(jq -rn --arg path "$work/pg-socket" '$path | @uri')
    export DISPATCH_TEST_DATABASE_URL="postgres://postgres@/postgres?host=$socket&sslmode=disable"
  fi
  dispatch_driver_in_dir "$root/packages/dispatch" bun -e \
    'import {sqlAt} from "./e2e/psql"; console.log(await sqlAt(process.env.DISPATCH_TEST_DATABASE_URL!, ["select version(); show fsync; show synchronous_commit; show pg_textsearch.compress_segments;"]));'
}
dispatch_task_form_archive_base() {
  local base
  mkdir -p "$work/writers-base"
  base=$(git -C "$root" rev-parse --verify "$writers_base^{commit}") || return
  printf '%s\n' "$base" > "$out/writers-base-commit.txt"
  printf 'writers_base_commit=%s\n' "$base" >> "$out/inputs.txt"
  git -C "$root" archive "$writers_base" | tar -x -C "$work/writers-base"
}
dispatch_task_form_strict() {
  jq -e '[.. | objects | select(has("verdict")) | .verdict] as $v | ($v | length) > 0 and all($v[]; . == "equal" or . == "refused at both")' "$1"
}
dispatch_task_form_check install dispatch_driver_in_dir "$root" bun install --frozen-lockfile
if dispatch_task_form_selected task-form || dispatch_task_form_selected drawing; then
  dispatch_task_form_check build-contracts dispatch_driver_in_dir "$root/packages/dispatch" bun run build:contracts
  dispatch_task_form_check build-web dispatch_driver_in_dir "$root/packages/dispatch" env DISPATCH_BUILD="$commit" bun run build:web
  dispatch_task_form_check browsers dispatch_driver_in_dir "$root/packages/dispatch" bunx playwright install chromium
fi
if dispatch_task_form_selected task-form; then
  dispatch_task_form_check task-form-rows dispatch_task_form_playwright task-form chromium e2e/task-form.e2e.ts
  dispatch_task_form_check results-task-form dispatch_task_form_keep_results task-form
  dispatch_task_form_check slow-rows-task-form dispatch_driver_in_dir "$root/packages/dispatch" bun e2e/tools/check-slow-rows.ts "$out/task-form-report.json"
  dispatch_task_form_check progress-reset dispatch_task_form_playwright progress-reset chromium e2e/reset.e2e.ts \
    'a reset ends the backend of a reset its row gave up on, then empties the database'
  dispatch_task_form_check results-progress-reset dispatch_task_form_keep_results progress-reset
fi
if dispatch_task_form_selected drawing; then
  dispatch_task_form_check drawing-one dispatch_task_form_playwright drawing-one chromium e2e/task-comment-drawing.e2e.ts
  dispatch_task_form_check results-drawing-one dispatch_task_form_keep_results drawing-one
  dispatch_task_form_check drawing-iphone dispatch_task_form_playwright drawing-iphone iphone e2e/task-comment-drawing.e2e.ts \
    'task drawing/inbox-question'
  dispatch_task_form_check results-drawing-iphone dispatch_task_form_keep_results drawing-iphone
fi
if dispatch_task_form_selected drawing || dispatch_task_form_selected writers; then dispatch_task_form_check history dispatch_driver_fetch_history; fi
if dispatch_task_form_selected drawing; then
  dispatch_task_form_check build-pinned bash "$root/packages/envoy/scripts/build-dispatch-build.sh" --commit "$pinned" --out "$work/pinned"
  export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_BINARY_B="$work/pinned/envoy-dispatch" DISPATCH_E2E_WEB_DIST_B="$work/pinned/web"
  dispatch_task_form_check drawing-two dispatch_task_form_playwright drawing-two chromium e2e/task-comment-drawing.multiprocess.e2e.ts
  dispatch_task_form_check results-drawing-two dispatch_task_form_keep_results drawing-two
  unset DISPATCH_E2E_PROCESSES DISPATCH_E2E_BINARY_B DISPATCH_E2E_WEB_DIST_B
  # A run that --grep narrows may select no excerpt row; a whole run's rows owe events.
  whole_run=()
  if [[ -z $pattern ]]; then whole_run=(--require-events); fi
  for report in drawing-one drawing-two; do
    dispatch_task_form_check "slow-rows-$report" dispatch_driver_in_dir "$root/packages/dispatch" bun e2e/tools/check-slow-rows.ts "$out/$report-report.json"
    dispatch_task_form_check "server-log-$report" dispatch_driver_in_dir "$root/packages/dispatch" bun e2e/tools/excerpt-log-lines.ts \
      --report "$out/$report-report.json" --log "$out/$report.log" --out "$out/$report-server-log.json" "${whole_run[@]}"
  done
fi
if dispatch_task_form_selected writers; then
  dispatch_task_form_check writers-base dispatch_task_form_archive_base
  dispatch_task_form_check install-writers-base dispatch_driver_in_dir "$work/writers-base" bun install --frozen-lockfile
  pmdoc=$root/packages/envoy/internal/dispatch/pmdoc
  dispatch_task_form_check writers-main-fixtures dispatch_driver_in_dir "$pmdoc" bun run gen/compare-writers.ts \
    --base "$work/writers-base" --head "$root" \
    --fixtures "$work/writers-base/packages/envoy/internal/dispatch/pmdoc/testdata/fixtures.json" --report "$out/writers-main-fixtures.json"
  dispatch_task_form_check writers-head-fixtures dispatch_driver_in_dir "$pmdoc" bun run gen/compare-writers.ts \
    --base "$work/writers-base" --head "$root" --report "$out/writers-head-fixtures.json"
  dispatch_task_form_check strict-main-fixtures dispatch_task_form_strict "$out/writers-main-fixtures.json"
  dispatch_task_form_check strict-head-fixtures dispatch_task_form_strict "$out/writers-head-fixtures.json"
fi
if dispatch_task_form_selected task-form || dispatch_task_form_selected go-excerpts; then
  dispatch_task_form_check postgres dispatch_task_form_start_pg
  if dispatch_task_form_selected task-form; then
    dispatch_task_form_go_rows progress-rules ./internal/dispatch/docs \
      TestTaskProgressRecountsAnAlreadyCountedVersion \
      TestTaskProgressMaintenanceFindsALateOldCount \
      TestTaskProgressMaintenanceFindsAnEventlessOldCount \
      TestTaskProgressCountsAndRuleCommitTogether \
      TestTaskProgressCancellationReleasesItsWait \
      TestTaskProgressParsingHoldsNoTransaction \
      TestTaskProgressDiscardsACountForAChangedVersion \
      TestTaskProgressTransactionEndsBeforeFiveSeconds \
      TestTaskProgressLargeVersionsUseBoundedTransactions \
      TestTaskProgressLockedThroughTheBootPassIsCountedByARetry
    dispatch_task_form_go_rows progress-cut ./internal/dispatch/api \
      TestIssueProgressAtAnEarlierCutCountsItsVersionWhateverALaterStampSays
    dispatch_task_form_go_rows progress-seed ./cmd/dispatch-seed \
      TestSeedOnTheSchemaBeforeTheTaskProgressRulesTable
  fi
  if dispatch_task_form_selected go-excerpts; then
    dispatch_task_form_go_rows go-excerpts ./internal/dispatch/api \
      TestEachCutOfATaskFormLeavesOutOnlyWhatItsWholeTextLeavesOut \
      TestACommentRunningToTheCutsEndIsDecidedOnlyOnAProvenWholeText \
      TestTheGraphReadLeavesOutEachTaskFormCommentItsCutOrProvenTextDecides \
      TestBodyGraphExcerptsLogOncePerReadWithoutWholeTexts
    dispatch_task_form_go_rows go-excerpts-display ./internal/dispatch/pmdoc \
      TestATaskFormReadingReadsTheCompleteParseAndNoneTheGuardStopped \
      TestADefinitionOfTheBoxAfterATaskReadsAsNoLink
  fi
fi
# Stop before computing the verdict so teardown failures also fail the run.
dispatch_task_form_stop_pg || failed=1
pg_started=0
trap - EXIT
cat "$out/statuses"
exit "$failed"
