#!/usr/bin/env bash
# polls-limits.sh: the polls' limits at two commits on one seed (README.md "The polls run").
#
#   polls-limits.sh <base> <head> <out> [--step all|base|head|control] [--control-src <dir>]
#     [--page-scenario <scenario.json> [--scenario-check-version <version>]]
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
#      head runs head-polls and head-writes. --step control runs control-polls: Dispatch built from
#      --control-src, a copy of the head checkout with the control's change left uncommitted
#      (stack.sh setup with LOADTEST_DISPATCH_SRC), refused unless its build names <head> and is
#      dirty. The control runs on the same seed as the base and the head: the kept one, whatever
#      LOADTEST_REUSE_SEED says. Every one of these steps runs under LOADTEST_SIGNIN=header: its
#      Dispatch takes the identity header, whatever the caller's environment says. With
#      --page-scenario, --step control runs control-scenario after control-polls, on Dispatch built
#      from the same --control-src (8).
#   3. A polls step that summary.json sets aside (its generator broke its schedule) gives no
#      verdict. Before anything moves or runs again, the attempt's reports are written, headed as set
#      aside, and verdicts.txt records "<step> attempt <n>: set aside, no verdict: <why>", naming
#      them. The first attempt then moves to <out>/<step>.set-aside, its reports beside it
#      (<out>/<step>.set-aside-latency.txt, and <out>/head-cache-stats.set-aside.txt for head-polls),
#      and the step runs once more. A second attempt set aside stays in <out>/<step> under the step's
#      own report names, and the run stops, naming the step. A <out>/<step>.set-aside that an earlier
#      run left is refused before the step runs.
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
#   7. <out>/verdicts.txt: one line a step, and one for each attempt set aside (3). A polls or
#      scenario step passes only where loadgen server-latency exits 0 and prints `verdict: pass`. A
#      control step is judged by loadgen server-latency --control, and passes as a control only where
#      that exits 0 and prints `verdict: control passes: ...`: its question map fails on p95 (for
#      control-scenario, its scenario GET /api/v1/references/questions row too), its answers poll
#      passes, and nothing else fails but those map rows' p99. An exit status and a printed verdict
#      that disagree, or no printed verdict, fail the step.
#   8. With --page-scenario, a scenario step after the other steps of each commit it runs:
#      base-scenario and head-scenario (--step all runs both after the four above; --step base and
#      --step head each its commit's one after its two), and with --step control, control-scenario
#      after control-polls, on the control's Dispatch. Each runs on the same seed, with a polls
#      step's flags and --page-scenario <scenario.json> (and --scenario-check-version, which
#      scenario-summary.json records), under LOADTEST_SIGNIN=cookie: its Dispatch signs people in by
#      cookie, and loadgen run replays the question page from the scenario's ten clients beside the
#      polls (README.md, "The question page's replay"). A scenario step that summary.json or
#      scenario-summary.json sets aside is reported and runs once more as a polls step is (3), its
#      identity report in <out>/<step>.set-aside-identity.txt. It is judged by loadgen
#      server-latency with --scenario <step>/scenario-summary.json beside --routes and --scheduled,
#      into <out>/<step>-latency.txt, whose scenario rows take no verdict but scenario GET
#      /api/v1/references/questions, and by loadgen signin-check --step <step dir> --scenario
#      <step>/scenario-summary.json, into <out>/<step>-identity.txt, which verdicts.txt records as
#      <step> and <step>-identity. Before the step runs, a loadgen with no server-latency --scenario or
#      no signin-check stops the run, naming what it lacks.
#   9. After head-scenario (--step all and --step head, with --page-scenario), the identity check's
#      negative control: loadgen signin-check --header-control --step <out>/head-polls --scenario
#      <out>/head-scenario/scenario-summary.json, into <out>/head-polls-identity-control.txt, which
#      verdicts.txt records as head-polls-identity-control. It passes only where that command exits
#      0: a request line of head-polls, a header step with no signins.json, names a caller_kind=user
#      caller that signins.json does not list.
#
# It exits 1 when a polls or scenario step fails its limits, when a scenario step's identity check
# fails, when the identity check's header control does not pass, when a control does not fail as a
# control must, or when the head's cache or revision-table readings are missing, after every step
# it was asked for has run; a step that cannot run stops it at once.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
stack=$here/stack.sh
# shellcheck source=packages/envoy/loadtest/common.sh
source "$here/common.sh"
resolve_paths
unset LOADTEST_DISPATCH_COMMIT LOADTEST_DISPATCH_SRC
export LOADTEST_SIGNIN=header

