# shellcheck shell=bash disable=SC2154,SC2034

e7_start_grant_proxy() {
  local port
  mkdir -m 0700 "$evidence/grant-traffic"
  start_process e7_grant_proxy python3 -I "$root/scripts/e2e/engine-cases/e7/grant-proxy.py" "$dispatch_base" "$evidence/grant-traffic"
  await_start e7_grant_proxy "$e7_grant_proxy_pid" 20 'the grant proxy to report its listening port' \
    report_port "$evidence/logs/e7_grant_proxy.log" 'grant proxy listening on 127\.0\.0\.1:'
  port=$(report_port "$evidence/logs/e7_grant_proxy.log" 'grant proxy listening on 127\.0\.0\.1:') ||
    e7_unknown 'the grant proxy reported no port'
  rig_dispatch_daemon_url="http://127.0.0.1:$port"
}

e7_proxy_seen() {
  kill -0 "$e7_grant_proxy_pid" && jq -e --arg stage "$2" 'select(.stage == $stage)' \
    "$evidence/grant-traffic/$1.jsonl" >/dev/null
}

e7_start_issue() {
  e7_patch "$1" '{"labels_add":["legion"],"status":"todo"}' >"$evidence/$1.start.json"
}

e7_grant_boundary() {
  local path=$evidence/grant-traffic edited held id row old_pid waiter after
  e7_make stale-metadata; edited=$issue
  printf 'before\n' >"$path/$edited.mode"
  e7_start_issue "$edited"
  until_true 45 "the exact grant of $edited to reach the pre-commit barrier" e7_proxy_seen "$edited" received
  row=$(jq -sec '[.[] | select(.stage == "received")] | select(length == 1) | .[0].request' "$path/$edited.jsonl") ||
    e7_unknown "no held request body for $edited"
  id=$(jq -er .request_id <<<"$row") || e7_unknown "the held grant for $edited has no request id"
  e7_patch "$edited" '{"title":"Same eligibility, new issue revision"}' >"$evidence/$edited.edited.json"
  jq -e --argjson old "$(jq -er .expected_revision <<<"$row")" '.status == "todo" and .last_seq > $old' \
    "$evidence/$edited.edited.json" >/dev/null || fail 'the intervening edit did not preserve todo and advance its revision'
  touch "$path/$edited.release"
  until_true 45 "Dispatch to decide the held grant of $edited" e7_proxy_seen "$edited" answered
  jq -se --arg id "$id" 'any(.[]; .stage == "answered" and .request.request_id == $id and .status == 409 and
    .reply.request_id == $id and .reply.answer == "refused" and .reply.reason == "revision_moved")' "$path/$edited.jsonl" >/dev/null ||
    fail 'the stale grant did not reach and lose at the real Dispatch revision check'
  e7_events stale-after-edit
  jq -se --arg id "$id" 'all(.[]; .type != "issue.status_changed" or .payload.request_id != $id)' "$evidence/stale-after-edit.events.jsonl" >/dev/null ||
    fail 'the stale request created a Dispatch status effect'
  note "CONTROL: $id reached the actual grant route and lost to the intervening metadata write"
  set_status "$edited" backlog
  e7_view_read "$edited" backlog "$evidence/$edited.stopped.json"
  until_true 45 "the reservation of $edited to clear" e7_no_slot "$edited"

  e7_make lost-grant; held=$issue
  e7_make contender; waiter=$issue
  printf 'drop\n' >"$path/$held.mode"
  e7_start_issue "$held"
  until_true 45 "the committed grant answer of $held to be lost" e7_proxy_seen "$held" dropped
  id=$(jq -ser '[.[] | select(.stage == "dropped")] | select(length == 1) | .[0].request.request_id' "$path/$held.jsonl") ||
    e7_unknown 'no matching committed answer was withheld'
  e7_slot "$held" >"$evidence/lost-before-restart.json" || e7_unknown 'could not read the durable reservation before restart'
  jq -e --arg id "$id" '.request_id == $id and (.reservation_id | length > 0)' "$evidence/lost-before-restart.json" >/dev/null ||
    fail 'the committed Dispatch answer was lost without its daemon reservation'
  e7_start_issue "$waiter"
  e7_view_read "$waiter" todo "$evidence/$waiter.waiting.json"
  old_pid=$daemon_pid
  stop_pid "$old_pid"
  daemon_pid=
  start_daemon
  [ "$old_pid" != "$daemon_pid" ] || fail 'daemon restart reused its old process identity'
  printf '%s %s\n' "$old_pid" "$daemon_pid" >"$evidence/grant-daemon-pids"
  e7_view_read "$held" in_progress "$evidence/$held.recovered.json"
  e7_view_read "$waiter" todo "$evidence/$waiter.recovered.json"
  e7_slot "$held" >"$evidence/lost-after-restart.json" || e7_unknown 'could not read the durable reservation after restart'
  after=$(jq -er .reservation_id "$evidence/lost-after-restart.json") || fail 'restart lost the reservation before retry was allowed'
  [ "$after" = "$(jq -er .reservation_id "$evidence/lost-before-restart.json")" ] || fail 'restart replaced the outstanding reservation'
  e7_no_slot "$waiter" || fail 'contender spent the outstanding reservation while the answer was withheld'
  touch "$path/$held.retry"
  until_true 45 "Dispatch to answer a retry of the lost grant of $held" e7_proxy_seen "$held" answered
  jq -se --arg id "$id" 'any(.[]; .stage == "answered" and .request.request_id == $id and
    .status == 200 and .reply.answer == "committed" and .reply.request_id == $id)' "$path/$held.jsonl" >/dev/null ||
    fail 'Dispatch did not return the same committed grant to the restarted requester'
  e7_capture_turn "$held" lost-winner
  e7_one_grant "$held" lost-winner
  jq -e --arg id "$id" 'select(.request.request_id != $id)' "$path/$held.jsonl" >/dev/null &&
    fail 'daemon attempted a different grant id for the same lost answer'
  set_status "$held" backlog
  e7_capture_turn "$waiter" contender-after-release
  e7_one_grant "$waiter" contender-after-release
}

e7_unknown() { printf 'UNKNOWN: %s\n' "$*"; exit 3; }

e7_sql() {
  local database=$1
  shift
  docker exec "$rig_postgres_id" psql -X -U legion -d "$database" -Atq -v ON_ERROR_STOP=1 -c "$1"
}

e7_patch() {
  curl -fsS --max-time 20 -X PATCH -H "@$work/dispatch-human-header" -H 'Content-Type: application/json' \
    --data "$2" "$dispatch_base/api/v2/issues/$1"
}

e7_make() {
  new_run "$1" "$work/e7-spec.md"
  [[ $issue =~ ^$project-[0-9]+$ ]] || e7_unknown "created issue $issue is not from scratch project $project"
  if [ -n "${2:-}" ]; then
    e7_patch "$issue" "$(jq -cn --arg parent "$2" '{parent:$parent}')" >"$run_dir/parent.json"
  fi
}

