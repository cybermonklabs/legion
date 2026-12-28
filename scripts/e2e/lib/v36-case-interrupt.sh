# shellcheck shell=bash disable=SC2154 # work, evidence, case_dir, case_work, old_ref, repair_ref, health_seconds, launch_seconds, d_exit, d_db, started_at, pg_bin, pg_sock, pg_port and the helpers named on the page are the driver's

in_points=(locks 20261225235259 20261225235301)
in_hold_line="legion daemon took its project's hold"

in_read() { PGOPTIONS='-c lock_timeout=5000' sql "$@"; }

in_migration_lock="l.locktype = 'advisory' and l.granted and l.classid = 0 and l.objid = 1208001 and l.objsubid = 1"

in_converting() {
  in_read "$1" "select coalesce(jsonb_agg(l.pid order by l.pid), '[]'::jsonb) from pg_locks l
    where $in_migration_lock and l.database = (select oid from pg_database where datname = current_database())"
}
in_conversion_gone() { [ "$(in_converting "$1")" = '[]' ]; }

in_at_locks() {
  grep -qF "$in_hold_line" "$evidence/logs/$1.log" || return 1
  [ "$(in_read "$2" "select count(*) from pg_locks l join pg_locks w on w.pid = l.pid
    where $in_migration_lock and l.database = (select oid from pg_database where datname = current_database())
      and w.locktype = 'relation' and not w.granted and w.relation = 'public.claims'::regclass")" -gt 0 ]
}

in_barrier_holds() {
  [ "$(in_read "$1" "select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
    where a.application_name = 'v36-barrier' and l.granted and l.locktype = 'relation'
      and l.relation = 'public.claims'::regclass and l.mode = 'ShareLock'")" -gt 0 ]
}
in_barrier_gone() {
  [ "$(in_read "$1" "select count(*) from pg_stat_activity where application_name = 'v36-barrier' and datname = current_database()")" = 0 ]
}

in_state() {
  local db=$1 cut versions fp claims leaders
  cut=$(in_read "$db" "select to_regclass('public.upgrade_cutover') is not null") || cut=''
  versions=$(versions_json "$db") || versions=null
  fp=$(fingerprint_json "$db") || fp=null
  claims=$(claims_json "$db") || claims=null
  leaders=$(leaders_json "$db") || leaders=null
  jq -cn --argjson v "$versions" --argjson f "$fp" --argjson c "$claims" --argjson l "$leaders" --arg cut "$cut" '
    {versions: $v, fingerprint: (if $f == null then null else $f.md5 end),
     claims: (if $c == null then null else $c | map({token, state, suspended_by, generation, session, locator: (.locator != null)}) end),
     leaders: (if $l == null then null else $l | map({project, epoch}) end),
     cutoverTable: (if $cut == "" then null else $cut == "t" end)}'
}

in_capture() {
  local db=$1 present cutover='null' holds='null'
  present=$(sql "$db" "select to_regclass('public.upgrade_cutover') is not null") || present=''
  case $present in
    t) cutover=$(sql "$db" "select coalesce(jsonb_agg(j->'state'), '[]'::jsonb) from (select to_jsonb(u) as j from upgrade_cutover u) s
         where j->>'state' <> 'reversed'") || cutover=null ;;
    f) cutover='[]' ;;
  esac
  present=$(sql "$db" "select to_regclass('public.claim_holds') is not null") || present=''
  case $present in
    t) holds=$(sql "$db" "select coalesce(jsonb_agg(jsonb_build_object('token', j->'token', 'class', j->'class') order by j->>'token', j->>'class'), '[]'::jsonb)
         from (select to_jsonb(h) as j from claim_holds h) s where j->'consumed_at' is null or j->'consumed_at' = 'null'::jsonb") || holds=null ;;
    f) holds='[]' ;;
  esac
  jq -cn --argjson cutover "$cutover" --argjson holds "$holds" '{cutover: $cutover, holds: $holds}'
}

