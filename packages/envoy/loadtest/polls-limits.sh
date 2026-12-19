#!/usr/bin/env bash
# polls-limits.sh: the limits of Dispatch's two polls, GET /api/v1/references/questions (the
# question map) and GET /api/v1/agents/{session_id}/answers, at a base and a head commit on one
# seed, at ten times production's mean rates (routes-polls.txt: 641.7 and 374.1 requests a second).
#
#   polls-limits.sh <base> <head> <out> [--step all|base|head|control] [--control-src <dir>]
#   polls-limits.sh -h | --help
#
# From a checkout of the head, the seed at the base and then each commit's polls and writes steps:
#   packages/envoy/loadtest/polls-limits.sh <base> <head> <out>
# The negative control on that kept seed, Dispatch built from a copy of the head with its change
# uncommitted:
#   packages/envoy/loadtest/polls-limits.sh <base> <head> <out> --step control --control-src <copy>
#
# Run it from a checkout of <head>, so that loadgen, stack.sh and routes-polls.txt are the head's;
# it refuses a checkout whose HEAD is another commit. It holds LOADTEST_ROOT for its whole run
# (common.sh), as run-series.sh does, and writes everything under <out>:
#
#   1. The seed, made once by the base's server: stack.sh setup with LOADTEST_DISPATCH_COMMIT=<base>,
#      start, and seed --force --polls. With LOADTEST_REUSE_SEED=1, and always for --step control,
#      the kept seed is used instead, and refused unless seed.meta.json marks it polls and names
#      <base> as the Dispatch that made it.
#   2. Each step: stack.sh setup at its commit, refused where bin/envoy-dispatch.json's
#      dispatch_commit is not that commit, then one run-step.sh into <out>/<step> with
#      --before-window polls-check.sh, its meta.json's dispatch_commit checked again after it:
#        base-polls, head-polls   --route-mix routes-polls.txt --requests 1015.8 --events 0
#                                 --sessions 400 --warmup 0s for LOADTEST_POLLS_DURATION (30m)
#        base-writes, head-writes --events 40 --requests 0 --sessions 400 for
#                                 LOADTEST_WRITES_DURATION (10m)
#      --step all (the default) runs the four in that order; base runs base-polls and base-writes,
#      head runs head-polls and head-writes. --step control runs control-polls alone: Dispatch built
#      from --control-src, a copy of the head checkout with the control's change left uncommitted
#      (stack.sh setup with LOADTEST_DISPATCH_SRC), refused unless its build names <head> and is
#      dirty. The control runs on the same seed as the base and the head: the kept one, whatever
#      LOADTEST_REUSE_SEED says.
#   3. A polls step that summary.json sets aside (its generator broke its schedule) gives no
#      verdict: its directory moves to <out>/<step>.set-aside and the step runs once more, and the
#      run stops, naming the step, where it is set aside again.
#   4. <out>/<step>-latency.txt: loadgen server-latency over the step's dispatch.log from its window
#      start (meta.json window_start) to the log's end. For a polls step, with --routes naming both
#      polls (<out>/routes-polls-judged.txt) and --scheduled naming the step's summary.json: each
#      poll's p95, p99 and 5xx limits, a schedule of its own, its 200s against 95% of that schedule,
#      no 304, and a request line for every sent request. For a writes step, every route's server
#      time, as evidence of the revision triggers' cost beside the base's: it gates nothing.
#   5. <out>/head-cache-stats.txt: envoy_dispatch_question_blocks_cache_entries and
#      envoy_dispatch_question_blocks_cache_bytes, read every 30 s from the head polls step's
#      window start on Dispatch's own /metrics, which this tree serves on Dispatch's HTTP port
#      (cmd/dispatch's dispatchHandler; it reads no DISPATCH_METRICS_ADDR, so the stack's metrics
#      port answers nothing), and the last reading at or before the window's end.
#   6. <out>/revision-tables-stat.txt: pg_stat_user_tables' relname, n_live_tup, n_dead_tup,
#      last_autovacuum and autovacuum_count of the four question-map revision tables in the
#      database the head writes step loaded (`dispatch`), read after that step.
#   7. <out>/verdicts.txt: one line a step. The control passes as a control where its question map
#      fails on p95 and its answers poll passes.
#
# It exits 1 when a polls step fails its limits, when the control does not fail as a control must,
# or when the head's cache or revision-table readings are missing, after every step it was asked
# for has run; a step that cannot run stops it at once.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
stack=$here/stack.sh
# shellcheck source=packages/envoy/loadtest/common.sh
source "$here/common.sh"
# Help comes before resolve_paths, which makes the root.
for arg in "$@"; do
  case $arg in -h | --help) help_text ;; esac
