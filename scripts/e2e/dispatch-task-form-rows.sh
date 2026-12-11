#!/usr/bin/env bash
# Runs the task-form and drawing rows, progress-rule fixtures, writer comparisons and Go
# excerpt rows that the production check repeats, from this checkout, never a deployed server.
# Needs a Linux build Job (or Linux host), go, bun/bunx, git, jq, tar, GNU coreutils/findutils,
# PostgreSQL 18 binaries with vector and pg_textsearch, Chromium's system libraries, network
# access to the public origin and package/browser downloads, and enough disk for two builds.
# The Job only checks out the tested commit and invokes this driver; deployment values stay
# outside this repository. See docs/dispatch-task-form-rows.md for inputs and evidence.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: dispatch-task-form-rows.sh --out <dir> [--rows task-form|drawing|writers|go-excerpts|all]
       [--pinned <commit>] [--writers-base <commit>] [--grep <pattern>] [--pg-bin <dir>]
       [--allow-dirty]
DISPATCH_TASK_FORM_JOB labels task-form records (default: the output directory's name).
DISPATCH_TEST_DATABASE_URL, when set, supplies an isolated database for the Go rows only.
EOF
}
refuse() { printf 'dispatch-task-form-rows: %s\n' "$*" >&2; exit 2; }
out= rows=all pinned=f6e969538d9747d457ad3cf40e39593b7e7e07c6 writers_base= pattern=
pg_bin=${DISPATCH_E2E_PG_BIN:-} allow_dirty=0
while (($#)); do
  case "$1" in
    --out|--rows|--pinned|--writers-base|--grep|--pg-bin)
      (($# >= 2)) || refuse "$1 needs a value"
      case "$1" in
        --out) out=$2 ;; --rows) rows=$2 ;; --pinned) pinned=$2 ;;
        --writers-base) writers_base=$2 ;; --grep) pattern=$2 ;; --pg-bin) pg_bin=$2 ;;
      esac
      shift 2 ;;
    --allow-dirty) allow_dirty=1; shift ;;
    --help|-h) usage; exit 0 ;;
    *) usage >&2; refuse "unknown argument $1" ;;
  esac
done
[[ -n $out ]] || refuse '--out is required'
case "$rows" in task-form|drawing|writers|go-excerpts|all) ;; *) refuse "unknown --rows $rows" ;; esac
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
path=scripts/e2e/dispatch-task-form-rows.sh
commit=$(git -C "$root" rev-parse HEAD)
dirty=$(git -C "$root" status --porcelain --untracked-files=all)
file_hash=$(git -C "$root" hash-object "$root/$path")
blob_hash=$(git -C "$root" rev-parse --verify "HEAD:$path" 2>/dev/null || printf missing)
mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)
[[ ! -e $out/statuses ]] || refuse "$out already holds statuses; use a new output directory"
printf 'repository=cybermonklabs/legion\npath=%s\ncommit=%s\nblob_hash=%s\nfile_hash=%s\nallow_dirty=%s\n' \
  "$path" "$commit" "$blob_hash" "$file_hash" "$allow_dirty" > "$out/driver.txt"
printf '%s\n' "$dirty" > "$out/checkout-status.log"
if [[ -n $dirty || $blob_hash != "$file_hash" ]]; then
  printf 'modified_checkout=1\n' >> "$out/driver.txt"
  ((allow_dirty)) || refuse 'checkout or driver differs from HEAD; use --allow-dirty for a recorded pre-push run'
else
  printf 'modified_checkout=0\n' >> "$out/driver.txt"
fi
work=$out/work
mkdir -p "$work"/{home,tmp,cache,config,state,data,go-build,go-mod,bun-cache,ms-playwright}
export HOME="$work/home" TMPDIR="$work/tmp" XDG_CACHE_HOME="$work/cache"
export XDG_CONFIG_HOME="$work/config" XDG_STATE_HOME="$work/state" XDG_DATA_HOME="$work/data"
export GOCACHE="$work/go-build" GOMODCACHE="$work/go-mod" BUN_INSTALL_CACHE_DIR="$work/bun-cache"
export PLAYWRIGHT_BROWSERS_PATH="$work/ms-playwright"
export GOMAXPROCS=${GOMAXPROCS:-6} GOGC=${GOGC:-60} GOFLAGS=${GOFLAGS:--p=6}
go_database=${DISPATCH_TEST_DATABASE_URL:-}
unset DATABASE_URL DISPATCH_TEST_DATABASE_URL PLAYWRIGHT_BASE_URL DISPATCH_E2E_REUSE_SERVERS
unset DISPATCH_E2E_PROCESSES DISPATCH_E2E_BINARY_B DISPATCH_E2E_WEB_DIST_B DISPATCH_E2E_SERVER_BIN
unset DISPATCH_E2E_WITNESS
if [[ -z $pg_bin ]]; then pg_bin=$(pg_config --bindir); fi
export DISPATCH_E2E_PG_BIN="$pg_bin"
export DISPATCH_TASK_FORM_JOB=${DISPATCH_TASK_FORM_JOB:-$(basename -- "$out")}
export DISPATCH_TASK_FORM_COMMIT="$commit"
writers_base=${writers_base:-$commit^1}
printf 'rows=%s\npinned=%s\nwriters_base=%s\ngrep=%s\ntask_form_job=%s\ntask_form_commit=%s\n' \
  "$rows" "$pinned" "$writers_base" "$pattern" "$DISPATCH_TASK_FORM_JOB" "$commit" > "$out/inputs.txt"