in_running_token() {
  jq -r --argjson running "$running_states" '[.readback.claims[] | select(.locator != null and (.state as $s | any($running[]; . == $s))) | .token][0] // empty' \
    "$work/fixtures/proof-1.manifest.json"
}

judge_in_nothing() {
  jq -n --argjson a "$1" '
    if $a.point.landed != true or $a.before == null or $a.after == null then null
    elif any($a.before, $a.after; .versions == null or .fingerprint == null or .claims == null or .leaders == null or .cutoverTable == null) then null
    else $a.before.versions == $a.after.versions and $a.before.fingerprint == $a.after.fingerprint
      and $a.before.claims == $a.after.claims and $a.before.leaders == $a.after.leaders and $a.after.cutoverTable == false end'
}

judge_in_old_serves() {
  jq -n --argjson a "$1" 'if $a.point.landed != true or ($a.oldServed | type) != "boolean" then null else $a.oldServed end'
}

judge_in_converts() {
  jq -n --argjson a "$1" '
    if $a.point.landed == false or $a.oldWrite == null or $a.oldWrite.exit != 0 then null
    elif $a.retry.serving != true or ($a.retry.capture.cutover | type) != "array" or ($a.retry.capture.holds | type) != "array" then false
    else ($a.retry.capture.cutover == ["converted"])
      and any($a.retry.capture.holds[]; .token == $a.oldWrite.token and .class == "operator") end'
}

judge_in_retry() {
  local own
  own=$(judge_in_converts "$1")
  [ "$own" = true ] || { printf '%s\n' "$own"; return 0; }
  jq -n --argjson a "$1" --argjson c "$2" '
    if $c == null or ($c.retry.capture.holds | type) != "array" or $c.retry.capture.cutover != ["converted"] then null
    else ($a.retry.capture.holds | map({token, class}) | unique) == ($c.retry.capture.holds | map({token, class}) | unique) end'
}

in_kill_locks() {
  local name=$1 rbin=$2 db=$3 barrier barrier_pid pid landed=false
  barrier=$(next_name in_barrier)
  start_process "$barrier" "$pg_bin/psql" -X -q -At -h "$pg_sock" -p "$pg_port" -U fixture -d "$db" \
    -c "set application_name = 'v36-barrier'" -c "set client_connection_check_interval = '1s'" -c "begin" \
    -c "lock table claims in share mode" -c "select pg_sleep(86400)"
  barrier_pid=$(daemon_pid "$barrier")
  printf '%s %s %s -\n' "$barrier_pid" "${started_at[$barrier_pid]:-gone}" "$barrier" >>"$work/procs"
  poll 60 in_barrier_holds "$db" || fail "the driver's barrier connection did not take claims in share mode"
  driven "barrier: a driver connection holds lock table claims in share mode, which the conversion's access exclusive lock waits for; it writes no row"
  daemon_start "$name" "$rbin" "$db" PROOF
  pid=$(daemon_pid "$name")
  if poll 120 in_at_locks "$name" "$db" && alive "$pid"; then
    kill -KILL "$pid"
    landed=true
    driven "SIGKILL to the repair binary (pid $pid) after it logged \"$in_hold_line\", while its migration transaction waits on claims"
  fi
  stop_pid "$barrier_pid"
  poll 30 in_barrier_gone "$db" || fail "the barrier connection was still open 30 s after its psql ended"
  poll 60 in_conversion_gone "$db" || fail "a backend still held the migration lock 60 s after the repair binary was killed"
  daemon_stop "$name"
  jq -cn --argjson landed "$landed" --arg name "$name" --arg exit "${d_exit[$name]:-}" \
    '{kind: "locks", landed: $landed, after: "the hold line, with the transaction waiting on claims", exit: $exit}'
}

