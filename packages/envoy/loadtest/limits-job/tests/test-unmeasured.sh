#!/usr/bin/env bash
# test-unmeasured.sh [CASE...]: script tests of the diagnostic part L-U's steps (unmeasured.sh, through
# unmeasured_steps as run.sh's unmeasured phase calls them; test-parts.sh holds the phase and its order),
# in the issue pod with no database: q answers each statement as the database would and keeps it in
# q.log, statements_snapshot copies a constructed snapshot, the head's binary and the hold hook are
# stubs, the head's sources are files of the case, and relay_follow.py follows fake-live.py. Each case
# prints PASS or FAIL; the run exits 1 if any fails. JOB_DIR (default the parent) points it at a copy
# of the scripts, which controls.sh breaks.
set -uo pipefail
export PYTHONDONTWRITEBYTECODE=1
JOB=${JOB_DIR:-$(cd "$(dirname "$0")/.." && pwd)}
TESTS=$(cd "$(dirname "$0")" && pwd)
WORK=$(mktemp -d "${TMPDIR:-/tmp}/unmeasured-tests.XXXXXX")
trap 'rm -rf "$WORK"' EXIT
DEF=$(printf definition | sha256sum | cut -d' ' -f1)
UNTRACKED="set pg_stat_statements.track = 'none';"
TAB=$'\t'
NOW='2026-12-24 10:00:00+00'

want() { grep -qF -- "$2" <<< "$1" || { echo "MISSING: $2"; return 1; }; }

# step_env NAME: what run.sh holds when its unmeasured phase calls a step, under $WORK/NAME: the
# definition DEF, the server's log, the head's sources (the process's texts in Go's layout), q (the
# reset, the clock and the sweep's two reads answered here, SWEPT_T<timing> (t or f, default f) for a
# timing's read of whether the sweep ran and SWEEPING's nth (its last for every later read, f where
# empty) for whether it runs now; every other statement by the case's answer function; q.log keeps
# each statement), qf (the file it ran in qf.sql), the snapshot of each label (snapshot, a timing's
# own where the case made one), sleep (fractions of a second slept briefly, whole seconds moving
# SECONDS on, kept in sleeps) and verdict.
step_env() {
  ROOT=$WORK/$1
  P=IR PHASE_DIR=$ROOT/out LOADTEST_ROOT=$ROOT/lt BIN=$ROOT/bin SRC=$ROOT/src HEAD=head here=$JOB FAILED_CHECKS=() SWEEPING=()
  local refs=$SRC/packages/envoy/internal/dispatch/refs
  mkdir -p "$PHASE_DIR" "$LOADTEST_ROOT" "$BIN" "$refs"
  eval "$(awk 'index($0, "say() {") == 1 { print; exit }' "$JOB/lib.sh")"
  eval "$(awk '!on && index($0, "fail() {") == 1 { print; on = 1; next } on { print; if ($0 == "}") exit }' "$JOB/lib.sh")"
  eval "$(grep '^COUNT_STATEMENT_RX=' "$JOB/run.sh")"
  # shellcheck source=../unmeasured.sh
  source "$JOB/unmeasured.sh"
  UNMEASURED_LOG=$PHASE_DIR/dispatch.log UNMEASURED_DEF=$DEF UNMEASURED_STEP_SECONDS=2
  echo 'time=2026-12-24T10:00:00.000Z level=INFO msg="dispatch: backlink count fill ended"' > "$UNMEASURED_LOG"
  printf 'Authorization: Bearer agent-token\n' > "$LOADTEST_ROOT/agent.headers"
  printf 'func (w *BacklinkWorker) Pass() {\n\trows, err := w.Pool.Query(ctx, `\n\t\t%s\n\t`)\n}\n' \
    "${UNMEASURED_OWED_SQL//, (select/,$'\n\t\t\t'(select}" > "$refs/backlink_worker.go"
  printf 'const (\n\tbacklinkOldestUntakenSQL = `\n\t\t%s`\n\tbacklinkOldestIssueMarkSQL = `\n\t\t%s`\n)\n' \
    "${UNMEASURED_UNTAKEN_SQL//, (select/,$'\n\t\t\t'(select}" "$UNMEASURED_ISSUE_MARKS_SQL" > "$refs/backlink_report.go"
  printf -- '-- The fixed query.\nselect coalesce(floor(extract(epoch from $2::timestamptz - public.issue_backlink_oldest_owed_at($1)) * 1000), 0)::bigint;\n' \
    > "$refs/backlink_queue_age.sql"
  git() { [ "$1 $3" = "-C show" ] && cat "$2/${4#*:}"; }
  q() {
    local swept n
    printf '%s|%s\n' "$1" "${2//$'\n'/ }" >> "$ROOT/q.log"
    case $2 in
      'select pg_stat_statements_reset()') ;;
      "$UNTRACKED select clock_timestamp()") echo "$NOW" ;;
      *"greatest(last_sweep_started_at, last_sweep_ended_at) >= '$NOW', false)"*) swept=SWEPT_T$UNMEASURED_TIMING; echo "${!swept:-f}" ;;
      "$UNTRACKED select coalesce($UNMEASURED_SWEEPING, false) from public.issue_backlink_count_definitions where id = '$DEF'")
        n=$(nth sweeping)
        [ "${#SWEEPING[@]}" = 0 ] && echo f || echo "${SWEEPING[$((n < ${#SWEEPING[@]} ? n - 1 : ${#SWEEPING[@]} - 1))]}" ;;
      *) answer "$1" "$2" ;;
    esac
  }
  answer() { return 1; }
  qf() {
    cp "$2" "$ROOT/qf.sql" && echo "qf $1" >> "$ROOT/q.log"
    echo 'time=2026-12-24T10:02:00.000Z level=INFO msg="dispatch: backlink count queue" definition=d oldest_mark_age_ms=61000 issue_marks=71846 marks_untaken=0' >> "$UNMEASURED_LOG"
  }
  pg_url() { echo "postgres://postgres@127.0.0.1:1/$1?sslmode=disable"; }
  statements_snapshot() {
    { cp "$ROOT/$2.json" "$1" 2> /dev/null || cp "$ROOT/${2%-t?}.json" "$1"; } && echo "$P-VERDICT $2-statements PASS complete snapshot $1"
  }
  verdict() { echo "$P-VERDICT $*"; [ "$2" = PASS ] || FAILED_CHECKS+=("$1"); }
  sleep() {
    echo "$1" >> "$ROOT/sleeps"
    case $1 in
      0.*) command sleep 0.02 ;;
      *) SECONDS=$((SECONDS + ${SLEEP_STEP:-$1})) ;;
    esac
  }
}

