# shellcheck shell=bash disable=SC2154,SC2034 # work, evidence, workflow, old_ref, old_commit, repair_ref, repair_commit, health_seconds, launch_seconds, case_work, copy_db, built_dir, d_dir, d_db, d_exit, d_state, bo_state, bo_exit, bo_seconds, stop_class and the helpers named on the page are the driver's, and its helpers read workflow_dispatch_override and rig_failure_file

rsm_project=STOP
rsm_legs_written='reopen backward active-step new-task resume engine-retry'

rsm_issue() { case $1 in controller) printf 'STOP-1\n' ;; operator) printf 'STOP-2\n' ;; passed) printf 'STOP-3\n' ;; esac; }
rsm_token() { token_of "$rsm_project" "$(rsm_issue "$1")" implementer; }
rsm_kind() { case $1 in active-step | resume) printf 'controller\n' ;; backward) printf 'passed\n' ;; *) printf 'operator\n' ;; esac; }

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
  : >"$work/fixtures/retired-stop.passed.failed"
  if (
    rig_failure_file=$work/fixtures/retired-stop.passed.failed
    rsm_produce_passed "$name" "$db"
  ); then
    rm -f "$work/fixtures/retired-stop.passed.failed"
  else
    [ -s "$work/fixtures/retired-stop.passed.failed" ] || printf 'its steps stopped before they named why; see the run log\n' >"$work/fixtures/retired-stop.passed.failed"
  fi
  daemon_stop "$name" keep-workers
  driven "SIGTERM to the old daemon -> exit ${d_exit[$name]}"
  [ "${d_exit[$name]}" = 0 ] || fail "the old daemon exited ${d_exit[$name]} on SIGTERM"
  dump_fixture retired-stop "$db"
  write_manifest retired-stop "$db" "$bin" "$rsm_project" "$evidence/fixtures/retired-stop.dump" \
    "$(jq -cn --arg state "${d_state[$name]}" --argjson steps "$(workflow_steps "$db")" \
      --argjson controller "$(stop_row "$db" "$(rsm_token controller)")" --argjson operator "$(stop_row "$db" "$(rsm_token operator)")" \
      --argjson passed "$(stop_row "$db" "$(rsm_token passed)")" --arg passedWhy "$(cat "$work/fixtures/retired-stop.passed.failed" 2>/dev/null)" \
      '{producer_state_dir: $state, steps: $steps, stopped: {controller: $controller, operator: $operator, passed: $passed},
        passed: (if $passedWhy == "" then {made: true} else {made: false, why: $passedWhy} end)}')"
}

rsm_produce_passed() {
  local name=$1 db=$2 issue token tester answer out status=0
  issue=$(rsm_issue passed)
  token=$(rsm_token passed)
  tester=$(token_of "$rsm_project" "$issue" tester)
  workflow_open_step "$issue" "$name"
  answer=$(workflow_report "$name" "$issue")
  driven "the implementer of $issue reports: $(jq -c '{code, commit, pull, branch}' <<<"$answer")"
  [ "$(jq -r .code <<<"$answer")" = 200 ] || fail "the old daemon answered the implementer report of $issue $(jq -c '{code, answer}' <<<"$answer")"
  spawn_at["$tester"]=$EPOCHREALTIME
  await_running "$name" "$tester"
  poll "$launch_seconds" workflow_task_taken "$db" "$tester" || fail "$tester did not take its phase task within $launch_seconds s"
  out=${d_dir[$name]}/stop-$issue.out
  cli "$name" claims stop --claim "$token" --json >"$out" 2>&1 || status=$?
  driven "legion claims stop --claim $token --json, after its step passed and while the tester runs -> exit $status"
  [ "$status" = 0 ] || fail "legion claims stop --claim $token after its step passed exited $status: $(head -c 400 "$out")"
  poll "$launch_seconds" claim_stopped "$name" "$token" ||
    fail "$token did not read retired with a stop time and a mark after its step passed: $(stop_row "$db" "$token")"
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
  local name=$1 issue=$2 d code tester file
  d=${d_dir[$name]}
  [ ! -s "$work/fixtures/retired-stop.passed.failed" ] || fail "the store holds no $issue whose implementer passed its step: $(cat "$work/fixtures/retired-stop.passed.failed")"
  rsm_architect_grant "$name" "$issue" "$d/backward-grant.json"
  code=$(jq -c --arg i "$issue" '{grantId, issue: $i, task: "a", to: "implementing", returnTo: 1,
    reason: "The implementation step must run again."}' "$d/backward-grant.json" |
    post "$name" /legion/v1/phase/backward "$d/backward-architect-$issue.json" none) || code=000
  driven "POST /legion/v1/phase/backward as the architect {grantId: <architect grant>, issue: $issue, task: a, to: implementing, returnTo: 1, reason: <text>} -> $code $(head -c 300 "$d/backward-architect-$issue.json")"
  [ "$code" != 200 ] || return 0
  tester=$(token_of "$rsm_project" "$issue" tester)
  await_running "$name" "$tester"
  file=$(workflow_standin "$name" "$tester")
  [ -n "$file" ] || fail "$name: no stand-in of $tester wrote its registration"
  workflow_grant_of "$name" "$issue" "$file" "$d/backward-tester-grant.json"
  code=$(jq -c --arg i "$issue" '{grantId, issue: $i, task: "a", to: "implementing", returnTo: 1,
    reason: "The implementation step must run again."}' "$d/backward-tester-grant.json" |
    post "$name" /legion/v1/phase/backward "$d/backward-tester-$issue.json" none) || code=000
  driven "POST /legion/v1/phase/backward as the tester, whose step task a stands at {grantId: <tester grant>, issue: $issue, task: a, to: implementing, returnTo: 1, reason: <text>} -> $code $(head -c 300 "$d/backward-tester-$issue.json")"
  [ "$code" = 200 ] || fail "$name: POST /legion/v1/phase/backward for $issue answered $code as the architect and as the tester: $(head -c 400 "$d/backward-tester-$issue.json")"
}

