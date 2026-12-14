#!/usr/bin/env bash
# Run the judged and supplemental Dispatch read steps on the local stack.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
stack=$here/stack.sh
# shellcheck source=packages/envoy/loadtest/common.sh
source "$here/common.sh"

usage() {
  printf '%s\n' 'Usage: read-limits.sh <commit> [--subscribers-commit <merge commit or empty>] [--duration <window>] [--dry-run]' \
    'Run two read steps (30 minutes each unless --duration names another window) against Dispatch built at <commit>.' \
    'Judge subscriber routes only when <commit> includes the supplied subscriber merge.' \
    'A window under 30 minutes gets no verdict from read-limits-verdict; server-latency still judges each route.' \
    'Use --dry-run with a commit to print the commands without starting the stack.'
}

routes_of() { awk '/^# route=/ { sub(/^# route=/, ""); print }' "$1"; }

# shellcheck disable=SC2329 # run_preflight calls this function through "$command".
run_command() { "$@"; }

run_preflight() {
  local command=$1 mix=$2 readers=$3 mode=$4
  "$command" "$stack" loadgen seed-asks --verify
  "$command" "$stack" loadgen run --preflight-mix "$mode" --route-mix "$mix" --readers "$readers"
  "$command" "$stack" pg-statements create
}

# The hook runs on the reset database. Keep its 200s and report-only listener refusals beside
# that step, plus every seed verification result. Neither request stream enters the timed window.
if [ "${1:-}" = --preflight ]; then
  [ "$#" = 5 ] || die "preflight needs MIX READERS SUBSCRIBERS STEP_DIR"
  exec >"$5/preflight.log" 2>&1
  run_preflight run_command "$2" "$3" "$4"
  exit
fi
if [ "${1:-}" = --list-routes ]; then
  [ "$#" = 2 ] || die "--list-routes needs a mix file"
  routes_of "$2"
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
rare=$here/routes-read-limits-rare.txt
asks=$here/asks-census-2026-12-03.json
listener=$here/listener-census-2026-12-03.json
readers=$ROOT/seed-readers.txt
sessions=$(jq -er '.ranges.live_sessions | ((.min + .max) / 2 | floor)' "$listener")
rate=$(LC_ALL=C awk -F= '/^# requests_per_day=/ { if ($2 == 0) floors++; else daily += $2 } END { printf "%.4f", daily / 8640 + floors }' "$mix")
rare_rate=$(LC_ALL=C awk '$1 ~ /^[0-9]/ { rate += $1 } END { printf "%.10g", rate }' "$rare")
run=$ROOT/read-limits-${commit:0:12}-$(date -u +%Y%m%dT%H%M%SZ)
judged=$run/judged
supplemental=$run/supplemental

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
  file_command "$run/routes-v1.json" "$ROOT/bin/envoy-dispatch" routes
  file_command "$run/routes-v2.json" "$ROOT/bin/envoy-dispatch" routes --version 2
}

# run-step.sh adds its output directory to the preflight command. Its own reset runs first.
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
  --mix "$mix" --readers "$readers" --routes-v1 "$run/routes-v1.json" --routes-v2 "$run/routes-v2.json" --subscribers "$mode")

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
  step_args read-limits-supplemental "$rare" "$rare_rate" "$supplemental"
  print_command "${step[@]}"
  run_preflight print_command "$rare" "$readers" "$mode"
  file_command "$supplemental/routes.txt" "$here/read-limits.sh" --list-routes "$rare"
  reducer_args "$supplemental" "$run/supplemental.md"
  print_command "${reducer[@]}"
  exit
fi

check_cpu_pinning
lock_root "$ROOT"
prepare_stack --asks-census "$asks"
# Both steps inherit the lock and use the checked build and seed.
export LOADTEST_SERIES_BUILD=$BUILD
mkdir -- "$run"
route_indexes

preflight_refusals() {
  local log=$1
  [ -r "$log" ] || return 0
  awk '/^preflight .*: HTTP 503 ENVOY_(UNAVAILABLE|REFILLING)$/ { printf "\n- %s (report-only)\n", $0 }' "$log"
}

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
if [ ! -f "$run/verdict.md" ]; then
  printf 'No verdict: the judged step did not write a usable request-window report. See %s.\n' "$judged" >"$run/verdict.md"
elif ((step_status != 0)); then
  printf '\nStep exited %d; its result does not establish a pass. See %s.\n' "$step_status" "$judged" >>"$run/verdict.md"
  rc=2
fi
if ((stats_status != 0)); then
  printf '\npg-statements table exited %d; the run did not record its statement statistics.\n' "$stats_status" >>"$run/verdict.md"
  if ((rc == 0)); then rc=2; fi
fi
preflight_refusals "$judged/preflight.log" >>"$run/verdict.md"
cat -- "$run/verdict.md"

step_args read-limits-supplemental "$rare" "$rare_rate" "$supplemental"
"${step[@]}" || note "supplemental step exited $?: see $supplemental"
if [ -s "$supplemental/window-requests.txt" ]; then
  routes_of "$rare" >"$supplemental/routes.txt"
  reducer_args "$supplemental" "$run/supplemental.md"
  "${reducer[@]}" || note "supplemental server-latency exited $?: see $run/supplemental.md if it was written"
fi
if [ -s "$run/supplemental.md" ]; then
  # Preserve the reducer's embedded JSON, but keep its table distinct from the judged report.
  { printf '# Supplemental: rare routes at one request per second\n\n'; cat -- "$run/supplemental.md"; } >"$run/supplemental.labelled.md"
  mv -- "$run/supplemental.labelled.md" "$run/supplemental.md"
  cat -- "$run/supplemental.md"
else
  note "no supplemental report: see $supplemental"
  if ((rc == 0)); then rc=2; fi
fi
note "reports: $run"
exit "$rc"
