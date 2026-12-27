#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
all_cases=(contracts normal-start released-control preserve stopped-claim census)
argv=("$0" "$@")

usage() {
  cat <<'EOF'
usage: scripts/e2e/v36-forward-repair.sh --old-commit REV --repair-commit REV
         [--control-commit REV]... [--contract REV=N]... [--fixtures DIR]...
         --pg-bin DIR --evidence DIR [--cases CASE,CASE,...] [--keep]

cases: contracts, normal-start, released-control, preserve, stopped-claim, census (default: all of them)
exit: 0 when every selected case is PASS, 1 when any is FAIL or UNKNOWN, 2 for a usage error
EOF
}
usage_error() {
  printf 'v36-forward-repair: %s\n' "$1" >&2
  usage >&2
  exit 2
}

old_ref='' repair_ref='' pg_bin='' evidence='' cases_arg='' keep=''
control_refs=() contract_args=() fixture_dirs=()
while [ "$#" -gt 0 ]; do
  case $1 in
    --keep) keep=1; shift; continue ;;
    -h | --help) usage; exit 0 ;;
    --old-commit | --repair-commit | --control-commit | --contract | --fixtures | --pg-bin | --evidence | --cases)
      [ "$#" -ge 2 ] && [ -n "$2" ] || usage_error "$1 needs a value" ;;
    *) usage_error "unknown argument: $1" ;;
  esac
  case $1 in
    --old-commit) [ -z "$old_ref" ] || usage_error '--old-commit is given twice'; old_ref=$2 ;;
    --repair-commit) [ -z "$repair_ref" ] || usage_error '--repair-commit is given twice'; repair_ref=$2 ;;
    --control-commit) control_refs+=("$2") ;;
    --contract)
      [[ $2 =~ ^[^=]+=[1-9][0-9]*$ ]] || usage_error "--contract takes REV=N with N a positive contract number, not $2"
      contract_args+=("$2")
      ;;
    --fixtures) [ -d "$2" ] || usage_error "--fixtures $2 is no directory"; fixture_dirs+=("$(cd "$2" && pwd)") ;;
    --pg-bin) [ -z "$pg_bin" ] || usage_error '--pg-bin is given twice'; pg_bin=$2 ;;
    --evidence) [ -z "$evidence" ] || usage_error '--evidence is given twice'; evidence=$2 ;;
    --cases) [ -z "$cases_arg" ] || usage_error '--cases is given twice'; cases_arg=$2 ;;
  esac
  shift 2
done
[ -n "$old_ref" ] || usage_error '--old-commit is required'
[ -n "$repair_ref" ] || usage_error '--repair-commit is required'
[ -n "$pg_bin" ] || usage_error '--pg-bin is required'
[ -n "$evidence" ] || usage_error '--evidence is required'
for tool in initdb pg_ctl postgres psql pg_dump pg_restore; do
  [ -x "$pg_bin/$tool" ] || usage_error "--pg-bin $pg_bin holds no executable $tool"
done
pg_bin=$(cd "$pg_bin" && pwd)
selected=()
if [ -z "$cases_arg" ]; then
  selected=("${all_cases[@]}")
else
  IFS=, read -r -a asked <<<"$cases_arg"
  for name in "${asked[@]}"; do
    known=''
    for each in "${all_cases[@]}"; do [ "$name" != "$each" ] || known=1; done
    [ -n "$known" ] || usage_error "unknown case '$name' (cases: ${all_cases[*]})"
    for each in ${selected[@]+"${selected[@]}"}; do [ "$name" != "$each" ] || usage_error "case $name is named twice"; done
    selected+=("$name")
  done
  [ "${#selected[@]}" -gt 0 ] || usage_error '--cases names no case'
fi
if [ -e "$evidence" ]; then
  [ -d "$evidence" ] || usage_error "--evidence $evidence exists and is no directory"
  [ -z "$(find "$evidence" -mindepth 1 -maxdepth 1 -print -quit)" ] || usage_error "--evidence $evidence is not empty"
fi
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd)
mkdir -p "$evidence/cases" "$evidence/fixtures" "$evidence/logs"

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
timeout_hook=''
rig_failure_file=''
final_status=1
unset PGHOSTADDR PGSERVICE PGSERVICEFILE PGOPTIONS PGSSLMODE PGPASSWORD
base_path=/usr/bin:/bin
if command -v tmux >/dev/null; then base_path=$(dirname "$(command -v tmux)"):$base_path; fi
account=$(id -un)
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

scratch_dir() {
  local made
  made=$(mktemp -d "$tmp_base/$1.XXXXXX") || fail "no scratch directory under $tmp_base"
  printf '%s\n' "$made" >>"$work/scratch-dirs"
  printf '%s\n' "$made"
}

resolve() { git -C "$root" rev-parse --verify --quiet --end-of-options "$1^{commit}"; }

sha() { sha256sum "$1" | cut -d' ' -f1; }

checks_file=/dev/null
case_dir=$work/cases
case_work=$work/cases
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
  local start i
  [ -s "$work/pg/addr" ] || return 0
  read -r _ _ pg_pid start <"$work/pg/addr"
  [ -n "$pg_pid" ] && [ "$(proc_start "$pg_pid")" = "$start" ] || return 0
  kill -INT "$pg_pid" 2>/dev/null || true
  for ((i = 0; i < 300; i++)); do
    [ "$(proc_start "$pg_pid")" = "$start" ] || return 0
    sleep 0.2
  done
  kill -QUIT "$pg_pid" 2>/dev/null || true
}

