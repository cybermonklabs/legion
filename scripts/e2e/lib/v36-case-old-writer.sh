# shellcheck shell=bash disable=SC2154 # work, evidence, case_dir, case_work, old_ref, repair_ref, health_seconds, d_exit, started_at, pg_bin, pg_sock, pg_port and the helpers named on the page are the driver's

ow_frozen=''
ow_role=v36_old_writer
# The predecessor runs under its own login role, so a login event trigger can refuse only the new session its
# hold check dials under the hold's application_name (6ca8f1c4 store/project_lock.go:270-275): the check then
# logs that it could not take the hold again and tries again (store/project_lock.go:156-164,
# daemon/project_lock.go:133-136) instead of finding the repair's hold and exiting (daemon/project_lock.go:119-123),
# while the write the 5 s bound cut short dials a new pool session, which the trigger lets through.
ow_dsn_of() { printf 'postgres://%s@/%s?host=%s&port=%s&sslmode=disable' "$ow_role" "$1" "$pg_sock" "$pg_port"; }

ow_read() { PGOPTIONS='-c lock_timeout=5000' sql "$@"; }

ow_write_at_fence() {
  ow_read "$1" "select coalesce(jsonb_agg(jsonb_build_object('pid', k.pid, 'xactStart', a.xact_start, 'query', left(a.query, 200)) order by k.pid), '[]'::jsonb)
    from pg_locks k join pg_stat_activity a on a.pid = k.pid
    where k.locktype = 'advisory' and k.granted and k.mode = 'ShareLock' and k.objsubid = 2 and k.classid = 1208002
      and k.objid = (hashtext('$(sql_text "$2")')::bigint & 4294967295)::oid
      and k.database = (select oid from pg_database where datname = current_database())
      and exists (select 1 from pg_locks w where w.pid = k.pid and not w.granted and w.locktype = 'relation'
        and w.relation = 'public.claims'::regclass)"
}
ow_write_held() { [ "$(ow_write_at_fence "$1" "$2" | jq length)" -gt 0 ]; }

ow_hold_backends() {
  ow_read "$1" "select coalesce(jsonb_agg(l.pid order by l.pid), '[]'::jsonb) from pg_locks l
    where l.locktype = 'advisory' and l.granted and l.objsubid = 1
      and l.database = (select oid from pg_database where datname = current_database())
      and ((l.classid::bigint << 32) | l.objid::bigint) = hashtextextended('legion.daemon:' || '$(sql_text "$2")', 0)"
}
ow_hold_free() { [ "$(ow_hold_backends "$1" "$2")" = '[]' ]; }

ow_barrier_holds() {
  [ "$(ow_read "$1" "select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
    where a.application_name = 'v36-barrier' and l.granted and l.locktype = 'relation'
      and l.relation = 'public.claims'::regclass and l.mode = 'ExclusiveLock'")" -gt 0 ]
}
ow_barrier_gone() {
  [ "$(ow_read "$1" "select count(*) from pg_stat_activity where application_name = 'v36-barrier' and datname = current_database()")" = 0 ]
}

ow_lock_waits() {
  ow_read "$1" "select coalesce(jsonb_agg(jsonb_build_object('pid', w.pid, 'xactStart', a.xact_start, 'relation', w.relation::regclass::text,
      'mode', w.mode) order by a.xact_start), '[]'::jsonb)
    from pg_locks w join pg_stat_activity a on a.pid = w.pid
    where not w.granted and w.locktype = 'relation' and w.pid <> pg_backend_pid()
      and a.usename <> '$ow_role' and a.application_name <> 'v36-barrier'
      and w.relation in ('public.leader'::regclass, 'public.claims'::regclass)"
}

ow_capture_read() {
  local db=$1 token=$2 present cutover='null' holds='null' claim='null'
  present=$(ow_read "$db" "select to_regclass('public.upgrade_cutover') is not null") || present=''
  case $present in
    t) cutover=$(ow_read "$db" "select coalesce(jsonb_agg(jsonb_build_object('state', j->'state', 'capture', j->'capture')), '[]'::jsonb)
         from (select to_jsonb(u) as j from upgrade_cutover u) s where j->>'state' <> 'reversed'") || cutover=null ;;
    f) cutover='[]' ;;
  esac
  present=$(ow_read "$db" "select to_regclass('public.claim_holds') is not null") || present=''
  case $present in
    t) holds=$(ow_read "$db" "select coalesce(jsonb_agg(jsonb_build_object('class', j->'class', 'consumed', j->'consumed_at' <> 'null'::jsonb)), '[]'::jsonb)
         from (select to_jsonb(h) as j from claim_holds h) s where j->>'token' = '$(sql_text "$token")'") || holds=null ;;
    f) holds='[]' ;;
  esac
  claim=$(PGOPTIONS='-c lock_timeout=5000' claim_row "$db" "$token") || claim=null
  jq -cn --argjson cutover "$cutover" --argjson holds "$holds" --argjson claim "$claim" '{cutover: $cutover, holds: $holds, claim: $claim}'
}

