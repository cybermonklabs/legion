# shellcheck shell=bash disable=SC2154,SC2034 # work, evidence, workflow, the refs, the bo_* outcome, rig_failure_file, workflow_dispatch_override and the helpers are the driver's and v36-workflow.sh's

plans_carried_what='a running plan whose step form current intake refuses (task a, steps="implementer tester"): it keeps going after the upgrade, carried by the task-workflow import (design line 275)'
plans_unstarted_what='an unstarted task with no implementer (task b, steps="tester", needs a): the workflow adds the implementer when its plan is carried (design line 276)'
plans_returned_what='work a tester returned to place 1 (verdict fail, returnTo 1): the returned attempt maps to the equivalent task, and its report and the evidence of the attempt before it are carried (design line 274)'
plans_sections_what='an old one-task plan with two sections outside any task block: the carried plan names the same document version, and the document keeps its sections (design line 277, first half)'
plans_joined_what='a plan whose task runs a tester and a reviewer together (steps="implementer tester+reviewer"): the old daemon refuses it at registration, so no store holds a task whose saved start waited for a join (the ruling on design lines 276 and 409)'

judge_plans_joined() {
  jq -n --argjson r "$1" '
    if $r == null or $r.register == null then null
    elif $r.register.code == "200" then false
    elif $r.register.code == "409" and (($r.register.answer | objects | .code) // "") == "PLAN_REFUSED" then ($r.togetherSteps == 0 and $r.plans == 0)
    else null end'
}

plans_received_jq='def received: .imported != null and .imported.receipt == true and .imported.imported_at != null;'

plans_received() { jq -n --argjson o "$1" "$plans_received_jq"' $o | received'; }

judge_plans_carried() {
  jq -n --argjson o "$1" "$plans_received_jq"'
    if $o == null then null elif $o | received | not then false else $o.implementerRunning == true end'
}

judge_plans_unstarted() {
  jq -n --argjson o "$1" "$plans_received_jq"'
    if $o == null then null elif ($o | received | not) or $o.workflow == null then false
    else ([$o.imported.tasks[]? | select(.legacy_task == "b") | .id] | unique) as $b |
      (($b | length) > 0 and any($o.workflow.tasks[]?; .role == "implementer"
        and ((.id as $i | $b | index($i)) != null or (.key as $k | $b | index($k)) != null or ((.serves // "") as $s | $b | index($s)) != null))) as $added |
      if $added then true elif ($o.bStarts | type) != "array" or ($o.bStarts | length) == 0 then null else false end end'
}

plans_unstarted_wait='the repair adds the implementer of a task when the task is ready to start or its plan is carried to a new generation (f93a51ade6a556c9ec9b8a8b4f154ef80e296bff:packages/daemon/internal/workflow/tasks.go:96-97, f93a51ade6a556c9ec9b8a8b4f154ef80e296bff:packages/daemon/internal/workflow/plan.go:162-174), and a task has started only when step_starts holds a row of it (f93a51ade6a556c9ec9b8a8b4f154ef80e296bff:packages/daemon/internal/record/plan.go:698); task b needs task a, so until task b starts no implementer is owed yet and the leg reads UNKNOWN'

plans_task_starts() {
  local have
  have=$(workflow_tables "$1" step_starts) || { printf 'null\n'; return 0; }
  if ! workflow_has_table "$have" step_starts; then
    printf 'null\n'
    return 0
  fi
  sql "$1" "select coalesce(jsonb_agg(to_jsonb(s) - 'payload'), '[]'::jsonb) from step_starts s
    where s.issue = '$(sql_text "$2")' and s.task = '$(sql_text "$3")'" 2>/dev/null || printf 'null\n'
}

judge_plans_returned() {
  jq -n --argjson o "$1" "$plans_received_jq"'
    if $o == null then null elif $o | received | not then false
    else ($o.imported.payload.attempts // []) as $a |
      [$a[] | select(.legacy_task == "a" and .legacy_place == 1 and .current)] as $now |
      ($now | length) == 1 and any($a[]; .id == $now[0].previous_attempt and .legacy_task == "a" and .legacy_place == 1 and .report != null)
        and any($a[]; .legacy_task == "a" and .legacy_place == 2 and .report != null) end'
}

judge_plans_sections() {
  jq -n --argjson o "$1" "$plans_received_jq"'
    if $o == null or $o.want == null or $o.want.artifact.id == null or $o.want.artifact.version == null or $o.want.sha256 == null
      or ($o.want.sections | length? // 0) == 0 then null
    elif ($o | received | not) or $o.workflow == null or $o.document == null then false
    else $o.workflow.plan.artifact_id == $o.want.artifact.id and $o.workflow.plan.version == $o.want.artifact.version
      and $o.document.sha256 == $o.want.sha256 and $o.document.sectionsOutsideTaskBlocks == $o.want.sections end'
}

plans_want() {
  jq -c '.readback.after // null | if . == null then null
    else {artifact: .artifact, sha256: .document.sha256, sections: .document.sectionsOutsideTaskBlocks} end' <<<"$1"
}

plans_story() {
  jq -r '"import \(if .imported == null then "absent" else "receipt \(.imported.receipt), imported at \(.imported.imported_at // "never")" end); implementer running \(.implementerRunning // "not read"); Dispatch workflow \(if .workflow == null then "unread (\(.workflowCode // "no answer"))" else "\(.workflow.tasks | length? // 0) task(s), \(.workflow.attempts | length? // 0) attempt(s), plan \(.workflow.plan.artifact_id // "none") v\(.workflow.plan.version // "none")" end)"' <<<"$1"
}

plans_issue_read() {
  local issue have
  issue=$(sql_text "$2")
  have=$(workflow_tables "$1" task_workflow_imports) || return 1
  if ! workflow_has_table "$have" task_workflow_imports; then
    printf '\n'
    return 0
  fi
  sql "$1" "select (select jsonb_build_object('tasks', j->'tasks', 'payload', j->'payload',
    'receipt', coalesce(j->'receipt', 'null'::jsonb) <> 'null'::jsonb, 'imported_at', j->'imported_at')
    from (select to_jsonb(i) as j from task_workflow_imports i) s where j->>'issue' = '$issue')"
}

plans_imported() {
  local db=$1 issue
  shift
  for issue in "$@"; do
    [ "$(plans_received "$(jq -cn --argjson i "$(plans_issue_read "$db" "$issue")" '{imported: $i}')")" = true ] || return 1
  done
}

plans_workflow() {
  local out code
  out=$case_work/workflow-$1.json
  code=$(workflow_person GET "/api/v2/issues/$1/workflow" '' "$out")
  if [ "$code" = 200 ] && jq -e 'type == "object"' "$out" >/dev/null 2>&1; then
    jq -c . "$out"
  else
    printf 'null\n'
  fi
  printf '%s\n' "$code" >"$out.code"
}

plans_document() {
  local out code
  out=$case_work/document-$1-$2.json
  code=$(workflow_person GET "/api/v1/artifacts/$1/versions/$2" '' "$out")
  if [ "$code" = 200 ] && jq -e -j '.markdown | strings' "$out" >"$out.markdown" 2>/dev/null; then
    wfp_plan_shape "$out.markdown" | jq -c --arg code "$code" '{code: $code} + .'
  else
    printf 'null\n'
  fi
}

plans_observe() {
  local name=$1 db=$2 row=$3 issue token running workflow
  issue=$(jq -r .issue <<<"$row")
  token=$(jq -r '.tokens[0] // empty' <<<"$row")
  running=null
  if [ -n "$token" ]; then
    if claim_running "$name" "$token"; then running=true; else running=false; fi
  fi
  workflow=$(plans_workflow "$issue")
  jq -cn --arg issue "$issue" --argjson i "$(plans_issue_read "$db" "$issue")" --argjson w "$workflow" --argjson r "$running" \
    --arg code "$(cat "$case_work/workflow-$issue.json.code" 2>/dev/null)" --argjson b "$(plans_task_starts "$db" "$issue" b)" \
    '{issue: $issue, imported: $i, workflow: $w, workflowCode: $code, implementerRunning: $r, bStarts: $b}'
}

plans_unmade() {
  local named
  for named in plans-carried plans-unstarted plans-returned plans-sections plans-joined-ruling; do
    check "$named" null "the plans store was not made: $1"
  done
}

case_plans() {
  local m=$evidence/fixtures/plans.manifest.json id row dump project rbin db name rollout='' issues=() token obs want doc verdict
  local -A plan_rows=() plan_seen=()
  if [ -z "$workflow" ]; then
    plans_unmade 'the run was not given --workflow'
    return 0
  fi
  if ! (
    rig_failure_file=''
    external_produce plans
  ); then
    plans_unmade "$(cat "$work/fixtures/plans.failed" 2>/dev/null || echo 'see the run log')"
    return 0
  fi
  for id in unstarted one-task returned joined; do
    plan_rows[$id]=$(ext_row plans "$id")
  done
  observe 'producer rows' "$(for id in unstarted one-task returned joined; do printf '%s\n' "${plan_rows[$id]}"; done | jq -sc .)"
  if [ "$(jq -r .status <<<"${plan_rows[joined]}")" = observed ]; then
    check plans-joined-ruling "$(judge_plans_joined "$(jq -c .readback.after <<<"${plan_rows[joined]}")")" \
      "$plans_joined_what: $(jq -c '.readback.after | {register, togetherSteps, plans}' <<<"${plan_rows[joined]}")" "$(jq -c .readback.after <<<"${plan_rows[joined]}")"
  else
    check plans-joined-ruling "$(judge_plans_joined "$(jq -c '.readback.after // null' <<<"${plan_rows[joined]}")")" \
      "the producer row did not form: $(jq -r '.reason // "no reason given"' <<<"${plan_rows[joined]}")"
  fi
  dump=$evidence/fixtures/$(jq -r .dump.file "$m")
  project=$(jq -r .project "$m")
  require_build "$repair_ref" repair
  rbin=$built_dir
  rollout=$( (rig_failure_file='' && workflow_rollout_dispatch "$repair_commit" pl >&2 && printf '%s\n' "$workflow_rollout_port") 2>>"$case_work/rollout.err") || rollout=''
  if [ -z "$rollout" ]; then
    for id in plans-carried plans-unstarted plans-returned plans-sections; do
      check "$id" null "no Dispatch of $repair_commit served a copy of the old Dispatch database, so the repair is not judged: $(tail -n 3 "$case_work/rollout.err" | paste -sd ' ')"
    done
    return 0
  fi
  workflow_dispatch_override=$rollout
  observe 'rollout dispatch' "$(jq -cn --arg c "$repair_commit" --argjson p "$rollout" --arg log "$evidence/logs/pl_dispatch.log" '{commit: $c, port: $p, log: $log}')"
  restore_copy "$dump" pl_new
  db=$copy_db
  name=$(next_name pl_new)
  boot_observe "$name" "$rbin" "$db" "$project" workflow
  for id in unstarted one-task returned; do
    [ "$(jq -r .status <<<"${plan_rows[$id]}")" != observed ] || issues+=("$(jq -r .issue <<<"${plan_rows[$id]}")")
  done
  if [ "$bo_state" = served ]; then
    [ "${#issues[@]}" = 0 ] || poll "$launch_seconds" plans_imported "$db" "${issues[@]}" || true
    token=$(jq -r '.tokens[0] // empty' <<<"${plan_rows[unstarted]}")
    [ -z "$token" ] || poll "$launch_seconds" claim_running "$name" "$token" || true
    for id in unstarted one-task returned; do
      [ "$(jq -r .status <<<"${plan_rows[$id]}")" = observed ] || continue
      plan_seen[$id]=$(plans_observe "$name" "$db" "${plan_rows[$id]}")
    done
  fi
  observe 'repair boot' "$(jq -cn --arg s "$bo_state" --arg e "$bo_exit" --argjson t "$bo_seconds" --arg log "$evidence/logs/$name.log" '{state: $s, exit: $e, seconds: $t, daemonLog: $log}')"
  if [ -n "${plan_seen[one-task]:-}" ]; then
    want=$(plans_want "${plan_rows[one-task]}")
    doc=$(plans_document "$(jq -r '.artifact.id // empty' <<<"$want")" "$(jq -r '.artifact.version // empty' <<<"$want")")
    plan_seen[one-task]=$(jq -c --argjson want "$want" --argjson doc "$doc" '. + {want: $want, document: $doc}' <<<"${plan_seen[one-task]}")
  fi
  daemon_stop "$name"
  workflow_rollout_stop pl
  if [ "$bo_state" != served ]; then
    for id in plans-carried plans-unstarted plans-returned plans-sections; do
      check "$id" false "the repaired daemon did not serve the plans store: $bo_state, exit ${bo_exit:-none}; see $evidence/logs/$name.log"
    done
    return 0
  fi
  for id in unstarted one-task returned; do
    [ -n "${plan_seen[$id]:-}" ] || continue
    observe "repair $id" "${plan_seen[$id]}"
  done
  if [ -n "${plan_seen[unstarted]:-}" ]; then
    obs=${plan_seen[unstarted]}
    check plans-carried "$(judge_plans_carried "$obs")" "$plans_carried_what: $(plans_story "$obs")" "$(jq -c '{issue, imported: (.imported | if . == null then null else {receipt, imported_at} end), implementerRunning}' <<<"$obs")"
    verdict=$(judge_plans_unstarted "$obs")
    check plans-unstarted "$verdict" "$plans_unstarted_what: $(plans_story "$obs"); task b's ids in the import: $(jq -c '[.imported.tasks[]? | select(.legacy_task == "b") | {id, role}]' <<<"$obs"); the workflow's tasks: $(jq -c '[.workflow.tasks[]? | {id, key, role, serves}]' <<<"$obs"); task b's step_starts rows: $(jq -c '.bStarts | if type == "array" then length else "unread" end' <<<"$obs")$([ "$verdict" != null ] || printf '; %s' "$plans_unstarted_wait")"
  else
    check plans-carried null "the producer did not make the unstarted row: $(jq -r '.reason // "no reason given"' <<<"${plan_rows[unstarted]}")"
    check plans-unstarted null "the producer did not make the unstarted row: $(jq -r '.reason // "no reason given"' <<<"${plan_rows[unstarted]}")"
  fi
  if [ -n "${plan_seen[returned]:-}" ]; then
    obs=${plan_seen[returned]}
    check plans-returned "$(judge_plans_returned "$obs")" "$plans_returned_what: $(plans_story "$obs"); attempts of task a: $(jq -c '[.imported.payload.attempts[]? | select(.legacy_task == "a") | {id, legacy_place, current, previous_attempt, report: (.report != null)}]' <<<"$obs")"
  else
    check plans-returned null "the producer did not make the returned row: $(jq -r '.reason // "no reason given"' <<<"${plan_rows[returned]}")"
  fi
  if [ -n "${plan_seen[one-task]:-}" ]; then
    obs=${plan_seen[one-task]}
    check plans-sections "$(judge_plans_sections "$obs")" "$plans_sections_what: $(plans_story "$obs"); want $(jq -c .want <<<"$obs"), Dispatch's document $(jq -c .document <<<"$obs")"
  else
    check plans-sections null "the producer did not make the one-task row: $(jq -r '.reason // "no reason given"' <<<"${plan_rows[one-task]}")"
  fi
}