in_kill_statement() {
  local name=$1 rbin=$2 db=$3 version=$4 file prefix watcher watcher_pid pid began landed=false said status alive_at=false
  file=$(compgen -G "$(jq -r .source "$rbin/build.json")/packages/daemon/internal/store/migrations/${version}_*.up.sql" | head -n 1) ||
    fail "the repair's tree holds no migration $version"
  prefix=$(jq -Rrs '.[0:160]' "$file")
  watcher=$(next_name in_watch)
  start_process "$watcher" "$pg_bin/psql" -X -At -h "$pg_sock" -p "$pg_port" -U fixture -d postgres -c "do \$v36\$
    declare p int; began timestamptz := clock_timestamp();
    begin
      loop
        perform pg_stat_clear_snapshot();
        select a.pid into p from pg_stat_activity a
          where a.datname = '$(sql_text "$db")' and starts_with(a.query, '$(sql_text "$prefix")')
            and exists (select 1 from pg_locks l where l.pid = a.pid and $in_migration_lock)
          limit 1;
        if p is not null then
          perform pg_terminate_backend(p);
          raise notice 'v36-interrupt terminated %', p;
          return;
        end if;
        exit when clock_timestamp() - began > interval '300 seconds';
      end loop;
      raise notice 'v36-interrupt none';
    end \$v36\$"
  watcher_pid=$(daemon_pid "$watcher")
  printf '%s %s %s -\n' "$watcher_pid" "${started_at[$watcher_pid]:-gone}" "$watcher" >>"$work/procs"
  driven "watcher: a driver connection to the postgres database ends the backend that holds the migration lock of $db when its statement is migration ${file##*/}"
  daemon_start "$name" "$rbin" "$db" PROOF
  pid=$(daemon_pid "$name")
  began=$SECONDS
  while ((SECONDS - began < 300)) && alive "$watcher_pid"; do
    healthz "$name" >/dev/null && break
    sleep 0.2
  done
  if alive "$watcher_pid"; then stop_pid "$watcher_pid"; fi
  wait "$watcher_pid" 2>/dev/null || true
  said=$(tr '\n' ' ' <"$evidence/logs/$watcher.log")
  if [[ $said == *'v36-interrupt terminated'* ]]; then
    landed=true
    if alive "$pid"; then alive_at=true; kill -KILL "$pid"; fi
    driven "the watcher ended the conversion's backend in migration ${file##*/}; the repair binary (pid $pid) was alive then: $alive_at, and got SIGKILL if so"
  fi
  poll 60 in_conversion_gone "$db" || fail "a backend still held the migration lock 60 s after the interruption"
  daemon_stop "$name"
  status=${d_exit[$name]:-}
  jq -cn --argjson landed "$landed" --arg version "$version" --arg file "${file##*/}" --arg said "${said:0:300}" --arg exit "$status" \
    --argjson aliveAt "$alive_at" \
    '{kind: "statement", landed: $landed, version: $version, after: "inside migration \($file)", watcher: $said, exit: $exit, repairAliveAtKill: $aliveAt}'
}

in_old_write() {
  local name=$1 obin=$2 db=$3 token=$4 status=0 said
  daemon_start "$name" "$obin" "$db" PROOF
  if ! daemon_await_health "$name" "$health_seconds"; then
    jq -cn --arg e "${d_exit[$name]:-none within $health_seconds s}" '{served: false, exit: $e}'
    daemon_stop "$name"
    return 0
  fi
  if ! poll "$launch_seconds" claim_live "$name" "$token"; then
    jq -cn --arg t "$token" '{served: true, write: {token: $t, exit: null, said: "the claim never read live under the old binary"}}'
    daemon_stop "$name"
    return 0
  fi
  said=$(cli "$name" claims suspend --claim "$token" 2>&1) || status=$?
  driven "legion claims suspend --claim $token (old binary on the interrupted store) -> exit $status: $(tr '\n' ' ' <<<"$said" | cut -c1-300)"
  daemon_stop "$name"
  jq -cn --arg t "$token" --argjson exit "$status" --arg said "${said:0:400}" '{served: true, write: {token: $t, exit: $exit, said: $said}}'
}

in_retry() {
  local name=$1 rbin=$2 db=$3 serving=false capture
  daemon_start "$name" "$rbin" "$db" PROOF
  daemon_await_health "$name" "$health_seconds" && serving=true
  capture=$(in_capture "$db")
  daemon_stop "$name"
  jq -cn --argjson serving "$serving" --argjson capture "$capture" --arg exit "${d_exit[$name]:-}" '{serving: $serving, capture: $capture, exit: $exit}'
}

