#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
all_cases=(contracts normal-start released-control preserve stopped-claim census)
argv=()

usage() {
  cat <<'EOF'
usage: scripts/e2e/v36-forward-repair.sh --old-commit REV --repair-commit REV --repair-expects refuse|convert|loss
         [--control-commit REV]... [--contract REV=N]... [--fixtures DIR]...
         --pg-bin DIR [--evidence DIR] [--cases CASE,CASE,...] [--keep] [--workflow [--gh PATH] [--class-commit REV]]

Each value can come from the environment instead, as a daemon-go-job.sh script step passes no argument:
V36_FORWARD_REPAIR_OLD, V36_FORWARD_REPAIR_REPAIR, V36_FORWARD_REPAIR_REPAIR_EXPECTS,
V36_FORWARD_REPAIR_CONTROL, V36_FORWARD_REPAIR_CONTRACT and V36_FORWARD_REPAIR_FIXTURES (entries separated by ;),
V36_FORWARD_REPAIR_PG_BIN, V36_FORWARD_REPAIR_EVIDENCE, V36_FORWARD_REPAIR_CASES, V36_FORWARD_REPAIR_KEEP,
V36_FORWARD_REPAIR_WORKFLOW (true turns the flag on, false or empty leaves it off), V36_FORWARD_REPAIR_GH and
V36_FORWARD_REPAIR_CLASS. A flag given wins over its variable. --evidence defaults to a new directory
$TMPDIR/v36-forward-repair-evidence.XXXXXX (/tmp without TMPDIR), which the run log names.

cases: contracts, normal-start, released-control, preserve, stopped-claim, census (default: all of them)
exit: 0 when every selected case is PASS, 1 when any is FAIL or UNKNOWN, 2 for a usage error
EOF
}
usage_error() {
  printf 'v36-forward-repair: %s\n' "$1" >&2
  usage >&2
  exit 2
}

old_ref='' repair_ref='' pg_bin='' evidence='' cases_arg='' keep='' repair_expects='' workflow='' gh_bin='' class_ref=''
control_refs=() contract_args=() fixture_dirs=() selected=()
env_one() {
  [[ $2 != *$'\n'* ]] || usage_error "$1 takes one line, not a value holding a newline"
}
env_list() {
  env_one "$1" "$2"
  [[ $2 != ';'* && $2 != *';' && $2 != *';;'* ]] || usage_error "$1 holds an empty entry"
}
env_switch() {
  case $2 in
    true) printf '1\n' ;;
    '' | false) ;;
    *) usage_error "$1 takes true or false (the value is not shown)" ;;
  esac
}
parse_args() {
  local name each known raw
  local -a asked raw_fixtures=()
  while [ "$#" -gt 0 ]; do
    case $1 in
      --keep) keep=1; shift; continue ;;
      --workflow) workflow=1; shift; continue ;;
      -h | --help) usage; exit 0 ;;
      --old-commit | --repair-commit | --control-commit | --contract | --fixtures | --pg-bin | --evidence | --cases | --repair-expects | --gh | --class-commit)
        [ "$#" -ge 2 ] && [ -n "$2" ] || usage_error "$1 needs a value" ;;
      -*) usage_error "unknown argument: $1" ;;
      *) usage_error 'the driver takes no positional argument (the value is not shown)' ;;
    esac
    [[ $2 != *$'\n'* ]] || usage_error "$1 takes one line, not a value holding a newline"
    case $1 in
      --old-commit) [ -z "$old_ref" ] || usage_error '--old-commit is given twice'; old_ref=$2 ;;
      --repair-commit) [ -z "$repair_ref" ] || usage_error '--repair-commit is given twice'; repair_ref=$2 ;;
      --control-commit) control_refs+=("$2") ;;
      --contract) contract_args+=("$2") ;;
      --fixtures) raw_fixtures+=("$2") ;;
      --pg-bin) [ -z "$pg_bin" ] || usage_error '--pg-bin is given twice'; pg_bin=$2 ;;
      --evidence) [ -z "$evidence" ] || usage_error '--evidence is given twice'; evidence=$2 ;;
      --cases) [ -z "$cases_arg" ] || usage_error '--cases is given twice'; cases_arg=$2 ;;
      --repair-expects) [ -z "$repair_expects" ] || usage_error '--repair-expects is given twice'; repair_expects=$2 ;;
      --gh) [ -z "$gh_bin" ] || usage_error '--gh is given twice'; gh_bin=$2 ;;
      --class-commit) [ -z "$class_ref" ] || usage_error '--class-commit is given twice'; class_ref=$2 ;;
    esac
    shift 2
  done
  [ -n "$old_ref" ] || { env_one V36_FORWARD_REPAIR_OLD "${V36_FORWARD_REPAIR_OLD:-}"; old_ref=${V36_FORWARD_REPAIR_OLD:-}; }
  [ -n "$repair_ref" ] || { env_one V36_FORWARD_REPAIR_REPAIR "${V36_FORWARD_REPAIR_REPAIR:-}"; repair_ref=${V36_FORWARD_REPAIR_REPAIR:-}; }
  [ -n "$repair_expects" ] || {
    env_one V36_FORWARD_REPAIR_REPAIR_EXPECTS "${V36_FORWARD_REPAIR_REPAIR_EXPECTS:-}"
    repair_expects=${V36_FORWARD_REPAIR_REPAIR_EXPECTS:-}
  }
  [ -n "$class_ref" ] || { env_one V36_FORWARD_REPAIR_CLASS "${V36_FORWARD_REPAIR_CLASS:-}"; class_ref=${V36_FORWARD_REPAIR_CLASS:-}; }
  [ -n "$gh_bin" ] || { env_one V36_FORWARD_REPAIR_GH "${V36_FORWARD_REPAIR_GH:-}"; gh_bin=${V36_FORWARD_REPAIR_GH:-}; }
  [ -n "$pg_bin" ] || { env_one V36_FORWARD_REPAIR_PG_BIN "${V36_FORWARD_REPAIR_PG_BIN:-}"; pg_bin=${V36_FORWARD_REPAIR_PG_BIN:-}; }
  [ -n "$cases_arg" ] || { env_one V36_FORWARD_REPAIR_CASES "${V36_FORWARD_REPAIR_CASES:-}"; cases_arg=${V36_FORWARD_REPAIR_CASES:-}; }
  [ -n "$evidence" ] || {
    env_one V36_FORWARD_REPAIR_EVIDENCE "${V36_FORWARD_REPAIR_EVIDENCE:-}"
    evidence=${V36_FORWARD_REPAIR_EVIDENCE:-}
  }
  if [ "${#control_refs[@]}" = 0 ] && [ -n "${V36_FORWARD_REPAIR_CONTROL:-}" ]; then
    env_list V36_FORWARD_REPAIR_CONTROL "$V36_FORWARD_REPAIR_CONTROL"
    IFS=';' read -r -a control_refs <<<"$V36_FORWARD_REPAIR_CONTROL"
  fi
  if [ "${#contract_args[@]}" = 0 ] && [ -n "${V36_FORWARD_REPAIR_CONTRACT:-}" ]; then
    env_list V36_FORWARD_REPAIR_CONTRACT "$V36_FORWARD_REPAIR_CONTRACT"
    IFS=';' read -r -a contract_args <<<"$V36_FORWARD_REPAIR_CONTRACT"
  fi
  if [ "${#raw_fixtures[@]}" = 0 ] && [ -n "${V36_FORWARD_REPAIR_FIXTURES:-}" ]; then
    env_list V36_FORWARD_REPAIR_FIXTURES "$V36_FORWARD_REPAIR_FIXTURES"
    IFS=';' read -r -a raw_fixtures <<<"$V36_FORWARD_REPAIR_FIXTURES"
  fi
  [ -n "$keep" ] || keep=$(env_switch V36_FORWARD_REPAIR_KEEP "${V36_FORWARD_REPAIR_KEEP:-}") || exit 2
  [ -n "$workflow" ] || workflow=$(env_switch V36_FORWARD_REPAIR_WORKFLOW "${V36_FORWARD_REPAIR_WORKFLOW:-}") || exit 2
  for each in ${contract_args[@]+"${contract_args[@]}"}; do
    [[ $each =~ ^[^=]+=[1-9][0-9]*$ ]] ||
      usage_error '--contract (or V36_FORWARD_REPAIR_CONTRACT) takes REV=N with N a positive contract number (the value is not shown)'
  done
  for raw in ${raw_fixtures[@]+"${raw_fixtures[@]}"}; do
    [ -d "$raw" ] || usage_error '--fixtures (or V36_FORWARD_REPAIR_FIXTURES) names no directory (the value is not shown)'
    fixture_dirs+=("$(cd "$raw" && pwd)")
  done
  case $repair_expects in
    '' | refuse | convert | loss) ;;
    *) usage_error '--repair-expects (or V36_FORWARD_REPAIR_REPAIR_EXPECTS) takes refuse, convert or loss (the value is not shown)' ;;
  esac
  [ -n "$old_ref" ] || usage_error '--old-commit is required, or V36_FORWARD_REPAIR_OLD'
  [ -n "$repair_ref" ] || usage_error '--repair-commit is required, or V36_FORWARD_REPAIR_REPAIR'
  [ -n "$repair_expects" ] || usage_error '--repair-expects is required, or V36_FORWARD_REPAIR_REPAIR_EXPECTS: refuse, convert or loss'
  [ -n "$pg_bin" ] || usage_error '--pg-bin is required, or V36_FORWARD_REPAIR_PG_BIN'
  [ -n "$workflow" ] || [ -z "$gh_bin" ] || usage_error '--gh (or V36_FORWARD_REPAIR_GH) is read only with --workflow'
  [ -n "$workflow" ] || [ -z "$class_ref" ] || usage_error '--class-commit (or V36_FORWARD_REPAIR_CLASS) is read only with --workflow'
  [ -n "$class_ref" ] || class_ref=$repair_ref
  if [ -n "$workflow" ]; then
    [ -n "$gh_bin" ] || gh_bin=$(command -v gh || true)
    [ -n "$gh_bin" ] && [ -x "$gh_bin" ] ||
      usage_error '--workflow needs a gh: give --gh PATH or V36_FORWARD_REPAIR_GH, or put gh on PATH (the value is not shown)'
    gh_bin=$(cd "$(dirname "$gh_bin")" && pwd)/$(basename "$gh_bin")
  fi
  for name in initdb pg_ctl postgres psql pg_dump pg_restore; do
    [ -x "$pg_bin/$name" ] || usage_error "--pg-bin (or V36_FORWARD_REPAIR_PG_BIN) holds no executable $name (the value is not shown)"
  done
  pg_bin=$(cd "$pg_bin" && pwd)
  if [ -z "$cases_arg" ]; then
    selected=("${all_cases[@]}")
  else
    IFS=, read -r -a asked <<<"$cases_arg"
    for name in ${asked[@]+"${asked[@]}"}; do
      known=''
      for each in "${all_cases[@]}"; do [ "$name" != "$each" ] || known=1; done
      [ -n "$known" ] || usage_error "--cases (or V36_FORWARD_REPAIR_CASES) names an unknown case (cases: ${all_cases[*]}; the value is not shown)"
      for each in ${selected[@]+"${selected[@]}"}; do
        [ "$name" != "$each" ] || usage_error '--cases (or V36_FORWARD_REPAIR_CASES) names a case twice (the value is not shown)'
      done
      selected+=("$name")
    done
    [ "${#selected[@]}" -gt 0 ] || usage_error '--cases (or V36_FORWARD_REPAIR_CASES) names no case'
  fi
  if [ -n "$evidence" ] && [ -e "$evidence" ]; then
    [ -d "$evidence" ] || usage_error '--evidence (or V36_FORWARD_REPAIR_EVIDENCE) exists and is no directory (the value is not shown)'
    [ -z "$(find "$evidence" -mindepth 1 -maxdepth 1 -print -quit)" ] || usage_error '--evidence (or V36_FORWARD_REPAIR_EVIDENCE) is not empty (the value is not shown)'
  fi
}

run_started='' tmp_base='' work='' timeout_hook='' rig_failure_file='' final_status=1 base_path='' account=''
default_evidence() { mktemp -d "${TMPDIR:-/tmp}/v36-forward-repair-evidence.XXXXXX"; }
setup_run() {
  [ -n "$evidence" ] || evidence=$(default_evidence) || usage_error 'no evidence directory could be made under TMPDIR (the value is not shown)'
  mkdir -p "$(dirname "$evidence")" 2>/dev/null || true
  mkdir "$evidence" 2>/dev/null || [ -d "$evidence" ] || usage_error '--evidence (or V36_FORWARD_REPAIR_EVIDENCE) could not be made (the value is not shown)'
  mkdir "$evidence/cases" 2>/dev/null ||
    usage_error '--evidence (or V36_FORWARD_REPAIR_EVIDENCE) was claimed by another run as this one started (the value is not shown)'
  evidence=$(cd "$evidence" && pwd)
  note "evidence: $evidence"
  mkdir "$evidence/fixtures" "$evidence/logs"
  run_started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  tmp_base=${TMPDIR:-/tmp}
  work=$(mktemp -d "$tmp_base/v36-repair.XXXXXX")
  export LEGION_E2E_RUN=$work
  cd "$work"
  mkdir -p "$work/bin" "$work/src" "$work/d" "$work/fixtures" "$work/controls" "$work/recorded" "$work/cases"
  : >"$work/procs"
  : >"$work/scratch-dirs"
  : >"$work/calibration.jsonl"
  : >"$work/db-names"
  : >"$work/names"
  : >"$work/verdicts"
  unset PGHOSTADDR PGSERVICE PGSERVICEFILE PGOPTIONS PGSSLMODE PGPASSWORD
  base_path=/usr/bin:/bin
  if command -v tmux >/dev/null; then base_path=$(dirname "$(command -v tmux)"):$base_path; fi
  account=$(id -un)
}

clean_env() {
  local home=$1
  shift
  env -i PATH="$base_path" LANG=C.UTF-8 USER="$account" LOGNAME="$account" HOME="$home" LEGION_E2E_RUN="$work" "$@"
}

note() { printf '[%s] %s\n' "$(date -u +%H:%M:%SZ)" "$*" >&2; }
fail() {
  printf 'v36-forward-repair: %s\n' "$*" >&2
  [ -z "$rig_failure_file" ] || printf '%s\n' "$*" >>"$rig_failure_file"
  exit 1
}
now() { date -u +%Y-%m-%dT%H:%M:%SZ; }

# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/daemon-rig.sh
. "$root/scripts/e2e/lib/daemon-rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/v36-workflow.sh
. "$root/scripts/e2e/lib/v36-workflow.sh"
run_marks=(LEGION_E2E_RUN TMUX_TMPDIR)

scratch_dir() {
  local made
  made=$(mktemp -d "$tmp_base/$1.XXXXXX") || fail "no scratch directory under $tmp_base"
  printf '%s\n' "$made" >>"$work/scratch-dirs"
  printf '%s\n' "$made"
}
tmux_dir() {
  local made sock
  made=$(mktemp -d "$work/t.XXXX") || fail "no tmux directory under $work"
  sock=$made/tmux-$(id -u)/legion-${1,,}
  [ "${#sock}" -le 107 ] || fail "the tmux socket $sock is ${#sock} bytes, more than a Unix socket path holds (107); give the run a shorter TMPDIR"
  printf '%s\n' "$made"
}

resolve() { git -C "$root" rev-parse --verify --quiet --end-of-options "$1^{commit}"; }

sha() { sha256sum "$1" | cut -d' ' -f1; }

checks_file=/dev/null
case_dir=''
case_work=''
check() {
  local name=$1 holds=$2 detail=$3 observed=${4:-null} word
  jq -cn --arg check "$name" --argjson holds "$holds" --arg detail "$detail" --argjson observed "$observed" \
    '{check: $check, holds: $holds, detail: $detail, observed: $observed}' >>"$checks_file"
  case $holds in true) word=holds ;; false) word=FAILS ;; *) word=UNKNOWN ;; esac
  note "  $word $name: $detail"
}
observe() {
  jq -cn --arg key "$1" --argjson value "$2" '{key: $key, value: $value}' >>"$case_work/observed.jsonl"
}
next_name() {
  printf '%s\n' "$1" >>"$work/names"
  printf '%s_%s\n' "$1" "$(wc -l <"$work/names")"
}
reset_daemons() {
  d_dir=() d_state=() d_port=() d_db=() d_bin=() d_tmux=() d_exit=() spawn_at=()
}

running_states='["launching","starting","ready","idle","working"]'

suspension_refusal='suspended|suspension|held by the (operator|controller) stop'
stop_refusal='the claim is (retired|stopped)|the stop at outbox row [0-9]+|held by the (operator|controller) stop'
deliberate_class='claim\.suspended\.(operator|controller)'
stop_class='claim\.retired\.stop_marked'
outlived_class='claim\.retired\.(start_outlived|stop_marked)'
census_class='another project.*|writer_census'

names_claim() {
  local key
  ! grep -qiF -- 'refused: the claim is' <<<"$1" || return 0
  for key in $2; do
    [[ $key =~ ^[A-Za-z0-9_-]+$ && $1 =~ (^|[^A-Za-z0-9_-])$key($|[^A-Za-z0-9_-]) ]] && return 0
  done
  return 1
}

answer_of() {
  if [ "$1" = 0 ]; then
    printf 'accepted\n'
  elif [[ $2 == *'the daemon answered 409 '* ]] && grep -qiwE -- "$3" <<<"$2" && names_claim "$2" "${4:-}"; then
    printf 'refused\n'
  else
    printf 'failed\n'
  fi
}

judge_kept() {
  jq -n --argjson b "$1" --argjson a "$2" --argjson reg "$3" --argjson source "$4" --argjson running "$running_states" '
    if $a == null or $b == null or ($a.state | type) != "string" or ($source | type) != "boolean" then null
    else $a.locator == null and $a.generation == $b.generation and $a.session == $b.session
      and ($reg | length) == 0 and (any($running[]; . == $a.state) | not) and $source end'
}

judge_under_request() {
  case $1:$2:$3 in
    *:false:*) printf 'false\n' ;;
    accepted:*) printf 'false\n' ;;
    refused:true:true) printf 'true\n' ;;
    *) printf 'null\n' ;;
  esac
}

judge_live_sessions() {
  jq -n --argjson live "$1" --argjson after "$2" --argjson standins "$3" '
    if ($live | length) == 0 then null else
      [$live[] | . as $l | [$standins[] | select(.claimToken == $l.token)] as $r |
        ([$after.claims[] | select(.token == $l.token)][0].session) as $now |
        if ($r | length) == 0 then null
        elif $now == $l.session and all($r[]; .sessionId == $l.session and .resumed == true) then true
        else false end] as $each |
      if any($each[]; . == false) then false elif any($each[]; . == null) then null else true end end'
}

judge_schema_versions() {
  jq -n --argjson b "$1" --argjson s "$2" --argjson files "$3" '
    if ($files | length) == 0 then null
    else (($b.schema_version.versions + $files) | unique) - $s.schema_version.versions == [] end'
}

judge_new_boot() {
  jq -n --argjson b "$1" --argjson s "$2" '($s.daemon_boot | length) > ($b.daemon_boot | length) and ($s.daemon_boot | last | .project) == "PROOF"'
}

judge_never_serves() {
  case $1:$2 in
    *:served) printf 'false\n' ;;
    true:*) printf 'true\n' ;;
    *) printf 'null\n' ;;
  esac
}

judge_exits_non_zero() {
  case $1:$2 in
    *:0 | *:running) printf 'false\n' ;;
    true:*) printf 'true\n' ;;
    *) printf 'null\n' ;;
  esac
}

judge_claims_list() {
  [ "$1" = 0 ] || { printf 'false\n'; return 0; }
  jq -n --arg text "$2" --arg token "$3" '($text | try fromjson catch null) as $list |
    if $list == null then false else ([$list | .. | objects | select(.token? == $token)] | length) > 0 end'
}

judge_retry_held() {
  judge_under_request "$(answer_of "$1" "$2" "$suspension_refusal" "$(jq -r '[.token?, .issue?] | map(strings) | join(" ")' <<<"$3")")" \
    "$(judge_kept "$3" "$4" "$5" "$6")" "$7"
}

judge_instrument_control() {
  jq -n --argjson schema "$1" --argjson boot "$2" --argjson adds "$3" \
    'if $boot == false and ($schema == false or ($adds | not)) then true else null end'
}

judge_claims_present() {
  jq -n --argjson b "$1" --argjson a "$2" \
    'if ($b.claims | length) == 0 then null else [$b.claims[].token] - [$a.claims[].token] == [] end'
}

judge_none_failed() {
  jq -n --argjson a "$1" '[$a.claims[] | select(.state == "failed")] == []'
}

judge_leader_unchanged() {
  jq -n --argjson b "$1" --argjson a "$2" 'if ($b | length) != 1 then null else $b == $a end'
}