rsm_architect_grant() {
  local name=$1 issue=$2 out=$3 arch
  arch=$(token_of "$rsm_project" "$issue" architect)
  await_running "$name" "$arch"
  workflow_grant "$name" "$issue" "$arch" "$out"
}

rsm_second_plan=':::plan_task{#a steps="implementer tester"}
Make the change the issue asks for.
:::

:::plan_task{#b steps="implementer tester"}
Make a second change the issue asks for.
:::
'

rsm_act_new_task() {
  local name=$1 issue=$2 d code plan
  d=${d_dir[$name]}
  rsm_architect_grant "$name" "$issue" "$d/new-task-grant.json"
  code=$(workflow_person POST "/api/v1/issues/$issue/artifacts" "$(jq -cn --arg c "$rsm_second_plan" '{name: "plan.md", content: $c}')" "$d/plan2-$issue.json")
  plan=$(jq -r '.artifact.id // ""' "$d/plan2-$issue.json")
  driven "Dispatch POST /api/v1/issues/$issue/artifacts {name: plan.md, content: <plan with tasks a and b, both stepping implementer then tester>} as the person -> $code $plan"
  [ "$code" = 201 ] && [ -n "$plan" ] || fail "Dispatch answered the second plan upload of $issue $code: $(head -c 300 "$d/plan2-$issue.json")"
  code=$(jq -c --arg i "$issue" --arg a "$plan" '{grantId, issue: $i, artifactId: $a, version: 2}' "$d/new-task-grant.json" |
    post "$name" /legion/v1/plans/register "$d/register-plan2-$issue.json" none) || code=000
  driven "POST /legion/v1/plans/register {grantId: <architect grant>, issue: $issue, artifactId: $plan, version: 2} -> $code $(head -c 300 "$d/register-plan2-$issue.json")"
  [ "$code" = 200 ] || fail "$name: register_plan version 2 of $issue answered $code: $(head -c 400 "$d/register-plan2-$issue.json")"
}

rsm_act_resume() {
  local name=$1 issue=$2 d code
  d=${d_dir[$name]}
  wfp_controller_grant "$name"
  code=$(jq -c --arg issue "$issue" '{grantId: .grantId, issue: $issue, role: "implementer"}' "$d/controller-grant.json" |
    post "$name" /legion/v1/agents/resume "$d/agents-resume-$issue.json" none) || code=000
  driven "POST /legion/v1/agents/resume {grantId: <controller grant>, issue: $issue, role: implementer} -> $code $(head -c 300 "$d/agents-resume-$issue.json")"
  case $code in
    200 | 202 | 409) ;;
    *) fail "$name: POST /legion/v1/agents/resume for $issue answered $code: $(head -c 400 "$d/agents-resume-$issue.json")" ;;
  esac
}

