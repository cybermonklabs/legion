# shellcheck shell=bash disable=SC2154,SC2034 # work, evidence, workflow, old_ref, old_commit, repair_ref, repair_commit, health_seconds, launch_seconds, case_work, copy_db, built_dir, d_dir, d_db, d_exit, d_state, bo_state, bo_exit, bo_seconds, stop_class and the helpers named on the page are the driver's, and its helpers read workflow_dispatch_override and rig_failure_file

rsm_project=STOP
rsm_legs_written='reopen backward active-step'

rsm_issue() { case $1 in controller) printf 'STOP-1\n' ;; operator) printf 'STOP-2\n' ;; esac; }
rsm_token() { token_of "$rsm_project" "$(rsm_issue "$1")" implementer; }
rsm_kind() { case $1 in active-step) printf 'controller\n' ;; *) printf 'operator\n' ;; esac; }

rsm_controller_stop() {
  local name=$1 issue=$2 out code
  out=${d_dir[$name]}/agents-stop-$issue.json
  wfp_controller_grant "$name"
  code=$(jq -c --arg issue "$issue" '{grantId: .grantId, issue: $issue, role: "implementer"}' "${d_dir[$name]}/controller-grant.json" |
    post "$name" /legion/v1/agents/stop "$out" none) || code=000
  driven "POST /legion/v1/agents/stop {grantId: <controller grant>, issue: $issue, role: implementer} -> $code $(head -c 300 "$out")"
  [ "$code" = 200 ] || [ "$code" = 202 ] || fail "$name: POST /legion/v1/agents/stop for $issue answered $code: $(head -c 400 "$out")"
}

produce_retired_stop() {
  local bin db=v36_fx_retired_stop name=producer_retired_stop token status=0 out kind
  require_build "$old_ref" old
  bin=$built_dir
  workflow_up "$old_commit"
  workflow_project "$rsm_project"
  create_db "$db"
  daemon_start "$name" "$bin" "$db" "$rsm_project" workflow
  daemon_await_health "$name" "$health_seconds" || fail 'the old daemon with the Dispatch workflow did not serve /healthz'
  workflow_open_step "$(rsm_issue controller)" "$name"
  rsm_controller_stop "$name" "$(rsm_issue controller)"
  token=$(rsm_token controller)
  poll "$launch_seconds" claim_stopped "$name" "$token" ||
    fail "$token did not read retired with a stop time and a mark after the controller's stop: $(stop_row "$db" "$token")"
  workflow_open_step "$(rsm_issue operator)" "$name"
  token=$(rsm_token operator)
  out=${d_dir[$name]}/stop.out
  cli "$name" claims stop --claim "$token" --json >"$out" 2>&1 || status=$?
  driven "legion claims stop --claim $token --json --operator-token-file <operator token file> --port <daemon port> --wait ${launch_seconds}s -> exit $status"
  [ "$status" = 0 ] || fail "legion claims stop --claim $token exited $status: $(head -c 400 "$out")"
  poll "$launch_seconds" claim_stopped "$name" "$token" ||
    fail "$token did not read retired with a stop time and a mark: $(stop_row "$db" "$token")"
  for kind in controller operator; do
    [ "$(workflow_owns_step "$db" "$(rsm_issue "$kind")" "$(rsm_token "$kind")")" = true ] ||
      fail "after its stop, $(rsm_token "$kind") does not own the open step of $(rsm_issue "$kind"): $(workflow_steps "$db")"
  done
  daemon_stop "$name" keep-workers
  driven "SIGTERM to the old daemon -> exit ${d_exit[$name]}"
  [ "${d_exit[$name]}" = 0 ] || fail "the old daemon exited ${d_exit[$name]} on SIGTERM"
  dump_fixture retired-stop "$db"
  write_manifest retired-stop "$db" "$bin" "$rsm_project" "$evidence/fixtures/retired-stop.dump" \
    "$(jq -cn --arg state "${d_state[$name]}" --argjson steps "$(workflow_steps "$db")" \
      --argjson controller "$(stop_row "$db" "$(rsm_token controller)")" --argjson operator "$(stop_row "$db" "$(rsm_token operator)")" \
      '{producer_state_dir: $state, steps: $steps, stopped: {controller: $controller, operator: $operator}}')"
}

rsm_issue_status() { sql "$1" "select coalesce((select to_jsonb(i)->>'status' from issues i where i.key = '$(sql_text "$2")'), '')"; }
rsm_status_is() { [ "$(rsm_issue_status "${d_db[$1]}" "$2")" = "$3" ]; }