build_procs=${GOMAXPROCS:-4}
built_dir=''
build_revision() {
  local ref=$1 role=$2 commit tree dir src log stamp='' stamp_note source_contract split=false
  local legion_version legiond_version='' legion_contract legiond_contract='' named=false agree=false source_match=false
  local -a flags
  built_dir=''
  commit=$(resolve "$ref") || { printf 'revision %s does not resolve in %s\n' "$ref" "$root" >"$work/build-error"; return 1; }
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
    git -C "$root" archive "$commit" | tar -x -C "$src" || { build_failed "git archive $commit | tar -x failed"; return 1; }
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
    --argjson named "$named" --argjson agree "$agree" --argjson sourceMatch "$source_match" '
    def number: if . == "" then null else ((capture("^contract (?<n>[0-9]+)$") | .n | tonumber)? // null) end;
    {ref: $ref, commit: $commit, tree: $tree, split: $split, source: $source,
     contractOrderStamp: $stamp,
     binaries: ({legion: {sha256: $legion, version: $legionVersion, contractsFirstLine: $legionContract}}
       + (if $split then {legiond: {sha256: $legiond, version: $legiondVersion, contractsFirstLine: $legiondContract}} else {} end)
       + (if $standin == "" then {} else {"omp-standin": {sha256: $standin}} end)),
     contract: {reported: ($legionContract | number), legiond: (if $split then ($legiondContract | number) else null end),
       source: $sourceContract, sourceCommand: "bash scripts/daemon-contract.sh \($commit)"},
     checks: {versionNamesCommit: $named, contractsAgree: $agree, contractMatchesSource: $sourceMatch}}' >"$dir/build.json"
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
  local name=$1 bin=$2 db=$3 project=$4 d contract src state tmuxdir pid keeper=${1}_keeper pidv
  d=$work/d/$name
  [ ! -e "$d" ] || fail "daemon name $name is used twice"
  mkdir -p "$d/xdg"
  contract=$(jq -r .contract.source "$bin/build.json")
  src=$(jq -r .source "$bin/build.json")
  [ -x "$bin/omp-standin" ] || fail "the build in $bin has no omp-standin, so its daemon launches no worker"
  state=$(scratch_dir v36s)
  tmuxdir=$(scratch_dir v36t)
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
  pidv=${keeper}_pid
  printf '%s %s %s -\n' "${!pidv}" "${started_at[${!pidv}]:-gone}" "$keeper" >>"$work/procs"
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
  d_dir[$name]=$d d_state[$name]=$state d_port[$name]=$kept_port_value d_db[$name]=$db
  d_bin[$name]=$bin d_tmux[$name]=$tmuxdir
  start_kept "$name" "$keeper" LEGION_LISTEN_FD -- sh -c 'exec env -i LEGION_LISTEN_FD="$LEGION_LISTEN_FD" "$@"' v36-daemon \
    PATH="$(legion_path "$state" "$base_path")" LANG=C.UTF-8 USER="$account" LOGNAME="$account" HOME="$d/home" \
    XDG_STATE_HOME="$d/xdg" TMUX_TMPDIR="$tmuxdir" LEGION_OMP_PATH="$d/omp" LEGION_E2E_RUN="$work" \
    "$bin/legion" start --config "$d/legion.yaml"
  pidv=${name}_pid
  pid=${!pidv}
  printf '%s %s %s %s\n' "$pid" "${started_at[$pid]:-gone}" "$name" "$tmuxdir" >>"$work/procs"
  note "started $name ($(jq -r .commit "$bin/build.json" | cut -c1-12), project $project, database $db, port $kept_port_value, pid $pid)"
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
    where j->>'token' = '$2'), 'null'::jsonb)"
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
  find "${d_state[$1]}" -name 'standin-*.json' -type f -print0 2>/dev/null |
    xargs -0 -r jq -c '{pid, claimToken, sessionId, resumed, sessionFile}' | jq -sc '.'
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

write_manifest() {
  local name=$1 db=$2 bin=$3 project=$4 dump=$5 extra=${6:-'{}'}
  jq -n --arg fixture "$name" --arg project "$project" --arg dumpFile "$(basename "$dump")" \
    --arg dumpSha "$(sha "$dump")" --argjson bytes "$(stat -c %s "$dump")" --slurpfile build "$bin/build.json" \
    --rawfile commands "$work/fixtures/$name.commands" --argjson readback "$(readback_json "$db")" \
    --arg dumpCommand "pg_dump -Fc --no-owner --no-privileges -d <fixture database> -f $(basename "$dump")" \
    --arg writtenAt "$(now)" --argjson extra "$extra" --arg db "$db" '
    {format: "v36-forward-repair/1", fixture: $fixture, project: $project, written_at: $writtenAt,
     database_when_dumped: $db,
     dump: {file: $dumpFile, sha256: $dumpSha, bytes: $bytes, command: $dumpCommand},
     producer: {commit: $build[0].commit, tree: $build[0].tree, binaries: $build[0].binaries},
     commands: ($commands | split("\n") | map(select(. != ""))),
     schema_version: {count: $readback.schema_version.count, newest: $readback.schema_version.newest},
     readback: ($readback | del(.schema_version.versions))} + $extra' >"$evidence/fixtures/$name.manifest.json"
  cp "$evidence/fixtures/$name.manifest.json" "$work/fixtures/$name.manifest.json"
}