rsm_act_engine_retry() {
  local name=$1 issue=$2 d code
  d=${d_dir[$name]}
  wfp_controller_grant "$name"
  code=$(jq -c --arg issue "$issue" '{grantId: .grantId, issue: $issue, role: "implementer"}' "$d/controller-grant.json" |
    post "$name" /legion/v1/agents/retry "$d/agents-retry-$issue.json" none) || code=000
  driven "POST /legion/v1/agents/retry {grantId: <controller grant>, issue: $issue, role: implementer}, naming no claim -> $code $(head -c 300 "$d/agents-retry-$issue.json")"
  case $code in
    200 | 202 | 409) ;;
    *) fail "$name: POST /legion/v1/agents/retry for $issue answered $code: $(head -c 400 "$d/agents-retry-$issue.json")" ;;
  esac
}

rsm_act() {
  local leg=$1 name=$2 issue=$3 why status=0 db before position cmds
  db=${d_db[$name]}
  before=$(workflow_steps "$db")
  position=$(outbox_position "$db")
  cmds=$(mktemp "$case_work/legs/commands.XXXXXX")
  why=$( (rig_failure_file='' command_log=$cmds && "rsm_act_${leg//-/_}" "$name" "$issue") 2>&1 >/dev/null) || status=$?
  jq -cn --arg leg "$leg" --argjson status "$status" --arg why "$why" --argjson b "$before" --argjson a "$(workflow_steps "$db")" \
    --argjson p "$position" --argjson q "$(outbox_position "$db")" --rawfile cmds "$cmds" \
    '{action: $leg, done: ($status == 0), why: (if $status == 0 then null else $why[-600:] end),
      commands: ($cmds | split("\n") | map(select(. != ""))), stepsBefore: $b, stepsAfter: $a, outboxBefore: $p, outboxAfter: $q}'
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
    else "at boot \(.atBoot | seen)\(if .action == null then "" else "; \(.action.action) \(if .action.done then "done (outbox \(.action.outboxBefore) -> \(.action.outboxAfter); \((.action.commands // []) | map(.[0:240]) | join(" | ")))" else "did not take: \(.action.why)" end), then \(.afterAction | seen)" end); after a restart \(.afterRestart | seen)\(if .retry == null then "" else "; then legion claims retry --claim \(.retry.answer): \(.retry.standins | length) worker(s), generation \(.retry.after.generation // "unread"), runs once \(.retry.judge)" end)" end' <<<"$1"
}

rsm_what() {
  case $1 in
    reopen) printf '%s\n' "an issue reopen (Dispatch PATCH status done, then todo, a new plan and gate) of STOP-2, whose implementer legion claims stop stopped while it owned the open step" ;;
    backward) printf '%s\n' "a phase return (POST /legion/v1/phase/backward to implementing, returnTo 1 of task a, by the architect or else by the tester whose step the task stands at) on STOP-3, whose implementer passed its step and was then stopped by legion claims stop while the tester ran" ;;
    active-step) printf '%s\n' "STOP-1, whose implementer the controller stopped (POST /legion/v1/agents/stop) while it owned the open step of a running tree" ;;
    new-task) printf '%s\n' "a new task for the implementer role (the architect registers plan version 2 of STOP-2 with a second task b, stepping implementer then tester), on STOP-2, whose implementer legion claims stop stopped" ;;
    resume) printf '%s\n' "a resume that names the issue and the role, not the claim (POST /legion/v1/agents/resume by the controller) of STOP-1, whose implementer the controller stopped" ;;
    engine-retry) printf '%s\n' "a retry that names the issue and the role and no claim (the controller's POST /legion/v1/agents/retry) of STOP-2, whose implementer legion claims stop stopped; the architect's POST /legion/v1/phase/retry is no route of the repair (410 ROUTE_REMOVED)" ;;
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
  for leg in $1; do
    mapfile -t -O "${#logs[@]}" logs < <(jq -r '(.daemonLogs // [])[], (.dispatch.log // empty)' "$case_work/legs/$leg.repair.json" 2>/dev/null)
  done
  read -r count readable < <(rsm_route_count ${logs[@]+"${logs[@]}"})
  check repair-dispatch-routes "$(judge_rsm_no_route "$count" "$readable")" \
    "the repair's daemons and the Dispatch of the repair commit log NO_ROUTE $count time(s) over ${#logs[@]} log(s) (read: $readable); a route the repair calls that its Dispatch lacks answers 404 NO_ROUTE" \
    "$(printf '%s\n' ${logs[@]+"${logs[@]}"} | jq -Rsc 'split("\n") | map(select(. != ""))')"
}