rsm_act_reopen() {
  local name=$1 issue=$2 d code
  d=${d_dir[$name]}
  code=$(workflow_person PATCH "/api/v1/issues/$issue" '{"status":"done"}' "$d/done-$issue.json")
  driven "Dispatch PATCH /api/v1/issues/$issue {status: done} as the person -> $code"
  [ "$code" = 200 ] || fail "Dispatch answered PATCH /api/v1/issues/$issue {status: done} $code: $(head -c 300 "$d/done-$issue.json")"
  poll "$launch_seconds" rsm_status_is "$name" "$issue" 'done' ||
    fail "the daemon did not read $issue done within $launch_seconds s: $(wfp_issue_row "${d_db[$name]}" "$issue")"
  jq -cn --arg k "$issue" '{key: $k}' >"$d/issue-$issue.json"
  workflow_plan "$issue" "$name"
  workflow_gate "$issue" "$name"
}

rsm_act_backward() {
  local name=$1 issue=$2 d arch code
  d=${d_dir[$name]}
  arch=$(token_of "$rsm_project" "$issue" architect)
  await_running "$name" "$arch"
  workflow_grant "$name" "$issue" "$arch" "$d/backward-grant.json"
  code=$(jq -c --arg i "$issue" '{grantId, issue: $i, task: "a", to: "implementing", returnTo: 1,
    reason: "The implementation step must run again."}' "$d/backward-grant.json" |
    post "$name" /legion/v1/phase/backward "$d/backward-$issue.json" none) || code=000
  driven "POST /legion/v1/phase/backward {grantId: <architect grant>, issue: $issue, task: a, to: implementing, returnTo: 1, reason: <text>} -> $code $(head -c 300 "$d/backward-$issue.json")"
  [ "$code" = 200 ] || fail "$name: POST /legion/v1/phase/backward for $issue answered $code: $(head -c 400 "$d/backward-$issue.json")"
}

rsm_act() {
  local leg=$1 name=$2 issue=$3 why status=0 db before position
  db=${d_db[$name]}
  before=$(workflow_steps "$db")
  position=$(outbox_position "$db")
  why=$( (rig_failure_file='' && "rsm_act_${leg}" "$name" "$issue") 2>&1 >/dev/null) || status=$?
  jq -cn --arg leg "$leg" --argjson status "$status" --arg why "$why" --argjson b "$before" --argjson a "$(workflow_steps "$db")" \
    --argjson p "$position" --argjson q "$(outbox_position "$db")" \
    '{action: $leg, done: ($status == 0), why: (if $status == 0 then null else $why[-600:] end),
      stepsBefore: $b, stepsAfter: $a, outboxBefore: $p, outboxAfter: $q}'
}

rsm_watch() {
  local name=$1 db=$2 token=$3 row=$4 at=$5 window
  window=$(stop_window)
  sleep "$window"
  stop_held_observed "$name" "$db" "$token" "$row" |
    jq -c --arg at "$at" --argjson w "$window" --arg launches "$(launches_for "$name" "$(claim_row "$db" "$token")")" \
      --argjson steps "$(workflow_steps "$db")" '. + {at: $at, watchedSeconds: $w, launches: $launches, steps: $steps}'
}

rsm_link_old_build() {
  local home=$work/workflow-build-${old_commit:0:12}
  [ -e "$home" ] || ln -s "$work/workflow" "$home"
}

