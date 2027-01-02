#!/usr/bin/env bash
# read-limits.sh: the ask, Inbox, comment-thread and references reads of one Dispatch build, each
# route at ten times production's rate or at 1 a second, judged against the read limits.
#
#   read-limits.sh -h | --help
#     print this help; it reads and writes nothing of LOADTEST_ROOT.
#   read-limits.sh <commit> [--subscribers-commit <merge commit or empty>] [--duration <window>]
#     [--dry-run]
#     run the judged step against Dispatch built at <commit> of this checkout.
#     --subscribers-commit C  judge the two subscriber routes when <commit> includes C; without it, or
#                             with an empty C, they are driven and reported only.
#     --duration W            the step's window, a whole number of s, m or h (default 30m). A window of
#                             any other length gets no verdict from read-limits-verdict;
#                             server-latency still judges each route.
#     --dry-run               print the commands without starting the stack.
#   read-limits.sh --list-routes MIX
#     print the access-log patterns that MIX's "# route=" lines name.
#   read-limits.sh --rate MIX
#     print the generator's --requests for MIX, the sum of its routes' rates.
#   read-limits.sh --preflight MIX READERS SUBSCRIBERS STEP_DIR
#   read-limits.sh --finish-report RUN_DIR STEP_DIR VERDICT_EXIT STEP_EXIT STATISTICS_EXIT
#     the run's own calls: the check of the seed and of each mix line, and the last line of verdict.md.
#
# Run it on an otherwise idle Linux machine, with a fresh LOADTEST_ROOT for each Dispatch commit. The
# native PostgreSQL must supply contrib pg_stat_statements, and dd must support iflag=nocache.
#
# The run builds and starts the stack and seeds it with asks-census-2026-12-03.json. The step's reads
# are routes-read-limits.txt's, sent by the logins of $LOADTEST_ROOT/seed-readers.txt, with no write and
# no request warm-up. After the reset it verifies the seed and sends each mix line once: an answer
# other than 200 refuses the step, but for a reported subscriber route's 503 ENVOY_UNAVAILABLE or
# ENVOY_REFILLING. The listener then holds the sessions, interest rows and topics of
# listener-census-2026-12-03.json for at least 20 minutes, and `stack.sh cold-restart` restarts
# Dispatch and Postgres with an empty page cache just before the window.
#
# It writes $LOADTEST_ROOT/read-limits-<commit>-<UTC time>/: judged/ (the step directory, with
# preflight.log and window-requests.txt), server-latency.md, pg-statements.csv, the build's route
# indexes and verdict.md, which it prints. It exits 0 when every judged route passes, 1 when one
# fails and 2 without a verdict. It also exits 1, and writes no verdict.md, when it stops before the
# step: on a bad argument or commit, or a failed setup, start or seed of the stack.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
stack=$here/stack.sh
# shellcheck source=packages/envoy/loadtest/common.sh
source "$here/common.sh"

usage() {
  printf '%s\n' 'Usage: read-limits.sh <commit> [--subscribers-commit <merge commit or empty>] [--duration <window>] [--dry-run]' \
    'Run the judged read step (30 minutes unless --duration names another window) against Dispatch built at <commit>.' \
    'Judge subscriber routes only when <commit> includes the supplied subscriber merge.' \
    'A window under 30 minutes gets no verdict from read-limits-verdict; server-latency still judges each route.' \
    'Use --dry-run with a commit to print the commands without starting the stack.'
}

routes_of() { awk '/^# route=/ { sub(/^# route=/, ""); print }' "$1"; }

rate_of() {
  LC_ALL=C awk -F= '
    /^# route=/ { route = substr($0, 9) }
    /^# requests_per_day=/ { daily[route] += $2 }
    END { for (r in daily) rate += (daily[r] * 1800 / 8640 < 1000) ? 1 : daily[r] / 8640; printf "%.4f\n", rate }' "$1"
}

# shellcheck disable=SC2329 # run_preflight calls this function through "$command".
run_command() { "$@"; }

run_preflight() {
  local command=$1 mix=$2 readers=$3 mode=$4
  "$command" "$stack" loadgen seed-asks --verify
  "$command" "$stack" loadgen run --preflight-mix "$mode" --route-mix "$mix" --readers "$readers"
  "$command" "$stack" pg-statements create
}

