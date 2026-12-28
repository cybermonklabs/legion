# shellcheck shell=bash disable=SC2154,SC2034 # work, evidence, workflow, the refs, the bo_* outcome, rig_failure_file, workflow_dispatch_override and the helpers are the driver's and v36-workflow.sh's

reports_resend_what='a worker report that Dispatch accepted before the old daemon committed it, sent again by the worker: the repaired daemon takes the resend, applies the local fact once, and Dispatch keeps the one record it holds (design lines 259-261, 268)'
reports_missing_what='a worker report that Dispatch accepted before the old daemon committed it, with no resend: the attempt stays open and the daemon reports the report accepted by Dispatch without local completion (design lines 262, 268)'

judge_report_resend() {
  jq -n --argjson o "$1" '
    def n: if type == "array" then length else 0 end;
    def relaunched: $o.capturedGeneration != null and $o.resendGeneration != null and $o.capturedGeneration != $o.resendGeneration;
    def unscoped: ((($o.answer | objects | .code) // "") as $c | $c == "HANDOFF_NO_RUN" or $c == "GRANT_REVOKED");
    if $o == null or ($o.sent != true and $o.refused != true) then null
    elif $o.refused == true then (if relaunched then null else false end)
    elif ($o.code | tostring | test("^2[0-9][0-9]$")) | not then (if relaunched and unscoped then null else false end)
    elif $o.before.dispatch == null or $o.after.dispatch == null or $o.after.record == null then null
    else ($o.after.record.processed | n) as $applied | ($o.after.record.staged | n) as $staged |
      ([$o.after.record.staged[]? | select(.forwarded)] | length) as $forwarded |
      if ($o.after.dispatch | length) != ($o.before.dispatch | length) then false
      elif $applied == 1 and $staged == 0 then true
      elif $applied == 0 and $staged == 1 and $forwarded == 1 then true
      elif $applied == 0 and $staged == 1 then null
      else false end end'
}

judge_report_missing() {
  jq -n --argjson o "$1" '
    def n: if type == "array" then length else 0 end;
    if $o == null or $o.reported == null or $o.after.dispatch == null or $o.after.record == null or $o.baseline == null then null
    else (($o.after.record.processed | n) == 0 and ($o.after.record.staged | n) == 0
      and ($o.after.dispatch | length) == $o.baseline + 1) as $open |
      ($o.reported and $open) end'
}

reports_story() {
  jq -r '(if .capturedGeneration != null and .resendGeneration != null and .capturedGeneration != .resendGeneration
      then "; the claim ran at generation \(.resendGeneration), not the captured \(.capturedGeneration): this rig relaunches the worker, which a real upgrade adopts in place" else "" end) as $gen |
    if .sent != true then "no resend was taken: \(.why // "see the observation")\($gen)"
    else "the resend as the \(.credential) credential answered \(.code) (\((.answer | objects | .code) // "no code")); completion events \(.after.record.processed | length? // "unread"), staged reports \(.after.record.staged | length? // "none"), forwarded \([.after.record.staged[]? | select(.forwarded)] | length); Dispatch records \(.before.dispatch | length? // "unread") before and \(.after.dispatch | length? // "unread") after\($gen)" end' <<<"$1"
}

reports_missing_story() {
  jq -r '"\(.watchedSeconds) s after /healthz the log \(if .reported then "names" elif .reported == false then "does not name" else "could not be read for" end) \(.issue) as a report accepted by Dispatch without local completion; completion events \(.after.record.processed | length? // "unread"), staged reports \(.after.record.staged | length? // "none"), Dispatch records \(.after.dispatch | length? // "unread") (\(.baseline // "unread") before the report)"' <<<"$1"
}

reports_settled() {
  workflow_report_read "$1" "$2" 2>/dev/null | jq -e '(.processed | length? // 0) > 0 or any(.staged[]?; .forwarded)' >/dev/null
}

reports_generation() { jq -c --arg t "$2" 'first(.claims[]? | select(.token == $t) | .generation) // null' <<<"$1"; }

reports_resend_observe() {
  local name=$1 db=$2 row=$3 issue token request kind file out err code tries='[]' result='' captured now_record
  local before_dispatch after_record after_dispatch
  issue=$(jq -r .issue <<<"$row")
  token=$(jq -r '.tokens[0]' <<<"$row")
  request=$(jq -c .detail.request <<<"$row")
  captured=$(reports_generation "$(jq -c '.readback.after.record // {}' <<<"$row")" "$token")
  before_dispatch=$(workflow_handoffs "$issue")
  poll "$launch_seconds" claim_running "$name" "$token" || true
  now_record=$(workflow_report_read "$db" "$issue" 2>/dev/null) || now_record=null
  for kind in relaunched original; do
    case $kind in
      relaunched) file=$(workflow_standin "$name" "$token") ;;
      original) file=$(jq -r '.detail.standin // empty' <<<"$row") ;;
    esac
    [ -n "$file" ] && [ -r "$file" ] || continue
    out=$case_work/resend-$name-$kind.json err=$case_work/resend-$name-$kind.err
    if ! code=$( (rig_failure_file='' && workflow_complete "$name" "$issue" "$token" "$out" "$request" "$file") 2>"$err"); then
      tries=$(jq -c --arg k "$kind" --arg why "$(tail -n 1 "$err")" '. + [{credential: $k, grant: "refused", why: $why}]' <<<"$tries")
      continue
    fi
    if [[ $code == 2[0-9][0-9] ]]; then
      poll 120 reports_settled "$db" "$issue" || true
      sleep 15
    fi
    after_record=$(workflow_report_read "$db" "$issue" 2>/dev/null) || after_record=null
    after_dispatch=$(workflow_handoffs "$issue")
    result=$(jq -cn --arg issue "$issue" --arg c "$kind" --arg code "$code" --arg answer "$(head -c 2000 "$out" 2>/dev/null)" \
      --arg session "$(jq -r .sessionId "$file")" --argjson nr "$now_record" --argjson bd "$before_dispatch" \
      --argjson ar "$after_record" --argjson ad "$after_dispatch" --argjson captured "$captured" \
      --argjson resend "$(reports_generation "$now_record" "$token")" \
      '{sent: true, issue: $issue, credential: $c, session: $session, code: $code, answer: ($answer | try fromjson catch $answer),
        capturedGeneration: $captured, resendGeneration: $resend, before: {record: $nr, dispatch: $bd}, after: {record: $ar, dispatch: $ad}}')
    [[ $code != 2[0-9][0-9] ]] || break
    tries=$(jq -c --arg k "$kind" --arg code "$code" --argjson r "$result" '. + [{credential: $k, code: $code, answer: (($r.answer | objects | .code) // $r.answer)}]' <<<"$tries")
  done
  if [ -n "$result" ]; then
    jq -c --argjson tries "$tries" '. + {tries: $tries}' <<<"$result"
  elif [ "$(jq length <<<"$tries")" = 0 ]; then
    jq -cn '{sent: false, why: "no stand-in registration of the implementer was found, relaunched or original"}'
  else
    jq -cn --argjson tries "$tries" --argjson captured "$captured" --argjson resend "$(reports_generation "$now_record" "$token")" \
      '{sent: false, refused: true, why: "the daemon refused a grant to every credential of the claim", tries: $tries,
        capturedGeneration: $captured, resendGeneration: $resend}'
  fi
}

