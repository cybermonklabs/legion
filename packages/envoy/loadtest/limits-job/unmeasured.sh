# unmeasured.sh (sourced by run.sh): the steps of the diagnostic L-U (README.txt, "The diagnostic L-U").
UNMEASURED_STEP_SECONDS=${UNMEASURED_STEP_SECONDS:-600}
UNMEASURED_SWEEP_SECONDS=${UNMEASURED_SWEEP_SECONDS:-7200}
UNMEASURED_READS=${UNMEASURED_READS:-5}
UNMEASURED_RETIRED=$(printf infra-7290-unmeasured-retired | sha256sum | cut -d' ' -f1)
# The process's own texts (unmeasured_sent): bound alike, pg_stat_statements keeps them as its statements.
UNMEASURED_OWED_SQL='select o.issue_key, (select pg_catalog.min(m.marked_at) from public.issue_backlink_issue_marks_of($1, o.issue_key) m), pg_catalog.clock_timestamp() from public.issue_backlink_issues_owed($1, $2) with ordinality o (issue_key, place) order by o.place'
UNMEASURED_UNTAKEN_SQL='select least((select m.at from public.issue_backlink_marks m order by m.at limit 1), q.oldest_at), (select pg_catalog.count(*) from public.issue_backlink_marks) + q.marks from public.issue_backlink_queue_oldest($1) q'
UNMEASURED_ISSUE_MARKS_SQL='select i.oldest_at, i.marks from public.issue_backlink_issue_marks_oldest($1) i'
UNMEASURED_SWEEPING="last_sweep_started_at > coalesce(last_sweep_ended_at, '-infinity')"
declare -gA UNMEASURED_OVER=() UNMEASURED_SWEPT=() UNMEASURED_TIMED=()

# uq SQL: q on dispatch untracked by pg_stat_statements, so no statement of the harness's is a step's.
uq() { q dispatch "set pg_stat_statements.track = 'none'; $1"; }
now_ms() { date +%s%3N; }
log_since() { tail -c "+$(($1 + 1))" "$UNMEASURED_LOG"; }
unmeasured_sweep() { uq "select coalesce($1, false) from public.issue_backlink_count_definitions where id = '$UNMEASURED_DEF'"; }

unmeasured_begin() {
  q postgres 'select pg_stat_statements_reset()' > /dev/null || verdict "unmeasured-$1" FAIL "reset pg_stat_statements"
  UNMEASURED_FROM=$(stat -c %s "$UNMEASURED_LOG") UNMEASURED_AT=$(uq 'select clock_timestamp()')
}
unmeasured_snapshot() { statements_snapshot "$PHASE_DIR/$1-t$UNMEASURED_TIMING-pg-stat-statements.json" "unmeasured-$1-t$UNMEASURED_TIMING"; }

unmeasured_lines() {
  local step=$1 snapshot=$PHASE_DIR/$1-t$UNMEASURED_TIMING-pg-stat-statements.json cancelled
  UNMEASURED_SWEPT[$step]=$([ "$(unmeasured_sweep "$UNMEASURED_SWEEPING or greatest(last_sweep_started_at, last_sweep_ended_at) >= '$4'")" = t ] && echo true || echo false)
  [ -s "$snapshot" ] || { verdict "unmeasured-$step" FAIL "no pg_stat_statements snapshot of timing $UNMEASURED_TIMING"; return; }
  cancelled=$( { log_since "$3" | grep backlink; cat "$PHASE_DIR/$step".*.out 2> /dev/null; } |
    grep -E 'SQLSTATE 57014|canceling statement due to statement timeout')
  python3 - "$snapshot" "$P" "$step" "timing=$UNMEASURED_TIMING wall_ms=$2" "sweep_running=${UNMEASURED_SWEPT[$step]}" \
    "${5:-issue_backlink|$COUNT_STATEMENT_RX}" "${6:-}" "$cancelled" <<'UNMEASURED_LINES'
import json, re, sys
path, prefix, step, timing, swept, include, exclude, cancelled = sys.argv[1:]
picked = []
for row in json.load(open(path))["statements"]:
    text = " ".join((row["query"] or "").split())
    if row["database_name"] == "dispatch" and re.search(include, text) and not (exclude and re.search(exclude, text)):
        picked.append((row, text))
picked.sort(key=lambda p: -p[0]["max_exec_time"])
print(f"{prefix}-UNMEASURED {step} {timing} statements={len(picked)} {swept}")
for row, text in picked:
    print(f"{prefix}-UNMEASURED-STATEMENT {step} max_ms={row['max_exec_time']:.3f} "
          f"mean_ms={row['mean_exec_time']:.3f} calls={row['calls']} {text[:120]}")
lines = cancelled.splitlines()
if lines:
    print(f"{prefix}-UNMEASURED-CANCELLED {step} n={len(lines)} {lines[0][:300]}")
sys.exit(3 if lines or any(row["max_exec_time"] > 15000 for row, _ in picked) else 0)
UNMEASURED_LINES
  case $? in
    0) UNMEASURED_OVER[$step]=false ;;
    3) UNMEASURED_OVER[$step]=true ;;
    *) verdict "unmeasured-$step" FAIL "summarize $snapshot" ;;
  esac
}