preflight_refusals() {
  local log=$1
  [ -r "$log" ] || return 0
  awk '/^preflight .*: HTTP 503 ENVOY_(UNAVAILABLE|REFILLING)$/ { printf "\n- %s (report-only)\n", $0 }' "$log"
}

finish_report() {
  local run=$1 judged=$2 rc=$3 step_status=$4 stats_status=$5 final=''
  local report=$run/verdict.md
  if [ -f "$report" ]; then
    final=$(sed -n 's/^Verdict: //p' "$report" | tail -n 1)
    sed -i '/^Verdict: /d' "$report"
    if [ -z "$final" ]; then
      final="no verdict: read-limits-verdict exited $rc and gave none"
      rc=2
    fi
  else
    final="no verdict: the judged step did not write a usable request-window report. See $judged."
    rc=2
  fi
  if ((step_status != 0)); then
    final="no verdict: the step exited $step_status, so its result does not establish a pass. See $judged."
    rc=2
  fi
  if ((stats_status != 0)); then
    printf '\npg-statements table exited %d; the run did not record its statement statistics.\n' "$stats_status" >>"$report"
    if ((rc == 0)); then
      final='no verdict: the run did not record its statement statistics'
      rc=2
    fi
  fi
  preflight_refusals "$judged/preflight.log" >>"$report"
  printf '\nVerdict: %s\n' "$final" >>"$report"
  return "$rc"
}

if [ "${1:-}" = --preflight ]; then
  [ "$#" = 5 ] || die "preflight needs MIX READERS SUBSCRIBERS STEP_DIR"
  exec >"$5/preflight.log" 2>&1
  run_preflight run_command "$2" "$3" "$4"
  exit
fi
if [ "${1:-}" = --finish-report ]; then
  [ "$#" = 6 ] || die "--finish-report needs RUN_DIR STEP_DIR and the exit codes of the verdict, the step and the statistics"
  rc=0
  finish_report "${@:2}" || rc=$?
  exit "$rc"
fi
if [ "${1:-}" = --list-routes ]; then
  [ "$#" = 2 ] || die "--list-routes needs a mix file"
  routes_of "$2"
  exit
fi
if [ "${1:-}" = --rate ]; then
  [ "$#" = 2 ] || die "--rate needs a mix file"
  rate_of "$2"
  exit
fi
if [[ ${1:-} = --help || ${1:-} = -h ]]; then usage; exit 0; fi
[ "$#" -gt 0 ] || { usage >&2; exit 2; }
rev=$1
shift
merge_rev='' dry=false duration=30m
while [ "$#" -gt 0 ]; do
  case $1 in
    --subscribers-commit)
      [ "$#" -ge 2 ] || die "--subscribers-commit takes a commit or an empty string"
      merge_rev=$2
      shift
      ;;
    --duration)
      [ "$#" -ge 2 ] || die "--duration takes a window such as 30m or 5m"
      [[ $2 =~ ^[1-9][0-9]*[smh]$ ]] || die "--duration takes a whole number of s, m or h, such as 30m: '$2'"
      duration=$2
      shift
      ;;
    --dry-run) dry=true ;;
    *) die "unknown argument '$1'" ;;
  esac
  shift
done

SRC=${LOADTEST_SRC:-$(cd -- "$here/../../.." && pwd -P)}
ROOT=${LOADTEST_ROOT:-${TMPDIR:-/tmp}/dispatch-loadtest}
if ! $dry; then resolve_paths; fi
commit=$(git -C "$SRC" rev-parse --verify --end-of-options "$rev^{commit}") || die "'$rev' names no Dispatch commit in $SRC"
mode=reported
if [ -n "$merge_rev" ]; then
  merge=$(git -C "$SRC" rev-parse --verify --end-of-options "$merge_rev^{commit}") || die "'$merge_rev' names no subscriber merge commit in $SRC"
  ancestor=0
  git -C "$SRC" merge-base --is-ancestor "$merge" "$commit" || ancestor=$?
  case $ancestor in
    0) mode=judged ;;
    1) ;;
    *) die "cannot check whether $merge is an ancestor of $commit" ;;
  esac
fi

