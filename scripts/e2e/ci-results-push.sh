#!/usr/bin/env bash
# Live driver for the CI-results pair: `.github/workflows/ci-results-push.yaml`, the push's caller,
# whose one job calls main's `.github/workflows/ci-results.yaml`. Each scenario pushes a probe
# commit of the checkout's HEAD to a temporary branch of cybermonklabs/legion, waits for the push
# run and for Dispatch's read of it, and prints what Dispatch recorded: the read (recorded, or
# refused with its code and reason), the results at the commit, and a check of the run's log, log
# archive and jobs for the old design's secret name or a tailnet's names.
#
# Usage:
#   scripts/e2e/ci-results-push.sh --project <KEY> <scenario>
#
# Inputs:
#   --project <KEY>  The Dispatch project whose default repository is cybermonklabs/legion: Dispatch
#                    records its reads of the runs and their results under it. The driver names no
#                    project of its own and prints the key in no row.
#   The operator's own gh (push, Actions read, rerun, cancel and branch delete on
#   cybermonklabs/legion) and own Dispatch session, the environment the checkout's
#   `bun packages/envoy-client/bin/dispatch.ts results` reads. They are the only credentials.
#   git needs HTTPS push credentials for github.com.
#   Commands: git, gh, jq, bun and unzip.
#
# Each scenario:
#   1. makes a detached worktree of HEAD in a temporary directory and commits there, with no local
#      branch, as ci-results-probe;
#   2. makes the commit's .dispatch/spec hold the scenario's probe spec files from
#      scripts/e2e/ci-results-push/ alone, so the results are the probe's checks whatever spec
#      files main holds;
#   3. applies the scenario's change, commits, and pushes HEAD to
#      probe/ci-results-<UTC stamp>-<random> at https://github.com/cybermonklabs/legion.git,
#      whatever the checkout's origin names;
#   4. finds the push run of ci-results-push.yaml at the commit (every 5 s for at most 180 s) and
#      watches it to its end;
#   5. waits for Dispatch's read of that run and attempt (every 15 s for at most 600 s): Dispatch
#      reads a run on GitHub's workflow_run event, and its reconcile pass reads within about 5
#      minutes a run the event missed;
#   6. prints for each attempt `run <id> attempt <n> at <sha>: <conclusion>`, the read
#      (`read: recorded, <n> results` or `read: refused, <code>: <reason>`), the results at the
#      commit as a Markdown table (or `no result: ...`), the log check, and one `row: | ... |` line
#      for scripts/e2e/ci-results-push/RESULTS.md;
#   7. prints `FAIL: <what>` for each unmet expectation, then `scenario <name>: PASS` or `FAIL`.
#   On exit it deletes the probe branch it pushed, then the worktree and the temporary directory.
#   It reports each of these steps that fails, and the failure makes the exit status nonzero.
#   Where git could not remove the worktree, the temporary directory stays with the worktree in it.
#
# The log check reads each attempt the driver caused: its log, its log archive (unpacked and walked
# recursively) and its jobs. It counts the lines that hold CI_RESULTS_CONFIG, the name of the
# repository secret the old design read, a .ts.net name, or a key of `tailscale status`
# (CurrentTailnet, MagicDNSSuffix), and the steps named for tailscale or a tailnet. Any hit fails
# the scenario. A log with no line, an archive with no file or a jobs read with no job is UNKNOWN.
# The walk unpacks each zip nested in the archive, and one that does not unpack is UNKNOWN too.
#
# Scenarios. Spec files: go is probe-ci-results.yaml, models probe-models.yaml, fuzz
# probe-fuzz.yaml. Each scenario expects a recorded read and a clean log check unless it says
# otherwise:
#   leak-planted     The control, run first. go. The caller gets a second job whose step
#                    `tailnet (planted)` echoes CI_RESULTS_CONFIG=planted-<16 random hex>,
#                    https://example-tailnet.ts.net/ and a MagicDNSSuffix line. Expects the read
#                    refused CALLER_SHAPE_REFUSED, no result, and the log check to find each
#                    planted line in the log and in the archive and the step among the jobs' steps.
#   pass             go, no change. Expects the run to succeed and each go check to pass.
#   fail-one         go, fail-one.patch. Expects probe-ci-results-kind-string to fail and the other
#                    two to pass.
#   skip-one         go, skip-one.patch. Expects no row of probe-ci-results-kind-string and the
#                    other two to pass.
#   delete-one       go, delete-one.patch. As skip-one.
#   cancel           go, no change; cancels the run once it is in progress. Expects the run
#                    cancelled, a read of any outcome, and no result.
#   branch-workflow  go; the caller calls the branch's own ./.github/workflows/ci-results.yaml.
#                    Expects the read refused CALL_NOT_MAINS and no result.
#   caller-two-jobs  go; the caller gets a second job. Expects the read refused
#                    CALLER_SHAPE_REFUSED and no result.
#   debug-rerun      go, no change; reruns the run with debug logging once attempt 1 is read.
#                    Expects each go check to pass in attempt 1 and in attempt 2, attempt 1's rows
#                    kept, and attempt 2's log and archive to hold the runner's debug lines and its
#                    runner-diagnostic-logs.
#   model-fail       models; two pushes to one branch: no change, then the fault of model fixture
#                    that violates mutex, which tests/models/manifest.json names. Expects run 1 to
#                    succeed with probe-ci-results-fixture-mutex passing, and run 2 to fail with
#                    it failing.
#   deep-fail        models; the caller passes depth: deep, and the same fault. Expects the run to
#                    fail, the check to fail, and the log's copy of the step summary to name
#                    fixture / mutex as FAIL.
#   deep-pass        models and fuzz; the caller passes depth: deep, then an empty second commit.
#                    Expects both runs to succeed with both checks passing, run 1's summary to name
#                    no failure, and run 2's log to restore the fuzz corpus run 1 saved.
#   model-fail, deep-fail and deep-pass need job formal-models in main's copy of ci-results.yaml.
#
# Exit statuses:
#   0  The scenario met every expectation, and the cleanup succeeded.
#   1  An expectation failed, a required observation was UNKNOWN, or a command or cleanup failed.
#   2  Usage error or missing prerequisite.