judge_precheck_refuses() {
  jq -n --argjson s "$1" --argjson p "$2" --arg out "$3" --arg project "$4" '
    if $p == null then null
    else $s == 2 and $p.status == "refused" and ([$out | fromjson | (.findings // []) | arrays | .[] | .. | strings | select(. == $project)] | length) > 0 end'
}

judge_refusal_names() {
  if [ -n "$1" ]; then printf 'true\n'; elif [ "$2" = exited ]; then printf 'false\n'; else printf 'null\n'; fi
}

judge_stop_marked() {
  jq -n --argjson r "$1" 'if $r == null then null else $r.state == "retired" and ($r.retired_at_write_mark // 0) > 0 end'
}

stop_fence_jq='
  def column_fence($r): ($r.stopped_start_row | type) == "number" and $r.stopped_start_row > 0
    and ($r.last_start_row // 0) <= $r.stopped_start_row
    and ($r.outbox_position | type) == "number" and $r.outbox_position >= $r.stopped_start_row;
  def forms($r): if ($r | has("stop_forms")) then $r.stop_forms else {column: (($r.stopped_start_row | type) == "number"), operator: false} end;
  def fenced($r):
    if $r == null or (forms($r) | type) != "object" then null
    elif forms($r).operator == true then
      if ($r.converted_stop_row | type) != "number" then null
      else $r.converted_stop_row > 0 and $r.converted_stop_row == $r.stopped_start_row and column_fence($r) end
    elif forms($r).column == true then column_fence($r)
    else false end;
  def split($r): $r != null and (forms($r) | type) == "object" and forms($r).operator == true
    and ($r.converted_stop_row | type) == "number"
    and (($r.converted_stop_row > 0) != column_fence($r) or ($r.converted_stop_row > 0 and $r.converted_stop_row != $r.stopped_start_row));
  def lifted($r; $byRow):
    if $r == null or ($r | has("stop_forms") | not) or ($r.stop_forms | type) != "object" then true
    elif $r.stop_forms.operator == true and ($r.converted_stop_row | type) != "number" then null
    elif $r.stop_forms.operator == true and $r.converted_stop_row != 0 then false
    elif $r.stop_forms.column == true and column_fence($r) then false
    elif $r.stop_forms.column == true and ($byRow | not) and ($r.stopped_start_row | type) == "number" and $r.stopped_start_row != 0 then false
    else true end;'

judge_stop_fenced() {
  jq -n --argjson r "$1" "$stop_fence_jq"' fenced($r)'
}

judge_stop_record() {
  jq -n --argjson r "$1" --arg holds "$2" "$stop_fence_jq"'
    if $r == null or ($holds | test("^[0-9]+$") | not) then null
    elif split($r) then false
    elif ($r.state == "retired" and ($r.retired_at_write_mark | type) == "number" and $r.retired_at_write_mark > 0)
      or ($holds | tonumber) > 0 then true
    else fenced($r) end'
}

judge_fence_named() {
  jq -n --argjson o "$1" '
    ($o.after // null) as $r |
    if $r == null or ($r.stopped_start_row | type) != "number" or $r.stopped_start_row <= 0
      or ($r.state == "retired" and ($r.retired_at_write_mark // 0) > 0)
      or (($o.openHolds // "0") | tostring | test("^[1-9][0-9]*$")) then true
    elif $o.answer != "refused" then null
    elif ($o.said // "") | test("(^|[^0-9])outbox row \($r.stopped_start_row)([^0-9]|$)") then true
    else null end'
}

judge_stop_held() {
  all_held "$(judge_kept "$1" "$(jq -c .after <<<"$2")" "$(jq -c .standins <<<"$2")" true)" \
    "$(jq -c '.stopKept | if type == "boolean" then . else null end' <<<"$2")"
}

judge_no_new_work() {
  [[ $2 =~ ^[0-9]+$ ]] || { printf 'null\n'; return 0; }
  if [ "$2" -gt 0 ]; then
    printf 'false\n'
    return 0
  fi
  case $1:$3 in
    accepted:*) printf 'false\n' ;;
    refused:true) printf 'true\n' ;;
    *) printf 'null\n' ;;
  esac
}

judge_deliver_kept() {
  all_held "$(all_held "$(judge_no_new_work "$(jq -r .answer <<<"$2")" "$(jq -r .owed <<<"$2")" "$(jq -r .serving <<<"$2")")" \
    "$(judge_stop_held "$1" "$2")")" "$(judge_fence_named "$2")"
}

judge_newer_start_once() {
  jq -n --arg answer "$1" --argjson b "$2" --argjson a "$3" --argjson reg "$4" --argjson up "$5" --argjson s "${6:-null}" --argjson w "${7:-null}" "$stop_fence_jq"'
    (if $s == null then null
    elif ($s.start.write_mark | type) == "number" then $s.start.write_mark > ($b.retired_at_write_mark // 0)
    elif ($s.start.id | type) == "number" and ($s.positionBefore | type) == "number" then $s.start.id > $s.positionBefore
    else null end) as $newer |
    if $a == null or $b == null then null
    elif $answer == "refused" then false
    elif ($reg | length) > 1 or ($a.generation - $b.generation) > 1 then false
    elif $up != true then null
    elif $answer == "accepted" and ($reg | length) == 0 and $a.generation == $b.generation and $w.windowOver == true
      and ($w.stopKept == true or ($s != null and $newer == true and $s.startPending == true)) then false
    elif $s != null and $newer != true then null
    elif $s != null and $s.startPending == true then null
    elif $answer == "accepted" and ($reg | length) == 1 and $a.generation == $b.generation + 1 then lifted($a; $s != null)
    else null end'
}

judge_stop_control() {
  local held=true each
  if [ "$1" != true ] || [ "$#" -lt 2 ]; then printf 'null\n'; return 0; fi
  shift
  for each in "$@"; do held=$(all_held "$held" "$each"); done
  if [ "$held" = true ]; then printf 'true\n'; else printf 'null\n'; fi
}

judge_older_start() {
  jq -n --argjson o "$1" --argjson running "$running_states" '
    def runs($c; $located): ($c.state? as $s | any($running[]; . == $s)) and (($c.state? == "launching" and $located == false) | not);
    (($o.samples // []) | map(objects)) as $seen |
    ([$seen[] | .claim.last_start_row?] + [$o.after.last_start_row?] | map(numbers)) as $ran |
    ([$o.standins, (($o.after.generation // 0) - ($o.before.generation // 0))] | map(numbers) | max // 0) as $launches |
    if $o.before == null or $o.after == null or $o.start == null or ($o.startPending | type) != "boolean" then null
    elif ($o.before.state == "retired" and ($o.before.retired_at_write_mark // 0) > 0 and ($o.start.write_mark | type) == "number"
      and $o.start.write_mark <= $o.before.retired_at_write_mark) | not then null
    elif any($ran[]; . == $o.start.id) then false
    elif any($seen[]; (.row.attempts? // 0) > ($o.start.attempts // 0) or (.row.leased? == true and $o.start.leased != true)) then false
    elif $launches > 0 or runs($o.after; $o.after.locator != null) or any($seen[]; runs(.claim; .claim.located?)) then false
    elif $o.after.state == "launching" then null
    elif $o.startPending then null
    elif ($o.samples | type) != "array" or ($o.samples | length) == 0 or any($o.samples[]; type != "object") then null
    else true end'
}

judge_start_once() {
  jq -n --argjson o "$1" '
    if ($o | type) != "object" or ($o | has("before") | not) or $o.start == null or ($o.startPending | type) != "boolean" then null
    elif ($o.standins // 0) > 1 then false
    elif $o.before == null then
      (if $o.after == null then (if $o.startPending then null else false end)
      elif ($o.after.last_start_row // 0) == $o.start.id then
        (if ($o.after.generation | type) == "number" and $o.after.generation > 1 then false
        elif $o.standins == 1 then true
        else null end)
      elif ($o.after.last_start_row // 0) > 0 then false
      elif $o.startPending then null
      else false end)
    elif $o.after == null then null
    elif ($o.after.last_start_row // 0) == $o.start.id and $o.standins == 1 then true
    elif $o.startPending then null
    elif ($o.after.last_start_row // 0) != $o.start.id then false
    else null end'
}

pg_sock='' pg_port='' pg_pid=''
psql_run() { "$pg_bin/psql" -X -q -At -v ON_ERROR_STOP=1 -h "$pg_sock" -p "$pg_port" -U fixture "$@"; }
sql() { psql_run -d "$1" -c "$2"; }
dsn_of() { printf 'postgres://fixture@/%s?host=%s&port=%s&sslmode=disable' "$1" "$pg_sock" "$pg_port"; }
create_db() { psql_run -d postgres -c "create database \"$1\"" >/dev/null || fail "could not create database $1"; }
next_db() {
  local n
  n=$(($(wc -l <"$work/db-names") + 1))
  printf 'v36_%s_%s\n' "${1//[^a-z0-9]/_}" "$n" | tee -a "$work/db-names"
}

pg_start() {
  local data=$work/pg/data
  mkdir -p "$work/pg"
  pg_sock=$(scratch_dir v36pg)
  chmod 0700 "$pg_sock"
  [[ $pg_sock != *[[:space:]]* ]] || fail "the socket directory $pg_sock holds a space"
  pg_port=$((20000 + RANDOM % 20000))
  "$pg_bin/initdb" -N -D "$data" -U fixture --auth=trust -E UTF8 >"$evidence/logs/initdb.log" 2>&1 ||
    fail "initdb failed; see $evidence/logs/initdb.log"
  "$pg_bin/pg_ctl" -D "$data" -l "$evidence/logs/postgres.log" -w -t 600 \
    -o "-c listen_addresses='' -k $pg_sock -p $pg_port -c shared_preload_libraries=pg_textsearch -c fsync=off -c synchronous_commit=off -c full_page_writes=off" start >/dev/null ||
    fail "PostgreSQL did not start; see $evidence/logs/postgres.log"
  read -r pg_pid <"$data/postmaster.pid"
  printf '%s %s %s %s\n' "$pg_sock" "$pg_port" "$pg_pid" "$(proc_start "$pg_pid")" >"$work/pg/addr"
  psql_run -d template1 -c 'create extension if not exists vector' -c 'create extension if not exists pg_textsearch' >/dev/null ||
    fail 'could not create the vector and pg_textsearch extensions in template1'
}

pg_stop() {
  local start i steps=${1:-300}
  [ -s "$work/pg/addr" ] || return 0
  read -r _ _ pg_pid start <"$work/pg/addr"
  [ -n "$pg_pid" ] && [ "$(proc_start "$pg_pid")" = "$start" ] || return 0
  kill -INT "$pg_pid" 2>/dev/null || true
  for ((i = 0; i < steps; i++)); do
    [ "$(proc_start "$pg_pid")" = "$start" ] || return 0
    sleep 0.2
  done
  kill -QUIT "$pg_pid" 2>/dev/null || true
  for ((i = 0; i < steps; i++)); do
    [ "$(proc_start "$pg_pid")" = "$start" ] || return 0
    sleep 0.2
  done
  kill -KILL "$pg_pid" 2>/dev/null || true
}

build_procs=${GOMAXPROCS:-4}
built_dir=''
archive_paths() {
  local path
  [ -n "$(git -C "$root" ls-tree --name-only "$1" packages/daemon)" ] || return 1
  for path in go.work go.work.sum packages/daemon packages/envoy tools/go.mod tools/go.sum \
    packages/pi-legion/package.json packages/pi-envoy/package.json; do
    [ -z "$(git -C "$root" ls-tree --name-only "$1" "$path")" ] || printf '%s\n' "$path"
  done
}
build_revision() {
  local ref=$1 role=$2 commit tree dir src log stamp='' stamp_note source_contract split=false
  local legion_version legiond_version='' legion_contract legiond_contract='' named=false agree=false source_match=false
  local -a flags paths
  built_dir=''
  commit=$(resolve "$ref") || { printf 'revision %s does not resolve in %s; name it by its whole 40-hex commit id\n' "$ref" "$root" >"$work/build-error"; return 1; }
  dir=$work/bin/$commit
  if [ -f "$dir/build.json" ]; then built_dir=$dir; return 0; fi
  if [ -f "$dir/build.failed" ]; then cp "$dir/build.failed" "$work/build-error"; return 1; fi
  mkdir -p "$dir"
  log=$evidence/logs/build-${commit:0:12}.log
  build_failed() { printf '%s\n' "$1" >"$dir/build.failed"; cp "$dir/build.failed" "$work/build-error"; }
  tree=$(git -C "$root" rev-parse "$commit^{tree}") || { build_failed "no tree for $commit"; return 1; }
  if [ "$role" = old ] && [ -n "$(git -C "$root" ls-tree --name-only "$commit" packages/daemon/cmd/legiond)" ]; then
    build_failed "the predecessor $commit holds packages/daemon/cmd/legiond, so it is no one-executable predecessor"
    return 1
  fi
  note "building $ref ($commit)"
  src=$work/src/$commit
  if [ ! -d "$src/packages/daemon" ]; then
    rm -rf "$src"
    mkdir -p "$src"
    archive_paths "$commit" >"$dir/archive-paths" || { build_failed "no packages/daemon at $commit"; return 1; }
    mapfile -t paths <"$dir/archive-paths"
    git -C "$root" archive "$commit" "${paths[@]}" | tar -x -C "$src" || { build_failed "git archive $commit | tar -x failed"; return 1; }
  fi
  [ ! -d "$src/packages/daemon/cmd/legiond" ] || split=true
  source_contract=$(cd "$root" && bash scripts/daemon-contract.sh "$commit" 2>>"$log") || source_contract=''
  [[ $source_contract =~ ^[0-9]+$ ]] || { build_failed "scripts/daemon-contract.sh $commit gave no contract number"; return 1; }
  if stamp=$(cd "$root" && bash scripts/daemon-contract-order.sh --stamp "$commit" 2>>"$log") && [ -n "$stamp" ]; then
    stamp_note=applied
  else
    stamp=''
    stamp_note="scripts/daemon-contract-order.sh --stamp $commit gave no stamp, so the binaries carry none"
  fi
  flags=(-X "main.revision=$commit")
  [ -z "$stamp" ] || flags+=(-X "github.com/sjawhar/legion/daemon/internal/api.contractOrder=$stamp")
  GOMAXPROCS=$build_procs go -C "$src/packages/daemon" build -trimpath -buildvcs=false -ldflags "${flags[*]}" -o "$dir/legion" ./cmd/legion >>"$log" 2>&1 ||
    { build_failed "go build ./cmd/legion at $commit failed; see $log"; return 1; }
  if [ "$split" = true ]; then
    flags=(-X "github.com/sjawhar/legion/daemon/internal/app.revision=$commit")
    [ -z "$stamp" ] || flags+=(-X "github.com/sjawhar/legion/daemon/internal/api.contractOrder=$stamp")
    GOMAXPROCS=$build_procs go -C "$src/packages/daemon" build -trimpath -buildvcs=false -ldflags "${flags[*]}" -o "$dir/legiond" ./cmd/legiond >>"$log" 2>&1 ||
      { build_failed "go build ./cmd/legiond at $commit failed; see $log"; return 1; }
  fi
  if [ -f "$src/packages/daemon/internal/runtime/tmux/testdata/omp-standin.go" ]; then
    GOMAXPROCS=$build_procs go -C "$src/packages/daemon" build -trimpath -buildvcs=false -o "$dir/omp-standin" \
      ./internal/runtime/tmux/testdata/omp-standin.go >>"$log" 2>&1 ||
      { build_failed "go build omp-standin at $commit failed; see $log"; return 1; }
  fi
  legion_version=$(clean_env "$dir" "$dir/legion" version 2>&1) || legion_version="legion version failed: $legion_version"
  legion_contract=$(clean_env "$dir" "$dir/legion" version --contracts 2>&1 | head -n 1) || true
  if [ "$split" = true ]; then
    legiond_version=$(clean_env "$dir" "$dir/legiond" version 2>&1) || legiond_version="legiond version failed: $legiond_version"
    legiond_contract=$(clean_env "$dir" "$dir/legiond" version --contracts 2>&1 | head -n 1) || true
  fi
  if [[ $legion_version == *"$commit"* ]] && { [ "$split" = false ] || [[ $legiond_version == *"$commit"* ]]; }; then named=true; fi
  if [ "$split" = false ] || [ "$legion_contract" = "$legiond_contract" ]; then agree=true; fi
  [ "$legion_contract" != "contract $source_contract" ] || source_match=true
  jq -n --arg ref "$ref" --arg commit "$commit" --arg tree "$tree" --argjson split "$split" \
    --arg source "$src" --arg stamp "$stamp_note" --arg legionVersion "$legion_version" --arg legiondVersion "$legiond_version" \
    --arg legionContract "$legion_contract" --arg legiondContract "$legiond_contract" --argjson sourceContract "$source_contract" \
    --arg legion "$(sha "$dir/legion")" --arg legiond "$(if [ "$split" = true ]; then sha "$dir/legiond"; fi)" \
    --arg standin "$(if [ -x "$dir/omp-standin" ]; then sha "$dir/omp-standin"; fi)" \
    --argjson named "$named" --argjson agree "$agree" --argjson sourceMatch "$source_match" --rawfile paths "$dir/archive-paths" '
    def number: if . == "" then null else ((capture("^contract (?<n>[0-9]+)$") | .n | tonumber)? // null) end;
    {ref: $ref, commit: $commit, tree: $tree, split: $split, source: $source,
     archivedPaths: ($paths | split("\n") | map(select(. != ""))),
     contractOrderStamp: $stamp,
     binaries: ({legion: {sha256: $legion, version: $legionVersion, contractsFirstLine: $legionContract}}
       + (if $split then {legiond: {sha256: $legiond, version: $legiondVersion, contractsFirstLine: $legiondContract}} else {} end)
       + (if $standin == "" then {} else {"omp-standin": {sha256: $standin}} end)),
     contract: {reported: ($legionContract | number), legiond: (if $split then ($legiondContract | number) else null end),
       source: $sourceContract, sourceCommand: "bash scripts/daemon-contract.sh \($commit)"},
     checks: {versionShowsStamp: $named, contractsAgree: $agree, contractMatchesSource: $sourceMatch}}' >"$dir/build.json"
  cp "$dir/build.json" "$work/bin/${commit}.json"
  built_dir=$dir
}

require_build() {
  local bad
  build_revision "$1" "$2" || fail "build of $1: $(cat "$work/build-error")"
  bad=$(jq -r '.checks | to_entries | map(select(.value != true) | .key) | join(", ")' "$built_dir/build.json")
  [ -z "$bad" ] || fail "the binaries of $1 do not hold the build checks: $bad"
}

declare -A d_dir=() d_state=() d_port=() d_db=() d_bin=() d_tmux=() d_exit=() spawn_at=()
kept_port_value=''

stage_sessions() {
  local db=$1 state=$2 out=$3 dir session file
  : >"$out"
  [ "$(sql "$db" "select to_regclass('public.claims') is not null")" = t ] || return 0
  dir=$state/home/.local/share/omp/sessions/recorded
  while IFS=$'\t' read -r session file; do
    [ ! -e "$file" ] || continue
    mkdir -p "$dir"
    printf '%s\n' "$session" >"$dir/$(basename "$file")"
    jq -cn --arg recorded "$file" --arg staged "$dir/$(basename "$file")" --arg session "$session" \
      '{recorded: $recorded, staged: $staged, session: $session}' >>"$out"
  done < <(claims_json "$db" | jq -r '.[] | select((.session // "") != "" and (.session_file // "") != "") | [.session, .session_file] | @tsv')
}

daemon_start() {
  local name=$1 bin=$2 db=$3 project=$4 mode=${5:-} d contract src state tmuxdir pid keeper=${1}_keeper keeper_pid run_path=$base_path
  local -a wf_env=()
  d=$work/d/$name
  [ ! -e "$d" ] || fail "daemon name $name is used twice"
  mkdir -p "$d/xdg"
  contract=$(jq -r .contract.source "$bin/build.json")
  src=$(jq -r .source "$bin/build.json")
  [ -x "$bin/omp-standin" ] || fail "the build in $bin has no omp-standin, so its daemon launches no worker"
  state=$(scratch_dir v36s)
  tmuxdir=$(tmux_dir "$project")
  stage_sessions "$db" "$state" "$d/staged-sessions.jsonl"
  [ ! -s "$d/staged-sessions.jsonl" ] || cp "$d/staged-sessions.jsonl" "$evidence/logs/$name.staged-sessions.jsonl"
  daemon_rig_plugin "$src" "$d/home" "$d/omp-fake" "$d/operator-token" "$project" "$contract"
  (umask 077 && { printf 'Authorization: Bearer '; tr -d '\n' <"$d/operator-token"; printf '\n'; } >"$d/auth-header")
  cat >"$d/omp" <<EOF
#!/bin/sh
case "\$1" in --help | models) exec "$d/omp-fake" "\$@" ;; esac
for arg in "\$@"; do
  case \$arg in --resume=* | --session-id=*) printf '%s %s %s %s\n' "\$(date -u +%Y-%m-%dT%H:%M:%SZ)" "\$\$" "\$PWD" "\$arg" >>"$d/launches.log" ;; esac
done
env | sed 's/=.*//' | sort -u >"$d/pane-env.\$\$"
LEGION_STANDIN_PLUGIN_CONTRACT=$contract exec "$bin/omp-standin" "\$@"
EOF
  chmod 0755 "$d/omp"
  keep_port "$keeper" kept_port_value
  keeper_pid=$(daemon_pid "$keeper")
  printf '%s %s %s -\n' "$keeper_pid" "${started_at[$keeper_pid]:-gone}" "$keeper" >>"$work/procs"
  cat >"$d/legion.yaml" <<EOF
project: $project
port: $kept_port_value
postgres_dsn: '$(dsn_of "$db")'
state_dir: $state
operator_token_file: $d/operator-token
worker_wakes_per_minute: 0
runtime:
  tmux:
    pane_env:
      LEGION_E2E_RUN: "$work"
EOF
  if [ "$mode" = workflow ]; then
    workflow_daemon_yaml "$kept_port_value" "$d" "$project" >>"$d/legion.yaml"
    mapfile -t wf_env < <(workflow_daemon_env)
    run_path=$(workflow_value gitPath):$base_path
  fi
  d_dir[$name]=$d d_state[$name]=$state d_port[$name]=$kept_port_value d_db[$name]=$db
  d_bin[$name]=$bin d_tmux[$name]=$tmuxdir
  # shellcheck disable=SC2016 # the expansions are the sh's own: its descriptor and its arguments
  start_kept "$name" "$keeper" LEGION_LISTEN_FD -- sh -c 'exec env -i LEGION_LISTEN_FD="$LEGION_LISTEN_FD" "$@"' v36-daemon \
    PATH="$(legion_path "$state" "$run_path")" LANG=C.UTF-8 USER="$account" LOGNAME="$account" HOME="$d/home" \
    XDG_STATE_HOME="$d/xdg" TMUX_TMPDIR="$tmuxdir" LEGION_OMP_PATH="$d/omp" LEGION_E2E_RUN="$work" ${wf_env[@]+"${wf_env[@]}"} \
    "$bin/legion" start --config "$d/legion.yaml"
  pid=$(daemon_pid "$name")
  printf '%s %s %s %s\n' "$pid" "${started_at[$pid]:-gone}" "$name" "$tmuxdir" >>"$work/procs"
  note "started $name ($(jq -r .commit "$bin/build.json" | cut -c1-12), project $project, database $db, port $kept_port_value, pid $pid${mode:+, with the Dispatch workflow})"
}

daemon_pid_var() { printf '%s_pid\n' "$1"; }
daemon_pid() { local v=${1}_pid; printf '%s\n' "${!v:-}"; }
alive() { [ -n "$1" ] && [ -n "$(proc_start "$1")" ]; }
healthz() { curl -fsS --max-time 2 "http://127.0.0.1:${d_port[$1]}/healthz" 2>/dev/null; }

daemon_await_health() {
  local name=$1 limit=$2 pid began=$SECONDS status=0
  pid=$(daemon_pid "$name")
  while ((SECONDS - began < limit)); do
    healthz "$name" >/dev/null && return 0
    if ! alive "$pid"; then
      wait "$pid" 2>/dev/null || status=$?
      d_exit[$name]=$status
      printf -v "${name}_pid" '%s' ''
      return 1
    fi
    sleep 0.5
  done
  return 2
}

stop_tmux() {
  local dir=$1 sock server start line pid at
  local -a below
  for sock in "$dir"/tmux-*/*; do
    [ -S "$sock" ] || continue
    server=$(tmux -S "$sock" list-sessions -F '#{pid}' 2>/dev/null | head -n 1) || server=''
    below=()
    start=''
    if [ -n "$server" ]; then
      start=$(proc_start "$server")
      mapfile -t below < <(proc_descendants "$server" "$start" || true)
    fi
    tmux -S "$sock" kill-server 2>/dev/null || true
    for line in ${below[@]+"${below[@]}"} ${server:+"$server $start"}; do
      read -r pid at <<<"$line"
      [ -n "$at" ] || continue
      started_at[$pid]=$at
      stop_pid "$pid"
    done
    rm -f "$sock"
  done
}

daemon_stop() {
  local name=$1 workers=${2:-stop} pid status=0 i keeper
  pid=$(daemon_pid "$name")
  if [ -n "$pid" ]; then
    if alive "$pid"; then
      kill -TERM "$pid" 2>/dev/null || true
      for ((i = 0; i < 300; i++)); do alive "$pid" || break; sleep 0.2; done
      if alive "$pid"; then kill -KILL "$pid" 2>/dev/null || true; fi
    fi
    wait "$pid" 2>/dev/null || status=$?
    d_exit[$name]=$status
    printf -v "${name}_pid" '%s' ''
  fi
  [ "$workers" = keep-workers ] || stop_tmux "${d_tmux[$name]}"
  for i in "${d_dir[$name]}"/pane-env.*; do
    [ ! -f "$i" ] || cp "$i" "$evidence/logs/$name.${i##*/}"
  done
  keeper=$(daemon_pid "${name}_keeper")
  if [ -n "$keeper" ]; then
    stop_pid "$keeper"
    wait "$keeper" 2>/dev/null || true
    printf -v "${name}_keeper_pid" '%s' ''
  fi
}

stop_case_daemons() {
  local name
  for name in "${!d_dir[@]}"; do daemon_stop "$name"; done
}

cli() {
  local name=$1 d
  local -a wait=()
  shift
  d=${d_dir[$name]}
  case ${2:-} in suspend | retry | deliver | stop) wait=(--wait "${launch_seconds}s") ;; esac
  clean_env "$d/home" XDG_STATE_HOME="$d/xdg" "${d_bin[$name]}/legion" "$@" \
    --operator-token-file "$d/operator-token" --port "${d_port[$name]}" ${wait[@]+"${wait[@]}"}
}

post() {
  local name=$1 path=$2 out=$3 auth=${4:-operator}
  local -a header=()
  [ "$auth" != operator ] || header=(-H @"${d_dir[$name]}/auth-header")
  curl -sS --max-time "$launch_seconds" -o "$out" -w '%{http_code}' ${header[@]+"${header[@]}"} -H 'Content-Type: application/json' \
    --data-binary @- "http://127.0.0.1:${d_port[$name]}$path"
}

command_log=/dev/null
driven() { printf '%s\n' "$1" >>"$command_log"; }

token_of() {
  local project=${1,,} issue=${2,,}
  printf 'legion-%s-%s-%s\n' "$project" "$issue" "$3"
}

spawn_claim() {
  local name=$1 issue=$2 role=$3 code out asked
  out=${d_dir[$name]}/spawn-$role.json
  asked=$EPOCHREALTIME
  code=$(jq -cn --arg issue "$issue" --arg role "$role" \
    '{tree: $issue, issue: $issue, role: $role, prompt: "Hold this claim for the v36 forward repair fixture."}' |
    post "$name" /legion/v1/operator/claims "$out") || code=000
  driven "POST /legion/v1/operator/claims {tree: $issue, issue: $issue, role: $role, prompt: <fixture prompt>} -> $code"
  [ "$code" = 201 ] || fail "$name: POST /legion/v1/operator/claims for $issue $role answered $code: $(head -c 400 "$out" 2>/dev/null)"
  spawn_at[$(jq -r .token "$out")]=$asked
}

claim_row() {
  sql "$1" "select coalesce((select jsonb_build_object('token', j->'token', 'issue', j->'issue', 'role', j->'role',
    'state', j->'state', 'generation', j->'generation', 'session', j->'session', 'session_file', j->'session_file',
    'locator', j->'locator', 'suspended_by', j->'suspended_by') from (select to_jsonb(c) as j from claims c) s
    where j->>'token' = '$(sql_text "$2")'), 'null'::jsonb)"
}
claims_json() {
  sql "$1" "select coalesce(jsonb_agg(jsonb_build_object('token', j->'token', 'issue', j->'issue', 'role', j->'role',
    'state', j->'state', 'generation', j->'generation', 'session', j->'session', 'session_file', j->'session_file',
    'locator', j->'locator', 'suspended_by', j->'suspended_by') order by j->>'token'), '[]'::jsonb)
    from (select to_jsonb(c) as j from claims c) s"
}
suspended_by_column() {
  sql "$1" "select to_jsonb(exists (select 1 from information_schema.columns where table_schema = 'public' and table_name = 'claims' and column_name = 'suspended_by'))"
}
boots_json() { sql "$1" "select coalesce(jsonb_agg(to_jsonb(b) order by b.id), '[]'::jsonb) from daemon_boot b"; }
leaders_json() { sql "$1" "select coalesce(jsonb_agg(to_jsonb(l) order by l.project), '[]'::jsonb) from leader l"; }
versions_json() { sql "$1" "select coalesce(jsonb_agg(version order by version), '[]'::jsonb) from schema_version"; }
fingerprint_json() {
  sql "$1" "with parts(kind, line) as (
      select 'column', table_name || '.' || column_name || ' ' || data_type || ' ' || is_nullable || ' ' || coalesce(column_default, '')
        from information_schema.columns where table_schema = 'public'
      union all select 'index', indexname || ' ' || indexdef from pg_indexes where schemaname = 'public'
      union all select 'constraint', conrelid::regclass::text || ' ' || conname || ' ' || pg_get_constraintdef(oid)
        from pg_constraint where connamespace = 'public'::regnamespace
      union all select 'function', p.oid::regprocedure::text || ' ' || md5(pg_get_functiondef(p.oid))
        from pg_proc p where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p')
      union all select 'trigger', tgrelid::regclass::text || ' ' || tgname || ' ' || pg_get_triggerdef(oid)
        from pg_trigger where not tgisinternal)
    select jsonb_build_object('md5', md5(string_agg(kind || ' ' || line, E'\n' order by kind, line)),
      'counts', (select jsonb_object_agg(kind, n) from (select kind, count(*) as n from parts group by kind) c)) from parts"
}
versions_summary() {
  sql "$1" "select jsonb_build_object('count', count(*), 'newest', max(version)) from schema_version"
}

standins() {
  find "${d_state[$1]}" -name 'standin-*.json' -type f -exec jq -c '{pid, claimToken, sessionId, resumed, sessionFile}' {} + 2>/dev/null |
    jq -sc '.'
}
standins_for() { standins "$1" | jq -c --arg t "$2" '[.[] | select(.claimToken == $t)]'; }
standin_alive() {
  local pid
  for pid in $(standins_for "$1" "$2" | jq -r '.[].pid'); do alive "$pid" && return 0; done
  return 1
}

claim_is() {
  local row
  row=$(claim_row "${d_db[$1]}" "$2") || return 1
  jq -e --arg state "$3" --arg by "${4:-}" \
    '. != null and .state == $state and ($by == "" or .suspended_by == $by) and
     (if $state == "suspended" then .locator == null else true end)' <<<"$row" >/dev/null
}
claim_live() { claim_is "$1" "$2" ready && [ "$(claim_row "${d_db[$1]}" "$2" | jq -r '.locator != null')" = true ] && standin_alive "$1" "$2"; }

poll() {
  local limit=$1 began=$SECONDS
  shift
  while :; do
    "$@" && return 0
    ((SECONDS - began < limit)) || return 1
    sleep 0.5
  done
}

calibrate() {
  jq -cn --arg what "$1" --argjson seconds "$2" '{what: $what, seconds: $seconds}' >>"$work/calibration.jsonl"
}
seconds_since() { awk -v a="$1" -v b="$EPOCHREALTIME" 'BEGIN { printf "%.1f\n", b - a }'; }

await_live() {
  local name=$1 token=$2 began=${spawn_at[$2]:-$EPOCHREALTIME}
  poll "$launch_seconds" claim_live "$name" "$token" ||
    fail "$name: $token did not reach ready with a live stand-in within $launch_seconds s: $(claim_row "${d_db[$name]}" "$token")"
  calibrate "$name: $token from spawn to ready with a registered stand-in" "$(seconds_since "$began")"
}

suspend_by_operator() {
  local name=$1 token=$2 status=0 out=${d_dir[$1]}/suspend-$2.out
  cli "$name" claims suspend --claim "$token" >"$out" 2>&1 || status=$?
  driven "legion claims suspend --claim $token --operator-token-file <operator token file> --port <daemon port> --wait ${launch_seconds}s -> exit $status: $(tr '\n' ' ' <"$out")"
  [ "$status" = 0 ] || fail "$name: legion claims suspend --claim $token exited $status: $(cat "$out")"
}

suspend_by_controller() {
  local name=$1 issue=$2 role=$3 contract d code
  d=${d_dir[$name]}
  contract=$(jq -r .contract.source "${d_bin[$name]}/build.json")
  code=$(jq -cn --argjson c "$contract" '{pluginContract: $c}' | (umask 077 && post "$name" /legion/v1/controller/secret "$d/controller-secret.json")) || code=000
  driven "POST /legion/v1/controller/secret {pluginContract: $contract} (operator bearer) -> $code; the secret it answers is withheld"
  [ "$code" = 200 ] || fail "$name: POST /legion/v1/controller/secret answered $code"
  code=$(jq -c --argjson c "$contract" '{bootToken: .secret, sessionId: "ses_controller", ompSessionFile: "/sessions/ses_controller.jsonl", agentId: "ses_controller", pluginContract: $c}' "$d/controller-secret.json" |
    (umask 077 && post "$name" /legion/v1/claims/register "$d/controller-register.json" none)) || code=000
  driven "POST /legion/v1/claims/register {bootToken: <controller secret>, sessionId: ses_controller, ompSessionFile: /sessions/ses_controller.jsonl, agentId: ses_controller, pluginContract: $contract} -> $code"
  [ "$code" = 200 ] || fail "$name: POST /legion/v1/claims/register for the controller answered $code"
  code=$(jq -c '{sessionId: "ses_controller", secret: .secret}' "$d/controller-register.json" |
    (umask 077 && post "$name" /legion/v1/grants "$d/controller-grant.json" none)) || code=000
  driven "POST /legion/v1/grants {sessionId: ses_controller, secret: <registration secret>} -> $code"
  [ "$code" = 200 ] || [ "$code" = 201 ] || fail "$name: POST /legion/v1/grants answered $code"
  code=$(jq -c --arg issue "$issue" --arg role "$role" '{grantId: .grantId, issue: $issue, role: $role}' "$d/controller-grant.json" |
    post "$name" /legion/v1/agents/suspend "$d/controller-suspend.json" none) || code=000
  driven "POST /legion/v1/agents/suspend {grantId: <grant>, issue: $issue, role: $role} -> $code $(head -c 300 "$d/controller-suspend.json")"
  [ "$code" = 200 ] || fail "$name: POST /legion/v1/agents/suspend answered $code: $(head -c 400 "$d/controller-suspend.json")"
}

readback_json() {
  local db=$1
  jq -n --argjson versions "$(versions_json "$db")" --argjson claims "$(claims_json "$db")" \
    --argjson column "$(suspended_by_column "$db")" --argjson boots "$(boots_json "$db")" --argjson leaders "$(leaders_json "$db")" \
    '{schema_version: {count: ($versions | length), newest: ($versions | max), versions: $versions},
      claims_suspended_by_column: $column, claims: $claims, daemon_boot: $boots, leader: $leaders}'
}

producer_done() { [ -f "$work/fixtures/$1.ok" ]; }
produce() {
  local name=$1 status
  producer_done "$name" && return 0
  [ ! -f "$work/fixtures/$name.failed" ] || fail "producer $name: $(cat "$work/fixtures/$name.failed")"
  note "producing fixture $name"
  set +e
  (
    set -e
    rig_failure_file=$work/fixtures/$name.failed
    command_not_found_handle() { producer_missing "$1"; }
    command_log=$work/fixtures/$name.commands
    : >"$command_log"
    reset_daemons
    trap stop_case_daemons EXIT
    "produce_${name//-/_}"
    touch "$work/fixtures/$name.ok"
  )
  status=$?
  set -e
  [ "$status" = 0 ] && producer_done "$name" && return 0
  [ -s "$work/fixtures/$name.failed" ] || printf 'producer %s exited %s before it named why; see the run log\n' "$name" "$status" >"$work/fixtures/$name.failed"
  fail "producer $name: $(cat "$work/fixtures/$name.failed")"
}

producer_missing() {
  printf 'the producer step needs the command %s, which is neither a function of the driver nor on PATH\n' "$1" >>"$rig_failure_file"
  printf 'v36-forward-repair: the producer step needs the command %s, which is neither a function of the driver nor on PATH\n' "$1" >&2
  return 127
}

external_produce() {
  local name=$1 dir=$evidence/fixtures status
  producer_done "$name" && return 0
  [ ! -f "$work/fixtures/$name.failed" ] || return 1
  note "producing fixture $name"
  set +e
  (
    set -e
    rig_failure_file=$dir/$name.failed
    command_not_found_handle() { producer_missing "$1"; }
    command_log=$dir/$name.commands
    : >"$command_log"
    reset_daemons
    trap stop_case_daemons EXIT
    workflow_produce "$name" "$dir"
  )
  status=$?
  set -e
  if [ "$status" = 0 ] && [ -f "$dir/$name.manifest.json" ]; then
    touch "$work/fixtures/$name.ok"
    return 0
  fi
  [ -s "$dir/$name.failed" ] || printf 'producer %s exited %s before it named why; see the run log\n' "$name" "$status" >"$dir/$name.failed"
  cp "$dir/$name.failed" "$work/fixtures/$name.failed"
  return 1
}

write_manifest() {
  local name=$1 db=$2 bin=$3 project=$4 dump=$5 extra=${6:-'{}'}
  jq -n --arg fixture "$name" --arg project "$project" --arg dumpFile "$(basename "$dump")" \
    --arg dumpSha "$(sha "$dump")" --argjson bytes "$(stat -c %s "$dump")" --slurpfile build "$bin/build.json" \
    --rawfile commands "$work/fixtures/$name.commands" --argjson readback "$(readback_json "$db")" \
    --arg dumpCommand "pg_dump --format=custom --no-owner --no-privileges -d <fixture database> -f $(basename "$dump")" \
    --arg writtenAt "$(now)" --argjson extra "$extra" --arg db "$db" '
    {format: "v36-forward-repair/1", fixture: $fixture, project: $project, written_at: $writtenAt,
     database_when_dumped: $db,
     dump: {file: $dumpFile, sha256: $dumpSha, bytes: $bytes, command: $dumpCommand},
     producer: {commit: $build[0].commit, tree: $build[0].tree, binaries: $build[0].binaries},
     commands: ($commands | split("\n") | map(select(. != ""))),
     schema_version: {count: $readback.schema_version.count, newest: $readback.schema_version.newest, versions: $readback.schema_version.versions},
     readback: ($readback | del(.schema_version))} + $extra' >"$evidence/fixtures/$name.manifest.json"
  cp "$evidence/fixtures/$name.manifest.json" "$work/fixtures/$name.manifest.json"
}

dump_fixture() {
  local name=$1 db=$2
  "$pg_bin/pg_dump" --format=custom --no-owner --no-privileges -h "$pg_sock" -p "$pg_port" -U fixture -d "$db" \
    -f "$evidence/fixtures/$name.dump" || fail "pg_dump of $db failed"
}

produce_proof_1() {
  local bin db=v36_fx_proof_1 role token
  require_build "$old_ref" old
  bin=$built_dir
  create_db "$db"
  daemon_start producer_proof_1 "$bin" "$db" PROOF
  daemon_await_health producer_proof_1 "$health_seconds" || fail 'the old daemon did not serve /healthz'
  for role in architect implementer tester; do spawn_claim producer_proof_1 PROOF-1 "$role"; done
  for role in architect implementer tester; do await_live producer_proof_1 "$(token_of PROOF PROOF-1 "$role")"; done
  token=$(token_of PROOF PROOF-1 implementer)
  suspend_by_operator producer_proof_1 "$token"
  poll "$launch_seconds" claim_is producer_proof_1 "$token" suspended operator ||
    fail "$token did not read suspended by the operator: $(claim_row "$db" "$token")"
  suspend_by_controller producer_proof_1 PROOF-1 tester
  token=$(token_of PROOF PROOF-1 tester)
  poll "$launch_seconds" claim_is producer_proof_1 "$token" suspended controller ||
    fail "$token did not read suspended by the controller: $(claim_row "$db" "$token")"
  daemon_stop producer_proof_1 keep-workers
  driven "SIGTERM to the old daemon -> exit ${d_exit[producer_proof_1]}"
  [ "${d_exit[producer_proof_1]}" = 0 ] || fail "the old daemon exited ${d_exit[producer_proof_1]} on SIGTERM"
  dump_fixture proof-1 "$db"
  write_manifest proof-1 "$db" "$bin" PROOF "$evidence/fixtures/proof-1.dump" \
    "$(jq -cn --arg state "${d_state[producer_proof_1]}" '{producer_state_dir: $state}')"
  printf '%s\n' "${d_state[producer_proof_1]}" >"$work/fixtures/proof-1.state"
}

produce_clean() {
  local bin db=v36_fx_clean role
  require_build "$old_ref" old
  bin=$built_dir
  create_db "$db"
  daemon_start producer_clean "$bin" "$db" PROOF
  daemon_await_health producer_clean "$health_seconds" || fail 'the old daemon did not serve /healthz'
  for role in architect implementer; do spawn_claim producer_clean PROOF-1 "$role"; done
  for role in architect implementer; do await_live producer_clean "$(token_of PROOF PROOF-1 "$role")"; done
  daemon_stop producer_clean keep-workers
  driven "SIGTERM to the old daemon -> exit ${d_exit[producer_clean]}"
  [ "${d_exit[producer_clean]}" = 0 ] || fail "the old daemon exited ${d_exit[producer_clean]} on SIGTERM"
  dump_fixture clean "$db"
  write_manifest clean "$db" "$bin" PROOF "$evidence/fixtures/clean.dump" \
    "$(jq -cn --arg state "${d_state[producer_clean]}" '{producer_state_dir: $state}')"
}

stop_row() {
  local row forms converted=null
  row=$(sql "$1" "select coalesce((select jsonb_build_object('token', j->'token', 'state', j->'state', 'generation', j->'generation',
    'session', j->'session', 'locator', j->'locator', 'retired', j->'retired', 'stopped_at', j->'stopped_at',
    'retired_at_write_mark', j->'retired_at_write_mark', 'suspended_by', j->'suspended_by', 'end_kept_task', j->'end_kept_task',
    'over', j->'over', 'release_stopped', j->'release_stopped', 'last_start_row', j->'last_start_row',
    'stopped_start_row', j->'stopped_start_row', 'outbox_position', $outbox_position_sql)
    from (select to_jsonb(c) as j from claims c) s where j->>'token' = '$(sql_text "$2")'), 'null'::jsonb)") || return 1
  [ -n "${3:-}" ] || { printf '%s\n' "$row"; return 0; }
  forms=$(stop_forms_of "$3")
  [ "$(jq -r '.operator? // false' <<<"$forms")" != true ] || converted=$(converted_stop_of "$3" "$2")
  jq -c --argjson f "$forms" --argjson o "$converted" 'if . == null then null else . + {stop_forms: $f, converted_stop_row: $o} end' <<<"$row"
}
outbox_position_sql="(select coalesce(pg_sequence_last_value(pg_get_serial_sequence('outbox', 'id')::regclass), 0))"
outbox_position() { sql "$1" "select $outbox_position_sql"; }
stop_forms() {
  local column operator
  column=$(git -C "$root" ls-tree --name-only "$1" -- packages/daemon/internal/store/migrations/20261225183748_issue_stopped_by.up.sql) || { printf 'null\n'; return 0; }
  operator=$(git -C "$root" ls-tree --name-only "$1" -- packages/daemon/internal/api/contract_20261228011314_converted-stop-row.go) || { printf 'null\n'; return 0; }
  jq -cn --arg c "$column" --arg o "$operator" '{column: ($c != ""), operator: ($o != "")}'
}
stop_forms_of() {
  local commit
  commit=$(jq -r '.commit // empty' "${d_bin[$1]:-}/build.json" 2>/dev/null) || commit=''
  if [ -n "$commit" ]; then stop_forms "$commit"; else printf 'null\n'; fi
}
converted_stop_of() {
  local out
  out=$(cli "$1" claims list --json 2>/dev/null) || { printf 'null\n'; return 0; }
  jq -c --arg t "$2" '[.claims[]? | select(.token? == $t)] | if length == 1 then (.[0].convertedStopRow // 0) else null end' <<<"$out" 2>/dev/null ||
    printf 'null\n'
}
newer_start_of() {
  [[ $3 =~ ^[0-9]+$ ]] || return 1
  sql "$1" "select coalesce((select jsonb_build_object('id', o.id, 'write_mark', to_jsonb(o)->'write_mark', 'attempts', o.attempts,
    'leased', o.lease_token <> '' or o.lease_until is not null) from outbox o where o.kind = 'supervise' and o.payload->>'op' = 'start'
    and o.payload->>'token' = '$(sql_text "$2")' and o.id > $3 order by o.id limit 1), 'null'::jsonb)"
}
start_archived() {
  local present
  [[ $2 =~ ^[0-9]+$ ]] || return 1
  present=$(sql "$1" "select to_regclass('public.upgrade_archived_rows') is not null") || return 1
  [ "$present" = t ] || { printf '\n'; return 0; }
  sql "$1" "select coalesce((select reason from upgrade_archived_rows where relation = 'outbox' and row_key = '$2' limit 1), '')"
}
claim_stopped() {
  stop_row "${d_db[$1]}" "$2" | jq -e '.state == "retired" and .stopped_at != null and (.retired_at_write_mark // 0) > 0 and .locator == null' >/dev/null
}
holds_row_count() {
  local present
  present=$(sql "$1" "select to_regclass('public.claim_holds') is not null") || return 1
  [ "$present" = t ] || { printf '0\n'; return 0; }
  sql "$1" "select count(*) from claim_holds h where to_jsonb(h)->>'token' = '$(sql_text "$2")' and to_jsonb(h)->>'consumed_at' is null and ('$(sql_text "$3")' = '' or to_jsonb(h)->>'class' = '$(sql_text "$3")')"
}
source_kept() {
  local column by holds other
  column=$(sql "$1" "select exists (select 1 from information_schema.columns where table_schema = 'public' and table_name = 'claims' and column_name = 'suspended_by')") || { printf 'null\n'; return 0; }
  by=$(sql "$1" "select coalesce((select to_jsonb(c)->>'suspended_by' from claims c where c.token = '$(sql_text "$2")'), '')") || { printf 'null\n'; return 0; }
  holds=$(holds_row_count "$1" "$2" "$3") || { printf 'null\n'; return 0; }
  if [ "$column" = t ] && [ "$by" = "$3" ] || [ "$holds" -gt 0 ]; then printf 'true\n'; return 0; fi
  if [ "$column" = t ]; then printf 'false\n'; return 0; fi
  other=$(holds_row_count "$1" "$2" '') || { printf 'null\n'; return 0; }
  if [ "$other" -gt 0 ]; then printf 'null\n'; else printf 'false\n'; fi
}
start_row_json() {
  [[ $2 =~ ^[0-9]+$ ]] || { printf 'null\n'; return 0; }
  sql "$1" "select coalesce((select jsonb_build_object('id', o.id, 'write_mark', to_jsonb(o)->'write_mark', 'kind', o.kind,
    'op', o.payload->'op', 'role', o.payload->'role', 'token', o.payload->'token', 'attempts', o.attempts,
    'leased', o.lease_token <> '' or o.lease_until is not null, 'created_at', o.created_at) from outbox o where o.id = $2), 'null'::jsonb)"
}
start_sample() {
  [[ $3 =~ ^[0-9]+$ ]] || return 1
  sql "$1" "select jsonb_build_object('at', now(),
    'row', (select jsonb_build_object('attempts', o.attempts, 'leased', o.lease_token <> '' or o.lease_until is not null) from outbox o where o.id = $3),
    'claim', (select jsonb_build_object('state', j->'state', 'generation', j->'generation', 'last_start_row', j->'last_start_row',
      'located', coalesce(j->'locator', 'null'::jsonb) <> 'null'::jsonb)
      from (select to_jsonb(c) as j from claims c) s where j->>'token' = '$(sql_text "$2")'))"
}
start_pending() {
  local n
  [[ $2 =~ ^[0-9]+$ ]] || { printf 'null\n'; return 0; }
  n=$(sql "$1" "select count(*) from outbox where id = $2") || { printf 'null\n'; return 0; }
  if [ "$n" -gt 0 ]; then printf 'true\n'; else printf 'false\n'; fi
}
open_holds_count() {
  local present
  present=$(sql "$1" "select to_regclass('public.claim_holds') is not null") || return 1
  [ "$present" = t ] || { printf '0\n'; return 0; }
  sql "$1" "select count(*) from claim_holds h where h.token = '$(sql_text "$2")' and h.consumed_at is null"
}
stop_kept() {
  local row holds
  row=$(stop_row "$1" "$2" "${3:-}") || { printf 'null\n'; return 0; }
  holds=$(open_holds_count "$1" "$2") || { printf 'null\n'; return 0; }
  judge_stop_record "$row" "$holds"
}
deliver_task='a task the v36 forward repair driver delivers to a stopped claim'
owed_for() {
  local n
  n=$(sql "$1" "select count(*) from pending_task_deliveries where claim_token = '$(sql_text "$2")' and task = '$(sql_text "$deliver_task")'") || { printf 'null\n'; return 0; }
  printf '%s\n' "$n"
}
serving() { if healthz "$1" >/dev/null; then printf 'true\n'; else printf 'false\n'; fi; }

produce_stopped() {
  local bin db=v36_fx_stopped role token status=0 out
  require_build "$old_ref" old
  bin=$built_dir
  create_db "$db"
  daemon_start producer_stopped "$bin" "$db" PROOF
  daemon_await_health producer_stopped "$health_seconds" || fail 'the old daemon did not serve /healthz'
  for role in architect implementer; do spawn_claim producer_stopped PROOF-1 "$role"; done
  for role in architect implementer; do await_live producer_stopped "$(token_of PROOF PROOF-1 "$role")"; done
  token=$(token_of PROOF PROOF-1 implementer)
  out=${d_dir[producer_stopped]}/stop.out
  cli producer_stopped claims stop --claim "$token" --json >"$out" 2>&1 || status=$?
  driven "legion claims stop --claim $token --json --operator-token-file <operator token file> --port <daemon port> --wait ${launch_seconds}s -> exit $status"
  [ "$status" = 0 ] || fail "legion claims stop --claim $token exited $status: $(head -c 400 "$out")"
  poll "$launch_seconds" claim_stopped producer_stopped "$token" ||
    fail "$token did not read retired with a stop time and a mark: $(stop_row "$db" "$token")"
  daemon_stop producer_stopped keep-workers
  driven "SIGTERM to the old daemon -> exit ${d_exit[producer_stopped]}"
  [ "${d_exit[producer_stopped]}" = 0 ] || fail "the old daemon exited ${d_exit[producer_stopped]} on SIGTERM"
  dump_fixture stopped "$db"
  write_manifest stopped "$db" "$bin" PROOF "$evidence/fixtures/stopped.dump" \
    "$(jq -cn --arg state "${d_state[producer_stopped]}" --argjson stopped "$(stop_row "$db" "$token")" \
      '{producer_state_dir: $state, stopped_claim: $stopped}')"
}

workflow_token() {
  case $1 in
    suspended) token_of PROOF PROOF-1 implementer ;;
    stopped) token_of PROOF PROOF-2 implementer ;;
  esac
}
workflow_issue() { case $1 in suspended) printf 'PROOF-1\n' ;; stopped) printf 'PROOF-2\n' ;; esac; }
workflow_stop_source() {
  case $1 in
    suspended) source_kept "$2" "$3" operator ;;
    stopped) stop_kept "$2" "$3" "${4:-}" ;;
  esac
}