[ $# -ge 3 ] || usage
case $1 in -*) usage ;; esac
base_rev=$1 head_rev=$2 out=$3
shift 3
which_steps=all control_src="" page_scenario="" check_version=""
while [ $# -gt 0 ]; do
  [ $# -ge 2 ] || die "$1 needs a value"
  case $1 in
    --step) which_steps=$2 ;;
    --control-src) control_src=$2 ;;
    --page-scenario) page_scenario=$(abs_file --page-scenario "$2") ;;
    --scenario-check-version) check_version=$2 ;;
    *) die "unknown flag '$1'" ;;
  esac
  shift 2
done
case $which_steps in
  all | base | head) [ -z "$control_src" ] || die "--control-src is for --step control alone" ;;
  control)
    [ -n "$control_src" ] || die "--step control needs --control-src <a copy of the head checkout with the control's change>"
    ;;
  *) die "--step takes all, base, head or control, not '$which_steps'" ;;
esac
[ -z "$check_version" ] || [ -n "$page_scenario" ] ||
  die "--scenario-check-version is the check a scenario step's scenario-summary.json records, and needs --page-scenario"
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
trap 'jobs -pr | xargs -r kill -TERM 2>/dev/null || true' EXIT

verdicts=$out/verdicts.txt
failed=()
verdict() {
  printf '%s: %s\n' "$1" "$2" >>"$verdicts"
  note "$1: $2"
  [ "${3:-}" != failed ] || failed+=("$1")
}

build_env() {
  if [ "$1" = control ]; then
    printf '%s\n' env -u LOADTEST_DISPATCH_COMMIT "LOADTEST_DISPATCH_SRC=$control_src"
  else
    printf '%s\n' env -u LOADTEST_DISPATCH_SRC "LOADTEST_DISPATCH_COMMIT=$1"
  fi
}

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

cache_stats() {
  local dir=$1 readings=$out/head-cache-stats.readings start end last
  start=$(jq -er .window_start "$dir/meta.json")
  end=$(jq -er .window_end "$dir/meta.json")
  last=$(awk -F'\t' -v end="$(date -d "$end" +%s)" '$1 == "reading" && $2 <= end && $4 != "-" { last = $0 } END { print last }' "$readings" 2>/dev/null || true)
  printf "# Dispatch's question-blocks cache in %s (window %s to %s), read from Dispatch's own /metrics every 30 s from the window's start.\n" "$dir" "$start" "$end"
  if [ -n "$last" ]; then
    awk -F'\t' '{ printf "envoy_dispatch_question_blocks_cache_entries %s\nenvoy_dispatch_question_blocks_cache_bytes %s\nread at %s, the last reading at or before the window end\n", $4, $5, $3 }' <<<"$last"
  else
    printf 'no reading: /metrics gave no envoy_dispatch_question_blocks_cache_* gauge in the window\n'
  fi
  printf '\n'
  cat -- "$readings" 2>/dev/null || true
  rm -f -- "$readings"
}

cache_verdict() {
  local file=$1 last
  last=$(sed -n '/^envoy_dispatch_question_blocks_cache_/p' "$file" | paste -sd' ')
  if [ -n "$last" ]; then
    verdict head-cache-stats "$last"
  else
    verdict head-cache-stats "no reading of the cache's gauges in the window ($file)" failed
  fi
}