unmeasured_steps() {
  local step again=false started
  UNMEASURED_TIMING=1
  while :; do
    for step; do
      UNMEASURED_OVER[$step]=unknown UNMEASURED_SWEPT[$step]=unknown UNMEASURED_TIMED[$step]=$UNMEASURED_TIMING
      "unmeasured_${step#*-}"
      [ "${UNMEASURED_OVER[$step]}${UNMEASURED_SWEPT[$step]}" != truetrue ] || again=true
    done
    $again && [ "$UNMEASURED_TIMING" = 1 ] || break
    say "UNMEASURED-RETIME $*: over 15 s while the sweep ran; timed again once it has ended"
    started=$SECONDS
    until [ "$(unmeasured_sweep "$UNMEASURED_SWEEPING")" = f ]; do
      [ $((SECONDS - started)) -lt "$UNMEASURED_SWEEP_SECONDS" ] ||
        { verdict "unmeasured-$1" FAIL "the sweep ran past $UNMEASURED_SWEEP_SECONDS s: timed under it alone"; break 2; }
      sleep 10
    done
    UNMEASURED_TIMING=2
  done
  for step; do
    say "UNMEASURED-VERDICT $step over_15s=${UNMEASURED_OVER[$step]} timing=${UNMEASURED_TIMED[$step]} sweep_running=${UNMEASURED_SWEPT[$step]}"
  done
}

unmeasured_settle() {
  UNMEASURED_LOG=$1
  wait_backlink_fill "$1"
  [ "$BACKLINK_COUNT" = t ] || fail "L-U times the backlink count, and the head holds no issue_backlink_count_definitions"
  UNMEASURED_DEF=$FILL_DEFINITION
  say "UNMEASURED-SETTLED definition=$UNMEASURED_DEF fill_ended_at=$FILL_ENDED sweep_running=$(unmeasured_sweep "$UNMEASURED_SWEEPING")"
}

unmeasured_hold() {
  local keys=$PHASE_DIR/hold-keys.txt body code
  uq "select key from public.issues union select issue_key from public.issue_backlink_counts" > "$keys" || fail "list the issue keys to hold"
  while read -r body; do
    code=$(printf '%s' "$body" | api agent POST /api/v1/_test/backlink-hold -H 'Content-Type: application/json' --data-binary @- \
      -o "$PHASE_DIR/hold.answer" -w '%{http_code}')
    [ "$code" = 204 ] || fail "POST /api/v1/_test/backlink-hold answered $code: $(head -c 300 "$PHASE_DIR/hold.answer")"
  done < <(jq -R -s -c 'split("\n") | map(select(length > 0)) | _nwise(5000) | {issues: .}' "$keys")
  say "UNMEASURED-HELD $(wc -l < "$keys") issue keys held from counting"
}

# unmeasured_truncate: track = all, so the trigger's own insert has a row of its own.
unmeasured_truncate() {
  local step=0-truncate started ended
  unmeasured_begin "$step"
  started=$(now_ms)
  q dispatch "set pg_stat_statements.track = 'all'; begin; set local lock_timeout = '10s'; truncate public.refs; rollback" > "$PHASE_DIR/$step.psql.out" 2>&1 ||
    verdict "unmeasured-$step" FAIL "the truncate of refs: $(head -c 300 "$PHASE_DIR/$step.psql.out")"
  ended=$(now_ms)
  unmeasured_snapshot "$step"
  unmeasured_lines "$step" $((ended - started)) "$UNMEASURED_FROM" "$UNMEASURED_AT" '^truncate |^insert into public\.issue_backlink_marks .*tg_table_name'
}

unmeasured_mark() {
  local step=1-mark started status=0
  unmeasured_begin "$step"
  started=$(now_ms)
  env -i PATH="$PATH" DATABASE_URL="$(pg_url dispatch)" timeout "$UNMEASURED_STEP_SECONDS" "$BIN/dispatch-head" mark-backlink-counts \
    > "$PHASE_DIR/$step.command.out" 2>&1 || status=$?
  UNMEASURED_MARKED=$(now_ms) UNMEASURED_TAKE_FROM=$(stat -c %s "$UNMEASURED_LOG") UNMEASURED_TAKE_AT=$(uq 'select clock_timestamp()')
  unmeasured_snapshot "$step"
  unmeasured_lines "$step" $((UNMEASURED_MARKED - started)) "$UNMEASURED_FROM" "$UNMEASURED_AT" issue_backlink_mark_every_issue
  [ "$status" = 0 ] || verdict "unmeasured-$step" FAIL "mark-backlink-counts exit=$status: $(tail -n 1 "$PHASE_DIR/$step.command.out")"
}