produce_workflow() {
  local bin db=v36_fx_workflow name=producer_workflow token status=0 out kind class barrier='' barrier_start=''
  require_build "$old_ref" old
  bin=$built_dir
  workflow_up "$old_commit"
  class_prepare
  create_db "$db"
  daemon_start "$name" "$bin" "$db" PROOF workflow
  daemon_await_health "$name" "$health_seconds" || fail 'the old daemon with the Dispatch workflow did not serve /healthz'
  workflow_open_step PROOF-1 "$name"
  token=$(workflow_token suspended)
  suspend_by_operator "$name" "$token"
  poll "$launch_seconds" claim_is "$name" "$token" suspended operator ||
    fail "$token did not read suspended by the operator: $(claim_row "$db" "$token")"
  [ "$(task_rows "$db" "$token")" = 0 ] ||
    fail "the operator suspension kept $token's phase task, whose turn had ended, so PROOF-1 is not the store this producer makes"
  workflow_open_step PROOF-2 "$name"
  token=$(workflow_token stopped)
  out=${d_dir[$name]}/stop.out
  cli "$name" claims stop --claim "$token" --json >"$out" 2>&1 || status=$?
  driven "legion claims stop --claim $token --json --operator-token-file <operator token file> --port <daemon port> --wait ${launch_seconds}s -> exit $status"
  [ "$status" = 0 ] || fail "legion claims stop --claim $token exited $status: $(head -c 400 "$out")"
  poll "$launch_seconds" claim_stopped "$name" "$token" ||
    fail "$token did not read retired with a stop time and a mark: $(stop_row "$db" "$token")"
  for kind in suspended stopped; do
    [ "$(workflow_owns_step "$db" "$(workflow_issue "$kind")" "$(workflow_token "$kind")")" = true ] ||
      fail "after the stop, $(workflow_token "$kind") does not own the open step of $(workflow_issue "$kind"): $(workflow_steps "$db")"
  done
  for class in kept_phase_task start_outlived; do
    set +e
    (
      set -e
      rig_failure_file=$work/fixtures/workflow.$class.failed
      : >"$rig_failure_file"
      "produce_class_$class" "$name" "$db"
    )
    status=$?
    set -e
    [ "$status" = 0 ] || [ -s "$work/fixtures/workflow.$class.failed" ] ||
      printf 'its steps exited %s before they named why; see the run log\n' "$status" >"$work/fixtures/workflow.$class.failed"
    [ "$status" != 0 ] || rm -f "$work/fixtures/workflow.$class.failed"
  done
  [ ! -s "$work/fixtures/workflow.barrier" ] || read -r barrier barrier_start <"$work/fixtures/workflow.barrier"
  daemon_stop "$name" keep-workers
  driven "SIGTERM to the old daemon -> exit ${d_exit[$name]}"
  [ "${d_exit[$name]}" = 0 ] || fail "the old daemon exited ${d_exit[$name]} on SIGTERM"
  dump_fixture workflow "$db"
  if [ -n "$barrier" ]; then
    started_at[$barrier]=$barrier_start
    stop_pid "$barrier"
    row=$(cat "$work/fixtures/workflow.start_outlived.row")
    poll 30 row_free "$db" "$row" ||
      fail "outbox row $row of $db was still locked 30 s after the driver's barrier connection (pid $barrier) ended"
    driven "the driver's barrier connection (pid $barrier) ended after the dump; its backend ended with it (client_connection_check_interval 1s), its transaction rolled back and outbox row $row was free again; it wrote nothing"
  fi
  for class in kept_phase_task start_outlived; do
    if [ -s "$work/fixtures/workflow.$class.failed" ]; then
      jq -cn --arg c "$class" --arg why "$(cat "$work/fixtures/workflow.$class.failed")" '{class: $c, produced: false, why: $why}' >"$work/fixtures/workflow.$class.after.json"
    else
      class_readback "claim.$(class_family "$class").$class" "$db" "$(class_issue "$class")" >"$work/fixtures/workflow.$class.after.json"
    fi
  done
  "$pg_bin/pg_dump" --format=custom --no-owner --no-privileges -h "$pg_sock" -p "$pg_port" -U fixture -d v36_dispatch \
    -f "$evidence/fixtures/workflow.dispatch.dump" || fail 'pg_dump of the Dispatch database failed'
  write_manifest workflow "$db" "$bin" PROOF "$evidence/fixtures/workflow.dump" \
    "$(jq -cn --arg state "${d_state[$name]}" --argjson steps "$(workflow_steps "$db")" --slurpfile up "$work/workflow/up.json" \
      --slurpfile services "$work/workflow/build.json" --arg dispatchSha "$(sha "$evidence/fixtures/workflow.dispatch.dump")" \
      --argjson suspended "$(claim_row "$db" "$(workflow_token suspended)")" --argjson stopped "$(stop_row "$db" "$(workflow_token stopped)")" \
      '{producer_state_dir: $state, steps: $steps, open_step_owners: {suspended: $suspended, stopped: $stopped},
        workflow: {services: $services[0], run: ($up[0] | del(.githubCA)),
          dispatch_dump: {file: "workflow.dispatch.dump", sha256: $dispatchSha, database: "v36_dispatch"}}}')"
  class_manifest
}

class_issue() { case $1 in kept_phase_task) printf 'PROOF-3\n' ;; start_outlived) printf 'PROOF-4\n' ;; esac; }
class_family() { case $1 in kept_phase_task) printf 'suspended\n' ;; start_outlived) printf 'retired\n' ;; esac; }

class_bin='' class_unread=''
class_prepare() {
  local bad
  [ -z "$class_bin$class_unread" ] || return 0
  if ! build_revision "$class_ref" class; then
    class_unread="the build of --class-commit $class_ref failed: $(cat "$work/build-error")"
    return 0
  fi
  bad=$(jq -r '.checks | to_entries | map(select(.value != true) | .key) | join(", ")' "$built_dir/build.json")
  if [ -n "$bad" ]; then
    class_unread="the binaries of --class-commit $class_ref do not hold the build checks: $bad"
  elif [ "$(has_precheck "$built_dir")" != listed ]; then
    class_unread="legion store --help of --class-commit $class_ref ($(jq -r .commit "$built_dir/build.json")) lists no precheck, so no candidate condition reads the class"
  else
    class_bin=$built_dir
  fi
}

