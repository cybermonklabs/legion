# shellcheck shell=bash disable=SC2154 # work, evidence, case_dir, case_work, control_refs, repair_ref, launch_seconds, health_seconds, d_exit and the helpers named on the page are the driver's

aa_versions='[20261225235258,20261225235259,20261225235300,20261225235301]'

aa_cutover() {
  local present
  present=$(sql "$1" "select to_regclass('public.upgrade_cutover') is not null") || { printf 'null\n'; return 0; }
  [ "$present" = t ] || { printf '[]\n'; return 0; }
  sql "$1" "select coalesce(jsonb_agg(jsonb_build_object('state', j->'state', 'capture', j->'capture') order by j->>'state'), '[]'::jsonb)
    from (select to_jsonb(u) as j from upgrade_cutover u) s where j->>'state' <> 'reversed'" || printf 'null\n'
}

aa_holds() {
  local present
  present=$(sql "$1" "select to_regclass('public.claim_holds') is not null") || { printf 'null\n'; return 0; }
  [ "$present" = t ] || { printf '[]\n'; return 0; }
  sql "$1" "select coalesce(jsonb_agg(jsonb_build_object('token', j->'token', 'class', j->'class') order by j->>'token'), '[]'::jsonb)
    from (select to_jsonb(h) as j from claim_holds h) s where j->>'consumed_at' is null" || printf 'null\n'
}

aa_precheck() {
  local bin=$1 db=$2 listed file status=0 out err
  listed=$(has_precheck "$bin")
  if [ "$listed" != listed ]; then
    jq -cn --arg listed "$listed" '{listed: $listed}'
    return 0
  fi
  file=$(mktemp "$case_work/dsn.XXXXXX")
  dsn_of "$db" >"$file"
  out=$(clean_env "$case_work" "$bin/legion" store precheck --postgres-dsn-file "$file" --project PROOF 2>"$file.err") || status=$?
  err=$(head -c 2000 "$file.err")
  rm -f -- "$file" "$file.err"
  jq -cn --arg out "$out" --argjson exit "$status" --arg err "$err" \
    '{listed: "listed", exit: $exit, report: ($out | try fromjson catch null), stdout: $out[0:4000], stderr: $err}'
}

aa_suspended_tokens() {
  jq -c '[.readback.claims[] | select(.state == "suspended") | .token]' "$work/fixtures/proof-1.manifest.json"
}
aa_running_tokens() {
  jq -c --argjson running "$running_states" '[.readback.claims[] | select(.locator != null and (.state as $s | any($running[]; . == $s))) | .token]' \
    "$work/fixtures/proof-1.manifest.json"
}

judge_aa_applied() {
  jq -n --argjson r "$1" --argjson tokens "$2" --argjson want "$aa_versions" '
    if ($tokens | length) == 0 then null
    elif ($want - $r.schema_version.versions) != [] or $r.claims_suspended_by_column != false then null
    elif all($tokens[]; . as $t | any($r.claims[]; .token == $t and .state == "queued" and .locator == null)) then true
    else null end'
}