# snapshot LABEL ROW...: the snapshot statements_snapshot keeps for LABEL, a statement a ROW
# (database, max_exec_time, mean_exec_time, calls and query, tab-separated).
snapshot() {
  local label=$1
  shift
  printf '%s\n' "$@" | jq -Rn '{statements: [inputs | split("\t") | {database_name: .[0], max_exec_time: (.[1] | tonumber),
    mean_exec_time: (.[2] | tonumber), calls: (.[3] | tonumber), query: .[4]}]}' > "$ROOT/$label.json"
}

# nth NAME: how many times NAME has been asked, this time included.
nth() { echo x >> "$ROOT/nth-$1"; wc -l < "$ROOT/nth-$1"; }

# head_binary STATUS LINE: the head's envoy-dispatch, which keeps its arguments and DATABASE_URL in
# command.log, appends LOG_LINE (where set) to the server's log, prints LINE and exits STATUS.
head_binary() {
  printf '%s\n' "${LOG_LINE:-}" > "$ROOT/log-line"
  printf '%s\n' "$2" > "$ROOT/output-line"
  printf '#!/bin/sh\necho "$* DATABASE_URL=$DATABASE_URL" >> %s\ngrep . %s >> %s\ncat %s\nexit %s\n' \
    "$ROOT/command.log" "$ROOT/log-line" "$UNMEASURED_LOG" "$ROOT/output-line" "$1" > "$BIN/dispatch-head"
  chmod +x "$BIN/dispatch-head"
}

# header STEP TIMING STATEMENTS SWEPT: the first line of a timing, as a regular expression.
header() { echo "^IR-UNMEASURED $1 timing=$2 wall_ms=[0-9]+ statements=$3 sweep_running=$4\$"; }
headers() { grep '^IR-UNMEASURED ' <<< "$1"; }

TRIGGER_TEXT='insert into public.issue_backlink_marks (relation, op, issues, nodes) values (tg_table_name, $1, array(select i.key collate "C" from public.issues i order by 1), $2)'
MARK_ROWS=("dispatch${TAB}812.5${TAB}812.5${TAB}1${TAB}select public.issue_backlink_mark_every_issue(\$1)"
  "dispatch${TAB}95.25${TAB}95.25${TAB}1${TAB}truncate public.refs"
  "dispatch${TAB}80${TAB}80${TAB}1${TAB}$TRIGGER_TEXT"
  "dispatch${TAB}40${TAB}20${TAB}2${TAB}insert into public.issue_backlink_issue_marks (definition_id, issue_key, mark_id, at) select distinct \$1::text"
  "postgres${TAB}9${TAB}9${TAB}1${TAB}select public.issue_backlink_mark_every_issue(\$1)"
  "dispatch${TAB}3${TAB}3${TAB}1${TAB}select key from public.issues where key = \$1")

