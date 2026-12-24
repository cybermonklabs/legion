# unmeasured.sh (sourced by run.sh): the steps of the diagnostic part L-U, not a reading (README.txt,
# "The diagnostic L-U"). Each step runs from a pg_stat_statements reset to a snapshot.
UNMEASURED_IDLE_SECONDS=${UNMEASURED_IDLE_SECONDS:-7200}
UNMEASURED_STEP_SECONDS=${UNMEASURED_STEP_SECONDS:-600}
UNMEASURED_RELAY_ISSUES=${UNMEASURED_RELAY_ISSUES:-5000}
UNMEASURED_READS=${UNMEASURED_READS:-5}
UNMEASURED_MARK_RX='issue_backlink_mark_every_issue|^truncate '
UNMEASURED_RETIRED=$(printf infra-7290-unmeasured-retired | sha256sum | cut -d' ' -f1)
# The process's own texts (unmeasured_sent): bound alike, pg_stat_statements keeps them as its statements.
UNMEASURED_OWED_SQL='select o.issue_key, (select pg_catalog.min(m.marked_at) from public.issue_backlink_issue_marks_of($1, o.issue_key) m), pg_catalog.clock_timestamp() from public.issue_backlink_issues_owed($1, $2) with ordinality o (issue_key, place) order by o.place'
UNMEASURED_UNTAKEN_SQL='select least((select m.at from public.issue_backlink_marks m order by m.at limit 1), q.oldest_at), (select pg_catalog.count(*) from public.issue_backlink_marks) + q.marks from public.issue_backlink_queue_oldest($1) q'
UNMEASURED_ISSUE_MARKS_SQL='select i.oldest_at, i.marks from public.issue_backlink_issue_marks_oldest($1) i'

# uq SQL: q on dispatch untracked by pg_stat_statements, so no statement of the harness's is a step's.
uq() { q dispatch "set pg_stat_statements.track = 'none'; $1"; }
now_ms() { date +%s%3N; }
log_since() { tail -c "+$(($1 + 1))" "$UNMEASURED_LOG"; }

unmeasured_begin() {
  q postgres 'select pg_stat_statements_reset()' > /dev/null || verdict "unmeasured-$1" FAIL "reset pg_stat_statements"
  UNMEASURED_FROM=$(stat -c %s "$UNMEASURED_LOG")
}

# unmeasured_lines STEP WALL_MS FROM [INCLUDE [EXCLUDE]]: from the step's snapshot (every count statement
# where INCLUDE is empty) and the lines naming a cancelled statement after byte FROM of the log.
unmeasured_lines() {
  local step=$1 snapshot=$PHASE_DIR/$1-pg-stat-statements.json cancelled
  [ -s "$snapshot" ] || { verdict "unmeasured-$step" FAIL "no pg_stat_statements snapshot of the step"; return; }
  cancelled=$( { log_since "$3" | grep backlink; cat "$PHASE_DIR/$step".*.out 2> /dev/null; } |
    grep -E 'SQLSTATE 57014|canceling statement due to statement timeout')
  python3 - "$snapshot" "$P" "$step" "$2" "${4:-issue_backlink|$COUNT_STATEMENT_RX}" "${5:-}" "$cancelled" <<'UNMEASURED_LINES'
import json, re, sys
path, prefix, step, wall, include, exclude, cancelled = sys.argv[1:]
picked = []
for row in json.load(open(path))["statements"]:
    text = " ".join((row["query"] or "").split())
    if row["database_name"] == "dispatch" and re.search(include, text) and not (exclude and re.search(exclude, text)):
        picked.append((row, text))
picked.sort(key=lambda p: -p[0]["max_exec_time"])
print(f"{prefix}-UNMEASURED {step} wall_ms={wall} statements={len(picked)}")
for row, text in picked:
    print(f"{prefix}-UNMEASURED-STATEMENT {step} max_ms={row['max_exec_time']:.3f} "
          f"mean_ms={row['mean_exec_time']:.3f} calls={row['calls']} {text[:120]}")
lines = cancelled.splitlines()
if lines:
    print(f"{prefix}-UNMEASURED-CANCELLED {step} n={len(lines)} {lines[0][:300]}")
over = bool(lines) or any(row["max_exec_time"] > 15000 for row, _ in picked)
print(f"{prefix}-UNMEASURED-VERDICT {step} over_15s={str(over).lower()}")
UNMEASURED_LINES
}

unmeasured_settle() {
  local started=$SECONDS row
  UNMEASURED_LOG=$1
  wait_backlink_fill "$1"
  [ "$BACKLINK_COUNT" = t ] || fail "L-U times the backlink count, and the head holds no issue_backlink_count_definitions"
  UNMEASURED_DEF=$FILL_DEFINITION
  while :; do
    row=$(uq "select coalesce(d.first_sweep_ended_at::text, '') || '|' || ((select count(*) from public.issue_backlink_marks)
      + (select count(*) from public.issue_backlink_mark_queue q where q.definition_id = d.id)
      + (select count(*) from public.issue_backlink_issue_marks i where i.definition_id = d.id))
      from public.issue_backlink_count_definitions d where d.id = '$UNMEASURED_DEF'") || fail "read the sweep and debt of definition $UNMEASURED_DEF"
    [[ $row != ?*'|0' ]] || break
    [ $((SECONDS - started)) -lt "$UNMEASURED_IDLE_SECONDS" ] ||
      fail "definition $UNMEASURED_DEF was not idle within $UNMEASURED_IDLE_SECONDS s: first_sweep_ended_at|owed=$row"
    sleep 10
  done
  say "UNMEASURED-SETTLED definition=$UNMEASURED_DEF fill_ended_at=$FILL_ENDED first_sweep_ended_at=${row%|*} owed=0 after $((SECONDS - started)) s"
}

