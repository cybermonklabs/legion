#!/usr/bin/env bash
# run.sh BASE HEAD MEASURE: INFRA-7290's load run of Dispatch's issue reads (plan task 6 step 5;
# checks c-limits, c-boot-read, c-v1-same), in one pod of a builds Job (make-job.py). BASE, HEAD
# and MEASURE are full commits of the public repository cybermonklabs/legion: MEASURE is the
# measuring commit of decision P1, HEAD merged with the harness branch, from which the run's tools
# come (loadgen, stack.sh, the seed, the lists), while both servers are built from BASE and HEAD
# themselves. In order, each phase ending with its output uploaded to
# gs://theorem-build-io/out/infra/infra-7290/<RUN_ID>/<pod>/:
#
#   builds          P1's quiet diff of MEASURE against HEAD over every file the server binary and
#                   the web build are built from (a difference stops the run), then the normal
#                   base/head servers, plus an isolated delayed head control build, each under its
#                   own name and commit/sha256 record
#   template        a database migrated by the BASE server, the census's shapes seeded into it
#                   (seed-issue-shape, through the base's newest migration), with the copy of R7
#                   where a links read is staged; named dispatch_seed
#   writes          the writes through the stack's API after the SQL seed (loadgen issue-reads-writes:
#                   each text target's newest version and live text, coverage, steps) and targets.json;
#                   the result, settled, becomes the template every later stack.sh reset clones, and
#                   the copy of R7's gate reads it
#   head-boot       the HEAD server's first boot on a clone (migrations and fills inside stack.sh
#                   reset's 120 s), before the hours that depend on it
#   readback        every count against the shapes and the answer skeletons (loadgen issue-reads-readback)
#   forms           the dry pass of P10 (loadgen issue-reads-forms) on the BASE server: forms.json, the
#                   forms the base's window sends; a refused form stops the run
#   v1same-base     c-v1-same's base half: every entry and variant of v1-same-routes.txt for the compared
#                   issues, the project documents, the session files and every seeded project's list,
#                   with the stub listener
#   base-load       the base's unchanged 30-minute window and report, informational beside the head
#   coverage        EXPLAIN (ANALYZE, BUFFERS) of each statement of GET /api/v1/issues/{key}/coverage
#                   on the shaped issues, after the load (task 5), by auto_explain, once the owed
#                   windows the base's window left untouched are cleared
#   v1same-head     c-v1-same's head half on the HEAD server (stack.sh reset: it migrates and fills),
#                   the comparison (loadgen issue-reads-v1same compare) and the required-cell
#                   coverage of matching 200s (coverage.tsv, missing.tsv)
#   boot-read       c-boot-read's cases with curl against the HEAD server
#   forms-head      the same dry pass on the HEAD server: forms-head.json, the forms the head's window
#                   sends, and both choices of every target with the targets where they differ
#   head-load       the head's fill window, from its server's start on a clone with no stored counts
#                   until its backlink count's fill ends, then its 30-minute window, with the stack's
#                   own listener, and the report of each: c-limits and c-boot-read
#   control-load    the same window/forms on the isolated delayed head: c-limits' negative control
# Each of the three 30-minute windows runs on a clone made to owe production's count of each kind
# of window, which its worker writes through the window; the window reports what it wrote beside
# the fall of the owed counts (README.txt, "Owed windows in each load window"). The fill window owes
# none: its load starts with its server, before an owe step could run.
#
# One verdict line per check ($P-VERDICT <check> PASS|FAIL ...); exit 1 on any miss. A phase whose
# result every later phase rests on (the builds, the template, the writes, the read-back, the dry
# pass) stops the run when it fails; a check's miss is recorded and the run goes on to the end.
#
# The Job's environment: RUN_ID (the output prefix's run); INPUTS, one line per staged input,
# "<local name> <object under in/infra/infra-7290/> <generation> <sha256>" (stage.sh prints them):
# shapes.json (loadgen issue-reads-shapes' shape file), writes.json (contract, "writes.json"),
# skeletons.json (loadgen issue-reads-skeleton capture), optionally workload.json (else the
# committed packages/envoy/loadtest/issue-reads-workload.json of MEASURE) and optionally
# links-read.jsonl (a read of production's links, its keys the shapes': the seed writes the copy of
# R7 to it, and loadgen issue-reads-copy-gate holds the copy to it); DEPLOYED_RELEASE, the full
# commit of the release production ran at the capture (its OpenAPI document is the skeleton
# comparison's deployed schema); LOAD_DURATION (30m); RNG_SEED (20261203); FORMS_PARALLEL (1), the
# targets the dry pass measures at once, each target's forms still one after another (run 18's
# pass of 210,595 reads one at a time ran past two hours on the base server); V1SAME_PARALLEL (8),
# the ordinary c-v1-same reads in flight at once (128 for the compatibility run). Routes that can
# reach an answer-operation budget run alone, after every earlier read ends and before any later
# read starts, each right after up to ten unrecorded warm reads of its own with the same path,
# credential and trees header, nothing among them, the warming ending at the first answer other than
# 503 REFERENCES_TIMEOUT; the capture's warm.tsv gives each read's status and server times
# (v1same_capture). The capture compares bytes and changes no request, deadline or expected status.
# HEAD_LOAD_ONLY=1 runs builds (no control build), template, writes, forms-head and head-load
# alone, for a small read's rehearsal of the fill window (README.txt, "Head-load-only mode"): it
# needs neither skeletons.json nor DEPLOYED_RELEASE, and its verdicts are no check's.
# SNAPSHOT_TEMPLATE=1 stores the settled template as the base's copy at the writes phase's end
# (copy.sh, copy_produce; with STOP_AFTER=writes, a copy-building run that reads nothing for any
# check); TEMPLATE_SNAPSHOT="<object> <generation> <sha256>" restores that copy in the template and
# writes phases instead of seeding, writing and draining (copy_restore_template, copy_restore_writes),
# every later phase unchanged (README.txt, "The copy of the settled template"); with base-statements.jsonl
# staged, head-boot also records each base dry-pass text's plan shape on the restored copy.
# STATEMENT_CAPTURE=1 (with TEMPLATE_SNAPSHOT) runs builds, template, writes, head-boot, readback, forms
# and forms-head alone, each dry pass with every statement logged and planned, and stops: the carry
# proof's scan-list.txt, not a check's run (capture.sh; README.txt, "Statement capture").
# LIMITS_PART (L-V, L-B, L-H, L-C or L-6916, with LIMITS_PHASES and TEMPLATE_SNAPSHOT) runs builds,
# template, writes and that part's phases alone: one of the concurrent Jobs of a frozen head (parts.sh;
# README.txt, "The four Jobs of a frozen head"). V1SAME_ROUTES_COMMIT names the commit whose v1-same
# route list c-v1-same reads in place of MEASURE's (L-6916: the frozen head's measuring commit).
#
# Where a tool this calls is not yet in the repository, the call is marked `# needs: <tool>`.
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=lib.sh
source "$here/lib.sh"
# shellcheck source=kept-settle.sh
source "$here/kept-settle.sh"
# shellcheck source=kept-stats.sh
source "$here/kept-stats.sh"
# shellcheck source=copy.sh
source "$here/copy.sh"
# shellcheck source=capture.sh
source "$here/capture.sh"
# shellcheck source=parts.sh
source "$here/parts.sh"
CONTROL_DELAY_PATCH=$here/control-delay.patch
# The scope statement as the base server runs it (refs/scope.go scopeSourcesQuery, unchanged from
# b81e3d87 to c2d56297), for scope_early, which reads it before any server has run it.
SCOPE_STATEMENT=$here/scope-sources.sql

# This fixture measures the captured corpus before decisions conversion, on both builds.
say "CORPUS captured-before-decisions-conversion: hold all decisions-step phases and backfill the graph explicitly"
BASE=${1:?usage: run.sh BASE HEAD MEASURE}
HEAD=${2:?usage: run.sh BASE HEAD MEASURE}
MEASURE=${3:?usage: run.sh BASE HEAD MEASURE}
if [ -n "${STATEMENT_CAPTURE:-}" ]; then
  [ -n "${TEMPLATE_SNAPSHOT:-}" ] || fail "STATEMENT_CAPTURE restores the base's copy: TEMPLATE_SNAPSHOT names it"
  [ -z "${COVERAGE_ONLY:-}${HEAD_LOAD_ONLY:-}${SNAPSHOT_TEMPLATE:-}" ] ||
    fail "STATEMENT_CAPTURE is a mode of its own: set no COVERAGE_ONLY, HEAD_LOAD_ONLY or SNAPSHOT_TEMPLATE beside it"
  STOP_AFTER=forms-head
fi
if [ -n "${COVERAGE_ONLY:-}" ]; then
  [ -z "${SKIP_COVERAGE:-}" ] || fail "COVERAGE_ONLY cannot skip coverage"
  [ -z "${HEAD_LOAD_ONLY:-}" ] || fail "COVERAGE_ONLY and HEAD_LOAD_ONLY are two modes; set one"
  : "${COVERAGE_KEYS:?COVERAGE_ONLY needs ten non-cohort coverage targets}"
  # phase_end exits only after the archive and both uploads succeed; on_exit does the cleanup.
  STOP_AFTER=coverage
elif [ -z "${HEAD_LOAD_ONLY:-}" ]; then
  : "${DEPLOYED_RELEASE:?DEPLOYED_RELEASE names the release production ran at the capture}"
fi
DURATION=${LOAD_DURATION:-30m}
RNG_SEED=${RNG_SEED:-20261203}
FORMS_PARALLEL=${FORMS_PARALLEL:-1}
V1SAME_PARALLEL=${V1SAME_PARALLEL:-8}
# What each load window's clone owes before its clock (owe_production_windows; README.txt, "Owed
# windows in each load window"): production's newest count of each kind of owed window, as INFRA's
# controller read them (dispatch://INFRA-7290/comment/fd1d3aa0-fda9-4910-9446-b285e3004463 and
# dispatch://INFRA-7290/comment/b830c3c9-9c15-458c-9d1e-32c473af48c0): documents, messages and asks
# at 23:22Z to 23:23Z of 2026-12-09, comments at 22:58Z because the 23:22Z read timed out. An
# environment value overrides it only for a test; the run prints the value it used.
if [ -z "${PRODUCTION_OWED_WINDOWS:-}" ]; then
  PRODUCTION_OWED_WINDOWS='documents=34706 comments=199041 messages=38593 asks=13383'
  say "PRODUCTION-OWED-WINDOWS $PRODUCTION_OWED_WINDOWS (production's newest counts)"
else
  say "PRODUCTION-OWED-WINDOWS $PRODUCTION_OWED_WINDOWS (the environment's: a test's targets, not production's)"
fi
# Production's block-index work in the hour 22:00Z to 23:00Z of 2026-12-09, beside which each
# window reports its own (dispatch://INFRA-7290/comment/b2758d43-8279-4ef2-8dd5-0827d3505942), and
# production's text queue (refs_grammar_owed) at 23:22Z
# (dispatch://INFRA-7290/comment/b830c3c9-9c15-458c-9d1e-32c473af48c0).
PRODUCTION_BLOCK_INDEX_HOUR='passes=56 windows=11200 texts=890'
PRODUCTION_TEXT_QUEUE=20
# The template's readiness bound, in seconds (the writes phase's wait_store_block_index
# base-template). The copy of R7 owes about 1.43 million windows (1,354,239 of them comments) and
# about 84,000 texts; the census copy's worker drained windows at about 35 a second once its text
# queue was empty (freeze-v1same3, 200 windows a pass, 5.5-5.8 s a pass), about 41,000 s for the
# copy of R7. A run that restores the base's stored copy (TEMPLATE_SNAPSHOT) waits for none of it:
# the copy was taken after this wait read zero (copy.sh).
# make-job.py's --deadline gives the sum of every phase this bound must fit in. Every other wait
# keeps lib.sh's 7200. A diagnostic run may name a shorter bound in the environment, to stop after
# that much of the drain.
TEMPLATE_READINESS_SECONDS=${TEMPLATE_READINESS_SECONDS:-46000}
# The ask kept count (#10660) is settled in the template before the swap (kept_settle_dispatch
# base-template, bounded as the template's readiness wait beside it), so each later boot is on a
# settled clone and its wait (reset_on) reads settled at once; KEPT_SETTLE_SECONDS bounds that one.
KEPT_SETTLE_SECONDS=${KEPT_SETTLE_SECONDS:-600}
# A Dispatch's boot passes run before it listens, and the first boot of a freshly seeded copy of
# production's issues runs past stack.sh's default 120 s wait (run 1 timed out in the writes phase);
# each boot's time is in its phase's RESET line and the head's in HEAD-BOOT.
export LOADTEST_DISPATCH_HEALTHZ_SECONDS=${LOADTEST_DISPATCH_HEALTHZ_SECONDS:-10800}
SHAPES=$IN/shapes.json
WRITES=$IN/writes.json
SKELETONS=$IN/skeletons.json
LINKS_READ=$IN/links-read.jsonl
TARGETS=$IN/targets.json
FORMS=$IN/forms.json
FORMS_HEAD=$IN/forms-head.json
V1SAME_LIST=$SRC/packages/envoy/internal/dispatch/api/testdata/v1-same-routes.txt
# The longest fill window: a fill that has not ended by then fails the window.
FILL_SECONDS=${FILL_SECONDS:-7200}

on_exit() {
  local status=$?
  phase_end "exit=$status"
  [ -z "${STUB_PID:-}" ] || kill "$STUB_PID" 2> /dev/null
  [ ! -f "$LOADTEST_ROOT/stack.json" ] || stack stop > /dev/null 2>&1
}
trap on_exit EXIT

# swap_template: the database dispatch, Dispatch stopped, becomes the template dispatch_seed.
swap_template() {
  stack stop dispatch
  q postgres 'drop database if exists dispatch_seed' > /dev/null && q postgres 'alter database dispatch rename to dispatch_seed' > /dev/null ||
    fail "rename dispatch to dispatch_seed"
}

# DRAIN_TUNE=1 (off by default): the template's drain alone runs with two of FillAtN's planner and
# memory settings (fill-jobs lib.sh, start_postgres; it sets no work_mem, so work_mem keeps its
# value). The R7 copy's drain ran one block-index pass about every 250 s under the stack's settings
# (freeze-limits4), and this tells whether those settings are the cause. alter system and a reload
# reach every backend at its next statement. drain_tune_reset takes them back before the copy gate
# and anything timed, and reads each by SHOW on the server's own login and database (postgres on
# dispatch) until it reads what it read before the drain; otherwise the run stops. Settings change
# no row, index or statistic the timed reads see.
DRAIN_TUNE_SETTINGS='effective_cache_size=24GB maintenance_work_mem=2GB'
declare -A DRAIN_TUNE_BEFORE=()
drain_tune_set() {
  local pair name now tries
  for pair in $DRAIN_TUNE_SETTINGS; do
    name=${pair%%=*}
    DRAIN_TUNE_BEFORE[$name]=$(q dispatch "show $name") || fail "DRAIN-TUNE read $name before the drain"
    q postgres "alter system set $name = '${pair#*=}'" > /dev/null || fail "DRAIN-TUNE set $pair"
  done
  q postgres 'select pg_reload_conf()' > /dev/null || fail "DRAIN-TUNE reload"
  for pair in $DRAIN_TUNE_SETTINGS; do
    name=${pair%%=*}
    for tries in $(seq 1 30); do
      now=$(q dispatch "show $name") || fail "DRAIN-TUNE read $name"
      [ "$now" = "${pair#*=}" ] && break
      sleep 1
    done
    [ "$now" = "${pair#*=}" ] || fail "DRAIN-TUNE $name reads $now after the reload, not ${pair#*=}"
    say "DRAIN-TUNE set $name=$now for the template's drain (it read ${DRAIN_TUNE_BEFORE[$name]}); work_mem=$(q dispatch 'show work_mem') unchanged"
  done
}
drain_tune_reset() {
  local pair name now tries
  for pair in $DRAIN_TUNE_SETTINGS; do
    q postgres "alter system reset ${pair%%=*}" > /dev/null || fail "DRAIN-TUNE reset ${pair%%=*}"
  done
  q postgres 'select pg_reload_conf()' > /dev/null || fail "DRAIN-TUNE reload after the drain"
  for pair in $DRAIN_TUNE_SETTINGS; do
    name=${pair%%=*}
    for tries in $(seq 1 30); do
      now=$(q dispatch "show $name") || fail "DRAIN-TUNE read $name after the drain"
      [ "$now" = "${DRAIN_TUNE_BEFORE[$name]}" ] && break
      sleep 1
    done
    [ "$now" = "${DRAIN_TUNE_BEFORE[$name]}" ] ||
      fail "DRAIN-TUNE $name reads $now after the reset, not ${DRAIN_TUNE_BEFORE[$name]}, the value every other check runs with"
    say "DRAIN-TUNE reset $name=$now, the value every other check runs with (SHOW as postgres on dispatch, the server's login and database)"
  done
}

# report_step NAME STEP OUT [ARGS...]: loadgen issue-reads-report ARGS over the step directory
# STEP, its output in OUT.txt and the step's ISSUE-READS.md, each opening with the server's line.
# Sets REPORT_STATUS.
report_step() {
  local name=$1 step=$2 out=$3
  shift 3
  # needs: loadgen issue-reads-report
  stack loadgen issue-reads-report "$@" "$step" > "$out.raw" 2>&1
  REPORT_STATUS=$?
  { server_line; echo "FORMS parallel=$FORMS_PARALLEL: each window sends the forms of its own server's dry pass"; cat "$out.raw"; cat "$PHASE_DIR/text-trees-hits.txt" "$PHASE_DIR/approvals-at-cut.txt" 2> /dev/null; } > "$out.txt"
  if [ -f "$step/ISSUE-READS.md" ]; then
    { server_line; echo; cat "$step/ISSUE-READS.md"; } > "$step/ISSUE-READS.md.new" && mv -f "$step/ISSUE-READS.md.new" "$step/ISSUE-READS.md"
  fi
  sed "s/^/$P-$name-REPORT /" "$out.txt"
  say "$name report exit=$REPORT_STATUS"
}

# backlink_count_table: BACKLINK_COUNT, t where the running clone holds the backlink count's
# definitions (public.issue_backlink_count_definitions, the count's first migration), else f. A
# failed read fails the run.
backlink_count_table() {
  BACKLINK_COUNT=$(q dispatch "select to_regclass('public.issue_backlink_count_definitions') is not null") ||
    fail "read whether the database holds issue_backlink_count_definitions"
  case $BACKLINK_COUNT in
    t | f) ;;
    *) fail "read whether the database holds issue_backlink_count_definitions: psql answered '$BACKLINK_COUNT'" ;;
  esac
}

# backlink_fill_read LOG: the definition the running head process holds and its fill's record:
# FILL_DEFINITION, FILL_STARTED and FILL_ENDED (fill_started_at and fill_ended_at,
# refs.BacklinkWorker.endFill), each empty where there is none. LOG is the process's log of this
# reset (stack.sh truncates it at each start), and its last identity line names the definition:
# `dispatch: backlink count definition registered` with its definition=<id>
# (refs.BacklinkIdentity.Refresh logs each registration, a reused definition's too), while a later
# `dispatch: backlink count definition unverifiable` means the process holds none
# (BacklinkIdentity.unverifiable drops it) until it logs a registration again. Another
# definition's record never counts. A failed read of LOG or of the row fails the run.
backlink_fill_read() {
  local log=$1 lines line row registered='msg="dispatch: backlink count definition registered"' re=' definition=([0-9a-f]{64})( |$)'
  FILL_DEFINITION='' FILL_STARTED='' FILL_ENDED=''
  [ -r "$log" ] || fail "no Dispatch log at $log to read the backlink count definition from"
  lines=$(grep -E 'msg="dispatch: backlink count definition (registered|unverifiable)"' "$log")
  [ $? -le 1 ] || fail "read the backlink count definition's lines of $log"
  line=${lines##*$'\n'}
  [[ $line == *"$registered"* && $line =~ $re ]] || return 0
  FILL_DEFINITION=${BASH_REMATCH[1]}
  row=$(q dispatch "select fill_started_at, fill_ended_at from public.issue_backlink_count_definitions where id = '$FILL_DEFINITION'") ||
    fail "read the fill of backlink count definition $FILL_DEFINITION"
  IFS='|' read -r FILL_STARTED FILL_ENDED <<< "$row"
}

# wait_backlink_fill LOG: P1: at a head that holds the backlink count (#6552), the head's dry pass
# and the control's window start once the count's fill has stored every issue under the definition
# the running head process holds (backlink_fill_read), which a definition the process reuses may
# hold already. A registration that fails at boot is tried again each second
# (refs.RunBacklinkIdentity), so the wait reads every 10 s for up to 2 h; the minutes before it are
# reported apart. A server without the count's table has no fill to wait for.
wait_backlink_fill() {
  local log=$1 wait_started=$SECONDS
  backlink_count_table
  [ "$BACKLINK_COUNT" = t ] ||
    { say "FILL no issue_backlink_count_definitions in this database: no backlink count fill to wait for"; return 0; }
  while :; do
    backlink_fill_read "$log"
    [ -z "$FILL_ENDED" ] || break
    [ $((SECONDS - wait_started)) -lt 7200 ] ||
      fail "the backlink count's fill did not end within 2 h: definition ${FILL_DEFINITION:-none} (the last identity line of $log), fill_started_at=${FILL_STARTED:-none} fill_ended_at=none"
    sleep 10
  done
  say "FILL backlink count definition $FILL_DEFINITION (the last registered in $log) fill_started_at=$FILL_STARTED fill_ended_at=$FILL_ENDED, after $((SECONDS - wait_started)) s of waiting"
}

# build_of NAME: the build a window's server is, by which each caller of the v1 issue read sends its
# form (loadgen issue-reads -build): base for the base's, head for the head's and its control's.
build_of() {
  case $1 in
    base) echo base ;;
    *) echo head ;;
  esac
}