# Step 0: a truncate of refs, rolled back, in a session that tracks nested statements, so the trigger's
# own insert has its row; the step's lines name that insert and the truncate alone.
case_truncate() {
  local out
  step_env truncate
  answer() { [[ $2 == *'truncate public.refs'* ]]; }
  snapshot unmeasured-0-truncate "${MARK_ROWS[@]}"
  out=$(unmeasured_steps 0-truncate)
  [ "$(cut -d'|' -f2- "$ROOT/q.log" | sed -n 3p)" = "set pg_stat_statements.track = 'all'; begin; set local lock_timeout = '10s'; truncate public.refs; rollback" ] &&
    [[ $(headers "$out") =~ $(header 0-truncate 1 2 false) ]] &&
    [ "$(grep '^IR-UNMEASURED-STATEMENT' <<< "$out")" = "IR-UNMEASURED-STATEMENT 0-truncate max_ms=95.250 mean_ms=95.250 calls=1 truncate public.refs
IR-UNMEASURED-STATEMENT 0-truncate max_ms=80.000 mean_ms=80.000 calls=1 ${TRIGGER_TEXT:0:120}" ] &&
    want "$out" 'IR-UNMEASURED-VERDICT 0-truncate over_15s=false timing=1 sweep_running=false' && [ -s "$PHASE_DIR/0-truncate-t1-pg-stat-statements.json" ] &&
    ! grep -q 'CANCELLED\|FAIL\|RETIME' <<< "$out" || { echo "$out"; cat "$ROOT/q.log"; return 1; }
}

# Step 1: the reset, then the head's command on dispatch; its lines name the command's statement alone.
case_mark() {
  local out
  step_env mark
  head_binary 0 "mark-backlink-counts: marked every issue's backlink count for counting again"
  snapshot unmeasured-1-mark "${MARK_ROWS[@]}"
  out=$(unmeasured_steps 1-mark)
  [ "$(cut -d'|' -f2- "$ROOT/q.log" | head -n 3)" = "select pg_stat_statements_reset()
$UNTRACKED select clock_timestamp()
$UNTRACKED select clock_timestamp()" ] &&
    [ "$(cat "$ROOT/command.log")" = "mark-backlink-counts DATABASE_URL=postgres://postgres@127.0.0.1:1/dispatch?sslmode=disable" ] &&
    [[ $(headers "$out") =~ $(header 1-mark 1 1 false) ]] &&
    [ "$(grep '^IR-UNMEASURED-STATEMENT' <<< "$out")" = 'IR-UNMEASURED-STATEMENT 1-mark max_ms=812.500 mean_ms=812.500 calls=1 select public.issue_backlink_mark_every_issue($1)' ] &&
    want "$out" 'IR-UNMEASURED-VERDICT 1-mark over_15s=false timing=1 sweep_running=false' && ! grep -q 'CANCELLED\|FAIL' <<< "$out" ||
    { echo "$out"; cat "$ROOT/q.log" "$ROOT/command.log"; return 1; }
}

# A count statement the role's timeout cancelled holds no row: a count line of the server's log or a
# line of the step's own output naming one makes the step over 15 s; another statement's does not.
case_cancelled() {
  local out
  step_env cancelled
  LOG_LINE='time=2026-12-24T10:01:00.000Z level=ERROR msg="dispatch: backlink count pass" error="take backlink marks: ERROR: canceling statement due to statement timeout (SQLSTATE 57014)"'
  head_binary 1 'mark-backlink-counts: ERROR: canceling statement due to statement timeout (SQLSTATE 57014)'
  echo 'time=2026-12-24T09:59:00.000Z level=ERROR msg="dispatch: backlink count pass" error="(SQLSTATE 57014)"' >> "$UNMEASURED_LOG"
  echo 'time=2026-12-24T10:00:30.000Z level=ERROR msg="dispatch: reconcile issue task progress" error="(SQLSTATE 57014)"' > "$WORK/main-line"
  snapshot unmeasured-1-mark "${MARK_ROWS[@]}"
  # A count line before the step's start does not count, and nor does main's line in the step.
  cp "$ROOT/unmeasured-1-mark.json" "$PHASE_DIR/1-mark-t1-pg-stat-statements.json"
  out=$(UNMEASURED_TIMING=1; unmeasured_begin x > /dev/null; cat "$WORK/main-line" >> "$UNMEASURED_LOG"
    unmeasured_lines 1-mark 5 "$UNMEASURED_FROM" "$UNMEASURED_AT" issue_backlink_mark_every_issue; echo "OVER ${UNMEASURED_OVER[1-mark]}")
  want "$out" 'OVER false' && ! grep -q CANCELLED <<< "$out" ||
    { echo "$out"; echo "a cancellation before the step or of another statement counted"; return 1; }
  out=$(unmeasured_steps 1-mark)
  want "$out" "IR-UNMEASURED-CANCELLED 1-mark n=2 ${LOG_LINE:0:300}" && want "$out" 'IR-UNMEASURED-VERDICT 1-mark over_15s=true timing=1' &&
    want "$out" 'IR-VERDICT unmeasured-1-mark FAIL mark-backlink-counts exit=1: mark-backlink-counts: ERROR: canceling statement' ||
    { echo "$out"; return 1; }
}

# Step 2: the inbox and the queue read, untracked, until both are empty; its lines, in step 1's reset,
# leave step 1's statement and every statement but the count's out; one over 15 s with no sweep makes
# it over 15 s, with no second timing.
case_take() {
  local out
  step_env take
  answer() {
    case $2 in
      *'select (select count(*) from public.issue_backlink_marks)'*) case $(nth raw) in 1 | 2) echo 1 ;; *) echo 0 ;; esac ;;
      *'select count(*) from public.issue_backlink_issue_marks'*) echo 71846 ;;
      *) return 1 ;;
    esac
  }
  snapshot unmeasured-2-take "${MARK_ROWS[0]}" "${MARK_ROWS[@]:3}" \
    "dispatch${TAB}15000.5${TAB}15000.5${TAB}1${TAB}insert into public.issue_backlink_issue_marks select distinct \$1::text, n.issue" \
    "dispatch${TAB}210${TAB}210${TAB}1${TAB}delete from public.issue_backlink_mark_queue where definition_id = \$1 and mark_id = any(\$2::bigint[])"
  UNMEASURED_MARKED=$(now_ms) UNMEASURED_TAKE_FROM=0 UNMEASURED_TAKE_AT=$NOW
  out=$(unmeasured_steps 2-take)
  [ "$(grep -c "^dispatch|$UNTRACKED select (select count(\*) from public.issue_backlink_marks)" "$ROOT/q.log")" = 3 ] &&
    ! grep -v "^dispatch|$UNTRACKED " "$ROOT/q.log" && want "$out" 'IR-UNMEASURED-DEBT 2-take issue_marks=71846' &&
    [[ $(headers "$out") =~ $(header 2-take 1 3 false) ]] &&
    [ "$(grep '^IR-UNMEASURED-STATEMENT' <<< "$out" | cut -d' ' -f3 | tr '\n' ' ')" = 'max_ms=15000.500 max_ms=210.000 max_ms=40.000 ' ] &&
    want "$out" 'IR-UNMEASURED-VERDICT 2-take over_15s=true timing=1 sweep_running=false' && ! grep -q 'FAIL\|RETIME' <<< "$out" ||
    { echo "$out"; cat "$ROOT/q.log"; return 1; }
}