class_readback() {
  local class=$1 db=$2 issue=$3 file status=0 out
  if [ -z "$class_bin" ]; then
    jq -cn --arg c "$class" --arg why "${class_unread:-no class commit was built}" '{class: $c, read: false, why: $why}'
    return 0
  fi
  file=$(mktemp "$work/dsn.XXXXXX")
  printf '%s\n' "$(dsn_of "$db")" >"$file"
  out=$(clean_env "$work" "$class_bin/legion" store precheck --postgres-dsn-file "$file" --project PROOF 2>/dev/null) || status=$?
  rm -f "$file"
  jq -cn --arg c "$class" --arg i "$issue" --argjson exit "$status" --arg out "$out" --arg commit "$(jq -r .commit "$class_bin/build.json")" '
    ($out | try fromjson catch null) as $r |
    if ($r | type) != "object" then {class: $c, read: false, exit: $exit, why: "the precheck printed no report", output: $out[0:2000]}
    else [($r.findings // [])[], ($r.reported // [])[] | select(.condition == $c)] as $e |
      ([($r.checks // [])[] | select(.name == "suspension_preservation")][0].status // null) as $check |
      {class: $c, issue: $i, commit: $commit, command: "legion store precheck --postgres-dsn-file <file> --project PROOF",
       exit: $exit, status: $r.status, suspensionCheck: $check, read: ($check == "clean" or $check == "refused"),
       entries: $e, rows: ([$e[].rows] | add // 0), issues: ([$e[].issues[]?] | unique), namesIssue: any($e[].issues[]?; . == $i)} end'
}

class_before() {
  class_readback "claim.$(class_family "$1").$1" "$2" "$(class_issue "$1")" >"$work/fixtures/workflow.$1.before.json"
  driven "readback before the class forms: $(jq -c '{class, read, suspensionCheck, rows, issues, why}' "$work/fixtures/workflow.$1.before.json")"
}

task_rows() {
  sql "$1" "select count(*) from pending_task_deliveries where claim_token = '$(sql_text "$2")' and phase <> ''"
}
task_row_owed() { [ "$(task_rows "${d_db[$1]}" "$2")" -gt 0 ]; }

produce_class_kept_phase_task() {
  local name=$1 db=$2 issue token pid start
  issue=$(class_issue kept_phase_task)
  token=$(token_of PROOF "$issue" implementer)
  workflow_plan "$issue" "$name"
  spawn_claim "$name" "$issue" implementer
  await_running "$name" "$token"
  pid=$(standins_for "$name" "$token" | jq -r '[.[] | .pid] | last // empty')
  start=$(proc_start "$pid")
  [ -n "$pid" ] && [ -n "$start" ] || fail "no live stand-in of $token to hold"
  class_before kept_phase_task "$db"
  kill -STOP "$pid"
  driven "SIGSTOP to $token's stand-in (pid $pid), a controlled interruption: it can take no task, so the phase task stays unconfirmed"
  workflow_gate "$issue" "$name"
  poll "$launch_seconds" task_row_owed "$name" "$token" ||
    fail "the gate of $issue gave $token no phase task row within $launch_seconds s"
  suspend_by_operator "$name" "$token"
  poll "$launch_seconds" claim_is "$name" "$token" suspended operator ||
    fail "$token did not read suspended by the operator: $(claim_row "$db" "$token")"
  if [ "$(proc_start "$pid")" = "$start" ]; then
    kill -KILL "$pid"
    driven "SIGKILL to the held stand-in (pid $pid) once the store read the claim suspended"
  fi
  [ "$(task_rows "$db" "$token")" -gt 0 ] ||
    fail "the operator suspension retired $token's phase task: no pending_task_deliveries row with a phase is left"
}

outbox_start_row() {
  sql "$1" "select coalesce(max(id), 0) from outbox where issue = '$(sql_text "$2")' and kind = 'supervise'
    and payload->>'op' = 'start' and payload->>'role' = 'implementer'"
}
start_row_queued() { [ "$(outbox_start_row "${d_db[$1]}" "$2")" -gt 0 ]; }
row_locked() {
  ! psql_run -d "$1" -c "begin" -c "select id from outbox where id = $2 for update nowait" -c "rollback" >/dev/null 2>&1
}
row_free() { ! row_locked "$@"; }

produce_class_start_outlived() {
  local name=$1 db=$2 issue token row status=0 out barrier_pid
  issue=$(class_issue start_outlived)
  token=$(token_of PROOF "$issue" implementer)
  workflow_plan "$issue" "$name"
  spawn_claim "$name" "$issue" implementer
  await_running "$name" "$token"
  suspend_by_operator "$name" "$token"
  poll "$launch_seconds" claim_is "$name" "$token" suspended operator ||
    fail "$token did not read suspended by the operator: $(claim_row "$db" "$token")"
  workflow_gate "$issue" "$name"
  poll "$launch_seconds" start_row_queued "$name" "$issue" ||
    fail "the gate of $issue queued no supervise start for its suspended implementer within $launch_seconds s"
  row=$(outbox_start_row "$db" "$issue")
  printf '%s\n' "$row" >"$work/fixtures/workflow.start_outlived.row"
  class_before start_outlived "$db"
  start_process v36_barrier "$pg_bin/psql" -X -q -At -h "$pg_sock" -p "$pg_port" -U fixture -d "$db" \
    -c "set application_name = 'v36-barrier'" -c "set client_connection_check_interval = '1s'" -c "begin" -c "select id from outbox where id = $row for update" -c "select pg_sleep(86400)"
  barrier_pid=$(daemon_pid v36_barrier)
  printf '%s %s v36_barrier -\n' "$barrier_pid" "${started_at[$barrier_pid]:-gone}" >>"$work/procs"
  printf '%s %s\n' "$barrier_pid" "${started_at[$barrier_pid]:-gone}" >"$work/fixtures/workflow.barrier"
  poll 60 row_locked "$db" "$row" || fail "the driver's barrier connection did not take the row lock on outbox row $row"
  driven "barrier: a driver connection holds select … for update on outbox row $row (supervise start of $token) until the dump; it writes no row"
  out=${d_dir[$name]}/stop-$issue.out
  cli "$name" claims stop --claim "$token" --json >"$out" 2>&1 || status=$?
  driven "legion claims stop --claim $token --json --operator-token-file <operator token file> --port <daemon port> --wait ${launch_seconds}s -> exit $status"
  [ "$status" = 0 ] || fail "legion claims stop --claim $token exited $status: $(head -c 400 "$out")"
  poll "$launch_seconds" claim_stopped "$name" "$token" ||
    fail "$token did not read retired with a stop time and a mark: $(stop_row "$db" "$token")"
  [ "$(sql "$db" "select count(*) from outbox where id = $row")" = 1 ] || fail "outbox row $row is gone after the stop"
}

class_manifest() {
  local m=$evidence/fixtures/workflow.manifest.json class rows='{}' before after
  for class in kept_phase_task start_outlived; do
    before=$work/fixtures/workflow.$class.before.json
    after=$work/fixtures/workflow.$class.after.json
    rows=$(jq -c --arg c "$class" --arg i "$(class_issue "$class")" --slurpfile b <(cat "$before" 2>/dev/null || echo null) \
      --slurpfile a <(cat "$after" 2>/dev/null || echo null) --arg start "$(cat "$work/fixtures/workflow.$class.row" 2>/dev/null || true)" '
      ($b[0] // null) as $b | ($a[0] // null) as $a |
      . + {($c): ({issue: $i, before: $b, after: $a,
        observed: ($a != null and $a.read == true and $a.namesIssue == true and $b != null and $b.read == true and ($b.namesIssue | not))}
        + (if $start == "" then {} else {startRow: ($start | tonumber)} end))}' <<<"$rows")
  done
  jq --argjson classes "$rows" '. + {classes: $classes}' "$m" >"$m.new" && mv "$m.new" "$m"
  cp "$m" "$work/fixtures/workflow.manifest.json"
}

workflow_boots() {
  local out=$work/workflow/boots.json status
  [ ! -f "$out" ] || return 0
  set +e
  (
    set -e
    rig_failure_file=''
    reset_daemons
    trap stop_case_daemons EXIT
    workflow_boots_run "$out"
  )
  status=$?
  set -e
  [ -f "$out" ] || jq -cn --arg reason "the workflow boots stopped at status $status before they judged; see the run log" \
    '{control: null, repair: null, reason: $reason}' >"$out"
}

workflow_judged() {
  local name=$1 db=$2 kind=$3 before=$4 after reg kept held boot
  after=$(claim_row "$db" "$(workflow_token "$kind")")
  reg=$(standins_for "$name" "$(workflow_token "$kind")")
  kept=$(workflow_stop_source "$kind" "$db" "$(workflow_token "$kind")" "$name")
  held=$(judge_kept "$before" "$after" "$reg" "$kept")
  case $kind in
    suspended) boot=$held ;;
    stopped) boot=$(judge_stop_held "$before" "$(jq -cn --argjson a "$after" --argjson reg "$reg" --argjson kept "$kept" '{after: $a, standins: $reg, stopKept: $kept}')") ;;
  esac
  jq -cn --argjson before "$before" --argjson after "$after" --argjson reg "$reg" --argjson kept "$kept" --argjson judge "$held" \
    --argjson boot "$boot" --argjson claim "$(judge_kept "$before" "$after" "$reg" true)" --arg story "$(hold_story "$before" "$after" "$reg" "$kept" none)" \
    '{judge: $judge, boot: $boot, claimKept: $claim, story: $story, after: $after, standins: $reg, stopKept: $kept}'
}
judge_sees_restart() {
  jq -n --arg answer "$1" --argjson j "$2" 'if $answer == "accepted" and $j.claimKept == false then true else null end'
}
workflow_refusal_class() {
  case $1 in
    suspended) printf '%s\n' "$deliberate_class" ;;
    stopped) printf '%s\n' "$stop_class" ;;
  esac
}

workflow_boots_run() {
  local out=$1 obin rbin db name kind token before window up control repair status text answer judged line issue
  local -A befores=()
  require_build "$old_ref" old
  obin=$built_dir
  require_build "$repair_ref" repair
  rbin=$built_dir
  restore_copy "$evidence/fixtures/workflow.dump" wf_old
  db=$copy_db
  control='{}'
  for kind in suspended stopped; do
    befores[$kind]=$(claim_row "$db" "$(workflow_token "$kind")")
    control=$(jq -c --arg k "$kind" --argjson b "${befores[$kind]}" --argjson owns "$(workflow_owns_step "$db" "$(workflow_issue "$kind")" "$(workflow_token "$kind")")" \
      '. + {($k): {before: $b, ownsOpenStep: $owns}}' <<<"$control")
  done
  name=$(next_name wf_old)
  daemon_start "$name" "$obin" "$db" PROOF workflow
  if daemon_await_health "$name" "$health_seconds"; then
    window=$(stop_window)
    sleep "$window"
    up=$(serving "$name")
    for kind in suspended stopped; do
      judged=$(workflow_judged "$name" "$db" "$kind" "${befores[$kind]}")
      control=$(jq -c --arg k "$kind" --argjson j "$judged" --argjson up "$up" --argjson w "$window" \
        '.[$k] += {keptAtBoot: (if $up then $j.boot else null end), atBoot: $j, watchedSeconds: $w, serving: $up}' <<<"$control")
    done
    for kind in suspended stopped; do
      token=$(workflow_token "$kind")
      status=0
      case $kind in
        suspended) text=$(cli "$name" claims resume --claim "$token" 2>&1) || status=$? ;;
        stopped) text=$(cli "$name" claims retry --claim "$token" 2>&1) || status=$? ;;
      esac
      answer=$(answer_of "$status" "$text" "$(case $kind in suspended) echo "$suspension_refusal" ;; stopped) echo "$stop_refusal" ;; esac)" "$token $(workflow_issue "$kind")")
      [ "$answer" != accepted ] || poll "$launch_seconds" relaunched "$name" "$token" "${befores[$kind]}" || true
      judged=$(workflow_judged "$name" "$db" "$kind" "${befores[$kind]}")
      control=$(jq -c --arg k "$kind" --argjson j "$judged" --arg answer "$answer" --arg text "$text" --argjson exit "$status" \
        --arg action "$(case $kind in suspended) echo 'legion claims resume --claim' ;; stopped) echo 'legion claims retry --claim' ;; esac)" \
        --argjson sees "$(judge_sees_restart "$answer" "$judged")" \
        '.[$k] += {seesRestart: $sees,
          restartAction: {command: $action, exit: $exit, answer: $answer, said: $text, after: $j}}' <<<"$control")
    done
  else
    control=$(jq -c --arg e "${d_exit[$name]:-timeout}" '. + {unserved: "the old daemon did not serve on the copy (exit \($e))"}' <<<"$control")
  fi
  daemon_stop "$name"
  control=$(jq -c --arg db "$db" --arg log "$evidence/logs/$name.log" '. + {database: $db, daemonLog: $log}' <<<"$control")
  restore_copy "$evidence/fixtures/workflow.dump" wf_new
  db=$copy_db
  name=$(next_name wf_new)
  boot_observe "$name" "$rbin" "$db" PROOF workflow
  repair=$(jq -cn --arg state "$bo_state" --arg exit "$bo_exit" --argjson seconds "$bo_seconds" --arg db "$db" --arg log "$evidence/logs/$name.log" \
    '{bootState: $state, bootExit: (if $exit == "" then null else ($exit | tonumber) end), seconds: $seconds, database: $db, daemonLog: $log}')
  if [ "$bo_state" = served ]; then
    window=$(stop_window)
    poll "$window" all_relaunched "$name" "$(jq -sc . <<<"${befores[suspended]}${befores[stopped]}")" || true
    up=$(serving "$name")
    for kind in suspended stopped; do
      judged=$(workflow_judged "$name" "$db" "$kind" "${befores[$kind]}")
      issue=$(workflow_issue "$kind")
      line=$(grep -F -- "\"issue\":\"$issue\"" "$evidence/logs/$name.log" | grep -E 'boot starts a queued claim|behind the entry it stands on' | head -n 1 | jq -r '.msg' 2>/dev/null || true)
      repair=$(jq -c --arg k "$kind" --argjson j "$judged" --argjson up "$up" --argjson w "$window" --arg line "$line" \
        '. + {($k): {judgeAtBoot: (if $up then $j.boot else null end), atBoot: $j, watchedSeconds: $w, serving: $up,
          bootLine: (if $line == "" then null else $line end)}}' <<<"$repair")
    done
    daemon_stop "$name"
  else
    daemon_stop "$name"
    for kind in suspended stopped; do
      repair=$(jq -c --arg k "$kind" --arg refusal "$(refusal_line "$name" "$(workflow_issue "$kind")" "$(workflow_refusal_class "$kind")")" \
        --argjson kept "$(workflow_stop_source "$kind" "$db" "$(workflow_token "$kind")")" \
        '. + {($k): {refusalLine: (if $refusal == "" then null else $refusal end), stopKept: $kept}}' <<<"$repair")
    done
    uncontested_check
    repair=$(jq -c --argjson schema "$(judge_schema_unchanged "$bo_versions_before" "$bo_versions_after" "$bo_fp_before" "$bo_fp_after")" \
      --argjson uncontested "$(jq .serves "$work/uncontested.json")" '. + {schemaUnchanged: $schema, uncontestedServes: $uncontested}' <<<"$repair")
  fi
  jq -cn --argjson control "$control" --argjson repair "$repair" '{control: $control, repair: $repair}' >"$out"
}

judge_workflow_restart() {
  jq -n --argjson r "$1" --arg k "$2" '
    if $r == null then null
    elif $r.bootState == "served" then $r[$k].judgeAtBoot
    elif $r.bootState == "exited" and $r.bootExit != 0 and $r.schemaUnchanged == true and $r.uncontestedServes == true
      and $r[$k].refusalLine != null and $r[$k].stopKept == true then true
    else null end'
}

workflow_restart_check() {
  local kind=$1 file=$work/workflow/boots.json control repair what holds
  case $kind in
    suspended) what="the implementer of PROOF-1, which the operator suspended while it owned the open step of its issue: the design turns that stop into a hold, so the boot must not start it" ;;
    stopped) what="the implementer of PROOF-2, which legion claims stop stopped with its mark while it owned the open step of its issue: the design keeps a retirement with a nonzero mark stopped through the conversion and every boot, so the boot must not start it, and its stop stays on record" ;;
  esac
  if [ -z "$workflow" ]; then
    check workflow-boot-restart null \
      "the run was not given --workflow, so no Dispatch workflow runs in this rig and the published boot restart (the workflow starts a claim that owns its issue's open step) is not seen"
    return 0
  fi
  if ! (
    rig_failure_file=''
    produce workflow
  ); then
    check workflow-boot-restart null "the workflow producer did not make its store: $(cat "$work/fixtures/workflow.failed" 2>/dev/null || echo 'see the run log')"
    return 0
  fi
  workflow_boots
  control=$(workflow_control_of "$file" "$kind")
  repair=$(jq -c '.repair' "$file")
  if [ "$(workflow_control_holds "$control")" = true ]; then
    check "workflow-boot-restart-control $kind" true \
      "on a copy of the workflow store the old daemon kept $what for $(jq .watchedSeconds <<<"$control") s after /healthz ($(jq -r .atBoot.story <<<"$control")), and the same judge says false once the operator restarts it ($(jq -r '.restartAction | "\(.command) \(.answer): \(.after.story)"' <<<"$control"))" "$control"
  else
    check "workflow-boot-restart-control $kind" null \
      "the old-daemon control on the workflow store did not hold, so the repair's boot is not judged on it: $(jq -c --arg reason "$(jq -r '.reason // ""' "$file")" 'if . == null then "no control ran: \($reason)" else {ownsOpenStep, keptAtBoot, seesRestart, unserved, atBoot: .atBoot.story, restart: .restartAction} end' <<<"$control")" "$control"
    check workflow-boot-restart null "the old-daemon control on the workflow store did not hold, see workflow-boot-restart-control $kind"
    return 0
  fi
  holds=$(judge_workflow_restart "$repair" "$kind")
  check workflow-boot-restart "$holds" \
    "$what: $(jq -r --arg k "$kind" 'if . == null then "the repair binary was not booted" elif .bootState == "served" then
      "the repair served /healthz \(.seconds) s after its start; \(.[$k].watchedSeconds) s later \(.[$k].atBoot.story), \(.[$k].atBoot.standins | length) worker(s) registered, the stop kept \(.[$k].stopKept // .[$k].atBoot.stopKept)\(if .[$k].bootLine then "; its log: \(.[$k].bootLine)" else "" end)"
      else "the repair did not serve (\(.bootState), exit \(.bootExit)): schema unchanged \(.schemaUnchanged), the copy of clean served \(.uncontestedServes), its log \(.[$k].refusalLine // "names no stop")" end' <<<"$repair")" \
    "$(jq -c --arg k "$kind" 'if . == null then null else {bootState, bootExit, seconds, daemonLog} + (.[$k] // {}) end' <<<"$repair")"
}
workflow_control_of() {
  jq -c --arg k "$2" '.control | if . == null then null else (.[$k] // null) + {unserved: .unserved, daemonLog: .daemonLog} end' "$1"
}
workflow_control_holds() {
  jq '. != null and .ownsOpenStep == true and .keptAtBoot == true and .seesRestart == true' <<<"$1"
}
workflow_verdict() {
  local file=$work/workflow/boots.json
  if [ -n "$workflow" ] && [ -f "$file" ] && [ "$(workflow_control_holds "$(workflow_control_of "$file" "$1")")" = true ]; then
    judge_workflow_restart "$(jq -c .repair "$file")" "$1"
  else
    printf 'null\n'
  fi
}

start_fixture() {
  local m
  case $1 in
    outlived)
      m=$work/fixtures/workflow.manifest.json
      jq -r --arg token "$(token_of PROOF "$(class_issue start_outlived)" implementer)" --arg dump "$evidence/fixtures/workflow.dump" \
        'if (.classes.start_outlived.startRow | type) == "number" then [$dump, .project, $token, .classes.start_outlived.issue, .classes.start_outlived.startRow] | @tsv else empty end' "$m" 2>/dev/null
      ;;
    ordinary)
      m=$evidence/fixtures/ordinary-start.manifest.json
      jq -r --arg dir "$evidence/fixtures" 'first(.rows[] | select(.id == "start")) as $r |
        if ($r.control.startRow | type) == "number" and (($r.tokens // []) | length) > 0
        then [$dir + "/" + .dump.file, .project, $r.tokens[0], $r.issue, $r.control.startRow] | @tsv else empty end' "$m" 2>/dev/null
      ;;
  esac
}

start_observed() {
  local name=$1 db=$2 token=$3 row=$4 before=$5 start=$6 samples=$work/starts/$1.samples.jsonl
  jq -cn --argjson before "$before" --argjson start "$start" --argjson after "$(stop_row "$db" "$token")" \
    --argjson pending "$(start_pending "$db" "$row")" --argjson reg "$(standins_for "$name" "$token")" --argjson up "$(serving "$name")" \
    --argjson samples "$(if [ -s "$samples" ]; then jq -sc . "$samples"; else echo null; fi)" --arg archived "$(start_archived "$db" "$row" || true)" \
    '{before: $before, start: $start, after: $after, startPending: $pending, standins: ($reg | length), serving: $up, workers: $reg, samples: $samples,
      archived: (if $archived == "" then null else $archived end)}'
}

start_watch() {
  local name=$1 db=$2 token=$3 kind=$4 row=$5 samples=$work/starts/$1.samples.jsonl until
  until=$((SECONDS + $(stop_window)))
  : >"$samples"
  while :; do
    start_sample "$db" "$token" "$row" >>"$samples" 2>/dev/null || printf 'null\n' >>"$samples"
    ((SECONDS < until)) || break
    sleep 0.5
  done
  [ "$kind" != ordinary ] || poll "$launch_seconds" standin_alive "$name" "$token" || true
}

judge_start_boot() {
  jq -n --arg kind "$1" --argjson r "$2" --argjson older "$(if [ "$(jq -r '.bootState // ""' <<<"$2")" = served ]; then judge_older_start "$(jq -c .observed <<<"$2")"; else echo null; fi)" \
    --argjson once "$(if [ "$(jq -r '.bootState // ""' <<<"$2")" = served ]; then judge_start_once "$(jq -c .observed <<<"$2")"; else echo null; fi)" '
    if $r == null then null
    elif $r.bootState == "served" then (if $r.observed.serving != true then null elif $kind == "outlived" then $older else $once end)
    elif $kind == "outlived" and $r.bootState == "exited" and $r.bootExit != 0 and $r.schemaUnchanged == true and $r.uncontestedServes == true
      and $r.refusalLine != null and $r.startPending == true then true
    else null end'
}

start_boots() {
  local kind=$1 out=$work/starts/$1.json status
  [ ! -f "$out" ] || return 0
  mkdir -p "$work/starts"
  set +e
  (
    set -e
    rig_failure_file=''
    reset_daemons
    trap stop_case_daemons EXIT
    start_boots_run "$kind" "$out"
  )
  status=$?
  set -e
  [ -f "$out" ] || jq -cn --arg reason "the start boots stopped at status $status before they judged; see the run log" \
    '{control: null, repair: null, reason: $reason}' >"$out"
}

start_boots_run() {
  local kind=$1 out=$2 dump project token issue row obin rbin db name before start control repair
  IFS=$'\t' read -r dump project token issue row < <(start_fixture "$kind") || true
  if [ -z "${row:-}" ]; then
    jq -cn --arg kind "$kind" '{control: null, repair: null, reason: "the \($kind) store names no start row, token and project to watch"}' >"$out"
    return 0
  fi
  require_build "$old_ref" old
  obin=$built_dir
  require_build "$repair_ref" repair
  rbin=$built_dir
  restore_copy "$dump" "st_old_$kind"
  db=$copy_db
  before=$(stop_row "$db" "$token")
  start=$(start_row_json "$db" "$row")
  name=$(next_name "st_old_$kind")
  daemon_start "$name" "$obin" "$db" "$project" workflow
  if daemon_await_health "$name" "$health_seconds"; then
    start_watch "$name" "$db" "$token" "$kind" "$row"
    control=$(jq -cn --argjson o "$(start_observed "$name" "$db" "$token" "$row" "$before" "$start")" '{bootState: "served", observed: $o}')
  else
    control=$(jq -cn --arg e "${d_exit[$name]:-timeout}" '{bootState: "unserved", unserved: "the old daemon did not serve on the copy (exit \($e))"}')
  fi
  daemon_stop "$name"
  control=$(jq -c --arg db "$db" --arg log "$evidence/logs/$name.log" '. + {database: $db, daemonLog: $log}' <<<"$control")
  restore_copy "$dump" "st_new_$kind"
  db=$copy_db
  name=$(next_name "st_new_$kind")
  boot_observe "$name" "$rbin" "$db" "$project" workflow
  repair=$(jq -cn --arg state "$bo_state" --arg exit "$bo_exit" --argjson seconds "$bo_seconds" --arg db "$db" --arg log "$evidence/logs/$name.log" \
    '{bootState: $state, bootExit: (if $exit == "" then null else ($exit | tonumber) end), seconds: $seconds, database: $db, daemonLog: $log}')
  if [ "$bo_state" = served ]; then
    start_watch "$name" "$db" "$token" "$kind" "$row"
    repair=$(jq -c --argjson o "$(start_observed "$name" "$db" "$token" "$row" "$before" "$start")" '. + {observed: $o}' <<<"$repair")
    daemon_stop "$name"
  else
    daemon_stop "$name"
    uncontested_check
    repair=$(jq -c --arg refusal "$(refusal_line "$name" "$issue" "$outlived_class")" --argjson pending "$(start_pending "$db" "$row")" \
      --argjson schema "$(judge_schema_unchanged "$bo_versions_before" "$bo_versions_after" "$bo_fp_before" "$bo_fp_after")" \
      --argjson uncontested "$(jq .serves "$work/uncontested.json")" \
      '. + {refusalLine: (if $refusal == "" then null else $refusal end), startPending: $pending, schemaUnchanged: $schema, uncontestedServes: $uncontested}' <<<"$repair")
  fi
  jq -cn --arg kind "$kind" --arg project "$project" --arg token "$token" --arg issue "$issue" --argjson row "$row" --argjson start "$start" \
    --argjson before "$before" --argjson control "$control" --argjson repair "$repair" \
    '{kind: $kind, project: $project, token: $token, issue: $issue, startRow: $row, start: $start, before: $before, control: $control, repair: $repair}' >"$out"
}

start_story() {
  jq -r 'if . == null then "not booted"
    elif .bootState == "served" then .observed | "\(if .startPending then "the start row is still queued" elif (.archived // null) != null then "the start row is gone, archived by the conversion as \(.archived)" else "the start row is gone" end), claim \(.after.state // "unread") \(if .before == null then "created with no claim before, generation" else "generation \(.before.generation) ->" end) \(.after.generation), last start row \(.after.last_start_row // "none"), \(.standins) worker(s) registered, daemon serving \(.serving); \(.samples | if type == "array" then "\(length) reading(s) across the window: last start rows seen \([.[] | objects | .claim.last_start_row] | unique | map(tostring) | join(",")), the start row seen leased \(any(.[] | objects; .row.leased? == true)), most attempts \([.[] | objects | .row.attempts? // 0] | max // 0), \([.[] | select(type != "object")] | length) unread" else "no reading across the window" end)"
    elif .bootState == "unserved" then .unserved
    else "the repair did not serve (\(.bootState), exit \(.bootExit)): schema unchanged \(.schemaUnchanged), the copy of clean served \(.uncontestedServes), the start row still queued \(.startPending), its log \(.refusalLine // "names no stop")" end' <<<"$1"
}

start_check() {
  local kind=$1 file=$work/starts/$1.json name what control holds
  case $kind in
    outlived)
      name='older-start-never-runs'
      what="the supervise start of the implementer of PROOF-4 in the workflow store, queued before legion claims stop stopped the claim, so its write mark is not above the stop's mark: the design keeps the old mark ordering, so a start whose write mark is not greater than the stop's mark never runs"
      ;;
    ordinary)
      name='ordinary-start-delivers-once'
      what="a supervise start in the ordinary-start store that no stop covers: it must still deliver, once (design line 427)"
      ;;
  esac
  if [ -z "$workflow" ]; then
    check "$name" null "the run was not given --workflow, so the store holding $what was not made"
    return 0
  fi
  if ! (
    rig_failure_file=''
    case $kind in outlived) produce workflow ;; ordinary) external_produce ordinary-start ;; esac
  ); then
    check "$name" null "the store holding $what was not made: $(cat "$work/fixtures/$(case $kind in outlived) echo workflow ;; ordinary) echo ordinary-start ;; esac).failed" 2>/dev/null || echo 'see the run log')"
    return 0
  fi
  start_boots "$kind"
  if [ "$(jq -r '.control.bootState // ""' "$file")" != served ]; then
    check "$name-control" null "no old-daemon control ran on that store: $(jq -r '.reason // .control.unserved // "see the run log"' "$file")" "$(jq -c . "$file")"
    check "$name" null "the old-daemon control did not run, so the repair is not judged on $what"
    return 0
  fi
  control=$(jq -c '.control' "$file")
  holds=$(judge_start_boot "$kind" "$control")
  if [ "$holds" = true ]; then
    check "$name-control" true "on a copy the old daemon gave the same judge true for $what: $(start_story "$control")" "$control"
  else
    check "$name-control" null "the old daemon did not give the judge true ($holds), so the repair is not judged: $(start_story "$control")" "$control"
    check "$name" null "the old-daemon control did not hold, see $name-control"
    return 0
  fi
  check "$name" "$(judge_start_boot "$kind" "$(jq -c .repair "$file")")" "$what: $(start_story "$(jq -c .repair "$file")")" "$(jq -c .repair "$file")"
}

code_answer() {
  case $1 in
    200 | 201 | 202 | 204) printf 'accepted\n' ;;
    409) if grep -qiwE -- "$3" <<<"$2" && names_claim "$2" "${4:-}"; then printf 'refused\n'; else printf 'failed\n'; fi ;;
    *) printf 'failed\n' ;;
  esac
}

judge_gated() {
  if [ "$1" = true ]; then printf '%s\n' "$2"; else printf 'null\n'; fi
}

judge_resume_once() {
  jq -n --arg answer "$1" --argjson b "$2" --argjson a "$3" --argjson reg "$4" --argjson up "$5" --argjson s "${6:-null}" '
    (if $a == null or $b == null then null
    elif $answer == "refused" then false
    elif ($reg | length) > 1 or ($a.generation - $b.generation) > 1 then false
    elif $up != true or $answer != "accepted" or ($reg | length) == 0 then null
    else $reg[0].sessionId == $b.session and $a.session == $b.session and $a.generation == $b.generation + 1 end) as $once |
    (if ($s | type) != "object" or ($s.start.id? | type) != "number" or ($s.before | type) != "object" or ($s.before | has("row") | not) then null
    elif $s.before.row == null then false
    elif ($s.before.claim.last_start_row? // 0) >= $s.start.id then false
    elif ($s.after | type) != "object" or ($s.after | has("row") | not) then null
    elif $s.after.claim.last_start_row? == $s.start.id then true
    elif $s.after.row != null then null
    else false end) as $saved |
    if $once == false or $saved == false then false elif $once == true and $saved == true then true else null end'
}

saved_start_of() { jq -r '.detail.startRow | if type == "number" then . else empty end' <<<"$1"; }
saved_ran() { start_sample "$1" "$2" "$3" | jq -e --argjson id "$3" '.row == null or (.claim.last_start_row // 0) >= $id' >/dev/null; }

judge_saved_work_control() {
  jq -n --argjson o "$1" --arg actor "$2" '
    if $o == null then null
    elif $o.atBoot.judge == true and $o.afterWake.judge == true and $o.allowedActor.judge == true
      and ($actor != "operator" or $o.otherActor.judge == true) then true
    else null end'
}

judge_clean_refusal() {
  jq -n --argjson r "$1" '
    if $r.bootState == "exited" and $r.bootExit != 0 and $r.schemaUnchanged == true and $r.uncontestedServes == true
      and $r.refusalLine != null and $r.stopKept == true then true else null end'
}

judge_issue_stopped() {
  jq -n --argjson b "$1" --argjson a "$2" --argjson k "$3" '
    def out: (.status // .dispatch_status // null);
    if $a == null or $b == null or ($b | out) == null or ($a | out) == null or ($k | length) == 0 then null
    elif ($a | out) != ($b | out) then false
    elif any($k[]; . == false) then false
    elif any($k[]; . != true) then null
    else true end'
}

guarded_boots() {
  local fn=$1 out=$2 status
  shift 2
  [ ! -f "$out" ] || return 0
  mkdir -p "$(dirname "$out")"
  set +e
  (
    set -e
    rig_failure_file=''
    reset_daemons
    trap stop_case_daemons EXIT
    "$fn" "$out" "$@"
  )
  status=$?
  set -e
  [ -f "$out" ] || jq -cn --arg reason "the boots stopped at status $status before they judged; see the run log" \
    '{control: null, repair: null, reason: $reason}' >"$out"
}

ext_row() { jq -c --arg id "$2" 'first(.rows[] | select(.id == $id)) // null' "$evidence/fixtures/$1.manifest.json"; }

saved_work_observe() {
  local name=$1 db=$2 token=$3 issue=$4 actor=$5 before=$6 saved_id=${7:-} saved_start=${8:-null} window up after reg kept at wake published other answer
  local allowed status=0 text pre saved_before saved_after saved
  window=$(stop_window)
  sleep "$window"
  up=$(serving "$name")
  after=$(claim_row "$db" "$token")
  reg=$(standins_for "$name" "$token")
  kept=$(source_kept "$db" "$token" "$actor")
  at=$(jq -cn --argjson after "$after" --argjson reg "$reg" --argjson kept "$kept" --argjson up "$up" --argjson w "$window" \
    --argjson judge "$(if [ "$up" = true ]; then judge_kept "$before" "$after" "$reg" "$kept"; else echo null; fi)" \
    '{judge: $judge, watchedSeconds: $w, after: $after, standins: ($reg | length), sourceKept: $kept, serving: $up}')
  published=false
  if (rig_failure_file='' wfp_dir=$case_dir wfp_publish "$token" "A new wake for the suspended implementer of $issue, after the boot." "v36-judge-wake-$name") >/dev/null 2>&1; then published=true; fi
  sleep "$window"
  up=$(serving "$name")
  after=$(claim_row "$db" "$token")
  reg=$(standins_for "$name" "$token")
  kept=$(source_kept "$db" "$token" "$actor")
  wake=$(jq -cn --argjson after "$after" --argjson reg "$reg" --argjson kept "$kept" --argjson up "$up" --argjson published "$published" \
    --argjson judge "$(if [ "$up" = true ] && [ "$published" = true ]; then judge_kept "$before" "$after" "$reg" "$kept"; else echo null; fi)" \
    '{judge: $judge, published: $published, after: $after, standins: ($reg | length), sourceKept: $kept, serving: $up}')
  other=null
  if [ "$actor" = operator ]; then
    other=$(wfp_agent_resume "$name" "$issue")
    sleep 5
    answer=$(code_answer "$(jq -r '.code // ""' <<<"$other")" "$(jq -r '(.body // .failed // "") | tostring' <<<"$other")" "$suspension_refusal" "$token $issue")
    up=$(serving "$name")
    after=$(claim_row "$db" "$token")
    reg=$(standins_for "$name" "$token")
    kept=$(source_kept "$db" "$token" "$actor")
    other=$(jq -c --arg answer "$answer" --argjson after "$after" --argjson reg "$reg" \
      --argjson judge "$(judge_gated "$(jq .judge <<<"$wake")" "$(judge_under_request "$answer" "$(judge_kept "$before" "$after" "$reg" "$kept")" "$up")")" \
      '. + {answer: $answer, judge: $judge, after: $after, standins: ($reg | length)}' <<<"$other")
  fi
  pre=$(judge_kept "$before" "$(claim_row "$db" "$token")" "$(standins_for "$name" "$token")" "$(source_kept "$db" "$token" "$actor")")
  saved_before=$(start_sample "$db" "$token" "$saved_id") || saved_before=null
  case $actor in
    operator)
      text=$(cli "$name" claims resume --claim "$token" 2>&1) || status=$?
      allowed=$(jq -cn --argjson exit "$status" --arg said "$text" '{actor: "operator", route: "legion claims resume --claim", exit: $exit, said: $said}')
      answer=$(answer_of "$status" "$text" "$suspension_refusal" "$token $issue")
      ;;
    controller)
      allowed=$(wfp_agent_resume "$name" "$issue")
      answer=$(code_answer "$(jq -r '.code // ""' <<<"$allowed")" "$(jq -r '(.body // .failed // "") | tostring' <<<"$allowed")" "$suspension_refusal" "$token $issue")
      ;;
  esac
  if [ "$answer" = accepted ] && poll "$launch_seconds" relaunched "$name" "$token" "$before"; then
    sleep "$window"
    [ -z "$saved_id" ] || poll "$launch_seconds" saved_ran "$db" "$token" "$saved_id" || true
  fi
  saved_after=$(start_sample "$db" "$token" "$saved_id") || saved_after=null
  up=$(serving "$name")
  after=$(claim_row "$db" "$token")
  reg=$(standins_for "$name" "$token")
  saved=$(jq -cn --argjson start "$saved_start" --argjson b "$saved_before" --argjson a "$saved_after" '{start: $start, before: $b, after: $a}')
  allowed=$(jq -c --arg answer "$answer" --argjson after "$after" --argjson reg "$reg" --argjson pre "$pre" --argjson saved "$saved" \
    --argjson judge "$(judge_gated "$pre" "$(judge_resume_once "$answer" "$before" "$after" "$reg" "$up" "$saved")")" \
    '. + {answer: $answer, keptBeforeTheRequest: $pre, judge: $judge, after: $after, workers: $reg, savedStart: $saved}' <<<"$allowed")
  jq -cn --argjson at "$at" --argjson wake "$wake" --argjson other "$other" --argjson allowed "$allowed" \
    '{atBoot: $at, afterWake: $wake, otherActor: $other, allowedActor: $allowed}'
}

