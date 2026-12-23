#!/usr/bin/env bash
# test-capture.sh [CASE...]: script tests of the statement-capture run (capture.sh) and of the
# plan-shape record (copy.sh, copy_plan_shapes), with no database: q is a stub whose
# log_min_duration_statement follows its alter system calls, the Postgres log is a file the test
# appends stack.sh-shaped lines to, and psql (in PGBIN) answers CompareRule's tools as Postgres would:
# a generic plan for each EXPLAIN, the index and TOAST rows they ask for. Each case prints PASS or
# FAIL; the run exits 1 if any fails. JOB_DIR names the scripts to test (default: this directory's
# parent), which controls.sh points at a copy with one rule broken.
set -uo pipefail
export PYTHONDONTWRITEBYTECODE=1
JOB=${JOB_DIR:-$(cd "$(dirname "$0")/.." && pwd)}
WORK=$(mktemp -d "${TMPDIR:-/tmp}/capture-tests.XXXXXX")
trap 'rm -rf "$WORK"' EXIT

want() { grep -qF -- "$2" <<< "$1" || { echo "MISSING: $2"; return 1; }; }

# capture_env NAME: what run.sh holds when it calls capture.sh and copy.sh, under $WORK/NAME, with
# the stubs q (and its setting file), pg_port, sleep, and $PGBIN/psql.
capture_env() {
  ROOT=$WORK/$1
  P=IR LOADTEST_ROOT=$ROOT/lt IN=$ROOT/in PHASE=forms PHASE_DIR=$ROOT/out/05-forms PGBIN=$ROOT/pgbin here=$JOB TMPDIR=$ROOT/tmp
  mkdir -p "$LOADTEST_ROOT/pg/log" "$IN" "$PHASE_DIR" "$PGBIN" "$TMPDIR"
  export TMPDIR
  eval "$(awk 'index($0, "say() {") == 1 { print; exit }' "$JOB/lib.sh")"
  eval "$(awk '!on && index($0, "fail() {") == 1 { print; on = 1; next } on { print; if ($0 == "}") exit }' "$JOB/lib.sh")"
  # shellcheck source=../copy.sh
  source "$JOB/copy.sh"
  # shellcheck source=../capture.sh
  source "$JOB/capture.sh"
  echo 50ms > "$ROOT/setting"
  q() {
    echo "q $1 $2" >> "$ROOT/calls"
    case $2 in
      'show log_min_duration_statement') cat "$ROOT/setting" ;;
      'alter system set log_min_duration_statement = 0') echo 0 > "$ROOT/setting" ;;
      'alter system reset log_min_duration_statement') echo 50ms > "$ROOT/setting" ;;
    esac
  }
  pg_port() { echo 5432; }
  sleep() { :; }
  # psql as CompareRule's tools call it: -c reads (the index map, which tables have TOAST), or an
  # EXPLAIN on standard input, answered with a generic plan of an index scan of public.issues; a
  # text holding FAILPLAN answers an error, as a text that does not plan would.
  cat > "$PGBIN/psql" << 'PSQL'
#!/bin/bash
for a in "$@"; do last=$a; done
case " $* " in
  *" -c "*)
    case $last in
      *reltoastrelid*) printf 'public.issues\ttrue\n' ;;
      *pg_index*) printf 'issues_pkey\tpublic.issues_pkey\tpublic.issues\n' ;;
    esac
    exit 0 ;;
esac
sql=$(cat)
case $sql in *FAILPLAN*) echo 'ERROR:  relation "nope" does not exist' >&2; exit 3 ;; esac
case $sql in *'explain (generic_plan, format json)'*)
  echo '[{"Plan": {"Node Type": "Index Scan", "Scan Direction": "Forward", "Relation Name": "issues", "Schema": "public", "Index Name": "issues_pkey"}}]' ;;
esac
PSQL
  chmod +x "$PGBIN/psql"
}

# pass_log: a dry pass's log lines, appended between statement_log_begin and statement_log_end.
pass_log() {
  cat >> "$LOADTEST_ROOT/pg/log/postgresql-20261223-0600.log" << 'LOG'
2026-12-23 06:00:01.000 UTC [11] dispatch LOG:  duration: 0.050 ms  parse stmt_2: SELECT a FROM issues WHERE key = $1
2026-12-23 06:00:01.001 UTC [11] dispatch LOG:  duration: 0.020 ms  bind stmt_2: SELECT a FROM issues WHERE key = $1
2026-12-23 06:00:01.001 UTC [11] dispatch DETAIL:  Parameters: $1 = 'PRJA-1'
2026-12-23 06:00:01.002 UTC [11] dispatch LOG:  duration: 1.500 ms  execute stmt_2: SELECT a FROM issues WHERE key = $1
2026-12-23 06:00:01.002 UTC [11] dispatch DETAIL:  Parameters: $1 = 'PRJA-1'
2026-12-23 06:00:02.000 UTC [12] dispatch LOG:  duration: 2.500 ms  execute stmt_2: SELECT a FROM issues WHERE key = $1
2026-12-23 06:00:02.000 UTC [12] dispatch DETAIL:  Parameters: $1 = 'PRJA-2'
2026-12-23 06:00:03.000 UTC [13] dispatch LOG:  duration: 4.000 ms  execute <unnamed>: SELECT b
	FROM refs
	WHERE to_key = $1
2026-12-23 06:00:03.000 UTC [13] dispatch DETAIL:  Parameters: $1 = 'PRJA-3'
2026-12-23 06:00:04.000 UTC [14]  LOG:  duration: 0.300 ms  statement: select 1
2026-12-23 06:00:04.100 UTC [14]  LOG:  duration: 0.010 ms  statement: BEGIN
2026-12-23 06:00:04.200 UTC [14]  LOG:  duration: 0.010 ms  statement: commit
LOG
}