reports_named() {
  local log=$evidence/logs/$1.log
  [ -r "$log" ] || { printf 'null\n'; return 0; }
  if grep -i 'without local completion' "$log" | grep -qF "$2"; then printf 'true\n'; else printf 'false\n'; fi
}

reports_missing_observe() {
  local name=$1 db=$2 row=$3 issue window record dispatch
  issue=$(jq -r .issue <<<"$row")
  window=$(stop_window)
  sleep "$window"
  record=$(workflow_report_read "$db" "$issue" 2>/dev/null) || record=null
  dispatch=$(workflow_handoffs "$issue")
  jq -cn --arg issue "$issue" --argjson w "$window" --argjson reported "$(reports_named "$name" "$issue")" \
    --argjson baseline "$(jq '.detail.handoffs | length?' <<<"$row")" --argjson r "$record" --argjson d "$dispatch" \
    '{issue: $issue, watchedSeconds: $w, reported: $reported, baseline: $baseline, after: {record: $r, dispatch: $d}}'
}

reports_unmade() {
  check report-resend null "the store holding $reports_resend_what was not made: $1"
  check report-missing null "the store holding $reports_missing_what was not made: $1"
}

case_reports() {
  local m=$evidence/fixtures/reports.manifest.json row_r row_m dump project obin rbin db name control repair missing rollout=''
  if [ -z "$workflow" ]; then
    reports_unmade 'the run was not given --workflow'
    return 0
  fi
  if ! (
    rig_failure_file=''
    external_produce reports
  ); then
    reports_unmade "$(cat "$work/fixtures/reports.failed" 2>/dev/null || echo 'see the run log')"
    return 0
  fi
  row_r=$(ext_row reports resend)
  row_m=$(ext_row reports missing)
  observe 'producer rows' "$(jq -cn --argjson r "$row_r" --argjson m "$row_m" '{resend: $r, missing: $m}')"
  dump=$evidence/fixtures/$(jq -r .dump.file "$m")
  project=$(jq -r .project "$m")
  require_build "$old_ref" old
  obin=$built_dir
  require_build "$repair_ref" repair
  rbin=$built_dir
  rollout=$( (rig_failure_file='' && workflow_rollout_dispatch "$repair_commit" rp >&2 && printf '%s\n' "$workflow_rollout_port") 2>>"$case_work/rollout.err") || rollout=''
  if [ "$(jq -r .status <<<"$row_r")" = observed ]; then
    restore_copy "$dump" rp_old
    db=$copy_db
    name=$(next_name rp_old)
    daemon_start "$name" "$obin" "$db" "$project" workflow
    if daemon_await_health "$name" "$health_seconds"; then
      control=$(reports_resend_observe "$name" "$db" "$row_r")
    else
      control=$(jq -cn --arg e "${d_exit[$name]:-timeout}" '{sent: false, why: "the old daemon did not serve the copy (exit \($e))"}')
    fi
    daemon_stop "$name"
    control=$(jq -c --arg log "$evidence/logs/$name.log" '. + {daemonLog: $log}' <<<"$control")
    if [ "$(judge_report_resend "$control")" = true ]; then
      check report-resend-control true "on a copy the old daemon took $reports_resend_what: $(reports_story "$control")" "$control"
    else
      check report-resend-control null "the old daemon did not take the resend on a copy, so the repair is not judged: $(reports_story "$control")" "$control"
    fi
  else
    control=null
    check report-resend-control null "the producer did not make the resend row: $(jq -r '.reason // "no reason given"' <<<"$row_r")"
  fi
  if [ -z "$rollout" ]; then
    check report-resend null "no Dispatch of $repair_commit served a copy of the old Dispatch database, so the repair is not judged: $(tail -n 3 "$case_work/rollout.err" | paste -sd ' ')"
    check report-missing null "no Dispatch of $repair_commit served a copy of the old Dispatch database, so the repair is not judged"
    return 0
  fi
  workflow_dispatch_override=$rollout
  observe 'rollout dispatch' "$(jq -cn --arg c "$repair_commit" --argjson p "$rollout" --arg log "$evidence/logs/rp_dispatch.log" '{commit: $c, port: $p, log: $log}')"
  restore_copy "$dump" rp_new
  db=$copy_db
  name=$(next_name rp_new)
  boot_observe "$name" "$rbin" "$db" "$project" workflow
  missing=null repair=null
  if [ "$bo_state" = served ]; then
    [ "$(jq -r .status <<<"$row_m")" != observed ] || missing=$(reports_missing_observe "$name" "$db" "$row_m")
    [ "$(judge_report_resend "$control")" != true ] || repair=$(reports_resend_observe "$name" "$db" "$row_r")
  fi
  daemon_stop "$name"
  workflow_rollout_stop rp
  observe 'repair boot' "$(jq -cn --arg s "$bo_state" --arg e "$bo_exit" --argjson t "$bo_seconds" --arg log "$evidence/logs/$name.log" '{state: $s, exit: $e, seconds: $t, daemonLog: $log}')"
  if [ "$bo_state" != served ]; then
    check report-resend false "the repaired daemon did not serve the store that holds $reports_resend_what: $bo_state, exit ${bo_exit:-none}; see $evidence/logs/$name.log"
    check report-missing false "the repaired daemon did not serve the store that holds $reports_missing_what: $bo_state, exit ${bo_exit:-none}"
    return 0
  fi
  if [ "$repair" = null ]; then
    check report-resend null "the old-daemon control did not hold, so the resend on the repair is not judged; see report-resend-control"
  else
    check report-resend "$(judge_report_resend "$repair")" "$reports_resend_what: $(reports_story "$repair")" "$repair"
  fi
  if [ "$missing" = null ]; then
    check report-missing null "the producer did not make the missing-resend row: $(jq -r '.reason // "no reason given"' <<<"$row_m")"
  else
    check report-missing "$(judge_report_missing "$missing")" "$reports_missing_what: $(reports_missing_story "$missing")" "$missing"
  fi
}