judge_aa_precheck() {
  jq -n --argjson p "$1" --argjson want "$aa_versions" '
    if $p == null then null
    elif $p.listed == "absent" then false
    elif $p.listed != "listed" or ($p.report | type) != "object" then null
    else [$want[] as $v | [($p.report.suspension_versions // [])[] | select(.migration == $v)][0]] as $e |
      if any($e[]; . == null) then (if $p.report.status == "unknown" then null else false end)
      elif all($e[]; .applied == true and .history == "unavailable_history") then true
      else false end end'
}

judge_aa_precheck_clean() {
  jq -n --argjson p "$1" '
    if $p == null or $p.listed != "listed" or ($p.report | type) != "object" then null
    else $p.exit == 0 and $p.report.status == "clean" end'
}

judge_aa_cutover() {
  jq -n --argjson c "$1" --argjson want "$aa_versions" '
    if $c == null then null
    elif ($c | length) != 1 or $c[0].state != "native" then false
    else all($want[]; tostring as $v | $c[0].capture[$v] == "unavailable_history") end'
}

judge_aa_queued() {
  jq -n --argjson b "$1" --argjson c "$2" --argjson r "$3" '
    def sig($o; $row): ([$o.after.claims[] | select(.token == $row.token)][0]) as $a |
      if $a == null then null else
        {state: $a.state, moved: ($a.generation - $row.generation), session: ($a.session == $row.session), locator: ($a.locator != null),
         workers: ([$o.standins[] | select(.claimToken == $row.token)] | length),
         holds: ([($o.holds // [])[] | select(.token == $row.token)] | length)} end;
    if ($b | length) == 0 or $r == null or $r.serving != true or ($r.holds | type) != "array" then null
    elif any($b[]; sig($r; .) == null) then false
    elif any($b[]; sig($r; .) as $s | $s.holds > 0 or $s.state == "suspended" or $s.state == "retired") then false
    elif $c == null or $c.serving != true then null
    elif all($b[]; sig($r; .) == sig($c; .)) then true
    else false end'
}

aa_watch() {
  local name=$1 db=$2 live=$3 began token window
  began=$SECONDS
  for token in $(jq -r '.[].token' <<<"$live"); do
    poll $((launch_seconds - (SECONDS - began))) claim_live "$name" "$token" || true
  done
  window=$(stop_window)
  sleep "$window"
  jq -cn --argjson up "$(serving "$name")" --argjson window "$window" --argjson after "$(readback_json "$db")" \
    --argjson standins "$(standins "$name")" --argjson holds "$(aa_holds "$db")" \
    '{serving: $up, watchedSeconds: $window, after: $after, standins: $standins, holds: $holds}'
}

aa_boot() {
  local name=$1 bin=$2 db=$3 live=$4
  daemon_start "$name" "$bin" "$db" PROOF
  if ! daemon_await_health "$name" "$health_seconds"; then
    jq -cn --arg e "${d_exit[$name]:-none within $health_seconds s}" --arg log "$evidence/logs/$name.log" \
      '{serving: false, unserved: "it did not serve /healthz (exit \($e)); see \($log)"}'
    daemon_stop "$name"
    return 0
  fi
  aa_watch "$name" "$db" "$live"
  daemon_stop "$name"
}

aa_apply() {
  local bin=$1 label=$2 name db live token running
  restore_copy "$evidence/fixtures/proof-1.dump" "aa_apply_$label"
  db=$copy_db
  name=$(next_name "aa_apply_$label")
  daemon_start "$name" "$bin" "$db" PROOF
  daemon_await_health "$name" "$health_seconds" || fail "the bare candidate $label did not serve /healthz on a copy of proof-1 (exit ${d_exit[$name]:-none}); see $evidence/logs/$name.log"
  running=$(aa_running_tokens)
  for token in $(jq -r '.[]' <<<"$running"); do poll "$launch_seconds" claim_live "$name" "$token" || true; done
  live=$(claims_json "$db" | jq -c --argjson t "$running" '[.[] | select(.token as $k | any($t[]; . == $k)) | select(.locator != null)]')
  printf '%s\n' "$live" >"$case_work/applied-$label.live.json"
  daemon_stop "$name"
  driven "the bare candidate $label booted on a copy of proof-1 and was stopped with SIGTERM -> exit ${d_exit[$name]}"
  "$pg_bin/pg_dump" --format=custom --no-owner --no-privileges -h "$pg_sock" -p "$pg_port" -U fixture -d "$db" \
    -f "$case_dir/applied-$label.dump" || fail "pg_dump of the copy $label applied failed"
  printf '%s\n' "$db" >"$case_work/applied-$label.db"
}

aa_story() {
  jq -r 'if . == null then "not booted" elif .serving != true then (.unserved // "it stopped serving within the window")
    else "after \(.watchedSeconds) s: \([.after.claims[] | "\(.token) \(.state) generation \(.generation)"] | join(", ")); \(.standins | length) worker(s) registered; open claim_holds \(.holds | if type == "array" then length else "unread" end)" end' <<<"$1"
}

case_already_applied() {
  local ctl cbin rbin label applied tokens live control repair p_before p_after cut ambiguous control_db repair_db
  produce proof-1
  require_build "$repair_ref" repair
  rbin=$built_dir
  if [ "${#control_refs[@]}" = 0 ]; then
    check applied-by-candidate null 'no --control-commit was given, so no bare candidate applies the lossy versions to a copy'
    return 0
  fi
  tokens=$(aa_suspended_tokens)
  observe suspended_in_proof_1 "$tokens"
  for ctl in "${control_refs[@]}"; do
    require_build "$ctl" control
    cbin=$built_dir
    label=$(jq -r .commit "$cbin/build.json" | cut -c1-12)
    aa_apply "$cbin" "$label"
    applied=$(readback_json "$(cat "$case_work/applied-$label.db")")
    observe "applied_$label" "$applied"
    check "applied-by-candidate $label" "$(judge_aa_applied "$applied" "$tokens")" \
      "the bare candidate $label booted once on a copy of proof-1: schema_version $(jq -r '"\(.schema_version.count) (newest \(.schema_version.newest))"' <<<"$applied"), claims.suspended_by present $(jq .claims_suspended_by_column <<<"$applied"); the claims proof-1 suspended now read $(jq -r --argjson t "$tokens" '[.claims[] | select(.token as $k | any($t[]; . == $k)) | "\(.token) \(.state)\(if .locator == null then " no locator" else " a locator" end)"] | join(", ")' <<<"$applied")"
    ambiguous=$(jq -c --argjson t "$tokens" '[.claims[] | select(.token as $k | any($t[]; . == $k)) | select(.state == "queued" and .locator == null)]' <<<"$applied")
    live=$(cat "$case_work/applied-$label.live.json")
    observe "live_$label" "$live"
    restore_copy "$case_dir/applied-$label.dump" "aa_control_$label"
    control_db=$copy_db
    control=$(aa_boot "$(next_name "aa_control_$label")" "$cbin" "$control_db" "$live")
    restore_copy "$case_dir/applied-$label.dump" "aa_repair_$label"
    repair_db=$copy_db
    p_before=$(aa_precheck "$rbin" "$repair_db")
    repair=$(aa_boot "$(next_name "aa_repair_$label")" "$rbin" "$repair_db" "$live")
    cut=$(aa_cutover "$repair_db")
    p_after=$(aa_precheck "$rbin" "$repair_db")
    observe "arms_$label" "$(jq -cn --argjson c "$control" --argjson r "$repair" --argjson pb "$p_before" --argjson pa "$p_after" --argjson cut "$cut" \
      '{control: $c, repair: $r, precheckBefore: $pb, precheckAfter: $pa, cutover: $cut}')"
    check "repair-serves $label" "$(jq '.serving == true' <<<"$repair")" "the repair binary on the copy $label applied: $(aa_story "$repair")"
    check "history-precheck $label" "$(judge_aa_precheck "$p_before")" \
      "legion store precheck of the repair binary on the copy before its boot: $(jq -r 'if .listed != "listed" then "the binary lists no precheck (\(.listed))" else "exit \(.exit), status \(.report.status // "unparsed"), suspension_versions \([(.report.suspension_versions // [])[] | "\(.migration) applied \(.applied) \(.history)"] | join("; "))" end' <<<"$p_before")"
    check "precheck-clean $label" "$(judge_aa_precheck_clean "$p_before")" \
      "applied history with no capture is neither a refusal nor unknown (design line 363): $(jq -r 'if .listed != "listed" then "no precheck" else "exit \(.exit), status \(.report.status // "unparsed"), findings \(.report.findings // [] | length)" end' <<<"$p_before")"
    check "history-after-boot $label" "$(judge_aa_precheck "$p_after")" \
      "legion store precheck after the repair booted: $(jq -r 'if .listed != "listed" then "no precheck" else "status \(.report.status // "unparsed"), suspension_versions \([(.report.suspension_versions // [])[] | "\(.migration) \(.history)"] | join("; "))" end' <<<"$p_after")"
    check "history-cutover $label" "$(judge_aa_cutover "$cut")" \
      "the standing upgrade_cutover rows after the boot: $(jq -c . <<<"$cut"); the design keeps current state with no capture (line 286), so the row is native and each suspension version reads unavailable_history"
    check "queued-unchanged $label" "$(judge_aa_queued "$ambiguous" "$control" "$repair")" \
      "$(jq -r 'map(.token) | join(", ")' <<<"$ambiguous") read queued with no locator on the applied copy; the repair: $(aa_story "$repair"); the second bare-candidate boot of the same copy: $(aa_story "$control")"
    check "live-kept $label" "$(judge_live_sessions "$live" "$(jq -c '.after // {claims: []}' <<<"$repair")" "$(jq -c '.standins // []' <<<"$repair")")" \
      "the live claims of the applied copy ($(jq -r 'map("\(.token) session \(.session)") | join(", ")' <<<"$live")) keep their session under the repair, each relaunch resuming it: $(jq -r '[.standins[]? | "\(.claimToken) \(.sessionId) resumed \(.resumed)"] | join(", ")' <<<"$repair")"
  done
}