e7_tap_start() {
  (cd "$source_root/packages/envoy" && go build -p 2 -o "$work/e7-tap" "$root/scripts/e2e/lib/engine-tap.go")
  start_process e7_tap "$work/e7-tap" -url "nats://$nats_host:$port_nats" \
    -output "$evidence/e7-tap.jsonl" -check -schema "$source_root/packages/contracts/schemas/engine-events.schema.json"
  await_start e7_tap "$e7_tap_pid" 20 'the typed event tap to subscribe' grep -qxF ready "$evidence/logs/e7_tap.log"
}

e7_events() {
  local label=$1 cursor=0 page next file=$work/replay-page.jsonl out=$evidence/$1.events.jsonl
  : >"$out"
  for ((page=0; page<8; page++)); do
    env "${dispatch_broker_daemon_env[@]}" "$kit/legion" engine events --config "$work/legion.yaml" \
      --project "$project" --after "$cursor" >"$file" || e7_unknown "could not read Dispatch replay after $cursor ($label)"
    if [ ! -s "$file" ]; then
      [ -s "$out" ] || e7_unknown 'Dispatch replay returned no facts for the test project'
      return
    fi
    next=$(jq -ser --arg project "$project" --argjson cursor "$cursor" \
      'select(all(.[]; .project == $project and (.event_seq | type) == "number" and .event_seq > $cursor)) |
       select((map(.event_seq) | unique) == map(.event_seq)) | last.event_seq' "$file") ||
      e7_unknown "unreadable project, order, or sequence in Dispatch replay after $cursor ($label)"
    cat "$file" >>"$out"
    cursor=$next
  done
  e7_unknown "did not read the whole scratch replay population for $label"
}

e7_view() {
  "$kit/legion" engine view --issue "$1" --config "$work/legion.yaml" 2>>"$evidence/logs/engine-view.log" |
    jq -ce --arg issue "$1" 'select(.issue_key == $issue and .run_epoch > 0 and .mode_epoch > 0)'
}

e7_has_view() { e7_view "$1" | jq -e --arg want "$2" '.status == $want'; }

e7_view_read() {
  local key=$1 expected=$2 out=$3 end=$((SECONDS + 45))
  while ! e7_has_view "$key" "$expected" > /dev/null; do
    if ((SECONDS >= end)); then
      e7_view "$key" >"$out" || e7_unknown "the daemon did not read the fixture issue $key"
      fail "daemon did not apply $expected on $key; see $out"
    fi
    sleep 0.5
  done
  e7_view "$key" >"$out" || e7_unknown "could not re-read the projection for $key"
}

e7_pane() {
  local key=$1
  daemon_state | jq -er --arg issue "$key" '.issues[$issue].architect.locator.tmux.pane | select(type == "string" and startswith("%"))'
}

e7_live_pane() {
  local pane
  pane=$(e7_pane "$1") && tmux -L "legion-$ptoken" display-message -p -t "$pane" '#{pane_pid}'
}

e7_capture_turn() {
  local key=$1 label=$2 pane
  e7_view_read "$key" in_progress "$evidence/$label.start-view.json"
  until_true 120 "a live architect process on $key" e7_live_pane "$key"
  pane=$(e7_pane "$key") || e7_unknown "lost the pane identity for $key"
  tmux -L "legion-$ptoken" display-message -p -t "$pane" '#{pane_id} #{pane_pid}' >"$evidence/$label.pane"
  claims_list >"$evidence/$label.claims.json" || e7_unknown "could not read the claim population for $key"
  local file
  file=$(jq -er --arg key "$key" '[.claims[] | select(.issue == $key and .role == "architect" and (.sessionFile // "") != "")] | last.sessionFile' \
    "$evidence/$label.claims.json") || e7_unknown "no architect transcript linked to the live pane for $key"
  until_true 120 "the architect of $key to take a turn in its transcript" e7_has_turn "$file"
  cp -- "$file" "$evidence/transcripts/$label.jsonl"
}

e7_has_turn() { jq -Re 'fromjson? | select(.message.role? == "assistant")' "$1" >/dev/null; }

e7_slot() {
  e7_sql legion "select row_to_json(s) from slot_reservations s where issue='$1' and project='$project'"
}

e7_slot_owner() {
  local owner=$1
  shift
  local slot
  slot=$(e7_sql legion "select coalesce(json_agg(to_jsonb(s)), '[]') from slot_reservations s where project='$project'") ||
    e7_unknown 'could not read the reservation table'
  printf '%s\n' "$slot" >"$evidence/$1.slots.json"
  jq -e --arg owner "$owner" 'length == 1 and .[0].issue == $owner and .[0].state == "committed" and (.[0].reservation_id | length > 0)' <<<"$slot" >/dev/null
}

e7_one_grant() {
  local key=$1 label=$2 id event
  e7_events "$label"
  event=$(jq -sec --arg key "$key" '[.[] | select(.issue_key == $key and .type == "issue.status_changed" and .payload.new_status == "in_progress")] |
    select(length == 1 and .[0].payload.reason == "admission_grant") | .[0]' "$evidence/$label.events.jsonl") || fail "$key did not receive exactly one Dispatch admission grant"
  id=$(jq -er .event_id <<<"$event") || e7_unknown "the grant status fact on $key has no event id"
  until_true 20 "JetStream to deliver the grant fact $id" e7_tapped "$id"
  local request_id
  request_id=$(jq -er '.payload.request_id | select(type == "string" and length > 0)' <<<"$event") || fail "grant status fact $id does not name its request"
  e7_slot "$key" >"$evidence/$label.reservation.json" || e7_unknown "could not read the reservation for $key"
  jq -e --arg key "$key" --arg request "$request_id" --argjson epoch "$(jq '.run_epoch' <<<"$event")" \
    '.issue == $key and .request_id == $request and .run_epoch == $epoch and .route == "grant" and .state == "committed"' \
    "$evidence/$label.reservation.json" >/dev/null || fail "grant $request_id does not name the committed reservation for $key"
  local epoch committed session
  epoch=$(jq -er '.run_epoch | select(type == "number" and . > 0)' <<<"$event") || e7_unknown "no run epoch for $id"
  committed=$(jq -er .committed_at <<<"$event") || e7_unknown "no commit time for $id"
  [[ $committed =~ ^[0-9T:Z.+-]+$ ]] || e7_unknown "unreadable commit time for $id"
  session=$(architect_session "$key") || e7_unknown "no live session identity for $key"
  e7_sql legion "select coalesce(json_agg(json_build_object('attempt',attempt_id,'session',session_id,'receipt_at',receipt_at,'after_grant',receipt_at >= '$committed'::timestamptz)), '[]') from session_attempts where issue_key='$key' and role='architect' and run_epoch=$epoch and receipt_at is not null" \
    >"$evidence/$label.receipts.json" || e7_unknown "could not read the daemon's receipt population for $key"
  jq -e --arg session "$session" 'length == 1 and .[0].session == $session and .[0].after_grant' \
    "$evidence/$label.receipts.json" >/dev/null || fail "the actual first turn on $key did not match one receipt after grant $id"
}

e7_tapped() {
  kill -0 "$e7_tap_pid" && jq -e --arg event "$1" 'select(.event_id == $event)' "$evidence/e7-tap.jsonl" >/dev/null
}

e7_rank_move() {
  e7_patch "$1" "$(jq -cn --arg before "$2" '{rank:{before:$before}}')" >"$evidence/$1.rank-patch.json"
}

e7_admission_row() {
  local pass_name=$1 holder older newer winner loser rank_fact id actual key revision
  e7_make "$pass_name-holder"; holder=$issue
  e7_make "$pass_name-old"; older=$issue
  e7_make "$pass_name-new"; newer=$issue
  e7_patch "$holder" '{"labels_add":["legion"],"status":"todo"}' >"$evidence/$holder.start.json"
  e7_capture_turn "$holder" "$pass_name-holder"
  for key in "$older" "$newer"; do
    e7_patch "$key" '{"labels_add":["legion"],"status":"todo"}' >"$evidence/$key.start.json"
    e7_view_read "$key" todo "$evidence/$key.waiting.json"
    jq -e .eligible "$evidence/$key.waiting.json" >/dev/null || fail "$key waiting for capacity was not independently eligible"
  done
  e7_slot_owner "$holder" "$pass_name-full" || fail "full cap did not hold only $holder"
  if [ "$pass_name" = control ]; then winner=$older; loser=$newer; else winner=$newer; loser=$older; fi
  e7_rank_move "$winner" "$loser"
  e7_events "$pass_name-rank"
  rank_fact=$(jq -sec --arg winner "$winner" --arg loser "$loser" '[.[] | select(.type == "rank.committed" and .payload.rank_revision > 0 and ((.payload.ordered_keys | index($winner)) != null) and ((.payload.ordered_keys | index($loser)) != null) and ((.payload.ordered_keys | index($winner)) < (.payload.ordered_keys | index($loser))))] | last | select(.)' "$evidence/$pass_name-rank.events.jsonl") ||
    fail "no committed order putting $winner ahead of $loser"
  id=$(jq -er .event_id <<<"$rank_fact") || e7_unknown 'the committed rank fact has no event id'
  until_true 20 "JetStream to deliver rank fact $id" e7_tapped "$id"
  revision=$(jq -er .payload.rank_revision <<<"$rank_fact")
  until_true 30 "daemon to apply committed rank revision $revision" e7_rank_applied "$revision" "$winner" "$loser"
  e7_sql legion "select row_to_json(r) from engine_rank r where project='$project'" >"$evidence/$pass_name.applied-rank.json"
  set_status "$holder" backlog
  actual=$(e7_admitted_candidate "$older" "$newer") || fail 'neither candidate obtained the freed slot'
  e7_capture_turn "$actual" "$pass_name-winner"
  e7_one_grant "$actual" "$pass_name-winner"
  e7_slot_owner "$actual" "$pass_name-winner" || fail 'the first turn has no sole committed slot'
  if [ "$pass_name" = control ]; then
    [ "$actual" = "$older" ] || fail "control did not apply the deliberately reversed order: got $actual, want $older"
    if e7_correct_winner "$actual" "$newer"; then fail 'rank assertion accepted the reversed order'; fi
    note "CONTROL: the older candidate $older took real work, and the newer-first assertion rejected it"
  else
    e7_correct_winner "$actual" "$newer" || fail "wrong first turn: got $actual, want $newer"
  fi
  set_status "$loser" backlog
  set_status "$actual" backlog
  e7_view_read "$actual" backlog "$evidence/$pass_name-ended.json"
  until_true 45 "$actual's reservation to clear" e7_no_slot "$actual"
}

e7_rank_applied() {
  e7_sql legion "select row_to_json(r) from engine_rank r where project='$project'" |
    jq -e --argjson revision "$1" --arg a "$2" --arg b "$3" '.rank_revision == $revision and
      ((.ordered_keys | index($a)) != null) and ((.ordered_keys | index($b)) != null) and
      ((.ordered_keys | index($a)) < (.ordered_keys | index($b)))' >/dev/null
}

e7_correct_winner() { [ "$1" = "$2" ]; }

e7_no_slot() { local got; got=$(e7_slot "$1") && [ -z "$got" ]; }

e7_admitted_candidate() {
  local end=$((SECONDS + 120)) a b
  while ((SECONDS < end)); do
    a=$(e7_view "$1" | jq -r .status) || return 1
    b=$(e7_view "$2" | jq -r .status) || return 1
    case $a:$b in
      in_progress:todo) printf '%s\n' "$1"; return 0 ;;
      todo:in_progress) printf '%s\n' "$2"; return 0 ;;
      in_progress:in_progress) return 1 ;;
    esac
    sleep 0.5
  done
  return 1
}