# kept_window WINDOW: the ask kept count as a window's clock starts (KEPT-WINDOW, one reading of
# kept-settle.sh's statement), beside the wait its server's reset_on made.
kept_window() {
  say "KEPT-WINDOW $1 $(PATH="$PGBIN:$PATH" kept_settle_read -h 127.0.0.1 -p "$(pg_port)" -U postgres -d dispatch | paste -sd' ')"
}

# fill_window NAME FORMS: the fill window (c-limits, c-boot-read; plan task 6 step 4), on a NAME
# server it starts itself on a clone of the template, which holds no stored count. The window starts
# with the server: the driver plans its load first and waits for the server's first healthy answer
# (-wait-healthy), so this stops the Dispatch of the phase before, which would answer it, starts the
# driver, and then resets, with no wait for the ask kept count (the caller settles it after the
# window). The driver sends the window's load into $PHASE_DIR/fill, each hidden-query target in the
# form FORMS chose and the v1 issue read in its two parts, and the window ends when the fill of the
# definition the process holds has ended (backlink_fill_read, each second): run.sh then makes the
# driver's -until-file, after which it sends no arrival and lets each request in flight finish. A fill
# that has not ended within FILL_SECONDS ends the window too. The process's log is
# $PHASE_DIR/step/dispatch.log, which the 30-minute window after it reads on, and
# $PHASE_DIR/fill/dispatch.log is a link to it. Prints the FILL-WINDOW line (the definition, its
# fill's start and end, the passes the process runs, from its `dispatch: backlink count fill passes`
# line, and the seconds since the reset returned, up to half a second after the first healthy answer);
# returns 1 where the window did not run or the fill did not end in it, and stops the run where no
# server started for the 30 minutes after it. Each minute of the window it samples the pod's CPU
# (cpu_sampler_start, $PHASE_DIR/fill-cpu-samples.txt). pg_stat_statements is reset before the server
# starts, so its snapshot at the window's end ($PHASE_DIR/fill-pg-stat-statements.json) and the
# closure and count statements' buffers (buffer_summary) hold the boot's statements too; the kept
# count worker's work (kept_begin, kept_end) is read from the reset's return on.
fill_window() {
  local name=$1 forms=$2 fill=$PHASE_DIR/fill log=$PHASE_DIR/step/dispatch.log driver driver_status=0 started passes
  mkdir -p "$fill" && cp -f "$WORKLOAD" "$fill/workload.json" && cp -f "$TARGETS" "$fill/targets.json" && cp -f "$forms" "$fill/forms.json" ||
    fail "make the fill window's step $fill"
  q postgres 'select pg_stat_statements_reset()' > /dev/null || fail "reset pg_stat_statements before the fill window"
  stack stop dispatch || fail "stop the Dispatch of the phase before the fill window"
  # needs: loadgen issue-reads -until-file -wait-healthy
  stack loadgen issue-reads -workload "$WORKLOAD" -targets "$TARGETS" -forms "$forms" -build "$(build_of "$name")" \
    -duration "${FILL_SECONDS}s" -until-file "$fill/fill-ended" -wait-healthy "${LOADTEST_DISPATCH_HEALTHZ_SECONDS}s" \
    -out "$fill" -rng-seed "$RNG_SEED" > "$PHASE_DIR/fill-driver.log" 2>&1 &
  driver=$!
  PREWARM=1 KEPT_SETTLE_AT_RESET=0 reset_on "$name" real "$log"
  started=$SECONDS
  ln -f "$log" "$fill/dispatch.log" && cp -f "$BIN/envoy-dispatch.json" "$fill/dispatch-build.json" ||
    fail "link the server's log and build record into the fill window's step $fill"
  kept_begin "$name-fill-window" dispatch
  cpu_sampler_start "$PHASE_DIR/fill-cpu-samples.txt"
  kept_window "$name-fill"
  drains "$name-load-start" "$name"
  while :; do
    backlink_fill_read "$log"
    [ -z "$FILL_ENDED" ] && kill -0 "$driver" 2> /dev/null && [ $((SECONDS - started)) -lt "$FILL_SECONDS" ] || break
    sleep 1
  done
  : > "$fill/fill-ended"
  wait "$driver" || driver_status=$?
  cpu_sampler_stop
  if statements_snapshot "$PHASE_DIR/fill-pg-stat-statements.json" "$name-fill-window"; then
    buffer_summary "$PHASE_DIR/fill-pg-stat-statements.json" "$name-fill-window"
  else
    verdict "$name-fill-statements" FAIL "snapshot pg_stat_statements at the fill window's end; the window's report and c-limits stand"
  fi
  kept_end "$name-fill-window" dispatch
  passes=$(grep -E 'msg="dispatch: backlink count fill passes"' "$log" | tail -n 1 | grep -oE ' passes=[0-9]+' | cut -d= -f2)
  say "FILL-WINDOW build=$name definition=${FILL_DEFINITION:-none} fill_started_at=${FILL_STARTED:-none} fill_ended_at=${FILL_ENDED:-none} passes=${passes:-unlogged} seconds=$((SECONDS - started))"
  tail -n 20 "$PHASE_DIR/fill-driver.log" | sed "s/^/$P-$name-FILL-DRIVER /"
  fill_costs "$log" "$PHASE_DIR/fill-cost.txt"
  [ "$driver_status" = 0 ] ||
    { verdict "$name-fill-driver" FAIL "loadgen issue-reads exit=$driver_status (fill-driver.log)"; return 1; }
  [ -n "$FILL_ENDED" ] ||
    { verdict "$name-fill-driver" FAIL "the fill of definition ${FILL_DEFINITION:-none} did not end within $FILL_SECONDS s of the server's start"; return 1; }
}