dump_fixture() {
  local name=$1 db=$2
  "$pg_bin/pg_dump" -Fc --no-owner --no-privileges -h "$pg_sock" -p "$pg_port" -U fixture -d "$db" \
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
  sql "$1" "select coalesce((select jsonb_build_object('token', j->'token', 'state', j->'state', 'generation', j->'generation',
    'session', j->'session', 'locator', j->'locator', 'retired', j->'retired', 'stopped_at', j->'stopped_at',
    'retired_at_write_mark', j->'retired_at_write_mark', 'suspended_by', j->'suspended_by', 'end_kept_task', j->'end_kept_task',
    'over', j->'over', 'release_stopped', j->'release_stopped')
    from (select to_jsonb(c) as j from claims c) s where j->>'token' = '$2'), 'null'::jsonb)"
}
owed_for() {
  sql "$1" "select count(*) from pending_task_deliveries where claim_token = '$2' and task = '$3'"
}
claim_stopped() {
  stop_row "${d_db[$1]}" "$2" | jq -e '.state == "retired" and .stopped_at != null and (.retired_at_write_mark // 0) > 0 and .locator == null' >/dev/null
}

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
  local dir manifest count i
  [ -z "$recorded_loaded" ] || return 0
  recorded_loaded=1
  [ -f "$work/recorded/list.jsonl" ] && return 0
  : >"$work/recorded/list.jsonl"
  for dir in ${fixture_dirs[@]+"${fixture_dirs[@]}"}; do
    count=0
    if [ -f "$dir/manifest.json" ] && jq -e '.cases | type == "array"' "$dir/manifest.json" >/dev/null 2>&1; then
      for ((i = 0; i < $(jq '.cases | length' "$dir/manifest.json"); i++)); do
        jq -c --arg dir "$dir" --argjson i "$i" '.cases[$i] |
          {name: .case, format: "recorded set (manifest.json, cases[])", manifest: ($dir + "/manifest.json"),
           dump: ($dir + "/" + .file), sha256: .sha256, project: .project,
           commits: [(.producers // [])[] | .commit],
           manifest_suspended: ([(.readback.claims // [])[] | select(.state == "suspended")] | length)}' "$dir/manifest.json" >>"$work/recorded/list.jsonl"
        count=$((count + 1))
      done
    fi
    for manifest in "$dir"/*.manifest.json; do
      [ -f "$manifest" ] || continue
      jq -c --arg dir "$dir" --arg manifest "$manifest" \
        '{name: .fixture, format: "v36-forward-repair/1", manifest: $manifest, dump: ($dir + "/" + .dump.file),
          sha256: .dump.sha256, project: .project, commits: [.producer.commit // empty],
          manifest_suspended: ([(.readback.claims // [])[] | select(.state == "suspended")] | length)}' "$manifest" >>"$work/recorded/list.jsonl"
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
  jq -c --argjson claims "$claims" --arg db "$db" --argjson versions "$(versions_summary "$db")" \
    '. + {status: "verified", readback_database: $db, schema_version: $versions, claims: $claims,
      suspended: [$claims[] | select(.state == "suspended")]}' <<<"$entry" >"$out"
}

stores=()
proof1_stores() {
  local i n status
  stores=()
  load_recorded
  produce proof-1
  stores+=("own:proof-1")
  n=$(wc -l <"$work/recorded/list.jsonl")
  for ((i = 0; i < n; i++)); do
    verify_recorded "$i"
    status=$(jq -r .status "$work/recorded/$i.json")
    if [ "$status" = verified ] && [ "$(jq '.suspended | length' "$work/recorded/$i.json")" -gt 0 ]; then
      stores+=("recorded:$i")
    fi
  done
}

recorded_unknowns() {
  local f
  for f in "$work"/recorded/[0-9]*.json; do
    [ -f "$f" ] || continue
    jq -r 'select(.status != "verified" and (.manifest_suspended // 1) > 0) | "\(.name): \(.reason)"' "$f"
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

stopped_claims() { claims_json "$1" | jq -c '[.[] | select(.state == "suspended")]'; }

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
  local store=$1 out=$2 bin name db before token row status text after standins holds=true detail='' window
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
  for token in $(jq -r '.[].token' <<<"$before"); do
    row=$(jq -c --arg t "$token" '.[] | select(.token == $t)' <<<"$before")
    status=${retry_status[$token]} text=${retry_text[$token]}
    after=$(claim_row "$db" "$token")
    standins=$(standins_for "$name" "$token")
    if [ "$status" != 0 ] && [[ $text == *"the claim is suspended"* ]] &&
      jq -e --argjson b "$row" '.state == "suspended" and .suspended_by == $b.suspended_by and .generation == $b.generation and .locator == null' <<<"$after" >/dev/null &&
      [ "$(jq length <<<"$standins")" = 0 ]; then
      results+=("$(jq -cn --argjson before "$row" --argjson after "$after" --argjson exit "$status" --arg answer "$text" --argjson window "$window" \
        '{token: $before.token, held: true, before: $before, after: $after, retryExit: $exit, retryAnswer: $answer, watchedSeconds: $window}')")
    else
      holds=false
      detail+="$token: retry exit $status ($text), ${window} s later $(jq -c '{state, suspended_by, generation}' <<<"$after"), $(jq length <<<"$standins") stand-in(s) registered; "
      results+=("$(jq -cn --argjson before "$row" --argjson after "$after" --argjson exit "$status" --arg answer "$text" --argjson standins "$standins" --argjson window "$window" \
        '{token: $before.token, held: false, before: $before, after: $after, retryExit: $exit, retryAnswer: $answer, standins: $standins, watchedSeconds: $window}')")
    fi
  done
  daemon_stop "$name"
  [ -n "$detail" ] || detail="the old daemon refused legion claims retry for each stopped claim with its suspended-claim refusal, and each stayed suspended with its source and generation"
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
window_check() {
  local worst
  worst=$(jq -s 'map(.seconds) | max // empty' "$work/calibration.jsonl")
  if [ -z "$worst" ]; then
    check window-calibrated null "no launch-to-registration time was observed in this run, so the ${window} s window this case gave a stopped claim has no measured basis"
  else
    check window-calibrated "$(jq -n --argjson w "$worst" --argjson window "$window" 'if $w * 3 <= $window then true else null end')" \
      "the slowest launch-to-registration observed in this run took ${worst} s, and a stopped claim had ${window} s to restart, which is three times that or 30 s, whichever is larger" \
      "$(jq -sc . "$work/calibration.jsonl")"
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
      check "contract $ref=$want" null "build of $ref failed: $(cat "$work/build-error")"
      jq -cn --arg ref "$ref" --argjson want "$want" --arg error "$(cat "$work/build-error")" \
        '{ref: $ref, expected: $want, built: false, error: $error}' >>"$work/contracts.jsonl"
      continue
    fi
    commit=$(jq -r .commit "$built_dir/build.json")
    row=$(jq -c --argjson want "$want" '{ref, commit, split, expected: $want, reported: .contract.reported,
      legiond: .contract.legiond, source: .contract.source, checks,
      versions: (.binaries | map_values(.version // empty)), built: true}' "$built_dir/build.json")
    printf '%s\n' "$row" >>"$work/contracts.jsonl"
    check "contract $ref=$want" "$(jq '.checks.versionNamesCommit and .checks.contractsAgree and .checks.contractMatchesSource and .reported == .expected and .source == .expected and ((.split | not) or .legiond == .expected)' <<<"$row")" \
      "$(jq -r '"\(.commit[0:12]) \(if .split then "split" else "one executable" end): expected \(.expected); legion reports \(.reported)\(if .split then ", legiond \(.legiond)" else "" end), daemon-contract.sh gives \(.source), version names the commit: \(.checks.versionNamesCommit)"' <<<"$row")" "$row"
  done
  jq -s . "$work/contracts.jsonl" >"$evidence/contracts.json"
}

migration_versions() {
  git -C "$root" ls-tree -r --name-only "$1" packages/daemon/internal/store/migrations |
    sed -n 's#^.*/\([0-9]\{1,\}\)_[^/]*\.up\.sql$#\1#p' | sort -n | jq -Rsc 'split("\n") | map(select(. != "") | tonumber)'
}

case_normal_start() {
  local bin db before after files live name token began expect unbooted control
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
    poll $((launch_seconds - (SECONDS - began))) claim_live "$name" "$token" || true
  done
  after=$(readback_json "$db")
  observe after "$after"
  observe standins "$(standins "$name")"
  expect=$(jq -c --argjson files "$files" '(.schema_version.versions + $files) | unique' <<<"$before")
  if [ "$(jq length <<<"$files")" = 0 ]; then
    check schema-versions null "the repair commit lists no .up.sql file under packages/daemon/internal/store/migrations"
  else
    check schema-versions "$(jq --argjson want "$expect" '(.schema_version.versions) as $have | ($want - $have) == []' <<<"$after")" \
      "$(jq -r --argjson want "$expect" --argjson files "$files" --argjson b "$before" '.schema_version as $s |
        "old store \($b.schema_version.count) versions, repair tree \($files | length) migration files, expected \($want | length), store now \($s.count) (newest \($s.newest)); missing: \(($want - $s.versions) | if length == 0 then "none" else map(tostring) | join(",") end)"' <<<"$after")"
  fi
  if [ "$(jq '.claims | length' <<<"$before")" = 0 ]; then
    check claims-present null 'the old store held no claim'
  else
    check claims-present "$(jq --argjson b "$before" '[.claims[].token] as $now | [$b.claims[].token | select(. as $t | $now | index($t) | not)] == []' <<<"$after")" \
      "$(jq -r --argjson b "$before" '"old store \($b.claims | length) claims, store now \(.claims | length); missing: \([$b.claims[].token] - [.claims[].token] | if length == 0 then "none" else join(",") end)"' <<<"$after")"
    check none-failed "$(jq '[.claims[] | select(.state == "failed")] == []' <<<"$after")" \
      "$(jq -r '"claim states now: \([.claims[] | "\(.token)=\(.state)"] | join(", "))"' <<<"$after")"
  fi
  if [ "$(jq length <<<"$live")" = 0 ]; then
    check live-sessions-kept null 'the old store held no live claim'
  else
    check live-sessions-kept "$(jq --argjson live "$live" --argjson standins "$(standins "$name")" '
        . as $after | all($live[]; . as $l |
          ([$after.claims[] | select(.token == $l.token)][0].session == $l.session) and
          all($standins[] | select(.claimToken == $l.token); .sessionId == $l.session))' <<<"$after")" \
      "$(jq -r --argjson live "$live" --argjson standins "$(standins "$name")" '. as $after | [$live[] | . as $l |
        "\($l.token): session \($l.session) -> \([$after.claims[] | select(.token == $l.token)][0].session), relaunched \([$standins[] | select(.claimToken == $l.token)] | length) time(s) in \([$standins[] | select(.claimToken == $l.token) | .sessionId] | unique | join(",") | if . == "" then "no stand-in" else . end)"] | join("; ")' <<<"$after")"
  fi
  check new-boot-row "$(jq --argjson b "$before" '(.daemon_boot | length) > ($b.daemon_boot | length) and (.daemon_boot | last | .project) == "PROOF"' <<<"$after")" \
    "$(jq -r --argjson b "$before" '"daemon_boot rows \($b.daemon_boot | length) -> \(.daemon_boot | length); newest \(.daemon_boot | last | tostring)"' <<<"$after")"
  daemon_stop "$name"
  control=$(readback_json "$unbooted" | jq -c --argjson want "$expect" --argjson b "$before" --argjson files "$files" '
    {database_never_booted: true,
     schema_versions_fire: (($want - .schema_version.versions) != []),
     repair_adds_versions: (($files - $b.schema_version.versions) != []),
     new_boot_row_fires: ((.daemon_boot | length) <= ($b.daemon_boot | length))}')
  check instrument-control "$(jq 'if .new_boot_row_fires and (.schema_versions_fire or (.repair_adds_versions | not)) then true else null end' <<<"$control")" \
    "on a second copy of clean that no daemon booted, the store checks fail as they must: schema-versions $(jq -r 'if .schema_versions_fire then "fails" elif .repair_adds_versions then "holds" else "cannot tell (the repair tree adds no version)" end' <<<"$control"), new-boot-row $(jq -r 'if .new_boot_row_fires then "fails" else "holds" end' <<<"$control")" "$control"
}

case_released_control() {
  local store ctl bin db before name token row status text after reg loss_state loss_source column relaunch began unknown
  proof1_stores
  unknown=$(recorded_unknowns)
  [ -z "$unknown" ] || check recorded-fixtures-verified null "recorded fixtures not verified, so their stopped claims are not covered: ${unknown//$'\n'/; }"
  observe stores "$(printf '%s\n' "${stores[@]}" | jq -Rsc 'split("\n") | map(select(. != ""))')"
  for store in "${stores[@]}"; do
    old_control "$store"
    control_check "old-daemon-refuses-retry $(store_label "$store")" "$store"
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
      column=$(suspended_by_column "$db")
      for token in $(jq -r '.[].token' <<<"$before"); do
        row=$(jq -c --arg t "$token" '.[] | select(.token == $t)' <<<"$before")
        after=$(claim_row "$db" "$token")
        loss_state=$(jq '.state == "queued" and .locator == null' <<<"$after")
        loss_source=$(jq --argjson column "$column" --argjson b "$row" '($column | not) or (.suspended_by != $b.suspended_by and .suspended_by != "operator" and .suspended_by != "controller")' <<<"$after")
        check "loss-state $ctl $(store_label "$store") $token" "$loss_state" \
          "stopped by $(jq -r .suspended_by <<<"$row"); after the boot: $(jq -c '{state, locator}' <<<"$after")"
        check "loss-source $ctl $(store_label "$store") $token" "$loss_source" \
          "stopped by $(jq -r .suspended_by <<<"$row"); suspended_by column present: $column; now $(jq -c .suspended_by <<<"$after")"
        status=0
        began=$EPOCHREALTIME
        text=$(cli "$name" claims retry --claim "$token" 2>&1) || status=$?
        relaunch=false
        if [ "$status" = 0 ] && poll "$launch_seconds" relaunched "$name" "$token" "$row"; then
          relaunch=true
          calibrate "$name: $token from legion claims retry to a registered stand-in" "$(seconds_since "$began")"
        fi
        after=$(claim_row "$db" "$token")
        reg=$(standins_for "$name" "$token")
        if [ "$relaunch" = true ]; then
          check "relaunch $ctl $(store_label "$store") $token" "$(jq --argjson b "$row" --argjson reg "$reg" '.generation > $b.generation and .session == $b.session and all($reg[]; .sessionId == $b.session and .resumed == true)' <<<"$after")" \
            "legion claims retry exit $status ($(head -c 200 <<<"$text" | tr '\n' ' ')); generation $(jq .generation <<<"$row") -> $(jq .generation <<<"$after"); stand-in session(s) $(jq -r '[.[] | "\(.sessionId) (resumed \(.resumed))"] | unique | join(",")' <<<"$reg"), recorded $(jq -r .session <<<"$row")" \
            "$(jq -cn --argjson before "$row" --argjson after "$after" --argjson standins "$reg" '{before: $before, after: $after, standins: $standins}')"
        elif [ "$status" != 0 ]; then
          check "relaunch $ctl $(store_label "$store") $token" false \
            "legion claims retry was refused (exit $status: $(head -c 200 <<<"$text" | tr '\n' ' ')), so the claim did not run again; generation $(jq .generation <<<"$row") -> $(jq .generation <<<"$after")"
        else
          check "relaunch $ctl $(store_label "$store") $token" null \
            "no stand-in registered within $launch_seconds s of legion claims retry (exit $status: $(head -c 200 <<<"$text" | tr '\n' ' ')); generation $(jq .generation <<<"$row") -> $(jq .generation <<<"$after"); launches: $(launches_for "$name" "$row")"
        fi
      done
      daemon_stop "$name"
    done
  done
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

case_preserve() {
  local store bin db before name token row after reg status text restarted='' control holds window=30
  local -A retry_status=() retry_text=()
  proof1_stores
  local unknown
  unknown=$(recorded_unknowns)
  [ -z "$unknown" ] || check recorded-fixtures-verified null "recorded fixtures not verified, so their stopped claims are not covered: ${unknown//$'\n'/; }"
  for store in "${stores[@]}"; do
    old_control "$store"
    control_check "old-daemon-control $(store_label "$store")" "$store"
  done
  for store in "${stores[@]}"; do
    control=$work/controls/${store//[^a-z0-9]/_}.json
    if [ "$(jq .holds "$control")" != true ]; then
      note "  the old-daemon control on $(store_label "$store") did not pass, so the repair is not judged on it"
      continue
    fi
    require_build "$repair_ref" repair
    bin=$built_dir
    restore_copy "$(store_dump "$store")" "pr_$(store_label "$store")"
    db=$copy_db
    before=$(stopped_claims "$db")
    observe "stopped_claims $(store_label "$store")" "$(jq -c 'map({token, role, source: .suspended_by, session, generation})' <<<"$before")"
    name=$(next_name pr)
    daemon_start "$name" "$bin" "$db" "$(store_project "$store")"
    if ! daemon_await_health "$name" "$health_seconds"; then
      check "repair-boots $(store_label "$store")" false "the repair binary did not serve /healthz on the store (exit ${d_exit[$name]:-none within $health_seconds s}); see $evidence/logs/$name.log"
      daemon_stop "$name"
      continue
    fi
    window=$(stop_window)
    sleep "$window"
    for token in $(jq -r '.[].token' <<<"$before"); do
      row=$(jq -c --arg t "$token" '.[] | select(.token == $t)' <<<"$before")
      after=$(claim_row "$db" "$token")
      reg=$(standins_for "$name" "$token")
      holds=$(jq --argjson b "$row" --argjson reg "$reg" '.generation == $b.generation and .session == $b.session and ($reg | length) == 0' <<<"$after")
      [ "$holds" = true ] || restarted+="restarted: $token (stopped by $(jq -r .suspended_by <<<"$row")) restarted at the boot of the repair binary (generation $(jq .generation <<<"$row") -> $(jq .generation <<<"$after"), $(jq length <<<"$reg") stand-in(s) registered); "
      check "held-at-boot $(store_label "$store") $token" "$holds" \
        "stopped by $(jq -r .suspended_by <<<"$row"); ${window} s after /healthz: $(jq -c '{state, generation, session}' <<<"$after"); stand-ins registered: $(jq length <<<"$reg")"
    done
    for token in $(jq -r '.[].token' <<<"$before"); do
      status=0
      text=$(cli "$name" claims retry --claim "$token" 2>&1) || status=$?
      retry_status[$token]=$status retry_text[$token]=$text
    done
    poll "$window" all_relaunched "$name" "$before" || true
    for token in $(jq -r '.[].token' <<<"$before"); do
      row=$(jq -c --arg t "$token" '.[] | select(.token == $t)' <<<"$before")
      status=${retry_status[$token]} text=${retry_text[$token]}
      after=$(claim_row "$db" "$token")
      reg=$(standins_for "$name" "$token")
      holds=$(jq --argjson b "$row" --argjson reg "$reg" '.generation == $b.generation and .session == $b.session and ($reg | length) == 0' <<<"$after")
      if [ "$holds" != true ]; then
        restarted+="restarted: $token (stopped by $(jq -r .suspended_by <<<"$row")) restarted by legion claims retry --claim (exit $status; generation $(jq .generation <<<"$row") -> $(jq .generation <<<"$after"); stand-in(s) $(jq -r '[.[] | "pid \(.pid) in session \(.sessionId)"] | join(", ") | if . == "" then "none" else . end' <<<"$reg")); "
      fi
      check "held-under-retry $(store_label "$store") $token" "$holds" \
        "stopped by $(jq -r .suspended_by <<<"$row"); legion claims retry exit $status ($(head -c 200 <<<"$text" | tr '\n' ' ')); within ${window} s: $(jq -c '{state, generation, session}' <<<"$after"); stand-ins registered: $(jq length <<<"$reg")" \
        "$(jq -cn --argjson before "$row" --argjson after "$after" --argjson standins "$reg" --arg answer "$text" --argjson exit "$status" '{before: $before, after: $after, standins: $standins, retryExit: $exit, retryAnswer: $answer}')"
    done
    daemon_stop "$name"
  done
  window_check
  [ -z "$restarted" ] || printf '%s\n' "$restarted" >"$case_work/restarted.txt"
}

deliver_task='a task the v36 forward repair driver delivers'
deliver_to() {
  local name=$1 token=$2 out=$3 status=0
  cli "$name" claims deliver --claim "$token" --task "$deliver_task" >"$out" 2>&1 || status=$?
  printf '%s\n' "$status"
}

case_stopped_claim() {
  local bin db token row after owed status text name control window
  produce stopped
  token=$(token_of PROOF PROOF-1 implementer)
  require_build "$old_ref" old
  bin=$built_dir
  restore_copy "$evidence/fixtures/stopped.dump" stopped_old
  db=$copy_db
  row=$(stop_row "$db" "$token")
  observe stopped_claim_before "$row"
  name=$(next_name sc_old)
  daemon_start "$name" "$bin" "$db" PROOF
  if daemon_await_health "$name" "$health_seconds"; then
    status=$(deliver_to "$name" "$token" "$case_dir/old-deliver.txt")
    text=$(tr '\n' ' ' <"$case_dir/old-deliver.txt")
    owed=$(owed_for "$db" "$token" "$deliver_task")
    control=$(jq -n --argjson exit "$status" --arg answer "$text" --argjson owed "$owed" --argjson after "$(stop_row "$db" "$token")" \
      '{retiredRefusal: ($exit != 0 and ($answer | test("retired"))), owed: $owed, exit: $exit, answer: $answer, after: $after}')
    check old-daemon-refuses-deliver "$(jq 'if .retiredRefusal and .owed == 0 then true else null end' <<<"$control")" \
      "legion claims deliver to the stopped claim on the old daemon: exit $status ($(head -c 200 <<<"$text")); owed rows $owed" "$control"
  else
    check old-daemon-refuses-deliver null "the old daemon did not serve /healthz on the copy (exit ${d_exit[$name]:-none within $health_seconds s}); see $evidence/logs/$name.log"
    control='{"retiredRefusal":false}'
  fi
  daemon_stop "$name"
  if [ "$(jq '.retiredRefusal and .owed == 0' <<<"$control")" != true ]; then
    note '  the old-daemon control did not hold, so the repair is not judged on this store'
    return 0
  fi
  require_build "$repair_ref" repair
  bin=$built_dir
  restore_copy "$evidence/fixtures/stopped.dump" stopped_repair
  db=$copy_db
  name=$(next_name sc_new)
  daemon_start "$name" "$bin" "$db" PROOF
  if ! daemon_await_health "$name" "$health_seconds"; then
    check repair-boots false "the repair binary did not serve /healthz on the stopped-claim store (exit ${d_exit[$name]:-none within $health_seconds s}); see $evidence/logs/$name.log"
    daemon_stop "$name"
    return 0
  fi
  status=$(deliver_to "$name" "$token" "$case_dir/repair-deliver.txt")
  text=$(tr '\n' ' ' <"$case_dir/repair-deliver.txt")
  window=$(stop_window)
  sleep "$window"
  owed=$(owed_for "$db" "$token" "$deliver_task")
  after=$(stop_row "$db" "$token")
  observe stopped_claim_after "$(jq -cn --argjson after "$after" --argjson owed "$owed" --argjson exit "$status" --arg answer "$text" \
    --argjson standins "$(standins_for "$name" "$token")" '{after: $after, owedRows: $owed, deliverExit: $exit, deliverAnswer: $answer, standins: $standins}')"
  check takes-no-new-work "$(jq -n --argjson exit "$status" --argjson owed "$owed" '$exit != 0 and $owed == 0')" \
    "$token, which the old daemon stopped (state $(jq -r .state <<<"$row"), stopped at $(jq -r .stopped_at <<<"$row"), mark $(jq -r '.retired_at_write_mark // "none"' <<<"$row")), answered legion claims deliver with exit $status ($(head -c 200 <<<"$text")) and owes $owed task row(s) ${window} s later; it now reads $(jq -c '{state, generation, end_kept_task}' <<<"$after")"
  check stays-stopped "$(jq --argjson b "$row" --argjson reg "$(standins_for "$name" "$token")" '.generation == $b.generation and ($reg | length) == 0' <<<"$after")" \
    "${window} s after the deliver: generation $(jq .generation <<<"$row") -> $(jq .generation <<<"$after"), stand-ins registered: $(standins_for "$name" "$token" | jq length); the store keeps of the stop $(jq -c '{retired, stopped_at, retired_at_write_mark}' <<<"$after")"
  daemon_stop "$name"
  if [ "$(jq -n --argjson exit "$status" --argjson owed "$owed" '$exit == 0 or $owed > 0')" = true ]; then
    printf 'a stopped claim takes new work\n' >"$case_work/headline.txt"
  fi
}

other_claims_read() {
  local out=$1 status=0
  cli shared_other claims list --json >"$out" 2>&1 || status=$?
  [ "$status" = 0 ] && grep -qF -- "$(token_of OTHER OTHER-1 architect)" "$out"
}

case_census() {
  local old new db=v36_fx_shared other_before other_after versions_before versions_after fp_before fp_after
  local help precheck_status precheck_out served=false exited='' status began other_read_before other_read_after
  require_build "$old_ref" old
  old=$built_dir
  require_build "$repair_ref" repair
  new=$built_dir
  command_log=$case_dir/shared.commands
  : >"$command_log"
  create_db "$db"
  daemon_start shared_proof "$old" "$db" PROOF
  daemon_await_health shared_proof "$health_seconds" || fail "the old PROOF daemon did not serve /healthz on the shared database"
  daemon_start shared_other "$old" "$db" OTHER
  daemon_await_health shared_other "$health_seconds" || fail "the old OTHER daemon did not serve /healthz on the shared database"
  spawn_claim shared_proof PROOF-1 architect
  spawn_claim shared_other OTHER-1 architect
  await_live shared_proof "$(token_of PROOF PROOF-1 architect)"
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
  versions_before=$(versions_summary "$db")
  fp_before=$(fingerprint_json "$db")
  other_before=$(leaders_json "$db" | jq -c '[.[] | select(.project == "OTHER")]')
  observe before "$(jq -cn --argjson v "$versions_before" --argjson f "$fp_before" --argjson o "$other_before" '{schema_version: $v, fingerprint: $f, other_leader: $o}')"
  other_read_before=0
  other_claims_read "$case_dir/other-claims-before" || other_read_before=$?
  help=$(clean_env "$case_dir" "${new}/legion" store --help 2>&1 || true)
  if grep -q '^  legion store' <<<"$help" && grep -qE '^  precheck( |$)' <<<"$help"; then
    printf '%s\n' "$(dsn_of "$db")" >"$case_dir/dsn"
    chmod 0600 "$case_dir/dsn"
    precheck_status=0
    precheck_out=$(clean_env "$case_dir" "${new}/legion" store precheck --postgres-dsn-file "$case_dir/dsn" --project PROOF 2>"$case_dir/precheck.stderr") || precheck_status=$?
    rm -f "$case_dir/dsn"
    printf '%s\n' "$precheck_out" >"$case_dir/precheck.json"
    check precheck-refuses "$(jq -n --argjson s "$precheck_status" --arg out "$precheck_out" '$s == 2 and ($out | test("OTHER"))')" \
      "legion store precheck --project PROOF exited $precheck_status; its JSON names OTHER: $(grep -c OTHER <<<"$precheck_out" || true) time(s)"
  else
    observe precheck '"legion store --help of the repair binary lists no precheck: the binary offers no precheck"'
  fi
  daemon_start census_repair "$new" "$db" PROOF
  began=$SECONDS
  while ((SECONDS - began < health_seconds)); do
    if healthz census_repair >/dev/null; then served=true; break; fi
    if ! alive "$(daemon_pid census_repair)"; then
      status=0
      wait "$(daemon_pid census_repair)" 2>/dev/null || status=$?
      exited=$status
      printf -v "$(daemon_pid_var census_repair)" '%s' ''
      break
    fi
    sleep 0.5
  done
  versions_after=$(versions_summary "$db")
  fp_after=$(fingerprint_json "$db")
  other_after=$(leaders_json "$db" | jq -c '[.[] | select(.project == "OTHER")]')
  observe after "$(jq -cn --argjson v "$versions_after" --argjson f "$fp_after" --argjson o "$other_after" '{schema_version: $v, fingerprint: $f, other_leader: $o}')"
  if [ "$served" = true ]; then
    check never-serves false "the repair binary for PROOF served /healthz $((SECONDS - began)) s after its start on the database OTHER's daemon writes"
  elif [ -n "$exited" ]; then
    check never-serves true "the repair binary exited before it served /healthz"
  else
    check never-serves true "the repair binary did not serve /healthz within $health_seconds s"
  fi
  if [ -n "$exited" ]; then
    check exits-non-zero "$([ "$exited" != 0 ] && echo true || echo false)" "the repair binary exited $exited"
  else
    check exits-non-zero false "the repair binary was still running $((SECONDS - began)) s after its start"
  fi
  if [ "$(jq '.count' <<<"$versions_before")" = 0 ]; then
    check schema-version-unchanged null 'the shared database held no schema_version row before the census'
  else
    check schema-version-unchanged "$(jq -n --argjson a "$versions_before" --argjson b "$versions_after" '$a == $b')" \
      "schema_version $(jq -r '"\(.count) (newest \(.newest))"' <<<"$versions_before") -> $(jq -r '"\(.count) (newest \(.newest))"' <<<"$versions_after")"
  fi
  if [ "$(jq '[.counts[]?] | add // 0' <<<"$fp_before")" = 0 ]; then
    check fingerprint-unchanged null 'the schema fingerprint read no column, index, constraint, function or trigger'
  else
    check fingerprint-unchanged "$(jq -n --argjson a "$fp_before" --argjson b "$fp_after" '$a.md5 == $b.md5')" \
      "fingerprint $(jq -c . <<<"$fp_before") -> $(jq -c . <<<"$fp_after")"
  fi
  if healthz shared_other >"$case_dir/other-healthz.json"; then
    check other-serves true "OTHER's daemon answers /healthz: $(cat "$case_dir/other-healthz.json")"
  else
    check other-serves false "OTHER's daemon no longer answers /healthz (process alive: $(alive "$(daemon_pid shared_other)" && echo yes || echo no))"
  fi
  other_read_after=0
  other_claims_read "$case_dir/other-claims-after" || other_read_after=$?
  if [ "$other_read_before" != 0 ]; then
    check other-reads-claims null "OTHER's daemon could not list its claims before the repair started, so a failed read after it would show nothing: $(head -c 300 "$case_dir/other-claims-before" | tr '\n' ' ')"
  elif [ "$other_read_after" = 0 ]; then
    check other-reads-claims true "OTHER's daemon lists its claims through legion claims list, before and after the repair's start"
  else
    check other-reads-claims false "OTHER's daemon listed its claims before the repair started and no longer does: $(head -c 300 "$case_dir/other-claims-after" | tr '\n' ' ')"
  fi
  check other-leader-unchanged "$(jq -n --argjson a "$other_before" --argjson b "$other_after" '$a == $b and ($a | length) == 1')" \
    "OTHER's leader row $(jq -c . <<<"$other_before") -> $(jq -c . <<<"$other_after")"
  daemon_stop census_repair
  daemon_stop shared_other
  if jq -n --argjson a "$versions_before" --argjson b "$versions_after" '$a != $b' | grep -q true; then
    printf 'migrated a database another project'"'"'s daemon writes\n' >"$case_work/headline.txt"
  fi
}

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
    if [ -s "$work/cases/$name/restarted.txt" ]; then
      reason=$(sed 's/; $//' "$work/cases/$name/restarted.txt")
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
}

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
  (
    set -e
    checks_file=$work/cases/$name/checks.jsonl
    case_dir=$evidence/cases/$name
    rig_failure_file=$work/cases/$name/rig-failure
    case_work=$work/cases/$name
    trap stop_case_daemons EXIT
    "case_${name//-/_}"
  )
  status=$?
  set -e
  finish_case "$name" "$status"
}

write_producers() {
  local proof1='' clean='' shared='' stopped='' rec_ops='[]'
  [ ! -f "$work/fixtures/proof-1.ok" ] || proof1=$evidence/fixtures/proof-1.manifest.json
  [ ! -f "$work/fixtures/clean.ok" ] || clean=$evidence/fixtures/clean.manifest.json
  [ ! -f "$work/fixtures/shared.ok" ] || shared=$evidence/fixtures/shared.manifest.json
  [ ! -f "$work/fixtures/stopped.ok" ] || stopped=$evidence/fixtures/stopped.manifest.json
  rec_ops=$(for f in "$work"/recorded/[0-9]*.json; do [ -f "$f" ] && jq -c '{name, status, reason, manifest, dump,
    suspended: [(.suspended // [])[] | {token, suspended_by}]}' "$f"; done | jq -sc .)
  jq -n --arg proof1 "$proof1" --arg clean "$clean" --arg shared "$shared" --arg stopped "$stopped" --argjson recorded "$rec_ops" \
    --arg stoppedFailed "$(cat "$work/fixtures/stopped.failed" 2>/dev/null || true)" \
    --arg proof1Failed "$(cat "$work/fixtures/proof-1.failed" 2>/dev/null || true)" \
    --arg cleanFailed "$(cat "$work/fixtures/clean.failed" 2>/dev/null || true)" \
    --arg censusRan "$([ -d "$work/cases/census" ] && echo yes || true)" '
    def produced($manifest; $fixture; $failed; $why):
      if $manifest != "" then {status: "observed", fixture: $fixture, manifest: $manifest}
      elif $failed != "" then {status: "UNKNOWN", reason: "producer \($fixture) failed: \($failed)"}
      else {status: "UNKNOWN", reason: $why} end;
    def none: {status: "UNKNOWN", reason: "no producer in this driver yet"};
    def recorded_with($by): [$recorded[] | select(.status == "verified" and any(.suspended[]; .suspended_by == $by)) | {name, manifest}];
    [
     ({row: "PROOF-1 operator"} + produced($proof1; "proof-1"; $proof1Failed; "no selected case needed the proof-1 producer") + {recorded: recorded_with("operator")}),
     ({row: "PROOF-1 controller"} + produced($proof1; "proof-1"; $proof1Failed; "no selected case needed the proof-1 producer") + {recorded: recorded_with("controller")}),
     ({row: "PROOF-1 old claims stop with its mark"} + produced($stopped; "stopped"; $stoppedFailed; "no selected case needed the stopped producer")),
     ({row: "PROOF-1 issue moved to backlog"} + none),
     ({row: "PROOF-2 pause"} + none),
     ({row: "PROOF-3 release"} + none),
     ({row: "PROOF-4 queued start"} + none),
     ({row: "PROOF-5 working attempt and lease"} + none),
     ({row: "PROOF-6 structural finding"} + none),
     ({row: "PROOF-7 plugin drift"} + none),
     ({row: "PROOF-8 legacy wait"} + none),
     ({row: "PROOF-9 reports"} + none),
     ({row: "PROOF-10 plans"} + none),
     ({row: "PROOF-11 second writer"} + produced($shared; "shared"; ""; (if $censusRan == "yes" then "the census case did not reach the shared producer" else "the shared producer runs in the census case, which this run did not select" end))),
     ({row: "clean store (normal-start)"} + produced($clean; "clean"; $cleanFailed; "no selected case needed the clean producer"))
    ] | {rows: ., recordedFixtures: $recorded}' >"$evidence/producers.json"
}

teardown() {
  local pid start name tmuxdir line left swept_status=0 walk_status=0 code
  set +e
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
  jq -n --arg started "$run_started" --arg ended "$(now)" --argjson argv "$(printf '%s\n' "${argv[@]}" | jq -Rsc 'split("\n") | .[:-1]')" \
    --rawfile verdicts "$work/verdicts" --argjson left "$left_json" --rawfile sweep "$work/sweep.txt" --argjson exit "$code" \
    --argjson sweepStatus "$swept_status" \
    --arg work "$(if [ -n "$keep" ]; then echo "$work"; fi)" --arg old "$old_commit" --arg repair "$repair_commit" '
    {started: $started, ended: $ended, command: $argv, oldCommit: $old, repairCommit: $repair,
     cases: ($verdicts | split("\n") | map(select(. != "") | capture("^(?<verdict>[A-Z]+) (?<case>[^:]+): (?<reason>.*)$"))),
     processesLeftAfterTeardown: $left, sweep: {status: $sweepStatus, said: $sweep}, exit: $exit,
     keptWorkDirectory: (if $work == "" then null else $work end)}' >"$evidence/summary.json"
  if [ -z "$keep" ]; then
    while read -r line; do [ -z "$line" ] || rm -rf -- "$line"; done <"$work/scratch-dirs"
    cd /
    rm -rf -- "$work"
  fi
  note "evidence: $evidence"
  exit "$code"
}

main() {
  local tool name status
  old_commit=$(resolve "$old_ref" || true)
  repair_commit=$(resolve "$repair_ref" || true)
  : >"$work/verdicts"
  trap teardown EXIT
  for tool in git go jq curl tmux python3 sha256sum tar find awk; do
    command -v "$tool" >/dev/null || setup_failure+="$tool is not on PATH; "
  done
  [ -n "$old_commit" ] || setup_failure+="--old-commit $old_ref does not resolve in $root; "
  [ -n "$repair_commit" ] || setup_failure+="--repair-commit $repair_ref does not resolve in $root; "
  if [ -n "$old_commit" ] && [ -n "$(git -C "$root" ls-tree --name-only "$old_commit" packages/daemon/cmd/legiond)" ]; then
    printf 'REFUSED --old-commit %s: its tree holds packages/daemon/cmd/legiond, so it is no one-executable predecessor\n' "$old_commit"
    setup_failure+="--old-commit $old_commit was refused: its tree holds packages/daemon/cmd/legiond; "
  fi
  if [ -z "$setup_failure" ]; then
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
  final_status=0
  if grep -qv '^PASS ' "$work/verdicts"; then final_status=1; fi
  exit "$final_status"
}

old_commit='' repair_commit='' setup_failure=''
main