e7_install_stop_audit() {
  e7_sql dispatch "$(cat <<'SQL'
create table single_node_e7_stops (
  issue text not null,
  tx text not null,
  event text primary key
);
create function single_node_e7_audit_stop() returns trigger
language plpgsql as $$
begin
  insert into single_node_e7_stops values (
    new.engine_payload->>'issue_key', pg_current_xact_id()::text, new.engine_payload->>'event_id'
  );
  return new;
end;
$$;
create trigger single_node_e7_audit_stop after insert on events for each row
when (new.type = 'issue.status_changed' and new.engine_payload->>'issue_key' is not null
      and new.engine_payload->'payload'->>'new_status' = 'backlog')
execute function single_node_e7_audit_stop();
SQL
  )" || e7_unknown 'could not install the scratch Dispatch stop-transaction audit'
}

e7_tree_row() {
  local arm=$1 parent child grand key start_epoch sql tx event
  local -a stopped
  e7_make "$arm-parent"; parent=$issue
  e7_make "$arm-child" "$parent"; child=$issue
  if [ "$arm" = detached ]; then e7_make "$arm-grandchild"; else e7_make "$arm-grandchild" "$child"; fi
  grand=$issue
  stopped=("$parent" "$child")
  if [ "$arm" = current ]; then stopped+=("$grand"); fi
  for key in "$parent" "$child" "$grand"; do
    e7_patch "$key" '{"labels_add":["legion"],"status":"todo"}' >"$evidence/$key.start.json"
    e7_capture_turn "$key" "$key-started"
    e7_view_read "$key" in_progress "$evidence/$key.before-stop.json"
  done
  set_status "$parent" backlog
  for key in "${stopped[@]}"; do
    e7_view_read "$key" backlog "$evidence/$key.after-stop.json"
    start_epoch=$(jq -er .run_epoch "$evidence/$key.before-stop.json")
    jq -e --argjson old "$start_epoch" '.run_epoch == ($old + 1)' "$evidence/$key.after-stop.json" >/dev/null ||
      fail "$key did not advance exactly one run epoch on stop"
    until_true 45 "the old pane on $key to stop" e7_old_pane_gone "$key"
  done
  sql="select json_agg(json_build_object('key',issue,'transaction',tx,'id',event)) from single_node_e7_stops where issue in ('$parent','$child','$grand')"
  tx=$(e7_sql dispatch "$sql") || e7_unknown 'read of Dispatch stop transactions failed'
  printf '%s\n' "$tx" >"$evidence/$arm-stop-transaction.json"
  if [ "$arm" = detached ]; then
    e7_atomic_stop "$tx" "$parent" "$child" || fail 'control did not stop the two actual members in one transaction'
    if ! e7_has_view "$grand" in_progress >/dev/null || ! e7_live_pane "$grand" >/dev/null; then
      fail 'the detached control issue did not retain its actual process'
    fi
    if e7_atomic_stop "$tx" "$parent" "$child" "$grand"; then fail 'tree assertion accepted the detached issue'; fi
    note "CONTROL: $grand stayed live outside the stopped subtree and the three-issue assertion rejected it"
    set_status "$grand" backlog
    e7_view_read "$grand" backlog "$evidence/$grand.control-stopped.json"
    for key in "$parent" "$child" "$grand"; do
      until_true 45 "the control reservation for $key to clear" e7_no_slot "$key"
    done
    return
  fi
  e7_atomic_stop "$tx" "$parent" "$child" "$grand" || fail 'the three local issues did not stop in one Dispatch transaction'
  while IFS= read -r event; do until_true 20 "JetStream to deliver stop $event" e7_tapped "$event"; done < <(jq -er '.[].id' <<<"$tx")
  set_status "$parent" todo
  e7_capture_turn "$parent" parent-restarted
  for key in "$child" "$grand"; do
    e7_has_view "$key" backlog >/dev/null || fail "parent restart revived $key without a separate write"
    e7_no_slot "$key" || fail "parent restart reserved a slot for $key without a separate write"
    set_status "$key" todo
    e7_capture_turn "$key" "$key-restarted"
    e7_view_read "$key" in_progress "$evidence/$key.restarted.json"
  done
}