# fill_costs LOG OUT: where a links read was staged, the first-run cost per link of each of the
# read's three issues in this fill: from LOG's first `dispatch: backlink count stored` line of the
# issue under the fill's definition, committed_at less claimed_at, over the issue's links in the
# copy (the writes phase's copy-gate.json), beside production's 0.42 ms a link (spec Design, "The
# cutover"). One FILL-COST line per issue, kept in OUT.
fill_costs() {
  local log=$1 out=$2 gate key links line claimed committed ms
  [ -s "$LINKS_READ" ] || return 0
  gate=$(ls "$OUT"/*-writes/copy-gate.json 2> /dev/null | head -n 1)
  : > "$out"
  for key in $(jq -r 'select(.part == "links_by_rank") | .three[].key' "$LINKS_READ"); do
    links=$(jq -r --arg n "$key links" '.[] | select(.name == $n) | .copy' "$gate" 2> /dev/null)
    line=$(grep -E "msg=\"dispatch: backlink count stored\".* definition=${FILL_DEFINITION:-none} issue=$key( |$)" "$log" | head -n 1)
    claimed=$(grep -oE ' claimed_at=[^ ]+' <<< "$line" | cut -d= -f2-)
    committed=$(grep -oE ' committed_at=[^ ]+' <<< "$line" | cut -d= -f2-)
    if [ -n "$claimed" ] && [ -n "$committed" ] && [[ $links =~ ^[1-9][0-9]*$ ]]; then
      ms=$(python3 -c 'import sys; from datetime import datetime as d; p = lambda s: d.fromisoformat(s.replace("Z", "+00:00")); print(f"{(p(sys.argv[2]) - p(sys.argv[1])).total_seconds() * 1000:.1f}")' "$claimed" "$committed")
      printf 'FILL-COST issue=%s links=%s count_ms=%s ms_per_link=%s production_ms_per_link=0.42 passes=%s\n' "$key" "$links" "$ms" \
        "$(awk -v m="$ms" -v l="$links" 'BEGIN { printf "%.4f", m / l }')" "${passes:-unlogged}" >> "$out"
    else
      printf 'FILL-COST issue=%s links=%s count unread: no stored line of definition %s in the log, or no links in the gate\n' "$key" "${links:-none}" "${FILL_DEFINITION:-none}" >> "$out"
    fi
  done
  sed "s/^/$P-/" "$out"
}

# load_window NAME FORMS: the driver's window on the running Dispatch, whose log is
# $PHASE_DIR/step/dispatch.log, sending each hidden-query target the form FORMS chose for it.
# Before its clock the clone owes production's windows (owe_production_windows) and the counts
# are read (window_debt_start); after the driver and the statements' snapshot they are read again
# with the worker's passes over the window (window_debt_end): window-debt.txt, window-debt.json.
# The kept count worker's work (kept_begin, kept_end) and the closure and count statements' buffers
# (buffer_summary) are read over the clock's stretch.
load_window() {
  local step=$PHASE_DIR/step forms=$2 driver_status=0 snapshot_status=0
  cp -f "$BIN/envoy-dispatch.json" "$step/dispatch-build.json"
  # The report reads the workload, the targets and the forms from the step directory.
  cp -f "$WORKLOAD" "$step/workload.json" && cp -f "$TARGETS" "$step/targets.json" && cp -f "$forms" "$step/forms.json" ||
    { verdict "$1-driver" FAIL "copy the workload, targets and forms into the step"; return 1; }
  owe_production_windows "$1" "$PHASE_DIR/window-debt.txt" ||
    { verdict "$1-driver" FAIL "owe production's windows on the clone before the clock (window-debt.txt)"; return 1; }
  window_debt_start "$1" "$step/dispatch.log" "$PHASE_DIR/window-debt.txt" ||
    { verdict "$1-driver" FAIL "read the owed windows and the Dispatch log's offset before the clock (window-debt.txt)"; return 1; }
  # needs: loadgen issue-reads
  text_trees_statio > "$PHASE_DIR/text-trees-statio.before" || { verdict "$1-driver" FAIL "read text_trees' buffer counts before the clock"; return 1; }
  kept_window "$1"
  q postgres 'select pg_stat_statements_reset()' > /dev/null || { verdict "$1-driver" FAIL "reset pg_stat_statements before the clock"; return 1; }
  kept_begin "$1-window" dispatch
  cpu_sampler_start "$PHASE_DIR/cpu-samples.txt"
  stack loadgen issue-reads -workload "$WORKLOAD" -targets "$TARGETS" -forms "$forms" -build "$(build_of "$1")" -duration "$DURATION" \
    -out "$step" -rng-seed "$RNG_SEED" > "$PHASE_DIR/driver.log" 2>&1 || driver_status=$?
  cpu_sampler_stop
  # Read before any later collector/reset, including when a partly completed driver failed.
  statements_snapshot "$PHASE_DIR/pg-stat-statements.json" "$1-window" || snapshot_status=$?
  [ "$snapshot_status" != 0 ] || buffer_summary "$PHASE_DIR/pg-stat-statements.json" "$1-window"
  kept_end "$1-window" dispatch
  # A failed end reading is its own verdict: the window's report and c-limits stand.
  window_debt_end "$1" "$step/dispatch.log" "$PHASE_DIR/window-debt.txt" "$PHASE_DIR/window-debt.json" ||
    verdict "$1-window-debt" FAIL "$WINDOW_DEBT_ERROR (window-debt.txt); the window's report and c-limits stand"
  [ "$snapshot_status" = 0 ] || return 1
  [ "$driver_status" = 0 ] ||
    { tail -n 60 "$PHASE_DIR/driver.log"; verdict "$1-driver" FAIL "loadgen issue-reads exit=$driver_status (statements saved)"; return 1; }
  text_trees_statio > "$PHASE_DIR/text-trees-statio.after" || { verdict "$1-driver" FAIL "read text_trees' buffer counts after the clock"; return 1; }
  text_trees_hits "$1" > "$PHASE_DIR/text-trees-hits.txt"
  approval_cut_statements > "$PHASE_DIR/approvals-at-cut.txt" || { verdict "$1-driver" FAIL "read openApprovalAsksAtCutStatement from pg_stat_statements"; return 1; }
  sed "s/^/$P-$1-/" "$PHASE_DIR/approvals-at-cut.txt"
  sed "s/^/$P-/" "$PHASE_DIR/text-trees-hits.txt"
  tail -n 20 "$PHASE_DIR/driver.log" | sed "s/^/$P-$1-DRIVER /"
}

# statements_snapshot FILE LABEL: all rows and installed-version columns, including full query
# text, database/role names and eviction/reset information. Rank the saved data, not a second SQL
# read. Only the log truncates query text. A failed read/parse never publishes a complete FILE.
statements_snapshot() {
  local file=$1 label=$2
  if ! q postgres "select jsonb_build_object(
      'captured_at', clock_timestamp(),
      'extension_version', (select extversion from pg_extension where extname = 'pg_stat_statements'),
      'columns', (select jsonb_agg(attname order by attnum) from pg_attribute
        where attrelid = 'pg_stat_statements'::regclass and attnum > 0 and not attisdropped),
      'pg_stat_statements_info', (select to_jsonb(i) from pg_stat_statements_info i),
      'statements', (select coalesce(jsonb_agg(to_jsonb(s) ||
        jsonb_build_object('database_name', d.datname, 'role_name', r.rolname)), '[]'::jsonb)
        from pg_stat_statements s left join pg_database d on d.oid = s.dbid
        left join pg_roles r on r.oid = s.userid))" > "$file.partial" 2> "$file.error.log"; then
    cat "$file.error.log" >&2
    verdict "$label-statements" FAIL "read complete pg_stat_statements snapshot ($file.partial, $file.error.log)"
    return 1
  fi
  if ! python3 - "$file.partial" "$P" "$label" <<'STATEMENTS_SUMMARY'
from decimal import Decimal, ROUND_DOWN
import json
import sys

path, prefix, label = sys.argv[1:]
with open(path) as source:
    snapshot = json.load(source, parse_float=Decimal)
columns, rows, info = (snapshot[k] for k in
                       ("columns", "statements", "pg_stat_statements_info"))
assert snapshot["extension_version"] and isinstance(columns, list) and columns
assert isinstance(info, dict) and all(k in info for k in ("dealloc", "stats_reset"))
assert isinstance(rows, list)
assert all(set(row) == set(columns) | {"database_name", "role_name"} for row in rows)
total = sum((Decimal(str(row["total_exec_time"])) for row in rows), Decimal(0))
print(f"{prefix}-STATEMENTS {label} rows={len(rows)} columns={len(columns)} "
      f"total_ms={total:.3f} dealloc={info['dealloc']} stats_reset={info['stats_reset']}")
for rank, row in enumerate(sorted(rows, key=lambda r: r["total_exec_time"], reverse=True)[:10], 1):
    elapsed = Decimal(str(row["total_exec_time"]))
    share = (100 * elapsed / total if total else Decimal(0)).quantize(
        Decimal("0.000001"), rounding=ROUND_DOWN)
    query = json.dumps(" ".join((row["query"] or "").split())[:180])
    print(f"{prefix}-STATEMENTS-TOP {label} rank={rank} database={row['database_name']} "
          f"role={row['role_name']} queryid={row['queryid']} calls={row['calls']} "
          f"mean_ms={row['mean_exec_time']:.3f} total_ms={elapsed:.3f} "
          f"share_pct={share:.6f} query={query}")
STATEMENTS_SUMMARY
  then
    verdict "$label-statements" FAIL "parse/summarize complete pg_stat_statements snapshot ($file.partial)"
    return 1
  fi
  mv -f "$file.partial" "$file" ||
    { verdict "$label-statements" FAIL "save complete pg_stat_statements snapshot $file"; return 1; }
  verdict "$label-statements" PASS "complete snapshot $file"
}

# The statements c-v1-same's references read waits on, as pg_stat_statements keeps their text: PostgreSQL
# 18 keeps no comment before a statement, so refs.ClosureTag is gone and each is told by its own
# start, blanks folded: the closure's out and in statements (refs/closure.go) and the loaders of
# resolveNodes it names their nodes with (refs/graph.go), the same files at the base ccd91893 and
# the head f98ad18b. The graph read sends the same loaders, which pg_stat_statements cannot tell
# apart. COUNT_STATEMENT_RX is backlinkCountSQL's form, the count the fill and the issue read run.
CLOSURE_STATEMENT_RX='^(with own_documents as \(|select id, made_by, made_at, state, visibility from graph_nodes where kind = '\
'|select i\.key, i\.project_key, i\.title, i\.status, i\.created_by, |select a\.id::text, a\.ref_key, a\.issue_key, '\
'|select d\.node_id, d\.block_id, d\.excerpt, |select k\.id::text, k\.issue_key, |select c\.id::text, c\.issue_key, '\
'|select m\.id::text, m\.issue_key, |select c\.project_key, c\.id, c\.title, f\.made_at, )'
COUNT_STATEMENT_RX='^select to_id, count\(\*\)::int from \('

# buffer_summary FILE LABEL: from a statements_snapshot FILE, dispatch's statements summed, then each
# closure statement (CLOSURE_STATEMENT_RX) and each count statement (COUNT_STATEMENT_RX) with its
# shared blocks hit and read per call: whether the statements c-v1-same's references read waits on
# read from outside shared_buffers, and whether the count's did
# (dispatch://INFRA-7290/comment/688026e5-4a69-416c-aa9d-12c99d3370a9). BUFFERS lines; a summary that
# fails prints BUFFERS-FAILED and the run goes on.
buffer_summary() {
  python3 - "$1" "$P-BUFFERS $2" "$CLOSURE_STATEMENT_RX" "$COUNT_STATEMENT_RX" <<'BUFFER_SUMMARY' || say "BUFFERS-FAILED summarize $1"
import json
import re
import sys

path, head, closure, count = sys.argv[1:]
with open(path) as source:
    rows = [r for r in json.load(source)["statements"] if r["database_name"] == "dispatch"]
print(f"{head} kind=all statements={len(rows)} calls={sum(r['calls'] for r in rows)} "
      f"shared_blks_hit={sum(r['shared_blks_hit'] for r in rows)} shared_blks_read={sum(r['shared_blks_read'] for r in rows)}")
for r in sorted(rows, key=lambda r: -r["total_exec_time"]):
    text = " ".join((r["query"] or "").split())
    kind = "closure" if re.match(closure, text) else "count" if re.match(count, text) else None
    if kind is None:
        continue
    calls = r["calls"] or 1
    print(f"{head} kind={kind} queryid={r['queryid']} toplevel={r['toplevel']} calls={r['calls']} "
          f"hit_per_call={r['shared_blks_hit'] / calls:.1f} read_per_call={r['shared_blks_read'] / calls:.1f} "
          f"shared_blks_hit={r['shared_blks_hit']} shared_blks_read={r['shared_blks_read']} "
          f"mean_ms={r['mean_exec_time']:.3f} max_ms={r['max_exec_time']:.3f} text={json.dumps(text[:120])}")
BUFFER_SUMMARY
}

# buffer_sampler_start OUT: each second, on one connection (psql's \watch), the running totals of
# buffer_summary's statements as pg_stat_statements holds them, one line each, with dispatch's
# statements summed on a line of kind all: the UTC time, the kind, queryid, toplevel, calls, shared
# blocks hit, read, dirtied and written, rows and total ms. The phase's snapshot has each queryid's
# text; the differences between samples place a read against what ran beside it.
# buffer_sampler_stop ends it.
buffer_sampler_start() {
  BUFFER_SAMPLES=$1
  printf '%s\n' "select to_char(clock_timestamp() at time zone 'UTC', 'HH24:MI:SS.MS'), kind, queryid, toplevel, calls,
      shared_blks_hit, shared_blks_read, shared_blks_dirtied, shared_blks_written, n_rows, round(total_exec_time::numeric, 3)
    from (select case when t.text ~ \$rx\$$CLOSURE_STATEMENT_RX\$rx\$ then 'closure' else 'count' end as kind, s.queryid, s.toplevel,
        s.calls, s.shared_blks_hit, s.shared_blks_read, s.shared_blks_dirtied, s.shared_blks_written, s.rows as n_rows, s.total_exec_time
      from pg_stat_statements s join pg_database d on d.oid = s.dbid
        cross join lateral (select btrim(regexp_replace(left(s.query, 300), '\s+', ' ', 'g')) as text) t
      where d.datname = 'dispatch' and (t.text ~ \$rx\$$CLOSURE_STATEMENT_RX\$rx\$ or t.text ~ \$rx\$$COUNT_STATEMENT_RX\$rx\$)
    union all
    select 'all', null, null, sum(s.calls), sum(s.shared_blks_hit), sum(s.shared_blks_read), sum(s.shared_blks_dirtied),
        sum(s.shared_blks_written), sum(s.rows), sum(s.total_exec_time)
      from pg_stat_statements(false) s join pg_database d on d.oid = s.dbid where d.datname = 'dispatch') x \\watch 1" |
    env -i PATH="$PATH" PGOPTIONS=--client-min-messages=warning "$PGBIN/psql" -X -q -tA -h 127.0.0.1 -p "$(pg_port)" -U postgres -d postgres -F '|' \
      > "$BUFFER_SAMPLES" 2> "$BUFFER_SAMPLES.err" &
  BUFFER_SAMPLER=$!
}
buffer_sampler_stop() {
  [ -n "${BUFFER_SAMPLER:-}" ] || return 0
  kill "$BUFFER_SAMPLER" 2> /dev/null
  wait "$BUFFER_SAMPLER" 2> /dev/null
  BUFFER_SAMPLER=''
  say "BUFFER-SAMPLES $(grep -c '|all|' "$BUFFER_SAMPLES") samples in $BUFFER_SAMPLES"
  [ ! -s "$BUFFER_SAMPLES.err" ] || sed "s/^/$P-BUFFER-SAMPLES error /" "$BUFFER_SAMPLES.err" | head -n 5
}

# The relations the closure's plans read on the copy of R7, at the base and at H9 alike
# (step2-h9/limits/closure-explain: closure-base.txt and closure-head.txt, statements A to D, each
# table and index they scan), the indexes the count's plan adds (count-head-as-is.txt) and
# graph_tuples, for buffercache_read: what of the closure's relations shared buffers hold at a
# capture's start and end (the architect, Envoy 1b0cc316).
BUFFERCACHE_TABLES='artifacts,ask_block_refs,ask_blocks,asks,block_refs,comment_block_refs,comment_blocks,comments,document_blocks,graph_nodes,graph_tuples,issues,message_block_refs,message_blocks,messages,refs'
BUFFERCACHE_INDEXES='artifacts_id_text,artifacts_issue_key,artifacts_pkey,ask_block_refs_pkey,ask_block_refs_to,ask_block_refs_to_block_range,'\
'ask_blocks_node_id,ask_blocks_pkey,asks_issue_key,asks_pkey,block_refs_pkey,block_refs_to_block_range,block_refs_to_source,comment_block_refs_to,'\
'comment_block_refs_to_block_range,comment_blocks_node_id,comment_blocks_pkey,comments_id_text,comments_issue_created,document_blocks_node_id,'\
'document_blocks_pkey,graph_nodes_hidden,graph_nodes_pkey,issues_pkey,message_block_refs_to,message_block_refs_to_block_range,'\
'message_blocks_node_id,message_blocks_pkey,messages_issue_roots,refs_pkey,refs_to,refs_to_block_range,'\
'artifacts_ref_key_key,block_refs_node_address,graph_tuples_as_of_in,graph_tuples_current,issues_parent_key'

# buffercache_read POINT: appends to $PHASE_DIR/buffercache.txt, at POINT of a capture
# (capture-start, capture-end), the shared buffers each of those relations of dispatch holds
# (pg_buffercache, read from the database postgres, so dispatch's schema gains nothing, beside each
# relation's file node from dispatch's pg_class), as `time|point|buffers|relation|relkind|relpages|
# buffers|dirty`, with `time|point|totals|shared_buffers|used|dispatch`; and each relation's
# pg_statio counters, as `time|point|statio|relation|table or index|heap read|heap hit|index read|
# index hit`. Without pg_buffercache (BUFFERCACHE=false) the statio lines alone. A failed read prints
# BUFFERCACHE-FAILED and the capture goes on.
buffercache_read() {
  local point=$1 out=$PHASE_DIR/buffercache.txt at map nodes rows totals statio names
  names="{$BUFFERCACHE_TABLES,$BUFFERCACHE_INDEXES}"
  at=$(date -u +%T.%3N)
  if $BUFFERCACHE; then
    map=$(q dispatch "select pg_relation_filenode(c.oid) || ':' || c.relname || ':' || c.relkind::text || ':' || c.relpages
      from pg_class c where c.relnamespace = 'public'::regnamespace and c.relname = any('$names'::text[]) order by c.relname") &&
      nodes=$(cut -d: -f1 <<< "$map" | paste -sd,) &&
      rows=$(q postgres "select relfilenode || ':' || count(*) || ':' || count(*) filter (where isdirty) from pg_buffercache
        where reldatabase = (select oid from pg_database where datname = 'dispatch') and relfilenode = any('{$nodes}'::oid[]) group by relfilenode") &&
      totals=$(q postgres "select count(*) || '|' || count(reldatabase) || '|' ||
        count(*) filter (where reldatabase = (select oid from pg_database where datname = 'dispatch')) from pg_buffercache") ||
      { say "BUFFERCACHE-FAILED $point: read pg_buffercache"; return 0; }
    awk -F: -v at="$at" -v p="$point" 'NR == FNR { b[$1] = $2; d[$1] = $3; next }
      { printf "%s|%s|buffers|%s|%s|%s|%s|%s\n", at, p, $2, $3, $4, ($1 in b) ? b[$1] : 0, ($1 in d) ? d[$1] : 0 }' \
      <(printf '%s\n' "$rows") <(printf '%s\n' "$map") >> "$out"
    printf '%s|%s|totals|%s\n' "$at" "$point" "$totals" >> "$out"
    say "BUFFERCACHE $point at $at: shared_buffers|used|dispatch=$totals; $(awk -F'|' -v p="$point" -v at="$at" '$1 == at && $2 == p && $3 == "buffers" { s[$5 == "i" ? "indexes" : "tables"] += $7 } END { printf "closure tables %d buffers, their indexes %d", s["tables"], s["indexes"] }' "$out")"
  fi
  statio=$(q dispatch "select relname || '|table|' || coalesce(heap_blks_read, 0) || '|' || coalesce(heap_blks_hit, 0) || '|' || coalesce(idx_blks_read, 0) || '|' || coalesce(idx_blks_hit, 0)
      from pg_statio_user_tables where schemaname = 'public' and relname = any('$names'::text[])
    union all select indexrelname || '|index|0|0|' || coalesce(idx_blks_read, 0) || '|' || coalesce(idx_blks_hit, 0)
      from pg_statio_user_indexes where schemaname = 'public' and indexrelname = any('$names'::text[])") ||
    { say "BUFFERCACHE-FAILED $point: read pg_statio_user_tables and pg_statio_user_indexes"; return 0; }
  sed "s/^/$at|$point|statio|/" <<< "$statio" >> "$out"
}

# v1same_settle SIDE LOG: P1's fill wait on a side's server (LOG, its reset's log) before its capture,
# so no fill reads beside one side's capture alone (the architect, Envoy c0b5a6c5), then the wait for
# the one source rule's drain (one_source_settle), which every side's server runs once after a
# deploy. The base's server holds no count. Prints V1SAME-SETTLE and adds it to V1SAME_SETTLED,
# which the verdict gives.
v1same_settle() {
  local side=$1 log=$2 started=$SECONDS line
  wait_backlink_fill "$log"
  if [ "$BACKLINK_COUNT" = t ]; then
    line="$side waited $((SECONDS - started)) s for the backlink count fill: definition $FILL_DEFINITION fill_started_at=$FILL_STARTED fill_ended_at=$FILL_ENDED"
  else
    line="$side holds no backlink count, so no fill: its settle is reset_on's kept count wait and the block index wait"
  fi
  one_source_settle "$side" v1same
  line+="; one source queues: $ONE_SOURCE_SETTLED"
  say "V1SAME-SETTLE $line"
  V1SAME_SETTLED+="${V1SAME_SETTLED:+; }$line"
}

# v1same_readings_begin NAME and v1same_readings_end NAME bound a side's c-v1-same capture, its warm
# reads included, with readings alone (dispatch://INFRA-7290/comment/688026e5-4a69-416c-aa9d-12c99d3370a9):
# pg_stat_statements reset, the buffer sampler, the kept count worker's work, and at the end the
# phase's snapshot ($PHASE_DIR/pg-stat-statements.json) and its BUFFERS lines; v1same_capture reads
# the buffer cache at the capture's start and end (buffercache_read). No read, order or width of the
# capture changes.
v1same_readings_begin() {
  q postgres 'select pg_stat_statements_reset()' > /dev/null || say "BUFFERS-FAILED reset pg_stat_statements before $1's capture"
  if q postgres 'create extension if not exists pg_buffercache' > /dev/null; then
    BUFFERCACHE=true
  else
    BUFFERCACHE=false
    say "BUFFERCACHE unavailable: the image's PostgreSQL holds no pg_buffercache; $1's capture records pg_statio_user_tables and pg_statio_user_indexes alone"
  fi
  buffer_sampler_start "$PHASE_DIR/buffer-samples.txt"
  kept_begin "$1-v1same" dispatch
}
v1same_readings_end() {
  buffer_sampler_stop
  kept_end "$1-v1same" dispatch
  statements_snapshot "$PHASE_DIR/pg-stat-statements.json" "$1-v1same" &&
    buffer_summary "$PHASE_DIR/pg-stat-statements.json" "$1-v1same"
}

# project_artifacts_plan FORMS: the driver's positive-weight project targets and chosen, already
# filled forms. Owner-list paths use the workload owner directly (not every owner in targets.json).
project_artifacts_plan() {
  python3 - "$WORKLOAD" "$TARGETS" "$1" <<'PROJECT_ARTIFACTS_PLAN'
import json
import sys
from urllib.parse import quote

workload, targets, forms = (json.load(open(path)) for path in sys.argv[1:])
variants = [v for v in workload["variants"] if v["name"] == "v1-project-artifacts"]
assert len(variants) == 1, "expected exactly one v1-project-artifacts variant"
variant = variants[0]
assert variant["method"] == "GET" and variant["target_kind"] == "owner_list"
assert variant["path"] == "/api/v1/projects/{project}/artifacts"
assert variant["credential"] in ("agent", "person")
assert isinstance(targets["artifacts"], dict)
# Go's readTarget drops unknown fields and zero values before targetText matches the choice.
fields = ("issue", "owner_kind", "owner", "ref", "spelling", "artifact", "number")
def identity(target):
    return json.dumps({k: target[k] for k in fields if target.get(k)}, sort_keys=True)
chosen = {identity(c["target"]): c["query"] for c in forms["choices"]
          if c["variant"] == variant["name"]}
seen = {}
assert variant["rate_per_second"] > 0, "project-artifact variant sends no traffic"
for weighted in variant["weights"]:
    assert weighted["weight"] >= 0, "negative target weight"
    if weighted["weight"] == 0:
        continue
    target = weighted["target"]
    assert target["owner_kind"] == "project" and target["owner"]
    key = target["owner"]
    query = chosen[identity(target)] if variant["hidden_query"] else variant["query"]
    assert "{cut}" not in query, f"unfilled cut for {key}"
    path = variant["path"].replace("{project}", quote(key, safe=""))
    if query:
        path += "?" + query
    if key in seen:
        assert seen[key] == path, f"multiple driver forms for project {key}"
        continue
    seen[key] = path
    print(json.dumps(dict(project=key, target=target, path=path,
                         credential=variant["credential"], user_agent=variant["user_agent"],
                         expected_status=variant["expected_status"])))
assert seen, "project-artifact variant has no positive-weight targets"
PROJECT_ARTIFACTS_PLAN
}

# project_artifacts_access LOG CURSOR DIR PATH UA: wait for this request's completion, including
# after a client timeout, before snapshotting or sending the next read. CURSOR is dev/inode/size
# from before the read. Keep the exact raw line, parse slog's quoted/bare logfmt values, and fail
# closed on missing/ambiguous lines, incomplete metrics, rotation or truncation (no next request).
project_artifacts_access() {
  python3 - "$@" <<'PROJECT_ARTIFACTS_ACCESS'
import json
from pathlib import Path
import re
import sys
import time
from urllib.parse import urlsplit

log, cursor, directory, path, agent = sys.argv[1:]
output = Path(directory)
result = dict(found=False, error=None)
pair = re.compile(r'([^ =]+)=("(?:\\.|[^"\\])*"|[^ ]*)(?: |$)')
def parse(line):
    fields, offset = {}, 0
    while offset < len(line):
        match = pair.match(line, offset)
        if not match or match[1] in fields:
            raise ValueError("malformed/duplicate access-log field")
        value = match[2]
        fields[match[1]] = json.loads(value) if value.startswith('"') else value
        offset = match.end()
    return fields
try:
    device, inode, offset = map(int, Path(cursor).read_text().split())
    deadline, pending = time.monotonic() + 60, b""
    with open(log, "rb") as source:
        source.seek(offset)
        while True:
            current = Path(log).stat()
            if (current.st_dev, current.st_ino) != (device, inode) or current.st_size < source.tell():
                raise ValueError("access log rotated or shrank during the read")
            pending += source.read()
            lines = pending.split(b"\n")
            pending = lines.pop()
            matches = []
            for raw in lines:
                line = raw.decode("utf-8")
                if 'msg="dispatch: request"' not in line:
                    continue
                fields = parse(line)
                if (fields.get("method") == "GET" and
                    fields.get("route") == "/api/v1/projects/{key}/artifacts" and
                    fields.get("path") == urlsplit(path).path and fields.get("user_agent") == agent):
                    matches.append((raw, fields))
            if len(matches) > 1:
                raise ValueError("ambiguous matching access lines")
            if matches:
                raw, fields = matches[0]
                (output / "access.log").write_bytes(raw + b"\n")
                metrics = {k: int(fields[k]) for k in
                           ("status", "elapsed_ms", "db_ms", "db_wait_ms", "db_calls")}
                assert all(value >= 0 for value in metrics.values()), "negative access metric"
                result.update(found=True, **metrics)
                break
            if time.monotonic() >= deadline:
                raise TimeoutError("no matching completion access line within 60 s after client end")
            time.sleep(0.05)
except Exception as error:
    result["error"] = f"{type(error).__name__}: {error}"
(output / "access.json").write_text(json.dumps(result, indent=2) + "\n")
if not result["found"]:
    print(result["error"], file=sys.stderr)
    sys.exit(1)
PROJECT_ARTIFACTS_ACCESS
}

# project_artifacts_probe FORMS: head only, after its window snapshot and report. No concurrency
# or retry. The driver's credential/form, 60 s total and 5 s dial timeout are unchanged. The
# unchanged user agent plus the pre-read log cursor identifies the request without adding a query
# parameter/header. A missing completion line stops later reads rather than risking overlap.
project_artifacts_probe() {
  local forms=$1 dir=$PHASE_DIR/project-artifacts-alone request n=0 failed=0 blocked=''
  local key path cred agent expected read_dir curl_status access_status snapshot_status line
  local -a headers
  mkdir -p "$dir" || return 1
  [ -s "$PHASE_DIR/pg-stat-statements.json" ] ||
    { verdict head-project-artifacts-alone FAIL "head window snapshot not saved; refusing any reset"; return 1; }
  if ! project_artifacts_plan "$forms" > "$dir/requests.jsonl" 2> "$dir/plan.error.log"; then
    cat "$dir/plan.error.log" >&2
    verdict head-project-artifacts-alone FAIL "resolve workload project targets/forms ($dir/plan.error.log)"
    return 1
  fi
  : > "$dir/results.jsonl"
  while IFS= read -r request; do
    n=$((n + 1))
    read_dir=$dir/$(printf '%03d' "$n")
    mkdir -p "$read_dir" || return 1
    printf '%s\n' "$request" > "$read_dir/request.json"
    key=$(jq -r .project "$read_dir/request.json")
    path=$(jq -r .path "$read_dir/request.json")
    cred=$(jq -r .credential "$read_dir/request.json")
    agent=$(jq -r .user_agent "$read_dir/request.json")
    expected=$(jq -r .expected_status "$read_dir/request.json")
    if [ -z "$blocked" ]; then
      if ! q postgres 'select pg_stat_statements_reset()' > "$read_dir/reset.out" 2> "$read_dir/reset.error.log"; then
        blocked="reset pg_stat_statements failed; no request sent"
      elif ! stat -Lc '%d %i %s' "$PHASE_DIR/step/dispatch.log" > "$read_dir/access.start"; then
        blocked="read access-log cursor failed; no request sent"
      fi
    fi
    if [ -n "$blocked" ]; then
      failed=$((failed + 1))
      jq -cn --argjson request "$request" --arg error "$blocked" \
        '$request + {outcome:"not_sent", error:$error}' > "$read_dir/result.json"
      say "PROJECT-ARTIFACTS-ALONE project=$key outcome=not_sent error=$blocked"
    else
      headers=(-H @"$LOADTEST_ROOT/agent.headers")
      [ "$cred" != person ] || headers=(-H 'X-Dispatch-User: person-issue-reads')
      curl_status=0 access_status=0 snapshot_status=0
      curl -sS --globoff --path-as-is -X GET -A "$agent" -H 'Accept: application/json' "${headers[@]}" \
        --connect-timeout 5 --max-time 60 -o "$read_dir/body.json" \
        -w '{"http_status":"%{http_code}","client_elapsed_s":%{time_total}}\n' \
        "$DISPATCH_URL$path" > "$read_dir/client.json" 2> "$read_dir/curl.error.log" || curl_status=$?
      printf '%s\n' "$curl_status" > "$read_dir/curl.exit"
      project_artifacts_access "$PHASE_DIR/step/dispatch.log" "$read_dir/access.start" "$read_dir" "$path" "$agent" \
        2> "$read_dir/access.error.log" || access_status=$?
      statements_snapshot "$read_dir/pg-stat-statements.json" "head-project-$key" || snapshot_status=$?
      jq -cn --argjson request "$request" --slurpfile client "$read_dir/client.json" \
        --slurpfile access "$read_dir/access.json" --argjson curl_exit "$curl_status" \
        --argjson snapshot_exit "$snapshot_status" --arg snapshot "$read_dir/pg-stat-statements.json" \
        '$request + $client[0] + {curl_exit:$curl_exit, timeout:($curl_exit == 28),
          client_elapsed_ms:($client[0].client_elapsed_s * 1000), access:$access[0],
          statements_snapshot:$snapshot, statements_snapshot_saved:($snapshot_exit == 0),
          outcome:(if $curl_exit == 28 then "timeout" elif $curl_exit != 0 then "transport_error"
            elif ($client[0].http_status|tonumber) != $request.expected_status then "http_error"
            elif ($access[0].found|not) or $snapshot_exit != 0 then "collection_error" else "ok" end)}' \
        > "$read_dir/result.json" ||
        { verdict head-project-artifacts-alone FAIL "write result for $key"; return 1; }
      line=$(jq -r '"PROJECT-ARTIFACTS-ALONE project=\(.project) outcome=\(.outcome) http=\(.http_status) curl_exit=\(.curl_exit) client_ms=\(.client_elapsed_ms) elapsed_ms=\(.access.elapsed_ms // "missing") db_ms=\(.access.db_ms // "missing") db_wait_ms=\(.access.db_wait_ms // "missing") db_calls=\(.access.db_calls // "missing") access_error=\(.access.error // "none") statements_saved=\(.statements_snapshot_saved)"' "$read_dir/result.json")
      say "$line"
      if [ "$curl_status" != 0 ] || [ "$(jq -r .http_status "$read_dir/client.json")" != "$expected" ] ||
        [ "$access_status" != 0 ] || [ "$snapshot_status" != 0 ]; then
        failed=$((failed + 1))
      fi
      [ "$access_status" = 0 ] || blocked="prior request has no verified completion access line"
      [ "$snapshot_status" = 0 ] || blocked="prior request snapshot failed; refusing another reset"
    fi
    cat "$read_dir/result.json" >> "$dir/results.jsonl"
  done < "$dir/requests.jsonl"
  if [ "$failed" = 0 ]; then
    verdict head-project-artifacts-alone PASS "projects=$n; one read at a time, every response/access line/snapshot saved ($dir)"
  else
    verdict head-project-artifacts-alone FAIL "projects=$n failures_or_not_sent=$failed; no retry ($dir/results.jsonl)"
    return 1
  fi
}

# text_trees_statio: one line of text_trees' shared-buffer reads and hits (the heap, its primary key
# and its toast), from pg_statio_user_tables and pg_statio_user_indexes, as "heap_read heap_hit
# pkey_read pkey_hit toast_read toast_hit". INFRA's controller measured production's hit shares
# over 38 days (dispatch://INFRA-7172/comment/2be2b20e-ce0d-4d24-957c-61f3e4cfff30), and the
# architect asked for the stack's over each timed window beside them
# (dispatch://INFRA-7290/comment/8d7e984e-cbda-4ee9-9ed4-4c11380e9b83).
text_trees_statio() {
  q dispatch "select coalesce(t.heap_blks_read, 0) || ' ' || coalesce(t.heap_blks_hit, 0) || ' ' ||
    coalesce(i.idx_blks_read, 0) || ' ' || coalesce(i.idx_blks_hit, 0) || ' ' ||
    coalesce(t.toast_blks_read, 0) || ' ' || coalesce(t.toast_blks_hit, 0)
    from pg_statio_user_tables t left join pg_statio_user_indexes i on i.relid = t.relid and i.indexrelname = 'text_trees_pkey'
    where t.relname = 'text_trees' and t.schemaname = 'public'"
}

# text_trees_hits STEP: the stack's hit share of text_trees' heap, primary key and toast over the
# timed window, from the two reads of text_trees_statio, beside production's three shares.
text_trees_hits() {
  awk -v step="$1" 'NR == FNR { for (i = 1; i <= 6; i++) b[i] = $i; next }
    { for (i = 1; i <= 6; i++) d[i] = $i - b[i]
      split("heap pkey toast", name, " ")
      line = "TEXT-TREES-HIT " step
      for (k = 0; k < 3; k++) { r = d[2 * k + 1]; h = d[2 * k + 2]
        line = line sprintf(" %s=%s (hit %d read %d)", name[k + 1], (r + h > 0 ? sprintf("%.2f%%", 100 * h / (r + h)) : "n/a"), h, r) }
      print line " production heap=76.83% pkey=87.43% toast=82.1%" }' \
    "$PHASE_DIR/text-trees-statio.before" "$PHASE_DIR/text-trees-statio.after"
}

# ---- c-v1-same ----------------------------------------------------------------------------------

# cut_after TIME SECONDS: TIME plus SECONDS, RFC 3339 in UTC with microseconds.
cut_after() {
  local s
  s=$(date -u -d "$1" +%s.%N) || return 1
  date -u -d "@$(awk -v s="$s" -v d="$2" 'BEGIN { printf "%.6f", s + d }')" +%Y-%m-%dT%H:%M:%S.%6NZ
}

# version_cuts ID CRED NEWEST OLDER: from one read of artifact ID's version list under CRED (GET
# /api/v1/artifacts/{id}, each model.Version's number and created_at), half a second after each of
# its middle version, version NEWEST and version OLDER (- for none) was written, as one line
# "<middle> <newest> <older or ->": the cut at which that version is the newest (P10: a version
# route's cut is just after the version it asks for). It reads no version route, which answers 500
# for a file version whose bytes the seeded copy lacks (v1same_readable). Fails where the list holds
# no version, or not NEWEST or OLDER.
version_cuts() {
  local at m n o
  at=$(api "$2" GET "/api/v1/artifacts/$1" | jq -r '.versions | sort_by(.number) | .[] | "\(.number) \(.created_at)"' |
    awk -v newest="$3" -v older="$4" '{ number[NR] = $1; written[$1] = $2 }
      END { if (NR == 0 || !(newest in written) || (older != "-" && !(older in written))) exit 1
            print written[number[int((NR + 1) / 2)]], written[newest], (older == "-" ? "-" : written[older]) }') || return 1
  read -r m n o <<< "$at"
  m=$(cut_after "$m" 0.5) && n=$(cut_after "$n" 0.5) || return 1
  [ "$o" = - ] || o=$(cut_after "$o" 0.5) || return 1
  echo "$m $n $o"
}

# v1same_readable DIR: which versions of each artifact of the issues of DIR/issues.txt, and of every
# artifact a project or a session owns, a version route may read: those whose bytes the seeded copy
# holds, from the shapes ($SHAPES, read once). seed-issue-shape writes every version
# Artifact.plannedVersions plans (write_test.go, writeVersions): a Markdown one as its text; a
# served one (VersionRead.Served) with its bytes, in the row or the file store (writeServed); any
# other as filler (fillerStatement), which holds its bytes where production keeps them in the row
# (source row), but not where production keeps them in the file store (source object, the default:
# a row of the size and a hash and no object) or nowhere (source none: neither bytes nor a hash);
# a read of either answers 500 FILE_MISSING (api/artifact_files.go, serveFileVersion). A version no
# read names takes its artifact's kind (Markdown for a document) and source; a text target's newest
# is the Markdown the writes upload. One line per artifact, as DIR/readable.tsv:
#   <placeholder> <newest, or - where its bytes are not held> <older version, or ->
# where the older version of a file or a picture is the newest below its newest whose bytes are
# held, and of a document its first version where that is below its newest and held.
v1same_readable() {
  local dir=$1
  jq -r --rawfile issues "$dir/issues.txt" '
    def holds($reads; $newest; $text; $kind; $source; $n):
      $reads[$n | tostring] as $r |
      if $text and $n == $newest then true
      elif $r != null then ($r | .representation == "markdown" or .served == true or .source == "row")
      else $kind == "doc" or $source == "row" end;
    def unread($reads; $first; $n): if $n >= $first and $reads[$n | tostring] != null then unread($reads; $first; $n - 1) else $n end;
    (reduce ($issues | split("\n") | .[] | select(. != "")) as $k ({}; .[$k] = true)) as $compared |
    (if type == "array" then .[] else . end) | .key as $key | (.artifacts // []) | .[] |
    select((.owner_kind // "issue") != "issue" or $compared[.owner // $key] == true) |
    (if (.newest // 0) == 0 then .versions else .newest end) as $newest | ($newest - .versions + 1) as $first |
    (reduce ((.reads // []) | .[]) as $r ({}; .[$r | .number | tostring] = $r)) as $reads |
    (.text_target == true) as $text | .kind as $kind | (.source // "object") as $source |
    (if $newest >= $first and holds($reads; $newest; $text; $kind; $source; $newest) then $newest else "-" end) as $held |
    (if $kind == "doc" then
       (if $first < $newest and holds($reads; $newest; $text; $kind; $source; $first) then $first else "-" end)
     else
       ([($reads | keys | .[] | tonumber), unread($reads; $first; $newest - 1)] |
         map(select(. >= $first and . < $newest and holds($reads; $newest; $text; $kind; $source; .))) | max // "-")
     end) as $older |
    "\(.name)\t\($held)\t\($older)"
  ' "$SHAPES" > "$dir/readable.tsv" || fail "v1-same: the versions whose bytes the seeded copy holds, from $SHAPES"
}

# v1same_targets DIR: the compared issues (the cohort of P2 and at least ten more of the population,
# drawn by RNG_SEED, at least 30 in all), each one's deepest document of targets.json and its
# largest-numbered file whose newest version's bytes the seeded copy holds (v1same_readable), and
# for each project and each session that owns artifacts the same two (its document of the most
# versions, and its file of the most versions whose newest version's bytes the seeded copy holds,
# else its file of the most versions), so that every project and agent entry is read for each
# owner without reading every document a project holds, as lines of DIR/targets.tsv:
#   issue <key> <doc placeholder or -> <file placeholder or ->
#   artifact <placeholder> <id> <owner_kind> <owner> <slug> <newest> <doc|file>
# A project's or a session's file that no shape holds fails the run: the seed wrote every file.
v1same_targets() {
  local dir=$1 extra
  jq -r '.cohort[]' "$WORKLOAD" | sort -u > "$dir/cohort.txt"
  extra=$((30 - $(wc -l < "$dir/cohort.txt")))
  [ "$extra" -ge 10 ] || extra=10
  { jq -r '.variants[].weights[].target.issue // empty' "$WORKLOAD"; jq -r '.issues | keys[]' "$TARGETS"; } | sort -u |
    grep -vxF -f "$dir/cohort.txt" | while read -r key; do
    printf '%s %s\n' "$(printf '%s:%s' "$RNG_SEED" "$key" | sha256sum | cut -c1-16)" "$key"
  done | sort | head -n "$extra" | cut -d' ' -f2 > "$dir/extra.txt"
  cat "$dir/cohort.txt" "$dir/extra.txt" > "$dir/issues.txt"
  v1same_readable "$dir"
  # The artifacts: each compared issue's deepest document and its file of the most versions among
  # those whose newest version's bytes the seeded copy holds, and each project's and session's
  # document and file chosen the same way.
  jq -r --rawfile issues "$dir/issues.txt" --rawfile readable "$dir/readable.tsv" '
    ($issues | split("\n") | map(select(. != ""))) as $keys |
    (reduce ($readable | split("\n") | .[] | select(. != "") | split("\t")) as $l ({}; .[$l[0]] = $l[1])) as $held |
    (.artifacts | to_entries | map(.value + {name: .key, k: (if .value.kind == "doc" then "doc" else "file" end)})) as $all |
    [$keys[] as $key | ($all | map(select(.owner_kind == "issue" and .owner == $key))) as $mine |
      {key: $key, doc: ($mine | map(select(.k == "doc")) | max_by(.newest)),
       file: ($mine | map(select(.k == "file" and $held[.name] == (.newest | tostring))) | max_by(.newest))}] as $chosen |
    ($chosen[] | "issue\t\(.key)\t\(.doc.name // "-")\t\(.file.name // "-")"),
    ([$all[] | select(.owner_kind != "issue")] | group_by([.owner_kind, .owner]) | map(
      (map(select(.k == "doc")) | max_by(.newest)),
      ((map(select(.k == "file" and $held[.name] == (.newest | tostring))) | max_by(.newest)) // (map(select(.k == "file")) | max_by(.newest)))
    ) | map(select(. != null))) as $owned |
    (([$chosen[] | .doc, .file | select(. != null)] + $owned)[] |
      if .k == "file" and $held[.name] == null then error("v1-same: no shape holds the file \(.name) of \(.owner_kind) \(.owner)")
      else "artifact\t\(.name)\t\(.id)\t\(.owner_kind)\t\(.owner)\t\(.slug)\t\(.newest)\t\(.k)" end)
  ' "$TARGETS" > "$dir/targets.tsv" || fail "v1-same targets"
  say "V1SAME targets: $(wc -l < "$dir/issues.txt") issues ($(wc -l < "$dir/cohort.txt") of the cohort, $(awk -F'\t' '$1 == "issue" && $4 != "-"' "$dir/targets.tsv" | wc -l) with a file whose newest version's bytes the seeded copy holds), $(grep -c '^artifact' "$dir/targets.tsv") artifacts"
}

# v1same_projects DIR: DIR/projects.tsv, every project of the seeded copy, each with the cut
# c-v1-same reads its document list at: half a second after the middle version, by its writing
# time, of the project's artifacts (every artifact whose project_key it is, an issue's among them,
# as the list holds them), else one second after the project's creation where it holds none. Read
# once on the BASE server. Fails where the copy holds no project.
v1same_projects() {
  local dir=$1 key at empty cut
  q dispatch "select p.key, to_char(coalesce(percentile_disc(0.5) within group (order by v.created_at), p.created_at) at time zone 'UTC', 'YYYY-MM-DD HH24:MI:SS.US'), count(v.artifact_id) = 0
    from projects p left join artifacts a on a.project_key = p.key left join artifact_versions v on v.artifact_id = a.id
    group by p.key, p.created_at order by p.key" > "$dir/projects.raw" || fail "v1-same: the seeded projects"
  : > "$dir/projects.tsv"
  while IFS='|' read -r key at empty; do
    if [ "$empty" = t ]; then cut=$(cut_after "$at UTC" 1); else cut=$(cut_after "$at UTC" 0.5); fi || fail "v1-same: the cut of project $key"
    printf '%s\t%s\n' "$key" "$cut" >> "$dir/projects.tsv"
  done < "$dir/projects.raw"
  [ -s "$dir/projects.tsv" ] || fail "v1-same: the seeded copy holds no project"
  say "V1SAME projects: $(wc -l < "$dir/projects.tsv") ($(cut -f1 "$dir/projects.tsv" | tr '\n' ' ')), each list read with and without unlinked=true"
}

# v1same_plan DIR: DIR/requests.tsv, one read per line (key, entry, variant, target, path, credential,
# trees, expect, owner kind), from every entry of v1-same-routes.txt (its header gives the format)
# for every applicable target of v1same_targets; made once on the BASE server and reused as it is
# at the head. At a cut, refuses emits expect=refusal; undeclared emits expect=query-refusal.
# DIR/required.tsv names every entry/owner/trees/cut/form that needs a matching 200.
# A target that lacks a sub-id or a held version is reported in skipped.txt, never used as a
# successful probe. An entire required route/owner/form without a matching 200 fails c-v1-same.
v1same_plan() {
  local dir=$1 line pattern trees as_of forms versions kinds entry
  local -A ISSUE_DOC=() ISSUE_FILE=() ISSUE_CUT=() AID=() AOWNER=() AKIND_OWNER=() ASLUG=() ANEWEST=() AKIND=() FIRST_MESSAGE=() FIRST_PHASE=() FIRST_HANDOFF=() FIRST_BLOCK=()
  local -A MIDDLE_CUT=() NEWEST_CUT=() OLDER_CUT=() HELD_NEWEST=() HELD_OLDER=() MD_FROM=() MD_TO=() MESSAGE_CUT=()
  local -a issues=() artifacts=()
  local kind key a b c d e f g cuts reader mid new old metadata created cred serves owner t at form
  while IFS=$'\t' read -r kind a b c d e f g; do
    if [ "$kind" = issue ]; then
      issues+=("$a") ISSUE_DOC[$a]=$b ISSUE_FILE[$a]=$c
    else
      artifacts+=("$a") AID[$a]=$b AKIND_OWNER[$a]=$c AOWNER[$a]=$d ASLUG[$a]=$e ANEWEST[$a]=$f AKIND[$a]=$g
    fi
  done < "$dir/targets.tsv"
  # The versions a version route reads (v1same_readable): each artifact's newest where the seeded
  # copy holds its bytes, and its older version. A document no shape holds is one the writes
  # uploaded (a coverage target's, a scratch document), whose every version, from 1, is Markdown.
  while IFS=$'\t' read -r a b c; do HELD_NEWEST[$a]=$b HELD_OLDER[$a]=$c; done < "$dir/readable.tsv"
  # The sub-ids and cuts, read once on the BASE server: artifact blocks and version cuts; each
  # issue's document-middle cut (else creation + 1 s), first message and first handoff. A
  # message's cut is half a second after its own creation, which an issue's document-middle cut
  # may precede. Change sets use the first and last stored Markdown versions, independently of
  # the mixed-kind version reads.
  for a in "${artifacts[@]}"; do
    if [ -z "${HELD_NEWEST[$a]+held}" ]; then
      HELD_NEWEST[$a]=${ANEWEST[$a]} HELD_OLDER[$a]=-
      [ "${ANEWEST[$a]}" -le 1 ] || HELD_OLDER[$a]=1
    fi
    reader=agent
    [ "${AKIND_OWNER[$a]}" = session ] && reader=person
    cuts=$(version_cuts "${AID[$a]}" "$reader" "${ANEWEST[$a]}" "${HELD_OLDER[$a]}") || fail "the cuts of $a (${AID[$a]})"
    read -r mid new old <<< "$cuts"
    MIDDLE_CUT[$a]=$mid NEWEST_CUT[$a]=$new OLDER_CUT[$a]=$old
    if [ "${AKIND[$a]}" = doc ]; then
      FIRST_BLOCK[$a]=$(api agent GET "/api/v1/artifacts/${AID[$a]}/blocks" | jq -r '.[0].id // empty' 2> /dev/null)
      metadata=$(q dispatch "select min(number), max(number) from artifact_versions where artifact_id = '${AID[$a]}'::uuid and markdown is not null") ||
        fail "the stored Markdown versions of $a (${AID[$a]})"
      IFS='|' read -r b c <<< "$metadata"
      MD_FROM[$a]=$b MD_TO[$a]=$c
    fi
  done
  for key in "${issues[@]}"; do
    if [ "${ISSUE_DOC[$key]}" != - ]; then
      ISSUE_CUT[$key]=${MIDDLE_CUT[${ISSUE_DOC[$key]}]}
    else
      ISSUE_CUT[$key]=$(cut_after "$(api agent GET "/api/v1/issues/$key" | jq -r .created_at)" 1) || fail "the cut of $key"
    fi
    metadata=$(api agent GET "/api/v1/issues/$key/messages" | jq -r '.[0].message | select(. != null) | [.id, .created_at] | @tsv') ||
      fail "the first message of $key"
    IFS=$'\t' read -r a created <<< "$metadata"
    FIRST_MESSAGE[$key]=$a
    if [ -n "$a" ]; then
      MESSAGE_CUT[$key]=$(cut_after "$created" 0.5) || fail "the cut of message $a of $key"
    fi
    metadata=$(api agent GET "/api/v1/issues/$key/handoffs" | jq -r '.[0] | select(. != null) | [.id, .phase] | @tsv') ||
      fail "the first handoff of $key"
    IFS=$'\t' read -r a b <<< "$metadata"
    FIRST_HANDOFF[$key]=$a FIRST_PHASE[$key]=$b
  done

  # The compared artifacts, in order: each compared issue's document and file, then every
  # project's and session's artifact.
  local -a compared=()
  for key in "${issues[@]}"; do
    for a in "${ISSUE_DOC[$key]}" "${ISSUE_FILE[$key]}"; do [ "$a" = - ] || compared+=("$a"); done
  done
  for a in "${artifacts[@]}"; do [ "${AKIND_OWNER[$a]}" = issue ] || compared+=("$a"); done
  : > "$dir/requests.tsv"
  : > "$dir/skipped.txt"
  : > "$dir/required.tsv"
  # emit ENTRY TARGET OWNER PATH CUT CRED TREES-LIST AS_OF FORMS [VERSION KIND]: all variants.
  emit() {
    local entry=$1 target=$2 owner=$3 path=$4 cut=$5 cred=$6 trees_list=$7 as_of_kind=$8 forms_list=$9 version=${10:-} vkind=${11:-}
    local t at form variant expect k sep query
    local -a q
    for t in ${trees_list//,/ }; do
      for at in none cut; do
        for form in ${forms_list//,/ }; do
          q=()
          case $form in blocks) q+=("blocks=true") ;; download) q+=("download=true") ;; unlinked) q+=("unlinked=true") ;; esac
          [ "$at" = cut ] && q+=("as_of=$cut")
          variant="trees=$t;as_of=$at;form=$form${version:+;version=$version;kind=$vkind}"
          expect=success
          if [ "$at" = cut ]; then
            case $as_of_kind in
              refuses) expect=refusal ;;
              undeclared) expect=query-refusal ;;
            esac
          fi
          k=$(printf '%s|%s|%s' "$entry" "$variant" "$target" | sha256sum | cut -c1-16)
          sep='?'
          case $path in *'?'*) sep='&' ;; esac
          query=''
          ((${#q[@]} == 0)) || query="$sep$(IFS='&'; echo "${q[*]}")"
          printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$k" "$entry" "$variant" "$target" \
            "$path$query" "$cred" "$t" "$expect" "$owner" >> "$dir/requests.tsv"
        done
      done
    done
  }
  # versions_of ENTRY TARGET PATH-PREFIX ARTIFACT CRED TREES AS_OF FORMS VERSIONS KINDS: the newest
  # and the older version of ARTIFACT (HELD_NEWEST, HELD_OLDER), where the entry takes its kind and
  # the seeded copy holds that version's bytes, each at the cut after it.
  versions_of() {
    local entry=$1 target=$2 prefix=$3 a=$4 cred=$5 tr=$6 ak=$7 fo=$8 vs=$9 ks=${10} v n cut
    case ",$ks," in *",${AKIND[$a]},"*) ;; *) return 0 ;; esac
    for v in ${vs//,/ }; do
      if [ "$v" = older ]; then
        [ "${ANEWEST[$a]}" -gt 1 ] || { echo "$entry $target: no older version" >> "$dir/skipped.txt"; continue; }
        [ "${HELD_OLDER[$a]}" != - ] || { echo "$entry $target: no older version whose bytes the seeded copy holds" >> "$dir/skipped.txt"; continue; }
        n=${HELD_OLDER[$a]} cut=${OLDER_CUT[$a]}
      else
        [ "${HELD_NEWEST[$a]}" = "${ANEWEST[$a]}" ] ||
          { echo "$entry $target: the seeded copy holds no bytes of its newest version, ${ANEWEST[$a]}" >> "$dir/skipped.txt"; continue; }
        n=${ANEWEST[$a]} cut=${NEWEST_CUT[$a]}
      fi
      emit "$entry" "$target/$n" "${AKIND_OWNER[$a]}" "$prefix/$n" "$cut" "$cred" "$tr" "$ak" "$fo" "$v" "${AKIND[$a]}"
    done
  }

  while IFS= read -r line; do
    case $line in 'GET '*) ;; *) continue ;; esac
    IFS='|' read -r entry trees as_of forms versions kinds <<< "$line"
    entry=$(echo "$entry" | xargs)
    pattern=${entry#GET }
    trees=$(echo "$trees" | xargs) trees=${trees#trees=}
    as_of=$(echo "$as_of" | xargs) as_of=${as_of#as_of=}
    case $as_of in answers | refuses | undeclared) ;; *) fail "v1-same: unknown as_of mode $as_of for $entry" ;; esac
    forms=$(echo "$forms" | xargs) forms=${forms#forms=}
    versions=$(echo "${versions:-}" | xargs) versions=${versions#versions=}
    kinds=$(echo "${kinds:-}" | xargs) kinds=${kinds#kinds=}
    local before
    before=$(wc -l < "$dir/requests.tsv")
    case $pattern in
      /api/v1/issues/\{key\}*)
        serves=issue
        for key in "${issues[@]}"; do
          local rest=${pattern#/api/v1/issues/\{key\}} path
          case $rest in
            */artifacts/\{slug\}/versions/\{number\})
              for a in "${ISSUE_DOC[$key]}" "${ISSUE_FILE[$key]}"; do
                [ "$a" != - ] || continue
                versions_of "$entry" "$key/$a" "/api/v1/issues/$key/artifacts/${ASLUG[$a]}/versions" "$a" agent "$trees" "$as_of" "$forms" "$versions" "$kinds"
              done ;;
            /artifacts/\{slug\})
              for a in "${ISSUE_DOC[$key]}" "${ISSUE_FILE[$key]}"; do
                [ "$a" != - ] || continue
                emit "$entry" "$key/$a" issue "/api/v1/issues/$key/artifacts/${ASLUG[$a]}" "${MIDDLE_CUT[$a]}" agent "$trees" "$as_of" "$forms"
              done ;;
            /artifacts/\{slug\}/*)
              a=${ISSUE_DOC[$key]}
              [ "$a" != - ] || { echo "$entry $key: no document" >> "$dir/skipped.txt"; continue; }
              emit "$entry" "$key/$a" issue "/api/v1/issues/$key/artifacts/${ASLUG[$a]}/${rest#/artifacts/\{slug\}/}" "${MIDDLE_CUT[$a]}" agent "$trees" "$as_of" "$forms" ;;
            */messages/\{id\})
              [ -n "${FIRST_MESSAGE[$key]}" ] || { echo "$entry $key: no message" >> "$dir/skipped.txt"; continue; }
              emit "$entry" "$key/message:${FIRST_MESSAGE[$key]}" issue "/api/v1/issues/$key/messages/${FIRST_MESSAGE[$key]}" "${MESSAGE_CUT[$key]}" agent "$trees" "$as_of" "$forms" ;;
            */handoffs/\{phase\}/latest)
              [ -n "${FIRST_PHASE[$key]}" ] || { echo "$entry $key: no handoff" >> "$dir/skipped.txt"; continue; }
              emit "$entry" "$key/phase:${FIRST_PHASE[$key]}" issue "/api/v1/issues/$key/handoffs/${FIRST_PHASE[$key]}/latest" "${ISSUE_CUT[$key]}" agent "$trees" "$as_of" "$forms" ;;
            /handoffs/bodies)
              [ -n "${FIRST_HANDOFF[$key]}" ] || { echo "$entry $key: no handoff" >> "$dir/skipped.txt"; continue; }
              emit "$entry" "$key" issue "/api/v1/issues/$key/handoffs/bodies?ids=${FIRST_HANDOFF[$key]}" "${ISSUE_CUT[$key]}" agent "$trees" "$as_of" "$forms" ;;
            *\{*) fail "v1-same: no rule fills $pattern" ;;
            *)
              path=/api/v1/issues/$key$rest
              cred=agent
              [ "$rest" != /subscribers ] || cred=person
              emit "$entry" "$key" issue "$path" "${ISSUE_CUT[$key]}" "$cred" "$trees" "$as_of" "$forms" ;;
          esac
        done ;;
      /api/v1/projects/\{key\}/artifacts)
        # Every seeded project's list (v1same_projects), at that project's cut.
        serves=project
        while IFS=$'\t' read -r key at; do
          emit "$entry" "$key" project "/api/v1/projects/$key/artifacts" "$at" agent "$trees" "$as_of" "$forms"
        done < "$dir/projects.tsv" ;;
      /api/v1/agents/\{session_id\}/artifacts)
        local seen=' '
        serves=session
        for a in "${artifacts[@]}"; do
          [ "${AKIND_OWNER[$a]}" = session ] || continue
          case $seen in *" ${AOWNER[$a]} "*) continue ;; esac
          seen+="${AOWNER[$a]} "
          emit "$entry" "${AOWNER[$a]}" session "${pattern%%\{*}${AOWNER[$a]}/artifacts" "${MIDDLE_CUT[$a]}" person "$trees" "$as_of" "$forms"
        done ;;
      /api/v1/projects/\{key\}/artifacts/\{slug\}* | /api/v1/agents/\{session_id\}/artifacts/\{slug\}*)
        local owner_kind=project cred=agent prefix rest
        [ "${pattern#/api/v1/agents}" != "$pattern" ] && owner_kind=session cred=person
        serves=$owner_kind
        rest=${pattern#*\{slug\}}
        for a in "${artifacts[@]}"; do
          [ "${AKIND_OWNER[$a]}" = "$owner_kind" ] || continue
          prefix=${pattern%%\{*}${AOWNER[$a]}/artifacts/${ASLUG[$a]}
          if [ "$rest" = '/versions/{number}' ]; then
            versions_of "$entry" "${AOWNER[$a]}/$a" "$prefix/versions" "$a" "$cred" "$trees" "$as_of" "$forms" "$versions" "$kinds"
          elif [ -z "$rest" ] || [ "${AKIND[$a]}" = doc ]; then
            emit "$entry" "${AOWNER[$a]}/$a" "$owner_kind" "$prefix$rest" "${MIDDLE_CUT[$a]}" "$cred" "$trees" "$as_of" "$forms"
          fi
        done ;;
      /api/v1/artifacts/\{id\}*)
        local rest=${pattern#/api/v1/artifacts/\{id\}} cred
        case $rest in
          '' | /versions/\{number\} | /references | /reviews) serves='issue project session' ;;
          /asks | /comments | /events | /subscribers) serves=project ;;
          *) serves='issue project' ;;
        esac
        for a in "${compared[@]}"; do
          case " $serves " in *" ${AKIND_OWNER[$a]} "*) ;; *) continue ;; esac
          cred=agent
          [ "${AKIND_OWNER[$a]}" = session ] && cred=person
          [ "$rest" != /subscribers ] || cred=person
          case $rest in
            /versions/\{number\})
              versions_of "$entry" "$a" "/api/v1/artifacts/${AID[$a]}/versions" "$a" "$cred" "$trees" "$as_of" "$forms" "$versions" "$kinds" ;;
            /blocks/\{block_id\})
              [ "${AKIND[$a]}" = doc ] || continue
              [ -n "${FIRST_BLOCK[$a]}" ] || { echo "$entry $a: no block" >> "$dir/skipped.txt"; continue; }
              emit "$entry" "$a/block:${FIRST_BLOCK[$a]}" "${AKIND_OWNER[$a]}" "/api/v1/artifacts/${AID[$a]}/blocks/${FIRST_BLOCK[$a]}" "${MIDDLE_CUT[$a]}" "$cred" "$trees" "$as_of" "$forms" ;;
            /changes)
              [ "${AKIND[$a]}" = doc ] || continue
              if [ -z "${MD_FROM[$a]}" ] || [ "${MD_FROM[$a]}" = "${MD_TO[$a]}" ]; then
                echo "$entry $a: fewer than two stored Markdown versions" >> "$dir/skipped.txt"
                continue
              fi
              emit "$entry" "$a" "${AKIND_OWNER[$a]}" "/api/v1/artifacts/${AID[$a]}/changes?from=${MD_FROM[$a]}&to=${MD_TO[$a]}" "${MIDDLE_CUT[$a]}" "$cred" "$trees" "$as_of" "$forms" ;;
            *\{*) fail "v1-same: no rule fills $pattern" ;;
            '')
              emit "$entry" "$a" "${AKIND_OWNER[$a]}" "/api/v1/artifacts/${AID[$a]}" "${MIDDLE_CUT[$a]}" "$cred" "$trees" "$as_of" "$forms" ;;
            *)
              case $rest in
                /asks | /comments | /events | /subscribers | /references | /reviews) ;;
                *) [ "${AKIND[$a]}" = doc ] || continue ;;
              esac
              emit "$entry" "$a" "${AKIND_OWNER[$a]}" "/api/v1/artifacts/${AID[$a]}$rest" "${MIDDLE_CUT[$a]}" "$cred" "$trees" "$as_of" "$forms" ;;
          esac
        done ;;
      /api/v1/me/documents/\{id\}/read)
        serves='issue project session'
        # The caller's last-read marker: this route accepts files too, including conversation
        # files, and answers a null marker where none was stored.
        for a in "${compared[@]}"; do
          emit "$entry" "$a" "${AKIND_OWNER[$a]}" "/api/v1/me/documents/${AID[$a]}/read" "${MIDDLE_CUT[$a]}" person "$trees" "$as_of" "$forms"
        done ;;
      *) fail "v1-same: no rule fills $pattern" ;;
    esac
    # Requirements come from the inventory and the route's served owners, not emitted rows.
    # Refused cuts are extra cases; they never satisfy successful-read coverage.
    for owner in $serves; do
      for t in ${trees//,/ }; do
        for at in none cut; do
          [ "$at" != cut ] || [ "$as_of" = answers ] || continue
          for form in ${forms//,/ }; do
            printf '%s\t%s\ttrees=%s;as_of=%s;form=%s\n' "$entry" "$owner" "$t" "$at" "$form"
          done
        done
      done
    done >> "$dir/required.tsv"
  done < "$V1SAME_LIST"
  say "V1SAME plan: $(wc -l < "$dir/requests.tsv") reads of $(grep -c '^GET ' "$V1SAME_LIST") entries; $(wc -l < "$dir/required.tsv") required successful owner/trees/cut/form cells; $(grep -vc '^UNREAD' "$dir/skipped.txt") target-entry pairs skipped (skipped.txt), $(grep -c '^UNREAD' "$dir/skipped.txt") entries read for no target"
}

# v1same_capture DIR REQUESTS LOG: each read of REQUESTS against the running Dispatch, whose log is
# LOG, in the layout of the contract's `issue-reads-v1same compare`: build.json, index.jsonl,
# <key>.status, <key>.body. index.jsonl keeps the planner's expect: success, refusal or query-refusal.
# An operation-budgeted read runs alone, after every earlier read ends and before any later read
# starts, right after its own unrecorded warm reads, with the same path, credential and trees header
# and nothing among them: up to ten, until one answers other than 503 REFERENCES_TIMEOUT
# (v1same_bound_hit). c-v1-same compares bodies between builds, so cache state is a condition both
# sides hold alike, not something the capture measures. The warm reads' answers go to the sibling
# directory DIR-warm as <key>.<attempt>, which no comparison reads, and DIR/warm.tsv gives each
# read's status and server times (v1same_warm): a figure that decides nothing.
# v1same_page_cache_files runs in the caller's shell, so a missing relation stops the run before any
# read.
# Every 500th read it starts prints a V1SAME-PROGRESS line: reads submitted, up to V1SAME_PARALLEL
# of them still running; the V1SAME captured line, after the last wait, is the one of completion.
# Its body runs in a subshell, so each wait there waits for its own reads alone, never for the stub
# listener this shell keeps serving (stub_listener), which a bare wait in this shell would wait for
# without end.
v1same_read() {
  local dir=$1 key=$2 path=$3 cred=$4 trees=$5 extra=()
  [ "$trees" = 1 ] && extra=(-H 'Dispatch-Trees: 1')
  curl -sS -A loadgen-v1same -o "$dir/$key.body" -w '%{http_code}\n%{content_type}\n' -H @"$LOADTEST_ROOT/$cred.headers" \
    "${extra[@]}" "$DISPATCH_URL$path" > "$dir/$key.status" 2> "$dir/$key.err" || printf '000\n\n' > "$dir/$key.status"
  [ -s "$dir/$key.err" ] || rm -f "$dir/$key.err"
}

# Select whole inventory entries, including cuts, cache hits and inline document/file branches.
# Artifact references and unrelated listener/storage timeouts are deliberately not selected.
v1same_budgeted() {
  case $1 in
    'GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}' | \
    'GET /api/v1/artifacts/{id}/blocks' | \
    'GET /api/v1/artifacts/{id}/blocks/{block_id}' | \
    'GET /api/v1/artifacts/{id}/text' | \
    'GET /api/v1/artifacts/{id}/versions/{number}' | \
    'GET /api/v1/issues/{key}/artifacts/{slug}/blocks' | \
    'GET /api/v1/issues/{key}/artifacts/{slug}/text' | \
    'GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}' | \
    'GET /api/v1/issues/{key}/coverage' | \
    'GET /api/v1/issues/{key}/decisions' | \
    'GET /api/v1/issues/{key}/references' | \
    'GET /api/v1/issues/{key}/results' | \
    'GET /api/v1/projects/{key}/artifacts/{slug}/blocks' | \
    'GET /api/v1/projects/{key}/artifacts/{slug}/text' | \
    'GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}') return 0 ;;
  esac
  return 1
}