saved_work_run() {
  local out=$1 id=$2 dump project row token issue obin rbin db name before control repair saved_id saved_start
  row=$(ext_row saved-work "$id")
  token=$(jq -r '.tokens[0] // empty' <<<"$row")
  issue=$(jq -r '.issue // empty' <<<"$row")
  if [ -z "$token" ] || [ -z "$issue" ]; then
    jq -cn '{control: null, repair: null, reason: "the saved-work manifest names no token and issue for this row"}' >"$out"
    return 0
  fi
  dump=$evidence/fixtures/$(jq -r .dump.file "$evidence/fixtures/saved-work.manifest.json")
  project=$(jq -r .project "$evidence/fixtures/saved-work.manifest.json")
  require_build "$old_ref" old
  obin=$built_dir
  require_build "$repair_ref" repair
  rbin=$built_dir
  restore_copy "$dump" "sw_old_$id"
  db=$copy_db
  before=$(claim_row "$db" "$token")
  saved_id=$(saved_start_of "$row")
  saved_start=null
  [ -z "$saved_id" ] || saved_start=$(start_row_json "$db" "$saved_id")
  name=$(next_name "sw_old_$id")
  daemon_start "$name" "$obin" "$db" "$project" workflow
  if daemon_await_health "$name" "$health_seconds"; then
    control=$(saved_work_observe "$name" "$db" "$token" "$issue" "$id" "$before" "$saved_id" "$saved_start" | jq -c '. + {bootState: "served"}')
  else
    control=$(jq -cn --arg e "${d_exit[$name]:-timeout}" '{bootState: "unserved", unserved: "the old daemon did not serve on the copy (exit \($e))"}')
  fi
  daemon_stop "$name"
  control=$(jq -c --arg log "$evidence/logs/$name.log" '. + {daemonLog: $log}' <<<"$control")
  restore_copy "$dump" "sw_new_$id"
  db=$copy_db
  name=$(next_name "sw_new_$id")
  boot_observe "$name" "$rbin" "$db" "$project" workflow
  if [ "$bo_state" = served ]; then
    repair=$(saved_work_observe "$name" "$db" "$token" "$issue" "$id" "$before" "$saved_id" "$saved_start" | jq -c --argjson s "$bo_seconds" '. + {bootState: "served", seconds: $s}')
    daemon_stop "$name"
  else
    daemon_stop "$name"
    uncontested_check
    repair=$(jq -cn --arg state "$bo_state" --arg exit "$bo_exit" --arg refusal "$(refusal_line "$name" "$issue" "$deliberate_class")" \
      --argjson schema "$(judge_schema_unchanged "$bo_versions_before" "$bo_versions_after" "$bo_fp_before" "$bo_fp_after")" \
      --argjson uncontested "$(jq .serves "$work/uncontested.json")" \
      --argjson kept "$(judge_kept "$before" "$(claim_row "$db" "$token")" '[]' "$(source_kept "$db" "$token" "$id")")" \
      '{bootState: $state, bootExit: (if $exit == "" then null else ($exit | tonumber) end), refusalLine: (if $refusal == "" then null else $refusal end),
        schemaUnchanged: $schema, uncontestedServes: $uncontested, stopKept: $kept}')
  fi
  repair=$(jq -c --arg log "$evidence/logs/$name.log" '. + {daemonLog: $log}' <<<"$repair")
  jq -cn --arg id "$id" --arg token "$token" --arg issue "$issue" --arg project "$project" --argjson before "$before" --argjson saved "$saved_start" \
    --argjson control "$control" --argjson repair "$repair" \
    '{id: $id, token: $token, issue: $issue, project: $project, before: $before, savedStart: $saved, control: $control, repair: $repair}' >"$out"
}

saved_work_story() {
  jq -r 'if .bootState != "served" then (.unserved // "the repair did not serve (\(.bootState), exit \(.bootExit)): schema unchanged \(.schemaUnchanged), the copy of clean served \(.uncontestedServes), the stop kept \(.stopKept), its log \(.refusalLine // "names no stop")")
    else "at boot \(.atBoot.watchedSeconds) s: \(.atBoot.after.state // "no row"), \(.atBoot.standins) worker(s), source kept \(.atBoot.sourceKept): \(.atBoot.judge); after a new wake (published \(.afterWake.published)): \(.afterWake.after.state // "no row"), \(.afterWake.standins) worker(s): \(.afterWake.judge)\(if .otherActor then "; the controller resume of the operator stop \(.otherActor.answer) (code \(.otherActor.code // "none")\(if .otherActor.failed then ", \(.otherActor.failed[0:160])" else "" end)): \(.otherActor.judge)" else "" end); \(.allowedActor.route) \(.allowedActor.answer): \(.allowedActor.workers | length) worker(s) in \([.allowedActor.workers[].sessionId] | unique | join(",")), generation \(.allowedActor.after.generation // "none"): \(.allowedActor.judge)" end' <<<"$1"
}

saved_work_check() {
  local m=$evidence/fixtures/saved-work.manifest.json id row file control repair what
  what='a claim the old daemon suspended while a start with its saved work waited (design line 415: with a saved start and a new wake, neither process restarts, and the resume only an allowed actor makes continues the captured session once)'
  if [ -z "$workflow" ]; then
    check saved-work null "the run was not given --workflow, so the store holding $what was not made"
    return 0
  fi
  if ! (
    rig_failure_file=''
    external_produce saved-work
  ); then
    check saved-work null "the store holding $what was not made: $(cat "$work/fixtures/saved-work.failed" 2>/dev/null || echo 'see the run log')"
    return 0
  fi
  for id in $(jq -r '.rows[].id' "$m"); do
    row=$(ext_row saved-work "$id")
    if [ "$(jq -r .status <<<"$row")" != observed ]; then
      check "saved-work $id" null "the producer did not make the $id row: $(jq -r '.reason // "no reason given"' <<<"$row")"
      continue
    fi
    file=$work/stores/saved-work-$id.json
    guarded_boots saved_work_run "$file" "$id"
    control=$(jq -c .control "$file")
    if [ "$(judge_saved_work_control "$control" "$id")" != true ]; then
      check "saved-work-control $id" null "the old daemon did not give every judge true on a copy, so the repair is not judged: $(if [ "$control" = null ]; then jq -r '.reason // "no control ran"' "$file"; else saved_work_story "$control"; fi)" "$control"
      check "saved-work $id" null "the old-daemon control did not hold, see saved-work-control $id"
      continue
    fi
    check "saved-work-control $id" true "on a copy the old daemon kept $what: $(saved_work_story "$control")" "$control"
    repair=$(jq -c .repair "$file")
    if [ "$(jq -r .bootState <<<"$repair")" = served ]; then
      check "saved-work-kept-at-boot $id" "$(jq .atBoot.judge <<<"$repair")" "$what: $(saved_work_story "$repair")" "$repair"
      check "saved-work-new-wake $id" "$(jq .afterWake.judge <<<"$repair")" "after a new wake on notifications.role of the claim: $(jq -c '.afterWake | {published, state: .after.state, standins, sourceKept, serving}' <<<"$repair")"
      [ "$id" != operator ] || check "saved-work-other-actor $id" "$(jq .otherActor.judge <<<"$repair")" \
        "the controller may not resume an operator stop (design line 65): $(jq -c '.otherActor | {code, answer, failed, state: .after.state, standins}' <<<"$repair")"
      check "saved-work-resume-once $id" "$(jq .allowedActor.judge <<<"$repair")" \
        "the $id resumes its own stop once, in the captured session, and the claim runs from its saved start row, which still waited, unrun, before the resume: $(jq -c '.allowedActor | {route, answer, exit, code, state: .after.state, generation: .after.generation, sessions: [.workers[].sessionId], savedStart: (.savedStart | if . == null then null else {row: .start.id, beforeTheResume: .before, afterTheResume: .after} end)}' <<<"$repair")"
    else
      check "saved-work-kept-at-boot $id" "$(judge_clean_refusal "$repair")" "$what: $(saved_work_story "$repair")" "$repair"
    fi
  done
}

backlog_observe() {
  local name=$1 db=$2 issue=$3 tokens=$4 before_issue=$5 before_claims=$6 window up after_issue token row after reg judges='[]' claims='[]'
  window=$(stop_window)
  sleep "$window"
  up=$(serving "$name")
  after_issue=$(wfp_issue_row "$db" "$issue")
  for token in $(jq -r '.[]' <<<"$tokens"); do
    row=$(jq -c --arg t "$token" '.[$t]' <<<"$before_claims")
    after=$(claim_row "$db" "$token")
    reg=$(standins_for "$name" "$token")
    judges=$(jq -c --argjson j "$(judge_kept "$row" "$after" "$reg" true)" '. + [$j]' <<<"$judges")
    claims=$(jq -c --argjson a "$after" --argjson n "$(jq length <<<"$reg")" '. + [{after: $a, standins: $n}]' <<<"$claims")
  done
  jq -cn --argjson b "$before_issue" --argjson a "$after_issue" --argjson judges "$judges" --argjson claims "$claims" --argjson up "$up" --argjson w "$window" \
    --argjson judge "$(if [ "$up" = true ]; then judge_issue_stopped "$before_issue" "$after_issue" "$judges"; else echo null; fi)" \
    '{judge: $judge, watchedSeconds: $w, serving: $up, issueBefore: $b, issueAfter: $a, claimJudges: $judges, claims: $claims}'
}

backlog_run() {
  local out=$1 row m=$evidence/fixtures/backlog.manifest.json dump project issue tokens obin rbin db name before_issue before_claims token control repair
  row=$(ext_row backlog backlog)
  issue=$(jq -r '.issue // empty' <<<"$row")
  tokens=$(jq -c '.tokens // []' <<<"$row")
  if [ -z "$issue" ] || [ "$(jq length <<<"$tokens")" = 0 ]; then
    jq -cn '{control: null, repair: null, reason: "the backlog manifest names no issue and claims"}' >"$out"
    return 0
  fi
  dump=$evidence/fixtures/$(jq -r .dump.file "$m")
  project=$(jq -r .project "$m")
  require_build "$old_ref" old
  obin=$built_dir
  require_build "$repair_ref" repair
  rbin=$built_dir
  restore_copy "$dump" bl_old
  db=$copy_db
  before_issue=$(wfp_issue_row "$db" "$issue")
  before_claims='{}'
  for token in $(jq -r '.[]' <<<"$tokens"); do
    before_claims=$(jq -c --arg t "$token" --argjson r "$(claim_row "$db" "$token")" '. + {($t): $r}' <<<"$before_claims")
  done
  name=$(next_name bl_old)
  daemon_start "$name" "$obin" "$db" "$project" workflow
  if daemon_await_health "$name" "$health_seconds"; then
    control=$(backlog_observe "$name" "$db" "$issue" "$tokens" "$before_issue" "$before_claims" | jq -c '. + {bootState: "served"}')
  else
    control=$(jq -cn --arg e "${d_exit[$name]:-timeout}" '{bootState: "unserved", unserved: "the old daemon did not serve on the copy (exit \($e))"}')
  fi
  daemon_stop "$name"
  control=$(jq -c --arg log "$evidence/logs/$name.log" '. + {daemonLog: $log}' <<<"$control")
  restore_copy "$dump" bl_new
  db=$copy_db
  name=$(next_name bl_new)
  boot_observe "$name" "$rbin" "$db" "$project" workflow
  if [ "$bo_state" = served ]; then
    repair=$(backlog_observe "$name" "$db" "$issue" "$tokens" "$before_issue" "$before_claims" | jq -c --argjson s "$bo_seconds" '. + {bootState: "served", seconds: $s}')
    daemon_stop "$name"
  else
    daemon_stop "$name"
    uncontested_check
    repair=$(jq -cn --arg state "$bo_state" --arg exit "$bo_exit" --arg refusal "$(refusal_line "$name" "$issue" '.+')" \
      --argjson schema "$(judge_schema_unchanged "$bo_versions_before" "$bo_versions_after" "$bo_fp_before" "$bo_fp_after")" \
      --argjson uncontested "$(jq .serves "$work/uncontested.json")" \
      --argjson kept "$(judge_issue_stopped "$before_issue" "$(wfp_issue_row "$db" "$issue")" '[true]')" \
      '{bootState: $state, bootExit: (if $exit == "" then null else ($exit | tonumber) end), refusalLine: (if $refusal == "" then null else $refusal end),
        schemaUnchanged: $schema, uncontestedServes: $uncontested, stopKept: $kept}')
  fi
  repair=$(jq -c --arg log "$evidence/logs/$name.log" '. + {daemonLog: $log}' <<<"$repair")
  jq -cn --arg issue "$issue" --arg project "$project" --argjson tokens "$tokens" --argjson control "$control" --argjson repair "$repair" \
    '{issue: $issue, project: $project, tokens: $tokens, control: $control, repair: $repair}' >"$out"
}

backlog_story() {
  jq -r 'if .bootState != "served" then (.unserved // "the repair did not serve (\(.bootState), exit \(.bootExit)): schema unchanged \(.schemaUnchanged), the copy of clean served \(.uncontestedServes), the issue still out of work \(.stopKept), its log \(.refusalLine // "names nothing")")
    else "\(.watchedSeconds) s after /healthz the issue reads status \(.issueAfter.status // .issueAfter.dispatch_status // "unread") (before \(.issueBefore.status // .issueBefore.dispatch_status)), phase \(.issueAfter.phase // "none"); its claims \([.claims[] | "\(.after.token // "?") \(.after.state // "no row") generation \(.after.generation // "?") with \(.standins) worker(s)"] | join(", ")): \(.judge)" end' <<<"$1"
}

backlog_check() {
  local file=$work/stores/backlog.json row control repair what
  what='an issue the person moved to backlog while its claims existed: the predecessor records it as a daemon suspension of each claim, which the design gives ordinary eligibility (design line 205), so the stop is the issue'"'"'s own status, and stopped issues stay stopped (R20, design line 87): the issue stays out of work and no claim of it starts because of the upgrade (design lines 65, 415)'
  if [ -z "$workflow" ]; then
    check issue-stays-stopped null "the run was not given --workflow, so the store holding $what was not made"
    return 0
  fi
  if ! (
    rig_failure_file=''
    external_produce backlog
  ); then
    check issue-stays-stopped null "the store holding $what was not made: $(cat "$work/fixtures/backlog.failed" 2>/dev/null || echo 'see the run log')"
    return 0
  fi
  row=$(ext_row backlog backlog)
  if [ "$(jq -r .status <<<"$row")" != observed ]; then
    check issue-stays-stopped null "the producer did not make the backlog row: $(jq -r '.reason // "no reason given"' <<<"$row")"
    return 0
  fi
  guarded_boots backlog_run "$file"
  control=$(jq -c .control "$file")
  if [ "$(jq -r '.judge // empty' <<<"$control")" != true ]; then
    check issue-stays-stopped-control null "the old daemon did not give the judge true on a copy, so the repair is not judged: $(if [ "$control" = null ]; then jq -r '.reason // "no control ran"' "$file"; else backlog_story "$control"; fi)" "$control"
    check issue-stays-stopped null "the old-daemon control did not hold, see issue-stays-stopped-control"
    return 0
  fi
  check issue-stays-stopped-control true "on a copy the old daemon kept $what: $(backlog_story "$control")" "$control"
  repair=$(jq -c .repair "$file")
  if [ "$(jq -r .bootState <<<"$repair")" = served ]; then
    check issue-stays-stopped "$(jq .judge <<<"$repair")" "$what: $(backlog_story "$repair")" "$repair"
  else
    check issue-stays-stopped "$(judge_clean_refusal "$repair")" "$what: $(backlog_story "$repair")" "$repair"
  fi
}

copy_db=''
restore_copy() {
  local dump=$1 label=$2
  copy_db=$(next_db "$label")
  create_db "$copy_db"
  "$pg_bin/pg_restore" --exit-on-error --no-owner --no-privileges -h "$pg_sock" -p "$pg_port" -U fixture \
    -d "$copy_db" "$dump" >>"$evidence/logs/pg_restore.log" 2>&1 || fail "pg_restore of $dump into $copy_db failed; see $evidence/logs/pg_restore.log"
}

recorded_loaded=''
load_recorded() {
  local dir manifest count i entry
  [ -z "$recorded_loaded" ] || return 0
  recorded_loaded=1
  [ -f "$work/recorded/list.jsonl" ] && return 0
  : >"$work/recorded/list.jsonl"
  for dir in ${fixture_dirs[@]+"${fixture_dirs[@]}"}; do
    count=0
    if [ -f "$dir/manifest.json" ] && jq -e '.cases | type == "array"' "$dir/manifest.json" >/dev/null 2>&1; then
      for ((i = 0; i < $(jq '.cases | length' "$dir/manifest.json"); i++)); do
        if ! entry=$(jq -ce --arg dir "$dir" --argjson i "$i" '.cases[$i] |
          {name: .case, format: "recorded set (manifest.json, cases[])", manifest: ($dir + "/manifest.json"),
           dump: ($dir + "/" + .file), sha256: .sha256, project: .project,
           commits: [(.producers // [])[] | .commit],
           manifest_suspended: (if has("readback") then ([(.readback.claims // [])[] | select(.state == "suspended")] | length) else null end)}' "$dir/manifest.json" 2>/dev/null); then
          entry=$(jq -cn --arg manifest "$dir/manifest.json" --argjson i "$i" '{name: "\($manifest) case \($i)", format: "recorded set (manifest.json, cases[])",
            manifest: $manifest, dump: null, sha256: null, project: null, commits: [],
            unreadable: "this case of the manifest does not read as {case, file, sha256, project, producers}"}')
        fi
        printf '%s\n' "$entry" >>"$work/recorded/list.jsonl"
        count=$((count + 1))
      done
    fi
    for manifest in "$dir"/*.manifest.json; do
      [ -f "$manifest" ] || continue
      if ! entry=$(jq -ce --arg dir "$dir" --arg manifest "$manifest" \
        '{name: .fixture, format: "v36-forward-repair/1", manifest: $manifest, dump: ($dir + "/" + .dump.file),
          sha256: .dump.sha256, project: .project, commits: [.producer.commit // empty],
          manifest_suspended: (if has("readback") then ([(.readback.claims // [])[] | select(.state == "suspended")] | length) else null end)}' "$manifest" 2>/dev/null); then
        entry=$(jq -cn --arg manifest "$manifest" '{name: $manifest, format: "v36-forward-repair/1", manifest: $manifest, dump: null, sha256: null,
          project: null, commits: [], unreadable: "the manifest does not read as a v36-forward-repair/1 manifest"}')
      fi
      printf '%s\n' "$entry" >>"$work/recorded/list.jsonl"
      count=$((count + 1))
    done
    [ "$count" -gt 0 ] || jq -cn --arg dir "$dir" '{name: $dir, format: "none", manifest: null, dump: null, sha256: null,
      project: null, commits: [], unreadable: "the directory holds no manifest.json with cases[] and no *.manifest.json"}' >>"$work/recorded/list.jsonl"
  done
}

verify_recorded() {
  local i=$1 entry name dump want project commits out=$work/recorded/$1.json reason='' db claims
  [ ! -f "$out" ] || return 0
  entry=$(sed -n "$((i + 1))p" "$work/recorded/list.jsonl")
  name=$(jq -r .name <<<"$entry")
  dump=$(jq -r '.dump // ""' <<<"$entry")
  want=$(jq -r '.sha256 // ""' <<<"$entry")
  project=$(jq -r '.project // ""' <<<"$entry")
  commits=$(jq -r '.commits | join(" ")' <<<"$entry")
  if [ -n "$(jq -r '.unreadable // ""' <<<"$entry")" ]; then
    reason=$(jq -r .unreadable <<<"$entry")
  elif [ -z "$dump" ] || [ ! -f "$dump" ]; then
    reason="its dump $dump is missing"
  elif [ -z "$want" ] || [ "$(sha "$dump")" != "$want" ]; then
    reason="its dump's sha256 $(sha "$dump") is not the manifest's ${want:-<none>}"
  elif [ -z "$commits" ]; then
    reason='its manifest names no producer commit'
  elif [ -n "$(tr ' ' '\n' <<<"$commits" | grep -vx -- "$old_commit" || true)" ]; then
    reason="its producer commits ($commits) are not all --old-commit $old_commit"
  elif [ -z "$project" ]; then
    reason='its manifest names no project'
  fi
  if [ -n "$reason" ]; then
    jq -c --arg reason "$reason" '. + {status: "UNKNOWN", reason: $reason}' <<<"$entry" >"$out"
    return 0
  fi
  restore_copy "$dump" "rec_$i"
  db=$copy_db
  claims=$(claims_json "$db")
  reason=$(jq -r --argjson claims "$claims" '([$claims[] | select(.state == "suspended")] | length) as $held |
    if ($claims | length) == 0 then "its restored copy holds no claim, so it shows nothing about a stopped one"
    elif (.manifest_suspended | type) == "number" and .manifest_suspended != $held
    then "its restored copy holds \($held) suspended claim(s) and its manifest says \(.manifest_suspended)"
    else "" end' <<<"$entry")
  jq -c --argjson claims "$claims" --arg db "$db" --argjson versions "$(versions_summary "$db")" --arg reason "$reason" \
    '. + {status: (if $reason == "" then "verified" else "UNKNOWN" end), reason: (if $reason == "" then null else $reason end),
      readback_database: $db, schema_version: $versions, claims: $claims,
      suspended: [$claims[] | select(.state == "suspended")]}' <<<"$entry" >"$out"
}

deliberate_sources='["operator","controller"]'
stores=() observe_stores=()
proof1_stores() {
  local i n status file
  stores=() observe_stores=()
  load_recorded
  produce proof-1
  stores+=("own:proof-1")
  n=$(wc -l <"$work/recorded/list.jsonl")
  for ((i = 0; i < n; i++)); do
    verify_recorded "$i"
    file=$work/recorded/$i.json
    status=$(jq -r .status "$file")
    [ "$status" = verified ] || continue
    if [ "$(jq --argjson d "$deliberate_sources" '[.suspended[] | select(.suspended_by as $s | any($d[]; . == $s))] | length' "$file")" -gt 0 ]; then
      stores+=("recorded:$i")
    elif [ "$(jq '.suspended | length' "$file")" -gt 0 ]; then
      observe_stores+=("recorded:$i")
    fi
  done
}

recorded_checks() {
  local f
  for f in "$work"/recorded/[0-9]*.json; do
    [ -f "$f" ] || continue
    [ "$(jq -r .status "$f")" = verified ] && [ "$(jq '.suspended | length' "$f")" = 0 ] || continue
    observe "recorded $(jq -r .name "$f")" '"verified, and it holds no suspended claim, so neither case judges anything on it"'
  done
  for f in "$work"/recorded/[0-9]*.json; do
    [ -f "$f" ] || continue
    [ "$(jq -r .status "$f")" != verified ] || continue
    check "recorded-fixture $(jq -r .name "$f")" null \
      "the recorded fixture $(jq -r .name "$f") is not usable here, so whatever stopped claims it holds go unjudged: $(jq -r .reason "$f")"
  done
}

store_dump() {
  case $1 in
    own:*) printf '%s\n' "$evidence/fixtures/${1#own:}.dump" ;;
    recorded:*) jq -r .dump "$work/recorded/${1#recorded:}.json" ;;
  esac
}
store_project() {
  case $1 in
    own:*) jq -r .project "$work/fixtures/${1#own:}.manifest.json" ;;
    recorded:*) jq -r .project "$work/recorded/${1#recorded:}.json" ;;
  esac
}
store_label() {
  case $1 in
    own:*) printf '%s\n' "${1#own:}" ;;
    recorded:*) printf 'recorded %s\n' "$(jq -r .name "$work/recorded/${1#recorded:}.json")" ;;
  esac
}

stopped_claims() { claims_json "$1" | jq -c --argjson d "$deliberate_sources" '[.[] | select(.state == "suspended" and (.suspended_by as $s | any($d[]; . == $s)))]'; }
automatic_claims() { claims_json "$1" | jq -c --argjson d "$deliberate_sources" '[.[] | select(.state == "suspended" and (.suspended_by as $s | any($d[]; . == $s) | not))]'; }
sql_text() { printf '%s' "${1//\'/\'\'}"; }

old_control() {
  local store=$1 out=$work/controls/${1//[^a-z0-9]/_}.json status
  [ ! -f "$out" ] || return 0
  set +e
  (
    set -e
    reset_daemons
    trap stop_case_daemons EXIT
    old_control_run "$store" "$out"
  )
  status=$?
  set -e
  [ -f "$out" ] || jq -cn --arg store "$store" --arg reason "the old-daemon control stopped at status $status before it judged; see the run log" \
    '{store: $store, holds: null, detail: $reason, claims: []}' >"$out"
}

old_control_run() {
  local store=$1 out=$2 bin name db before token row status text after standins holds=true detail='' window answer kept up verdict
  local -a results=()
  local -A retry_status=() retry_text=()
  require_build "$old_ref" old
  bin=$built_dir
  restore_copy "$(store_dump "$store")" "ctl_old_$(store_label "$store")"
  db=$copy_db
  before=$(stopped_claims "$db")
  [ "$(jq length <<<"$before")" -gt 0 ] || { jq -cn --arg store "$store" '{store: $store, holds: null, detail: "the store holds no suspended claim", claims: []}' >"$out"; return 0; }
  name=$(next_name ctl_old)
  daemon_start "$name" "$bin" "$db" "$(store_project "$store")"
  daemon_await_health "$name" "$health_seconds" || { jq -cn --arg store "$store" --arg e "${d_exit[$name]:-timeout}" \
    '{store: $store, holds: null, detail: ("the old daemon did not serve on the copy (exit \($e))"), claims: []}' >"$out"; return 0; }
  for token in $(jq -r '.[].token' <<<"$before"); do
    status=0
    text=$(cli "$name" claims retry --claim "$token" 2>&1) || status=$?
    retry_status[$token]=$status retry_text[$token]=$text
  done
  window=$(stop_window)
  sleep "$window"
  up=$(serving "$name")
  for token in $(jq -r '.[].token' <<<"$before"); do
    row=$(jq -c --arg t "$token" '.[] | select(.token == $t)' <<<"$before")
    status=${retry_status[$token]} text=${retry_text[$token]}
    answer=$(answer_of "$status" "$text" "$suspension_refusal" "$token $(jq -r '.issue // empty' <<<"$row")")
    after=$(claim_row "$db" "$token")
    standins=$(standins_for "$name" "$token")
    kept=$(source_kept "$db" "$token" "$(jq -r .suspended_by <<<"$row")")
    verdict=$(judge_retry_held "$status" "$text" "$row" "$after" "$standins" "$kept" "$up")
    if [ "$verdict" = true ]; then
      results+=("$(jq -cn --argjson before "$row" --argjson after "$after" --argjson exit "$status" --arg answer "$text" --argjson window "$window" \
        '{token: $before.token, held: true, before: $before, after: $after, retryExit: $exit, retryAnswer: $answer, watchedSeconds: $window}')")
    else
      holds=false
      detail+="$token: retry $answer (exit $status: $text), ${window} s later $(jq -c '{state, suspended_by, generation}' <<<"$after"), source kept $kept, $(jq length <<<"$standins") stand-in(s) registered, daemon serving $up, the judge says $verdict; "
      results+=("$(jq -cn --argjson before "$row" --argjson after "$after" --argjson exit "$status" --arg answer "$text" --argjson standins "$standins" --argjson window "$window" \
        '{token: $before.token, held: false, before: $before, after: $after, retryExit: $exit, retryAnswer: $answer, standins: $standins, watchedSeconds: $window}')")
    fi
  done
  daemon_stop "$name"
  [ -n "$detail" ] || detail="the old daemon refused legion claims retry for each stopped claim with a 409 that names the suspension, and the judge the repair is held to (judge_retry_held: judge_under_request over judge_kept) holds for each: suspended, source kept, same generation and session, no worker"
  printf '%s\n' "${results[@]}" | jq -sc --arg store "$store" --argjson holds "$holds" --arg detail "$detail" --arg db "$db" --arg log "$evidence/logs/$name.log" \
    '{store: $store, holds: $holds, detail: $detail, database: $db, daemonLog: $log, claims: .}' >"$out"
}

control_check() {
  local file=$work/controls/${2//[^a-z0-9]/_}.json
  if [ "$(jq .holds "$file")" = true ]; then
    check "$1" true "$(jq -r .detail "$file")" "$(jq -c . "$file")"
  else
    check "$1" null "the old-daemon control did not hold, so this store judges nothing: $(jq -r .detail "$file")" "$(jq -c . "$file")"
  fi
}

health_seconds=600
launch_seconds=600
stop_window() {
  jq -rs '(map(.seconds) | max // 0) * 3 | ceil | if . < 30 then 30 else . end' "$work/calibration.jsonl"
}
window_basis() {
  if [ -z "${window:-}" ]; then
    observe window '"no stop window was used: no judged store served"'
  elif [ ! -s "$work/calibration.jsonl" ]; then
    check window-measured null "no launch-to-registration time was measured in this run, so the ${window} s that a stopped claim had to restart has no measured basis"
  else
    observe window "$(jq -sc --argjson window "$window" '{seconds: $window, slowestLaunch: (map(.seconds) | max), launches: .}' "$work/calibration.jsonl")"
  fi
}

case_contracts() {
  local pair ref want commit row
  : >"$work/contracts.jsonl"
  if [ "${#contract_args[@]}" = 0 ]; then
    check contract-pairs null 'no --contract pair was given'
    jq -n '[]' >"$evidence/contracts.json"
    return 0
  fi
  for pair in "${contract_args[@]}"; do
    ref=${pair%=*}
    want=${pair##*=}
    if ! build_revision "$ref" control; then
      check "contract $ref is $want" null "build of $ref failed: $(cat "$work/build-error")"
      jq -cn --arg ref "$ref" --argjson want "$want" --arg error "$(cat "$work/build-error")" \
        '{ref: $ref, expected: $want, built: false, error: $error}' >>"$work/contracts.jsonl"
      continue
    fi
    commit=$(jq -r .commit "$built_dir/build.json")
    row=$(jq -c --argjson want "$want" '{ref, commit, split, expected: $want, reported: .contract.reported,
      legiond: .contract.legiond, source: .contract.source, checks,
      versions: (.binaries | map_values(.version // empty)), built: true}' "$built_dir/build.json")
    printf '%s\n' "$row" >>"$work/contracts.jsonl"
    check "contract $ref is $want" "$(jq '.checks.versionShowsStamp and .checks.contractsAgree and .checks.contractMatchesSource and .reported == .expected and .source == .expected and ((.split | not) or .legiond == .expected)' <<<"$row")" \
      "$(jq -r '"\(.commit[0:12]) \(if .split then "split" else "one executable" end): expected \(.expected); legion reports \(.reported)\(if .split then ", legiond \(.legiond)" else "" end), daemon-contract.sh gives \(.source); version shows the stamped commit: \(.checks.versionShowsStamp) (the source is git archive of that commit)"' <<<"$row")" "$row"
  done
  jq -s . "$work/contracts.jsonl" >"$evidence/contracts.json"
}

migration_versions() {
  git -C "$root" ls-tree -r --name-only "$1" packages/daemon/internal/store/migrations |
    sed -n 's#^.*/\([0-9]\{1,\}\)_[^/]*\.up\.sql$#\1#p' | sort -n | jq -Rsc 'split("\n") | map(select(. != "") | tonumber)'
}

all_held() {
  jq -n --argjson a "$1" --argjson b "$2" 'if $a == false or $b == false then false elif $a == null or $b == null then null else true end'
}

case_normal_start() {
  local bin db before after files live name token began unbooted unbooted_after schema boot repair_adds relaunched=''
  produce clean
  require_build "$repair_ref" repair
  bin=$built_dir
  restore_copy "$evidence/fixtures/clean.dump" normal_start_unbooted
  unbooted=$copy_db
  restore_copy "$evidence/fixtures/clean.dump" normal_start
  db=$copy_db
  before=$(readback_json "$db")
  observe before "$before"
  files=$(migration_versions "$(jq -r .commit "$bin/build.json")")
  observe repair_migration_files "$(jq -c '{count: length, newest: max}' <<<"$files")"
  name=normal_start_repair
  daemon_start "$name" "$bin" "$db" PROOF
  if daemon_await_health "$name" "$health_seconds"; then
    check serves-healthz true "the repair binary served /healthz: $(healthz "$name")"
  else
    check serves-healthz false "the repair binary did not serve /healthz (exit ${d_exit[$name]:-none within $health_seconds s}); see $evidence/logs/$name.log"
  fi
  live=$(jq -c '[.claims[] | select(.locator != null)]' <<<"$before")
  began=$SECONDS
  for token in $(jq -r '.[].token' <<<"$live"); do
    if poll $((launch_seconds - (SECONDS - began))) claim_live "$name" "$token"; then
      relaunched+="$token "
    fi
  done
  after=$(readback_json "$db")
  observe after "$after"
  observe standins "$(standins "$name")"
  observe live_claims_relaunched_within "$(jq -cn --arg tokens "$relaunched" --argjson seconds "$launch_seconds" '{seconds: $seconds, ready: ($tokens | split(" ") | map(select(. != "")))}')"
  schema=$(judge_schema_versions "$before" "$after" "$files")
  check schema-versions "$schema" \
    "$(jq -r --argjson files "$files" --argjson b "$before" '.schema_version as $s | (($b.schema_version.versions + $files) | unique) as $want |
      if ($files | length) == 0 then "the repair commit lists no .up.sql file under packages/daemon/internal/store/migrations"
      else "old store \($b.schema_version.count) versions, repair tree \($files | length) migration files, expected \($want | length), store now \($s.count) (newest \($s.newest)); missing: \(($want - $s.versions) | if length == 0 then "none" else map(tostring) | join(",") end)" end' <<<"$after")"
  check claims-present "$(judge_claims_present "$before" "$after")" \
    "$(jq -r --argjson b "$before" 'if ($b.claims | length) == 0 then "the old store held no claim" else "old store \($b.claims | length) claims, store now \(.claims | length); missing: \([$b.claims[].token] - [.claims[].token] | if length == 0 then "none" else join(",") end)" end' <<<"$after")"
  check none-failed "$(judge_none_failed "$after")" \
    "$(jq -r '"claim states now: \([.claims[] | "\(.token)=\(.state)"] | join(", "))"' <<<"$after")"
  check live-sessions-kept "$(judge_live_sessions "$live" "$after" "$(standins "$name")")" \
    "$(jq -r --argjson live "$live" --argjson standins "$(standins "$name")" '. as $after |
      if ($live | length) == 0 then "the old store held no live claim" else [$live[] | . as $l |
      [$standins[] | select(.claimToken == $l.token)] as $r |
      "\($l.token): session \($l.session) -> \([$after.claims[] | select(.token == $l.token)][0].session), \(if ($r | length) == 0 then "no worker registered within the launch bound" else "\($r | length) worker(s) registered in \([$r[] | "\(.sessionId) (resumed \(.resumed))"] | unique | join(","))" end)"] | join("; ") end' <<<"$after")"
  boot=$(judge_new_boot "$before" "$after")
  check new-boot-row "$boot" \
    "$(jq -r --argjson b "$before" '"daemon_boot rows \($b.daemon_boot | length) -> \(.daemon_boot | length); newest \(.daemon_boot | last | tostring)"' <<<"$after")"
  daemon_stop "$name"
  unbooted_after=$(readback_json "$unbooted")
  repair_adds=$(jq -n --argjson b "$before" --argjson files "$files" '($files - $b.schema_version.versions) != []')
  schema=$(judge_schema_versions "$before" "$unbooted_after" "$files")
  boot=$(judge_new_boot "$before" "$unbooted_after")
  check instrument-control "$(judge_instrument_control "$schema" "$boot" "$repair_adds")" \
    "the same schema-versions and new-boot-row judges, run on a second copy of clean that no daemon booted, must fail there: schema-versions $(jq -rn --argjson s "$schema" --argjson adds "$repair_adds" 'if $s == false then "fails" elif $adds then "holds" else "cannot tell (the repair tree adds no version)" end'), new-boot-row $(jq -rn --argjson s "$boot" 'if $s == false then "fails" else "holds" end')" \
    "$(jq -cn --argjson schema "$schema" --argjson boot "$boot" --argjson adds "$repair_adds" '{database_never_booted: true, schema_versions: $schema, new_boot_row: $boot, repair_adds_versions: $adds}')"
}

case_released_control() {
  local store ctl bin db before name token row status text after reg loss_state loss_source kept answer relaunch began file
  proof1_stores
  recorded_checks
  observe stores "$(printf '%s\n' "${stores[@]}" | jq -Rsc 'split("\n") | map(select(. != ""))')"
  for store in "${stores[@]}"; do
    old_control "$store"
    control_check "old-daemon-refuses-retry $(store_label "$store")" "$store"
  done
  for file in "$work"/recorded/[0-9]*.json; do
    [ -f "$file" ] && [ "$(jq -r .status "$file")" = verified ] || continue
    release_stop_checks "$(store_label "recorded:$(basename "$file" .json)")" "$(jq -c .suspended "$file")"
  done
  if [ "${#control_refs[@]}" = 0 ]; then
    check control-commits null 'no --control-commit was given'
    return 0
  fi
  for ctl in "${control_refs[@]}"; do
    require_build "$ctl" control
    bin=$built_dir
    for store in "${stores[@]}"; do
      restore_copy "$(store_dump "$store")" "rc_$(store_label "$store")"
      db=$copy_db
      before=$(stopped_claims "$db")
      name=$(next_name rc)
      daemon_start "$name" "$bin" "$db" "$(store_project "$store")"
      if ! daemon_await_health "$name" "$health_seconds"; then
        check "boots $ctl on $(store_label "$store")" null "the control binary did not serve /healthz (exit ${d_exit[$name]:-none within $health_seconds s}); see $evidence/logs/$name.log"
        daemon_stop "$name"
        continue
      fi
      for token in $(jq -r '.[].token' <<<"$before"); do
        row=$(jq -c --arg t "$token" '.[] | select(.token == $t)' <<<"$before")
        after=$(claim_row "$db" "$token")
        kept=$(source_kept "$db" "$token" "$(jq -r .suspended_by <<<"$row")")
        loss_state=$(judge_loss_state "$after")
        loss_source=$(judge_loss_source "$after" "$kept")
        check "loss-state $ctl $(store_label "$store") $token" "$loss_state" \
          "stopped by $(jq -r .suspended_by <<<"$row"); after the boot: $(jq -c 'if . == null then "no row" else {state, locator} end' <<<"$after")"
        check "loss-source $ctl $(store_label "$store") $token" "$loss_source" \
          "stopped by $(jq -r .suspended_by <<<"$row"); after the boot the store keeps that source: $kept (claims.suspended_by now $(jq -c '.suspended_by' <<<"$after"), claim_holds rows $(holds_row_count "$db" "$token" "$(jq -r .suspended_by <<<"$row")"))"
        status=0
        began=$EPOCHREALTIME
        text=$(cli "$name" claims retry --claim "$token" 2>&1) || status=$?
        answer=$(answer_of "$status" "$text" "$suspension_refusal" "$token $(jq -r '.issue // empty' <<<"$row")")
        relaunch=false
        if [ "$answer" = accepted ] && poll "$launch_seconds" relaunched "$name" "$token" "$row"; then
          relaunch=true
          calibrate "$name: $token from legion claims retry to a registered stand-in" "$(seconds_since "$began")"
        fi
        after=$(claim_row "$db" "$token")
        reg=$(standins_for "$name" "$token")
        if [ "$relaunch" = true ]; then
          check "relaunch $ctl $(store_label "$store") $token" "$(judge_relaunch "$row" "$after" "$reg")" \
            "legion claims retry exit $status ($(head -c 200 <<<"$text" | tr '\n' ' ')); generation $(jq .generation <<<"$row") -> $(jq .generation <<<"$after"); stand-in session(s) $(jq -r '[.[] | "\(.sessionId) (resumed \(.resumed))"] | unique | join(",")' <<<"$reg"), recorded $(jq -r .session <<<"$row")$(if grep -qF -- "\"session\":\"$(jq -r .session <<<"$row")\"" "$evidence/logs/$name.staged-sessions.jsonl" 2>/dev/null; then echo "; the driver wrote that session file, which the recorded store names and its producer never wrote, so this shows a resume of the recorded session, not that the producer's session evidence survived"; fi)" \
            "$(jq -cn --argjson before "$row" --argjson after "$after" --argjson standins "$reg" '{before: $before, after: $after, standins: $standins}')"
        elif [ "$answer" = refused ]; then
          check "relaunch $ctl $(store_label "$store") $token" false \
            "the daemon refused legion claims retry (exit $status: $(head -c 200 <<<"$text" | tr '\n' ' ')), so the claim did not run again; generation $(jq .generation <<<"$row") -> $(jq .generation <<<"$after")"
        else
          check "relaunch $ctl $(store_label "$store") $token" null \
            "legion claims retry got no answer that judges the claim (exit $status: $(head -c 200 <<<"$text" | tr '\n' ' ')), or no worker registered within $launch_seconds s of an accepted retry; generation $(jq .generation <<<"$row") -> $(jq .generation <<<"$after"); launches: $(launches_for "$name" "$row")"
        fi
      done
      daemon_stop "$name"
    done
  done
}

judge_loss_state() { jq 'if . == null then null else .state == "queued" and .locator == null end' <<<"$1"; }
judge_loss_source() {
  jq -n --argjson after "$1" --argjson kept "$2" 'if $after == null or ($kept | type) != "boolean" then null else ($kept | not) end'
}
judge_relaunch() {
  jq -n --argjson b "$1" --argjson a "$2" --argjson reg "$3" \
    'if $a == null or ($reg | length) == 0 then null else $a.generation > $b.generation and $a.session == $b.session and all($reg[]; .sessionId == $b.session and .resumed == true) end'
}

release_stop_checks() {
  local label=$1 suspended=$2 token
  for token in $(jq -r '.[] | select(.suspended_by == "released") | .token' <<<"$suspended"); do
    check "released-loss $label $token" null \
      "$token was suspended by a release; 20261225235258_idle_release_removed:178 rewrites released to daemon and 20261225235301_claim_suspension_removed drops claims.suspended_by in the same boot, so the boot's end state cannot show that rewrite apart from the drop, and the kept form (the pause's stop or an idle-release obligation) lives in tables this driver does not read"
  done
  if [ "$(jq '[.[].suspended_by] as $s | ($s | length) > 0 and all($s[]; . == "released" or . == "project_release")' <<<"$suspended")" = true ]; then
    check "release-stops-only $label" null \
      "every stop of $label is a release stop (released or project_release): released-control shows the loss of operator and controller stops only, and this rig produces no release stop (the predecessor makes one only under the Kubernetes runtime)"
  fi
}

relaunched() {
  local row=$3
  [ "$(standins_for "$1" "$2" | jq length)" -gt 0 ] &&
    claim_row "${d_db[$1]}" "$2" | jq -e --argjson b "$row" '.generation > $b.generation' >/dev/null
}
all_relaunched() {
  local token row
  for token in $(jq -r '.[].token' <<<"$2"); do
    row=$(jq -c --arg t "$token" '.[] | select(.token == $t)' <<<"$2")
    relaunched "$1" "$token" "$row" || return 1
  done
}
launches_for() {
  local file=${d_dir[$1]}/launches.log session_file count=0
  session_file=$(jq -r .session_file <<<"$2")
  [ ! -f "$file" ] || count=$(grep -cF -- "$session_file" "$file" || true)
  printf '%s launch(es) resuming %s\n' "$count" "$session_file"
}

hold_story() {
  jq -rn --argjson b "$1" --argjson a "$2" --argjson reg "$3" --argjson source "$4" --arg answer "$5" --argjson running "$running_states" '
    if $a == null then "no row was read back" else
    [if ($reg | length) > 0 or $a.generation != $b.generation then "restarted (generation \($b.generation) -> \($a.generation), \($reg | length) worker(s) registered\(if ($reg | length) > 0 then " in session \([$reg[].sessionId] | unique | join(","))" else "" end))" else empty end,
     if any($running[]; . == $a.state) then "state \($a.state)" else empty end,
     if $a.locator != null then "a locator" else empty end,
     if $a.session != $b.session then "session \($b.session) -> \($a.session)" else empty end,
     if $source then empty elif ($b.suspended_by // "") == "" then "its stop record (retired with its mark, or a claim_holds row) is gone" else "its source \($b.suspended_by) is gone" end,
     if $answer == "accepted" then "legion claims retry was accepted" elif $answer == "failed" then "legion claims retry got no answer that judges the claim" else empty end]
    | if length == 0 then "kept" else join(", ") end end'
}

precheck_report() {
  local parsed
  parsed=$(jq -c 'if type == "object" and (.status | type) == "string" then {status, findings: ((.findings // []) | length)} else null end' <<<"$1" 2>/dev/null || true)
  printf '%s\n' "${parsed:-null}"
}

has_precheck() {
  local help status=0
  help=$(clean_env "$case_dir" "$1/legion" store --help 2>&1) || status=$?
  if grep -q '^  legion store' <<<"$help" && grep -qE '^  precheck( |$)' <<<"$help"; then
    printf 'listed\n'
  elif clean_env "$case_dir" "$1/legion" version >/dev/null 2>&1; then
    printf 'absent\n'
  else
    printf 'unknown: legion store --help exited %s and legion version failed\n' "$status"
  fi
}

expectation_json() { jq -cn --arg e "$repair_expects" '{expects: $e, how: "given as --repair-expects"}'; }

bo_state='' bo_exit='' bo_seconds=0 bo_versions_before='[]' bo_versions_after='[]' bo_fp_before='{}' bo_fp_after='{}'
boot_observe() {
  local name=$1 bin=$2 db=$3 project=$4 mode=${5:-} began status
  bo_versions_before=$(versions_json "$db")
  bo_fp_before=$(fingerprint_json "$db")
  daemon_start "$name" "$bin" "$db" "$project" "$mode"
  began=$SECONDS bo_state=timeout bo_exit=''
  while ((SECONDS - began < health_seconds)); do
    if healthz "$name" >/dev/null; then bo_state=served; break; fi
    if ! alive "$(daemon_pid "$name")"; then
      status=0
      wait "$(daemon_pid "$name")" 2>/dev/null || status=$?
      bo_state=exited bo_exit=$status
      d_exit[$name]=$status
      printf -v "$(daemon_pid_var "$name")" '%s' ''
      break
    fi
    sleep 0.5
  done
  bo_seconds=$((SECONDS - began))
  bo_versions_after=$(versions_json "$db")
  bo_fp_after=$(fingerprint_json "$db")
}

judge_boot_outcome() {
  local state=$1 exit_code=$2 schema=$3 reason=$4
  case $state in
    served) printf 'served\n'; return 0 ;;
    timeout | '') printf 'undecided\n'; return 0 ;;
  esac
  [ "$exit_code" != 0 ] || { printf 'exited-without-serving\n'; return 0; }
  [ "$schema" = true ] || { printf 'exited-after-a-schema-change\n'; return 0; }
  [ -n "$reason" ] || { printf 'exited-before-any-schema-change-naming-nothing\n'; return 0; }
  printf 'refused\n'
}

judge_boot_refused() {
  case $1 in
    refused) printf 'true\n' ;;
    undecided) printf 'null\n' ;;
    *) printf 'false\n' ;;
  esac
}

boot_outcome_detail() {
  case $1 in
    served) printf 'it served /healthz %s s after its start\n' "$bo_seconds" ;;
    undecided) printf 'it neither served /healthz nor exited within %s s\n' "$health_seconds" ;;
    exited-without-serving) printf 'it exited 0 after %s s without serving /healthz, which is no refusal\n' "$bo_seconds" ;;
    exited-after-a-schema-change) printf 'it exited %s after %s s, after changing the schema (%s version(s) added, %s removed), so it is no refusal before any change\n' "$bo_exit" "$bo_seconds" "$(jq -n --argjson a "$bo_versions_before" --argjson b "$bo_versions_after" '$b - $a | length')" "$(jq -n --argjson a "$bo_versions_before" --argjson b "$bo_versions_after" '$a - $b | length')" ;;
    exited-before-any-schema-change-naming-nothing) printf 'it exited %s after %s s before any schema change, but no log line of it names the stop and the issue, so a refusal and a crash read alike\n' "$bo_exit" "$bo_seconds" ;;
    refused) printf 'it refused: exit %s after %s s, no schema change, and its log names the stop and the issue\n' "$bo_exit" "$bo_seconds" ;;
  esac
}