# A queue that never empties ends the step at its bound, with its lines and a failure naming it.
case_take_never_empties() {
  local out
  step_env never
  answer() { case $2 in *'issue_backlink_marks)'*) echo 1 ;; *) echo 0 ;; esac; }
  snapshot unmeasured-2-take "${MARK_ROWS[@]}"
  UNMEASURED_MARKED=$(now_ms) UNMEASURED_TAKE_FROM=0 UNMEASURED_TAKE_AT=$NOW UNMEASURED_STEP_SECONDS=1
  out=$(unmeasured_steps 2-take)
  want "$out" 'IR-VERDICT unmeasured-2-take FAIL 1 raw marks untaken 1 s after the command' && want "$out" 'IR-UNMEASURED-VERDICT 2-take' ||
    { echo "$out"; return 1; }
}

# Step 3: UNMEASURED_READS rounds of the process's owed list and report reads, each bound to the
# definition (the report's in one repeatable read transaction with the fixed query read from the
# head), and the process's own report line read from the step's log.
case_owed() {
  local out want_round
  step_env owed
  snapshot unmeasured-3-owed "dispatch${TAB}61.5${TAB}40${TAB}18${TAB}select o.issue_key, (select pg_catalog.min(m.marked_at) from public.issue_backlink_issue_marks_of(\$1, o.issue_key) m)" \
    "dispatch${TAB}12${TAB}9${TAB}6${TAB}select i.oldest_at, i.marks from public.issue_backlink_issue_marks_oldest(\$1) i"
  UNMEASURED_READS=3
  out=$(unmeasured_steps 3-owed)
  want_round="$UNMEASURED_OWED_SQL \\bind '$DEF' 500 \\g
begin isolation level repeatable read;
select clock_timestamp() as at \\gset
$UNMEASURED_UNTAKEN_SQL \\bind '$DEF' \\g
$UNMEASURED_ISSUE_MARKS_SQL \\bind '$DEF' \\g
select coalesce(floor(extract(epoch from \$2::timestamptz - public.issue_backlink_oldest_owed_at(\$1)) * 1000), 0)::bigint \\bind '$DEF' :'at' \\g
rollback;"
  [ "$(cat "$ROOT/qf.sql")" = "$(printf '%s\n%s\n%s' "$want_round" "$want_round" "$want_round")" ] &&
    want "$(cat "$ROOT/q.log")" 'qf dispatch' && want "$out" 'IR-UNMEASURED-DEBT 3-owed issue_marks=71846 marks_untaken=0' &&
    [[ $(headers "$out") =~ $(header 3-owed 1 2 false) ]] &&
    want "$out" 'IR-UNMEASURED-STATEMENT 3-owed max_ms=61.500 mean_ms=40.000 calls=18 select o.issue_key' &&
    want "$out" 'IR-UNMEASURED-VERDICT 3-owed over_15s=false timing=1 sweep_running=false' && ! grep -q FAIL <<< "$out" ||
    { echo "$out"; diff <(printf '%s\n' "$want_round") "$ROOT/qf.sql" | head -n 20; return 1; }
}