failed=0
: > "$out/statuses"
run_check() {
  local name=$1 rc=0; shift
  "$@" > "$out/$name.log" 2>&1 || rc=$?
  printf '%s=%s\n' "$name" "$rc" | tee -a "$out/statuses"
  if ((rc != 0)); then failed=1; fi
  return 0
}
in_dir() { local dir=$1; shift; (cd -- "$dir" && "$@"); }
selected() { [[ $rows == all || $rows == "$1" ]]; }
keep_results() {
  local name=$1
  mkdir -p "$out/results/$name"
  (cd -- "$root/packages/dispatch" && find e2e/test-results \
    \( -name '*.json' -o -name error-context.md -o -name trace.zip \) \
    -exec cp --parents -- {} "$out/results/$name/" \;)
}
playwright() {
  local name=$1 project=$2 file=$3 chosen=$pattern; shift 3
  local extra=()
  if (($#)); then
    if [[ -n $chosen ]]; then chosen="(?=.*(?:$chosen))(?=.*(?:$2))"
    else chosen=$2; fi
  fi
  if [[ -n $chosen ]]; then extra+=(--grep "$chosen"); fi
  in_dir "$root/packages/dispatch" env PLAYWRIGHT_JSON_OUTPUT_NAME="$out/$name-report.json" \
    bunx playwright test --config=e2e/playwright.config.ts --project="$project" --workers=1 \
    --max-failures=0 --reporter=list,json "$file" "${extra[@]}"
}
fetch_history() {
  local shallow=()
  if [[ $(git -C "$root" rev-parse --is-shallow-repository) == true ]]; then shallow+=(--unshallow); fi
  git -C "$root" fetch --quiet --filter=blob:none "${shallow[@]}" origin \
    '+refs/heads/main:refs/remotes/origin/main' '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'
}
passed() {
  local log=$1 name; shift
  if grep -E '^\s*--- SKIP: ' "$log"; then return 1; fi
  for name in "$@"; do
    grep -qF -- "--- PASS: $name " "$log" || { printf '%s did not pass\n' "$name"; return 1; }
  done
}
pg_started=0
stop_pg() {
  if ((pg_started)); then
    run_check postgres-stop "$pg_bin/pg_ctl" -D "$work/pgdata" -m fast -w stop
    if [[ $failed != 0 ]]; then return 1; fi
  fi
}
trap stop_pg EXIT
start_pg() {
  if [[ -n $go_database ]]; then
    export DISPATCH_TEST_DATABASE_URL="$go_database"
  else
    mkdir -p "$work/pg-socket"
    "$pg_bin/initdb" -D "$work/pgdata" -U postgres --auth=trust --no-sync -E UTF8 || return
    pg_started=1
    "$pg_bin/pg_ctl" -D "$work/pgdata" -l "$out/postgres-server.log" -w \
      -o "-c listen_addresses= -k \"$work/pg-socket\" -c fsync=off -c full_page_writes=off -c synchronous_commit=off" start || return
    local socket
    socket=$(jq -rn --arg path "$work/pg-socket" '$path | @uri')
    export DISPATCH_TEST_DATABASE_URL="postgres://postgres@/postgres?host=$socket&sslmode=disable"
  fi
  in_dir "$root/packages/dispatch" bun -e \
    'import {sqlAt} from "./e2e/psql"; console.log(await sqlAt(process.env.DISPATCH_TEST_DATABASE_URL!, ["select version(); show fsync; show synchronous_commit;"]));'
}
run_check install in_dir "$root" bun install --frozen-lockfile
if selected task-form || selected drawing; then
  run_check build-contracts in_dir "$root/packages/dispatch" bun run build:contracts
  run_check build-web in_dir "$root/packages/dispatch" env DISPATCH_BUILD="$commit" bun run build:web
  run_check browsers in_dir "$root/packages/dispatch" bunx playwright install chromium
fi
if selected task-form; then
  run_check task-form-rows playwright task-form chromium e2e/task-form.e2e.ts
  run_check results-task-form keep_results task-form
  run_check slow-rows-task-form in_dir "$root/packages/dispatch" bun e2e/tools/check-slow-rows.ts "$out/task-form-report.json"
  run_check progress-reset playwright progress-reset chromium e2e/reset.e2e.ts \
    --grep 'a reset ends the backend of a reset its row gave up on, then empties the database'
  run_check results-progress-reset keep_results progress-reset
fi
if selected drawing; then
  run_check drawing-one playwright drawing-one chromium e2e/task-comment-drawing.e2e.ts
  run_check results-drawing-one keep_results drawing-one
  run_check drawing-iphone playwright drawing-iphone iphone e2e/task-comment-drawing.e2e.ts \
    --grep 'task drawing/inbox-question'
  run_check results-drawing-iphone keep_results drawing-iphone
fi
if selected drawing || selected writers; then run_check history fetch_history; fi
if selected drawing; then
  run_check build-pinned bash "$root/packages/envoy/scripts/build-dispatch-build.sh" --commit "$pinned" --out "$work/pinned"
  export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_BINARY_B="$work/pinned/envoy-dispatch" DISPATCH_E2E_WEB_DIST_B="$work/pinned/web"
  run_check drawing-two playwright drawing-two chromium e2e/task-comment-drawing.multiprocess.e2e.ts
  run_check results-drawing-two keep_results drawing-two
  unset DISPATCH_E2E_PROCESSES DISPATCH_E2E_BINARY_B DISPATCH_E2E_WEB_DIST_B
  for report in drawing-one drawing-two; do
    run_check "slow-rows-$report" in_dir "$root/packages/dispatch" bun e2e/tools/check-slow-rows.ts "$out/$report-report.json"
  done
fi
if selected writers; then
  archive_base() {
    mkdir -p "$work/writers-base"
    git -C "$root" rev-parse --verify "$writers_base^{commit}" > "$out/writers-base-commit.txt" || return
    git -C "$root" archive "$writers_base" | tar -x -C "$work/writers-base"
  }
  strict() {
    jq -e '[.. | objects | select(has("verdict")) | .verdict] as $v | ($v | length) > 0 and all($v[]; . == "equal" or . == "refused at both")' "$1"
  }
  run_check writers-base archive_base
  run_check install-writers-base in_dir "$work/writers-base" bun install --frozen-lockfile
  pmdoc=$root/packages/envoy/internal/dispatch/pmdoc
  run_check writers-main-fixtures in_dir "$pmdoc" bun run gen/compare-writers.ts \
    --base "$work/writers-base" --head "$root" \
    --fixtures "$work/writers-base/packages/envoy/internal/dispatch/pmdoc/testdata/fixtures.json" --report "$out/writers-main-fixtures.json"
  run_check writers-head-fixtures in_dir "$pmdoc" bun run gen/compare-writers.ts \
    --base "$work/writers-base" --head "$root" --report "$out/writers-head-fixtures.json"
  run_check strict-main-fixtures strict "$out/writers-main-fixtures.json"
  run_check strict-head-fixtures strict "$out/writers-head-fixtures.json"
fi
if selected task-form || selected go-excerpts; then
  run_check postgres start_pg
  export DISPATCH_TEST_DATABASE_URL=${DISPATCH_TEST_DATABASE_URL:-}
  if selected task-form; then
    progress=(RecountsAnAlreadyCountedVersion MaintenanceFindsALateOldCount MaintenanceFindsAnEventlessOldCount
      CountsAndRuleCommitTogether CancellationReleasesItsWait ParsingHoldsNoTransaction
      DiscardsACountForAChangedVersion TransactionEndsBeforeFiveSeconds LargeVersionsUseBoundedTransactions
      LockedThroughTheBootPassIsCountedByARetry)
    progress_names=("${progress[@]/#/TestTaskProgress}")
    progress_pattern=$(IFS='|'; printf '%s' "${progress[*]}")
    run_check progress-rules in_dir "$root/packages/envoy" go test ./internal/dispatch/docs -count=1 -v \
      -run "^TestTaskProgress($progress_pattern)\$"
    run_check progress-rules-passed passed "$out/progress-rules.log" "${progress_names[@]}"
    run_check progress-cut in_dir "$root/packages/envoy" go test ./internal/dispatch/api -count=1 -v -run '^TestIssueProgressAtAnEarlierCutCountsItsVersionWhateverALaterStampSays$'
    run_check progress-cut-passed passed "$out/progress-cut.log" TestIssueProgressAtAnEarlierCutCountsItsVersionWhateverALaterStampSays
    run_check progress-seed in_dir "$root/packages/envoy" go test ./cmd/dispatch-seed -count=1 -v -run '^TestSeedOnTheSchemaBeforeTheTaskProgressRulesTable$'
    run_check progress-seed-passed passed "$out/progress-seed.log" TestSeedOnTheSchemaBeforeTheTaskProgressRulesTable
  fi
  if selected go-excerpts; then
    excerpts=(TestEachCutOfATaskFormLeavesOutOnlyWhatItsWholeTextLeavesOut
      TestACommentRunningToTheCutsEndIsDecidedOnlyOnAProvenWholeText
      TestTheGraphReadLeavesOutEachTaskFormCommentItsCutOrProvenTextDecides)
    excerpt_pattern=$(IFS='|'; printf '%s' "${excerpts[*]}")
    run_check go-excerpts in_dir "$root/packages/envoy" go test ./internal/dispatch/api -count=1 -v -run "^($excerpt_pattern)\$"
    run_check go-excerpts-passed passed "$out/go-excerpts.log" "${excerpts[@]}"
  fi
fi
# Stop before computing the verdict so teardown failures also fail the run.
stop_pg || failed=1
pg_started=0
trap - EXIT
cat "$out/statuses"
exit "$failed"