unmeasured_take() {
  local step=2-take raw ended
  while raw=$(uq "select (select count(*) from public.issue_backlink_marks)
      + (select count(*) from public.issue_backlink_mark_queue where definition_id = '$UNMEASURED_DEF')") &&
    [ "$raw" != 0 ] && [ $(($(now_ms) - UNMEASURED_MARKED)) -lt $((UNMEASURED_STEP_SECONDS * 1000)) ]; do
    sleep 0.2
  done
  ended=$(now_ms)
  unmeasured_snapshot "$step"
  say "UNMEASURED-DEBT $step issue_marks=$(uq "select count(*) from public.issue_backlink_issue_marks where definition_id = '$UNMEASURED_DEF'")"
  unmeasured_lines "$step" $((ended - UNMEASURED_MARKED)) "$UNMEASURED_TAKE_FROM" "$UNMEASURED_TAKE_AT" '' issue_backlink_mark_every_issue
  [ "$raw" = 0 ] || verdict "unmeasured-$step" FAIL "${raw:-unread} raw marks untaken $UNMEASURED_STEP_SECONDS s after the command"
}

unmeasured_sent() {
  [ "$(git -C "$SRC" show "$HEAD:packages/envoy/internal/dispatch/refs/$1" | tr -s '[:space:]' ' ' | grep -cF -- "$2")" != 0 ]
}

unmeasured_owed() {
  local step=3-owed sql=$PHASE_DIR/3-owed.sql age started='' ended='' report
  unmeasured_begin "$step"
  age=$(git -C "$SRC" show "$HEAD:packages/envoy/internal/dispatch/refs/backlink_queue_age.sql" | sed -e '/^--/d' -e 's/;[[:space:]]*$//')
  if [ -n "$age" ] && unmeasured_sent backlink_worker.go "$UNMEASURED_OWED_SQL" && unmeasured_sent backlink_report.go "$UNMEASURED_UNTAKEN_SQL" &&
    unmeasured_sent backlink_report.go "$UNMEASURED_ISSUE_MARKS_SQL"; then
    for _ in $(seq "$UNMEASURED_READS"); do
      printf '%s \\bind %s 500 \\g\n' "$UNMEASURED_OWED_SQL" "'$UNMEASURED_DEF'"
      printf 'begin isolation level repeatable read;\nselect clock_timestamp() as at \\gset\n'
      printf '%s \\bind %s \\g\n' "$UNMEASURED_UNTAKEN_SQL" "'$UNMEASURED_DEF'" "$UNMEASURED_ISSUE_MARKS_SQL" "'$UNMEASURED_DEF'"
      printf "%s \\\\bind %s :'at' \\\\g\nrollback;\n" "$age" "'$UNMEASURED_DEF'"
    done > "$sql"
    started=$(now_ms)
    qf dispatch "$sql" > /dev/null 2> "$PHASE_DIR/$step.reads.out" ||
      verdict "unmeasured-$step" FAIL "the reads: $(head -c 300 "$PHASE_DIR/$step.reads.out")"
    ended=$(now_ms)
  else
    verdict "unmeasured-$step" FAIL "the head's owed list or report reads are not this step's: its lines are the process's own"
  fi
  started=${started:-$(now_ms)}
  until report=$(log_since "$UNMEASURED_FROM" | grep 'msg="dispatch: backlink count queue"') || [ $(($(now_ms) - started)) -ge 120000 ]; do
    sleep 1
  done
  unmeasured_snapshot "$step"
  say "UNMEASURED-DEBT $step $(grep -oE 'issue_marks=[0-9]+ marks_untaken=[0-9]+' <<< "${report##*$'\n'}" || echo 'no report of the process')"
  unmeasured_lines "$step" $((${ended:-$started} - started)) "$UNMEASURED_FROM" "$UNMEASURED_AT"
}

unmeasured_retire() {
  local step=4-retire id=$UNMEASURED_RETIRED def=$UNMEASURED_DEF copied started ended left=''
  unmeasured_begin "$step"
  copied=$(uq "begin; set local statement_timeout = 0;
    insert into public.issue_backlink_count_definitions (id, build_hash, catalog_fingerprint, catalog_rows, inputs, registered_at, seen_at)
      select '$id', build_hash, catalog_fingerprint, catalog_rows, inputs, registered_at, now() - interval '8 days'
      from public.issue_backlink_count_definitions where id = '$def';
    insert into public.issue_backlink_counts (issue_key, definition_id, part, count, counted_at, first_counted_at, generation)
      select issue_key, '$id', part, count, counted_at, first_counted_at, generation from public.issue_backlink_counts where definition_id = '$def';
    insert into public.issue_backlink_issue_marks (definition_id, issue_key, mark_id, at)
      select '$id', issue_key, mark_id, at from public.issue_backlink_issue_marks where definition_id = '$def';
    commit;
    select (select count(*) from public.issue_backlink_counts where definition_id = '$id') || ' counts '
      || (select count(*) from public.issue_backlink_issue_marks where definition_id = '$id') || ' issue marks'" 2> "$PHASE_DIR/$step.setup.out")
  started=$(now_ms)
  if [ -n "$copied" ]; then
    say "UNMEASURED-DEBT $step definition $id, unseen for 8 days, holds $copied"
    uq "select pg_notify('dispatch_issue_backlink_marks', '')" > /dev/null
    while left=$(uq "select count(*) from public.issue_backlink_count_definitions where id = '$id'") && [ "$left" != 0 ] &&
      [ $(($(now_ms) - started)) -lt $((UNMEASURED_STEP_SECONDS * 1000)) ]; do
      sleep 0.2
    done
  fi
  ended=$(now_ms)
  unmeasured_snapshot "$step"
  unmeasured_lines "$step" $((ended - started)) "$UNMEASURED_FROM" "$UNMEASURED_AT"
  [ "$left" = 0 ] || verdict "unmeasured-$step" FAIL "definition $id was not retired: ${copied:-not written: $(head -c 300 "$PHASE_DIR/$step.setup.out")}"
}

unmeasured_relay() {
  local step=5-relay issues=$PHASE_DIR/5-relay.issues ready=$PHASE_DIR/5-relay.ready stop=$PHASE_DIR/5-relay.stop follower
  local started ended pid calls=0 rx='from public\.issue_backlink_counts where issue_key = any'
  rm -f "$ready" "$stop"
  uq 'select key from public.issues' > "$issues" || fail "list the issues the relay follows"
  python3 "$here/relay_follow.py" "ws://${DISPATCH_URL#http://}/ws/live" "$LOADTEST_ROOT/agent.headers" "$issues" "$ready" "$stop" \
    > "$PHASE_DIR/$step.follow.out" 2>&1 &
  follower=$! started=$SECONDS
  while [ ! -s "$ready" ] && kill -0 "$follower" 2> /dev/null && [ $((SECONDS - started)) -lt "$UNMEASURED_STEP_SECONDS" ]; do
    sleep 1
  done
  if [ ! -s "$ready" ]; then
    kill "$follower" 2> /dev/null
    wait "$follower"
    verdict "unmeasured-$step" FAIL "no answer to each subscription within $UNMEASURED_STEP_SECONDS s: $(tail -n 3 "$PHASE_DIR/$step.follow.out" | tr '\n' ' ')"
    return
  fi
  say "UNMEASURED-FOLLOWING $step $(cat "$ready")"
  unmeasured_begin "$step"
  pid=$(uq "select pid from pg_stat_activity where datname = 'dispatch' and application_name like 'dispatch-backlink-relay %'")
  started=$(now_ms)
  if [[ $pid =~ ^[0-9]+$ ]] && [ "$(uq "select pg_terminate_backend($pid)")" = t ]; then
    while calls=$(q postgres "select coalesce(sum(s.calls), 0) from pg_stat_statements s join pg_database d on d.oid = s.dbid
        where d.datname = 'dispatch' and regexp_replace(s.query, '\s+', ' ', 'g') ~ '$rx'") &&
      [ "$calls" = 0 ] && [ $(($(now_ms) - started)) -lt $((UNMEASURED_STEP_SECONDS * 1000)) ]; do
      sleep 0.2
    done
  fi
  ended=$(now_ms)
  unmeasured_snapshot "$step"
  touch "$stop"
  wait "$follower"
  say "UNMEASURED-FOLLOWING $step relay redials=$(log_since "$UNMEASURED_FROM" | grep -c 'Postgres listener has no connection; redialing') $(tail -n 1 "$PHASE_DIR/$step.follow.out")"
  unmeasured_lines "$step" $((ended - started)) "$UNMEASURED_FROM" "$UNMEASURED_AT" "$rx"
  [ "$calls" != 0 ] || verdict "unmeasured-$step" FAIL "the relay read no generations after its LISTEN connection ended (backend '${pid:-none}')"
}
