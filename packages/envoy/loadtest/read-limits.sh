#!/usr/bin/env bash
# Run the judged and supplemental Dispatch reads of INFRA-7291 on the local stack.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
stack=$here/stack.sh
# shellcheck source=packages/envoy/loadtest/common.sh
source "$here/common.sh"

usage() {
  printf '%s\n' 'Usage: read-limits.sh <commit> [--subscribers-commit <merge commit or empty>] [--dry-run]' \
    'Run two 30-minute read steps against Dispatch built at <commit>.' \
    'Judge subscriber routes only when <commit> includes the supplied INFRA-7347 merge.' \
    'Use --dry-run with a commit to print the commands without starting the stack.'
}

routes_of() { awk '/^# route=/ { sub(/^# route=/, ""); print }' "$1"; }

# The hook runs on the reset database. Keep its 200s and report-only listener refusals beside
# that step, plus every seed verification result. Neither request stream enters the timed window.
if [ "${1:-}" = --preflight ]; then
  [ "$#" = 6 ] || die "preflight needs MIX READERS SUBSCRIBERS ASKS_CENSUS STEP_DIR"
  exec >"$6/preflight.log" 2>&1
  "$stack" loadgen seed-asks --verify --census "$5"
  "$stack" loadgen run --preflight-mix "$4" --route-mix "$2" --readers "$3"
  "$stack" pg-statements create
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
merge_rev= dry=false
while [ "$#" -gt 0 ]; do
  case $1 in
    --subscribers-commit)
      [ "$#" -ge 2 ] || die "--subscribers-commit takes a commit or an empty string"
      merge_rev=$2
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
print_file_command() {
  local dest=$1
  shift
  words "$@"
  printf '> %q\n' "$dest"
}

# run-step.sh adds its output directory to the preflight command. Its own reset runs first.
step_args() {
  local name=$1 route_mix=$2 requests=$3 dir=$4
  step=("$here/run-step.sh" "$name" --events 0 --sessions "$sessions" --requests "$requests"
    --duration 30m --warmup 0 --live 0 --schedule 1x:30m --route-mix "$route_mix" --readers "$readers"
    --preflight "$(words "$here/read-limits.sh" --preflight "$route_mix" "$readers" "$mode" "$asks")" --out "$dir")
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
  print_command export "LOADTEST_SERIES_BUILD=$commit false"
  print_command mkdir -- "$run"
  print_file_command "$run/routes-v1.json" "$ROOT/bin/envoy-dispatch" routes
  print_file_command "$run/routes-v2.json" "$ROOT/bin/envoy-dispatch" routes --version 2
  step_args read-limits "$mix" "$rate" "$judged"
  print_command "${step[@]}" --before-window "$cold"
  printf '  after reset, before the window:\n'
  print_command "$stack" loadgen seed-asks --verify --census "$asks"
  print_command "$stack" loadgen run --preflight-mix "$mode" --route-mix "$mix" --readers "$readers"
  print_command "$stack" pg-statements create
  print_command "$stack" cold-restart
  print_command "$stack" pg-statements reset
  print_file_command "$run/pg-statements.csv" "$stack" pg-statements table
  print_file_command "$judged/routes.txt" "$here/read-limits.sh" --list-routes "$mix"
  reducer_args "$judged" "$run/server-latency.md"
  print_command "${reducer[@]}"
  print_file_command "$run/verdict.md" "${verdict[@]}"
  step_args read-limits-supplemental "$rare" "$rare_rate" "$supplemental"
  print_command "${step[@]}"
  print_command "$stack" loadgen seed-asks --verify --census "$asks"
  print_command "$stack" loadgen run --preflight-mix "$mode" --route-mix "$rare" --readers "$readers"
  print_command "$stack" pg-statements create
  print_file_command "$supplemental/routes.txt" "$here/read-limits.sh" --list-routes "$rare"
  reducer_args "$supplemental" "$run/supplemental.md"
  print_command "${reducer[@]}"
  exit
fi

check_cpu_pinning
lock_root "$ROOT"
"$stack" setup
"$stack" start
"$stack" seed --asks-census "$asks"
# Both steps inherit the lock and use the binaries and matching census seed we just prepared.
export LOADTEST_SERIES_BUILD="$commit false"
mkdir -- "$run"
"$ROOT/bin/envoy-dispatch" routes >"$run/routes-v1.json"
"$ROOT/bin/envoy-dispatch" routes --version 2 >"$run/routes-v2.json"

preflight_refusals() {
  local log=$1
  [ -r "$log" ] || return 0
  awk '/^preflight .*: HTTP 503 ENVOY_(UNAVAILABLE|REFILLING)$/ { printf "\n- %s (report-only)\n", $0 }' "$log"
}

step_args read-limits "$mix" "$rate" "$judged"
step_status=0
"${step[@]}" --before-window "$cold" || step_status=$?
rc=2
stats_status=0
if [ -s "$judged/window-requests.txt" ]; then
  "$stack" pg-statements table >"$run/pg-statements.csv" || stats_status=$?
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