e7_atomic_stop() {
  local tx=$1
  shift
  jq -ne --argjson actual "$tx" --args '$actual | type == "array" and
    (map(.key) | sort) == ($ARGS.positional | sort) and
    all(.[]; .transaction | type == "string" and test("^[0-9]+$")) and
    ([.[].transaction] | unique | length) == 1' "$@" >/dev/null
}

e7_old_pane_gone() {
  local pane pid
  read -r pane pid <"$evidence/$1-started.pane" || return 1
  [ -n "$pane" ] && [[ $pid =~ ^[0-9]+$ ]] && ! kill -0 "$pid" 2>/dev/null
}

e7_retired_routes() {
  local key seq grant header code path payload
  e7_make route-child; key=$issue
  set_status "$key" backlog
  seq=$(dispatch_get "issues/$key" | jq -er '.last_seq | select(. > 0)') || e7_unknown "could not read $key for the old status operation"
  if [ "$expect" = legacy-status-control ]; then
    "$kit/legion" issue status "$key" todo --sequence "$seq" --config "$work/legion.yaml" --operator-token-file "$work/operator-token" >"$evidence/old-status-cli.json" ||
      e7_unknown 'the control did not reach the former status operation'
    dispatch_get "issues/$key" | jq -e '.status == "todo"' >"$evidence/legacy-status-effect.json" || fail 'the legacy operation did not effect a status write'
    note "CONTROL: the legacy Legion CLI moved $key to todo through the former status route"
    return
  fi
  header=$work/e7-operator-header
  (umask 077; printf 'Authorization: Bearer %s\n' "$(<"$work/operator-token")" >"$header")
  grant=$(curl -fsS --max-time 10 -H "@$header" -H 'Content-Type: application/json' -d '{}' "http://127.0.0.1:$port_daemon/legion/v1/grants" | jq -er .grantId) ||
    e7_unknown 'the same Legion daemon did not mint the old status operation a real grant'
  for path in issues/status waves/release children/park children/rerun; do
    case $path in
      issues/status) payload=$(jq -cn --arg grant "$grant" --arg issue "$key" --argjson seq "$seq" '{grantId:$grant,issue:$issue,status:"todo",expectedSequence:$seq}') ;;
      waves/release) payload=$(jq -cn --arg grant "$grant" --arg issue "$key" '{grantId:$grant,issues:[$issue]}') ;;
      *) payload=$(jq -cn --arg grant "$grant" --arg issue "$key" '{grantId:$grant,issue:$issue}') ;;
    esac
    code=$(curl -sS --max-time 10 -w '%{http_code}' -o "$evidence/${path//\//-}.json" -H 'Content-Type: application/json' \
      --data "$payload" "http://127.0.0.1:$port_daemon/legion/v1/$path") || e7_unknown "the running daemon did not answer $path"
    case $path:$code in
      children/park:410) jq -e '.. | strings | select(. == "ROUTE_REMOVED")' "$evidence/children-park.json" >/dev/null || fail 'park returned a different refusal' ;;
      issues/status:404|waves/release:404|children/rerun:404) ;;
      *) fail "the former daemon operation $path answered HTTP $code rather than being retired" ;;
    esac
  done
  dispatch_get "issues/$key" | jq -e --argjson seq "$seq" '.status == "backlog" and .last_seq == $seq' >"$evidence/retired-no-effect.json" ||
    fail 'the retired calls changed the exact issue'
  set_status "$key" todo
  dispatch_get "issues/$key" | jq -e '.status == "todo" or .status == "in_progress"' >"$evidence/direct-status-effect.json" ||
    fail 'the direct Dispatch replacement did not write todo'
}

e7_fault_arm() {
  touch "$work/enginefault/$1.$2.arm"
}

e7_fault_wait() {
  local path=$work/enginefault/$1.$2.reached end=$((SECONDS + 45))
  until jq -e --arg issue "$1" '.issue == $issue and .run_epoch > 0' "$path" >/dev/null 2>&1; do
    ((SECONDS < end)) || e7_unknown "the tagged daemon did not reach $2 for $1"
    sleep 0.2
  done
  cp -- "$path" "$evidence/$1.$2.json"
}

e7_fault_release() {
  touch "$work/enginefault/$1.$2.release"
}

e7_receipts() {
  e7_sql legion "select coalesce(json_agg(json_build_object('id',attempt_id,'session',session_id,'epoch',run_epoch)), '[]')
    from session_attempts where issue_key='$1' and role='architect' and receipt_at is not null"
}

e7_assert_no_receipt() {
  local rows
  rows=$(e7_receipts "$1") || e7_unknown "could not read the receipt population for $1"
  printf '%s\n' "$rows" >"$evidence/$2.rejected-receipts.json"
  jq -e 'type == "array" and length == 0' <<<"$rows" >/dev/null ||
    fail "$1 took work before its receipt was allowed: $rows"
}