set -euo pipefail
shopt -s inherit_errexit
USAGE_ERROR=0

readonly REPO="cybermonklabs/legion"
# Each probe push and its deletion go to this URL, never to the checkout's origin, so they reach the
# repository each gh read names.
readonly REPO_URL="https://github.com/${REPO}.git"
readonly WORKFLOW_FILE="ci-results-push.yaml"
SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd -- "$SCRIPT_DIR/../.." && pwd)
readonly SCRIPT_DIR REPO_ROOT
readonly PROBE_DIR="$SCRIPT_DIR/ci-results-push"
readonly DISPATCH_CLI="$REPO_ROOT/packages/envoy-client/bin/dispatch.ts"
readonly CALLER=".github/workflows/${WORKFLOW_FILE}"
# The caller's call of main's copy, under its job: the one line each caller variant is made around.
readonly MAINS_USES="uses: ${REPO}/.github/workflows/ci-results.yaml@main"
readonly MAINS_CALL="    ${MAINS_USES}"

# The checks of probe-ci-results.yaml, probe-models.yaml and probe-fuzz.yaml.
readonly GO_CHECKS=(probe-ci-results-git-kind probe-ci-results-file-kind probe-ci-results-kind-string)
readonly MUTEX_CHECK="probe-ci-results-fixture-mutex"
readonly FUZZ_CHECK="probe-ci-results-airlock-go-agrees"

# The forms the log check counts, each read under its grep flag: the name of the secret the old
# design read, a tailnet host name, and the keys of `tailscale status --json`.
readonly FORM_LABELS=(secret-name ts.net tailscale-status)
readonly FORM_FLAGS=(-F -Ei -E)
readonly FORM_PATTERNS=(CI_RESULTS_CONFIG '[A-Za-z0-9-]\.ts\.net' 'CurrentTailnet|MagicDNSSuffix')
readonly PLANTED_STEP="tailnet (planted)"

readonly SCENARIOS=(
  leak-planted
  pass
  fail-one
  skip-one
  delete-one
  cancel
  branch-workflow
  caller-two-jobs
  debug-rerun
  model-fail
  deep-fail
  deep-pass
)

usage_err() {
  USAGE_ERROR=1
  printf '%s\n' "$1" >&2
  exit 2
}

is_known_scenario() {
  local want=$1 s
  for s in "${SCENARIOS[@]}"; do
    if [ "$s" = "$want" ]; then
      return 0
    fi
  done
  return 1
}

# fail <what>: an unmet expectation, printed as a FAIL line before the scenario's verdict.
fail() {
  FAILS+=("$1")
  STATUS=1
}

# unknown <what>: an observation the scenario needs that could not be made.
unknown() {
  printf 'UNKNOWN: %s\n' "$1"
  STATUS=1
}

# finish: prints each FAIL line and the verdict, and exits with the scenario's status.
finish() {
  local line
  for line in "${FAILS[@]}"; do
    printf 'FAIL: %s\n' "$line"
  done
  if [ "$STATUS" -eq 0 ]; then
    printf 'scenario %s: PASS\n' "$SCENARIO"
  else
    printf 'scenario %s: FAIL\n' "$SCENARIO"
  fi
  exit "$STATUS"
}

# cell <text>: the text as one cell of a Markdown table row.
cell() {
  printf '%s' "${1//|/\\|}"
}