# unmeasured_hold: a held issue keeps its marks and the take still runs, so the debt stays whole
# through the steps and no count runs beside them.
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

unmeasured_mark() {
  local step=1-mark started status=0
  unmeasured_begin "$step"
  q dispatch "begin; set local lock_timeout = '10s'; truncate public.refs; rollback" > "$PHASE_DIR/$step.truncate.out" 2>&1 ||
    verdict "unmeasured-$step" FAIL "the truncate of refs: $(head -c 300 "$PHASE_DIR/$step.truncate.out")"
  started=$(now_ms)
  env -i PATH="$PATH" DATABASE_URL="$(pg_url dispatch)" timeout "$UNMEASURED_STEP_SECONDS" "$BIN/dispatch-head" mark-backlink-counts \
    > "$PHASE_DIR/$step.command.out" 2>&1 || status=$?
  UNMEASURED_MARKED=$(now_ms) UNMEASURED_TAKE_FROM=$(stat -c %s "$UNMEASURED_LOG")
  statements_snapshot "$PHASE_DIR/$step-pg-stat-statements.json" "unmeasured-$step"
  unmeasured_lines "$step" $((UNMEASURED_MARKED - started)) "$UNMEASURED_FROM" "$UNMEASURED_MARK_RX"
  [ "$status" = 0 ] || verdict "unmeasured-$step" FAIL "mark-backlink-counts exit=$status: $(tail -n 1 "$PHASE_DIR/$step.command.out")"
}

# unmeasured_take: in step 1's reset, so step 1's statements are left out of its lines.
unmeasured_take() {
  local step=2-take raw ended
  while raw=$(uq "select (select count(*) from public.issue_backlink_marks)
      + (select count(*) from public.issue_backlink_mark_queue where definition_id = '$UNMEASURED_DEF')") &&
    [ "$raw" != 0 ] && [ $(($(now_ms) - UNMEASURED_MARKED)) -lt $((UNMEASURED_STEP_SECONDS * 1000)) ]; do
    sleep 0.2
  done
  ended=$(now_ms)
  statements_snapshot "$PHASE_DIR/$step-pg-stat-statements.json" "unmeasured-$step"
  say "UNMEASURED-DEBT $step issue_marks=$(uq "select count(*) from public.issue_backlink_issue_marks where definition_id = '$UNMEASURED_DEF'")"
  unmeasured_lines "$step" $((ended - UNMEASURED_MARKED)) "$UNMEASURED_TAKE_FROM" '' "$UNMEASURED_MARK_RX"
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
    verdict "unmeasured-$step" FAIL "the head no longer sends the owed list or the report's reads as this step does; its lines are the process's own"
  fi
  # The process's own report, each minute.
  started=${started:-$(now_ms)}
  until report=$(log_since "$UNMEASURED_FROM" | grep 'msg="dispatch: backlink count queue"') || [ $(($(now_ms) - started)) -ge 120000 ]; do
    sleep 1
  done
  statements_snapshot "$PHASE_DIR/$step-pg-stat-statements.json" "unmeasured-$step"
  say "UNMEASURED-DEBT $step $(grep -oE 'issue_marks=[0-9]+ marks_untaken=[0-9]+' <<< "${report##*$'\n'}" || echo 'no report of the process')"
  unmeasured_lines "$step" $((${ended:-$started} - started)) "$UNMEASURED_FROM"
}

# unmeasured_retire: one transaction writes the retired definition, so the pass that retires it
# deletes all its rows; a notice on the marks channel wakes the mark loop for that pass.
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
  statements_snapshot "$PHASE_DIR/$step-pg-stat-statements.json" "unmeasured-$step"
  unmeasured_lines "$step" $((ended - started)) "$UNMEASURED_FROM"
  [ "$left" = 0 ] || verdict "unmeasured-$step" FAIL "definition $id was not retired: ${copied:-not written: $(head -c 300 "$PHASE_DIR/$step.setup.out")}"
}

# unmeasured_relay: the step lasts from the end of the relay's LISTEN connection until the
# generations read of its next one has run.
unmeasured_relay() {
  local step=5-relay issues=$PHASE_DIR/5-relay.issues ready=$PHASE_DIR/5-relay.ready stop=$PHASE_DIR/5-relay.stop follower
  local started ended pid calls=0 rx='from public\.issue_backlink_counts where issue_key = any'
  uq "select issue_key from public.issue_backlink_counts where definition_id = '$UNMEASURED_DEF' and part = ''
    order by count desc, issue_key limit $UNMEASURED_RELAY_ISSUES" > "$issues" || fail "list the issues the relay follows"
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
  statements_snapshot "$PHASE_DIR/$step-pg-stat-statements.json" "unmeasured-$step"
  touch "$stop"
  wait "$follower"
  say "UNMEASURED-FOLLOWING $step relay redials=$(log_since "$UNMEASURED_FROM" | grep -c 'Postgres listener has no connection; redialing') $(tail -n 1 "$PHASE_DIR/$step.follow.out")"
  unmeasured_lines "$step" $((ended - started)) "$UNMEASURED_FROM" "$rx"
  [ "$calls" != 0 ] || verdict "unmeasured-$step" FAIL "the relay read no generations after its LISTEN connection ended (backend '${pid:-none}')"
}