# A head whose owed list is not the text the step sends gets no read of the step's own; the step
# names it and still gives the process's statements.
case_owed_head_differs() {
  local out
  step_env differs
  sed -i 's/issue_backlink_issues_owed(\$1, \$2)/issue_backlink_issues_owed($1, $2, $3)/' "$SRC/packages/envoy/internal/dispatch/refs/backlink_worker.go"
  snapshot unmeasured-3-owed "dispatch${TAB}61.5${TAB}40${TAB}18${TAB}select o.issue_key from public.issue_backlink_issues_owed(\$1, \$2, \$3)"
  echo 'time=2026-12-24T10:02:00.000Z level=INFO msg="dispatch: backlink count queue" issue_marks=5 marks_untaken=0' > "$WORK/report"
  out=$( (command sleep 0.3; cat "$WORK/report" >> "$UNMEASURED_LOG") & unmeasured_steps 3-owed)
  [ ! -e "$ROOT/qf.sql" ] && want "$out" "IR-VERDICT unmeasured-3-owed FAIL the head's owed list or report reads are not this step's" &&
    want "$out" 'IR-UNMEASURED-STATEMENT 3-owed max_ms=61.500' || { echo "$out"; return 1; }
}

# A timing over 15 s while the sweep ran is timed again once the sweep reads ended (read each 10 s);
# both timings print, and the second, under 15 s with no sweep, decides.
case_sweep_retime() {
  local out
  step_env retime
  snapshot unmeasured-3-owed-t1 "dispatch${TAB}15500${TAB}900${TAB}18${TAB}select o.issue_key from public.issue_backlink_issues_owed(\$1, \$2)"
  snapshot unmeasured-3-owed-t2 "dispatch${TAB}640${TAB}40${TAB}18${TAB}select o.issue_key from public.issue_backlink_issues_owed(\$1, \$2)"
  echo 'time=2026-12-24T10:02:00.000Z level=INFO msg="dispatch: backlink count queue" issue_marks=5 marks_untaken=0' >> "$UNMEASURED_LOG"
  SWEPT_T1=t SWEEPING=(t t f)
  out=$(UNMEASURED_FROM=0 unmeasured_steps 3-owed)
  [ "$(headers "$out" | wc -l)" = 2 ] && [[ $(headers "$out" | head -n 1) =~ $(header 3-owed 1 1 true) ]] &&
    [[ $(headers "$out" | tail -n 1) =~ $(header 3-owed 2 1 false) ]] &&
    want "$out" 'IR-UNMEASURED-RETIME 3-owed: over 15 s while the sweep ran; timed again once it has ended' &&
    want "$out" 'IR-UNMEASURED-STATEMENT 3-owed max_ms=15500.000' && want "$out" 'IR-UNMEASURED-STATEMENT 3-owed max_ms=640.000' &&
    [ "$(grep -c '^IR-UNMEASURED-VERDICT' <<< "$out")" = 1 ] && want "$out" 'IR-UNMEASURED-VERDICT 3-owed over_15s=false timing=2 sweep_running=false' &&
    [ "$(grep -cx 10 "$ROOT/sleeps")" = 2 ] && [ -s "$PHASE_DIR/3-owed-t1-pg-stat-statements.json" ] && [ -s "$PHASE_DIR/3-owed-t2-pg-stat-statements.json" ] ||
    { echo "$out"; cat "$ROOT/sleeps"; return 1; }
}

# A timing over 15 s with no sweep is not timed again; nor one under 15 s while the sweep ran.
case_sweep_no_retime() {
  local out
  step_env no-retime
  snapshot unmeasured-3-owed "dispatch${TAB}15500${TAB}900${TAB}18${TAB}select o.issue_key from public.issue_backlink_issues_owed(\$1, \$2)"
  echo 'time=2026-12-24T10:02:00.000Z level=INFO msg="dispatch: backlink count queue" issue_marks=5 marks_untaken=0' >> "$UNMEASURED_LOG"
  out=$(UNMEASURED_FROM=0 unmeasured_steps 3-owed)
  [ "$(headers "$out" | wc -l)" = 1 ] && ! grep -q RETIME <<< "$out" &&
    want "$out" 'IR-UNMEASURED-VERDICT 3-owed over_15s=true timing=1 sweep_running=false' || { echo "$out"; return 1; }
  snapshot unmeasured-3-owed "dispatch${TAB}640${TAB}40${TAB}18${TAB}select o.issue_key from public.issue_backlink_issues_owed(\$1, \$2)"
  out=$(SWEPT_T1=t UNMEASURED_FROM=0 unmeasured_steps 3-owed)
  [ "$(headers "$out" | wc -l)" = 1 ] && ! grep -q RETIME <<< "$out" &&
    want "$out" 'IR-UNMEASURED-VERDICT 3-owed over_15s=false timing=1 sweep_running=true' || { echo "$out"; return 1; }
}