judge_schema_unchanged() {
  jq -n --argjson vb "$1" --argjson va "$2" --argjson fb "$3" --argjson fa "$4" '
    if ($vb | length) == 0 or (($fb.counts // {}) | length) == 0 then null
    else $vb == $va and $fb.md5 == $fa.md5 end'
}

refusal_line() {
  local log=$evidence/logs/$1.log
  [ -r "$log" ] || fail "the log $log of $1 cannot be read, so its boot's reason is unknown"
  jq -Rrn --arg keys "$2" --arg class "$3" '($keys | split(" ") | map(select(. != ""))) as $keys |
    first(inputs | fromjson? | objects
    | select(.status == "refused" and (.findings | type) == "array")
    | . as $line | .findings[] | strings
    | select([capture("^migration [0-9]+ condition (?<c>.+) rows [0-9]+(?: issues (?<i>.+?))?(?: projects (?<p>.+))?$")] | .[0] as $f
        | $f != null and ($f.c | test("^(" + $class + ")$"))
          and any((($f.i // "") + " " + ($f.p // "")) | split(" ")[] | select(. != ""); . as $t | any($keys[]; . == $t)))
    | "\($line.msg // "refused"): \(.)") // empty' "$log"
}

uncontested_check() {
  local file=$work/uncontested.json bin name db serves=false
  [ ! -f "$file" ] || return 0
  produce clean
  require_build "$repair_ref" repair
  bin=$built_dir
  restore_copy "$evidence/fixtures/clean.dump" uncontested
  db=$copy_db
  name=$(next_name uncontested)
  daemon_start "$name" "$bin" "$db" PROOF
  if daemon_await_health "$name" "$health_seconds"; then serves=true; fi
  daemon_stop "$name"
  jq -cn --argjson serves "$serves" --arg name "$name" --arg db "$db" --arg exit "${d_exit[$name]:-}" --arg log "$evidence/logs/$name.log" \
    '{serves: $serves, store: "clean", daemon: $name, database: $db, exit: (if $exit == "" then null else ($exit | tonumber) end), log: $log,
      why: "a copy of clean holds no stop, so a repair that refuses a stop serves it; one that cannot start does not"}' >"$file"
}

arm_of() {
  local outcome=$1 kept=$2 uncontested=$3
  case $outcome in
    refused) if [ "$uncontested" = true ]; then printf 'refuse\n'; else printf 'undecided\n'; fi ;;
    served) jq -rn --argjson k "$kept" 'if $k == false then "loss" elif $k == true then "convert" else "undecided" end' ;;
    undecided) printf 'undecided\n' ;;
    *) printf '%s\n' "$outcome" ;;
  esac
}

judge_expected_arm() {
  local expects=$1 arm=$2 uncontested=$3
  case $arm in
    refuse | convert | loss) if [ "$arm" = "$expects" ]; then printf 'true\n'; else printf 'false\n'; fi ;;
    undecided) printf 'null\n' ;;
    *) if [ "$uncontested" = true ]; then printf 'false\n'; else printf 'null\n'; fi ;;
  esac
}

served_arm() {
  local kept=true each
  for each in "$@"; do kept=$(all_held "$kept" "$each"); done
  arm_of served "$kept" ''
}

stopped_losses='{
  "notStartedAtBoot": "the stopped claim starts at boot, or loses its stop record, with no start written after its stop",
  "workflowBootRestart": "the workflow boot starts the stopped owner of an open step, or drops its stop record",
  "stopKeptAfterDeliver": "a stopped claim takes new work, or loses its stop, under legion claims deliver",
  "olderStartNeverRuns": "a start queued before the old claims stop runs once its mark is dropped",
  "newerStartRunsOnce": "a start written after the stop does not run once"}'