# edit_caller <file> <variant> [planted value]: rewrites the caller around its call of main's
# copy for variant branch-workflow, caller-two-jobs, leak-planted or deep. The driver edits the
# file rather than applying a patch, since the file's comments change on main.
edit_caller() {
  local file=$1 variant=$2 planted=${3:-} calls
  calls=$(grep -cxF -- "$MAINS_CALL" "$file" || true)
  if [ "$calls" != 1 ]; then
    usage_err "$CALLER holds ${calls:-no} lines that are exactly '${MAINS_USES}' indented by four spaces, and the driver makes each caller variant around one such line"
  fi
  local -a lines=()
  case "$variant" in
    branch-workflow)
      lines=("    uses: ./.github/workflows/ci-results.yaml")
      ;;
    deep)
      lines=("$MAINS_CALL" "    with:" "      depth: deep")
      ;;
    caller-two-jobs)
      lines=("$MAINS_CALL" "" "  second:" "    runs-on: ubuntu-24.04" "    steps:" "      - run: 'true'")
      ;;
    leak-planted)
      lines=(
        "$MAINS_CALL"
        ""
        "  leak-planted:"
        "    runs-on: ubuntu-24.04"
        "    steps:"
        "      - name: ${PLANTED_STEP}"
        "        run: |"
        "          echo 'CI_RESULTS_CONFIG=${planted}'"
        "          echo 'https://example-tailnet.ts.net/'"
        "          echo '{\"MagicDNSSuffix\":\"example-tailnet.ts.net\"}'"
      )
      ;;
  esac
  local line
  local -a edited=()
  while IFS= read -r line || [ -n "$line" ]; do
    if [ "$line" = "$MAINS_CALL" ]; then
      edited+=("${lines[@]}")
    else
      edited+=("$line")
    fi
  done < "$file"
  printf '%s\n' "${edited[@]}" > "$file"
}

# read_fault_patch: the patch of the fault of model fixture that violates mutex, as the probe
# commit's tests/models/manifest.json names it. Sets FAULT_PATCH.
read_fault_patch() {
  FAULT_PATCH=$(jq -r '[.models[]? | select(.id == "fixture") | .faults[]? | select(.violates == "mutex") | .patch][0] // empty' \
    "$PROBE_WT/tests/models/manifest.json" || true)
  if [ -z "$FAULT_PATCH" ]; then
    usage_err "tests/models/manifest.json names no fault of model fixture that violates mutex"
  fi
}

commit_and_push() {
  git -C "$PROBE_WT" add -A
  git -C "$PROBE_WT" -c user.name=ci-results-probe -c user.email=probe@example.invalid \
    commit --quiet --allow-empty -m "$1"
  PROBE_SHA=$(git -C "$PROBE_WT" rev-parse HEAD)
  git -C "$PROBE_WT" push --quiet "$REPO_URL" "HEAD:refs/heads/${PROBE_BRANCH}"
  BRANCH_PUSHED=1
}

# find_run: the push run of ci-results-push.yaml at PROBE_SHA. Sets RUN_ID, or ends the scenario.
find_run() {
  local deadline=$((SECONDS + 180)) json
  while :; do
    json=$(gh run list --repo "$REPO" --workflow "$WORKFLOW_FILE" --commit "$PROBE_SHA" --event push --json databaseId || true)
    RUN_ID=$(jq -r '.[0].databaseId // empty' <<<"$json" 2>/dev/null || true)
    if [ -n "$RUN_ID" ]; then
      return 0
    fi
    if [ "$SECONDS" -ge "$deadline" ]; then
      break
    fi
    sleep 5
  done
  unknown "no run of ${WORKFLOW_FILE} started for ${PROBE_SHA}"
  finish
}

# find_attempt <n>: waits as find_run does until GitHub names attempt <n> of RUN_ID, so the watch
# after a rerun does not end at once on the attempt before it.
find_attempt() {
  local want=$1 deadline=$((SECONDS + 180)) attempt
  while :; do
    attempt=$(gh run view "$RUN_ID" --repo "$REPO" --json attempt --jq .attempt || true)
    if [[ $attempt =~ ^[0-9]+$ ]] && [ "$attempt" -ge "$want" ]; then
      return 0
    fi
    if [ "$SECONDS" -ge "$deadline" ]; then
      break
    fi
    sleep 5
  done
  unknown "no attempt ${want} of run ${RUN_ID} started"
  finish
}

# Runner queues can exceed the run-discovery window. Wait for the run to start or finish instead
# of letting queue time consume the opportunity to cancel it.
cancel_when_in_progress() {
  local status
  while :; do
    status=$(gh run view "$RUN_ID" --repo "$REPO" --json status --jq .status || true)
    case "$status" in
      in_progress)
        gh run cancel "$RUN_ID" --repo "$REPO" >&2 || true
        return 0
        ;;
      completed)
        return 0
        ;;
    esac
    sleep 15
  done
}

# watch_run: watches attempt ATTEMPT of RUN_ID to its end. Sets CONCLUSION.
watch_run() {
  local watched=0
  gh run watch "$RUN_ID" --repo "$REPO" --interval 15 --exit-status >&2 || watched=$?
  CONCLUSION=$(gh run view "$RUN_ID" --repo "$REPO" --attempt "$ATTEMPT" --json conclusion --jq .conclusion || true)
  if [ -z "$CONCLUSION" ]; then
    CONCLUSION="unknown (gh run watch exited ${watched})"
  fi
}

run_dispatch_cli() {
  bun "$DISPATCH_CLI" "$@"
}

