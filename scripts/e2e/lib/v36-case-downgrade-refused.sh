# shellcheck shell=bash disable=SC2154 # work, evidence, case_dir, case_work, workflow, old_commit, old_ref, repair_ref, health_seconds, d_exit, pg_bin, pg_sock, pg_port and the helpers named on the page are the driver's

dg_pause_condition='an open pause holds the controller'

dg_listed() {
  local help status=0
  help=$(clean_env "$case_dir" "$1/legion" store --help 2>&1) || status=$?
  if grep -q '^  legion store' <<<"$help" && grep -qE "^  $2( |\$)" <<<"$help"; then
    printf 'listed\n'
  elif clean_env "$case_dir" "$1/legion" version >/dev/null 2>&1; then
    printf 'absent\n'
  else
    printf 'unknown: legion store --help exited %s and legion version failed\n' "$status"
  fi
}

dg_store() {
  local bin=$1 sub=$2 db=$3 listed file status=0 out err
  shift 3
  listed=$(dg_listed "$bin" "$sub")
  if [ "$listed" != listed ]; then
    jq -cn --arg listed "$listed" '{listed: $listed}'
    return 0
  fi
  file=$(mktemp "$case_work/dsn.XXXXXX")
  dsn_of "$db" >"$file"
  out=$(clean_env "$case_work" "$bin/legion" store "$sub" --postgres-dsn-file "$file" --project PROOF "$@" 2>"$file.err") || status=$?
  err=$(head -c 2000 "$file.err")
  rm -f -- "$file" "$file.err"
  driven "legion store $sub --postgres-dsn-file <file naming $db> --project PROOF $* -> exit $status: ${out:0:300}"
  jq -cn --arg out "$out" --argjson exit "$status" --arg err "$err" \
    '{listed: "listed", exit: $exit, report: ($out | try fromjson catch null), stdout: $out[0:4000], stderr: $err}'
}

dg_read() {
  local db=$1 dump sha versions leaders pauses present
  dump=$(mktemp "$case_work/dump.XXXXXX")
  if "$pg_bin/pg_dump" --format=plain --no-owner --no-privileges -h "$pg_sock" -p "$pg_port" -U fixture -d "$db" -f "$dump" 2>>"$evidence/logs/downgrade-dumps.log"; then
    sha=$(awk '!/^\\(un)?restrict /' "$dump" | sha256sum | cut -d' ' -f1)
  else
    sha=''
  fi
  rm -f -- "$dump"
  versions=$(sql "$db" "select coalesce(jsonb_agg(to_jsonb(v) order by v.version), '[]'::jsonb) from schema_version v") || versions=null
  leaders=$(leaders_json "$db") || leaders=null
  present=$(sql "$db" "select to_regclass('public.project_pauses') is not null") || present=''
  case $present in
    t) pauses=$(sql "$db" "select coalesce(jsonb_agg(jsonb_build_object('by', j->'by_kind', 'holdsController', j->'holds_controller', 'ended', j->'ended_at' <> 'null'::jsonb)), '[]'::jsonb)
         from (select to_jsonb(p) as j from project_pauses p) s") || pauses=null ;;
    f) pauses='[]' ;;
    *) pauses=null ;;
  esac
  jq -cn --arg sha "$sha" --argjson v "$versions" --argjson l "$leaders" --argjson p "$pauses" '
    {dumpSha: (if $sha == "" then null else $sha end), versions: $v,
     epochs: (if $l == null then null else $l | map({project, epoch}) end), pauses: $p}'
}

judge_dg_control() {
  jq -n --argjson c "$1" '
    if $c == null or $c.result == null then null
    elif $c.result.listed == "absent" then false
    elif $c.result.listed != "listed" or ($c.result.report | type) != "object" then null
    else $c.result.exit == 0 and $c.result.report.status == "downgraded" end'
}