# A sweep that runs past UNMEASURED_SWEEP_SECONDS leaves the first timing the verdict, and a failure.
case_sweep_never_ends() {
  local out
  step_env sweep-never
  snapshot unmeasured-3-owed "dispatch${TAB}15500${TAB}900${TAB}18${TAB}select o.issue_key from public.issue_backlink_issues_owed(\$1, \$2)"
  echo 'time=2026-12-24T10:02:00.000Z level=INFO msg="dispatch: backlink count queue" issue_marks=5 marks_untaken=0' >> "$UNMEASURED_LOG"
  SWEPT_T1=t SWEEPING=(t)
  out=$(UNMEASURED_FROM=0 UNMEASURED_SWEEP_SECONDS=30 unmeasured_steps 3-owed)
  [ "$(headers "$out" | wc -l)" = 1 ] && want "$out" 'IR-VERDICT unmeasured-3-owed FAIL the sweep ran past 30 s: timed under it alone' &&
    want "$out" 'IR-UNMEASURED-VERDICT 3-owed over_15s=true timing=1 sweep_running=true' || { echo "$out"; return 1; }
}

# 1-mark and 2-take are timed again together where the take alone was over 15 s while the sweep ran:
# the command runs a second time, for a new mark, and both verdicts are the second timing's.
case_sweep_retime_pair() {
  local out
  step_env pair
  answer() {
    case $2 in
      *'select (select count(*) from public.issue_backlink_marks)'*) echo 0 ;;
      *'select count(*) from public.issue_backlink_issue_marks'*) echo 71846 ;;
      *) return 1 ;;
    esac
  }
  head_binary 0 'mark-backlink-counts: marked'
  snapshot unmeasured-1-mark "${MARK_ROWS[@]}"
  snapshot unmeasured-2-take-t1 "dispatch${TAB}16000${TAB}16000${TAB}1${TAB}insert into public.issue_backlink_issue_marks select distinct \$1::text, n.issue"
  snapshot unmeasured-2-take-t2 "dispatch${TAB}700${TAB}700${TAB}1${TAB}insert into public.issue_backlink_issue_marks select distinct \$1::text, n.issue"
  SWEPT_T1=t SWEEPING=(f)
  out=$(unmeasured_steps 1-mark 2-take)
  [ "$(wc -l < "$ROOT/command.log")" = 2 ] && [ "$(headers "$out" | cut -d' ' -f2,3 | tr '\n' ' ')" = '1-mark timing=1 2-take timing=1 1-mark timing=2 2-take timing=2 ' ] &&
    want "$out" 'IR-UNMEASURED-RETIME 1-mark 2-take: over 15 s while the sweep ran' &&
    want "$out" 'IR-UNMEASURED-VERDICT 1-mark over_15s=false timing=2 sweep_running=false' &&
    want "$out" 'IR-UNMEASURED-VERDICT 2-take over_15s=false timing=2 sweep_running=false' || { echo "$out"; return 1; }
}

# Step 4: one untracked transaction writes a definition unseen for 8 days holding a copy of every count
# and issue mark of DEF's, a notice on the marks channel wakes the mark loop, and the step lasts until
# that definition's row is gone.
case_retire() {
  local out id setup
  step_env retire
  id=$(printf infra-7290-unmeasured-retired | sha256sum | cut -d' ' -f1)
  answer() {
    case $2 in
      *pg_notify*) ;;
      *'commit;'*) echo '71960 counts 71846 issue marks' ;;
      *"from public.issue_backlink_count_definitions where id = '$id'") case $(nth left) in 1) echo 1 ;; *) echo 0 ;; esac ;;
      *) return 1 ;;
    esac
  }
  snapshot unmeasured-4-retire "dispatch${TAB}380${TAB}380${TAB}1${TAB}delete from public.issue_backlink_counts where definition_id = any(\$1::text[])" \
    "dispatch${TAB}120${TAB}120${TAB}1${TAB}delete from public.issue_backlink_issue_marks where definition_id = any(\$1::text[])"
  out=$(unmeasured_steps 4-retire)
  setup=$(grep 'commit;' "$ROOT/q.log" | tr -s ' ')
  [[ $setup == "dispatch|$UNTRACKED begin; set local statement_timeout = 0; "* ]] &&
    want "$setup" "select '$id', build_hash, catalog_fingerprint, catalog_rows, inputs, registered_at, now() - interval '8 days' from public.issue_backlink_count_definitions where id = '$DEF';" &&
    want "$setup" "select issue_key, '$id', part, count, counted_at, first_counted_at, generation from public.issue_backlink_counts where definition_id = '$DEF';" &&
    want "$setup" "select '$id', issue_key, mark_id, at from public.issue_backlink_issue_marks where definition_id = '$DEF'; commit;" &&
    [ "$(sed -n 4p "$ROOT/q.log")" = "dispatch|$UNTRACKED select pg_notify('dispatch_issue_backlink_marks', '')" ] &&
    [ "$(grep -c "where id = '$id'\$" "$ROOT/q.log")" = 2 ] &&
    want "$out" "IR-UNMEASURED-DEBT 4-retire definition $id, unseen for 8 days, holds 71960 counts 71846 issue marks" &&
    want "$out" 'IR-UNMEASURED-STATEMENT 4-retire max_ms=380.000 mean_ms=380.000 calls=1 delete from public.issue_backlink_counts where definition_id = any($1::text[])' &&
    want "$out" 'IR-UNMEASURED-VERDICT 4-retire over_15s=false timing=1 sweep_running=false' && ! grep -q FAIL <<< "$out" ||
    { echo "$out"; cat "$ROOT/q.log"; return 1; }
}