judge_ow_captured() {
  jq -n --argjson r "$1" '
    if $r == null or ($r.cutover | type) != "array" or ($r.holds | type) != "array" or $r.claim == null then null
    else ($r.cutover | length) == 1 and $r.cutover[0].state == "converted"
      and any($r.holds[]; .class == "operator" and .consumed == false) and $r.claim.locator == null end'
}

judge_ow_control() {
  case $(judge_ow_captured "$1") in
    false) printf 'true\n' ;;
    true) printf 'false\n' ;;
    *) printf 'null\n' ;;
  esac
}

judge_ow_fence() {
  jq -n --argjson o "$1" '
    if $o == null or ($o.writeAtFence | length) == 0 then null
    elif $o.servedWhileHeld == true or $o.exitedWhileHeld == true then false
    elif ([$o.attempts[] | select(.relation == "leader" and .mode == "AccessExclusiveLock")] | length) >= 2 then true
    elif any($o.attempts[]; .relation == "leader") then null
    elif any($o.attempts[]; .relation == "claims") then false
    else null end'
}

judge_ow_late_captured() {
  jq -n --argjson w "$1" --argjson captured "$2" '
    if $w == null or $w.exit != 0 or ($w.said | test("suspended") | not) then null
    else $captured end'
}

# The old write fails on a schema the conversion changed under it: a column or relation it writes is gone.
# That shows a conversion that did not wait for the open old write; an epoch refusal or a commit is not that.
judge_ow_write_kept() {
  jq -n --argjson w "$1" '
    if $w == null then null
    elif ($w.said | test("ERROR: (column|relation) \"[^\"]*\"( of relation \"[^\"]*\")? does not exist|SQLSTATE 42703|SQLSTATE 42P01")) then false
    elif $w.exit == 0 and ($w.said | test("suspended")) then true
    else null end'
}

ow_log_excerpt() {
  local name=$1 file
  file=$evidence/logs/$name.log
  [ -f "$file" ] || { note "old-writer log $name: no file $file"; return 0; }
  { grep -E -i 'hold|depos|lost|exit|stopp|suspend|signal|error|shut' "$file" || true; } | tail -n 30 | cut -c1-400 | while IFS= read -r line; do
    note "old-writer log $name: $line"
  done
  { grep -E 'EOF|terminat|open transaction|could not receive' "$evidence/logs/postgres.log" 2>/dev/null || true; } | tail -n 12 | cut -c1-300 | while IFS= read -r line; do
    note "old-writer log postgres: $line"
  done
}

ow_seen() {
  ow_lock_waits "$1" | jq -c '.[]' >>"$2"
  jq -sc 'unique_by([.pid, .xactStart, .relation, .mode])' "$2"
}

ow_await_repair() {
  local name=$1 db=$2 seen=$3 began=$SECONDS pid attempts='[]' served=false exited=false
  pid=$(daemon_pid "$name")
  : >"$seen"
  while ((SECONDS - began < 300)); do
    attempts=$(ow_seen "$db" "$seen") || attempts='[]'
    if healthz "$name" >/dev/null; then served=true; break; fi
    if ! alive "$pid"; then exited=true; break; fi
    [ "$(jq '[.[] | select(.relation == "leader" and .mode == "AccessExclusiveLock")] | length' <<<"$attempts")" -lt 2 ] || break
    sleep 1
  done
  jq -cn --argjson attempts "$attempts" --argjson served "$served" --argjson exited "$exited" --argjson seconds $((SECONDS - began)) \
    '{attempts: $attempts, servedWhileHeld: $served, exitedWhileHeld: $exited, watchedSeconds: $seconds}'
}