# Keep complete changed PostgreSQL logs in the existing phase archive. Start links also preserve
# a log unlinked by rotation during capture; unchanged earlier logs are unlinked before packing.
# These are not request-attributed records or frozen end snapshots: phase_end stats each link.
v1same_logs() {
  python3 - "$1" "$LOADTEST_ROOT/pg/log" "$PHASE_DIR/pg-log" <<'V1SAME_LOGS'
import datetime
import json
import os
from pathlib import Path
import sys

action, root, output = sys.argv[1:]
root, output = Path(root), Path(output)
files = output / "files"
now = datetime.datetime.now(datetime.timezone.utc).isoformat()
def metadata(path):
    stat = path.stat()
    return {"size": stat.st_size, "mtime_ns": stat.st_mtime_ns}

if action == "start":
    files.mkdir(parents=True)
    records = {}
else:
    records = json.loads((output / "start.json").read_text())["files"]
for source in sorted(root.iterdir()):
    if not (source.name.endswith(".log") or ".log." in source.name):
        continue
    stat = source.stat()
    identity = f"{stat.st_dev}-{stat.st_ino}"
    if identity not in records:
        link = identity + "-" + source.name
        os.link(source, files / link)
        records[identity] = {"link": link, "sources": [], "before": None}
        if action == "start":
            records[identity]["before"] = metadata(files / link)
    if str(source) not in records[identity]["sources"]:
        records[identity]["sources"].append(str(source))
if action == "start":
    result = {"started_at": now, "source_directory": str(root), "files": records}
    (output / "start.json").write_text(json.dumps(result, indent=2) + "\n")
else:
    for record in records.values():
        link = files / record["link"]
        record["after"] = metadata(link)
        record["retained"] = record["before"] != record["after"]
        if not record["retained"]:
            link.unlink()
    result = {"ended_at": now, "source_directory": str(root), "files": records}
    (output / "end.json").write_text(json.dumps(result, indent=2) + "\n")
V1SAME_LOGS
}
# v1same_warm DIR WARM LOG IDENTITY: DIR/warm.tsv, in WARM/offsets.tsv's order, a row for each warm
# read of each budgeted read of the capture DIR (warm<n>, WARM/<key>.<n>.status) and one for its
# recorded read (DIR/<key>.status): its status, the elapsed_ms and db_ms of the server's own line of
# that read in LOG (msg="dispatch: request"), and the target's count of warm reads. Dispatch writes
# a request's line before the last byte of its answer, and a target's reads ran alone, so the request
# lines between LOG's sizes before its first warm read and after its recorded read (offsets.tsv) are
# theirs: exactly one for each read, in order, each of the read's route, path and user agent and with
# the status its client read. Anything else, or LOG unreadable or no longer the file IDENTITY
# (device:inode) names, leaves the target's server figures out (-) and says why in its match column.
# Prints the summary of the V1SAME warm reads line.
v1same_warm() {
  python3 - "$@" <<'V1SAME_WARM'
from collections import Counter
import json
import os
import re
import sys
from urllib.parse import urlsplit

directory, warm, log, identity = sys.argv[1:]
pair = re.compile(r'([^ =]+)=("(?:\\.|[^"\\])*"|[^ ]*)(?: |$)')

def parse(line):
    fields, offset = {}, 0
    while offset < len(line):
        match = pair.match(line, offset)
        if not match or match[1] in fields:
            raise ValueError("malformed or duplicate access-log field")
        value = match[2]
        fields[match[1]] = json.loads(value) if value.startswith('"') else value
        offset = match.end()
    return fields

def client_status(path):
    with open(path) as f:
        return f.readline().strip()

def server_figures(start, end, entry, path, reads, statuses):
    if unreadable:
        return None, f"refused: the log cannot be read ({unreadable})"
    if identity != current:
        return None, f"refused: the log is no longer the file the capture started on ({identity}, now {current})"
    if not (start.isdigit() and end.isdigit() and int(start) <= int(end) <= size):
        return None, f"refused: no log offsets of the two reads ({start}, {end})"
    source.seek(int(start))
    lines = []
    for raw in source.read(int(end) - int(start)).split(b"\n"):
        if b'msg="dispatch: request"' not in raw:
            continue
        try:
            fields = parse(raw.decode())
        except (UnicodeDecodeError, ValueError):
            return None, "refused: a request line between the offsets does not parse"
        if fields.get("msg") == "dispatch: request":
            lines.append(fields)
    if len(lines) != len(statuses):
        k = len(statuses) - 1
        return None, (f"refused: {len(lines)} request lines between the offsets, want {len(statuses)} "
                      f"({k} warm read{'s' if k != 1 else ''}, then the recorded read)")
    figures = []
    for which, fields, client in zip(reads, lines, statuses):
        seen = tuple(fields.get(k) for k in ("method", "route", "path", "user_agent"))
        if seen != ("GET", entry.removeprefix("GET "), urlsplit(path).path, "loadgen-v1same"):
            return None, f"refused: the {which} read's line is another request's ({' '.join(map(str, seen))})"
        if fields.get("status") != client:
            return None, f"refused: the {which} read's line has status {fields.get('status')}, its client read {client}"
        if not (str(fields.get("elapsed_ms", "")).isdigit() and str(fields.get("db_ms", "")).isdigit()):
            return None, f"refused: the {which} read's line has no elapsed_ms or db_ms"
        figures.append((fields["elapsed_ms"], fields["db_ms"]))
    return figures, "matched"

def counts(statuses):
    return " ".join(f"{s}×{n}" for s, n in sorted(statuses.items())) or "none"

try:
    source = open(log, "rb")
    stat = os.fstat(source.fileno())
    current, size, unreadable = f"{stat.st_dev}:{stat.st_ino}", stat.st_size, None
except OSError as error:
    unreadable = error
per_target, warm_statuses, recorded_statuses, outcomes = Counter(), Counter(), Counter(), Counter()
with open(os.path.join(directory, "warm.tsv"), "w") as out:
    out.write("key\tentry\tvariant\ttarget\tread\tstatus\telapsed_ms\tdb_ms\twarm_reads\tmatch\n")
    for row in open(os.path.join(warm, "offsets.tsv")):
        key, entry, variant, target, path, start, end, k = row.rstrip("\n").split("\t")
        reads = [f"warm{n}" for n in range(1, int(k) + 1)] + ["recorded"]
        statuses = [client_status(os.path.join(warm, f"{key}.{n}.status")) for n in range(1, int(k) + 1)]
        statuses.append(client_status(os.path.join(directory, key + ".status")))
        figures, match = server_figures(start, end, entry, path, reads, statuses)
        for read, status, (elapsed, db) in zip(reads, statuses, figures or [("-", "-")] * len(reads)):
            out.write("\t".join((key, entry, variant, target, read, status, elapsed, db, k, match)) + "\n")
        per_target[int(k)] += 1
        warm_statuses.update(statuses[:-1])
        recorded_statuses[statuses[-1]] += 1
        outcomes["matched" if figures else "refused"] += 1
print(f"{sum(per_target.values())} budgeted, warm reads per target {counts(per_target)}, warm statuses "
      f"{counts(warm_statuses)}, recorded statuses {counts(recorded_statuses)}; the server's lines matched "
      f"{outcomes['matched']}, refused {outcomes['refused']} ({directory}/warm.tsv)")
V1SAME_WARM
}
# v1same_bound_hit PREFIX: whether the warm read answered in PREFIX.status and PREFIX.body was cut
# off at the references closure's bound, 503 REFERENCES_TIMEOUT. Such a read stopped before it had
# read all its blocks, so the next one starts warmer; any other answer has read them all.
v1same_bound_hit() {
  local status
  read -r status < "$1.status" && [ "$status" = 503 ] &&
    [ "$(jq -r '.code? // empty' "$1.body" 2> /dev/null)" = REFERENCES_TIMEOUT ]
}