e7_status_only() {
  local holder waiting session assignment id
  e7_make status-only-holder; holder=$issue
  e7_start_issue "$holder"
  e7_capture_turn "$holder" status-only-holder
  e7_one_grant "$holder" status-only-holder
  e7_make status-only-contender; waiting=$issue
  e7_fault_arm "$waiting" before-first-receipt
  e7_patch "$waiting" '{"labels_add":["legion"],"status":"in_progress"}' >"$evidence/$waiting.status-only.json"
  jq -e '.status == "in_progress"' "$evidence/$waiting.status-only.json" >/dev/null ||
    fail 'the authorized status-only write did not succeed'
  e7_view_read "$waiting" in_progress "$evidence/$waiting.status-only-view.json"
  e7_slot_owner "$holder" status-only-full || fail 'status-only work took the productive holder slot'
  e7_assert_no_receipt "$waiting" status-only-full
  note "CONTROL: $waiting is already in_progress, but cannot take while $holder owns the only slot"
  set_status "$holder" backlog
  e7_fault_wait "$waiting" before-first-receipt
  e7_slot "$waiting" >"$evidence/$waiting.status-only-reservation.json" ||
    e7_unknown "could not read the status-only reservation for $waiting"
  jq -e '.route == "status_only" and .state == "committed" and (.reservation_id | length > 0)' \
    "$evidence/$waiting.status-only-reservation.json" >/dev/null ||
    fail 'the status-only receipt reached the gate before its committed reservation'
  e7_assert_no_receipt "$waiting" status-only-before-accept
  assignment=$(e7_sql dispatch "select coalesce(json_agg(json_build_object('experiment_id',experiment_id,'arm',arm)), '[]')
    from issue_experiment_assignments where issue_key='$waiting'") ||
    e7_unknown "could not read the experiment assignment for $waiting"
  printf '%s\n' "$assignment" >"$evidence/$waiting.experiment-before-receipt.json"
  jq -e 'length == 1 and .[0].experiment_id == "planning" and (.[0].arm == "b" or .[0].arm == "2")' \
    <<<"$assignment" >/dev/null || fail 'the configured planning arm was not persisted before the first receipt'
  e7_fault_release "$waiting" before-first-receipt
  e7_capture_turn "$waiting" status-only-winner
  e7_events status-only-winner
  id=$(jq -ser --arg key "$waiting" '[.[] | select(.issue_key == $key and .type == "issue.status_changed" and
    .payload.new_status == "in_progress")] | select(length == 1 and .[0].payload.reason == "direct" and
    .[0].payload.request_id == null) | .[0].event_id' "$evidence/status-only-winner.events.jsonl") ||
    fail 'status-only admission did not preserve the single direct status write'
  until_true 20 "JetStream to carry the person’s status write $id" e7_tapped "$id"
  session=$(architect_session "$waiting") || e7_unknown "could not read the real architect on $waiting"
  e7_receipts "$waiting" >"$evidence/$waiting.status-only-receipts.json" ||
    e7_unknown "could not read the status-only first receipt for $waiting"
  jq -e --arg session "$session" 'length == 1 and .[0].session == $session' \
    "$evidence/$waiting.status-only-receipts.json" >/dev/null || fail 'the real first turn did not match one receipt'
}

e7_stop_at_receipt() {
  local route key stale_epoch
  for route in grant status_only; do
    e7_make "stale-receipt-$route"; key=$issue
    e7_fault_arm "$key" before-first-receipt
    e7_fault_arm "$key" before-stop-cleanup
    if [ "$route" = grant ]; then
      e7_start_issue "$key"
    else
      e7_patch "$key" '{"labels_add":["legion"],"status":"in_progress"}' >"$evidence/$key.direct.json"
    fi
    e7_fault_wait "$key" before-first-receipt
    stale_epoch=$(jq -er .run_epoch "$evidence/$key.before-first-receipt.json")
    e7_slot "$key" >"$evidence/$key.before-stop-slot.json" || e7_unknown "could not read $key's slot"
    jq -e --arg route "$route" --argjson epoch "$stale_epoch" \
      '.route == $route and .state == "committed" and .run_epoch == $epoch' "$evidence/$key.before-stop-slot.json" >/dev/null ||
      fail "the $route receipt was not held after admission"
    e7_assert_no_receipt "$key" "$route-before-stop"
    set_status "$key" backlog
    e7_fault_wait "$key" before-stop-cleanup
    e7_view_read "$key" backlog "$evidence/$key.stop-view.json"
    jq -e --argjson epoch "$stale_epoch" '.run_epoch == $epoch + 1' "$evidence/$key.stop-view.json" >/dev/null ||
      fail "the old $route receipt is not fenced by a newer epoch"
    e7_fault_release "$key" before-first-receipt
    e7_fault_wait "$key" after-first-receipt
    jq -e --argjson epoch "$stale_epoch" '.run_epoch == $epoch and .outcome == "run_epoch_stale"' \
      "$evidence/$key.after-first-receipt.json" >/dev/null || fail "the exact old $route receipt was not refused"
    e7_assert_no_receipt "$key" "$route-after-stop"
    e7_fault_release "$key" before-stop-cleanup
    until_true 45 "the stopped $route reservation for $key to clear" e7_no_slot "$key"
  done
}

e7_boot_repair() {
  local holder waiter original
  e7_make repair-granted-holder; holder=$issue
  e7_make repair-waiting-contender; waiter=$issue
  e7_fault_arm "$holder" before-first-receipt
  e7_start_issue "$holder"
  e7_fault_wait "$holder" before-first-receipt
  e7_start_issue "$waiter"
  e7_view_read "$waiter" todo "$evidence/$waiter.repair-wait.json"
  e7_slot_owner "$holder" before-repair || fail 'the repair fixture did not hold the only slot'
  e7_assert_no_receipt "$holder" before-repair
  original=$(jq -er '.[0].reservation_id' "$evidence/before-repair.slots.json")
  stop_pid "$daemon_pid"
  daemon_pid=
  e7_sql legion "delete from slot_reservations where issue='$holder' and project='$project' returning reservation_id" \
    >"$evidence/$holder.missing-reservation.txt" || e7_unknown "could not plant the missing reservation"
  [ "$(<"$evidence/$holder.missing-reservation.txt")" = "$original" ] ||
    fail 'the repair control did not remove exactly the committed reservation'
  e7_no_slot "$holder" || fail 'the repair control still sees a reservation'
  note "CONTROL: while the daemon was stopped, its committed reservation $original was absent"
  e7_fault_release "$holder" before-first-receipt
  start_daemon
  e7_capture_turn "$holder" repaired-holder
  e7_one_grant "$holder" repaired-holder
  e7_slot_owner "$holder" after-repair || fail 'the queued contender displaced a committed holder during boot repair'
  jq -e --arg original "$original" '.[0].reservation_id == $original' "$evidence/after-repair.slots.json" >/dev/null ||
    fail 'boot invented a new reservation instead of recovering the committed grant'
  set_status "$holder" backlog
  e7_capture_turn "$waiter" repair-contender
  e7_one_grant "$waiter" repair-contender
}

e7_obligation_read() {
  e7_sql dispatch "select coalesce(json_agg(to_jsonb(o)), '[]') from work_obligations o
    where subject_issue='$1' and kind='overdue_child'"
}