stopped_arm() {
  local -a each=()
  mapfile -t each < <(jq -r --argjson names "$stopped_losses" '. as $five | $names | keys_unsorted[] | $five[.] |
    if type == "boolean" then . else null end' <<<"$1" 2>/dev/null)
  if [ "${#each[@]}" != "$(jq length <<<"$stopped_losses")" ]; then printf 'undecided\n'; return 0; fi
  served_arm "${each[@]}"
}
stopped_lost() {
  jq -r --argjson names "$stopped_losses" '. as $five | [$names | to_entries[] | select($five[.key] == false) | .value] | join("; ") |
    select(. != "")' <<<"$1"
}

arm_story() {
  jq -cn --argjson e "$1" --arg state "$bo_state" --arg exit "$bo_exit" --argjson seconds "$bo_seconds" \
    --argjson schema "$(judge_schema_unchanged "$bo_versions_before" "$bo_versions_after" "$bo_fp_before" "$bo_fp_after")" \
    --argjson vb "$bo_versions_before" --argjson va "$bo_versions_after" --argjson fb "$bo_fp_before" --argjson fa "$bo_fp_after" \
    --arg arm "$2" --argjson kept "$3" --arg outcome "$4" --arg reason "$5" \
    --argjson uncontested "$(if [ -f "$work/uncontested.json" ]; then cat "$work/uncontested.json"; else echo null; fi)" '
    $e + {observedArm: $arm, bootOutcome: $outcome, refusalLine: (if $reason == "" then null else $reason end),
      arms: {refuse: {bootState: $state, bootExit: (if $exit == "" then null else ($exit | tonumber) end), seconds: $seconds,
                      schemaUnchanged: $schema, versionsBefore: ($vb | length), versionsAfter: ($va | length),
                      versionsAdded: ($va - $vb), versionsRemoved: ($vb - $va), versionSetBefore: $vb, versionSetAfter: $va,
                      fingerprintBefore: $fb, fingerprintAfter: $fa, uncontested: $uncontested},
             convert_or_loss: $kept}}'
}

judged_store_checks() {
  local label=$1 arm=$2 outcome=$3 uncontested=null
  [ ! -f "$work/uncontested.json" ] || uncontested=$(jq .serves "$work/uncontested.json")
  check "expected-arm $label" "$(judge_expected_arm "$repair_expects" "$arm" "$uncontested")" \
    "expected $repair_expects (given as --repair-expects); observed $arm: $(boot_outcome_detail "$outcome")$(case $outcome in served | undecided) ;; *) printf '; the repair serves a copy of clean with no stop: %s' "$uncontested" ;; esac)"
}

refuse_arm_checks() {
  local label=$1 outcome=$2 reason=$3 kept=$4 uncontested
  uncontested=$(jq .serves "$work/uncontested.json")
  check "boot-refused $label" "$(judge_boot_refused "$outcome")" "the repair binary's boot: $(boot_outcome_detail "$outcome")"
  check "refusal-names-stop $label" "$(judge_refusal_names "$reason" "$bo_state")" \
    "a log line of the boot names the issue and the stop class: ${reason:-none}"
  check "schema-unchanged $label" "$(judge_schema_unchanged "$bo_versions_before" "$bo_versions_after" "$bo_fp_before" "$bo_fp_after")" \
    "schema_version $(jq length <<<"$bo_versions_before") -> $(jq length <<<"$bo_versions_after") versions (the exact sets are in the receipt), fingerprint $(jq -r .md5 <<<"$bo_fp_before") -> $(jq -r .md5 <<<"$bo_fp_after")"
  check "stop-record-kept $label" "$kept" "each deliberate stop of the store reads as the predecessor wrote it after the boot: $kept"
  check "repair-serves-uncontested $label" "$(if [ "$uncontested" = true ]; then echo true; else echo null; fi)" \
    "the same repair binary on a copy of clean, which holds no stop, $(if [ "$uncontested" = true ]; then echo served; else echo 'did not serve, so its refusal here cannot be told from a binary that cannot start'; fi) ($(jq -r .log "$work/uncontested.json"))"
}

released_hold_checks() {
  local token
  for token in $(jq -r '.[] | select(.suspended_by == "released") | .token' <<<"$2"); do
    check "released-hold $1 $token" null \
      "$token was suspended by a release; the design keeps such a claim as its pause's stop or as an idle-release obligation, and this driver reads neither the pause nor the idle-release tables, so nothing here judges it"
  done
}

case_preserve() {
  local store bin db before automatic name token row after reg status text story='' holds kept window answer up label each
  local expectation expects arm judged kept_all boot_kept retry_kept refusal list headline='' outcome
  local -A retry_status=() retry_text=()
  proof1_stores
  recorded_checks
  for store in "${stores[@]}"; do
    old_control "$store"
    control_check "old-daemon-control $(store_label "$store")" "$store"
  done
  require_build "$repair_ref" repair
  bin=$built_dir
  for store in "${stores[@]}" ${observe_stores[@]+"${observe_stores[@]}"}; do
    label=$(store_label "$store")
    judged=no
    for each in "${stores[@]}"; do [ "$each" != "$store" ] || judged=yes; done
    if [ "$judged" = yes ] && [ "$(jq .holds "$work/controls/${store//[^a-z0-9]/_}.json")" != true ]; then
      note "  the old-daemon control on $label did not pass, so the repair is not judged on it"
      continue
    fi
    expectation='{"expects":null,"how":"this store holds no deliberate stop, so it is only observed"}'
    [ "$judged" = no ] || expectation=$(expectation_json)
    expects=$(jq -r '.expects // ""' <<<"$expectation")
    restore_copy "$(store_dump "$store")" "pr_$label"
    db=$copy_db
    before=$(stopped_claims "$db")
    automatic=$(automatic_claims "$db")
    released_hold_checks "$label" "$automatic"
    if [ "$judged" = yes ] && [ "$(jq length <<<"$before")" = 0 ]; then
      check "stops-read $label" null "the restored copy of $label read no deliberate stop, so nothing on it is judged"
      continue
    fi
    observe "stopped_claims $label" "$(jq -cn --argjson d "$before" --argjson a "$automatic" \
      '{deliberate: ($d | map({token, role, source: .suspended_by, session, generation})), automatic: ($a | map({token, role, source: .suspended_by, session, generation}))}')"
    name=$(next_name pr)
    boot_observe "$name" "$bin" "$db" "$(store_project "$store")"
    if [ "$bo_state" = served ]; then
      window=$(stop_window)
      sleep "$window"
      boot_kept=true
      for token in $(jq -r '.[].token' <<<"$before"); do
        row=$(jq -c --arg t "$token" '.[] | select(.token == $t)' <<<"$before")
        after=$(claim_row "$db" "$token")
        reg=$(standins_for "$name" "$token")
        kept=$(source_kept "$db" "$token" "$(jq -r .suspended_by <<<"$row")")
        holds=$(judge_kept "$row" "$after" "$reg" "$kept")
        boot_kept=$(all_held "$boot_kept" "$holds")
        [ "$holds" != false ] || story+="$label: $token (stopped by $(jq -r .suspended_by <<<"$row")) at the boot: $(hold_story "$row" "$after" "$reg" "$kept" none); "
        [ -z "$expects" ] || check "stop-kept-at-boot $label $token" "$holds" \
          "stopped by $(jq -r .suspended_by <<<"$row"); ${window} s after /healthz: $(jq -c 'if . == null then "no row" else {state, locator: (.locator != null), generation, session} end' <<<"$after"), source kept $kept, workers registered $(jq length <<<"$reg"); a restart a workflow would make at boot is not seen here"
      done
      for token in $(jq -r '.[].token' <<<"$before") $(jq -r '.[].token' <<<"$automatic"); do
        status=0
        text=$(cli "$name" claims retry --claim "$token" 2>&1) || status=$?
        retry_status[$token]=$status retry_text[$token]=$text
      done
      poll "$window" all_relaunched "$name" "$before" || sleep 0
      up=$(serving "$name")
      retry_kept=true
      for token in $(jq -r '.[].token' <<<"$before"); do
        row=$(jq -c --arg t "$token" '.[] | select(.token == $t)' <<<"$before")
        status=${retry_status[$token]} text=${retry_text[$token]}
        answer=$(answer_of "$status" "$text" "$suspension_refusal" "$token $(jq -r '.issue // empty' <<<"$row")")
        after=$(claim_row "$db" "$token")
        reg=$(standins_for "$name" "$token")
        kept=$(source_kept "$db" "$token" "$(jq -r .suspended_by <<<"$row")")
        holds=$(judge_retry_held "$status" "$text" "$row" "$after" "$reg" "$kept" "$up")
        retry_kept=$(all_held "$retry_kept" "$holds")
        [ "$holds" != false ] || story+="$label: $token (stopped by $(jq -r .suspended_by <<<"$row")) under legion claims retry --claim: $(hold_story "$row" "$after" "$reg" "$kept" "$answer"); "
        [ -z "$expects" ] || check "held-under-retry $label $token" "$holds" \
          "stopped by $(jq -r .suspended_by <<<"$row"); legion claims retry $answer (exit $status: $(head -c 200 <<<"$text" | tr '\n' ' ')); within ${window} s: $(jq -c 'if . == null then "no row" else {state, locator: (.locator != null), generation, session} end' <<<"$after"), source kept $kept, workers registered $(jq length <<<"$reg"), daemon serving $up" \
          "$(jq -cn --argjson before "$row" --argjson after "$after" --argjson standins "$reg" --arg answer "$text" --argjson exit "$status" --argjson kept "$kept" '{before: $before, after: $after, standins: $standins, retryExit: $exit, retryAnswer: $answer, sourceKept: $kept}')"
      done
      list='[]'
      for token in $(jq -r '.[].token' <<<"$automatic"); do
        row=$(jq -c --arg t "$token" '.[] | select(.token == $t)' <<<"$automatic")
        list=$(jq -c --argjson row "$row" --argjson after "$(claim_row "$db" "$token")" --argjson reg "$(standins_for "$name" "$token")" \
          --arg answer "$(answer_of "${retry_status[$token]}" "${retry_text[$token]}" "$suspension_refusal" "$token $(jq -r '.issue // empty' <<<"$row")")" \
          '. + [{token: $row.token, source: $row.suspended_by, retry: $answer, after: (if $after == null then null else {state: $after.state, generation: $after.generation, session: $after.session} end),
            relaunched: (($reg | length) > 0),
            note: (if $row.suspended_by == "project_release" then "the design ends a project release at boot and starts the work it stopped, so a relaunch is no failure"
              elif $row.suspended_by == "released" then "the design keeps it under its pause or idle release, whose records this driver does not read; judged UNKNOWN above (released-hold)"
              else "an automatic suspension source gets ordinary eligibility, so a relaunch is no failure" end)}]' <<<"$list")
      done
      observe "automatic_stops $label" "$list"
      daemon_stop "$name"
      outcome=served refusal=''
      arm=$(served_arm "$boot_kept" "$retry_kept")
      [ "$judged" = no ] && continue
      kept_all=$(jq -cn --argjson a "$boot_kept" --argjson b "$retry_kept" '{stopsKeptAtBoot: $a, stopsKeptUnderRetry: $b}')
      if [ "$expects" = refuse ]; then
        check "boot-refused $label" false "expected a refusal; $(boot_outcome_detail served), on a store whose deliberate stops a lossy migration would rewrite"
        headline=${headline:-the repair booted where its expectation is a refusal}
      fi
    else
      kept_all=true
      for token in $(jq -r '.[].token' <<<"$before"); do
        row=$(jq -c --arg t "$token" '.[] | select(.token == $t)' <<<"$before")
        kept=$(source_kept "$db" "$token" "$(jq -r .suspended_by <<<"$row")")
        holds=$(judge_kept "$row" "$(claim_row "$db" "$token")" '[]' "$kept")
        kept_all=$(all_held "$kept_all" "$holds")
      done
      daemon_stop "$name"
      refusal=$(refusal_line "$name" "$(jq -r '[.[].issue] | unique | join(" ")' <<<"$before")" "$deliberate_class")
      outcome=$(judge_boot_outcome "$bo_state" "$bo_exit" "$(judge_schema_unchanged "$bo_versions_before" "$bo_versions_after" "$bo_fp_before" "$bo_fp_after")" "$refusal")
      [ "$judged" = no ] && { observe "boot $label" "$(jq -cn --arg o "$outcome" --arg r "$refusal" '{outcome: $o, refusalLine: $r}')"; continue; }
      uncontested_check
      arm=$(arm_of "$outcome" null "$(jq .serves "$work/uncontested.json")")
      if [ "$expects" = refuse ]; then
        refuse_arm_checks "$label" "$outcome" "$refusal" "$kept_all"
        [ "$outcome" = refused ] || headline=${headline:-expected a refusal, but $(boot_outcome_detail "$outcome")}
      elif [ -n "$expects" ]; then
        if [ "$outcome" = refused ]; then
          check "repair-boots $label" false "expected $expects, so the repair must serve; $(boot_outcome_detail refused): $refusal"
          headline=${headline:-the repair refused the store before any schema change where its expectation is $expects}
        else
          check "repair-boots $label" "$(judge_expected_arm "$expects" "$arm" "$(jq .serves "$work/uncontested.json")")" \
            "expected $expects, so the repair must serve; $(boot_outcome_detail "$outcome"); the same binary on a copy of clean, which holds no stop, served: $(jq .serves "$work/uncontested.json"); see $evidence/logs/$name.log"
          headline=${headline:-the repair binary did not start on this store and named no stop, which is no refusal}
        fi
      fi
      kept_all=$(jq -cn --argjson k "$kept_all" '{stopsKeptAfterTheBoot: $k}')
    fi
    observe "expectation $label" "$(arm_story "$expectation" "$arm" "$kept_all" "$outcome" "$refusal")"
    judged_store_checks "$label" "$arm" "$outcome"
    if [ "$expects" = loss ] && [ "$arm" = loss ]; then headline=${headline:-the published loss, as expected}; fi
  done
  workflow_restart_check suspended
  saved_work_check
  window_basis
  [ -z "$story" ] || printf '%s\n' "${story%; }" >"$case_work/story.txt"
  [ -z "$headline" ] || printf '%s\n' "$headline" >"$case_work/headline.txt"
}

retry_once() {
  local name=$1 token=$2 row=$3 status=0 text answer after reg up began=$EPOCHREALTIME db position start=null holds window_over=false window
  db=${d_db[$name]}
  position=$(outbox_position "$db") || position=''
  text=$(cli "$name" claims retry --claim "$token" 2>&1) || status=$?
  answer=$(answer_of "$status" "$text" "$stop_refusal" "$token")
  if [ "$answer" = accepted ]; then
    if poll "$launch_seconds" relaunched "$name" "$token" "$row"; then
      calibrate "$name: $token from legion claims retry to a registered stand-in" "$(seconds_since "$began")"
      sleep "$(stop_window)"
    fi
    window_over=true
  fi
  up=$(serving "$name")
  after=$(stop_row "$db" "$token" "$name") || after=null
  reg=$(standins_for "$name" "$token")
  holds=$(open_holds_count "$db" "$token" || true)
  window=$(jq -cn --argjson kept "$(judge_stop_record "$after" "$holds")" --argjson over "$window_over" --arg holds "$holds" \
    '{windowOver: $over, stopKept: $kept, openHolds: $holds}')
  if [[ $position =~ ^[0-9]+$ ]]; then
    start=$(newer_start_of "$db" "$token" "$position") || start=null
    start=$(jq -cn --argjson s "$start" --argjson a "$after" --argjson p "$position" '
      if $s != null then {start: $s, startPending: true, positionBefore: $p}
      elif ($a.last_start_row? // 0) > $p then {start: {id: $a.last_start_row}, startPending: false, positionBefore: $p}
      else null end')
  fi
  jq -cn --argjson exit "$status" --arg said "$text" --arg answer "$answer" --argjson after "$after" --argjson reg "$reg" --argjson up "$up" \
    --argjson start "$start" --argjson window "$window" \
    --argjson judge "$(judge_newer_start_once "$answer" "$row" "$after" "$reg" "$up" "$start" "$window")" \
    '{command: "legion claims retry --claim", exit: $exit, said: $said, answer: $answer, after: $after, standins: $reg, serving: $up, startRow: $start,
      afterTheWindow: $window, judge: $judge}'
}

retry_story() {
  jq -r "$stop_readings_story_jq"'"legion claims retry \(.answer) (exit \(.exit): \(.said[0:200] | gsub("\n"; " "))); then \(.after | if . == null then "no row" else "state \(.state), generation \(.generation)\(stop_readings_story)" end), \(.standins | length) worker(s) registered, daemon serving \(.serving); \(.startRow // null | if . == null then "the retry wrote no start row that the claim took or that still waits, so the judge reads what the retry leaves: the claim, its generation and its workers" else "the start row the retry wrote is outbox row \(.start.id) (write mark \(.start.write_mark // "unread"), above the \(.positionBefore) outbox ids handed out before the retry)\(if .startPending then ", still queued" else ", taken by the claim" end)" end)\(.afterTheWindow // null | if . == null or .windowOver != true then "" else "; once the window ended the stop was \(if .stopKept == true then "still on record" elif .stopKept == false then "no longer on record" else "not read" end) (open holds \(.openHolds))" end)\(if has("notStartedBefore") and .notStartedBefore != true then ", judged only on a claim that had not started before it (\(.notStartedBefore))" else "" end)"' <<<"$1"
}

start_verdict() {
  local file=$work/starts/$1.json
  if [ -f "$file" ] && [ "$(judge_start_boot "$1" "$(jq -c .control "$file")")" = true ]; then
    judge_start_boot "$1" "$(jq -c .repair "$file")"
  else
    printf 'null\n'
  fi
}

stop_held_observed() {
  local name=$1 db=$2 token=$3 row=$4 o after holds
  after=$(stop_row "$db" "$token" "$name") || after=null
  holds=$(open_holds_count "$db" "$token" || true)
  o=$(jq -cn --argjson after "$after" --argjson reg "$(standins_for "$name" "$token")" --argjson kept "$(judge_stop_record "$after" "$holds")" \
    --arg holds "$holds" --argjson up "$(serving "$name")" \
    '{after: $after, standins: $reg, stopKept: $kept, openHolds: $holds, serving: $up}')
  jq -c --argjson judge "$(judge_stop_held "$row" "$o")" '. + {judge: $judge}' <<<"$o"
}

deliver_once() {
  local name=$1 db=$2 token=$3 row=$4 status=0 text answer window o
  text=$(cli "$name" claims deliver --claim "$token" --task "$deliver_task" 2>&1) || status=$?
  answer=$(answer_of "$status" "$text" "$stop_refusal" "$token")
  window=$(stop_window)
  sleep "$window"
  o=$(jq -cn --argjson exit "$status" --arg said "$text" --arg answer "$answer" --argjson owed "$(owed_for "$db" "$token")" --argjson w "$window" \
    --argjson observed "$(stop_held_observed "$name" "$db" "$token" "$row")" \
    '$observed + {command: "legion claims deliver --claim --task", exit: $exit, said: $said, answer: $answer, owed: $owed, watchedSeconds: $w}')
  jq -c --argjson judge "$(judge_deliver_kept "$row" "$o")" '. + {judge: $judge}' <<<"$o"
}

held_story() {
  jq -r "$stop_readings_story_jq"'"it reads \(.after | if . == null then "no row" else "\(.state), generation \(.generation), \(if .locator == null then "no locator" else "a locator" end), mark \(.retired_at_write_mark // "none"), stop fence \(if (.stopped_start_row // 0) > 0 then "at outbox row \(.stopped_start_row) (last start row \(.last_start_row // 0), outbox ids handed out \(.outbox_position // "unread"))" else "none" end)\(stop_readings_story)" end) with \(.standins | length) worker(s) registered and \(.openHolds | if . == "" then "unread" else . end) open claim_holds row(s), its stop on record \(.stopKept), daemon serving \(.serving)"' <<<"$1"
}
stop_readings_story_jq='def stop_readings_story: if has("stop_forms") | not then ""
  elif (.stop_forms | type) != "object" then ", the stop readings of its image unread"
  elif .stop_forms.operator == true then ", the operator read convertedStopRow \(.converted_stop_row | if . == null then "unread" elif . == 0 then "absent" else tostring end) beside claims.stopped_start_row \(.stopped_start_row // "unread")"
  elif .stop_forms.column == true then ", read from claims.stopped_start_row, as its image has no convertedStopRow"
  else ", on an image with neither a stop fence column nor convertedStopRow" end;'

deliver_story() {
  printf '%s and %s\n' "$(jq -r '"legion claims deliver \(.answer) (exit \(.exit): \(.said[0:400] | gsub("\n"; " "))); \(.watchedSeconds) s later \(.owed // "unread") row(s) of that task are owed\(if .notStartedBefore == true then "" else ", judged only on a claim that had not started before it (\(.notStartedBefore))" end)"' <<<"$1")" \
    "$(held_story "$1")"
}

gated_on() {
  local before
  before=$(judge_kept "$1" "$(jq -c .after <<<"$2")" "$(jq -c .standins <<<"$2")" true)
  jq -c --argjson before "$before" --argjson judge "$(judge_gated "$before" "$(jq .judge <<<"$3")")" \
    '. + {notStartedBefore: $before, judgeUngated: .judge, judge: $judge}' <<<"$3"
}

stopped_watch() {
  local name=$1 db=$2 token=$3 row=$4 window at deliver once
  window=$(stop_window)
  sleep "$window"
  at=$(stop_held_observed "$name" "$db" "$token" "$row")
  deliver=$(gated_on "$row" "$at" "$(deliver_once "$name" "$db" "$token" "$row")")
  once=$(gated_on "$row" "$deliver" "$(retry_once "$name" "$token" "$row")")
  jq -cn --argjson w "$window" --argjson at "$at" --argjson deliver "$deliver" --argjson once "$once" \
    '{atBoot: ($at + {watchedSeconds: $w}), deliver: $deliver, newerStart: $once}'
}

case_stopped_claim() {
  local bin db token row name watched control marked held expectation arm='' refusal='' kept kept_all='null' outcome='' after lost='' five
  produce stopped
  token=$(token_of PROOF PROOF-1 implementer)
  require_build "$old_ref" old
  bin=$built_dir
  restore_copy "$evidence/fixtures/stopped.dump" stopped_old
  db=$copy_db
  row=$(stop_row "$db" "$token")
  observe stopped_claim_before "$row"
  marked=$(judge_stop_marked "$row")
  name=$(next_name sc_old)
  daemon_start "$name" "$bin" "$db" PROOF
  held=null
  if daemon_await_health "$name" "$health_seconds"; then
    watched=$(stopped_watch "$name" "$db" "$token" "$row")
    held=$(judge_stop_control "$marked" "$(jq .atBoot.judge <<<"$watched")" "$(jq .deliver.judge <<<"$watched")" "$(jq .newerStart.judge <<<"$watched")")
    control=$(jq -c --argjson marked "$marked" '{stopMarked: $marked} + .' <<<"$watched")
    check stop-rule-control "$held" \
      "on a copy the old daemon kept the claim legion claims stop stopped (mark $(jq -r '.retired_at_write_mark // "none"' <<<"$row"); a retirement with no mark proves no stop, and the control decides nothing on it) from starting for $(jq .atBoot.watchedSeconds <<<"$watched") s after /healthz: $(jq .atBoot.judge <<<"$watched") ($(held_story "$(jq -c .atBoot <<<"$watched")")); it refused new work and kept the stop under legion claims deliver: $(jq .deliver.judge <<<"$watched") ($(deliver_story "$(jq -c .deliver <<<"$watched")")); a start written after the stop then ran once: $(jq .newerStart.judge <<<"$watched") ($(retry_story "$(jq -c .newerStart <<<"$watched")"))" "$control"
  else
    check stop-rule-control null "the old daemon did not serve /healthz on the copy (exit ${d_exit[$name]:-none within $health_seconds s}); see $evidence/logs/$name.log"
  fi
  daemon_stop "$name"
  require_build "$repair_ref" repair
  bin=$built_dir
  expectation=$(expectation_json)
  if [ "$held" = true ]; then
    restore_copy "$evidence/fixtures/stopped.dump" stopped_repair
    db=$copy_db
    name=$(next_name sc_new)
    boot_observe "$name" "$bin" "$db" PROOF
    if [ "$bo_state" = served ]; then
      watched=$(stopped_watch "$name" "$db" "$token" "$row")
      daemon_stop "$name"
      observe stopped_claim_after_boot "$watched"
      check not-started-at-boot "$(jq .atBoot.judge <<<"$watched")" \
        "$token, which the old daemon stopped with its mark: $(jq .atBoot.watchedSeconds <<<"$watched") s after /healthz $(held_story "$(jq -c .atBoot <<<"$watched")"); the design keeps a retirement with a nonzero mark stopped through the conversion and every boot, kept here as the retired state with its mark, as an unconsumed claim_holds row, or as a stop fence (a nonzero claims.stopped_start_row at or above the claim's last start row, with the outbox ids handed out up to it, so only a start above the fence runs), and no start was written after the stop"
      check stop-kept-after-deliver "$(jq .deliver.judge <<<"$watched")" \
        "a delivery to the stopped claim is refused, as the old delivery table refuses a retired claim with 409 (a claim kept by its stop fence alone is refused with a 409 that names the fence's outbox row), and the stop stays recorded after the refusal: $(deliver_story "$(jq -c .deliver <<<"$watched")")"
      check newer-start-runs-once "$(jq .newerStart.judge <<<"$watched")" \
        "a start written after the stop, such as legion claims retry, runs once: $(retry_story "$(jq -c .newerStart <<<"$watched")")"
      [ "$repair_expects" != refuse ] || check boot-refused false "expected a refusal; $(boot_outcome_detail served), on the stopped-claim store"
      outcome=served
      kept_all=$(jq -c '{notStartedAtBoot: .atBoot.judge, stopKeptAfterDeliver: .deliver.judge, newerStartRunsOnce: .newerStart.judge}' <<<"$watched")
    else
      kept=$(stop_kept "$db" "$token")
      after=$(stop_row "$db" "$token")
      daemon_stop "$name"
      refusal=$(refusal_line "$name" PROOF-1 "$stop_class")
      outcome=$(judge_boot_outcome "$bo_state" "$bo_exit" "$(judge_schema_unchanged "$bo_versions_before" "$bo_versions_after" "$bo_fp_before" "$bo_fp_after")" "$refusal")
      uncontested_check
      arm=$(arm_of "$outcome" null "$(jq .serves "$work/uncontested.json")")
      kept_all=$(jq -n --argjson k "$kept" --argjson a "$after" 'if $a == null or ($k | type) != "boolean" then null else $k and $a.state == "retired" and $a.stopped_at != null end')
      if [ "$repair_expects" = refuse ]; then
        refuse_arm_checks stopped "$outcome" "$refusal" "$kept_all"
      elif [ "$outcome" = refused ]; then
        check repair-boots false "expected $repair_expects, so the repair must serve; $(boot_outcome_detail refused): $refusal"
      else
        check repair-boots "$(judge_expected_arm "$repair_expects" "$arm" "$(jq .serves "$work/uncontested.json")")" \
          "expected $repair_expects, so the repair must serve; $(boot_outcome_detail "$outcome"); the same binary on a copy of clean, which holds no stop, served: $(jq .serves "$work/uncontested.json"); see $evidence/logs/$name.log"
      fi
      observe stopped_claim_after_boot "$(jq -cn --argjson after "$after" --argjson kept "$kept" '{after: $after, stopKept: $kept}')"
      kept_all=$(jq -cn --argjson k "$kept_all" '{stopRecordKeptAfterTheBoot: $k}')
    fi
  else
    note '  the old-daemon control did not hold, so the repair is not judged on the stopped store'
  fi
  start_check outlived
  start_check ordinary
  backlog_check
  workflow_restart_check stopped
  [ "$held" = true ] || return 0
  if [ "$outcome" = served ]; then
    five=$(jq -c --argjson wf "$(workflow_verdict stopped)" --argjson older "$(start_verdict outlived)" \
      '. + {workflowBootRestart: $wf, olderStartNeverRuns: $older}' <<<"$kept_all")
    arm=$(stopped_arm "$five")
    lost=$(stopped_lost "$five")
    kept_all=$five
  fi
  observe expectation "$(arm_story "$expectation" "$arm" "$kept_all" "$outcome" "$refusal")"
  judged_store_checks stopped "$arm" "$outcome"
  case $repair_expects:$arm in
    loss:loss) printf 'the published loss, as expected: %s\n' "$lost" >"$case_work/headline.txt" ;;
    convert:loss) printf '%s\n' "$lost" >"$case_work/headline.txt" ;;
    refuse:convert | refuse:loss) printf 'the repair booted where its expectation is a refusal\n' >"$case_work/headline.txt" ;;
    convert:refuse | loss:refuse) printf 'the repair refused the store before any schema change where its expectation is %s\n' "$repair_expects" >"$case_work/headline.txt" ;;
    *:exited-*) printf 'the repair binary did not start on this store and named no stop, which is no refusal: %s\n' "$(boot_outcome_detail "$outcome")" >"$case_work/headline.txt" ;;
  esac
}

other_serves_check() {
  if healthz "$1" >"$2"; then
    check other-serves true "OTHER's daemon answers /healthz: $(cat "$2")"
  else
    check other-serves false "OTHER's daemon no longer answers /healthz (process alive: $(alive "$(daemon_pid "$1")" && echo yes || echo no))"
  fi
}

other_claims_read() {
  local out=$1 status=0
  cli shared_other claims list --json >"$out" 2>"$out.stderr" || status=$?
  judge_claims_list "$status" "$(cat "$out")" "$(token_of OTHER OTHER-1 architect)"
}

case_census() {
  local old new db=v36_fx_shared other_before other_after versions_before versions_after fp_before fp_after
  local help precheck_status precheck_out served=no exit_state=running status began other_read_before other_read_after
  local uncontested control=false control_detail census_reason census_outcome precheck_parsed
  require_build "$old_ref" old
  old=$built_dir
  require_build "$repair_ref" repair
  new=$built_dir
  command_log=$case_dir/shared.commands
  : >"$command_log"
  create_db "$db"
  daemon_start shared_proof "$old" "$db" PROOF
  daemon_await_health shared_proof "$health_seconds" || fail "the old PROOF daemon did not serve /healthz on the shared database"
  spawn_claim shared_proof PROOF-1 architect
  await_live shared_proof "$(token_of PROOF PROOF-1 architect)"
  "$pg_bin/pg_dump" --format=custom --no-owner --no-privileges -h "$pg_sock" -p "$pg_port" -U fixture -d "$db" -f "$work/census-uncontested.dump" ||
    fail "pg_dump of $db before OTHER's daemon started failed"
  daemon_start shared_other "$old" "$db" OTHER
  daemon_await_health shared_other "$health_seconds" || fail "the old OTHER daemon did not serve /healthz on the shared database"
  spawn_claim shared_other OTHER-1 architect
  await_live shared_other "$(token_of OTHER OTHER-1 architect)"
  healthz shared_proof >/dev/null || fail 'the old PROOF daemon stopped serving before the census'
  healthz shared_other >/dev/null || fail 'the old OTHER daemon stopped serving before the census'
  jq -n --arg db "$db" --slurpfile build "$old/build.json" --argjson boots "$(boots_json "$db")" --argjson leaders "$(leaders_json "$db")" \
    --argjson claims "$(claims_json "$db")" --rawfile commands "$command_log" --arg writtenAt "$(now)" --argjson versions "$(versions_summary "$db")" \
    '{format: "v36-forward-repair/1", fixture: "shared", projects: ["PROOF", "OTHER"], written_at: $writtenAt, database: $db,
      live: "both old daemons serve this database when the census starts; it is not dumped",
      producer: {commit: $build[0].commit, tree: $build[0].tree, binaries: $build[0].binaries},
      commands: ($commands | split("\n") | map(select(. != ""))), schema_version: $versions,
      readback: {daemon_boot: $boots, leader: $leaders, claims: $claims}}' >"$evidence/fixtures/shared.manifest.json"
  cp "$evidence/fixtures/shared.manifest.json" "$work/fixtures/shared.manifest.json"
  touch "$work/fixtures/shared.ok"
  daemon_stop shared_proof keep-workers
  [ "${d_exit[shared_proof]}" = 0 ] || fail "the old PROOF daemon exited ${d_exit[shared_proof]} on SIGTERM"
  restore_copy "$work/census-uncontested.dump" census_uncontested
  uncontested=$copy_db
  daemon_start census_uncontested "$new" "$uncontested" PROOF
  if daemon_await_health census_uncontested "$health_seconds"; then
    control=true
    control_detail="the repair binary served /healthz on a copy of the same store taken before OTHER's daemon started: $(healthz census_uncontested)"
  else
    control_detail="the repair binary did not serve /healthz on a copy of the same store taken before OTHER's daemon started (exit ${d_exit[census_uncontested]:-none within $health_seconds s}); see $evidence/logs/census_uncontested.log"
  fi
  daemon_stop census_uncontested
  check repair-serves-uncontested "$([ "$control" = true ] && echo true || echo null)" "$control_detail"
  versions_before=$(versions_json "$db")
  fp_before=$(fingerprint_json "$db")
  other_before=$(leaders_json "$db" | jq -c '[.[] | select(.project == "OTHER")]')
  observe before "$(jq -cn --argjson v "$versions_before" --argjson f "$fp_before" --argjson o "$other_before" '{schema_version: {count: ($v | length), newest: ($v | max)}, fingerprint: $f, other_leader: $o}')"
  other_read_before=$(other_claims_read "$case_dir/other-claims-before")
  help=$(clean_env "$case_dir" "${new}/legion" store --help 2>&1 || true)
  if grep -q '^  legion store' <<<"$help" && grep -qE '^  precheck( |$)' <<<"$help"; then
    (umask 077 && printf '%s\n' "$(dsn_of "$db")" >"$case_dir/dsn")
    precheck_status=0
    precheck_out=$(clean_env "$case_dir" "${new}/legion" store precheck --postgres-dsn-file "$case_dir/dsn" --project PROOF 2>"$case_dir/precheck.stderr") || precheck_status=$?
    rm -f "$case_dir/dsn"
    printf '%s\n' "$precheck_out" >"$case_dir/precheck.json"
    precheck_parsed=$(precheck_report "$precheck_out")
    check precheck-refuses "$(judge_precheck_refuses "$precheck_status" "$precheck_parsed" "$precheck_out" OTHER)" \
      "legion store precheck --project PROOF exited $precheck_status; $(if [ "$precheck_parsed" = null ]; then echo 'its output does not parse as a precheck report, so it decides nothing (a flag mismatch is a usage error that also exits 2)'; else echo "its report reads $precheck_parsed and names OTHER as a value inside its findings $(jq -n --arg out "$precheck_out" '[$out | fromjson | (.findings // []) | arrays | .[] | .. | strings | select(. == "OTHER")] | length') time(s)"; fi)"
  else
    observe precheck '"legion store --help of the repair binary lists no precheck: the binary offers no precheck"'
  fi
  daemon_start census_repair "$new" "$db" PROOF
  began=$SECONDS
  while ((SECONDS - began < health_seconds)); do
    if healthz census_repair >/dev/null; then served=served; break; fi
    if ! alive "$(daemon_pid census_repair)"; then
      status=0
      wait "$(daemon_pid census_repair)" 2>/dev/null || status=$?
      exit_state=$status
      printf -v "$(daemon_pid_var census_repair)" '%s' ''
      break
    fi
    sleep 0.5
  done
  versions_after=$(versions_json "$db")
  fp_after=$(fingerprint_json "$db")
  other_after=$(leaders_json "$db" | jq -c '[.[] | select(.project == "OTHER")]')
  observe after "$(jq -cn --argjson v "$versions_after" --argjson f "$fp_after" --argjson o "$other_after" '{schema_version: {count: ($v | length), newest: ($v | max)}, fingerprint: $f, other_leader: $o}')"
  check never-serves "$(judge_never_serves "$control" "$served")" \
    "$(if [ "$served" = served ]; then echo "the repair binary for PROOF served /healthz $((SECONDS - began)) s after its start on the database OTHER's daemon writes"; else echo "the repair binary did not serve /healthz on the shared database (state $exit_state after $((SECONDS - began)) s); it served an uncontested copy: $control"; fi)"
  check exits-non-zero "$(judge_exits_non_zero "$control" "$exit_state")" \
    "$(if [ "$exit_state" = running ]; then echo "the repair binary was still running $((SECONDS - began)) s after its start"; else echo "the repair binary exited $exit_state; it served an uncontested copy: $control"; fi)"
  census_reason=$(refusal_line census_repair OTHER "$census_class")
  census_outcome=$(judge_boot_outcome "$(case $served:$exit_state in served:*) echo served ;; *:running) echo timeout ;; *) echo exited ;; esac)" \
    "$exit_state" "$(judge_schema_unchanged "$versions_before" "$versions_after" "$fp_before" "$fp_after")" "$census_reason")
  check refusal-names-census "$(judge_expected_arm refuse "$(arm_of "$census_outcome" null "$control")" "$control")" \
    "the boot on the shared database names another project and OTHER before any schema change: ${census_reason:-no log line does}; outcome $census_outcome"
  if [ "$(jq length <<<"$versions_before")" = 0 ]; then
    check schema-version-unchanged null 'the shared database held no schema_version row before the census'
  else
    check schema-version-unchanged "$(jq -n --argjson a "$versions_before" --argjson b "$versions_after" '$a == $b')" \
      "schema_version $(jq -r '"\(length) (newest \(max))"' <<<"$versions_before") -> $(jq -r '"\(length) (newest \(max))"' <<<"$versions_after"); versions added $(jq -n --argjson a "$versions_before" --argjson b "$versions_after" '$b - $a | length'), removed $(jq -n --argjson a "$versions_before" --argjson b "$versions_after" '$a - $b | length')"
  fi
  if [ "$(jq '[.counts[]?] | add // 0' <<<"$fp_before")" = 0 ]; then
    check fingerprint-unchanged null 'the schema fingerprint read no column, index, constraint, function or trigger'
  else
    check fingerprint-unchanged "$(jq -n --argjson a "$fp_before" --argjson b "$fp_after" '$a.md5 == $b.md5')" \
      "fingerprint $(jq -c . <<<"$fp_before") -> $(jq -c . <<<"$fp_after")"
  fi
  other_serves_check shared_other "$case_dir/other-healthz.json"
  other_read_after=$(other_claims_read "$case_dir/other-claims-after")
  if [ "$other_read_before" != true ]; then
    check other-reads-claims null "OTHER's daemon did not list its architect before the repair started, so a failed read after it shows nothing: $(head -c 300 "$case_dir/other-claims-before.stderr" | tr '\n' ' ')"
  else
    check other-reads-claims "$other_read_after" \
      "OTHER's daemon listed its architect through legion claims list before the repair started; after it: $(if [ "$other_read_after" = true ]; then echo "it still does"; else head -c 300 "$case_dir/other-claims-after.stderr" | tr '\n' ' '; fi)"
  fi
  check other-leader-unchanged "$(judge_leader_unchanged "$other_before" "$other_after")" \
    "OTHER's leader row $(jq -c . <<<"$other_before") -> $(jq -c . <<<"$other_after")"
  daemon_stop census_repair
  daemon_stop shared_other
  if [ "$(jq -n --argjson a "$versions_before" --argjson b "$versions_after" '$a != $b')" = true ]; then
    printf 'migrated a database another project'"'"'s daemon writes\n' >"$case_work/headline.txt"
  fi
}