# wait_for_read: Dispatch's read of attempt ATTEMPT of RUN_ID at PROBE_SHA. Sets READ_JSON to the
# read, or to nothing with READ_UNKNOWN saying why.
wait_for_read() {
  local deadline=$((SECONDS + 600)) out
  READ_JSON=""
  READ_UNKNOWN="Dispatch recorded no read of run ${RUN_ID} attempt ${ATTEMPT}"
  while :; do
    if ! out=$(run_dispatch_cli results --project "$PROJECT" --commit "$PROBE_SHA" --reads --json); then
      READ_UNKNOWN="the checkout's dispatch results --reads failed for ${PROBE_SHA}"
      return 0
    fi
    # A Dispatch that answers no reads makes the command print a sentence and no JSON.
    if ! jq -e 'type == "array"' >/dev/null 2>&1 <<<"$out"; then
      READ_UNKNOWN="the checkout's dispatch results --reads printed no JSON: ${out%%$'\n'*}"
      return 0
    fi
    READ_JSON=$(jq -c --arg run "$RUN_ID" --argjson attempt "$ATTEMPT" \
      '[.[] | select(.run_id == $run and .attempt == $attempt)][0] // empty' <<<"$out")
    if [ -n "$READ_JSON" ] || [ "$SECONDS" -ge "$deadline" ]; then
      return 0
    fi
    sleep 15
  done
}

# count_matches <grep flag> <pattern> <file>...: prints how many lines of the files match <pattern>,
# read under the grep flag: -F a fixed string, -E a pattern, -Ei a pattern in either case.
count_matches() {
  local flag=$1 pattern=$2
  shift 2
  { grep "$flag" -ch -- "$pattern" "$@" 2>/dev/null || true; } | awk '{s+=$1} END{print s+0}'
}