e7_capacity_deadline() {
  local parent child traffic body id fact record old_pid
  e7_make overdue-productive-parent; parent=$issue
  e7_start_issue "$parent"
  e7_capture_turn "$parent" overdue-productive-parent
  e7_one_grant "$parent" overdue-productive-parent
  e7_make overdue-child "$parent"; child=$issue
  traffic=$evidence/grant-traffic/$child
  printf 'drop\n' >"$traffic.mode"
  e7_start_issue "$child"
  e7_view_read "$child" todo "$evidence/$child.before-deadline.json"
  jq -e '.eligible == true and .eligibility_revision > 0' "$evidence/$child.before-deadline.json" >/dev/null ||
    fail 'the overdue fixture did not queue an independently eligible child'
  e7_slot_owner "$parent" before-deadline || fail 'the overdue child did not wait behind the productive parent'
  e7_fault_wait "$child" overdue-waiting
  e7_obligation_read "$child" >"$evidence/$child.before-deadline-obligations.json" ||
    e7_unknown "could not read obligations for $child"
  jq -e 'type == "array" and length == 0' "$evidence/$child.before-deadline-obligations.json" >/dev/null ||
    fail 'the child was already overdue before the clock crossing'
  note "CONTROL: $parent has a live architect, and $child has no notice before the real deadline"
  printf '3661\n' >"$work/enginefault/clock-offset-seconds.next"
  mv -- "$work/enginefault/clock-offset-seconds.next" "$work/enginefault/clock-offset-seconds"
  e7_fault_wait "$child" overdue-deadline
  until_true 60 "the committed overdue answer for $child to be dropped" e7_proxy_seen "$child" dropped
  body=$(jq -ser '[.[] | select(.stage == "dropped")] | select(length == 1) | .[0].request' "$traffic.jsonl") ||
    e7_unknown 'no actual committed answer was intercepted'
  id=$(jq -er '.request_id | select(test("^[0-9a-f-]{36}$"))' <<<"$body") || e7_unknown 'unreadable overdue request ID'
  jq -e --arg child "$child" --argjson row "$(<"$evidence/$child.before-deadline.json")" \
    '.kind == "overdue_child" and .source_id == "\($child):\($row.run_epoch):\($row.eligibility_revision)" and
    (.deadline | type) == "string" and .deadline > .owed_since' <<<"$body" >/dev/null ||
    fail 'the observed deadline request does not identify this child and its waiting premise'
  e7_obligation_read "$child" >"$evidence/$child.committed-obligation.json" ||
    e7_unknown "could not read the durable notice for $child"
  record=$(jq -er --arg parent "$parent" --argjson req "$body" \
    'select(length == 1 and .[0].addressed_issue == $parent and .[0].source_id == $req.source_id and .[0].state == "open")
    | .[0].obligation_id' "$evidence/$child.committed-obligation.json") ||
    fail 'Dispatch did not commit exactly one obligation for the current parent'
  old_pid=$daemon_pid
  stop_pid "$old_pid"
  daemon_pid=
  start_daemon
  [ "$old_pid" != "$daemon_pid" ] || fail 'daemon did not restart across the lost obligation reply'
  touch "$traffic.retry"
  until_true 60 "Dispatch to answer the retried overdue request for $child" e7_proxy_seen "$child" answered
  jq -se --arg id "$id" --argjson req "$body" \
    '(all(.[]; .request == $req) and any(.[]; .stage == "answered" and .status == 200 and .reply.request_id == $id and
      .reply.answer == "committed"))' "$traffic.jsonl" >/dev/null ||
    fail 'restart did not retry the identical overdue request and answer'
  e7_events overdue-replay
  fact=$(jq -ser --arg parent "$parent" --arg record "$record" \
    '[.[] | select(.type == "work.obligation_opened" and .issue_key == $parent and .payload.obligation_id == $record)]
      | select(length == 1) | .[0].event_id' "$evidence/overdue-replay.events.jsonl") ||
    fail 'the overdue retry did not leave one typed obligation opening'
  until_true 20 "JetStream to carry the obligation opening $fact" e7_tapped "$fact"
  e7_obligation_read "$child" >"$evidence/$child.replayed-obligation.json" ||
    e7_unknown "could not re-read the notice for $child after restart"
  cmp "$evidence/$child.committed-obligation.json" "$evidence/$child.replayed-obligation.json" ||
    fail 'the lost reply changed the durable overdue obligation'
  e7_slot_owner "$parent" after-deadline || fail 'the overdue notice moved a slot'
}

e7_wait_record() {
  e7_sql legion "select coalesce(json_agg(declared_wait), '[]') from step_starts
    where issue='$1' and declared_wait->>'waitingOn'='E7 reservation retention'"
}

e7_wait_open() {
  e7_wait_record "$1" | jq -e 'type == "array" and length == 1 and
    (.[0].id | type == "string" and length > 0) and (.[0] | has("endedAt") | not)' >/dev/null
}

e7_wait_woke() {
  e7_wait_record "$1" | jq -e --arg id "$2" 'type == "array" and length == 1 and
    .[0].id == $id and .[0].endedBy == ("wait-due:" + $id) and .[0].endCause == "its time came"' >/dev/null
}

e7_retained_wait() {
  local arm=$1 holder child id
  rm -f -- "$work/allow-e7-wait"
  new_run "$arm-wait-holder" "$work/e7-spec.md" "$work/e7-wait-plan.md"
  holder=$issue
  [[ $holder =~ ^$project-[0-9]+$ ]] || e7_unknown "wait holder $holder is outside scratch project $project"
  e7_make "$arm-wait-child" "$holder"; child=$issue
  [ "$arm" != control ] || e7_fault_arm "$holder" release-on-wait
  e7_start_issue "$holder"
  e7_capture_turn "$holder" "$arm-wait-holder"
  e7_slot_owner "$holder" "$arm-before-wait" || fail 'wait fixture did not spend the only slot on the holder'
  e7_start_issue "$child"
  e7_view_read "$child" todo "$evidence/$child.before-declared-wait.json"
  touch "$work/allow-e7-wait"
  if [ "$arm" = control ]; then
    e7_fault_wait "$holder" release-on-wait
    e7_capture_turn "$child" "$arm-wait-contender"
    e7_slot_owner "$child" "$arm-after-wait" || fail 'the planted release did not spend the slot on the child'
    if e7_slot_owner "$holder" "$arm-must-reject"; then
      fail 'the retained slot assertion accepted release-on-wait'
    fi
    note "CONTROL: release-on-wait gave $holder's slot to the eligible child $child"
    set_status "$holder" backlog
    until_true 45 "the control slot for $child to clear" e7_no_slot "$child"
    return
  fi
  until_true 150 "the real worker on $holder to declare its wait" e7_wait_open "$holder"
  e7_wait_record "$holder" >"$evidence/$holder.open-wait.json" || e7_unknown 'could not read the declared wait'
  id=$(jq -er '.[0].id' "$evidence/$holder.open-wait.json") || e7_unknown 'declared wait has no ID'
  e7_slot_owner "$holder" "$arm-during-wait" || fail 'the declared wait gave away the holder slot'
  e7_view_read "$child" todo "$evidence/$child.while-holder-waits.json"
  jq -e .eligible "$evidence/$child.while-holder-waits.json" >/dev/null ||
    fail 'the competing child was not eligible while the holder waited'
  e7_assert_no_receipt "$child" child-during-holder-wait
  until_true 150 "the real wake of wait $id" e7_wait_woke "$holder" "$id"
  e7_wait_record "$holder" >"$evidence/$holder.woke-wait.json" || e7_unknown 'could not read the matched wake'
  e7_slot_owner "$holder" "$arm-after-wake" || fail 'the matching wake did not retain the holder slot'
  jq -e -s 'map(.[0] | {reservation_id,reserved_at,run_epoch}) | length == 3 and (unique | length == 1)' \
    "$evidence/$arm-before-wait.slots.json" "$evidence/$arm-during-wait.slots.json" \
    "$evidence/$arm-after-wake.slots.json" >/dev/null || fail 'reservation or admission time changed on wait or wake'
  set_status "$holder" backlog
  e7_view_read "$child" backlog "$evidence/$child.after-parent-stop.json"
  e7_no_slot "$child" || fail 'stopping the parent admitted its stopped child'
}