# A definition the pass does not retire within the bound fails the step.
case_retire_not_retired() {
  local out
  step_env not-retired
  answer() { case $2 in *'commit;'*) echo '1 counts 1 issue marks' ;; *"where id = '"*) echo 1 ;; esac; }
  snapshot unmeasured-4-retire "dispatch${TAB}1${TAB}1${TAB}1${TAB}select 1 from public.issue_backlink_marks"
  UNMEASURED_STEP_SECONDS=1
  out=$(unmeasured_steps 4-retire)
  want "$out" "was not retired: 1 counts 1 issue marks" || { echo "$out"; return 1; }
}

# Step 5: relay_follow.py follows every issue on fake-live.py, 64 a socket, every ping answered; once
# each has its first frame or refusal, the relay's connection is ended, the step lasts until its
# generations read has a row, and its lines name the relay's statements alone.
case_relay() {
  local out port
  step_env relay
  unset -f sleep
  seq -f 'PRJA-%g' 1 130 > "$ROOT/issues"
  python3 -u "$TESTS/fake-live.py" 'Authorization: Bearer agent-token' PRJA-7 "$ROOT/live.log" > "$ROOT/live.out" 2>&1 &
  for _ in $(seq 1 50); do
    port=$(sed -n 's/^PORT //p' "$ROOT/live.out")
    [ -n "$port" ] && break
    command sleep 0.1
  done
  DISPATCH_URL=http://127.0.0.1:$port
  answer() {
    case $2 in
      "$UNTRACKED select key from public.issues") cat "$ROOT/issues" ;;
      *"application_name like 'dispatch-backlink-relay %'"*) echo 4242 ;;
      *'pg_terminate_backend(4242)'*) echo t ;;
      *pg_stat_statements*) case $(nth calls) in 1) echo 0 ;; *) echo 1 ;; esac ;;
      *) return 1 ;;
    esac
  }
  snapshot unmeasured-5-relay "dispatch${TAB}88.25${TAB}88.25${TAB}1${TAB}select issue_key, definition_id, pg_catalog.max(generation) from public.issue_backlink_counts where issue_key = any(\$1::text[]) group by issue_key, definition_id" \
    "dispatch${TAB}61.5${TAB}40${TAB}18${TAB}select o.issue_key from public.issue_backlink_issues_owed(\$1, \$2)"
  out=$(UNMEASURED_STEP_SECONDS=20 unmeasured_steps 5-relay)
  kill %1 2> /dev/null
  [[ $(grep '^IR-UNMEASURED-FOLLOWING 5-relay {' <<< "$out") == *'"issues": 130, "sockets": 3, "followed": 129, "refused": {"NOT_FOUND": 1}, "closed": 0'* ]] &&
    want "$out" 'IR-UNMEASURED-FOLLOWING 5-relay relay redials=0 relay_follow.py followed=129 refused=1' &&
    [ "$(sort "$ROOT/live.log")" = "$(printf 'connection 1 subscriptions=64\nconnection 2 subscriptions=64\nconnection 3 subscriptions=2\npong 1 ok\npong 2 ok\npong 3 ok')" ] &&
    [[ $(headers "$out") =~ $(header 5-relay 1 1 false) ]] &&
    want "$out" 'IR-UNMEASURED-STATEMENT 5-relay max_ms=88.250 mean_ms=88.250 calls=1 select issue_key, definition_id' &&
    want "$out" 'IR-UNMEASURED-VERDICT 5-relay over_15s=false timing=1 sweep_running=false' && [ "$(grep -c pg_stat_statements "$ROOT/q.log")" -ge 3 ] &&
    want "$(cat "$ROOT/q.log")" "dispatch|$UNTRACKED select pg_terminate_backend(4242)" &&
    ! grep -q FAIL <<< "$out" || { echo "$out"; cat "$ROOT/live.log" "$ROOT/out/5-relay.follow.out"; return 1; }
}