judge_dg_refuses() {
  jq -n --argjson p "$1" --argjson c "$2" --arg cond "$dg_pause_condition" '
    if $p == null or $p.result == null then null
    elif $p.result.listed == "absent" then false
    elif $p.result.listed != "listed" or ($p.result.report | type) != "object" then null
    elif ($p.before.pauses | type) != "array" or ([$p.before.pauses[] | select(.ended == false and .holdsController == true)] | length) == 0 then null
    elif $p.result.exit != 2 or $p.result.report.status != "refused"
      or (any($p.result.report.findings[]?; (.condition // "") | startswith($cond)) | not) then false
    elif $c == null or $c.result == null or $c.result.exit != 0 then null
    else true end'
}

judge_dg_unchanged() {
  jq -n --argjson p "$1" '
    if $p == null or $p.before == null or $p.after == null then null
    elif any($p.before, $p.after; .dumpSha == null or .versions == null or .epochs == null) then null
    else $p.before.dumpSha == $p.after.dumpSha and $p.before.versions == $p.after.versions and $p.before.epochs == $p.after.epochs end'
}

dg_arm() {
  local rbin=$1 db=$2 retire before result after
  retire=$(dg_store "$rbin" retire-writer "$db")
  before=$(dg_read "$db")
  result=$(dg_store "$rbin" downgrade "$db" --to 6ca8f1c4)
  after=$(dg_read "$db")
  jq -cn --argjson r "$retire" --argjson b "$before" --argjson res "$result" --argjson a "$after" \
    '{retire: $r, before: $b, result: $res, after: $a}'
}

dg_story() {
  jq -r '"retire-writer exit \(.retire.exit // .retire.listed); downgrade --to 6ca8f1c4 \(if .result.listed != "listed" then "not listed (\(.result.listed))" else "exit \(.result.exit), status \(.result.report.status // "unread"), findings \([.result.report.findings[]? | .condition[0:120]] | join("; "))" end); open pauses before \([.before.pauses[]? | select(.ended == false) | "\(.by) holds_controller \(.holdsController)"] | join(", ")); dump \(if .before.dumpSha == .after.dumpSha then "unchanged" else "changed" end), version rows \(if .before.versions == .after.versions then "unchanged" else "changed" end), epochs \(.before.epochs) -> \(.after.epochs)"' <<<"$1"
}

case_downgrade_refused() {
  local obin rbin db old conv name base control paused status=0 said
  if [ -z "$workflow" ]; then
    check downgrade-refuses null "the run was not given --workflow: the repair opens a pause only with the Dispatch workflow (f93a51ade6a556c9ec9b8a8b4f154ef80e296bff packages/daemon/internal/api/pause.go:214-217), so no store with an open new operator pause was made"
    return 0
  fi
  require_build "$old_ref" old
  obin=$built_dir
  require_build "$repair_ref" repair
  rbin=$built_dir
  command_log=$case_dir/downgrade.commands
  : >"$command_log"
  workflow_up "$old_commit"
  db=$(next_db downgrade)
  create_db "$db"
  old=$(next_name dg_old)
  daemon_start "$old" "$obin" "$db" PROOF workflow
  daemon_await_health "$old" "$health_seconds" || fail "the old daemon with the Dispatch workflow did not serve /healthz on a new store"
  daemon_stop "$old"
  conv=$(next_name dg_convert)
  daemon_start "$conv" "$rbin" "$db" PROOF workflow
  daemon_await_health "$conv" "$health_seconds" || fail "the repair binary did not serve /healthz on the old store (exit ${d_exit[$conv]:-none}); see $evidence/logs/$conv.log"
  daemon_stop "$conv"
  base=$case_work/converted.dump
  "$pg_bin/pg_dump" --format=custom --no-owner --no-privileges -h "$pg_sock" -p "$pg_port" -U fixture -d "$db" -f "$base" ||
    fail "pg_dump of the converted store failed"
  restore_copy "$base" dg_control
  control=$(dg_arm "$rbin" "$copy_db")
  observe control "$control"
  check control-downgrades "$(judge_dg_control "$control")" "the same converted store with no pause: $(dg_story "$control")"
  restore_copy "$base" dg_paused
  name=$(next_name dg_pause)
  daemon_start "$name" "$rbin" "$copy_db" PROOF workflow
  daemon_await_health "$name" "$health_seconds" || fail "the repair binary did not serve /healthz on the copy it pauses (exit ${d_exit[$name]:-none})"
  said=$(cli "$name" project pause --reason 'v36 forward repair: a new operator pause before the downgrade' 2>&1) || status=$?
  driven "legion project pause --reason <fixture reason> --operator-token-file <operator token file> --port <daemon port> -> exit $status: ${said:0:300}"
  daemon_stop "$name"
  paused=$(dg_arm "$rbin" "$copy_db")
  paused=$(jq -c --argjson exit "$status" --arg said "${said:0:400}" '. + {pause: {exit: $exit, said: $said}}' <<<"$paused")
  observe paused "$paused"
  check downgrade-refuses "$(judge_dg_refuses "$paused" "$control")" \
    "legion project pause on the repair -> exit $status (${said:0:160}); then $(dg_story "$paused"); the downgrade must refuse, naming the open pause that holds the controller (design line 318)"
  check downgrade-writes-nothing "$(judge_dg_unchanged "$paused")" \
    "the logical dump, the version rows and the epochs across the refused downgrade: $(dg_story "$paused")"
}