e7_takeover_race() {
  local first second child seq a b winner loser owner live id before after
  e7_make first-taker; first=$issue
  e7_make second-taker; second=$issue
  e7_make original-work; child=$issue
  e7_start_issue "$first"
  e7_capture_turn "$first" first-taker
  e7_start_issue "$second"
  e7_capture_turn "$second" second-taker
  e7_start_issue "$child"
  e7_view_read "$child" todo "$evidence/$child.before-takeover.json"
  e7_no_slot "$child" || fail 'the queued child was independently admitted before the competition'
  before=$(dispatch_get "issues/$child") || e7_unknown "could not read the unclaimed issue $child"
  seq=$(jq -er 'select(.status == "todo" and .parent == null and .claim == null) | .last_seq | select(. > 0)' <<<"$before") ||
    e7_unknown 'the take-in fixture was not an unstarted, unclaimed root'
  jq -n --arg child "$child" --arg a "$first" --arg b "$second" --argjson seq "$seq" \
    '{child:$child, parents:[$a,$b], expected_sequence:$seq}' >"$work/take-in/input.next"
  mv -- "$work/take-in/input.next" "$work/take-in/input.json"
  until_true 90 'both authentic architect writes to return' e7_takeover_replies "$first" "$second"
  cp -- "$work/take-in/$first.json" "$work/take-in/$second.json" \
    "$work/take-in/$first.exit" "$work/take-in/$second.exit" "$evidence/"
  a=$(<"$work/take-in/$first.exit") b=$(<"$work/take-in/$second.exit")
  case $a:$b in
    0:1) winner=$first loser=$second ;;
    1:0) winner=$second loser=$first ;;
    *) fail "take-in at the same issue revision returned $first=$a, $second=$b, expected a sole winner" ;;
  esac
  grep -qF ISSUE_CHANGED "$evidence/$loser.json" || fail 'the competing write did not lose at the issue revision fence'
  after=$(dispatch_get "issues/$child") || e7_unknown "could not read adopted issue $child"
  printf '%s\n' "$after" >"$evidence/$child.winning-parent.json"
  jq -e --arg winner "$winner" --argjson before "$before" '.parent == $winner and .claim == null and
    .status == "todo" and .title == $before.title and .run_epoch == $before.run_epoch' <<<"$after" >/dev/null ||
    fail 'the winning take-in started, claimed or replaced the original issue while it still waited for a slot'
  e7_assert_no_receipt "$child" unclaimed-takeover
  note "CONTROL: $loser lost at the shared issue revision while $winner changed only the parent"
  set_status "$loser" backlog
  e7_capture_turn "$child" adopted-original-work
  e7_one_grant "$child" adopted-original-work
  owner=$(architect_session "$winner") || e7_unknown "could not read the receiving architect of $winner"
  live=$(architect_session "$child") || e7_unknown "could not read the admitted child architect of $child"
  [ "$owner" != "$live" ] || fail 'the receiving architect became the child custodian'
  id=$(jq -ser --arg key "$child" '[.[] | select(.type == "issue.parent_changed" and .issue_key == $key)] |
    select(length == 1) | .[0].event_id' "$evidence/adopted-original-work.events.jsonl") ||
    fail 'the competing writes created more than one parent change'
  until_true 20 "JetStream to carry the winning parent change $id" e7_tapped "$id"
}

e7_takeover_replies() {
  [ -s "$work/take-in/$1.exit" ] && [ -s "$work/take-in/$2.exit" ]
}

run_e7_row() {
  printf '# E7 single-node admission fixture\n\nObserve the first architect turn. Do not write to the repository.\n' >"$work/e7-spec.md"
  case $expect in
    committed-rank|one-slot|grant-boundary|blocker-gap|rank-gap|local-tree|status-only|stop-at-receipt|boot-repair|overdue-deadline|wait-retains-slot|adopted-admission)
      local slots
      slots=$(e7_sql legion "select to_regclass('slot_reservations')") || e7_unknown 'could not read the daemon schema'
      [ "$slots" = slot_reservations ] || e7_unknown 'the pinned daemon build has no slot_reservations table'
      ;;
  esac
  case $expect in
    retired-routes|legacy-status-control) e7_retired_routes ;;
    committed-rank|one-slot)
      e7_tap_start
      e7_admission_row control
      e7_admission_row current
      ;;
    grant-boundary)
      e7_tap_start
      e7_grant_boundary
      ;;
    adopted-admission)
      e7_tap_start
      e7_takeover_race
      ;;
    status-only|stop-at-receipt|boot-repair)
      e7_tap_start
      case $expect in
        status-only) e7_status_only ;;
        stop-at-receipt) e7_stop_at_receipt ;;
        boot-repair) e7_boot_repair ;;
      esac
      ;;
    overdue-deadline)
      e7_tap_start
      e7_capacity_deadline
      ;;
    wait-retains-slot)
      cat >"$work/e7-wait-plan.md" <<PLAN
:::plan_task{#hold-slot steps="implementer reviewer" merges="false"}
Wait up to 120 seconds for the fixture to create $work/allow-e7-wait before declaring the wait.
Use the legion tool to declare one wait named E7 reservation retention.
Run date -u -d 'now + 90 seconds' +%FT%TZ and use that output for wake_at.
After declaring the wait, do not close, finish the task, or edit a repository.
:::
PLAN
      e7_retained_wait control
      e7_retained_wait current
      ;;
    local-tree)
      e7_install_stop_audit
      e7_tap_start
      e7_tree_row detached
      e7_tree_row current
      ;;
    blocker-gap)
      e7_tap_start
      e7_blocker_gap skip-snapshot-after-gap
      e7_blocker_gap recover
      ;;
    rank-gap)
      e7_tap_start
      e7_rank_gap skip-snapshot-after-gap
      e7_rank_gap recover
      ;;
    *) e7_unknown "no fixture for $scenario/$expect" ;;
  esac
}

e7_project_watermark() {
  local seq
  seq=$(e7_sql legion "select event_seq from engine_watermarks where project='$project'") || return 1
  [[ $seq =~ ^[0-9]+$ ]] && ((seq >= $1))
}