# relay_follow.py past select()'s 1,024 descriptors, as every issue of the copy needs (1,123 sockets):
# 65,600 issues on 1,025 sockets, each subscription answered, each ping answered.
case_relay_past_select() {
  local port follower
  step_env many
  seq -f 'PRJA-%g' 1 65600 > "$ROOT/issues"
  python3 -u "$TESTS/fake-live.py" 'Authorization: Bearer agent-token' '' "$ROOT/live.log" > "$ROOT/live.out" 2>&1 &
  for _ in $(seq 1 50); do
    port=$(sed -n 's/^PORT //p' "$ROOT/live.out")
    [ -n "$port" ] && break
    command sleep 0.1
  done
  python3 "$JOB/relay_follow.py" "ws://127.0.0.1:$port/ws/live" "$LOADTEST_ROOT/agent.headers" "$ROOT/issues" "$ROOT/ready" "$ROOT/stop" \
    > "$ROOT/follow.out" 2>&1 &
  follower=$!
  for _ in $(seq 1 900); do
    [ -s "$ROOT/ready" ] || ! kill -0 "$follower" 2> /dev/null && break
    command sleep 0.1
  done
  touch "$ROOT/stop"
  wait "$follower"
  kill %1 2> /dev/null
  [[ $(cat "$ROOT/ready") == *'"issues": 65600, "sockets": 1025, "followed": 65600, "refused": {}, "closed": 0'* ]] &&
    [ "$(grep -c ' ok$' "$ROOT/live.log")" = 1025 ] || { cat "$ROOT/ready" "$ROOT/follow.out"; tail -n 3 "$ROOT/live.log"; return 1; }
}

# The settle: the fill wait alone, then whether the sweep runs, read once.
case_settle() {
  local out
  step_env settle
  wait_backlink_fill() { BACKLINK_COUNT=t FILL_DEFINITION=$DEF FILL_ENDED='2026-12-24 06:36:45+00'; }
  SWEEPING=(t)
  out=$(unmeasured_settle "$UNMEASURED_LOG")
  [ ! -e "$ROOT/sleeps" ] && [ "$(wc -l < "$ROOT/q.log")" = 1 ] &&
    want "$out" "IR-UNMEASURED-SETTLED definition=$DEF fill_ended_at=2026-12-24 06:36:45+00 sweep_running=t" || { echo "$out"; cat "$ROOT/q.log"; return 1; }
  wait_backlink_fill() { BACKLINK_COUNT=f; }
  out=$(unmeasured_settle "$UNMEASURED_LOG"; echo 'the caller went on')
  [ $? = 1 ] && want "$out" 'IR-FAILED L-U times the backlink count, and the head holds no issue_backlink_count_definitions' &&
    [[ $out != *'the caller went on'* ]] || { echo "$out"; return 1; }
}

# The hold: every key of issues and of the stored counts, through the hook, 5,000 a request, with the
# agent's credential; a refusal stops the run.
case_hold() {
  local out
  step_env hold
  answer() { seq -f 'PRJA-%g' 1 12001; }
  api() {
    local body
    body=$(cat)
    echo "$1 $2 $3 $(jq '.issues | length' <<< "$body") $(jq -r '.issues[0]' <<< "$body")" >> "$ROOT/api.log"
    echo "${HOOK_CODE:-204}"
  }
  out=$(unmeasured_hold)
  [ "$(cat "$ROOT/api.log")" = 'agent POST /api/v1/_test/backlink-hold 5000 PRJA-1
agent POST /api/v1/_test/backlink-hold 5000 PRJA-5001
agent POST /api/v1/_test/backlink-hold 2001 PRJA-10001' ] &&
    want "$(cat "$ROOT/q.log")" "dispatch|$UNTRACKED select key from public.issues union select issue_key from public.issue_backlink_counts" &&
    want "$out" 'IR-UNMEASURED-HELD 12001 issue keys held from counting' || { echo "$out"; cat "$ROOT/api.log"; return 1; }
  out=$(HOOK_CODE=404 unmeasured_hold; echo 'the caller went on')
  [ $? = 1 ] && want "$out" 'IR-FAILED POST /api/v1/_test/backlink-hold answered 404' && [[ $out != *'the caller went on'* ]] ||
    { echo "$out"; return 1; }
}

CASES=(truncate mark cancelled take take_never_empties owed owed_head_differs sweep_retime sweep_no_retime sweep_never_ends
  sweep_retime_pair retire retire_not_retired relay relay_past_select settle hold)
[ "$#" = 0 ] || CASES=("$@")
failed=0
for c in "${CASES[@]}"; do
  if ("case_$c") > "$WORK/$c.log" 2>&1; then
    echo "PASS $c"
  else
    echo "FAIL $c"
    tail -n 25 "$WORK/$c.log" | sed 's/^/  | /'
    failed=1
  fi
done
exit "$failed"