rsm_leg_run() {
  local leg=$1 role=$2 out=$3 kind issue token commit bin db row label port name again at act='null' acted='null' restart='null' retry='null' o
  kind=$(rsm_kind "$leg")
  issue=$(rsm_issue "$kind")
  token=$(rsm_token "$kind")
  if [ "$role" = control ]; then
    require_build "$old_ref" old
    commit=$old_commit
  else
    require_build "$repair_ref" repair
    commit=$repair_commit
  fi
  bin=$built_dir
  rsm_link_old_build
  restore_copy "$evidence/fixtures/retired-stop.dump" "rsm_${leg//-/_}_$role"
  db=$copy_db
  row=$(stop_row "$db" "$token")
  o=$(jq -cn --arg leg "$leg" --arg role "$role" --arg commit "$commit" --arg issue "$issue" --arg token "$token" --arg db "$db" --argjson before "$row" \
    '{leg: $leg, role: $role, commit: $commit, issue: $issue, token: $token, database: $db, before: $before}')
  label=$(next_name "rsm_${role}")
  port=$( (rig_failure_file='' && workflow_rollout_dispatch "$commit" "$label" >&2 && printf '%s\n' "$workflow_rollout_port") 2>>"$case_work/rollout.err") || port=''
  if [ -z "$port" ]; then
    jq -c --arg why "$(tail -c 600 "$case_work/rollout.err" 2>/dev/null)" '. + {unserved: "the Dispatch of \(.commit) did not serve a copy of the Dispatch database: \($why)"}' <<<"$o" >"$out"
    return 0
  fi
  workflow_dispatch_override=$port
  o=$(jq -c --arg label "$label" --argjson port "$port" --arg log "$evidence/logs/${label}_dispatch.log" '. + {dispatch: {label: $label, port: $port, log: $log}}' <<<"$o")
  name=$(next_name "rsm_${role}")
  boot_observe "$name" "$bin" "$db" "$rsm_project" workflow
  o=$(jq -c --arg state "$bo_state" --arg exit "$bo_exit" --argjson seconds "$bo_seconds" --arg log "$evidence/logs/$name.log" \
    '. + {bootState: $state, bootExit: (if $exit == "" then null else ($exit | tonumber) end), bootSeconds: $seconds, daemonLogs: [$log]}' <<<"$o")
  if [ "$bo_state" != served ]; then
    daemon_stop "$name"
    o=$(jq -c --arg refusal "$(refusal_line "$name" "$issue" "$stop_class")" --argjson kept "$(stop_kept "$db" "$token")" \
      '. + {refusalLine: (if $refusal == "" then null else $refusal end), stopKept: $kept}' <<<"$o")
    workflow_rollout_stop "$label"
    printf '%s\n' "$o" >"$out"
    return 0
  fi
  at=$(rsm_watch "$name" "$db" "$token" "$row" boot)
  if [ "$leg" != active-step ]; then
    act=$(rsm_act "$leg" "$name" "$issue")
    acted=$(rsm_watch "$name" "$db" "$token" "$row" action)
  fi
  daemon_stop "$name"
  again=$(next_name "rsm_${role}_restart")
  daemon_start "$again" "$bin" "$db" "$rsm_project" workflow
  o=$(jq -c --arg log "$evidence/logs/$again.log" '.daemonLogs += [$log]' <<<"$o")
  if daemon_await_health "$again" "$health_seconds"; then
    restart=$(rsm_watch "$again" "$db" "$token" "$row" restart)
    retry=$(retry_once "$again" "$token" "$row")
  else
    restart=$(jq -cn --arg e "${d_exit[$again]:-timeout}" '{unserved: "the daemon did not serve again on the same store (exit \($e))"}')
  fi
  daemon_stop "$again"
  workflow_rollout_stop "$label"
  jq -c --argjson at "$at" --argjson act "$act" --argjson acted "$acted" --argjson restart "$restart" --argjson retry "$retry" \
    '. + {atBoot: $at, action: $act, afterAction: $acted, afterRestart: $restart, retry: $retry}' <<<"$o" >"$out"
}

rsm_leg() {
  local leg=$1 role=$2 out=$case_work/legs/$1.$2.json status
  mkdir -p "$case_work/legs"
  [ ! -f "$out" ] || return 0
  set +e
  (
    set -e
    rig_failure_file=''
    reset_daemons
    trap stop_case_daemons EXIT
    rsm_leg_run "$leg" "$role" "$out"
  )
  status=$?
  set -e
  [ -f "$out" ] || jq -cn --arg leg "$leg" --arg role "$role" --arg why "the leg stopped at status $status before it judged; see the run log" \
    '{leg: $leg, role: $role, unserved: $why}' >"$out"
  cp "$out" "$evidence/cases/retired-stop-marked/leg-$leg-$role.json"
}

judge_rsm_leg() {
  jq -n --argjson o "$1" '
    def j: if type == "object" and (.judge | type) == "boolean" then .judge else null end;
    if ($o | type) != "object" or $o.bootState != "served" then null
    elif $o.action != null and $o.action.done != true then null
    else [($o.atBoot | j), (if $o.action == null then true else ($o.afterAction | j) end), ($o.afterRestart | j)] as $js |
      if any($js[]; . == false) then false elif all($js[]; . == true) then true else null end end'
}