e7_blocker_gap() {
  local arm=$1 blocker waiting marker dropped drop_id drop_seq marker_seq
  e7_make "$arm-blocker"; blocker=$issue
  e7_make "$arm-dependent"; waiting=$issue
  e7_make "$arm-watermark"; marker=$issue
  e7_patch "$waiting" "$(jq -cn --arg b "$blocker" '{labels_add:["legion"],status:"todo",blocked_by:[$b]}')" >"$evidence/$waiting.blocked.json"
  e7_view_read "$waiting" todo "$evidence/$waiting.before-gap.json"
  jq -e '.eligible == false and .eligibility_revision > 0' "$evidence/$waiting.before-gap.json" >/dev/null ||
    fail "$waiting does not start with a read, unsatisfied blocker"
  e7_no_slot "$waiting" || fail "blocked $waiting already reserved a slot"
  stop_pid "$daemon_pid"
  daemon_pid=
  e7_gap_fault=$arm
  start_daemon
  e7_view_read "$waiting" todo "$evidence/$waiting.after-boot.json"

  e7_patch "$waiting" '{"blocked_by":[]}' >"$evidence/$waiting.unblocked.json"
  e7_events "$waiting"
  dropped=$(jq -sec --arg key "$waiting" '[.[] | select(.type == "issue.eligibility_changed" and .issue_key == $key and .payload.eligible == true)] | select(length == 1) | .[0]' \
    "$evidence/$waiting.events.jsonl") || fail 'the unblock did not commit exactly one eligible edge'
  drop_id=$(jq -er .event_id <<<"$dropped") || e7_unknown 'missing eligible edge identity'
  drop_seq=$(jq -er .event_seq <<<"$dropped") || e7_unknown 'missing eligible edge sequence'
  until_true 20 "JetStream to carry the selected eligible edge $drop_id" e7_tapped "$drop_id"
  set_status "$marker" todo
  e7_events "$marker"
  marker_seq=$(jq -ser --arg key "$marker" --argjson prior "$drop_seq" '[.[] | select(.type == "issue.status_changed" and .issue_key == $key and .payload.new_status == "todo" and .event_seq > $prior)] | select(length == 1) | .[0].event_seq' \
    "$evidence/$marker.events.jsonl") || e7_unknown 'the later bookend did not commit after the eligible edge'
  until_true 45 "daemon to reach the exact gap bookend at $marker_seq" e7_project_watermark "$marker_seq"
  e7_view "$waiting" >"$evidence/$waiting.after-gap.json" || e7_unknown "could not read the dependent $waiting after the gap"
  if [ "$arm" = skip-snapshot-after-gap ]; then
    jq -e '.eligible == false and .status == "todo"' "$evidence/$waiting.after-gap.json" >/dev/null ||
      fail 'the planted missing snapshot did not leave the dependent blocked; the red control is blind'
    e7_no_slot "$waiting" || fail 'the unobserved eligibility change nevertheless started work'
    note "CONTROL: Dispatch and JetStream have eligible event $drop_id; daemon passed bookend $marker_seq but did not admit $waiting without snapshot recovery"
  else
    jq -e --argjson revision "$(jq -er .payload.eligibility_revision <<<"$dropped")" --argjson watermark "$marker_seq" \
      '.eligible == true and .eligibility_revision == $revision and .applied_event_seq >= $watermark' \
      "$evidence/$waiting.after-gap.json" >/dev/null || fail 'the snapshot did not recover the lost eligibility at the bookend'
    e7_capture_turn "$waiting" "$arm-gap-winner"
    e7_one_grant "$waiting" "$arm-gap-winner"
  fi
  set_status "$waiting" backlog
  e7_view_read "$waiting" backlog "$evidence/$waiting.gap-stopped.json"
  until_true 45 "reservation for $waiting to clear" e7_no_slot "$waiting"
  e7_gap_fault=''
  stop_pid "$daemon_pid"
  daemon_pid=
  start_daemon
}

e7_rank_gap() {
  local arm=$1 holder older newer marker old_rank commit event sequence bookend actual wanted loser
  e7_make "$arm-rank-holder"; holder=$issue
  e7_make "$arm-rank-old"; older=$issue
  e7_make "$arm-rank-new"; newer=$issue
  e7_make "$arm-rank-bookend"; marker=$issue
  e7_start_issue "$holder"
  e7_capture_turn "$holder" "$arm-rank-holder"
  e7_start_issue "$older"
  e7_start_issue "$newer"
  e7_view_read "$older" todo "$evidence/$older.rank-before-gap.json"
  e7_view_read "$newer" todo "$evidence/$newer.rank-before-gap.json"
  e7_rank_move "$older" "$newer"
  e7_events "$arm-before-rank-gap"
  old_rank=$(jq -ser '[.[] | select(.type == "rank.committed")] | last | .payload.rank_revision' \
    "$evidence/$arm-before-rank-gap.events.jsonl") || e7_unknown 'could not read the initial committed order'
  until_true 30 "daemon to apply the initial committed rank $old_rank" e7_rank_applied "$old_rank" "$older" "$newer"
  stop_pid "$daemon_pid"
  daemon_pid=
  e7_gap_fault=$arm
  start_daemon
  e7_rank_move "$newer" "$older"
  e7_events "$arm-lost-rank"
  commit=$(jq -sec --argjson old "$old_rank" --arg first "$newer" --arg second "$older" \
    '[.[] | select(.type == "rank.committed" and .payload.rank_revision > $old and
      (.payload.ordered_keys | index($first)) != null and (.payload.ordered_keys | index($second)) != null and
      (.payload.ordered_keys | index($first)) < (.payload.ordered_keys | index($second)))] | select(length == 1) | .[0]' \
    "$evidence/$arm-lost-rank.events.jsonl") || fail 'the opposite rank did not commit exactly once'
  event=$(jq -er .event_id <<<"$commit")
  sequence=$(jq -er .event_seq <<<"$commit")
  until_true 20 "JetStream to carry the committed rank $event" e7_tapped "$event"
  set_status "$marker" todo
  e7_events "$arm-rank-bookend"
  bookend=$(jq -ser --arg key "$marker" --argjson sequence "$sequence" '[.[] | select(.issue_key == $key and
    .type == "issue.status_changed" and .payload.new_status == "todo" and .event_seq > $sequence)] | select(length == 1) | .[0].event_seq' \
    "$evidence/$arm-rank-bookend.events.jsonl") || e7_unknown 'rank-gap did not commit its later bookend'
  until_true 45 "daemon to reach the rank bookend $bookend" e7_project_watermark "$bookend"
  if [ "$arm" = skip-snapshot-after-gap ]; then
    e7_rank_applied "$old_rank" "$older" "$newer" || fail 'the fault did not leave the lost order unapplied'
    wanted=$older loser=$newer
  else
    e7_rank_applied "$(jq -er .payload.rank_revision <<<"$commit")" "$newer" "$older" ||
      fail 'the recovered rank did not put the newer issue first'
    wanted=$newer loser=$older
  fi
  set_status "$holder" backlog
  actual=$(e7_admitted_candidate "$older" "$newer") || fail 'the daemon admitted neither candidate after the rank gap'
  e7_capture_turn "$actual" "$arm-rank-gap-winner"
  e7_one_grant "$actual" "$arm-rank-gap-winner"
  [ "$actual" = "$wanted" ] || fail "actual first work was $actual, expected $wanted"
  if [ "$arm" = skip-snapshot-after-gap ]; then
    note "CONTROL: rank $event is in Dispatch and JetStream, but the older $older took first work after the gap without snapshot recovery"
  fi
  set_status "$loser" backlog
  set_status "$actual" backlog
  until_true 45 "reservation for rank-gap winner $actual to clear" e7_no_slot "$actual"
  e7_gap_fault=''
  stop_pid "$daemon_pid"
  daemon_pid=
  start_daemon
}