rsm_precheck() {
  local bin db file text status=0
  require_build "$repair_ref" repair
  bin=$built_dir
  restore_copy "$evidence/fixtures/retired-stop.dump" rsm_precheck
  db=$copy_db
  file=$(mktemp "$work/dsn.XXXXXX")
  printf '%s\n' "$(dsn_of "$db")" >"$file"
  text=$(clean_env "$work" "$bin/legion" store precheck --postgres-dsn-file "$file" --project "$rsm_project" 2>"$case_work/precheck.stderr") || status=$?
  rm -f "$file"
  driven "legion store precheck --postgres-dsn-file <file> --project $rsm_project of $(jq -r .commit "$bin/build.json") on a copy of the store before any boot -> exit $status"
  jq -cn --arg text "$text" --argjson exit "$status" --arg stderr "$(head -c 2000 "$case_work/precheck.stderr")" --arg commit "$(jq -r .commit "$bin/build.json")" \
    --arg p "$rsm_project" --argjson versions "$(versions_summary "$db")" '
    ($text | try fromjson catch null) as $r |
    {commit: $commit, command: "legion store precheck --postgres-dsn-file <file> --project \($p)", exit: $exit, schemaVersion: $versions,
      report: (if ($r | type) == "object" then $r else null end), output: (if ($r | type) == "object" then null else $text[0:4000] end),
      stderr: (if $stderr == "" then null else $stderr end),
      status: (if ($r | type) == "object" then $r.status else null end),
      stopMarked: (if ($r | type) == "object" then [$r | .. | objects | select(tostring | test("claim\\.retired\\.stop_marked"))
        | select([.[] | select(type == "object" or type == "array") | tostring | test("claim\\.retired\\.stop_marked")] | any | not)] else null end)}'
}

rsm_precheck_story() {
  jq -r 'if .report == null then "the precheck of \(.commit[0:12]) printed no report (exit \(.exit)): \(.output // "" | .[0:600]) \(.stderr // "" | .[0:300])"
    else "the precheck of \(.commit[0:12]) on the store before the conversion (schema \(.schemaVersion.count) versions, newest \(.schemaVersion.newest)) answered \(.status) (exit \(.exit)); class claim.retired.stop_marked \(if (.stopMarked | length) > 0 then "named in: \(.stopMarked | tostring | .[0:1500])" else "named nowhere" end)" end' <<<"$1"
}

rsm_selected_legs() {
  local asked=${V36_FORWARD_REPAIR_RSM_LEGS:-$rsm_legs_written} leg
  for leg in ${asked//,/ }; do
    [[ " $rsm_legs_written " == *" $leg "* ]] || fail "V36_FORWARD_REPAIR_RSM_LEGS names a leg this case does not have (legs: $rsm_legs_written)"
    printf '%s\n' "$leg"
  done
}

case_retired_stop_marked() {
  local leg legs
  if [ -z "$workflow" ]; then
    check retired-stop-marked null 'the run was not given --workflow, so no Dispatch workflow runs and no step is open'
    return 0
  fi
  produce retired-stop
  observe retired_stop_store "$(jq -c '{stopped, steps}' "$work/fixtures/retired-stop.manifest.json" 2>/dev/null || echo null)"
  rsm_precheck >"$case_work/precheck.json" || jq -cn '{report: null, exit: null, commit: "", output: "the precheck step stopped; see the run log"}' >"$case_work/precheck.json"
  cp "$case_work/precheck.json" "$evidence/cases/retired-stop-marked/precheck.json"
  observe precheck_verdict "$(cat "$case_work/precheck.json")"
  note "  finding precheck-verdict: $(rsm_precheck_story "$(cat "$case_work/precheck.json")")"
  legs=$(rsm_selected_legs | paste -sd ' ')
  for leg in $legs; do
    rsm_leg "$leg" control
    rsm_leg "$leg" repair
    rsm_leg_checks "$leg"
  done
  rsm_route_check "$legs"
}