in_arm() {
  local point=$1 obin=$2 rbin=$3 token=$4 label db before after kill='null' old retry
  label=${point}
  restore_copy "$evidence/fixtures/proof-1.dump" "in_$label"
  db=$copy_db
  before=$(in_state "$db")
  case $point in
    none) kill='{"kind":"none","landed":null}' ;;
    locks) kill=$(in_kill_locks "$(next_name "in_repair_$label")" "$rbin" "$db") ;;
    *) kill=$(in_kill_statement "$(next_name "in_repair_$label")" "$rbin" "$db" "$point") ;;
  esac
  after=$(in_state "$db")
  if [ "$(jq -r .landed <<<"$kill")" = false ]; then
    jq -cn --argjson k "$kill" --argjson b "$before" --argjson a "$after" '{point: $k, before: $b, after: $a, oldServed: null, oldWrite: null, retry: null}'
    return 0
  fi
  old=$(in_old_write "$(next_name "in_old_$label")" "$obin" "$db" "$token")
  retry=$(in_retry "$(next_name "in_retry_$label")" "$rbin" "$db")
  jq -cn --argjson k "$kill" --argjson b "$before" --argjson a "$after" --argjson o "$old" --argjson r "$retry" \
    '{point: $k, before: $b, after: $a, oldServed: $o.served, oldExit: $o.exit, oldWrite: $o.write, retry: $r}'
}

in_story() {
  jq -r '"kill \(.point.kind) \(.point.after // "") landed \(.point.landed); versions \(.before.versions | length) -> \(.after.versions | length), schema \(if .before.fingerprint == .after.fingerprint then "unchanged" else "changed" end), claims \(if .before.claims == .after.claims then "unchanged" else "changed" end), upgrade_cutover present \(.after.cutoverTable); old binary served \(.oldServed)\(if .oldWrite then "; its legion claims suspend --claim \(.oldWrite.token) exit \(.oldWrite.exit)" else "" end)\(if .retry then "; the next repair boot served \(.retry.serving), cutover \(.retry.capture.cutover), holds \([.retry.capture.holds[]? | "\(.token) \(.class)"] | join(", "))" else "" end)"' <<<"$1"
}

case_interrupt() {
  local obin rbin token control arm point
  produce proof-1
  require_build "$old_ref" old
  obin=$built_dir
  require_build "$repair_ref" repair
  rbin=$built_dir
  command_log=$case_dir/interrupt.commands
  : >"$command_log"
  token=$(in_running_token)
  [ -n "$token" ] || fail "proof-1 recorded no running claim for the old binary to suspend"
  control=$(in_arm none "$obin" "$rbin" "$token")
  observe arm_none "$control"
  check control-converts "$(judge_in_converts "$control")" "the uninterrupted conversion after the same old write: $(in_story "$control")"
  for point in "${in_points[@]}"; do
    arm=$(in_arm "$point" "$obin" "$rbin" "$token")
    observe "arm_$point" "$arm"
    check "nothing-survives $point" "$(judge_in_nothing "$arm")" \
      "$(in_story "$arm"); the killed transaction must leave the version rows, the schema, the claims and the leader epochs as they were (design line 326)"
    check "old-serves $point" "$(judge_in_old_serves "$arm")" "the old binary boots on the store the killed repair left: $(in_story "$arm")"
    check "retry-converts $point" "$(judge_in_retry "$arm" "$control")" \
      "the retry on the same store captures what the old binary wrote after the kill, as the uninterrupted conversion does: $(in_story "$arm")"
  done
  check old-report null "the old binary takes a worker report only through POST /legion/v1/handoff/complete with an open pull request it reads from GitHub (6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865 packages/daemon/internal/api/handoff.go:334-337, 644-677), and proof-1 serves no workflow step; this case writes an operator suspension through the old binary instead, and the report itself is not taken"
}