case_old_writer() {
  local obin rbin db old repair again impl project old_pid holds fence watch held_read final_read late status said
  local barrier suspend barrier_pid suspend_pid serving_name verdict
  require_build "$old_ref" old
  obin=$built_dir
  require_build "$repair_ref" repair
  rbin=$built_dir
  command_log=$case_dir/old-writer.commands
  : >"$command_log"
  trap 'kill -CONT "$ow_frozen" 2>/dev/null || true; stop_case_daemons' EXIT
  db=$(next_db old_writer)
  create_db "$db"
  old=$(next_name ow_old)
  psql_run -d postgres -c "do \$\$ begin if not exists (select 1 from pg_roles where rolname = '$ow_role') then create role $ow_role superuser login; end if; end \$\$" -c "alter role $ow_role login" >/dev/null ||
    fail "could not create the login role $ow_role"
  local saved_dsn_of
  saved_dsn_of=$(declare -f dsn_of)
  dsn_of() { ow_dsn_of "$@"; }
  daemon_start "$old" "$obin" "$db" PROOF
  eval "$saved_dsn_of"
  driven "the predecessor connects as its own login role $ow_role"
  daemon_await_health "$old" "$health_seconds" || fail "the old daemon did not serve /healthz; see $evidence/logs/$old.log"
  spawn_claim "$old" PROOF-1 architect
  await_live "$old" "$(token_of PROOF PROOF-1 architect)"
  spawn_claim "$old" PROOF-1 implementer
  impl=$(token_of PROOF PROOF-1 implementer)
  await_live "$old" "$impl"
  project=$(sql "$db" "select string_agg(project, ',') from leader")
  [ -n "$project" ] && [[ $project != *,* ]] || fail "the old daemon's store holds leader rows for '$project', not one project"
  barrier=$(next_name ow_barrier)
  start_process "$barrier" "$pg_bin/psql" -X -q -At -h "$pg_sock" -p "$pg_port" -U fixture -d "$db" \
    -c "set application_name = 'v36-barrier'" -c "set client_connection_check_interval = '1s'" -c "begin" \
    -c "lock table claims in exclusive mode" -c "select pg_sleep(86400)"
  barrier_pid=$(daemon_pid "$barrier")
  printf '%s %s %s -\n' "$barrier_pid" "${started_at[$barrier_pid]:-gone}" "$barrier" >>"$work/procs"
  poll 60 ow_barrier_holds "$db" || fail "the driver's barrier connection did not take claims in exclusive mode"
  driven "barrier: a driver connection holds lock table claims in exclusive mode, which lets reads through and holds each write of claims; it writes no row"
  suspend=$(next_name ow_suspend)
  start_process "$suspend" cli "$old" claims suspend --claim "$impl"
  suspend_pid=$(daemon_pid "$suspend")
  if ! poll 60 ow_write_held "$db" "$project"; then
    check held-at-fence null "no backend held $project's leader key shared while it waited on claims within 60 s of legion claims suspend --claim $impl, so no old gated write reached the fence"
    return 0
  fi
  fence=$(ow_write_at_fence "$db" "$project")
  driven "the old daemon's legion claims suspend --claim $impl holds the leader key of $project shared and waits on claims: $fence"
  old_pid=$(daemon_pid "$old")
  holds=$(ow_hold_backends "$db" "$project")
  local hold_names
  hold_names=$(ow_read "$db" "select coalesce(jsonb_agg(application_name order by pid), '[]'::jsonb) from pg_stat_activity
    where pid = any (array(select jsonb_array_elements_text('$(sql_text "$holds")'::jsonb)::int))")
  [ "$(jq length <<<"$hold_names")" -gt 0 ] || fail "no application_name was read for $project's hold session(s) $holds"
  kill -STOP "$old_pid"
  ow_frozen=$old_pid
  driven "SIGSTOP to the old daemon (pid $old_pid): its open write keeps its locks, and the write's 5 s bound does not run out while it waits"
  sql "$db" "create or replace function v36_hold_refused() returns event_trigger language plpgsql as \$f\$ begin
      if session_user = '$ow_role' and current_setting('application_name') = any (array(select jsonb_array_elements_text('$(sql_text "$hold_names")'::jsonb))) then
        raise exception 'v36-forward-repair: the predecessor''s hold session may not log in again';
      end if;
    end \$f\$" >/dev/null
  sql "$db" "create event trigger v36_hold_refused on login execute function v36_hold_refused()" >/dev/null
  driven "a login event trigger refuses $ow_role's sessions named $hold_names, which its hold check dials, so that check cannot take the hold again and does not exit on the repair's hold; the write's pool sessions log in"
  for pid in $(jq -r '.[]' <<<"$holds"); do sql "$db" "select pg_terminate_backend($pid)" >/dev/null; done
  driven "pg_terminate_backend of the old daemon's hold session(s) $holds: the hold's connection is lost"
  poll 30 ow_hold_free "$db" "$project" || fail "$project's daemon hold was still held 30 s after its session ended"
  repair=$(next_name ow_repair)
  daemon_start "$repair" "$rbin" "$db" PROOF
  watch=$(ow_await_repair "$repair" "$db" "$case_work/exclusive-waits.jsonl")
  held_read=$(ow_capture_read "$db" "$impl")
  observe at_fence "$(jq -cn --argjson f "$fence" --argjson w "$watch" --argjson r "$held_read" '{writeAtFence: $f, watch: $w, read: $r}')"
  check held-at-fence "$(judge_ow_fence "$(jq -cn --argjson f "$fence" --argjson w "$watch" '$w + {writeAtFence: $f}')")" \
    "the old daemon's write held $project's leader key shared at the fence (pid $(jq -r 'map(.pid) | join(", ")' <<<"$fence")); in $(jq -r .watchedSeconds <<<"$watch") s the repair binary's boot waited on leader or claims in $(jq -r '.attempts | length' <<<"$watch") distinct wait(s): $(jq -r '[.attempts[] | "pid \(.pid) on \(.relation) in \(.mode) from \(.xactStart)"] | join("; ")' <<<"$watch"); it served /healthz while the write was open: $(jq -r .servedWhileHeld <<<"$watch"); it exited while the write was open: $(jq -r .exitedWhileHeld <<<"$watch")"
  check control-not-captured "$(judge_ow_control "$held_read")" \
    "with the barrier still held the store reads $(jq -c '{cutover, holds, claim: (.claim | if . == null then null else {state, locator} end)}' <<<"$held_read"); a capture now would be a conversion committed past an open old write"
  stop_pid "$barrier_pid"
  poll 30 ow_barrier_gone "$db" || fail "the barrier connection was still open 30 s after its psql ended"
  note "old-writer: the barrier ended at $(date -u +%H:%M:%S.%NZ)"
  kill -CONT "$old_pid"
  ow_frozen=''
  driven "the barrier connection ended and rolled back, writing nothing; SIGCONT to the old daemon (pid $old_pid)"
  status=0
  wait "$suspend_pid" || status=$?
  said=$(tr '\n' ' ' <"$evidence/logs/$suspend.log" | cut -c1-600)
  driven "legion claims suspend --claim $impl (old daemon) -> exit $status: $said"
  ow_log_excerpt "$old"
  local late_alive=false
  if alive "$old_pid"; then late_alive=true; fi
  note "old-writer: the old daemon (pid $old_pid) is alive after its write answered: $late_alive"
  driven "the old daemon (pid $old_pid) is alive after its write answered: $late_alive"
  late=$(jq -cn --argjson exit "$status" --arg said "$said" '{exit: $exit, said: $said}')
  serving_name=$repair
  if [ "$(jq -r .exitedWhileHeld <<<"$watch")" = true ]; then
    daemon_stop "$repair"
    again=$(next_name ow_repair_again)
    daemon_start "$again" "$rbin" "$db" PROOF
    driven "the first boot of the repair binary exited (${d_exit[$repair]:-unknown}) while the write was open; a second boot of it starts on the same store"
    serving_name=$again
  fi
  if daemon_await_health "$serving_name" "$health_seconds"; then
    check repair-serves true "the repair binary served /healthz after the old write ended: $(healthz "$serving_name")"
  else
    check repair-serves false "the repair binary did not serve /healthz after the old write ended (exit ${d_exit[$serving_name]:-none within $health_seconds s}); see $evidence/logs/$serving_name.log"
  fi
  final_read=$(ow_capture_read "$db" "$impl")
  observe after_conversion "$(jq -cn --argjson r "$final_read" --argjson late "$late" '{read: $r, lateWrite: $late}')"
  verdict=$(judge_ow_late_captured "$late" "$(judge_ow_captured "$final_read")")
  check captured "$verdict" \
    "the old daemon answered legion claims suspend --claim $impl with exit $status after the barrier ended ($(cut -c1-200 <<<"$said")); after the conversion the store reads $(jq -c '{cutover: (.cutover | if type == "array" then map(.state) else . end), holds, claim: (.claim | if . == null then null else {state, locator, generation} end)}' <<<"$final_read"); the late operator suspension must stand as an unconsumed operator hold of a converted store (design line 324)"
  check write-not-broken "$(judge_ow_write_kept "$late")" \
    "the old daemon's write after the barrier: exit $status ($(cut -c1-400 <<<"$said")); a write that fails because a column or relation it writes is gone ran on a schema the conversion changed while the write was open, which the fence must prevent (design line 324: the conversion retries and captures it, or the write fails on the changed epoch)"
}