# The comments loader's relations (the architect, Envoy b2294543).
V1SAME_PAGE_CACHE_RELATIONS='comments comments_id_text graph_nodes graph_nodes_pkey'
# v1same_page_cache_files: V1SAME_PAGE_CACHE_FILES, "<relation>|<its main fork's first file>" of each
# in dispatch's schema public; one missing fails.
v1same_page_cache_files() {
  local rows missing
  rows=$(q dispatch "select n || '|' || coalesce(current_setting('data_directory') || '/' || pg_relation_filepath(c.oid), '')
    from unnest('{${V1SAME_PAGE_CACHE_RELATIONS// /,}}'::text[]) with ordinality r(n, i)
    left join pg_class c on c.relname = n and c.relnamespace = 'public'::regnamespace order by i") ||
    fail "V1SAME-PAGE-CACHE read the files of $V1SAME_PAGE_CACHE_RELATIONS"
  mapfile -t V1SAME_PAGE_CACHE_FILES <<< "$rows"
  missing=$(sed -n 's/|$//p' <<< "$rows" | paste -sd' ')
  [ -z "$missing" ] || fail "V1SAME-PAGE-CACHE dispatch's schema public holds no $missing with a file"
}
# v1same_page_cache_read KEY: each file and its segments (.1, .2, ...) into /dev/null, not pg_prewarm,
# whose extension would change the catalog. Prints V1SAME-PAGE-CACHE.
v1same_page_cache_read() {
  local started=$SECONDS entry relation path f n size bytes=0 files=0 listed=''
  for entry in "${V1SAME_PAGE_CACHE_FILES[@]}"; do
    IFS='|' read -r relation path <<< "$entry"
    [ -f "$path" ] || fail "V1SAME-PAGE-CACHE no file $path of $relation"
    f=$path n=0
    while [ -f "$f" ]; do
      size=$(stat -c %s -- "$f") && cat -- "$f" > /dev/null || fail "V1SAME-PAGE-CACHE read $f of $relation"
      bytes=$((bytes + size)) files=$((files + 1)) listed+="${listed:+, }$relation $f $size"
      n=$((n + 1)) f=$path.$n
    done
  done
  say "V1SAME-PAGE-CACHE phase=$PHASE before $1, the first references target: $files files, $bytes bytes, $((SECONDS - started)) s: $listed"
}
v1same_capture() {
  v1same_page_cache_files
  (
    local dir=$1 requests=$2 log=$3 warm=$1-warm running=0 submitted=0 total identity from to figures warm_reads page_cache_read=''
    local key entry variant target path cred trees expect owner
    mkdir -p "$dir" "$warm"
    total=$(wc -l < "$requests")
    cp -f "$BIN/envoy-dispatch.json" "$dir/build.json"
    jq -R -c 'split("\t") | {key: .[0], entry: .[1], variant: .[2], target: .[3], path: .[4],
      headers: ((if .[6] == "1" then ["Dispatch-Trees: 1"] else [] end) + ["credential: " + .[5]]), expect: .[7]}' "$requests" > "$dir/index.jsonl"
    identity=$(stat -Lc '%d:%i' "$log") || identity=-
    : > "$warm/offsets.tsv"
    v1same_logs start || fail "retain compatibility PostgreSQL log start"
    buffercache_read capture-start
    say "V1SAME capture widths ordinary=$V1SAME_PARALLEL budgeted=1"
    while IFS=$'\t' read -r key entry variant target path cred trees expect owner; do
      if v1same_budgeted "$entry"; then
        # Drain only this subshell's children. Run the warm reads and then the recorded read in the
        # foreground so neither another budgeted read nor later ordinary work can overlap them.
        wait
        running=0
        # Once, after the drain, so nothing reads beside it, and right before the first references
        # target, so no earlier read evicts what it loads.
        if [ -z "$page_cache_read" ] && [ "$entry" = 'GET /api/v1/issues/{key}/references' ]; then
          v1same_page_cache_read "$key"
          page_cache_read=true
        fi
        from=$(stat -Lc %s "$log") || from=-
        warm_reads=0
        while :; do
          warm_reads=$((warm_reads + 1))
          v1same_read "$warm" "$key.$warm_reads" "$path" "$cred" "$trees"
          [ "$warm_reads" -lt 10 ] && v1same_bound_hit "$warm/$key.$warm_reads" || break
        done
        v1same_read "$dir" "$key" "$path" "$cred" "$trees"
        to=$(stat -Lc %s "$log") || to=-
        printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$key" "$entry" "$variant" "$target" "$path" "$from" "$to" "$warm_reads" >> "$warm/offsets.tsv"
      else
        v1same_read "$dir" "$key" "$path" "$cred" "$trees" &
        running=$((running + 1))
      fi
      submitted=$((submitted + 1))
      [ $((submitted % 500)) != 0 ] || say "V1SAME-PROGRESS $(date -u +%FT%TZ) phase=$PHASE dir=$dir submitted=$submitted of $total reads (started, not all completed)"
      if [ "$running" -ge "$V1SAME_PARALLEL" ]; then
        wait -n
        running=$((running - 1))
      fi
    done < "$requests"
    wait
    buffercache_read capture-end
    v1same_logs end || fail "retain compatibility PostgreSQL log end"
    say "V1SAME captured $(wc -l < "$requests") reads, ordinary=$V1SAME_PARALLEL budgeted=1, into $dir: $(cat "$dir"/*.status | awk 'NR % 2 == 1' | sort | uniq -c | awk '{printf "%s×%s ", $2, $1}')"
    if figures=$(v1same_warm "$dir" "$warm" "$log" "$identity"); then
      say "V1SAME warm reads: $figures"
    else
      say "V1SAME-WARM-FAILED the figures of $dir's warm reads (warm.tsv); the capture and its comparison stand"
    fi
  )
}