run_step() {
  local name=$1 kind=$2 at=$3 dir=$out/$1 pid reader="" rc=0 made want signin=header
  local -a envs flags
  case $kind in
    polls | scenario) flags=(--duration "$polls_duration" --warmup 0s --route-mix "$here/routes-polls.txt" --requests 1015.8 --events 0 --sessions 400) ;;
    writes) flags=(--duration "$writes_duration" --events 40 --requests 0 --sessions 400) ;;
  esac
  if [ "$kind" = scenario ]; then
    signin=cookie
    flags+=(--page-scenario "$page_scenario")
    [ -z "$check_version" ] || flags+=(--scenario-check-version "$check_version")
  fi
  setup_at "$at"
  mapfile -t envs < <(build_env "$at")
  "${envs[@]}" "LOADTEST_SIGNIN=$signin" "$here/run-step.sh" "$name" --out "$dir" "${flags[@]}" --before-window "$here/polls-check.sh" &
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

set_aside_why() {
  local kind=$1 dir=$2
  jq -er '.set_aside.why // empty' "$dir/summary.json" ||
    { [ "$kind" = scenario ] && jq -er '.set_aside.why // empty' "$dir/scenario-summary.json"; }
}

routes=$out/routes-polls-judged.txt
printf '%s\n' 'GET /api/v1/references/questions' 'GET /api/v1/agents/{session_id}/answers' >"$routes"

latency_report() {
  local kind=$1 at=$2 dir=$3
  local -a flags=(--routes "$routes" --scheduled "$dir/summary.json")
  [ "$kind" != scenario ] || flags+=(--scenario "$dir/scenario-summary.json")
  [ "$at" != control ] || flags+=(--control)
  "$stack" loadgen server-latency --log "$dir/dispatch.log" --from "$(jq -er .window_start "$dir/meta.json")" "${flags[@]}"
}

identity_report() { "$stack" loadgen signin-check --step "$1" --scenario "$1/scenario-summary.json" 2>&1; }