# unpack_archive <zip> <dir>: unzips <zip> into <dir>, then unpacks each zip found under <dir> into
# a directory beside it and deletes it, until none is left, so the walk reads only text files.
# NESTED_UNREAD records the path under <dir> of a nested zip that did not unpack.
unpack_archive() {
  local zip=$1 dir=$2 nested
  if [ -s "$zip" ]; then
    unzip -q "$zip" -d "$dir" || true
  fi
  while :; do
    nested=$(find "$dir" -type f -name '*.zip' -print -quit)
    if [ -z "$nested" ]; then
      return 0
    fi
    if ! unzip -q "$nested" -d "${nested%.zip}"; then
      NESTED_UNREAD=${nested#"$dir"/}
      return 0
    fi
    rm -f -- "$nested"
  done
}

# log_check <mode> [planted value]: writes the log, the log archive and the jobs of attempt
# ATTEMPT of RUN_ID into a fresh directory and checks them. mode is normal, control (the planted
# lines and step must be found) or debug (the runner's debug output must be there too). Sets
# LOG_CHECK, the text of the `log check:` line, LOG_VERDICT (pass, fail or unknown), LOG_FILE and
# LOG_TEXT, the log's lines with the job, step and timestamp before each cut.
log_check() {
  local mode=$1 planted=${2:-} dir
  dir=$(mktemp -d "$WORK_DIR/log-${RUN_ID}-${ATTEMPT}.XXXXXX")
  LOG_FILE="$dir/run.log"
  LOG_TEXT="$dir/run.txt"
  NESTED_UNREAD=""
  local archive="$dir/archive" jobs="$dir/jobs.json"
  mkdir "$archive"
  gh run view "$RUN_ID" --repo "$REPO" --attempt "$ATTEMPT" --log > "$LOG_FILE" || true
  gh api "repos/${REPO}/actions/runs/${RUN_ID}/attempts/${ATTEMPT}/logs" > "$dir/logs.zip" || true
  unpack_archive "$dir/logs.zip" "$archive"
  gh api "repos/${REPO}/actions/runs/${RUN_ID}/attempts/${ATTEMPT}/jobs?per_page=100" --paginate > "$jobs" || true
  # An attempt's archive can leave out runner-diagnostic-logs, which the run's archive, that of
  # its newest attempt, holds.
  if [ "$mode" = debug ] && [ -z "$(find "$archive" -type d -name runner-diagnostic-logs)" ]; then
    rm -rf -- "$archive"
    mkdir "$archive"
    gh api "repos/${REPO}/actions/runs/${RUN_ID}/logs" > "$dir/newest.zip" || true
    unpack_archive "$dir/newest.zip" "$archive"
  fi
  cut -s -f3- -- "$LOG_FILE" | sed -E 's/^[^ ]* //' > "$LOG_TEXT"

  LOG_VERDICT=unknown
  if [ -n "$NESTED_UNREAD" ]; then
    LOG_CHECK="UNKNOWN: the archive of run ${RUN_ID} attempt ${ATTEMPT} holds a nested archive ${NESTED_UNREAD} that could not be unpacked"
    return 0
  fi
  local lines steps job_count
  local -a files=()
  lines=$(wc -l < "$LOG_FILE")
  mapfile -t files < <(find "$archive" -type f | LC_ALL=C sort)
  job_count=$(jq -s '[.[].jobs[]?] | length' "$jobs" 2>/dev/null || echo 0)
  if [ "$lines" -eq 0 ]; then
    LOG_CHECK="UNKNOWN: the log of run ${RUN_ID} attempt ${ATTEMPT} holds no line"
    return 0
  fi
  if [ "${#files[@]}" -eq 0 ]; then
    LOG_CHECK="UNKNOWN: the archive of run ${RUN_ID} attempt ${ATTEMPT} holds no file"
    return 0
  fi
  if [ "$job_count" -eq 0 ]; then
    LOG_CHECK="UNKNOWN: GitHub lists no job of run ${RUN_ID} attempt ${ATTEMPT}"
    return 0
  fi

  if [ "$mode" = debug ]; then
    if ! grep -Eq 'Set output count = [0-9]+$' "$LOG_FILE" || ! grep -Eqs 'Set output count = [0-9]+$' "${files[@]}"; then
      LOG_CHECK="UNKNOWN: attempt ${ATTEMPT} holds no debug line"
      return 0
    fi
    local -a diag_dirs=() diag_files=()
    mapfile -t diag_dirs < <(find "$archive" -type d -name runner-diagnostic-logs)
    if [ "${#diag_dirs[@]}" -eq 0 ]; then
      LOG_CHECK="UNKNOWN: attempt ${ATTEMPT} holds no runner-diagnostic-logs"
      return 0
    fi
    mapfile -t diag_files < <(find "${diag_dirs[@]}" -type f)
    if [ "${#diag_files[@]}" -eq 0 ] || ! grep -Fqs 'Job message:' "${diag_files[@]}"; then
      LOG_CHECK="UNKNOWN: the walk read no runner-diagnostic-logs file"
      return 0
    fi
  fi

  local i
  if [ "$mode" = control ]; then
    # The first planted form is the planted line itself, so a hit is this run's.
    local in_log=0 in_archive=0 step=0 pattern
    for i in "${!FORM_PATTERNS[@]}"; do
      pattern=${FORM_PATTERNS[i]}
      if [ "$i" -eq 0 ]; then
        pattern="CI_RESULTS_CONFIG=${planted}"
      fi
      if [ "$(count_matches "${FORM_FLAGS[i]}" "$pattern" "$LOG_FILE")" -gt 0 ]; then
        in_log=$((in_log + 1))
      fi
      if [ "$(count_matches "${FORM_FLAGS[i]}" "$pattern" "${files[@]}")" -gt 0 ]; then
        in_archive=$((in_archive + 1))
      fi
    done
    if [ "$(jq -s --arg name "$PLANTED_STEP" 'any(.[].jobs[]?.steps[]?; .name == $name)' "$jobs")" = true ]; then
      step=1
    fi
    LOG_CHECK="control: ${in_log} of 3 planted hits in the log, ${in_archive} of 3 in its archive, ${step} of 1 planted step among its jobs' steps"
    LOG_VERDICT=fail
    if [ "$in_log" -eq 3 ] && [ "$in_archive" -eq 3 ] && [ "$step" -eq 1 ]; then
      LOG_VERDICT=pass
    fi
    return 0
  fi

  local hits=0 count
  local -a labels=()
  for i in "${!FORM_PATTERNS[@]}"; do
    count=$(count_matches "${FORM_FLAGS[i]}" "${FORM_PATTERNS[i]}" "$LOG_FILE" "${files[@]}")
    if [ "$count" -gt 0 ]; then
      hits=$((hits + count))
      labels+=("${FORM_LABELS[i]}")
    fi
  done
  count=$(jq -s '[.[].jobs[]?.steps[]? | select(.name | test("tailscale|tailnet"; "i"))] | length' "$jobs")
  if [ "$count" -gt 0 ]; then
    hits=$((hits + count))
    labels+=(tailnet-step)
  fi
  if [ "$hits" -gt 0 ]; then
    local joined
    joined=$(printf '%s, ' "${labels[@]}")
    LOG_CHECK="${hits} hits: ${joined%, }"
    LOG_VERDICT=fail
    return 0
  fi
  steps=$(jq -s '[.[].jobs[]?.steps[]?] | length' "$jobs")
  LOG_CHECK="0 hits in ${lines} lines of the log, ${#files[@]} files of its archive and ${steps} steps of its jobs"
  LOG_VERDICT=pass
}

# read_text: Dispatch's read as one line: `recorded, <n> results` or `refused, <code>: <reason>`.
read_text() {
  if [ "$(jq -r .outcome <<<"$READ_JSON")" = refused ]; then
    jq -r '"refused, \(.reason_code): \((.reason // "") | gsub("\r\n|\n|\r"; " "))"' <<<"$READ_JSON"
  else
    jq -r '"\(.outcome), \(.results) results"' <<<"$READ_JSON"
  fi
}

# observe <attempt> <log mode> [planted value]: watches attempt <attempt> of RUN_ID at PROBE_SHA to
# its end, waits for Dispatch's read of it, and prints the run, the read, the results at the
# commit, the log check and the row. Sets ATTEMPT, CONCLUSION, READ_JSON, RESULTS_JSON (empty when
# unread), LOG_FILE and LOG_TEXT for the expectations.
observe() {
  ATTEMPT=$1
  local mode=$2 planted=${3:-} out read_cell results_cell
  watch_run
  wait_for_read
  printf 'run %s attempt %s at %s: %s\n' "$RUN_ID" "$ATTEMPT" "$PROBE_SHA" "$CONCLUSION"
  if [ -n "$READ_JSON" ]; then
    printf 'read: %s\n' "$(read_text)"
    read_cell=$(jq -r 'if .outcome == "refused" then "refused, \(.reason_code)" else "\(.outcome), \(.results) results" end' <<<"$READ_JSON")
  else
    unknown "$READ_UNKNOWN"
    read_cell=UNKNOWN
  fi

  RESULTS_JSON=""
  if out=$(run_dispatch_cli results --project "$PROJECT" --commit "$PROBE_SHA" --json) &&
     jq -e 'type == "array"' >/dev/null 2>&1 <<<"$out"; then
    RESULTS_JSON=$out
  fi
  if [ -z "$RESULTS_JSON" ]; then
    unknown "Dispatch's results at ${PROBE_SHA} could not be read"
    results_cell=UNKNOWN
  else
    if [ "$(jq length <<<"$RESULTS_JSON")" -eq 0 ]; then
      printf 'no result: Dispatch holds no result at %s\n' "$PROBE_SHA"
    else
      printf '| check | verdict | job | leg | run | attempt |\n'
      printf '| --- | --- | --- | --- | --- | --- |\n'
      jq -r 'def cell: tostring | gsub("\\|"; "\\|");
        .[].attestation.predicate
        | "| \(.check | cell) | \(.verdict | cell) | \(.job | cell) | \(.leg // "" | cell) | \(.run.run_id | cell) | \(.run.attempt | cell) |"' <<<"$RESULTS_JSON"
    fi
    results_cell=$(jq -r --arg run "$RUN_ID" --argjson attempt "$ATTEMPT" \
      '[.[].attestation.predicate | select(.run.run_id == $run and .run.attempt == $attempt) | "\(.check) \(.verdict)"] | join(", ")' <<<"$RESULTS_JSON")
    results_cell=${results_cell:-none}
  fi

  log_check "$mode" "$planted"
  printf 'log check: %s\n' "$LOG_CHECK"
  case "$LOG_VERDICT" in
    fail) fail "run ${RUN_ID} attempt ${ATTEMPT}: log check: ${LOG_CHECK}" ;;
    unknown) STATUS=1 ;;
  esac
  printf 'row: | %s | %s | %s | %s | %s | %s | %s |\n' "$(cell "$SCENARIO")" "$RUN_ID" "$ATTEMPT" \
    "$(cell "$CONCLUSION")" "$(cell "$read_cell")" "$(cell "$results_cell")" "$(cell "$LOG_CHECK")"
}