# v1same_coverage PLAN BASE HEAD COMPARE OUT: OUT/routes.tsv, each entry's reads, identical
# successes, equal refusals and differences; OUT/coverage.tsv, each required successful
# owner/trees/cut/form cell of PLAN/required.tsv with its count of matching 200 pairs; and
# OUT/missing.tsv, the cells with none. Only a completed comparison's non-different 200 pairs
# count. A refusal, a missing capture/status or an interrupted comparison supplies no success.
# It fails where a cell has none.
v1same_coverage() {
  local plan=$1 base=$2 head=$3 compare=$4 out=$5
  local key entry variant target path cred trees expect owner bs hs
  local -A different=()
  mkdir -p "$out"
  awk '/^DIFFERENT / { print $2 }' "$compare" | sort > "$out/different.keys"
  while IFS= read -r key; do different[$key]=1; done < "$out/different.keys"
  : > "$out/matched.keys"
  : > "$out/equal-refusals.keys"
  if grep -qE '^issue-reads-v1same: .* reads, [0-9]+ differences$' "$compare"; then
    while IFS=$'\t' read -r key entry variant target path cred trees expect owner; do
      [ -z "${different[$key]+different}" ] || continue
      read -r bs < "$base/$key.status" || continue
      read -r hs < "$head/$key.status" || continue
      if [ "$expect" = success ] && [ "$bs" = 200 ] && [ "$hs" = 200 ]; then
        echo "$key" >> "$out/matched.keys"
      elif { [ "$expect" = refusal ] || [ "$expect" = query-refusal ]; } && [ "$bs" = 400 ] && [ "$hs" = 400 ]; then
        echo "$key" >> "$out/equal-refusals.keys"
      fi
    done < "$plan/requests.tsv"
  fi
  jq -rn --rawfile requests "$plan/requests.tsv" --rawfile required "$plan/required.tsv" \
    --rawfile matched "$out/matched.keys" --rawfile refused "$out/equal-refusals.keys" --rawfile different "$out/different.keys" '
    def keysOf: split("\n") | map(select(. != "") | {key: ., value: true}) | from_entries;
    ($matched | keysOf) as $m | ($refused | keysOf) as $r | ($different | keysOf) as $d |
    ($requests | split("\n") | map(select(. != "") | split("\t"))) as $reads |
    ($reads | group_by(.[1]) | map({key: .[0][1], value: .}) | from_entries) as $byEntry |
    (($required | split("\n") | map(select(. != "") | split("\t") | .[0])) + ($reads | map(.[1])) | unique)[] as $entry |
    ($byEntry[$entry] // []) as $rows |
    "\($entry)\treads=\($rows | length)\tidentical=\($rows | map(select($m[.[0]])) | length)\tequal_refusals=\($rows | map(select($r[.[0]])) | length)\tdifferences=\($rows | map(select($d[.[0]])) | length)"
  ' > "$out/routes.tsv" || fail "v1-same: the count of each route"
  jq -rn --rawfile requests "$plan/requests.tsv" --rawfile required "$plan/required.tsv" --rawfile matched "$out/matched.keys" '
    ($matched | split("\n") | map(select(. != "") | {key: ., value: true}) | from_entries) as $m |
    (reduce ($requests | split("\n") | .[] | select(. != "") | split("\t") | select($m[.[0]])) as $row
      ({}; ([$row[1], $row[8], ($row[2] | split(";version=")[0])] | tojson) as $cell | .[$cell] += 1)) as $counts |
    $required | split("\n") | .[] | select(. != "") | split("\t") |
    . as $cell | "\($cell | join("\t"))\tidentical=\($counts[$cell | tojson] // 0)"
  ' > "$out/coverage.tsv" || fail "v1-same: successful owner/trees/cut/form coverage"
  grep $'\tidentical=0$' "$out/coverage.tsv" > "$out/missing.tsv"
  [ ! -s "$out/missing.tsv" ]
}

# write_roster FILE: the stub's roster, each seeded claim's and route's session, alternately live and
# unresponsive, every one last seen at one fixed instant two days before the capture day.
write_roster() {
  local seen
  seen=$(($(date -u -d 2026-12-01T00:00:00Z +%s) * 1000))
  q dispatch_seed "select distinct s from (select claimed_by->>'id' as s from issues where claimed_by->>'kind' = 'session'
    union select regexp_replace(route, '^session:', '') from issues where route is not null) x where s is not null order by s" |
    jq -R -s -c --argjson seen "$seen" 'split("\n") | map(select(. != "")) | to_entries | map({
      session_id: .value, state: (if .key % 2 == 0 then "live" else "unresponsive" end), machine_id: "loadtest",
      host: "loadtest", dir: "/work", port: 0, title: .value, capabilities: [], self_subscribed: false, topics: [],
      roles: [], updated_at: $seen, last_seen: $seen, delivery: ""})' > "$1" || fail "roster"
  say "ROSTER $(jq length "$1") sessions ($(jq '[.[] | select(.state == "live")] | length' "$1") live), last_seen $seen"
}

# coverage_logs ACTION ...: inline so make-job.py's unchanged run.sh bundle carries the scanner.
# Only the captured [previous end, current end) ranges are parsed. A 256-byte checkpoint detects
# truncation followed by regrowth; checkpoint_bytes is separate from scanned_bytes.
coverage_logs() {
  python3 - "$@" <<'COVERAGE_PY'
import contextlib
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import sys
import time


def save(path, value):
    Path(path).write_text(json.dumps(value, sort_keys=True, indent=2) + "\n")


def capture(directory, opened):
    files = {}
    with os.scandir(directory) as entries:
        paths = sorted(e.path for e in entries if e.name.endswith(".log") or ".log." in e.name)
    if not paths:
        raise ValueError(f"no Postgres logs in {directory}")
    for path in paths:
        handle = opened.enter_context(open(path, "rb"))
        info = os.fstat(handle.fileno())
        if not stat.S_ISREG(info.st_mode):
            raise ValueError(f"not a regular log: {path}")
        identity = f"{info.st_dev}:{info.st_ino}"
        if identity not in files:
            files[identity] = (handle, {"path": path, "end": info.st_size})
    return files


def checkpoint(handle, end):
    size = min(256, end)
    data = os.pread(handle.fileno(), size, end - size)
    if len(data) != size:
        raise ValueError(f"short checkpoint read: {handle.name}")
    return data.hex(), size


def select(writes, workload, only, keys):
    targets = {r["issue"] for r in json.loads(Path(writes).read_text())["coverage"]}
    cohort = set(json.loads(Path(workload).read_text())["cohort"])
    extra = keys.split()
    if set(extra) - targets:
        raise ValueError(f"COVERAGE_KEYS not in writes.json coverage: {sorted(set(extra) - targets)}")
    issues = cohort | (set(extra) if extra else targets)
    if only and (len(cohort) != 24 or len(extra) != 10 or len(set(extra)) != 10
                 or cohort & set(extra) or len(issues) != 34):
        raise ValueError("COVERAGE_ONLY requires cohort24 plus ten distinct non-cohort targets (34 issues)")
    print("\n".join(sorted(issues)))


HEADER = re.compile(rb"^(\d{4}-\d\d-\d\d [0-9:.]+) UTC \[", re.M)
DURATION = re.compile(rb"duration: ([0-9.]+) ms\s+plan:\s*\n")


def scan(directory, state_path, prefix, start, stop, issue, read, timing, api_exit):
    began = time.perf_counter()
    summary = {"issue": issue, "read": int(read), "from": start, "to": stop,
               "status_and_seconds": timing, "api_exit": int(api_exit),
               "scanned_bytes": 0, "checkpoint_bytes": 0, "log_bytes": 0, "ranges": [],
               "valid": False}
    plans, next_state = [], {}
    raw_dir = Path(prefix + ".raw")
    raw_dir.mkdir()
    try:
        previous = json.loads(Path(state_path).read_text())
        with contextlib.ExitStack() as opened, open(prefix + ".plans.log", "wb") as selected:
            files = capture(directory, opened)
            summary["log_bytes"] = sum(meta["end"] for _, meta in files.values())
            lost = previous.keys() - files.keys()
            if lost:
                raise ValueError(f"lost previous log files: {[previous[k]['path'] for k in sorted(lost)]}")
            for number, (identity, (handle, meta)) in enumerate(files.items(), 1):
                old = previous.get(identity)
                offset, end = (old["end"] if old else 0), meta["end"]
                if end < offset:
                    raise ValueError(f"log truncated: {meta['path']} ({offset} -> {end})")
                if old:
                    check, size = checkpoint(handle, offset)
                    summary["checkpoint_bytes"] += size
                    if check != old["checkpoint"]:
                        raise ValueError(f"log overwritten/truncated and regrown: {meta['path']}")
                raw_name = f"{number:03d}.log"
                summary["ranges"].append(dict(meta, identity=identity, start=offset, raw=raw_name))
                record = []
                keep = False

                def flush():
                    if not keep:
                        return
                    entry = b"".join(record)
                    selected.write(entry)
                    duration = DURATION.search(entry)
                    if b"plan:" not in record[0]:
                        return
                    if duration is None:
                        raise ValueError(f"malformed auto_explain duration in {meta['path']}")
                    document = json.loads(entry[duration.end():])
                    if not isinstance(document, dict):
                        raise ValueError("auto_explain plan is not a JSON object")
                    query = document.get("Query Text")
                    root = document.get("Plan", {})
                    if not isinstance(root, dict):
                        raise ValueError("auto_explain Plan is not an object")
                    plans.append({"issue": issue, "read": int(read), "sequence": len(plans) + 1,
                                  "duration_ms": float(duration[1]),
                                  "query_id": hashlib.sha256(query.encode()).hexdigest() if isinstance(query, str) else None,
                                  "query_text": query, "actual_rows": root.get("Actual Rows"),
                                  "actual_loops": root.get("Actual Loops"), "plan": document,
                                  "log": meta["path"], "identity": identity})

                handle.seek(offset)
                remaining = end - offset
                with (raw_dir / raw_name).open("wb") as raw:
                    while remaining:
                        line = handle.readline(remaining)
                        if not line:
                            raise ValueError(f"short log read: {meta['path']} before captured end {end}")
                        raw.write(line)
                        summary["scanned_bytes"] += len(line)
                        remaining -= len(line)
                        header = HEADER.match(line)
                        if header:
                            flush()
                            record = []
                            stamp = header[1].decode()[:23]
                            keep = start <= stamp <= stop
                        if keep:
                            record.append(line)
                    flush()
                if os.fstat(handle.fileno()).st_size < end:
                    raise ValueError(f"log shrank during scan: {meta['path']}")
                meta["checkpoint"], size = checkpoint(handle, end)
                summary["checkpoint_bytes"] += size
                next_state[identity] = meta
        status, seconds = timing.split()
        summary.update(status=status, request_seconds=float(seconds))
        if int(api_exit) != 0 or status != "200":
            raise ValueError(f"coverage HTTP read failed: curl={api_exit} status={status}")
        body = json.loads(Path(prefix + ".coverage.json").read_text())
        if (not isinstance(body, dict) or body.get("issue") != issue
                or not isinstance(body.get("requirements"), list)):
            raise ValueError("malformed coverage body: expected matching issue and requirements array")
        if not plans:
            raise ValueError("no auto_explain plans in this read window")
        summary.update(valid=True, requirements=len(body["requirements"]), statements=len(plans))
        save(state_path, next_state)
    except (OSError, ValueError, TypeError, KeyError) as error:
        summary["error"] = str(error)
    save(prefix + ".plans.json", plans)
    summary["scan_seconds"] = round(time.perf_counter() - began, 6)
    save(prefix + ".scan.json", summary)
    print(f"{issue} read={read} status_and_seconds={timing} valid={str(summary['valid']).lower()} "
          f"requirements={summary.get('requirements', 'missing')} scan_seconds={summary['scan_seconds']:.6f} "
          f"scanned_bytes={summary['scanned_bytes']} log_bytes={summary['log_bytes']} "
          f"checkpoint_bytes={summary['checkpoint_bytes']}", flush=True)
    if not summary["valid"]:
        raise ValueError(summary.get("error", "coverage scan failed"))


def report(directory):
    statements = []
    for path in sorted(Path(directory).glob("*.plans.json")):
        statements.extend(json.loads(path.read_text()))
    statements.sort(key=lambda p: (p["issue"], p["read"], -p["duration_ms"], p["sequence"]))
    with (Path(directory) / "statements.txt").open("w") as out:
        for p in statements:
            rows = p["actual_rows"] if p["actual_rows"] is not None else "missing"
            loops = p["actual_loops"] if p["actual_loops"] is not None else "missing"
            out.write(f"{p['issue']}.read{p['read']}\t{p['duration_ms']}\tactual_rows={rows}"
                      f"\tactual_loops={loops}\tquery_id={p['query_id'] or 'missing'}"
                      f"\tquery_text={json.dumps(p['query_text'], ensure_ascii=True)}\n")
    save(Path(directory) / "statements.json", statements)


try:
    action, *args = sys.argv[1:]
    if action == "select":
        select(*args[:2], args[2] != "", args[3])
    elif action == "snapshot":
        with contextlib.ExitStack() as opened:
            state = {}
            for identity, (handle, meta) in capture(args[0], opened).items():
                meta["checkpoint"], _ = checkpoint(handle, meta["end"])
                state[identity] = meta
            save(args[1], state)
    elif action == "scan":
        scan(*args)
    elif action == "report":
        report(*args)
    else:
        raise ValueError(f"unknown coverage action: {action}")
except (OSError, ValueError, TypeError, KeyError) as error:
    print(f"coverage scanner: {error}", file=sys.stderr)
    sys.exit(1)
COVERAGE_PY
}

# v1same_subids_say ISSUE: the V1SAME-SUBIDS line of c-v1-same's message and implement handoff on
# ISSUE, read from the writes' answers in the phase's directory (message.json, handoff.json).
v1same_subids_say() {
  say "V1SAME-SUBIDS $1: message $(jq -r '.message.id // .id // "none"' "$PHASE_DIR/message.json" 2> /dev/null), implement handoff $(jq -r '.id // "none"' "$PHASE_DIR/handoff.json" 2> /dev/null)"
}

# template_gates: the copy's gate (decision P9), before any clock: every count of the settled
# template at least its read's, with the read's own floors; a short count stops the run. It reads
# the template the timed runs clone, not the seed's database: the SQL seed leaves out each newest
# version the writes upload and each ask their upload makes again, so the copy holds the read's
# counts only after the writes. Then the largest walk at a cut (plan task 8, P9): the most versions
# any one document of the seeded copy holds, and that document's id, owner and slug on the stack;
# the map of task 6 step 1 names the production document its owner and slug stand for.
template_gates() {
  local status
  if [ -s "$LINKS_READ" ]; then
    stack loadgen issue-reads-copy-gate -pg "$(pg_url dispatch_seed)" -read "$LINKS_READ" -filler "$FILLER" \
      -census-sql "$SRC/packages/envoy/loadtest/testdata/issue-reads/census.sql" \
      -out "$PHASE_DIR/copy-gate.json" -rng-seed "$RNG_SEED" > "$PHASE_DIR/copy-gate.txt" 2>&1
    status=$?
    sed "s/^/$P-COPY-GATE /" "$PHASE_DIR/copy-gate.txt"
    [ "$status" = 0 ] || { verdict copy-gate FAIL "loadgen issue-reads-copy-gate exit=$status"; fail "the copy of R7 holds less than its read; no run counts on it"; }
    verdict copy-gate PASS "$(grep -c '^ok ' "$PHASE_DIR/copy-gate.txt") counts of the copy hold their read's"
  fi
  say "LARGEST-WALK $(q dispatch_seed "select v.artifact_id || ' versions=' || v.n || ' owner=' || coalesce(a.issue_key, a.project_key, 'agent/' || a.session_id) || ' slug=' || a.slug from (select artifact_id, count(*) as n from artifact_versions group by artifact_id order by 2 desc limit 1) v join artifacts a on a.id = v.artifact_id")"
}

# ---- the phases ------------------------------------------------------------------------------------

limits_part_check
phase_begin builds
stage_inputs
checkout "$BASE" "$HEAD" "$MEASURE"
if [ -n "${V1SAME_ROUTES_COMMIT:-}" ]; then
  git -C "$SRC" fetch -q --depth 1 https://github.com/cybermonklabs/legion "$V1SAME_ROUTES_COMMIT" &&
    git -C "$SRC" show "$V1SAME_ROUTES_COMMIT:packages/envoy/internal/dispatch/api/testdata/v1-same-routes.txt" > "$IN/v1-same-routes.txt" ||
    fail "read the v1-same route list of $V1SAME_ROUTES_COMMIT"
  V1SAME_LIST=$IN/v1-same-routes.txt
  say "V1SAME-ROUTES from $V1SAME_ROUTES_COMMIT: $(grep -vc '^#' "$V1SAME_LIST") lines, sha256=$(sha256sum "$V1SAME_LIST" | cut -d' ' -f1)"
fi
quiet_diff "$HEAD" "$MEASURE" "$PHASE_DIR/quiet-diff"
for f in "$SHAPES" "$WRITES"; do [ -s "$f" ] || fail "no staged $(basename "$f") (INPUTS)"; done
if [ -z "${COVERAGE_ONLY:-}" ] && [ -z "${HEAD_LOAD_ONLY:-}" ]; then
  [ -s "$SKELETONS" ] || fail "no staged $(basename "$SKELETONS") (INPUTS)"