report_set_aside() {
  local name=$1 kind=$2 at=$3 attempt=$4 kept=$5 why=$6 dir=$out/$1 rc=0
  local latency=$kept-latency.txt identity=$kept-identity.txt cache=$out/head-cache-stats${kept#"$out/$1"}.txt
  local reports=$latency heading="Set aside, no verdict: $name attempt $attempt: $why"
  [ "$kept" = "$dir" ] || heading+=$'\n'"This report names the attempt's directory $dir, where it ran; it is kept in $kept."
  {
    printf '%s\n\n' "$heading"
    latency_report "$kind" "$at" "$dir"
  } >"$latency" || rc=$?
  grep -q '^verdict: ' "$latency" || reports+=" (server-latency exited $rc and wrote no verdict line)"
  if [ "$kind" = scenario ]; then
    {
      printf '%s\n\n' "$heading"
      identity_report "$dir"
    } >"$identity" || true
    reports+=", $identity"
  fi
  if [ "$name" = head-polls ]; then
    {
      printf '%s\n\n' "$heading"
      cache_stats "$dir"
    } >"$cache"
    reports+=", $cache"
  fi
  verdict "$name attempt $attempt" "set aside, no verdict: $why (step directory $kept; reports $reports)"
}

run_judged() {
  local name=$1 kind=$2 at=$3 dir=$out/$1 kept=$out/$1.set-aside why
  [ ! -e "$kept" ] || die "$kept holds an attempt that an earlier run set aside; move it away or name another <out>"
  run_step "$name" "$kind" "$at"
  why=$(set_aside_why "$kind" "$dir") || return 0
  report_set_aside "$name" "$kind" "$at" 1 "$kept" "$why"
  mv -- "$dir" "$kept"
  note "step $name runs once more, its first attempt kept in $kept"
  run_step "$name" "$kind" "$at"
  why=$(set_aside_why "$kind" "$dir") || return 0
  report_set_aside "$name" "$kind" "$at" 2 "$dir" "$why"
  die "step $name is set aside again, so it gives no verdict: $why ($dir; its first attempt is in $kept)"
}

polls_step() {
  local name=$1 at=$2 dir=$out/$1 report=$out/$1-latency.txt rc=0
  run_judged "$name" polls "$at"
  if [ "$name" = head-polls ]; then
    cache_stats "$dir" >"$out/head-cache-stats.txt"
    cache_verdict "$out/head-cache-stats.txt"
  fi
  latency_report polls "$at" "$dir" >"$report" || rc=$?
  latency_verdict "$name" "$at" "$report" "$rc"
}

latency_verdict() {
  local name=$1 at=$2 report=$3 rc=$4 last passes='^pass$'
  [ "$at" != control ] || passes='^control passes: '
  last=$(sed -n 's/^verdict: //p' "$report")
  if [ -z "$last" ]; then
    verdict "$name" "server-latency exited $rc and wrote no verdict line ($report)" failed
  elif ((rc == 0)) && [[ $last =~ $passes ]]; then
    verdict "$name" "$last ($report)"
  elif ((rc == 0)) || [[ $last =~ ^(pass|control\ passes:) ]]; then
    verdict "$name" "FAIL: server-latency exited $rc and printed 'verdict: $last' ($report)" failed
  else
    verdict "$name" "$last ($report)" failed
  fi
}

scenario_judges() {
  local help
  help=$("$stack" loadgen server-latency -h 2>&1 || true)
  grep -Eq '^[[:space:]]+-scenario( |$)' <<<"$help" ||
    die "this checkout's loadgen server-latency has no --scenario flag, which reports and judges a scenario step's rows against its scenario-summary.json, so no scenario step can be judged; nothing of it ran"
  help=$("$stack" loadgen signin-check -h 2>&1 || true)
  if grep -qF 'unknown command "signin-check"' <<<"$help"; then
    die "this checkout's loadgen has no signin-check command, which proves a scenario step's people were signed in by cookie, so no scenario step can be judged; nothing of it ran"
  fi
}

scenario_step() {
  local name=$1 at=$2 dir=$out/$1 report=$out/$1-latency.txt identity=$out/$1-identity.txt rc=0
  scenario_judges
  run_judged "$name" scenario "$at"
  latency_report scenario "$at" "$dir" >"$report" || rc=$?
  latency_verdict "$name" "$at" "$report" "$rc"
  rc=0
  identity_report "$dir" >"$identity" || rc=$?
  if ((rc == 0)); then
    verdict "$name-identity" "pass ($identity)"
  else
    verdict "$name-identity" "$(tail -n 1 "$identity") ($identity)" failed
  fi
}

identity_control() {
  local file=$out/head-polls-identity-control.txt rc=0 last
  "$stack" loadgen signin-check --header-control --step "$out/head-polls" \
    --scenario "$out/head-scenario/scenario-summary.json" >"$file" 2>&1 || rc=$?
  last=$(tail -n 1 "$file")
  last=${last#verdict: }
  if ((rc == 0)); then
    verdict head-polls-identity-control "$last ($file)"
  else
    verdict head-polls-identity-control "$last ($file)" failed
  fi
}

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
    if [ -n "$page_scenario" ]; then
      scenario_step base-scenario "$base"
      scenario_step head-scenario "$head"
      identity_control
    fi
    ;;
  base)
    polls_step base-polls "$base"
    writes_step base-writes "$base"
    if [ -n "$page_scenario" ]; then scenario_step base-scenario "$base"; fi
    ;;
  head)
    polls_step head-polls "$head"
    writes_step head-writes "$head"
    if [ -n "$page_scenario" ]; then
      scenario_step head-scenario "$head"
      identity_control
    fi
    ;;
  control)
    polls_step control-polls control
    if [ -n "$page_scenario" ]; then scenario_step control-scenario control; fi
    ;;
esac
((${#failed[@]} == 0)) || die "${failed[*]} failed; $verdicts holds every step's verdict"
note "every step passed; $verdicts holds every step's verdict"