case_statement_log() {
  local out got
  capture_env statement_log
  printf '%s\n' '2026-12-23 06:00:00.000 UTC [10] dispatch LOG:  duration: 0.100 ms  execute stmt_1: SELECT old' > "$LOADTEST_ROOT/pg/log/postgresql-20261223-0600.log"
  statement_log_begin > "$ROOT/begin.out" 2>&1 || { cat "$ROOT/begin.out"; return 1; }
  want "$(cat "$ROOT/begin.out")" "STATEMENT-LOG on for the forms pass: log_min_duration_statement 0 (it read 50ms)" || return 1
  [ "$(cat "$ROOT/setting")" = 0 ] || { echo "log_min_duration_statement is not 0 during the pass"; return 1; }
  pass_log
  out=$( (statement_log_end "$PHASE_DIR/statements") 2>&1) || { echo "$out"; return 1; }
  want "$out" "STATEMENT-LOG off after the forms pass: entries=12 statements=4 distinct=3 utility=2" && want "$out" "log_min_duration_statement 50ms" || return 1
  [ "$(cat "$ROOT/setting")" = 50ms ] || { echo "log_min_duration_statement was not set back"; return 1; }
  ! zstd -q -dc "$PHASE_DIR/statements.log.zst" | grep -q 'SELECT old' || { echo "the kept log holds a line from before the pass"; return 1; }
  [ "$(zstd -q -dc "$PHASE_DIR/statements.log.zst" | wc -l)" = 14 ] || { echo "the kept log is not the pass's 14 lines"; return 1; }
  got=$(jq -c '[.text, .count, .total_ms, .parameters, .kind]' "$PHASE_DIR/statements.jsonl")
  want "$got" '["SELECT a FROM issues WHERE key = $1",2,4.0,"$1 = '"'"'PRJA-1'"'"'","execute"]' &&
    want "$got" '["SELECT b\n\tFROM refs\n\tWHERE to_key = $1",1,4.0,"$1 = '"'"'PRJA-3'"'"'","execute"]' &&
    want "$got" '["select 1",1,0.3,null,"statement"]' || return 1
  ! grep -qi '"begin"\|"commit"' "$PHASE_DIR/statements.jsonl" || { echo "a transaction command was kept as a text to plan"; return 1; }
  [ "$(grep -c 'alter system' "$ROOT/calls")" = 2 ] || { cat "$ROOT/calls"; echo "not one set and one reset"; return 1; }
}

case_plan_step() {
  local out st
  capture_env plan_step
  printf '%s\n' '{"text": "SELECT a FROM issues WHERE key = $1", "kind": "execute", "count": 2}' > "$PHASE_DIR/statements.jsonl"
  out=$( (statement_plans "$PHASE_DIR/statements.jsonl" "$PHASE_DIR/plans") 2>&1) || { echo "$out"; return 1; }
  want "$out" "SCAN-LIST forms: 4 relations from the generic plans of 1 texts ($PHASE_DIR/plans/scan-list.txt)" || return 1
  [ "$(grep -v '^#' "$PHASE_DIR/plans/scan-list.txt" | tr '\n' ' ')" = 'public.issues public.issues_pkey toast:public.issues toast-index:public.issues ' ] ||
    { cat "$PHASE_DIR/plans/scan-list.txt"; return 1; }
  printf '%s\n' 'public.refs' 'public.issues' > "$ROOT/head-scan-list.txt"
  out=$( (scan_list_union "$ROOT/scan-list.txt" "$PHASE_DIR/plans/scan-list.txt" "$ROOT/head-scan-list.txt") 2>&1) || { echo "$out"; return 1; }
  want "$out" "SCAN-LIST 5 relations, the union of 2 passes' plans" || return 1
  printf '%s\n' '{"text": "SELECT FAILPLAN"}' >> "$PHASE_DIR/statements.jsonl"
  out=$( (statement_plans "$PHASE_DIR/statements.jsonl" "$PHASE_DIR/plans2") 2>&1)
  st=$?
  [ "$st" = 1 ] && want "$out" "FAILED plan the forms pass's statement texts" || { echo "$out"; echo "a text that does not plan left the list as it was"; return 1; }
}

case_plan_shapes() {
  local out
  capture_env plan_shapes
  printf '%s\n' '{"text": "SELECT a FROM issues WHERE key = $1"}' '{"text": "SELECT FAILPLAN"}' > "$IN/base-statements.jsonl"
  out=$( (copy_plan_shapes "$IN/base-statements.jsonl" "$ROOT/plan-shapes.jsonl") 2>&1) || { echo "$out"; return 1; }
  want "$out" "PLAN-SHAPES-FAILED compare_carry.py plan-shapes on dispatch_seed" && want "$out" "(a figure; the run goes on)" || return 1
  [ "$(jq -c 'select(.error == null) | .shape' "$ROOT/plan-shapes.jsonl")" = '["0 Index Scan relation=public.issues scan_direction=Forward index_name=issues_pkey"]' ] ||
    { cat "$ROOT/plan-shapes.jsonl"; return 1; }
  sed -i '/FAILPLAN/d' "$IN/base-statements.jsonl"
  out=$( (copy_plan_shapes "$IN/base-statements.jsonl" "$ROOT/plan-shapes.jsonl") 2>&1) || { echo "$out"; return 1; }
  want "$out" "PLAN-SHAPES 1 texts of 1 planned on dispatch_seed (the restored copy)"
}

CASES=(statement_log plan_step plan_shapes)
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