fi
copy_mode_check
WORKLOAD=$IN/workload.json
[ -s "$WORKLOAD" ] || WORKLOAD=$SRC/packages/envoy/loadtest/issue-reads-workload.json
[ -s "$WORKLOAD" ] || fail "no workload file at $WORKLOAD"
say "WORKLOAD $WORKLOAD sha256=$(sha256sum "$WORKLOAD" | cut -d' ' -f1) variants=$(jq '.variants | length' "$WORKLOAD") cohort=$(jq '.cohort | length' "$WORKLOAD")"
build_binary base "$BASE"
if [ -z "${COVERAGE_ONLY:-}" ]; then
  build_binary head "$HEAD"
  # A run that stops before control-load (STOP_AFTER, HEAD_LOAD_ONLY) needs no control build, and
  # a head older than the access log control-delay.patch is written against could not take it.
  [ -n "${HEAD_LOAD_ONLY:-}" ] || [ -n "${STOP_AFTER:-}" ] || ! part_runs control-load || build_control_binary "$HEAD"
fi
say "BUILT loadgen from $MEASURE: sha256=$(sha256sum "$BIN/loadgen" | cut -d' ' -f1)"
statement_modules
preload_statements
# The skeleton comparison's schemas: the deployed release's and the base's, the /api/v1 document
# and the /api/v2 one of each (plan task 6 step 2; the v2 routes are only in dispatch-openapi-v2.json).
if [ -n "${HEAD_LOAD_ONLY:-}" ]; then
  verdict builds PASS "base=$(jq -r .dispatch_binary_sha256 "$BIN/dispatch-base.json") head=$(jq -r .dispatch_binary_sha256 "$BIN/dispatch-head.json"); head-load only, no control build or compatibility schemas"
elif [ -z "${COVERAGE_ONLY:-}" ]; then
git -C "$SRC" fetch -q --depth 1 https://github.com/cybermonklabs/legion "$DEPLOYED_RELEASE" || fail "fetch the deployed release $DEPLOYED_RELEASE"
for doc in dispatch-openapi dispatch-openapi-v2; do
  git -C "$SRC" show "$DEPLOYED_RELEASE:packages/contracts/schemas/$doc.json" > "$IN/deployed-$doc.json" || fail "the deployed release's $doc.json"
done
# A base after main's f6e96953 commits each document as entries (packages/contracts/schemas/
# dispatch-openapi/), so the base's documents come from its own binary, which renders what those
# entries hold (envoy-dispatch openapi --version N --out; CI checks the entries against it).
"$BIN/dispatch-base" openapi --version 1 --out "$IN/base-dispatch-openapi.json" || fail "the base binary's v1 OpenAPI document"
"$BIN/dispatch-base" openapi --version 2 --out "$IN/base-dispatch-openapi-v2.json" || fail "the base binary's v2 OpenAPI document"
  verdict builds PASS "base=$(jq -r .dispatch_binary_sha256 "$BIN/dispatch-base.json") head=$(jq -r .dispatch_binary_sha256 "$BIN/dispatch-head.json")"
else
  verdict builds PASS "base=$(jq -r .dispatch_binary_sha256 "$BIN/dispatch-base.json"); coverage-only, no head build or compatibility schemas"
fi
phase_end

phase_begin template
# stack start currently starts no Dispatch. Supply the hold file before even these early starts,
# so its cleaned spawn environment never depends on an inherited DISPATCH_TEST_* variable.
printf 'DISPATCH_TEST_HOOKS=1\nDISPATCH_TEST_HOLD_DECISIONS_STEP=1\n' > "$DISPATCH_ENV_BASE"
export LOADTEST_DISPATCH_ENV=$DISPATCH_ENV_BASE
stack start > "$PHASE_DIR/start.log" 2>&1 || { tail -n 40 "$PHASE_DIR/start.log"; fail "stack.sh start"; }
# Every start preloads pg_stat_statements (LOADTEST_PG_PRELOAD), and stack.sh start refuses a
# running Postgres that does not; one that setup left running started before preload_statements'
# line sized it, so it is restarted once.
if [ "$(q postgres 'show pg_stat_statements.max')" != 10000 ]; then
  { stack stop postgres && stack start; } >> "$PHASE_DIR/start.log" 2>&1 || { tail -n 40 "$PHASE_DIR/start.log"; fail "restart Postgres to size pg_stat_statements"; }
fi
[ "$(q postgres 'show pg_stat_statements.max')" = 10000 ] || fail "Postgres did not keep 10,000 statements in pg_stat_statements"
say "POSTGRES $(q postgres 'select version()'); shared_preload_libraries=$(q postgres 'show shared_preload_libraries')"
q postgres 'create extension if not exists pg_stat_statements' > /dev/null || fail "create pg_stat_statements in the database postgres"
if [ -n "${TEMPLATE_SNAPSHOT:-}" ]; then
copy_restore_template
else
start_file_store
write_credentials
# stack.sh seed is not run: it writes the LG* projects through Dispatch for the stack's own steps,
# and no request of this run goes to them (P4). The template holds the census's shapes alone.
# The BASE binary migrates the empty database (migrate_on), as stack.sh does before a start.
q postgres 'drop database if exists dispatch' > /dev/null
q postgres 'drop database if exists dispatch_seed' > /dev/null
q postgres 'create database dispatch' > /dev/null || fail "create dispatch"
migrate_on base "$PHASE_DIR/dispatch-migrate.log"
# Main's 20261224031500 gives the role the migration ran as, the stack's one role, a 30 s default
# statement_timeout in this database alone. The seed's bulk statements and the graph store backfill
# that follow run as that role here and take longer; no later database holds the default, since a
# clone or a copy of a database keeps none of its role settings and the writes phase's swap drops
# this one, so the stored copy and every timed server run without it, as before that migration.
q dispatch 'alter role current_user in database dispatch reset statement_timeout' > /dev/null ||
  fail "reset the role's statement_timeout in the template database"
BASE_NEWEST=$(jq -r .newest_migration "$BIN/dispatch-base.json")
[ "$(q dispatch 'select max(version) from schema_migrations')" = "$BASE_NEWEST" ] || fail "the base's boot left the schema at $(q dispatch 'select max(version) from schema_migrations'), not $BASE_NEWEST"
mapfile -t store_env < <(file_store_env)
# The copy of R7, where a links read is staged: the seed appends the filler of links to the shapes
# and writes each filler issue's links and arms to filler.json, which the copy's gate reads.
FILLER=$PHASE_DIR/filler.json
links_env=()
[ ! -s "$LINKS_READ" ] || links_env=(ISSUE_SHAPE_LINKS_READ="$LINKS_READ" ISSUE_SHAPE_FILLER_OUT="$FILLER")
seed_started=$SECONDS
(cd "$SRC/packages/envoy" && env "${store_env[@]}" "${links_env[@]}" ISSUE_SHAPE_DATABASE_URL="$(pg_url dispatch)" ISSUE_SHAPE_FILE="$SHAPES" \
  ISSUE_SHAPE_MIGRATE_THROUGH="$BASE_NEWEST" ISSUE_SHAPE_FILE_STORE="$FILE_STORE_BUCKET" \
  go test ./internal/dispatch/cmd/seed-issue-shape -run '^TestSeedIssueShape$' -count=1 -v -timeout 0) > "$PHASE_DIR/seed.log" 2>&1 ||
  { tail -n 80 "$PHASE_DIR/seed.log"; fail "seed-issue-shape"; }
say "SEEDED seconds=$((SECONDS - seed_started)) schema=$(q dispatch 'select max(version) from schema_migrations') issues=$(q dispatch 'select count(*) from issues') artifacts=$(q dispatch 'select count(*) from artifacts') versions=$(q dispatch 'select count(*) from artifact_versions') bytes=$(q dispatch "select pg_database_size('dispatch')")"
[ -z "${SCOPE_DIAG:-}" ] || scope_early "$PHASE_DIR/scope-early"
# The hold stops boot's graph/ask/follower backfill as well as conversion and catch-up.
# Use the supported command, not SQL substitutes, before this database is cloned or read.
backfill_graph_store "$PHASE_DIR/backfill-graph-store.log"
swap_template
fi
phase_end

phase_begin writes
if [ -n "${TEMPLATE_SNAPSHOT:-}" ]; then
copy_restore_writes
else
KEPT_SETTLE_AT_RESET=0 reset_on base real "$PHASE_DIR/dispatch.log"
# needs: loadgen issue-reads-writes (contract, "Commands" and "writes.json")
stack loadgen issue-reads-writes -shapes "$SHAPES" -writes "$WRITES" -targets-out "$TARGETS" > "$PHASE_DIR/writes.log" 2>&1 ||
  { tail -n 60 "$PHASE_DIR/writes.log"; fail "loadgen issue-reads-writes"; }
if [ -z "${COVERAGE_ONLY:-}" ] && [ -z "${HEAD_LOAD_ONLY:-}" ]; then
# c-v1-same reads an issue's message by id and a phase's latest handoff, and fails on a route of
# v1-same-routes.txt it reads for no target (the architect, dispatch://INFRA-7290/comment/2635a76c);
# the census's shapes carry no handoff, so the writes give the first issue of the cohort, which
# c-v1-same always compares, one message and one handoff, through the API, before the template.
first_issue=$(jq -r '.cohort[0]' "$WORKLOAD")
code=$(api agent POST "/api/v1/issues/$first_issue/messages" -H 'Content-Type: application/json' -o "$PHASE_DIR/message.json" -w '%{http_code}' \
  -d '{"actor": {"kind": "session", "id": "loadtest-v1same"}, "body": "A message the load run writes so that c-v1-same reads a message by its id."}')
[ "$code" = 201 ] || say "V1SAME-SUBIDS the message on $first_issue answered $code: $(head -c 300 "$PHASE_DIR/message.json") (c-v1-same names each route it then reads for no target)"
code=$(api agent POST "/api/v1/issues/$first_issue/handoffs/implement" -H 'Content-Type: application/json' -o "$PHASE_DIR/handoff.json" -w '%{http_code}' \
  -d '{"actor": {"kind": "session", "id": "loadtest-v1same"}, "body": "{\"head\": \"0000000000000000000000000000000000000000\"}"}')
[ "$code" = 201 ] || say "V1SAME-SUBIDS the handoff on $first_issue answered $code: $(head -c 300 "$PHASE_DIR/handoff.json") (c-v1-same names each route it then reads for no target)"
v1same_subids_say "$first_issue"
fi
cp -f "$TARGETS" "$PHASE_DIR/targets.json"
# The stack seed's own settling step (README, "The seed", step 4), while Dispatch runs: the outbox
# has published every event, the block index owes nothing, the writes' idempotency keys are gone,
# vacuum analyze has run and the commit-time trigger is in, so every clone starts settled.
# The SQL seed wrote no block index, so each wait has up to 2 h, not seed-finish's 15 min default.
stack loadgen seed-finish -pg "$(pg_url dispatch)" -timeout 2h > "$PHASE_DIR/seed-finish.log" 2>&1 ||
  { tail -n 40 "$PHASE_DIR/seed-finish.log"; fail "loadgen seed-finish"; }
# The template's wait alone gets TEMPLATE_READINESS_SECONDS (its setting says why). A clone of the
# settled template owes nothing, so each capture's own wait keeps 7,200 s.
# SCOPE_DIAG=1 (a diagnostic run's, off by default): read what the re-index of a document's scope
# costs on this copy, as the drain starts (lib.sh, scope_diag).
[ -z "${SCOPE_DIAG:-}" ] || scope_diag "$PHASE_DIR/scope-diag"
[ -z "${DRAIN_TUNE:-}" ] || drain_tune_set
wait_store_block_index base-template "$PHASE_DIR/block-window-readiness.txt" "$TEMPLATE_READINESS_SECONDS"
[ -z "${DRAIN_TUNE:-}" ] || drain_tune_reset
# The seed and the writes ran with #10660's triggers in place, so the template owes its worker its
# pending rows, marks and a count of every ask; every clone holds what the swap leaves. Its
# KEPT-SETTLED line is kept for the copy's meta.json too. The one source rule's drain, which the base
# server runs once over the seeded texts, ends before the swap too, so no clone owes it.
kept_settle_dispatch base-template "$TEMPLATE_READINESS_SECONDS" > >(tee "$PHASE_DIR/kept-settle.txt")
one_source_settle base-template template "$TEMPLATE_READINESS_SECONDS"
swap_template
say "TEMPLATE dispatch_seed bytes=$(q postgres "select pg_database_size('dispatch_seed')") artifacts=$(jq '.artifacts | length' "$TARGETS") issues=$(jq '.issues | length' "$TARGETS")"
template_gates
[ -z "${SNAPSHOT_TEMPLATE:-}" ] || copy_produce
fi
phase_end

if [ -z "${COVERAGE_ONLY:-}" ] && [ -z "${HEAD_LOAD_ONLY:-}" ]; then
if part_runs head-boot; then
phase_begin head-boot
# The HEAD server migrates and fills before it listens (the version count's fill among them): this
# boot on a throwaway clone measures that time (HEAD-BOOT), and fails the run now, rather than
# after the base's hours, if it passes LOADTEST_DISPATCH_HEALTHZ_SECONDS.
boot_started=$SECONDS
reset_on head real "$PHASE_DIR/dispatch.log"
say "HEAD-BOOT seconds=$((SECONDS - boot_started)) schema=$(q dispatch 'select max(version) from schema_migrations')"
stack stop dispatch
# On a restored copy, with the base server's dry-pass texts of this code pair staged (a statement-
# capture run's 0N-forms/statements.jsonl as base-statements.jsonl), the plan shape of each text on
# the restored copy, before readback: a figure here, which the carry proof compares (clause 5).
[ -z "${TEMPLATE_SNAPSHOT:-}" ] || [ ! -s "$IN/base-statements.jsonl" ] || copy_plan_shapes "$IN/base-statements.jsonl" "$PHASE_DIR/plan-shapes.jsonl"
phase_end
fi

if part_runs readback; then
phase_begin readback
reset_on base real "$PHASE_DIR/dispatch.log"
server_line > "$PHASE_DIR/readback.txt"
# needs: loadgen issue-reads-readback (contract, "Commands")
stack loadgen issue-reads-readback -shapes "$SHAPES" -writes "$WRITES" -targets "$TARGETS" -skeletons "$SKELETONS" -workload "$WORKLOAD" \
  -schemas "$IN/deployed-dispatch-openapi.json" -schemas "$IN/deployed-dispatch-openapi-v2.json" \
  -base-schemas "$IN/base-dispatch-openapi.json" -base-schemas "$IN/base-dispatch-openapi-v2.json" >> "$PHASE_DIR/readback.txt" 2>&1
status=$?
tail -n 40 "$PHASE_DIR/readback.txt" | sed "s/^/$P-READBACK /"
[ "$status" = 0 ] || { verdict readback FAIL "loadgen issue-reads-readback exit=$status"; fail "the read-back: the seed differs from the census or production's skeletons; no run counts until it is fixed"; }
verdict readback PASS "every count and skeleton held"
phase_end
fi

if part_runs forms; then
phase_begin forms
server_line > "$PHASE_DIR/forms.txt"
# needs: loadgen issue-reads-forms
[ -z "${STATEMENT_CAPTURE:-}" ] || statement_log_begin
stack loadgen issue-reads-forms -workload "$WORKLOAD" -targets "$TARGETS" -out "$FORMS" -parallel "$FORMS_PARALLEL" >> "$PHASE_DIR/forms.txt" 2>&1
status=$?
if [ -n "${STATEMENT_CAPTURE:-}" ]; then
  statement_log_end "$PHASE_DIR/statements"
  statement_plans "$PHASE_DIR/statements.jsonl" "$PHASE_DIR/plans"
  BASE_SCAN_LIST=$PHASE_DIR/plans/scan-list.txt
fi
cp -f "$FORMS" "$PHASE_DIR/forms.json" 2> /dev/null
tail -n 40 "$PHASE_DIR/forms.txt" | sed "s/^/$P-FORMS /"
[ "$status" = 0 ] || { verdict dry-pass FAIL "loadgen issue-reads-forms exit=$status"; fail "the dry pass: a form or a recorded miss answered other than its status; the run stops before the clock"; }
verdict dry-pass PASS "forms.json written, parallel=$FORMS_PARALLEL"
phase_end
fi

# A statement-capture run boots the base and the head and runs their dry passes alone (capture.sh).
if [ -z "${STATEMENT_CAPTURE:-}" ]; then
if part_runs v1same-base; then
phase_begin v1same-base
V1SAME=$OUT/v1same
mkdir -p "$V1SAME"
write_roster "$V1SAME/roster.json"
stub_listener "$V1SAME/roster.json"
reset_on base stub "$PHASE_DIR/dispatch.log"
v1same_targets "$V1SAME"
v1same_projects "$V1SAME"
# Each artifact the run compares, with its owner and its count of versions (its newest number).
awk -F'\t' '$1 == "artifact" { print $2 "\towner=" $4 ":" $5 "\tversions=" $7 "\t" $8 }' "$V1SAME/targets.tsv" | sed "s/^/$P-V1SAME-ARTIFACT /"
v1same_plan "$V1SAME"
BASE_CAPTURE=$PHASE_DIR/capture
# SKIP_V1SAME=1 (a run for the load checks alone, beside a run that compares; the architect,
# dispatch://INFRA-7290/comment/bf7f654e) plans the reads, whose cut the boot-read phase takes, and
# captures none: c-v1-same gets no verdict from this run.
if [ -n "${SKIP_V1SAME:-}" ]; then
  say "V1SAME capture skipped (SKIP_V1SAME): c-v1-same gets no verdict from this run"
else
  v1same_settle base "$PHASE_DIR/dispatch.log"
  wait_store_block_index base "$PHASE_DIR/block-window-readiness.txt"
  check_store_block_index base "$PHASE_DIR/block-window-readiness.txt"
  v1same_readings_begin base
  v1same_capture "$BASE_CAPTURE" "$V1SAME/requests.tsv" "$PHASE_DIR/dispatch.log"
  v1same_readings_end base
  drains v1same-after-runs base