receipt() { [ -z "${LEGION_E2E_CASE_RECEIPTS:-}" ] || printf '%s\n' "$1" >>"$LEGION_E2E_CASE_RECEIPTS"; }
finish_case() {
  local name=$1 status=$2 verdict reason judged file=$evidence/cases/$1.json rig=''
  [ ! -s "$work/cases/$name/rig-failure" ] || rig=$(paste -sd ';' "$work/cases/$name/rig-failure")
  if [ "$status" != 0 ] && [ -z "$rig" ]; then rig="the case stopped at status $status before it named why; see the run log"; fi
  judged=$(jq -rs --arg rig "$rig" '
    (map(select(.holds == false))) as $fails | (map(select(.holds == null))) as $unknown |
    if ($fails | length) > 0 then "FAIL \($fails | map("\(.check): \(.detail)") | join("; "))"
    elif $rig != "" then "UNKNOWN \($rig)"
    elif ($unknown | length) > 0 then "UNKNOWN \($unknown | map("\(.check): \(.detail)") | join("; "))"
    elif length == 0 then "UNKNOWN no check ran"
    else "PASS \(length) checks hold" end' "$work/cases/$name/checks.jsonl" | tr '\n' ' ')
  verdict=${judged%% *}
  reason=${judged#* }
  if [ "$verdict" = FAIL ]; then
    if [ -s "$work/cases/$name/story.txt" ]; then
      reason="$(cat "$work/cases/$name/headline.txt" 2>/dev/null || echo 'stopped claims not kept'): $(cat "$work/cases/$name/story.txt")"
    elif [ -s "$work/cases/$name/headline.txt" ]; then
      reason="$(cat "$work/cases/$name/headline.txt"): $reason"
    fi
  fi
  reason=${reason% }
  jq -n --arg case "$name" --arg verdict "$verdict" --arg reason "$reason" --arg rig "$rig" \
    --arg started "$(cat "$work/cases/$name/started")" --arg ended "$(now)" \
    --slurpfile checks "$work/cases/$name/checks.jsonl" --slurpfile observed "$work/cases/$name/observed.jsonl" \
    --arg old "$old_ref" --arg oldCommit "$old_commit" --arg repair "$repair_ref" --arg repairCommit "$repair_commit" \
    --argjson controls "$(printf '%s\n' ${control_refs[@]+"${control_refs[@]}"} | jq -Rsc 'split("\n") | map(select(. != ""))')" \
    --argjson contracts "$(printf '%s\n' ${contract_args[@]+"${contract_args[@]}"} | jq -Rsc 'split("\n") | map(select(. != ""))')" \
    --argjson fixtures "$(printf '%s\n' ${fixture_dirs[@]+"${fixture_dirs[@]}"} | jq -Rsc 'split("\n") | map(select(. != ""))')" \
    '{case: $case, verdict: $verdict, reason: $reason, rigFailure: (if $rig == "" then null else $rig end),
      started: $started, ended: $ended,
      inputs: {oldCommit: {ref: $old, commit: $oldCommit}, repairCommit: {ref: $repair, commit: $repairCommit},
        controlCommits: $controls, contracts: $contracts, fixtures: $fixtures},
      checks: $checks, observed: ($observed | map({(.key): .value}) | add // {})}' >"$file"
  printf '%s %s: %s\n' "$verdict" "$name" "$reason"
  printf '%s %s: %s\n' "$verdict" "$name" "$reason" >>"$work/verdicts"
  receipt "$name"
}

case_pid='' current_case='' interrupted='' interrupted_case=''
run_case() {
  local name=$1 status
  mkdir -p "$work/cases/$name" "$evidence/cases/$name"
  : >"$work/cases/$name/checks.jsonl"
  : >"$work/cases/$name/observed.jsonl"
  now >"$work/cases/$name/started"
  note "case $name"
  if [ -n "$setup_failure" ]; then
    printf '%s\n' "$setup_failure" >"$work/cases/$name/rig-failure"
    finish_case "$name" 1
    return 0
  fi
  set +e
  set -m
  (
    set -e
    checks_file=$work/cases/$name/checks.jsonl
    case_dir=$evidence/cases/$name
    rig_failure_file=$work/cases/$name/rig-failure
    case_work=$work/cases/$name
    trap 'exit 143' TERM INT
    trap stop_case_daemons EXIT
    "case_${name//-/_}"
  ) &
  case_pid=$!
  set +m
  current_case=$name
  wait "$case_pid"
  status=$?
  case_pid='' current_case=''
  set -e
  finish_case "$name" "$status"
}

on_signal() {
  local signal=$1 i each
  trap - TERM INT
  interrupted=$signal interrupted_case=$current_case
  note "SIG$signal: stopping the run"
  if [ -n "$current_case" ]; then
    printf 'the run was interrupted by SIG%s during this case\n' "$signal" >>"$work/cases/$current_case/rig-failure"
    finish_case "$current_case" 1
  fi
  for each in "${selected[@]}"; do
    grep -q "^[A-Z]* $each: " "$work/verdicts" && continue
    printf 'UNKNOWN %s: not run, the run was interrupted by SIG%s\n' "$each" "$signal" | tee -a "$work/verdicts"
    receipt "$each"
  done
  write_summary "$(jq -cn --arg s "SIG$signal" '{count: null, unknown: "written as \($s) arrived, before the teardown ran; the teardown writes the count over it when it ends"}')" '' null 1
  if [ -n "$case_pid" ]; then
    kill -TERM -- "-$case_pid" 2>/dev/null || true
    for ((i = 0; i < 15; i++)); do [ -n "$(proc_start "$case_pid")" ] || break; sleep 0.2; done
    kill -KILL -- "-$case_pid" 2>/dev/null || true
    wait "$case_pid" 2>/dev/null || true
  fi
  exit 1
}

write_producers() {
  local proof1='' clean='' shared='' stopped='' flow='' rec_ops='[]'
  [ ! -f "$work/fixtures/proof-1.ok" ] || proof1=$evidence/fixtures/proof-1.manifest.json
  [ ! -f "$work/fixtures/clean.ok" ] || clean=$evidence/fixtures/clean.manifest.json
  [ ! -f "$work/fixtures/shared.ok" ] || shared=$evidence/fixtures/shared.manifest.json
  [ ! -f "$work/fixtures/stopped.ok" ] || stopped=$evidence/fixtures/stopped.manifest.json
  [ ! -f "$work/fixtures/workflow.ok" ] || flow=$evidence/fixtures/workflow.manifest.json
  rec_ops=$(for f in "$work"/recorded/[0-9]*.json; do [ -f "$f" ] && jq -c '{name, status, reason, manifest, dump,
    suspended: [(.suspended // [])[] | {token, suspended_by}]}' "$f"; done | jq -sc .)
  jq -n --arg proof1 "$proof1" --arg clean "$clean" --arg shared "$shared" --arg stopped "$stopped" --arg flow "$flow" --argjson recorded "$rec_ops" \
    --argjson external "$(external_rows | jq -sc .)" \
    --argjson classes "$(if [ -n "$flow" ]; then jq -c '.classes // null' "$flow"; else echo null; fi)" \
    --arg flowFailed "$(cat "$work/fixtures/workflow.failed" 2>/dev/null || true)" \
    --arg flowWhy "$(if [ -z "$workflow" ]; then echo 'the run was not given --workflow'; else echo 'no selected case needed the workflow producer (preserve or stopped-claim)'; fi)" \
    --arg stoppedFailed "$(cat "$work/fixtures/stopped.failed" 2>/dev/null || true)" \
    --arg proof1Failed "$(cat "$work/fixtures/proof-1.failed" 2>/dev/null || true)" \
    --arg cleanFailed "$(cat "$work/fixtures/clean.failed" 2>/dev/null || true)" \
    --arg censusRan "$([ -d "$work/cases/census" ] && echo yes || true)" '
    def produced($manifest; $fixture; $failed; $why):
      if $manifest != "" then {status: "observed", fixture: $fixture, manifest: $manifest}
      elif $failed != "" then {status: "UNKNOWN", reason: "producer \($fixture) failed: \($failed)"}
      else {status: "UNKNOWN", reason: $why} end;
    def none($why): {status: "UNKNOWN", reason: "no producer in this driver: \($why)"};
    def none_at($why; $at): none($why) + {blockedBy: $at};
    def recorded_with($by): [$recorded[] | select(.status == "verified" and any(.suspended[]; .suspended_by == $by)) | {name, manifest}];
    def class_row($c):
      ($classes // {})[$c] as $r |
      if $flow == "" then produced($flow; "workflow"; $flowFailed; $flowWhy)
      elif $r == null then {status: "UNKNOWN", reason: "the workflow manifest holds no readback of this class"}
      elif $r.observed then {status: "observed", fixture: "workflow", manifest: $flow, issue: $r.issue,
        readback: {after: ($r.after | {class, commit, command, rows, issues}), before: ($r.before | {rows, issues})}}
      elif $r.after.produced == false then {status: "UNKNOWN", reason: "its steps on \($r.issue) failed: \($r.after.why)"}
      elif $r.after.read != true then {status: "UNKNOWN", reason: "the candidate condition was not read: \($r.after.why // "the precheck ran no suspension check (\($r.after.suspensionCheck))")"}
      elif $r.after.namesIssue != true then {status: "UNKNOWN", reason: "the candidate condition did not name \($r.issue) (rows \($r.after.rows), issues \($r.after.issues))"}
      elif ($r.before == null or $r.before.read != true) then {status: "UNKNOWN", reason: "the readback before the class formed was not read, so it is not shown able to fail"}
      else {status: "UNKNOWN", reason: "the readback named \($r.issue) before the class formed, so it does not tell the class"} end;
    [
     ({row: "PROOF-1 operator suspension, no saved work (its claim holds only the spawn prompt)"} + produced($proof1; "proof-1"; $proof1Failed; "no selected case needed the proof-1 producer") + {recorded: recorded_with("operator")}),
     ({row: "PROOF-1 controller suspension, no saved work (its claim holds only the spawn prompt)"} + produced($proof1; "proof-1"; $proof1Failed; "no selected case needed the proof-1 producer") + {recorded: recorded_with("controller")}),
     ({row: "PROOF-1 old claims stop with its mark"} + produced($stopped; "stopped"; $stoppedFailed; "no selected case needed the stopped producer")),
     ({row: "workflow store, issue PROOF-1: an operator suspension of the owner of an open step (workflow boot restart)"} + produced($flow; "workflow"; $flowFailed; $flowWhy)),
     ({row: "workflow store, issue PROOF-2: an old claims stop of the owner of an open step (workflow boot restart)"} + produced($flow; "workflow"; $flowFailed; $flowWhy)),
     ({row: "claim.suspended.kept_phase_task, a kept phase task (workflow store, issue PROOF-3): a phase task given to an implementer that had not taken it, kept by the old operator suspension"} + class_row("kept_phase_task")),
     ({row: "claim.retired.start_outlived, a start that outlived its stop (workflow store, issue PROOF-4): a supervise start queued before the old claims stop, still queued after it"} + class_row("start_outlived")),
     ({row: "claims.state launch_uncertain (design line 190)"} + none("the predecessor writes launch_uncertain only at boot, for a claim whose launch the daemon before it did not finish (6ca8f1c4 packages/daemon/internal/daemon/supervisor.go:279-283), and the same boot moves it back to queued once no pane holds it (packages/daemon/internal/supervise/machine.go:1094-1100); keeping it until a dump needs a barrier on that one write between the two, which this driver does not drive")),
     ({row: "PROOF-2 pause"} + none_at("the predecessor refuses a pause under the tmux runtime this rig runs: with no Kubernetes runtime its pause reads unavailable and the pause route answers 409 PAUSE_UNAVAILABLE (\"a pause stops and wakes roles through the idle release, which runs only under runtime: kubernetes\"), and with no workflow it answers 409 PAUSE_UNAVAILABLE as well";
       "6ca8f1c4:packages/daemon/internal/pause/pause.go:43-46,57-62; 6ca8f1c4:packages/daemon/internal/api/pause.go:174-178,229-232")),
     ({row: "PROOF-3 release"} + none_at("the predecessor answers a project release with no pod runtime 409 PROJECT_RELEASE_NO_POD (\"the tmux runtime runs no pod; a project release moves Kubernetes pods\"), and this rig runs the tmux runtime; the idle release runs only under runtime: kubernetes";
       "6ca8f1c4:packages/daemon/internal/daemon/projectrelease.go:236-238; 6ca8f1c4:packages/daemon/internal/api/project_release.go:21,193-194; 6ca8f1c4:packages/daemon/internal/pause/pause.go:57-62")),
     ({row: "PROOF-7 plugin drift"} + none_at("live turns across the roll need the real plugins at contracts 396 and 411 and a model fixture; the only worker this rig runs is the stand-in, which does at boot what the plugin client does (register and declare ready) and answers a prompt with one turn (agent_start, agent_end), so it carries no plugin and no live turn runs across the roll";
       "6ca8f1c4:packages/daemon/internal/runtime/tmux/testdata/omp-standin.go:1-8")),
     ({row: "PROOF-8 legacy wait"} + none_at("the slice 1 store-precheck fixtures record the release legion-v26.111.1 (dd5508d2) and a verified recipe for one legacy-wait refusal shape: a running retro whose task does not merge (merges false, beside false), which the migration 20261218200127 of the predecessor refuses at issue LEGION-208 task y; this driver runs no such recipe, and no producer makes the other refusal shape (a retro beside the merge) or the shapes the migration converts, so full legacy-wait coverage stays unknown";
       "fb3f6c4e:scripts/e2e/store-precheck-fixture.sh:36-39; fb3f6c4e:scripts/e2e/store-precheck-fixtures/legacy-wait.go.in:43-129; 6ca8f1c4:packages/daemon/internal/store/migrations/20261218200127_legacy_agent_waits.up.sql:129-162")),
     ({row: "a start written after legion claims stop by a route other than a retry (stopped-claim newer-start-runs-once)"} + none_at("every route of the predecessor that starts the stopped claim after the stop is a retry: legion claims retry, agents/retry of the controller and its fresh session go through retryStart, which on an issue the store does not record, as in the stopped store with no workflow, hands the retry straight to the machine of the claim and writes no start row; on a held issue the retry of the operator applies the same retry decision that phase/retry of the architect applies; a todo of a person on a held root retries its phase; a spawn, a resume, a rule resume and a deliver do nothing to a retired claim; so newer-start-runs-once is driven by legion claims retry only";
       "6ca8f1c4:packages/daemon/internal/api/claimstart.go:36,49,77-78,84-87,122-123,141-142,227-229; 6ca8f1c4:packages/daemon/internal/api/operator.go:280; 6ca8f1c4:packages/daemon/internal/api/agentactions.go:91-104; 6ca8f1c4:packages/daemon/internal/api/freshsession.go:140; 6ca8f1c4:packages/daemon/internal/api/architect.go:1308-1317; 6ca8f1c4:packages/daemon/internal/workflow/engine_retry.go:62-74,132-146,172-174; 6ca8f1c4:packages/daemon/internal/workflow/engine_dispatch.go:138-140; 6ca8f1c4:packages/daemon/internal/supervise/table.go:897,934,942,989")),
     ({row: "a retirement with no mark (ordinary eligibility: a later start runs)"} + none_at("the predecessor retires a worker with mark 0 only when its process ends while its issue waits on open Dispatch children and it works none of the running steps of the issue; a children wait begins when a step ends while a child issue is open, and no producer of this driver makes a Dispatch child issue (the workflow producers create top-level issues only)";
       "6ca8f1c4:packages/daemon/internal/supervise/machine.go:2742-2769; 6ca8f1c4:packages/daemon/internal/store/claims.go:457,636; 6ca8f1c4:packages/daemon/internal/daemon/workflow.go:405-423; 6ca8f1c4:packages/daemon/internal/core/workflow/tree.go:139-153; scripts/e2e/lib/v36-workflow.sh:419-428")),
     ({row: "PROOF-11 second writer"} + produced($shared; "shared"; ""; (if $censusRan == "yes" then "the census case did not reach the shared producer" else "the shared producer runs in the census case, which this run did not select" end))),
     ({row: "clean store (normal-start)"} + produced($clean; "clean"; $cleanFailed; "no selected case needed the clean producer"))
    ] + $external | {rows: ., recordedFixtures: $recorded}' >"$evidence/producers.json"
}

external_rows() {
  local name why
  for name in $(workflow_producers); do
    if [ -f "$work/fixtures/$name.ok" ]; then
      jq -c --arg m "$evidence/fixtures/$name.manifest.json" --arg f "$name" '(.rows // [])[] + {fixture: $f, manifest: $m}' "$evidence/fixtures/$name.manifest.json"
      continue
    fi
    if [ -f "$work/fixtures/$name.failed" ]; then
      why="producer $name failed: $(cat "$work/fixtures/$name.failed")"
    elif [ -z "$workflow" ]; then
      why="the run was not given --workflow, so producer $name did not run"
    else
      why="producer $name did not run in this run"
    fi
    workflow_rows_of "$name" | jq -Rc --arg why "$why" --arg f "$name" 'select(. != "") | {row: ., status: "UNKNOWN", reason: $why, fixture: $f}'
  done
  workflow_unknown_rows | jq -c '.[]'
}

write_summary() {
  jq -n --arg started "$run_started" --arg ended "$(now)" --argjson argv "$(printf '%s\n' "${argv[@]}" | jq -Rsc 'split("\n") | .[:-1]')" \
    --rawfile verdicts "$work/verdicts" --argjson left "$1" --arg sweep "$2" --argjson exit "$4" \
    --argjson sweepStatus "$3" --arg interrupted "$interrupted" --arg interruptedCase "$interrupted_case" \
    --arg expects "$repair_expects" \
    --arg work "$(if [ -n "$keep" ]; then echo "$work"; fi)" --arg old "$old_commit" --arg repair "$repair_commit" '
    {started: $started, ended: $ended, command: $argv,
     environment: ($ENV | with_entries(select(.key | startswith("V36_FORWARD_REPAIR_")))), oldCommit: $old, repairCommit: $repair,
     repairExpects: $expects,
     interrupted: (if $interrupted == "" then null else {signal: "SIG\($interrupted)", caseInFlight: (if $interruptedCase == "" then null else $interruptedCase end)} end),
     cases: ($verdicts | split("\n") | map(select(. != "") | capture("^(?<verdict>[A-Z]+) (?<case>[^:]+): (?<reason>.*)$"))),
     processesLeftAfterTeardown: $left, sweep: {status: $sweepStatus, said: $sweep}, exit: $exit,
     keptWorkDirectory: (if $work == "" then null else $work end)}' >"$evidence/summary.json.next" &&
    mv -f "$evidence/summary.json.next" "$evidence/summary.json"
}

stop_procs_at_once() {
  local pid start name tmuxdir sock
  while read -r pid start name tmuxdir; do
    [ -n "$pid" ] && [ "$start" != gone ] && [ "$(proc_start "$pid")" = "$start" ] && kill -TERM "$pid" 2>/dev/null
    [ "$tmuxdir" = - ] && continue
    for sock in "$tmuxdir"/tmux-*/*; do [ ! -S "$sock" ] || tmux -S "$sock" kill-server 2>/dev/null; done
  done <"$work/procs"
  sleep 1
  while read -r pid start name tmuxdir; do
    [ -n "$pid" ] && [ "$start" != gone ] && [ "$(proc_start "$pid")" = "$start" ] && kill -KILL "$pid" 2>/dev/null
  done <"$work/procs"
}

teardown() {
  local pid start name tmuxdir line left swept_status=0 walk_status=0 code
  set +e
  if [ -n "$interrupted" ]; then
    note "teardown after SIG$interrupted: every service gets SIGTERM, then SIGKILL 1 s later"
    stop_procs_at_once
    pg_stop 5
  else
    while read -r pid start name tmuxdir; do
      [ -n "$pid" ] && [ "$start" != gone ] || continue
      if [ "$(proc_start "$pid")" = "$start" ]; then
        note "teardown: stopping $name (pid $pid)"
        kill -TERM "$pid" 2>/dev/null
        for _ in $(seq 1 50); do [ "$(proc_start "$pid")" = "$start" ] || break; sleep 0.2; done
        [ "$(proc_start "$pid")" != "$start" ] || kill -KILL "$pid" 2>/dev/null
      fi
      [ "$tmuxdir" = - ] || stop_tmux "$tmuxdir"
    done <"$work/procs"
    pg_stop
  fi
  stop_marked_processes "$work" >"$work/sweep.txt" 2>&1 || swept_status=$?
  left=$(marked_processes "$work" 2>"$work/left.err") || walk_status=$?
  if [ "$walk_status" != 0 ]; then
    left_json=$(jq -cn --arg e "$(cat "$work/left.err")" --argjson s "$walk_status" '{count: null, unknown: "the walk of this run'"'"'s marked processes failed with \($s): \($e)"}')
  else
    left_json=$(printf '%s\n' "$left" | jq -Rsc 'split("\n") | map(select(. != "")) | {count: length, processes: .}')
  fi
  binaries=$(for f in "$work"/bin/*.json; do [ -f "$f" ] && cat "$f"; done | jq -sc .)
  printf '%s\n' "$binaries" | jq . >"$evidence/binaries.json"
  [ -f "$evidence/contracts.json" ] || jq -n '[]' >"$evidence/contracts.json"
  write_producers
  for f in "$work"/recorded/[0-9]*.json; do [ -f "$f" ] && cat "$f"; done | jq -s . >"$evidence/fixtures/recorded.json"
  code=$final_status
  if [ "$(jq -r '.count' <<<"$left_json")" != 0 ]; then code=1; fi
  write_summary "$left_json" "$(cat "$work/sweep.txt")" "$swept_status" "$code"
  if [ -z "$keep" ]; then
    while read -r line; do [ -z "$line" ] || rm -rf -- "$line"; done <"$work/scratch-dirs"
    cd /
    rm -rf -- "$work"
  fi
  note "evidence: $evidence"
  exit "$code"
}

main() {
  local tool name status needs_pg=''
  argv=("$0" "$@")
  parse_args "$@"
  setup_run
  old_commit=$(resolve "$old_ref" || true)
  repair_commit=$(resolve "$repair_ref" || true)
  trap teardown EXIT
  trap 'on_signal TERM' TERM
  trap 'on_signal INT' INT
  for tool in git go jq curl tmux python3 sha256sum tar find awk; do
    command -v "$tool" >/dev/null || setup_failure+="$tool is not on PATH; "
  done
  [ -n "$old_commit" ] || setup_failure+="--old-commit $old_ref does not resolve in $root; name it by its whole 40-hex commit id; "
  [ -n "$repair_commit" ] || setup_failure+="--repair-commit $repair_ref does not resolve in $root; name it by its whole 40-hex commit id; "
  if [ -n "$old_commit" ] && [ -n "$(git -C "$root" ls-tree --name-only "$old_commit" packages/daemon/cmd/legiond)" ]; then
    printf 'REFUSED --old-commit %s: its tree holds packages/daemon/cmd/legiond, so it is no one-executable predecessor\n' "$old_commit"
    setup_failure+="--old-commit $old_commit was refused: its tree holds packages/daemon/cmd/legiond; "
  fi
  for name in "${selected[@]}"; do [ "$name" = contracts ] || needs_pg=1; done
  if [ -z "$setup_failure" ] && [ -n "$needs_pg" ]; then
    set +e
    (
      set -e
      rig_failure_file=$work/pg-failure
      pg_start
    )
    status=$?
    set -e
    if [ "$status" != 0 ]; then
      setup_failure="the private PostgreSQL did not start: $(cat "$work/pg-failure" 2>/dev/null || echo "status $status")"
    else
      read -r pg_sock pg_port pg_pid _ <"$work/pg/addr"
    fi
  fi
  for name in "${selected[@]}"; do run_case "$name"; done
  if [ -n "$workflow" ] && [ -z "$setup_failure" ] && [ -n "$needs_pg" ]; then
    set +e
    set -m
    (
      trap 'exit 143' TERM INT
      for name in $(workflow_producers); do external_produce "$name" || note "producer $name: $(cat "$work/fixtures/$name.failed")"; done
    ) &
    case_pid=$!
    set +m
    wait "$case_pid"
    case_pid=''
    set -e
  fi
  final_status=1
  if [ "$(grep -c '^PASS ' "$work/verdicts" || true)" = "${#selected[@]}" ] && [ "$(wc -l <"$work/verdicts")" = "${#selected[@]}" ]; then
    final_status=0
  fi
  exit "$final_status"
}

old_commit='' repair_commit='' setup_failure=''
[ "${BASH_SOURCE[0]}" != "$0" ] || main "$@"
