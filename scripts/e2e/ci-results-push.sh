#!/usr/bin/env bash
# Live driver for `.github/workflows/ci-results.yaml`: pushes a temporary two-segment probe branch
# (`probe/ci-results-<UTC stamp>-<random>`) to cybermonklabs/legion, waits for the workflow run,
# reads back the results stored in Dispatch under the operator's own session, checks both the run's
# log and its log archive for any private form of CI_RESULTS_CONFIG or tailnet leak, prints a
# Markdown table row per stored result (and `UNKNOWN` when none), prints the broker proxy line when
# `--broker-logs` is given, and deletes the temporary branch on exit.
#
# Usage:
#   scripts/e2e/ci-results-push.sh --config <file> [--probe-issue <KEY>] [--broker-logs '<cmd>'] <scenario>
#   scripts/e2e/ci-results-push.sh --config <file> --log-check-only [--planted <value>] [--debug-attempt <n>] [--run-id <id>] [--attempt <n>] <log-file> <archive-dir>
#
# Required operator inputs:
#   --config <file>         Path OUTSIDE this checkout holding the nine-member CI_RESULTS_CONFIG
#                           JSON object checked by `.github/scripts/ci-results-private-forms.sh --check`.
#   --probe-issue <KEY>     Required for `issue-route`: issue key `<project>-<digits>` whose
#                           Verification document is `scripts/e2e/ci-results-push/issue-route-verification.md`.
#   --broker-logs '<cmd>'   Optional shell command printing the broker's log lines of the last hour
#                           on stdout. Without it, every run prints
#                           `proxy line: UNKNOWN: the broker's log could not be read (no --broker-logs command was given)`.
#   Operator's own `gh` authentication (push + Actions read/rerun/cancel) and Dispatch session
#   credential (for `bun packages/envoy-client/bin/dispatch.ts results ...`).
#
# Scenarios:
#   leak-planted     Control (run first): plants a random value, an example-tailnet.ts.net URL, and
#                    a MagicDNSSuffix line after `mask`; requires 3 of 3 hits in both log and archive.
#   pass             Adds `claim-type` step printing `check_run_id claim type: <type>`.
#   bypass           Adds a `continue-on-error: true` step attempting to bypass the airlock proxy
#                    with `NO_PROXY='*' no_proxy='*'`; prints `bypass: refused (<conclusion>)`.
#   fail-one         Plants a failure in `TestKindString` (`probe-ci-results-kind-string`).
#   skip-one         Plants a skip in `TestKindString` (`probe-ci-results-kind-string`).
#   delete-one       Deletes `TestKindString` (`probe-ci-results-kind-string`).
#   two-legs-b-fails Adds `strategy.matrix.leg: [a, b]` to `go-checks`, names its artifact per leg,
#                    and plants a first-attempt failure on leg `b`.
#   rerun-failed     Runs `two-legs-b-fails`, then `gh run rerun <id> --failed` and checks attempt 2.
#   cancel           Pushes a probe branch and cancels the run once in progress.
#   other-commit     Adds a step posting a result for `HEAD~1`; expects 403 `COMMIT_NOT_THE_RUNS`.
#   issue-route      Adds a step posting a result on `--probe-issue` for `probe-issue-route` and
#                    verifies the stored in-toto statement.
#   secret-unset     Points `secrets` and `mask` at `${{ secrets.CI_RESULTS_PROBE_UNSET }}`.
#   debug-rerun      Pushes `pass`, waits, runs `gh run rerun <id> --debug`, waits for attempt 2,
#                    and requires masked debug outputs and `runner-diagnostic-logs` with `Job message:`.
#   model-fail       Plants a fault in `tests/models/fixture/fixture.qnt` violating `mutex`.
#   deep-fail        Forces `formal-models` onto its schedule (deep) path on push with the fixture fault.
#   deep-pass        Forces `formal-models` onto its schedule (deep) path on push with no fault,
#                    then pushes a second commit on the same branch to verify Go fuzz corpus restore.
#
# Exit statuses:
#   0  Scenario passed (including clean log check, or 3/3 control for `leak-planted`).
#   1  Scenario or log check failed, or required observation was UNKNOWN.
#   2  Usage error, refused config, invalid flag, or missing prerequisite (e.g. absent tests/models/manifest.json).

set -euo pipefail
shopt -s inherit_errexit

readonly REPO="cybermonklabs/legion"
readonly WORKFLOW_FILE="ci-results.yaml"
SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd -- "$SCRIPT_DIR/../.." && pwd)
readonly SCRIPT_DIR REPO_ROOT
readonly PROBE_DIR="$SCRIPT_DIR/ci-results-push"
readonly FORMS_SCRIPT="$REPO_ROOT/.github/scripts/ci-results-private-forms.sh"
readonly DISPATCH_CLI="$REPO_ROOT/packages/envoy-client/bin/dispatch.ts"

# The three checks of `.dispatch/spec/probe-ci-results.yaml`, and the check of selector
# `fixture mutex` in `.dispatch/spec/models.yaml`.
readonly PROBE_CHECKS=(probe-ci-results-git-kind probe-ci-results-file-kind probe-ci-results-kind-string)
readonly MODEL_CHECK="fixture-exclusive-ownership"

# The tailnet forms that no log but the control's may hold: a .ts.net name, read in either case,
# and a key of `tailscale status`.
readonly TS_NET='[A-Za-z0-9-]\.ts\.net'
readonly TAILSCALE_STATUS='CurrentTailnet|MagicDNSSuffix'