done
resolve_paths
# Each Dispatch build below names its source itself.
unset LOADTEST_DISPATCH_COMMIT LOADTEST_DISPATCH_SRC

[ $# -ge 3 ] || usage
case $1 in -*) usage ;; esac
base_rev=$1 head_rev=$2 out=$3
shift 3
which_steps=all control_src=""
while [ $# -gt 0 ]; do
  [ $# -ge 2 ] || die "$1 needs a value"
  case $1 in
    --step) which_steps=$2 ;;
    --control-src) control_src=$2 ;;
    *) die "unknown flag '$1'" ;;
  esac
  shift 2
done
case $which_steps in
  all | base | head) [ -z "$control_src" ] || die "--control-src is for --step control alone" ;;
  control) [ -n "$control_src" ] || die "--step control needs --control-src <a copy of the head checkout with the control's change>" ;;
  *) die "--step takes all, base, head or control, not '$which_steps'" ;;
esac
polls_duration=${LOADTEST_POLLS_DURATION:-30m}
writes_duration=${LOADTEST_WRITES_DURATION:-10m}
reuse_seed=${LOADTEST_REUSE_SEED:-0}
case $reuse_seed in 0 | 1) ;; *) die "LOADTEST_REUSE_SEED takes 0 or 1, not '$reuse_seed'" ;; esac

commit_of() { git -C "$SRC" rev-parse --verify --quiet "$1^{commit}" || die "'$1' names no commit in $SRC"; }
base=$(commit_of "$base_rev")
head=$(commit_of "$head_rev")
checkout=$(git -C "$SRC" rev-parse HEAD)
[ "$checkout" = "$head" ] ||
  die "run polls-limits.sh from a checkout of the head $head, so that loadgen, stack.sh and routes-polls.txt are the head's; $SRC is at $checkout"
if [ -n "$control_src" ]; then
  [ -d "$control_src/packages/envoy/cmd/dispatch" ] || die "--control-src $control_src holds no packages/envoy/cmd/dispatch"
  control_src=$(cd -- "$control_src" && pwd -P)
fi
mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)

check_cpu_pinning
lock_root "$ROOT"
# A step started in the background goes with this script.
trap 'jobs -pr | xargs -r kill -TERM 2>/dev/null || true' EXIT

verdicts=$out/verdicts.txt
failed=()
# verdict STEP TEXT [failed]: one line of verdicts.txt; with "failed", the run exits 1 at its end.
verdict() {
  printf '%s: %s\n' "$1" "$2" >>"$verdicts"
  note "$1: $2"
  [ "${3:-}" != failed ] || failed+=("$1")
}

# build_env SHA: the environment words that build Dispatch at SHA, or from --control-src.
build_env() {
  if [ "$1" = control ]; then
    printf '%s\n' env -u LOADTEST_DISPATCH_COMMIT "LOADTEST_DISPATCH_SRC=$control_src"
  else
    printf '%s\n' env -u LOADTEST_DISPATCH_SRC "LOADTEST_DISPATCH_COMMIT=$1"
  fi
}

# setup_at SHA|control: stack.sh setup with that Dispatch, refused unless its build names it.
setup_at() {
  local -a envs
  local built
  mapfile -t envs < <(build_env "$1")
  "${envs[@]}" "$stack" setup
  built=$(jq -er .dispatch_commit "$ROOT/bin/envoy-dispatch.json")
  if [ "$1" = control ]; then
    [ "$built" = "$head" ] && [ "$(jq -r .build_dirty "$ROOT/bin/envoy-dispatch.json")" = true ] ||
      die "the control's Dispatch ($control_src) is built from $built, dirty $(jq -r .build_dirty "$ROOT/bin/envoy-dispatch.json"); want the head $head with the control's change uncommitted"
  else
    [ "$built" = "$1" ] || die "bin/envoy-dispatch.json names Dispatch $built, not the requested $1"
  fi
}

# seed_once: the seed every step runs on, made by the base, or the kept one where
# LOADTEST_REUSE_SEED=1 or --step control asks for it.
seed_once() {
  local why made
  if [ "$which_steps" = control ]; then
    why="--step control runs on the kept seed"
  elif [ "$reuse_seed" = 1 ]; then
    why="LOADTEST_REUSE_SEED=1"
  else
    setup_at "$base"
    "$stack" start
    "$stack" seed --force --polls
    return
  fi
  [ -f "$ROOT/seed.meta.json" ] && [ -f "$ROOT/polls-seed.json" ] && [ "$(jq -r '.polls // false' "$ROOT/seed.meta.json")" = true ] ||
    die "$why, and $ROOT holds no seed made with --polls; make it with a run of --step all or --step base without LOADTEST_REUSE_SEED"
  made=$(jq -r .dispatch_commit "$ROOT/seed.meta.json")
  [ "$made" = "$base" ] || die "$why, and the kept seed was made by Dispatch $made, not the base $base"
  note "reusing the seed the base made ($(jq -r .created_at "$ROOT/seed.meta.json"))"
}