expect_conclusion() {
  if [ "$CONCLUSION" != "$1" ]; then
    fail "run ${RUN_ID} attempt ${ATTEMPT} concluded ${CONCLUSION}, want $1"
  fi
}

# expect_read recorded | refused <code>: a read with another outcome or code is a FAIL that names
# what Dispatch recorded. An unread one is UNKNOWN already.
expect_read() {
  local want=$1 code=${2:-} outcome
  if [ -z "$READ_JSON" ]; then
    return 0
  fi
  outcome=$(jq -r .outcome <<<"$READ_JSON")
  if [ "$outcome" = "$want" ] && { [ "$want" != refused ] || [ "$(jq -r .reason_code <<<"$READ_JSON")" = "$code" ]; }; then
    return 0
  fi
  fail "run ${RUN_ID} attempt ${ATTEMPT}: Dispatch recorded the read $(read_text), want ${want}${code:+ $code}"
}

# expect_row <check> <verdict> [<attempt>]: a result of the check with the verdict from RUN_ID's
# attempt (ATTEMPT when none is given).
expect_row() {
  local attempt=${3:-$ATTEMPT} rows
  if [ -z "$RESULTS_JSON" ]; then
    return 0
  fi
  rows=$(jq --arg check "$1" --arg verdict "$2" --arg run "$RUN_ID" --argjson attempt "$attempt" \
    '[.[].attestation.predicate | select(.check == $check and .verdict == $verdict and .run.run_id == $run and .run.attempt == $attempt)] | length' <<<"$RESULTS_JSON")
  if [ "$rows" -eq 0 ]; then
    fail "run ${RUN_ID} attempt ${attempt}: no $2 result of $1 at ${PROBE_SHA}"
  fi
}

expect_no_row() {
  local rows
  if [ -z "$RESULTS_JSON" ]; then
    return 0
  fi
  rows=$(jq --arg check "$1" '[.[] | select(.attestation.predicate.check == $check)] | length' <<<"$RESULTS_JSON")
  if [ "$rows" -ne 0 ]; then
    fail "${rows} results of $1 at ${PROBE_SHA}, want none"
  fi
}

expect_no_result() {
  local rows
  if [ -z "$RESULTS_JSON" ]; then
    return 0
  fi
  rows=$(jq length <<<"$RESULTS_JSON")
  if [ "$rows" -ne 0 ]; then
    fail "${rows} results at ${PROBE_SHA}, want none"
  fi
}