readonly KNOWN_SCENARIOS=(
  leak-planted
  pass
  bypass
  fail-one
  skip-one
  delete-one
  two-legs-b-fails
  rerun-failed
  cancel
  other-commit
  issue-route
  secret-unset
  debug-rerun
  model-fail
  deep-fail
  deep-pass
)

usage_err() {
  printf '%s\n' "$1" >&2
  exit 2
}

is_known_scenario() {
  local want=$1 s
  for s in "${KNOWN_SCENARIOS[@]}"; do
    if [ "$s" = "$want" ]; then
      return 0
    fi
  done
  return 1
}

# Resolves a path to its physical absolute path without printing any secret contents.
canonical_path() {
  realpath -e -- "$1"
}

# Loads and validates --config before anything else runs: the forms script's --outputs makes the
# check of --check, then prints `<member>=<value>` for each member. Populates CFG_TEXT (raw JSON
# string), CONFIG_MEMBERS, CFG_PROJECT, CFG_DISPATCH_URL and CFG_BROKER_URL for internal use only.
# Never prints any config value.
load_config() {
  local path=$1
  if [ -z "$path" ]; then
    usage_err "missing required --config <file> outside the checkout"
  fi
  if [ ! -f "$path" ] || [ ! -r "$path" ]; then
    usage_err "config file does not exist or is not readable: $path"
  fi
  local real_cfg real_root
  real_cfg=$(canonical_path "$path")
  real_root=$(canonical_path "$REPO_ROOT")
  case "$real_cfg" in
    "$real_root" | "$real_root"/*)
      usage_err "config file must lie outside the checkout"
      ;;
  esac

  CFG_TEXT=$(cat -- "$real_cfg")
  local outputs=""
  if ! outputs=$(CI_RESULTS_CONFIG="$CFG_TEXT" "$FORMS_SCRIPT" --outputs); then
    printf '%s\n' "$outputs" >&2
    exit 2
  fi

  CONFIG_MEMBERS=()
  local line key val
  while IFS= read -r line; do
    key=${line%%=*}
    val=${line#*=}
    CONFIG_MEMBERS+=("$key")
    case "$key" in
      project) CFG_PROJECT=$val ;;
      dispatch_url) CFG_DISPATCH_URL=$val ;;
      broker_url) CFG_BROKER_URL=$val ;;
    esac
  done <<<"$outputs"
}

# count_matches <grep flag> <pattern> <file>...: prints how many lines of the files match <pattern>,
# read under the grep flag: -F a fixed string, -E a pattern, -Ei a pattern in either case.
count_matches() {
  local flag=$1 pattern=$2
  shift 2
  { grep "$flag" -ch -- "$pattern" "$@" 2>/dev/null || true; } | awk '{s+=$1} END{print s+0}'
}

# check_log_and_archive <log_file> <archive_dir> <run_id> <attempt> <mode> [planted_value]
#   mode: normal | control | debug
# Prints one `log check: ...` line on stdout.
# Returns 0 on pass, 1 on failure/UNKNOWN/leak.
check_log_and_archive() {
  local log_file=$1
  local archive_dir=$2
  local run_id=$3
  local attempt=$4
  local mode=$5
  local planted=${6:-}

  if [ ! -f "$log_file" ]; then
    printf '%s\n' "log check: UNKNOWN: the log of run ${run_id} attempt ${attempt} holds no line"
    return 1
  fi
  local log_lines
  log_lines=$(wc -l < "$log_file" | tr -d '[:space:]')
  if [ "$log_lines" -eq 0 ]; then
    printf '%s\n' "log check: UNKNOWN: the log of run ${run_id} attempt ${attempt} holds no line"
    return 1
  fi

  local -a archive_files=()
  if [ -d "$archive_dir" ]; then
    mapfile -t archive_files < <(find "$archive_dir" -type f | LC_ALL=C sort)
  fi
  local file_count=${#archive_files[@]}
  if [ "$file_count" -eq 0 ]; then
    printf '%s\n' "log check: UNKNOWN: the archive of run ${run_id} attempt ${attempt} holds no file"
    return 1
  fi

  # For debug-rerun attempt 2, require runner debug output lines and runner-diagnostic-logs.
  if [ "$mode" = "debug" ]; then
    local member
    for member in "${CONFIG_MEMBERS[@]}"; do
      if ! grep -Eq "Set output ${member} = \*\*\*$" "$log_file" ||
         ! grep -Eq "Set output ${member} = \*\*\*$" "${archive_files[@]}"; then
        printf '%s\n' "log check: UNKNOWN: attempt ${attempt} holds no debug line"
        return 1
      fi
    done
    if ! grep -Eq 'Set output count = [0-9]+$' "$log_file" ||
       ! grep -Eq 'Set output count = [0-9]+$' "${archive_files[@]}"; then
      printf '%s\n' "log check: UNKNOWN: attempt ${attempt} holds no debug line"
      return 1
    fi

    local -a diag_files=()
    local f
    for f in "${archive_files[@]}"; do
      case "$f" in
        */runner-diagnostic-logs/*) diag_files+=("$f") ;;
      esac
    done
    if [ "${#diag_files[@]}" -eq 0 ]; then
      printf '%s\n' "log check: UNKNOWN: attempt ${attempt} holds no runner-diagnostic-logs"
      return 1
    fi
    if ! grep -Fq 'Job message:' "${diag_files[@]}"; then
      printf '%s\n' "log check: UNKNOWN: the walk read no runner-diagnostic-logs file"
      return 1
    fi
  fi

  # Every mode counts each private form of CI_RESULTS_CONFIG in the log and its archive; all but
  # the control, which plants them, also count each .ts.net name and each `tailscale status` key.
  local hits=0 count entry rest member kind form
  local -a hit_labels=()
  while IFS= read -r entry; do
    [ -z "$entry" ] && continue
    member=${entry%% *}
    rest=${entry#* }
    kind=${rest%% *}
    form=${rest#* }
    [ -z "$form" ] && continue
    count=$(count_matches -F "$form" "$log_file" "${archive_files[@]}")
    if [ "$count" -gt 0 ]; then
      hits=$((hits + count))
      hit_labels+=("${member} ${kind}")
    fi
  done < <(CI_RESULTS_CONFIG="$CFG_TEXT" "$FORMS_SCRIPT" --forms)

  if [ "$mode" != "control" ]; then
    count=$(count_matches -Ei "$TS_NET" "$log_file" "${archive_files[@]}")
    if [ "$count" -gt 0 ]; then
      hits=$((hits + count))
      hit_labels+=("ts.net")
    fi
    count=$(count_matches -E "$TAILSCALE_STATUS" "$log_file" "${archive_files[@]}")
    if [ "$count" -gt 0 ]; then
      hits=$((hits + count))
      hit_labels+=("tailscale-status")
    fi
  fi

  if [ "$hits" -gt 0 ]; then
    local joined
    joined=$(printf '%s, ' "${hit_labels[@]}")
    printf '%s\n' "log check: ${hits} hits: ${joined%, }"
    return 1
  fi

  if [ "$mode" = "control" ]; then
    # The three planted values, each required in the log and in its archive: the random value, a
    # .ts.net name and a `tailscale status` key.
    local in_log=0 in_archive=0 i
    local -a flags=(-F -Ei -E) patterns=("$planted" "$TS_NET" "$TAILSCALE_STATUS")
    for i in 0 1 2; do
      [ -n "${patterns[i]}" ] || continue
      if [ "$(count_matches "${flags[i]}" "${patterns[i]}" "$log_file")" -gt 0 ]; then
        in_log=$((in_log + 1))
      fi
      if [ "$(count_matches "${flags[i]}" "${patterns[i]}" "${archive_files[@]}")" -gt 0 ]; then
        in_archive=$((in_archive + 1))
      fi
    done
    printf '%s\n' "log check: control: ${in_log} of 3 planted hits in the log, ${in_archive} of 3 in its archive"
    if [ "$in_log" -ne 3 ] || [ "$in_archive" -ne 3 ]; then
      return 1
    fi
    return 0
  fi

  printf '%s\n' "log check: 0 hits in ${log_lines} lines of the log and ${file_count} files of its archive"
  return 0
}

# Downloads a run attempt's log and log archive into a fresh directory under $WORK_DIR and runs check_log_and_archive.
# Sets LAST_LOG_FILE for scenario-specific log inspection.
fetch_and_check_logs() {
  local run_id=$1
  local attempt=$2
  local mode=$3
  local planted=${4:-}

  local dir
  dir=$(mktemp -d "$WORK_DIR/logs-${run_id}-a${attempt}.XXXXXX")
  local log_file="$dir/run.log"
  local zip_file="$dir/logs.zip"
  local archive_dir="$dir/archive"
  mkdir -p "$archive_dir"

  gh run view "$run_id" --repo "$REPO" --attempt "$attempt" --log > "$log_file" 2>/dev/null || : > "$log_file"
  if gh api "repos/${REPO}/actions/runs/${run_id}/attempts/${attempt}/logs" > "$zip_file" 2>/dev/null && [ -s "$zip_file" ]; then
    unzip -q -o "$zip_file" -d "$archive_dir" 2>/dev/null || true
  fi

  # For debug runs, if the attempt archive has no runner-diagnostic-logs, fall back to the run's newest archive.
  if [ "$mode" = "debug" ] && [ -z "$(find "$archive_dir" -type d -name runner-diagnostic-logs 2>/dev/null)" ]; then
    local latest_zip="$dir/logs-latest.zip"
    if gh api "repos/${REPO}/actions/runs/${run_id}/logs" > "$latest_zip" 2>/dev/null && [ -s "$latest_zip" ]; then
      rm -rf "$archive_dir"
      mkdir -p "$archive_dir"
      unzip -q -o "$latest_zip" -d "$archive_dir" 2>/dev/null || true
    fi
  fi

  LAST_LOG_FILE=$log_file

  check_log_and_archive "$log_file" "$archive_dir" "$run_id" "$attempt" "$mode" "$planted"
}

# Reads broker proxy call counts for a run's check_run_ids via --broker-logs '<command>' and prints
# the proxy line.
check_broker_logs() {
  local run_id=$1
  local attempt=$2

  if [ -z "$BROKER_LOGS_CMD" ]; then
    printf '%s\n' "proxy line: UNKNOWN: the broker's log could not be read (no --broker-logs command was given)"
    return 0
  fi

  local jobs_json check_run_ids
  jobs_json=$(gh api "repos/${REPO}/actions/runs/${run_id}/attempts/${attempt}/jobs" 2>/dev/null || printf '{}')
  check_run_ids=$(jq -r '[.jobs[]?.id | tostring] | join(",")' <<<"$jobs_json")
  if [ -z "$check_run_ids" ]; then
    printf '%s\n' "proxy line: UNKNOWN: the run's check runs could not be read"
    return 0
  fi

  local out_file err_file
  out_file="$WORK_DIR/broker-${run_id}-a${attempt}.out"
  err_file="$WORK_DIR/broker-${run_id}-a${attempt}.err"
  if ! bash -c "$BROKER_LOGS_CMD" >"$out_file" 2>"$err_file"; then
    local first_err
    first_err=$(head -n 1 "$err_file" | tr '\r' ' ')
    [ -z "$first_err" ] && first_err="command exited non-zero"
    printf '%s\n' "proxy line: UNKNOWN: the broker's log could not be read (${first_err})"
    return 0
  fi

  local counts calls stored
  counts=$(python3 - "$out_file" "$check_run_ids" <<'PY'
import json, sys

path, ids_csv = sys.argv[1], sys.argv[2]
ids = {x for x in ids_csv.split(",") if x}
calls = 0
stored = 0
with open(path, "r", encoding="utf-8", errors="replace") as fh:
    for line in fh:
        line = line.strip()
        if not line:
            continue
        try:
            rec = json.loads(line)
        except Exception:
            continue
        if not isinstance(rec, dict):
            continue
        if rec.get("message") != "airlock proxy: a call to a bound host":
            continue
        if str(rec.get("ci_check_run_id", "")) not in ids:
            continue
        calls += 1
        if rec.get("status") == 201:
            stored += 1
print(f"{calls} {stored}")
PY
  )
  calls=${counts%% *}
  stored=${counts#* }
  printf '%s\n' "proxy line: ${calls} calls of run ${run_id}, ${stored} stored"
}

# Polls `gh run list` every 5 seconds for up to 3 minutes for a push run of ci-results.yaml at <sha>.
# Sets FOUND_RUN_ID and FOUND_ATTEMPT.
wait_for_run_listed() {
  local sha=$1
  local deadline=$((SECONDS + 180))
  FOUND_RUN_ID=""
  FOUND_ATTEMPT=""

  while [ "$SECONDS" -le "$deadline" ]; do
    local json row
    json=$(gh run list --repo "$REPO" --workflow "$WORKFLOW_FILE" --commit "$sha" --event push --json databaseId,attempt 2>/dev/null || printf '[]')
    row=$(jq -r '.[0] | select(. != null) | "\(.databaseId) \(.attempt // 1)"' <<<"$json")
    if [ -n "$row" ]; then
      FOUND_RUN_ID=${row%% *}
      FOUND_ATTEMPT=${row#* }
      return 0
    fi
    sleep 5
  done

  printf 'UNKNOWN: no run of %s started for %s\n' "$WORKFLOW_FILE" "$sha"
  return 1
}

# Runs the checkout's dispatch CLI under the operator's own token and the config's Dispatch URL.
run_dispatch_cli() {
  DISPATCH_URL="$CFG_DISPATCH_URL" AGENT_SECRETS_URL="$CFG_BROKER_URL" \
    bun "$DISPATCH_CLI" "$@"
}

# Prints table rows for project results at <sha>, or `UNKNOWN: Dispatch recorded nothing for run
# <id>` when there are none, which its caller counts. Sets PROJECT_RESULTS_JSON and
# PROJECT_RESULT_COUNT.
print_project_results() {
  local sha=$1
  local run_id=$2

  PROJECT_RESULTS_JSON=$(run_dispatch_cli results --project "$CFG_PROJECT" --commit "$sha" --json)
  PROJECT_RESULT_COUNT=$(jq 'length' <<<"$PROJECT_RESULTS_JSON")

  if [ "$PROJECT_RESULT_COUNT" -eq 0 ]; then
    printf 'UNKNOWN: Dispatch recorded nothing for run %s\n' "$run_id"
    return 0
  fi

  printf '| check | verdict | job | leg | run | attempt |\n'
  printf '| --- | --- | --- | --- | --- | --- |\n'
  jq -r '.[] | "| \(.attestation.predicate.check) | \(.attestation.predicate.verdict) | \(.attestation.predicate.job) | \(.attestation.predicate.leg) | \(.attestation.predicate.run.run_id) | \(.attestation.predicate.run.attempt) |"' <<<"$PROJECT_RESULTS_JSON"
}

# count_rows <check> [<verdict> [<leg> [<attempt>]]]: prints how many rows of PROJECT_RESULTS_JSON
# are of <check> with that verdict, leg and attempt; an empty or absent one matches any.
count_rows() {
  jq --arg check "$1" --arg verdict "${2:-}" --arg leg "${3:-}" --arg attempt "${4:-}" \
    '[.[].attestation.predicate
      | select(.check == $check and ($verdict == "" or .verdict == $verdict) and ($leg == "" or .leg == $leg)
               and ($attempt == "" or (.run.attempt | tostring) == $attempt))]
     | length' <<<"$PROJECT_RESULTS_JSON"
}

# expect_row <check> <verdict> [<leg> <attempt>]: prints a FAIL line and sets STATUS=1 when
# PROJECT_RESULTS_JSON holds no such row.
expect_row() {
  local rows
  rows=$(count_rows "$@")
  if [ "$rows" -eq 0 ]; then
    printf 'FAIL: no %s row of %s%s for run %s\n' "$2" "$1" "${3:+ leg $3 attempt $4}" "$RUN_ID"
    STATUS=1
  fi
}

# expect_no_row <check> [<leg> <attempt>]: prints a FAIL line and sets STATUS=1 when
# PROJECT_RESULTS_JSON holds a row of <check>, of any verdict, of that leg and attempt.
expect_no_row() {
  local rows
  rows=$(count_rows "$1" "" "${2:-}" "${3:-}")
  if [ "$rows" -ne 0 ]; then
    printf 'FAIL: %s row(s) of %s%s for run %s\n' "$rows" "$1" "${2:+ leg $2 attempt $3}" "$RUN_ID"
    STATUS=1
  fi
}

# Creates a clean worktree at HEAD on a fresh two-segment branch `probe/ci-results-<UTC stamp>-<random>`.
# Populates PROBE_BRANCH, PROBE_WT, BASE_SHA.
prepare_probe_worktree() {
  local stamp
  stamp=$(date -u +%Y%m%dT%H%M%SZ)
  PROBE_BRANCH="probe/ci-results-${stamp}-${RANDOM}"
  PROBE_WT="$WORK_DIR/wt"
  BASE_SHA=$(git -C "$REPO_ROOT" rev-parse HEAD)

  git -C "$REPO_ROOT" worktree add --detach "$PROBE_WT" "$BASE_SHA" >/dev/null 2>&1
  git -C "$PROBE_WT" checkout -b "$PROBE_BRANCH" >/dev/null 2>&1

  # Add the probe spec file and copy helper files that the live workflow steps read.
  mkdir -p "$PROBE_WT/.dispatch/spec" "$PROBE_WT/scripts/e2e/ci-results-push"
  cp -- "$PROBE_DIR/probe-ci-results.yaml" "$PROBE_WT/.dispatch/spec/probe-ci-results.yaml"
  cp -- "$PROBE_DIR/claim-type.ts" "$PROBE_WT/scripts/e2e/ci-results-push/claim-type.ts"
  cp -- "$PROBE_DIR/fail-one.patch" "$PROBE_WT/scripts/e2e/ci-results-push/fail-one.patch"
}

commit_and_push_probe() {
  local msg=$1
  git -C "$PROBE_WT" add -A
  git -C "$PROBE_WT" -c user.name="ci-results-probe" -c user.email="probe@example.invalid" commit -m "$msg" >/dev/null
  PROBE_SHA=$(git -C "$PROBE_WT" rev-parse HEAD)
  git -C "$PROBE_WT" push -u origin "refs/heads/${PROBE_BRANCH}" >/dev/null
  BRANCH_PUSHED=1
}

# shellcheck disable=SC2329 # invoked via trap cleanup EXIT
cleanup() {
  if [ "${BRANCH_PUSHED:-0}" = "1" ] && [ -n "${PROBE_BRANCH:-}" ]; then
    git -C "$REPO_ROOT" push origin --delete "$PROBE_BRANCH" >/dev/null 2>&1 || true
  fi
  if [ -n "${PROBE_WT:-}" ] && [ -d "$PROBE_WT" ]; then
    git -C "$REPO_ROOT" worktree remove --force "$PROBE_WT" >/dev/null 2>&1 || true
  fi
  if [ -n "${PROBE_BRANCH:-}" ]; then
    git -C "$REPO_ROOT" branch -D "$PROBE_BRANCH" >/dev/null 2>&1 || true
  fi
  if [ -n "${WORK_DIR:-}" ] && [ -d "$WORK_DIR" ]; then
    rm -rf -- "$WORK_DIR"
  fi
}

# --- Argument parsing ---

CONFIG_FILE=""
PROBE_ISSUE=""
BROKER_LOGS_CMD=""
LOG_CHECK_ONLY=0
OPT_PLANTED=""
OPT_DEBUG_ATTEMPT=""
OPT_RUN_ID="0"
OPT_ATTEMPT="1"
POSITIONAL=()

while [ "$#" -gt 0 ]; do
  case "$1" in
    --config)
      [ "$#" -ge 2 ] || usage_err "--config requires a path"
      CONFIG_FILE=$2
      shift 2
      ;;
    --probe-issue)
      [ "$#" -ge 2 ] || usage_err "--probe-issue requires an issue key"
      PROBE_ISSUE=$2
      shift 2
      ;;
    --broker-logs)
      [ "$#" -ge 2 ] || usage_err "--broker-logs requires a command string"
      BROKER_LOGS_CMD=$2
      shift 2
      ;;
    --log-check-only)
      LOG_CHECK_ONLY=1
      shift
      ;;
    --planted)
      [ "$#" -ge 2 ] || usage_err "--planted requires a value"
      OPT_PLANTED=$2
      shift 2
      ;;
    --debug-attempt)
      [ "$#" -ge 2 ] || usage_err "--debug-attempt requires an attempt number"
      OPT_DEBUG_ATTEMPT=$2
      shift 2
      ;;
    --run-id)
      [ "$#" -ge 2 ] || usage_err "--run-id requires a run id"
      OPT_RUN_ID=$2
      shift 2
      ;;
    --attempt)
      [ "$#" -ge 2 ] || usage_err "--attempt requires an attempt number"
      OPT_ATTEMPT=$2
      shift 2
      ;;
    -h | --help)
      awk 'NR > 1 && !/^#/ { exit } NR > 1 { sub(/^# ?/, ""); print }' "${BASH_SOURCE[0]}"
      exit 0
      ;;
    --)
      shift
      while [ "$#" -gt 0 ]; do
        POSITIONAL+=("$1")
        shift
      done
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

# Verify required commands exist before anything else: load_config already runs jq.
for cmd in git gh jq bun unzip python3; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    usage_err "missing required command: $cmd"
  fi
done

# Validate --config first, before doing anything else.
load_config "$CONFIG_FILE"

if [ "$LOG_CHECK_ONLY" -eq 1 ]; then
  if [ "${#POSITIONAL[@]}" -ne 2 ]; then
    usage_err "usage: ci-results-push.sh --config <file> --log-check-only [--planted <val>] [--debug-attempt <n>] <log-file> <archive-dir>"
  fi
  mode="normal"
  if [ -n "$OPT_PLANTED" ]; then
    mode="control"
  elif [ -n "$OPT_DEBUG_ATTEMPT" ]; then
    mode="debug"
    OPT_ATTEMPT=$OPT_DEBUG_ATTEMPT
  fi
  check_log_and_archive "${POSITIONAL[0]}" "${POSITIONAL[1]}" "$OPT_RUN_ID" "$OPT_ATTEMPT" "$mode" "$OPT_PLANTED"
  exit $?
fi

if [ "${#POSITIONAL[@]}" -ne 1 ]; then
  usage_err "usage: ci-results-push.sh --config <file> [--probe-issue <KEY>] [--broker-logs '<cmd>'] <scenario>"
fi

SCENARIO=${POSITIONAL[0]}
if ! is_known_scenario "$SCENARIO"; then
  usage_err "unknown scenario: $SCENARIO"
fi

# Scenario-specific pre-flight refusals before touching git or GitHub.
PROBE_ISSUE_NUMBER=""
if [ "$SCENARIO" = "issue-route" ]; then
  if [ -z "$PROBE_ISSUE" ]; then
    usage_err "scenario issue-route requires --probe-issue <KEY>"
  fi
  if [[ ! "$PROBE_ISSUE" =~ ^([A-Za-z0-9_]+)-([0-9]+)$ ]] || [ "${BASH_REMATCH[1]}" != "$CFG_PROJECT" ]; then
    usage_err "the probe issue is not an issue of the project of the config"
  fi
  PROBE_ISSUE_NUMBER=${BASH_REMATCH[2]}
fi

case "$SCENARIO" in
  model-fail | deep-fail | deep-pass)
    if [ ! -f "$REPO_ROOT/tests/models/manifest.json" ]; then
      usage_err "scenario ${SCENARIO} requires tests/models/manifest.json in the checkout"
    fi
    ;;
esac

WORK_DIR=$(mktemp -d "${TMPDIR:-/tmp}/ci-results-push.XXXXXX")
BRANCH_PUSHED=0
PROBE_BRANCH=""
PROBE_WT=""
PROBE_SHA=""
trap cleanup EXIT

prepare_probe_worktree

PLANTED_VALUE=""
case "$SCENARIO" in
  leak-planted)
    PLANTED_VALUE="planted-$(python3 -c 'import secrets; print(secrets.token_hex(8))')"
    sed "s/__PLANTED_VALUE__/${PLANTED_VALUE}/g" "$PROBE_DIR/leak-planted.patch" > "$WORK_DIR/leak-planted.patch"
    git -C "$PROBE_WT" apply "$WORK_DIR/leak-planted.patch"
    ;;
  pass | debug-rerun)
    git -C "$PROBE_WT" apply "$PROBE_DIR/pass.patch"
    ;;
  bypass)
    git -C "$PROBE_WT" apply "$PROBE_DIR/bypass.patch"
    ;;
  fail-one)
    git -C "$PROBE_WT" apply "$PROBE_DIR/fail-one.patch"
    ;;
  skip-one)
    git -C "$PROBE_WT" apply "$PROBE_DIR/skip-one.patch"
    ;;
  delete-one)
    git -C "$PROBE_WT" apply "$PROBE_DIR/delete-one.patch"
    ;;
  two-legs-b-fails | rerun-failed)
    git -C "$PROBE_WT" apply "$PROBE_DIR/two-legs-b-fails.patch"
    ;;
  cancel)
    # Plain probe commit; cancelled once in progress.
    ;;
  other-commit)
    git -C "$PROBE_WT" apply "$PROBE_DIR/other-commit.patch"
    ;;
  issue-route)
    sed "s/__PROBE_ISSUE_NUMBER__/${PROBE_ISSUE_NUMBER}/g" "$PROBE_DIR/issue-route.patch" > "$WORK_DIR/issue-route.patch"
    git -C "$PROBE_WT" apply "$WORK_DIR/issue-route.patch"
    ;;
  secret-unset)
    git -C "$PROBE_WT" apply "$PROBE_DIR/secret-unset.patch"
    ;;
  model-fail)
    git -C "$PROBE_WT" apply "$PROBE_DIR/model-fail.patch"
    ;;
  deep-fail)
    git -C "$PROBE_WT" apply "$PROBE_DIR/deep-schedule.patch"
    git -C "$PROBE_WT" apply "$PROBE_DIR/model-fail.patch"
    ;;
  deep-pass)
    git -C "$PROBE_WT" apply "$PROBE_DIR/deep-schedule.patch"
    ;;
esac

commit_and_push_probe "probe(ci-results): ${SCENARIO}"

if ! wait_for_run_listed "$PROBE_SHA"; then
  exit 1
fi
RUN_ID=$FOUND_RUN_ID
ATTEMPT=$FOUND_ATTEMPT

STATUS=0

if [ "$SCENARIO" = "cancel" ]; then
  # Wait until the run is in progress (or completes early), then cancel it.
  cancel_deadline=$((SECONDS + 180))
  while [ "$SECONDS" -le "$cancel_deadline" ]; do
    st=$(gh run view "$RUN_ID" --repo "$REPO" --json status -q .status 2>/dev/null || printf '')
    if [ "$st" = "in_progress" ]; then
      gh run cancel "$RUN_ID" --repo "$REPO" >/dev/null 2>&1 || true
      break
    elif [ "$st" = "completed" ]; then
      break
    fi
    sleep 3
  done
  gh run watch "$RUN_ID" --repo "$REPO" --exit-status >/dev/null 2>&1 || true
else
  run_watch_exit=0
  gh run watch "$RUN_ID" --repo "$REPO" --exit-status || run_watch_exit=$?
fi

# Read project results and print table. No row fails every scenario but secret-unset and cancel,
# which expect none.
print_project_results "$PROBE_SHA" "$RUN_ID"
case "$SCENARIO" in
  secret-unset | cancel) ;;
  *)
    if [ "$PROJECT_RESULT_COUNT" -eq 0 ]; then
      STATUS=1
    fi
    ;;
esac

# Run log check for attempt 1 (or control mode for leak-planted).
log_mode="normal"
if [ "$SCENARIO" = "leak-planted" ]; then
  log_mode="control"
fi
if ! fetch_and_check_logs "$RUN_ID" "$ATTEMPT" "$log_mode" "$PLANTED_VALUE"; then
  STATUS=1
fi
check_broker_logs "$RUN_ID" "$ATTEMPT"

# Scenario-specific follow-up checks and second attempts.
case "$SCENARIO" in
  pass)
    claim_line=$(grep -Eo 'check_run_id claim type: (string|number|absent)' "$LAST_LOG_FILE" | tail -n 1 || true)
    if [ -n "$claim_line" ]; then
      printf '%s\n' "$claim_line"
    else
      printf 'UNKNOWN: no check_run_id claim type line found in run %s\n' "$RUN_ID"
      STATUS=1
    fi
    if [ "${run_watch_exit:-0}" -ne 0 ]; then
      printf 'FAIL: pass run %s failed\n' "$RUN_ID"
      STATUS=1
    fi
    for check in "${PROBE_CHECKS[@]}"; do
      expect_row "$check" pass
    done
    ;;

  bypass)
    jobs_json=$(gh api "repos/${REPO}/actions/runs/${RUN_ID}/attempts/${ATTEMPT}/jobs" 2>/dev/null || printf '{}')
    bypass_conclusion=$(jq -r '.jobs[]? | select(.name == "go-checks") | .steps[] | select(.name == "bypass") | .conclusion' <<<"$jobs_json" | head -n 1)
    printf 'bypass: refused (%s)\n' "${bypass_conclusion:-unknown}"
    fail_rows=$(jq '[.[] | select(.attestation.predicate.job == "go-checks" and .attestation.predicate.verdict == "fail")] | length' <<<"$PROJECT_RESULTS_JSON")
    if [ "$fail_rows" -ne 0 ]; then
      printf 'FAIL: bypass produced %s fail row(s)\n' "$fail_rows"
      STATUS=1
    fi
    ;;

  fail-one)
    expect_row probe-ci-results-kind-string fail
    expect_row probe-ci-results-git-kind pass
    expect_row probe-ci-results-file-kind pass
    ;;

  skip-one | delete-one)
    expect_no_row probe-ci-results-kind-string
    expect_row probe-ci-results-git-kind pass
    expect_row probe-ci-results-file-kind pass
    ;;

  two-legs-b-fails)
    for check in "${PROBE_CHECKS[@]}"; do
      expect_row "$check" pass a 1
      expect_row "$check" fail b 1
    done
    ;;

  cancel)
    run_conclusion=$(gh run view "$RUN_ID" --repo "$REPO" --json conclusion -q .conclusion 2>/dev/null || printf '')
    if [ "$run_conclusion" != "cancelled" ]; then
      printf 'FAIL: run %s concluded %s, not cancelled\n' "$RUN_ID" "${run_conclusion:-unknown}"
      STATUS=1
    fi
    ;;

  other-commit)
    if grep -Fq 'COMMIT_NOT_THE_RUNS' "$LAST_LOG_FILE"; then
      printf 'other-commit: refused 403 COMMIT_NOT_THE_RUNS\n'
    else
      printf 'UNKNOWN: COMMIT_NOT_THE_RUNS not found in log of run %s\n' "$RUN_ID"
      STATUS=1
    fi
    ;;

  secret-unset)
    if grep -Fq 'the repository secret CI_RESULTS_CONFIG is empty: an administrator sets it (AGENTS.md, ci-results.yaml)' "$LAST_LOG_FILE"; then
      printf 'secret-unset: refusal annotation observed\n'
    else
      printf 'UNKNOWN: refusal annotation not found in log of run %s\n' "$RUN_ID"
      STATUS=1
    fi
    if [ "$PROJECT_RESULT_COUNT" -ne 0 ]; then
      STATUS=1
    fi
    ;;

  issue-route)
    issue_json=$(run_dispatch_cli results --issue "$PROBE_ISSUE" --json)
    issue_row=$(python3 - "$issue_json" "$PROBE_BRANCH" "$PROBE_SHA" <<'PY'
import json, sys

data = json.loads(sys.argv[1])
branch = sys.argv[2]
sha = sys.argv[3]

checks = data.get("checks") or []
found = None
for chk in checks:
    if chk.get("id") != "probe-issue-route" and chk.get("block_id") != "probe-issue-route":
        continue
    for res in (chk.get("results") or []):
        if res.get("branch") == branch:
            found = res
            break
    if found:
        break

if found is None:
    print("NOT_FOUND")
    sys.exit(0)

att = found.get("attestation") or {}
pred = att.get("predicate") or {}
run = pred.get("run") or {}
subj = att.get("subject") or []
git_commit = ((subj[0].get("digest") or {}).get("gitCommit")) if subj else None
test_job = (pred.get("test") or {}).get("job")

checks_ok = [
    ("attestation._type", att.get("_type") == "https://in-toto.io/Statement/v1"),
    ("attestation.predicateType", att.get("predicateType") == "https://github.com/cybermonklabs/legion/attestations/check-block-result/v1"),
    ("attestation.subject[0].digest.gitCommit", git_commit == sha),
    ("commit_sha", found.get("commit_sha") == sha),
    ("predicate.test.job", test_job == "go-checks"),
]
verdict_stmt = "statement ok"
for field, ok in checks_ok:
    if not ok:
        verdict_stmt = f"statement wrong: {field}"
        break

print(f"| issue route | {found.get('verdict', '')} | {pred.get('job', '')} | {pred.get('leg', '')} | {run.get('run_id', '')} | {run.get('attempt', '')} | {verdict_stmt} |")
PY
    )
    if [ "$issue_row" = "NOT_FOUND" ]; then
      printf 'UNKNOWN: Dispatch recorded nothing on the issue route for run %s\n' "$RUN_ID"
      STATUS=1
    else
      printf '%s\n' "$issue_row"
      case "$issue_row" in
        *"statement wrong:"*) STATUS=1 ;;
      esac
    fi
    ;;

  rerun-failed)
    gh run rerun "$RUN_ID" --repo "$REPO" --failed
    gh run watch "$RUN_ID" --repo "$REPO" --exit-status || STATUS=1
    print_project_results "$PROBE_SHA" "$RUN_ID"
    if [ "$PROJECT_RESULT_COUNT" -eq 0 ]; then
      STATUS=1
    fi
    if ! fetch_and_check_logs "$RUN_ID" 2 normal; then
      STATUS=1
    fi
    check_broker_logs "$RUN_ID" 2
    for check in "${PROBE_CHECKS[@]}"; do
      expect_row "$check" pass b 2
      expect_row "$check" fail b 1
      expect_row "$check" pass a 1
      expect_no_row "$check" a 2
    done
    ;;

  debug-rerun)
    gh run rerun "$RUN_ID" --repo "$REPO" --debug
    gh run watch "$RUN_ID" --repo "$REPO" --exit-status || STATUS=1
    print_project_results "$PROBE_SHA" "$RUN_ID"
    if [ "$PROJECT_RESULT_COUNT" -eq 0 ]; then
      STATUS=1
    fi
    if ! fetch_and_check_logs "$RUN_ID" 2 debug; then
      STATUS=1
    fi
    check_broker_logs "$RUN_ID" 2
    ;;

  model-fail)
    expect_row "$MODEL_CHECK" fail
    ;;

  deep-fail)
    if [ "${run_watch_exit:-0}" -eq 0 ]; then
      printf 'FAIL: deep-fail run %s passed unexpectedly\n' "$RUN_ID"
      STATUS=1
    fi
    if grep -Fq 'FAIL fixture mutex ' "$LAST_LOG_FILE"; then
      printf 'deep-fail: log/summary holds the verdict FAIL fixture mutex\n'
    else
      printf 'UNKNOWN: deep-fail log of run %s holds no verdict FAIL fixture mutex\n' "$RUN_ID"
      STATUS=1
    fi
    expect_row "$MODEL_CHECK" fail
    ;;

  deep-pass)
    if [ "${run_watch_exit:-0}" -ne 0 ]; then
      printf 'FAIL: deep-pass first run %s failed\n' "$RUN_ID"
      STATUS=1
    fi
    expect_row "$MODEL_CHECK" pass
    # Second push on the same branch to verify Go fuzz corpus restore from the first run's save.
    git -C "$PROBE_WT" -c user.name="ci-results-probe" -c user.email="probe@example.invalid" commit --allow-empty -m "probe(ci-results): deep-pass corpus restore control" >/dev/null
    PROBE_SHA_2=$(git -C "$PROBE_WT" rev-parse HEAD)
    git -C "$PROBE_WT" push origin "refs/heads/${PROBE_BRANCH}" >/dev/null
    if ! wait_for_run_listed "$PROBE_SHA_2"; then
      STATUS=1
    else
      RUN_ID_2=$FOUND_RUN_ID
      ATTEMPT_2=$FOUND_ATTEMPT
      gh run watch "$RUN_ID_2" --repo "$REPO" --exit-status || STATUS=1
      print_project_results "$PROBE_SHA_2" "$RUN_ID_2"
      if [ "$PROJECT_RESULT_COUNT" -eq 0 ]; then
        STATUS=1
      fi
      if ! fetch_and_check_logs "$RUN_ID_2" "$ATTEMPT_2" normal; then
        STATUS=1
      fi
      check_broker_logs "$RUN_ID_2" "$ATTEMPT_2"
      corpus_line=$(grep -Eo 'Go fuzz corpus: .* \([1-9][0-9]* entries, [0-9]+ bytes\)' "$LAST_LOG_FILE" | tail -n 1 || true)
      if [ -n "$corpus_line" ]; then
        printf 'deep-pass corpus restore: %s\n' "$corpus_line"
      else
        printf 'UNKNOWN: second run %s log did not report restored Go fuzz corpus\n' "$RUN_ID_2"
        STATUS=1
      fi
    fi
    ;;
esac

exit "$STATUS"