# read_cache_stats DIR PID FILE: while process PID runs the step in DIR, from its window's start,
# read the question-blocks cache's two gauges from Dispatch's /metrics every 30 s into FILE.
read_cache_stats() {
  local dir=$1 pid=$2 file=$3 port body entries bytes tick=0
  wait_for_window "$dir" "$pid" >/dev/null || return 0
  port=$(jq -er .ports.dispatch "$ROOT/stack.json")
  printf '# reading\tunix_time\ttime\tentries\tbytes (http://127.0.0.1:%s/metrics)\n' "$port" >"$file"
  while lock_pid_alive "$pid"; do
    if ((tick++ % 30 == 0)) && body=$(curl -fsS --max-time 5 "http://127.0.0.1:$port/metrics" 2>/dev/null); then
      entries=$(awk '$1 == "envoy_dispatch_question_blocks_cache_entries" { print $2 }' <<<"$body")
      bytes=$(awk '$1 == "envoy_dispatch_question_blocks_cache_bytes" { print $2 }' <<<"$body")
      printf 'reading\t%s\t%s\t%s\t%s\n' "$(date -u +%s)" "$(date -u +%FT%TZ)" "${entries:--}" "${bytes:--}" >>"$file"
    fi
    sleep 1
  done
}

# cache_stats DIR READINGS: head-cache-stats.txt from the readings and the step's window.
cache_stats() {
  local dir=$1 readings=$2 file=$out/head-cache-stats.txt start end last
  start=$(jq -er .window_start "$dir/meta.json")
  end=$(jq -er .window_end "$dir/meta.json")
  last=$(awk -F'\t' -v end="$(date -d "$end" +%s)" '$1 == "reading" && $2 <= end && $4 != "-" { last = $0 } END { print last }' "$readings" 2>/dev/null || true)
  {
    printf "# Dispatch's question-blocks cache in %s (window %s to %s), read from Dispatch's own /metrics every 30 s from the window's start.\n" "$dir" "$start" "$end"
    if [ -n "$last" ]; then
      awk -F'\t' '{ printf "envoy_dispatch_question_blocks_cache_entries %s\nenvoy_dispatch_question_blocks_cache_bytes %s\nread at %s, the last reading at or before the window end\n", $4, $5, $3 }' <<<"$last"
    else
      printf 'no reading: /metrics gave no envoy_dispatch_question_blocks_cache_* gauge in the window\n'
    fi
    printf '\n'
    cat -- "$readings" 2>/dev/null || true
  } >"$file"
  rm -f -- "$readings"
  if [ -n "$last" ]; then
    verdict head-cache-stats "$(sed -n 2,3p "$file" | paste -sd' ')"
  else
    verdict head-cache-stats "no reading of the cache's gauges in the window ($file)" failed
  fi
}

# run_step NAME KIND SHA|control: one run-step.sh of KIND (polls or writes) into <out>/NAME, with
# Dispatch at SHA; for head-polls, the cache readings beside it.
run_step() {
  local name=$1 kind=$2 at=$3 dir=$out/$1 pid reader="" rc=0 made want
  local -a envs flags
  case $kind in
    polls) flags=(--duration "$polls_duration" --warmup 0s --route-mix "$here/routes-polls.txt" --requests 1015.8 --events 0 --sessions 400) ;;
    writes) flags=(--duration "$writes_duration" --events 40 --requests 0 --sessions 400) ;;
  esac
  setup_at "$at"
  mapfile -t envs < <(build_env "$at")
  "${envs[@]}" "$here/run-step.sh" "$name" --out "$dir" "${flags[@]}" --before-window "$here/polls-check.sh" &
  pid=$!
  if [ "$name" = head-polls ]; then
    read_cache_stats "$dir" "$pid" "$out/head-cache-stats.readings" &
    reader=$!
  fi
  wait "$pid" || rc=$?
  [ -z "$reader" ] || wait "$reader" || true
  ((rc == 0)) || die "step $name failed: run-step.sh exited $rc (its message above says why)"
  want=$head
  [ "$at" = control ] || want=$at
  made=$(jq -er .dispatch_commit "$dir/meta.json")
  [ "$made" = "$want" ] || die "step $name ran Dispatch $made (meta.json), not $want"
}