judge_rsm_sees() {
  jq -n --argjson o "$1" '
    ($o.retry // null) as $r |
    if $r == null or $r.answer != "accepted" or ($r.after | type) != "object" then null
    elif ($r.standins | length) > 0 and $r.after.generation != $o.before.generation then true
    else null end'
}

judge_rsm_control() {
  local held sees
  held=$(judge_rsm_leg "$1")
  sees=$(judge_rsm_sees "$1")
  if [ "$held" = true ] && [ "$sees" = true ]; then printf 'true\n'; else printf 'null\n'; fi
}

judge_rsm_no_route() {
  if ! [[ $1 =~ ^[0-9]+$ ]]; then printf 'null\n'; elif [ "$1" -gt 0 ]; then printf 'false\n'; elif [ "$2" = true ]; then printf 'true\n'; else printf 'null\n'; fi
}

rsm_story() {
  jq -r '
    def seen: if . == null then "not watched" elif .unserved then .unserved
      else "\(.watchedSeconds) s later \(.after | if . == null then "no row" else "\(.state), generation \(.generation), \(if .locator == null then "no locator" else "a locator" end), mark \(.retired_at_write_mark // "none"), last start row \(.last_start_row // 0)" end), \(.standins | length) worker(s), stop on record \(.stopKept), \(.launches): \(.judge)" end;
    if .unserved then .unserved
    elif .bootState != "served" then "the daemon did not serve (\(.bootState), exit \(.bootExit)): its log \(.refusalLine // "names no stop"), the stop kept \(.stopKept)"
    else "at boot \(.atBoot | seen)\(if .action == null then "" else "; \(.action.action) \(if .action.done then "done (outbox \(.action.outboxBefore) -> \(.action.outboxAfter))" else "did not take: \(.action.why)" end), then \(.afterAction | seen)" end); after a restart \(.afterRestart | seen)\(if .retry == null then "" else "; then legion claims retry --claim \(.retry.answer): \(.retry.standins | length) worker(s), generation \(.retry.after.generation // "unread"), runs once \(.retry.judge)" end)" end' <<<"$1"
}

rsm_what() {
  case $1 in
    reopen) printf '%s\n' "an issue reopen (Dispatch PATCH status done, then todo, a new plan and gate) of STOP-2, whose implementer legion claims stop stopped while it owned the open step" ;;
    backward) printf '%s\n' "an architect's phase return (POST /legion/v1/phase/backward to implementing, returnTo 1) on STOP-2, whose implementer legion claims stop stopped while it owned the open step" ;;
    active-step) printf '%s\n' "STOP-1, whose implementer the controller stopped (POST /legion/v1/agents/stop) while it owned the open step of a running tree" ;;
  esac
}

rsm_leg_checks() {
  local leg=$1 control repair cheld
  control=$(cat "$case_work/legs/$leg.control.json")
  repair=$(cat "$case_work/legs/$leg.repair.json")
  cheld=$(judge_rsm_control "$control")
  check "retired-stop-control $leg" "$cheld" \
    "on the old daemon, $(rsm_what "$leg"): $(rsm_story "$control"); the judge must see the stop kept at each point and see the relaunch that legion claims retry makes" "$control"
  if [ "$cheld" = true ]; then
    check "retired-stop $leg" "$(judge_rsm_leg "$repair")" "on the repair $(jq -r .commit <<<"$repair" | cut -c1-12), $(rsm_what "$leg"): $(rsm_story "$repair")" "$repair"
    check "explicit-newer-start $leg" "$(jq '.retry.judge // null' <<<"$repair")" \
      "legion claims retry --claim, written after the stop, runs once on the repair after the restart: $(rsm_story "$repair")" "$(jq -c '.retry // null' <<<"$repair")"
  else
    check "retired-stop $leg" null "the old-daemon control did not hold, so the repair is not judged on this leg: $(rsm_story "$repair")" "$repair"
  fi
}

rsm_route_count() {
  local f n=0 readable=false
  for f in "$@"; do
    [ -r "$f" ] || continue
    readable=true
    n=$((n + $(grep -c 'NO_ROUTE' "$f" || true)))
  done
  printf '%s %s\n' "$n" "$readable"
}

rsm_route_check() {
  local leg logs=() count readable
  for leg in $rsm_legs_written; do
    mapfile -t -O "${#logs[@]}" logs < <(jq -r '(.daemonLogs // [])[], (.dispatch.log // empty)' "$case_work/legs/$leg.repair.json" 2>/dev/null)
  done
  read -r count readable < <(rsm_route_count ${logs[@]+"${logs[@]}"})
  check repair-dispatch-routes "$(judge_rsm_no_route "$count" "$readable")" \
    "the repair's daemons and the Dispatch of the repair commit log NO_ROUTE $count time(s) over ${#logs[@]} log(s) (read: $readable); a route the repair calls that its Dispatch lacks answers 404 NO_ROUTE" \
    "$(printf '%s\n' ${logs[@]+"${logs[@]}"} | jq -Rsc 'split("\n") | map(select(. != ""))')"
}

case_retired_stop_marked() {
  local leg
  if [ -z "$workflow" ]; then
    check retired-stop-marked null 'the run was not given --workflow, so no Dispatch workflow runs and no step is open'
    return 0
  fi
  produce retired-stop
  observe retired_stop_store "$(jq -c '{stopped, steps}' "$work/fixtures/retired-stop.manifest.json" 2>/dev/null || echo null)"
  for leg in $rsm_legs_written; do
    rsm_leg "$leg" control
    rsm_leg "$leg" repair
    rsm_leg_checks "$leg"
  done
  rsm_route_check
}