expect_summary_fail() {
  if grep -Eq '^- `fixture` / `mutex` \([^)]*\): \*\*FAIL\*\*' "$LOG_TEXT"; then
    printf 'step summary: names fixture / mutex as FAIL\n'
  else
    unknown "the log of run ${RUN_ID} holds no summary line of fixture / mutex as FAIL"
  fi
}

expect_summary_pass() {
  if grep -Fq '**FAIL**' "$LOG_FILE"; then
    fail "run ${RUN_ID} attempt ${ATTEMPT}: the log's copy of the step summary names a failure"
  elif grep -Fxq 'All selected checks passed.' "$LOG_TEXT"; then
    printf 'step summary: names no failure\n'
  else
    unknown "the log of run ${RUN_ID} holds no line 'All selected checks passed.'"
  fi
}

# expect_corpus_restore <run> <attempt>: the log of RUN_ID restores the fuzz corpus that attempt
# <attempt> of run <run> saved, and the `Cache Size:` line nearest before the restore names its size.
expect_corpus_restore() {
  local restored_re="Cache restored from key: (models-fuzz-corpus-.+-$1-$2)$"
  local size_re='^Cache Size: ~[0-9]+ MB \(([0-9]+) B\)$'
  local line bytes=""
  while IFS= read -r line; do
    if [[ $line =~ $size_re ]]; then
      bytes=${BASH_REMATCH[1]}
    elif [[ $line =~ $restored_re ]] && [ -n "$bytes" ]; then
      printf 'deep-pass corpus restore: %s, %s bytes\n' "${BASH_REMATCH[1]}" "$bytes"
      return 0
    fi
  done < <(grep -E '^Cache Size: |Cache restored from key: ' "$LOG_TEXT")
  unknown "run ${RUN_ID}'s log names no restore of the corpus run $1 saved"
}

# cleanup: preserve explicit usage errors, normalize operational failures to 1, and report cleanup
# failures. A worktree that git cannot remove keeps its temporary directory for recovery.
# shellcheck disable=SC2329 # invoked via trap cleanup EXIT
cleanup() {
  local status=$? failed=0
  case "$status:${USAGE_ERROR:-0}" in
    0:* | 1:* | 2:1) ;;
    *)
      printf 'operational failure: %s exited %s, so the driver exits 1\n' "$BASH_COMMAND" "$status" >&2
      status=1
      ;;
  esac
  if [ "${BRANCH_PUSHED:-0}" = 1 ] &&
    ! git -C "$REPO_ROOT" push --quiet "$REPO_URL" --delete "refs/heads/${PROBE_BRANCH}"; then
    printf 'cleanup: could not delete branch %s of %s\n' "$PROBE_BRANCH" "$REPO_URL" >&2
    failed=1
  fi
  # A worktree git could not remove is still registered, so its directory and the temporary
  # directory around it stay for the operator.
  if [ -n "${PROBE_WT:-}" ] && [ -d "$PROBE_WT" ] &&
    ! git -C "$REPO_ROOT" worktree remove --force "$PROBE_WT"; then
    printf 'cleanup: could not remove worktree %s, so %s stays\n' "$PROBE_WT" "$WORK_DIR" >&2
    failed=1
  elif [ -n "${WORK_DIR:-}" ] && [ -d "$WORK_DIR" ] && ! rm -rf -- "$WORK_DIR"; then
    printf 'cleanup: could not remove %s\n' "$WORK_DIR" >&2
    failed=1
  fi
  if [ "$failed" = 1 ] && [ "$status" = 0 ]; then
    status=1
  fi
  exit "$status"
}

# --- Arguments ---

PROJECT=""
POSITIONAL=()

while [ "$#" -gt 0 ]; do
  case "$1" in
    --project)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then
        usage_err "--project requires a Dispatch project key"
      fi
      PROJECT=$2
      shift 2
      ;;
    -h | --help)
      awk 'NR > 1 && !/^#/ { exit } NR > 1 { sub(/^# ?/, ""); print }' "${BASH_SOURCE[0]}"
      exit 0
      ;;
    --)
      shift
      POSITIONAL+=("$@")
      break
      ;;
    -*)
      usage_err "unknown option: $1"
      ;;
    *)
      POSITIONAL+=("$1")
      shift
      ;;
  esac
done

if [ -z "$PROJECT" ]; then
  usage_err "missing --project <KEY>: usage: ci-results-push.sh --project <KEY> <scenario>"
fi
if [ "${#POSITIONAL[@]}" -ne 1 ]; then
  usage_err "usage: ci-results-push.sh --project <KEY> <scenario>"
fi
SCENARIO=${POSITIONAL[0]}
if ! is_known_scenario "$SCENARIO"; then
  usage_err "unknown scenario: $SCENARIO (one of: ${SCENARIOS[*]})"
fi
for cmd in git gh jq bun unzip; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    usage_err "missing required command: $cmd"
  fi
done