# set_aside_why DIR: the step's set-aside reason; a non-zero status for a step summary.json does not
# set aside.
set_aside_why() { jq -er '.set_aside.why // empty' "$1/summary.json"; }

routes=$out/routes-polls-judged.txt
printf '%s\n' 'GET /api/v1/references/questions' 'GET /api/v1/agents/{session_id}/answers' >"$routes"

# polls_step NAME SHA|control: a polls step, run once more where it is set aside, then judged.
polls_step() {
  local name=$1 at=$2 dir=$out/$1 why report=$out/$1-latency.txt rc=0 qmap answers
  run_step "$name" polls "$at"
  if why=$(set_aside_why "$dir"); then
    note "step $name is set aside: $why; it runs once more, its first attempt kept in $dir.set-aside"
    rm -rf -- "$dir.set-aside"
    mv -- "$dir" "$dir.set-aside"
    run_step "$name" polls "$at"
    why=$(set_aside_why "$dir") && die "step $name is set aside again, so it gives no verdict: $why (summary.json set_aside, $dir)"
  fi
  [ "$name" != head-polls ] || cache_stats "$dir" "$out/head-cache-stats.readings"
  "$stack" loadgen server-latency --log "$dir/dispatch.log" --from "$(jq -er .window_start "$dir/meta.json")" \
    --routes "$routes" --scheduled "$dir/summary.json" >"$report" || rc=$?
  if [ "$at" = control ]; then
    qmap=$(route_verdict "$report" 'GET /api/v1/references/questions')
    answers=$(route_verdict "$report" 'GET /api/v1/agents/{session_id}/answers')
    if [[ $qmap == FAIL:*p95* && $answers == pass ]]; then
      verdict "$name" "the question map fails on p95 and the answers poll passes, as the control must ($report)"
    else
      verdict "$name" "the control does not fail as it must: question map '$qmap', answers poll '$answers' ($report)" failed
    fi
  elif ((rc == 0)); then
    verdict "$name" "pass ($report)"
  else
    verdict "$name" "$(sed -n 's/^verdict: //p' "$report") ($report)" failed
  fi
}

# route_verdict REPORT ROUTE: the verdict cell of ROUTE's row in a server-latency report.
route_verdict() {
  awk -v route="$2" 'index($0, "| " route " |") == 1 { n = split($0, cell, " \\| "); v = cell[n]; sub(/ \|$/, "", v); print v }' "$1"
}

# writes_step NAME SHA: a writes step and its routes' server time, which gates nothing.
writes_step() {
  local name=$1 at=$2 dir=$out/$1 report=$out/$1-latency.txt
  run_step "$name" writes "$at"
  "$stack" loadgen server-latency --log "$dir/dispatch.log" --from "$(jq -er .window_start "$dir/meta.json")" >"$report" || true
  verdict "$name" "evidence only, every write route's server time in $report: $(sed -n 's/^verdict: //p' "$report")"
  [ "$name" = head-writes ] || return 0
  local file=$out/revision-tables-stat.txt rows
  {
    printf "# pg_stat_user_tables of the question-map revision tables in database dispatch after %s (%s)\n" "$name" "$dir"
    sql_dispatch -A -F $'\t' -P footer=off -c "select relname, n_live_tup, n_dead_tup, last_autovacuum, autovacuum_count
      from pg_stat_user_tables
      where relname in ('question_document_revisions', 'question_owner_revisions', 'question_project_revisions', 'question_version_revisions')
      order by relname"
  } >"$file"
  rows=$(awk -F'\t' '$1 ~ /^question_.*_revisions$/' "$file" | wc -l)
  if ((rows == 4)); then
    verdict revision-tables-stat "4 tables read ($file)"
  else
    verdict revision-tables-stat "$rows of the 4 revision tables read ($file)" failed
  fi
}

seed_once
case $which_steps in
  all)
    polls_step base-polls "$base"
    polls_step head-polls "$head"
    writes_step base-writes "$base"
    writes_step head-writes "$head"
    ;;
  base)
    polls_step base-polls "$base"
    writes_step base-writes "$base"
    ;;
  head)
    polls_step head-polls "$head"
    writes_step head-writes "$head"
    ;;
  control) polls_step control-polls control ;;
esac
((${#failed[@]} == 0)) || die "${failed[*]} failed; $verdicts holds every step's verdict"
note "every step passed; $verdicts holds every step's verdict"