mix=$here/routes-read-limits.txt
asks=$here/asks-census-2026-12-03.json
listener=$here/listener-census-2026-12-03.json
readers=$ROOT/seed-readers.txt
sessions=$(jq -er '.ranges.live_sessions | ((.min + .max) / 2 | floor)' "$listener")
rate=$(rate_of "$mix")
run=$ROOT/read-limits-${commit:0:12}-$(date -u +%Y%m%dT%H%M%SZ)
judged=$run/judged

words() { printf '%q ' "$@"; }
print_command() { words "$@"; printf '\n'; }
file_command() {
  local dest=$1
  shift
  if $dry; then
    words "$@"
    printf '> %q\n' "$dest"
  else
    "$@" >"$dest"
  fi
}

route_indexes() {
  file_command "$run/routes-v2.json" "$ROOT/bin/envoy-dispatch" routes --version 2
}

step_args() {
  local name=$1 route_mix=$2 requests=$3 dir=$4
  step=("$here/run-step.sh" "$name" --events 0 --sessions "$sessions" --requests "$requests"
    --duration "$duration" --warmup 0 --live 0 --schedule "1x:$duration" --route-mix "$route_mix" --readers "$readers"
    --preflight "$(words "$here/read-limits.sh" --preflight "$route_mix" "$readers" "$mode")" --out "$dir")
}
reducer_args() {
  local dir=$1 report=$2
  reducer=("$stack" loadgen server-latency --log "$dir/dispatch.log" --window "$dir/window-requests.txt"
    --routes "$dir/routes.txt" --subscribers "$mode" --out "$report")
}

export LOADTEST_DISPATCH_COMMIT=$commit LOADTEST_PG_STAT_STATEMENTS=1 LOADTEST_LISTENER_CENSUS=$listener
cold="$(words "$stack" cold-restart) && $(words "$stack" pg-statements reset)"
verdict=("$stack" loadgen read-limits-verdict --summary "$judged/summary.json" --latency "$run/server-latency.md"
  --mix "$mix" --readers "$readers" --routes-v2 "$run/routes-v2.json" --subscribers "$mode")

if $dry; then
  print_command export "LOADTEST_ROOT=$ROOT" "LOADTEST_DISPATCH_COMMIT=$commit" LOADTEST_PG_STAT_STATEMENTS=1 "LOADTEST_LISTENER_CENSUS=$listener"
  print_command "$stack" setup
  print_command "$stack" start
  print_command "$stack" seed --asks-census "$asks"
  # shellcheck disable=SC2016 # Print the command substitution for the caller to run.
  printf 'export LOADTEST_SERIES_BUILD=$(%q build-info)\n' "$stack"
  print_command mkdir -- "$run"
  route_indexes
  step_args read-limits "$mix" "$rate" "$judged"
  print_command "${step[@]}" --before-generators "$cold"
  printf '# After reset, before the window:\n'
  run_preflight print_command "$mix" "$readers" "$mode"
  print_command "$stack" cold-restart
  print_command "$stack" pg-statements reset
  file_command "$run/pg-statements.csv" "$stack" pg-statements table
  file_command "$judged/routes.txt" "$here/read-limits.sh" --list-routes "$mix"
  reducer_args "$judged" "$run/server-latency.md"
  print_command "${reducer[@]}"
  file_command "$run/verdict.md" "${verdict[@]}"
  exit
fi

check_cpu_pinning
lock_root "$ROOT"
prepare_stack --asks-census "$asks"
export LOADTEST_SERIES_BUILD=$BUILD
mkdir -- "$run"
route_indexes

step_args read-limits "$mix" "$rate" "$judged"
step_status=0
"${step[@]}" --before-generators "$cold" || step_status=$?
rc=2
stats_status=0
if [ -s "$judged/window-requests.txt" ]; then
  file_command "$run/pg-statements.csv" "$stack" pg-statements table || stats_status=$?
  routes_of "$mix" >"$judged/routes.txt"
  reducer_args "$judged" "$run/server-latency.md"
  "${reducer[@]}" || note "server-latency exited $?: see $run/server-latency.md if it was written"
  if [ -s "$run/server-latency.md" ]; then
    rc=0
    "${verdict[@]}" >"$run/verdict.md" 2>&1 || rc=$?
  fi
fi
finish_report "$run" "$judged" "$rc" "$step_status" "$stats_status" || rc=$?
cat -- "$run/verdict.md"
note "reports: $run"
exit "$rc"