case "$SCENARIO" in
  model-fail | deep-fail) SPEC_FILES=(probe-models.yaml) ;;
  deep-pass) SPEC_FILES=(probe-models.yaml probe-fuzz.yaml) ;;
  *) SPEC_FILES=(probe-ci-results.yaml) ;;
esac

# --- The probe ---

STATUS=0
FAILS=()
BRANCH_PUSHED=0
WORK_DIR=$(mktemp -d "${TMPDIR:-/tmp}/ci-results-push.XXXXXX")
PROBE_WT="$WORK_DIR/wt"
PROBE_BRANCH="probe/ci-results-$(date -u +%Y%m%dT%H%M%SZ)-${RANDOM}"
trap cleanup EXIT

git -C "$REPO_ROOT" worktree add --quiet --detach "$PROBE_WT" HEAD
rm -rf -- "$PROBE_WT/.dispatch/spec"
mkdir -p "$PROBE_WT/.dispatch/spec"
for file in "${SPEC_FILES[@]}"; do
  cp -- "$PROBE_DIR/$file" "$PROBE_WT/.dispatch/spec/$file"
done

PLANTED=""
case "$SCENARIO" in
  leak-planted)
    PLANTED="planted-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
    edit_caller "$PROBE_WT/$CALLER" leak-planted "$PLANTED"
    ;;
  fail-one | skip-one | delete-one)
    git -C "$PROBE_WT" apply "$PROBE_DIR/$SCENARIO.patch"
    ;;
  branch-workflow | caller-two-jobs)
    edit_caller "$PROBE_WT/$CALLER" "$SCENARIO"
    ;;
  model-fail)
    read_fault_patch
    ;;
  deep-fail)
    read_fault_patch
    edit_caller "$PROBE_WT/$CALLER" deep
    git -C "$PROBE_WT" apply "$FAULT_PATCH"
    ;;
  deep-pass)
    edit_caller "$PROBE_WT/$CALLER" deep
    ;;
esac

commit_and_push "probe(ci-results): ${SCENARIO}"
find_run
if [ "$SCENARIO" = cancel ]; then
  cancel_when_in_progress
fi

case "$SCENARIO" in
  leak-planted)
    observe 1 control "$PLANTED"
    expect_read refused CALLER_SHAPE_REFUSED
    expect_no_result
    ;;
  pass)
    observe 1 normal
    expect_conclusion success
    expect_read recorded
    for check in "${GO_CHECKS[@]}"; do
      expect_row "$check" pass
    done
    ;;
  fail-one)
    observe 1 normal
    expect_read recorded
    expect_row probe-ci-results-kind-string fail
    expect_row probe-ci-results-git-kind pass
    expect_row probe-ci-results-file-kind pass
    ;;
  skip-one | delete-one)
    observe 1 normal
    expect_read recorded
    expect_no_row probe-ci-results-kind-string
    expect_row probe-ci-results-git-kind pass
    expect_row probe-ci-results-file-kind pass
    ;;
  cancel)
    observe 1 normal
    expect_conclusion cancelled
    expect_no_result
    ;;
  branch-workflow)
    observe 1 normal
    expect_read refused CALL_NOT_MAINS
    expect_no_result
    ;;
  caller-two-jobs)
    observe 1 normal
    expect_read refused CALLER_SHAPE_REFUSED
    expect_no_result
    ;;
  debug-rerun)
    observe 1 normal
    expect_read recorded
    for check in "${GO_CHECKS[@]}"; do
      expect_row "$check" pass
    done
    if [ -z "$READ_JSON" ]; then
      finish
    fi
    gh run rerun "$RUN_ID" --repo "$REPO" --debug
    find_attempt 2
    observe 2 debug
    expect_read recorded
    for check in "${GO_CHECKS[@]}"; do
      expect_row "$check" pass
      expect_row "$check" pass 1
    done
    ;;
  model-fail)
    observe 1 normal
    expect_conclusion success
    expect_read recorded
    expect_row "$MUTEX_CHECK" pass
    if [ -z "$READ_JSON" ]; then
      finish
    fi
    git -C "$PROBE_WT" apply "$FAULT_PATCH"
    commit_and_push "probe(ci-results): model-fail, the fault of fixture that violates mutex"
    find_run
    observe 1 normal
    expect_conclusion failure
    expect_read recorded
    expect_row "$MUTEX_CHECK" fail
    ;;
  deep-fail)
    observe 1 normal
    expect_summary_fail
    expect_conclusion failure
    expect_read recorded
    expect_row "$MUTEX_CHECK" fail
    ;;
  deep-pass)
    observe 1 normal
    expect_summary_pass
    expect_conclusion success
    expect_read recorded
    expect_row "$MUTEX_CHECK" pass
    expect_row "$FUZZ_CHECK" pass
    if [ -z "$READ_JSON" ]; then
      finish
    fi
    saved_by=$RUN_ID
    commit_and_push "probe(ci-results): deep-pass, the corpus restore"
    find_run
    observe 1 normal
    expect_corpus_restore "$saved_by" 1
    expect_conclusion success
    expect_read recorded
    expect_row "$MUTEX_CHECK" pass
    expect_row "$FUZZ_CHECK" pass
    ;;
esac

finish