fi
cp -f "$V1SAME"/*.tsv "$V1SAME"/*.txt "$V1SAME/roster.json" "$PHASE_DIR/"
phase_end
fi

if part_runs base-load; then
phase_begin base-load
mkdir -p "$PHASE_DIR/step"
PREWARM=1 reset_on base real "$PHASE_DIR/step/dispatch.log"
one_source_settle base base-load
load_window base "$FORMS"
window_status=$?
drains base-load-after-runs base
if [ "$window_status" = 0 ]; then
  report_step base "$PHASE_DIR/step" "$PHASE_DIR/report"
  say "BASE report exit=$REPORT_STATUS (informational: reported beside the head, not judged)"
fi
BASE_STEP=$PHASE_DIR/step
phase_end
fi
fi
fi

if [ -z "${HEAD_LOAD_ONLY:-}" ] && [ -z "${STATEMENT_CAPTURE:-}" ]; then
if part_runs coverage; then
phase_begin coverage
# Task 5: each statement of GET /api/v1/issues/{key}/coverage on the shaped issues, after the load,
# on the same database and server. auto_explain logs every statement's plan as EXPLAIN (ANALYZE,
# BUFFERS) would print it, with the arguments it was bound to; the pool's connections take the
# settings when Dispatch restarts. The next reset drops this database, so the template keeps none.
# SKIP_COVERAGE=1 (a run for its head results alone, beside a run that makes task 5's base plans;
# the architect, dispatch://INFRA-7290/comment/3f661d3a): the phase still begins and ends, so each
# later phase keeps its number, and it changes no setting, restarts nothing and reads nothing.
if [ -n "${SKIP_COVERAGE:-}" ]; then
  say "COVERAGE skipped (SKIP_COVERAGE): task 5's base plans come from another run"
else
# The coverage-only path starts from the same settled template, not the full run's timed window.
if [ -n "${COVERAGE_ONLY:-}" ]; then
  reset_on base real "$PHASE_DIR/dispatch.log"
else
  # base-load's clone, whose window owed production's windows: coverage must neither run beside
  # nor log the worker work that owe step created (the parent's decision), so the marks the worker
  # has not reached are taken back before any setting or restart here, and the debt left is read
  # once more and named (window-debt.txt). Coverage never required zero, so none fails the run.
  clear_owed_windows base "$PHASE_DIR/window-debt.txt"
fi
q dispatch "alter database dispatch set session_preload_libraries = 'auto_explain'" > /dev/null &&
  q dispatch "alter database dispatch set auto_explain.log_min_duration = 0" > /dev/null &&
  q dispatch "alter database dispatch set auto_explain.log_analyze = on" > /dev/null &&
  q dispatch "alter database dispatch set auto_explain.log_buffers = on" > /dev/null &&
  q dispatch "alter database dispatch set auto_explain.log_format = 'json'" > /dev/null &&
  q dispatch "alter database dispatch set auto_explain.log_nested_statements = on" > /dev/null &&
  q postgres "alter system set log_timezone = 'UTC'" > /dev/null && q postgres 'select pg_reload_conf()' > /dev/null ||
  fail "auto_explain settings"
LOADTEST_DISPATCH_ENV=$LOADTEST_ROOT/dispatch-base-real.env stack restart-dispatch > "$PHASE_DIR/restart.log" 2>&1 ||
  { tail -n 40 "$PHASE_DIR/restart.log"; fail "restart Dispatch for auto_explain"; }
coverage_logs select "$WRITES" "$WORKLOAD" "${COVERAGE_ONLY:-}" "${COVERAGE_KEYS:-}" > "$PHASE_DIR/issues.txt" ||
  fail "select coverage issues"
say "COVERAGE issues: $(wc -l < "$PHASE_DIR/issues.txt") (cohort plus ${COVERAGE_KEYS:-all writes.json coverage targets})"
server_line > "$PHASE_DIR/coverage.txt"
# Every 500th read done, its window's plans kept, prints a COVERAGE-PROGRESS line.
coverage_reads=0 coverage_total=$((3 * $(wc -l < "$PHASE_DIR/issues.txt")))
coverage_logs snapshot "$LOADTEST_ROOT/pg/log" "$PHASE_DIR/log-cursor.json" ||
  fail "capture initial Postgres log offsets"
while read -r key; do
  for i in 1 2 3; do
    prefix=$PHASE_DIR/$key.read$i
    from=$(date -u '+%Y-%m-%d %H:%M:%S.%3N')
    timing=$(api agent GET "/api/v1/issues/$key/coverage" -o "$prefix.coverage.json" -w '%{http_code} %{time_total}')
    api_status=$?
    sleep 1
    to=$(date -u '+%Y-%m-%d %H:%M:%S.%3N')
    # The scanner captures every end before reading any range, follows renamed inodes and adds
    # new logs from offset zero. Raw ranges and their manifest remain even on a refused read.
    scan_line=$(coverage_logs scan "$LOADTEST_ROOT/pg/log" "$PHASE_DIR/log-cursor.json" "$prefix" \
      "$from" "$to" "$key" "$i" "$timing" "$api_status")
    scan_status=$?
    printf '%s\n' "$scan_line" >> "$PHASE_DIR/coverage.txt"
    say "COVERAGE $scan_line"
    [ "$scan_status" = 0 ] || fail "coverage read/scan $key read=$i"
    coverage_reads=$((coverage_reads + 1))
    [ $((coverage_reads % 500)) != 0 ] || say "COVERAGE-PROGRESS $(date -u +%FT%TZ) phase=$PHASE dir=$PHASE_DIR processed=$coverage_reads of $coverage_total reads (each read done, its plans kept)"
  done
done < "$PHASE_DIR/issues.txt"
# Each complete JSON plan and its full query text remain available for route/background attribution.
coverage_logs report "$PHASE_DIR" || fail "coverage statement report"
say "COVERAGE $(wc -l < "$PHASE_DIR/statements.txt") statements logged; the slowest:"
sort -k2,2nr "$PHASE_DIR/statements.txt" | head -n 20 | sed "s/^/$P-COVERAGE-SLOWEST /"
fi
phase_end
fi

if part_runs v1same-head; then
phase_begin v1same-head
# The boot-read phase after it reads the HEAD server this reset starts, so it runs either way.
reset_on head stub "$PHASE_DIR/dispatch.log"
if [ -n "${SKIP_V1SAME:-}" ]; then
  say "V1SAME head capture and comparison skipped (SKIP_V1SAME)"
else
v1same_settle head "$PHASE_DIR/dispatch.log"
wait_store_block_index head "$PHASE_DIR/block-window-readiness.txt"
check_store_block_index head "$PHASE_DIR/block-window-readiness.txt"
v1same_readings_begin head
v1same_capture "$PHASE_DIR/capture" "$V1SAME/requests.tsv" "$PHASE_DIR/dispatch.log"
v1same_readings_end head
drains v1same-after-runs head
if [ "${LIMITS_PART:-}" = L-6916 ]; then
# #6916's sentence: the same status, Content-Type and body on both servers for every read, the
# routes neither server serves among them (v1same_pair.py).
python3 "$here/v1same_pair.py" "$V1SAME" "$BASE_CAPTURE" "$PHASE_DIR/capture" "$PHASE_DIR" > "$PHASE_DIR/compare.txt" 2>&1
status=$?
sed "s/^/$P-V1SAME-6916 /" "$PHASE_DIR/compare.txt"
sed "s/^/$P-V1SAME-ROUTE /" "$PHASE_DIR/routes.tsv"
head -n 60 "$PHASE_DIR/differences.txt" | sed "s/^/$P-V1SAME-DIFFERENT /"
sed "s/^/$P-V1SAME-MISSING /" "$PHASE_DIR/missing.tsv"
if [ "$status" = 0 ]; then
  verdict c-v1-same-6916 PASS "$(tail -n 1 "$PHASE_DIR/compare.txt"); route list of $V1SAME_ROUTES_COMMIT; settled before each capture: $V1SAME_SETTLED"
else
  verdict c-v1-same-6916 FAIL "v1same_pair.py exit=$status: $(tail -n 1 "$PHASE_DIR/compare.txt"); route list of $V1SAME_ROUTES_COMMIT (differences.txt, missing.tsv); settled before each capture: $V1SAME_SETTLED"
fi
else
# needs: loadgen issue-reads-v1same compare (contract, "Commands")
stack loadgen issue-reads-v1same compare -base "$BASE_CAPTURE" -head "$PHASE_DIR/capture" > "$PHASE_DIR/compare.txt" 2>&1
status=$?
tail -n 60 "$PHASE_DIR/compare.txt" | sed "s/^/$P-V1SAME /"
# Every supported entry/owner/trees/cut/form must have a matching 200, not merely an emitted
# row or an equal refusal: routes.tsv counts each route's reads, coverage.tsv each required
# cell's matching 200 pairs, and missing.tsv names each required cell with none.
v1same_coverage "$V1SAME" "$BASE_CAPTURE" "$PHASE_DIR/capture" "$PHASE_DIR/compare.txt" "$PHASE_DIR"
coverage_status=$?
sed "s/^/$P-V1SAME-ROUTE /" "$PHASE_DIR/routes.tsv"
sed "s/^/$P-V1SAME-COVERAGE /" "$PHASE_DIR/coverage.tsv"
sed "s/^/$P-V1SAME-MISSING /" "$PHASE_DIR/missing.tsv"
missing=$(wc -l < "$PHASE_DIR/missing.tsv")
# The project document lists' row of its own: every seeded project's list, with and without
# unlinked=true, with and without trees, present and at the cut.
project_lists=$(awk -F'\t' '$1 == "GET /api/v1/projects/{key}/artifacts" { print "project lists " $2 " " $3 " " $4 " " $5 }' "$PHASE_DIR/routes.tsv")
if [ "$status" = 0 ] && [ "$coverage_status" = 0 ]; then
  verdict c-v1-same PASS "$(grep -iE 'identical' "$PHASE_DIR/compare.txt" | tail -n 1); ${project_lists:-project lists read none}; every supported route/owner/trees/cut/form has a matching 200; each side captured ordinary=$V1SAME_PARALLEL budgeted=1; settled before each capture: $V1SAME_SETTLED"
else
  verdict c-v1-same FAIL "loadgen issue-reads-v1same compare exit=$status: $(grep -iE 'identical|differ' "$PHASE_DIR/compare.txt" | tail -n 3 | tr '\n' ';'); ${project_lists:-project lists read none}; $missing required successful owner/trees/cut/form cells missing (missing.tsv); settled before each capture: $V1SAME_SETTLED"
fi
fi
fi
phase_end
fi

if part_runs boot-read; then
phase_begin boot-read
# c-boot-read (task 1 test 2's credential cases), against the HEAD server: the boot read
# (GET /api/v2/issues/{key}?exclude=artifacts, as the daemon sends it) against the full v2 read.
# boot_pair NAME PATH CRED: the full read and the boot read of PATH under CRED: both 200, every member
# but artifacts the same and no artifacts in the boot read; else the same status and code in both.
boot_pair() {
  local name=$1 path=$2 cred=$3 sep='?'
  case $path in *'?'*) sep='&' ;; esac
  local full boot
  full=$(api "$cred" GET "$path" -o "$PHASE_DIR/$name.full.json" -w '%{http_code}')
  boot=$(api "$cred" GET "$path${sep}exclude=artifacts" -o "$PHASE_DIR/$name.boot.json" -w '%{http_code}')
  if [ "$full" = 200 ] && [ "$boot" = 200 ]; then
    if cmp -s <(jq -S 'del(.artifacts)' "$PHASE_DIR/$name.full.json") <(jq -S 'del(.artifacts)' "$PHASE_DIR/$name.boot.json") &&
      [ "$(jq 'has("artifacts")' "$PHASE_DIR/$name.boot.json")" = false ]; then
      echo "PASS $name: 200 in both, every member but artifacts the same, the boot read holds no artifacts"
    else
      echo "FAIL $name: 200 in both, members differ: $(diff <(jq -S 'del(.artifacts)' "$PHASE_DIR/$name.full.json") <(jq -S 'del(.artifacts)' "$PHASE_DIR/$name.boot.json") | head -n 6 | tr '\n' ' ')"
    fi
  else
    local fc bc
    fc=$(jq -r '.code // .error.code // empty' "$PHASE_DIR/$name.full.json" 2> /dev/null)
    bc=$(jq -r '.code // .error.code // empty' "$PHASE_DIR/$name.boot.json" 2> /dev/null)
    if [ "$full" = "$boot" ] && [ "$fc" = "$bc" ]; then echo "PASS $name: $full $fc in both"; else echo "FAIL $name: full $full $fc, boot $boot $bc"; fi
  fi
}
issue=$(jq -r '.cohort[0]' "$WORKLOAD")
# The cut: the one c-v1-same read this issue's own routes at.
cut=$(awk -F'\t' -v k="$issue" '$4 == k && $5 ~ /as_of=/ { sub(/.*as_of=/, "", $5); sub(/&.*/, "", $5); print $5; exit }' "$V1SAME/requests.tsv")
{
  boot_pair credential "/api/v2/issues/$issue" agent
  boot_pair no-credential "/api/v2/issues/$issue" none
  # A read-only token: minted by the person (POST /api/v1/me/agent-tokens, scopes read). The stack
  # mints no token carrying a cut: Dispatch mints none, only the agent-secrets broker's token carries
  # one (api/server.go, the broker token's as_of). So the cut rides on the query instead, which the
  # v2 read answers by its own rule for a cut.
  token=$(api person POST /api/v1/me/agent-tokens -H 'Content-Type: application/json' -d '{"name":"boot-read","scopes":["read"]}' | jq -r '.token // empty')
  if [ -n "$token" ]; then
    (umask 077 && printf 'Authorization: Bearer %s\n' "$token" > "$LOADTEST_ROOT/readonly.headers")
    unset token
    boot_pair read-only-token "/api/v2/issues/$issue" readonly
    boot_pair read-only-token-at-a-cut "/api/v2/issues/$issue?as_of=${cut:-2026-12-01T00:00:00Z}" readonly
  else
    echo "FAIL read-only-token: the person could not mint a read-only token"
  fi
  echo "NOTE the stack mints no token carrying a cut; the cut case is the read-only token with as_of on the query"
  boot_pair unknown-key /api/v2/issues/NOPE-999999 agent
} > "$PHASE_DIR/cases.txt"
{ server_line; cat "$PHASE_DIR/cases.txt"; } | sed "s/^/$P-BOOT-READ /"
if grep -q '^FAIL' "$PHASE_DIR/cases.txt" || ! grep -q '^PASS unknown-key: 404 ISSUE_NOT_FOUND' "$PHASE_DIR/cases.txt"; then
  verdict c-boot-read FAIL "$(grep -E '^FAIL|^PASS unknown' "$PHASE_DIR/cases.txt" | tr '\n' ';')"
else
  verdict c-boot-read PASS "$(grep -c '^PASS' "$PHASE_DIR/cases.txt") cases"
fi
phase_end
fi
fi

if part_runs forms-head; then
phase_begin forms-head
# The head's own dry pass (the architect's condition, dispatch://INFRA-7290/comment/acf0acf6-b360-41ac-80eb-991cb05a5c27):
# c-limits judges the head, so the head's window sends each hidden-query target the form that
# measured slowest on the head build, as the base's window sends the base pass's. The same
# FORMS_PARALLEL; head-load resets onto a fresh clone after it, so the pass warms nothing it times.
[ -z "${STUB_PID:-}" ] || { kill "$STUB_PID" 2> /dev/null; wait "$STUB_PID" 2> /dev/null; STUB_PID=''; }
reset_on head real "$PHASE_DIR/dispatch.log"
wait_backlink_fill "$PHASE_DIR/dispatch.log"
server_line > "$PHASE_DIR/forms.txt"
[ -z "${STATEMENT_CAPTURE:-}" ] || statement_log_begin
stack loadgen issue-reads-forms -workload "$WORKLOAD" -targets "$TARGETS" -out "$FORMS_HEAD" -parallel "$FORMS_PARALLEL" >> "$PHASE_DIR/forms.txt" 2>&1
status=$?
if [ -n "${STATEMENT_CAPTURE:-}" ]; then
  statement_log_end "$PHASE_DIR/statements"
  statement_plans "$PHASE_DIR/statements.jsonl" "$PHASE_DIR/plans"
  scan_list_union "$PHASE_DIR/scan-list.txt" "$BASE_SCAN_LIST" "$PHASE_DIR/plans/scan-list.txt"
fi
cp -f "$FORMS_HEAD" "$PHASE_DIR/forms.json" 2> /dev/null
tail -n 40 "$PHASE_DIR/forms.txt" | sed "s/^/$P-FORMS-HEAD /"
[ "$status" = 0 ] || { verdict dry-pass-head FAIL "loadgen issue-reads-forms on the head exit=$status"; fail "the head's dry pass: a form or a recorded miss answered other than its status; the head's window does not run"; }
verdict dry-pass-head PASS "forms-head.json written, parallel=$FORMS_PARALLEL"
# Both choices of every target, one line each in choices.txt (uploaded with the phase), and the
# targets whose choices differ in the log.
if [ -s "$FORMS" ]; then
  jq -rn --slurpfile b "$FORMS" --slurpfile h "$FORMS_HEAD" '
    def choices($f): $f[0].choices | map({key: (.variant + " " + (.target | tojson)), value: .query}) | from_entries;
    choices($b) as $bc | choices($h) as $hc |
    (($bc + $hc) | keys[]) as $k |
    "\(if $bc[$k] == $hc[$k] then "SAME" else "DIFFERS" end) \($k) base=?\($bc[$k] // "(none)") head=?\($hc[$k] // "(none)")"' > "$PHASE_DIR/choices.txt" ||
    fail "compare the base's and the head's choices"
  say "FORMS-CHOICES $(grep -c '^DIFFERS' "$PHASE_DIR/choices.txt") of $(wc -l < "$PHASE_DIR/choices.txt") targets chose another form on the head than on the base"
  grep '^DIFFERS' "$PHASE_DIR/choices.txt" | sed "s/^/$P-FORMS-DIFFER /"
else
  say "FORMS-CHOICES the run made no base dry pass (HEAD_LOAD_ONLY, or a part whose base pass is another Job's): no choices to compare"
fi
phase_end
fi

# boot_read_windows: c-boot-read's limit in the run of c-limits: the boot read's p99 at most 50 ms
# of server time in each of the head's windows, the fill window (where the head holds the count)
# and the 30 minutes after it, each from its report's v2-boot-read row.
boot_read_windows() {
  local window row p99 count ok=true detail=''
  local -a windows=(step)
  [ "$FILL_REPORT" = none ] || windows=(fill step)
  for window in "${windows[@]}"; do
    row=$(jq -r '[.rows[] | select(.kind == "variant" and .name == "v2-boot-read")][0] | if . == null then "none" else "\(.p99_ms) \(.count)" end' \
      "$PHASE_DIR/$window/issue-reads-report.json" 2> /dev/null) || row=unread
    case $window in fill) window='the fill window' ;; *) window='the 30-minute window' ;; esac
    if [[ $row =~ ^([0-9]+)\ ([0-9]+)$ ]]; then
      p99=${BASH_REMATCH[1]} count=${BASH_REMATCH[2]}
      detail+="$window: p99 $p99 ms over $count boot reads; "
      [ "$p99" -le 50 ] || ok=false
    else
      detail+="$window: no boot read row in its report (${row:-empty}); "
      ok=false
    fi
  done
  if $ok; then verdict c-boot-read-windows PASS "${detail}limit 50 ms"; else verdict c-boot-read-windows FAIL "${detail}limit 50 ms"; fi
}

HEAD_WINDOW_RAN=false
if part_runs head-load; then
phase_begin head-load
[ -z "${STUB_PID:-}" ] || { kill "$STUB_PID" 2> /dev/null; wait "$STUB_PID" 2> /dev/null; STUB_PID=''; }
mkdir -p "$PHASE_DIR/step"
# At a head that holds the backlink count, its fill window first: the load starts with the server, on
# this clone, which holds no stored count, and the window ends with the fill; the 30 minutes start
# after it, on the same server, once the ask kept count has settled. The count's table is read on the
# head's clone of the dry pass before this phase, since the driver starts before this phase's reset.
# So nothing waits here for the one source rule's drain: the template's wait, or the restored copy's,
# left none for the clone to owe, which the DRAIN lines show.
backlink_count_table
FILL_REPORT=none
if [ "$BACKLINK_COUNT" = t ]; then
  if fill_window head "$FORMS_HEAD"; then
    report_step head-fill "$PHASE_DIR/fill" "$PHASE_DIR/fill-report" -fill
    FILL_REPORT=$REPORT_STATUS
  else
    FILL_REPORT=failed
  fi
  kept_settle_dispatch head-after-fill "$KEPT_SETTLE_SECONDS"
else
  PREWARM=1 reset_on head real "$PHASE_DIR/step/dispatch.log"
  drains head-load-start head
  say "FILL-WINDOW none: the head holds no issue_backlink_count_definitions, so it has no fill window"
fi
HEAD_WINDOW_RAN=false
load_window head "$FORMS_HEAD"
window_status=$?
drains head-load-after-runs head
if [ "$window_status" = 0 ]; then
  HEAD_WINDOW_RAN=true
  report_step head "$PHASE_DIR/step" "$PHASE_DIR/report"
  case $FILL_REPORT in
    none) fill_detail='no fill window (the head holds no backlink count)' fill_held=true ;;
    0) fill_detail="the fill window's report holds every limit" fill_held=true ;;
    failed) fill_detail='the fill window did not run, or its fill did not end in it' fill_held=false ;;
    *) fill_detail="the fill window's report exit=$FILL_REPORT" fill_held=false ;;
  esac
  if [ "$REPORT_STATUS" = 0 ] && $fill_held; then
    verdict c-limits PASS "$fill_detail; the 30-minute window's report holds every limit"
  else
    verdict c-limits FAIL "$fill_detail; the 30-minute window's report exit=$REPORT_STATUS"
  fi
  boot_read_windows
  if [ -n "${HEAD_LOAD_ONLY:-}" ] && ! jq -e 'any(.variants[]; .name == "v1-project-artifacts")' "$WORKLOAD" > /dev/null; then
    say "PROJECT-ARTIFACTS-ALONE skipped: this small read's workload holds no v1-project-artifacts variant (HEAD_LOAD_ONLY)"
  elif ! project_artifacts_probe "$FORMS_HEAD"; then
    say "PROJECT-ARTIFACTS-ALONE failures recorded; see head-project-artifacts-alone verdict"
  fi
else
  verdict c-limits FAIL "the head's window did not run"
fi
HEAD_STEP=$PHASE_DIR/step
say "BASE step ${BASE_STEP:-none}, HEAD fill step $PHASE_DIR/fill, HEAD step $HEAD_STEP"
phase_end
fi

# L-C runs the control's window with no head window of its own: the head's is L-H's.
if part_runs control-load && [ -z "${HEAD_LOAD_ONLY:-}" ] && { $HEAD_WINDOW_RAN || ! part_runs head-load; }; then
phase_begin control-load
mkdir -p "$PHASE_DIR/step"
PREWARM=1 reset_on control real "$PHASE_DIR/step/dispatch.log"
wait_backlink_fill "$PHASE_DIR/step/dispatch.log"
one_source_settle control control-load
load_window control "$FORMS_HEAD"
window_status=$?
drains control-load-after-runs control
if [ "$window_status" = 0 ]; then
  report_step control "$PHASE_DIR/step" "$PHASE_DIR/report"
  head_report=-
  [ -z "${HEAD_STEP:-}" ] || head_report=$HEAD_STEP/issue-reads-report.json
  if judge_control "$head_report" "$PHASE_DIR/step/issue-reads-report.json" \
      "$PHASE_DIR/step/dispatch.log" "$REPORT_STATUS" "$WORKLOAD" > "$PHASE_DIR/control-judge.txt" 2>&1; then
    control_result=PASS
  else
    control_result=FAIL
  fi
  verdict c-limits-negative-control "$control_result" "$(tr '\n' ';' < "$PHASE_DIR/control-judge.txt")"
else
  verdict c-limits-negative-control FAIL "the control's window did not run"
fi
say "BASE step ${BASE_STEP:-none}, HEAD step ${HEAD_STEP:-none}, CONTROL step $PHASE_DIR/step"
phase_end
fi

say "VERDICTS"
cat "$OUT/verdicts.txt"
if [ "${#FAILED_CHECKS[@]}" -gt 0 ]; then
  fail "checks missed: ${FAILED_CHECKS[*]}"
fi
say "DONE every check passed"
