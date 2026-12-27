#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
e2e=$root/scripts/e2e
usage() {
  echo 'usage: store-precheck.sh --old-commit <rev> (--candidate-tree <dir> | --candidate-bin-dir <dir>) --pg-bin <dir> --evidence <dir> [--release-commit <rev>] [--fixtures <dir>] [--cases <name>,...]' >&2
  exit 2
}
old_commit='' candidate_tree='' candidate_bin_dir='' release_commit='' pg_bin='' evidence_root='' fixtures='' only=''
while [ "$#" -gt 0 ]; do
  [ "$#" -ge 2 ] || usage
  case "$1" in
    --old-commit) old_commit=$2 ;;
    --candidate-tree) candidate_tree=$2 ;;
    --candidate-bin-dir) candidate_bin_dir=$2 ;;
    --release-commit) release_commit=$2 ;;
    --pg-bin) pg_bin=$2 ;;
    --evidence) evidence_root=$2 ;;
    --fixtures) fixtures=$2 ;;
    --cases) only=$2 ;;
    *) usage ;;
  esac
  shift 2
done
[ -n "$old_commit" ] && [ -n "$pg_bin" ] && [ -n "$evidence_root" ] || usage
{ [ -n "$candidate_tree" ] && [ -z "$candidate_bin_dir" ]; } || { [ -z "$candidate_tree" ] && [ -n "$candidate_bin_dir" ]; } || usage
if [ -e "$evidence_root" ] && [ -n "$(ls -A -- "$evidence_root")" ]; then
  echo "store-precheck.sh: the evidence directory $evidence_root is not empty" >&2
  exit 2
fi
for tool in go git tar jq psql pg_restore curl python3 unshare sha256sum od tmux; do
  command -v "$tool" >/dev/null || { echo "store-precheck.sh: $tool is required" >&2; exit 2; }
done
for tool in initdb pg_ctl postgres; do
  [ -x "$pg_bin/$tool" ] || { echo "store-precheck.sh: $pg_bin holds no $tool" >&2; exit 2; }
done
ip_bin=$(PATH="$PATH:/usr/sbin:/sbin" command -v ip) || { echo 'store-precheck.sh: ip (iproute2) is required' >&2; exit 2; }
python_bin=$(command -v python3)
unshare -rn "$ip_bin" link set lo up 2>/dev/null ||
  { echo 'store-precheck.sh: unshare -rn could not make a user and network namespace here' >&2; exit 2; }
mkdir -p "$evidence_root/cases"
evidence_root=$(cd "$evidence_root" && pwd)

work=$(mktemp -d "${TMPDIR:-/tmp}/store-precheck.XXXXXXXX")
export LEGION_E2E_RUN=$work
evidence=$work
timeout_hook=''
declare -A started_at=()
run_marks=()
pg_pid=''
case_name=''
note() { printf '%s\n' "$*"; }
fail() {
  [ -z "$case_name" ] || record_check unknown "$*"
  printf 'FAIL: %s\n' "$*" >&2
  exit 1
}
stop_postgres() {
  local start i
  [ -n "$pg_pid" ] || return 0
  start=${started_at[$pg_pid]:-}
  if [ -n "$start" ] && [ "$(proc_start "$pg_pid")" = "$start" ]; then
    kill -INT "$pg_pid" 2>/dev/null || true
    for ((i = 0; i < 300; i++)); do
      [ "$(proc_start "$pg_pid")" = "$start" ] || break
      sleep 0.2
    done
    [ "$(proc_start "$pg_pid")" != "$start" ] || kill -KILL "$pg_pid" 2>/dev/null || true
  fi
  pg_pid=''
}
cleanup() {
  local status=$?
  trap - EXIT
  set +e
  stop_postgres
  if [ -d "$work/pg/log" ]; then
    mkdir -p "$evidence_root/postgres"
    cp -p -- "$work/pg/log/"* "$evidence_root/postgres/" 2>/dev/null
  fi
  stop_marked_processes "$work" ||
    echo "the run's sweep of its own processes failed (stop_marked_processes exited $?), so a process of the run may still be running" >&2
  rm -rf -- "$work"
  exit "$status"
}
trap cleanup EXIT
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/daemon-rig.sh
. "$e2e/lib/daemon-rig.sh"
for name in $(compgen -e); do
  case $name in PG*) unset "$name" ;; esac
done
first_tmux=$(command -v tmux || true)
mise_bin=$(command -v mise || true)
if [ -n "$first_tmux" ] && {
  [ "$(head -c 2 "$first_tmux")" = "#!" ] || {
    [ -n "$mise_bin" ] && [ "$(readlink -f "$first_tmux")" = "$(readlink -f "$mise_bin")" ]
  }
}; then
  PATH="$(real_bin_path "$work/realbin" tmux):$PATH"
fi

hex8() { od -An -N4 -tx1 /dev/urandom | tr -d ' \n'; }
uri() { jq -rn --arg v "$1" '$v | @uri'; }
sha256() { sha256sum "$1" | cut -d' ' -f1; }
now() { date -u +%Y-%m-%dT%H:%M:%SZ; }

build_tree() {
  local tree=$1 out=$2
  mkdir -p "$out"
  if [ -d "$tree/packages/daemon/cmd/legiond" ]; then
    go -C "$tree/packages/daemon" build -trimpath -o "$out/" ./cmd/legion ./cmd/legiond
  else
    go -C "$tree/packages/daemon" build -trimpath -o "$out/" ./cmd/legion
  fi
}
migration_fingerprint() {
  local dir=$1/packages/daemon/internal/store/migrations hashes name
  local -a names=()
  [ -n "$1" ] && [ -d "$dir" ] || { echo null; return 0; }
  dir=$(cd "$dir" && pwd)
  mapfile -t names < <(find "$dir" -maxdepth 1 -type f -name '*.up.sql' -printf '%f\n' | LC_ALL=C sort)
  [ "${#names[@]}" -gt 0 ] || { echo "migration_fingerprint: $dir holds no *.up.sql file" >&2; return 1; }
  hashes=$(for name in "${names[@]}"; do printf '%s\n' "$dir/$name"; done | git hash-object --no-filters --stdin-paths) || return 1
  [ "$(grep -cxE '[0-9a-f]{40}' <<<"$hashes")" = "${#names[@]}" ] || {
    echo "migration_fingerprint: git hash-object named $(grep -cxE '[0-9a-f]{40}' <<<"$hashes") blob ids for the ${#names[@]} files of $dir" >&2
    return 1
  }
  jq -n --argjson files "${#names[@]}" \
    --arg sha "$(paste -d' ' <(printf '%s\n' "$hashes") <(printf '%s\n' "${names[@]}") | sha256sum | cut -d' ' -f1)" \
    '{files: $files, sha256: $sha}'
}
binary_record() {
  local label=$1 commit=$2 dir=$3 tree_state=$4 tree_dir=$5 legiond='' migrations
  [ ! -f "$dir/legiond" ] || legiond=$(sha256 "$dir/legiond")
  migrations=$(migration_fingerprint "$tree_dir") || fail "the migration fingerprint of ${tree_dir:-no tree} could not be read"
  jq -n --arg label "$label" --arg commit "$commit" --arg legion "$(sha256 "$dir/legion")" --arg legiond "$legiond" \
    --argjson tree "$tree_state" --argjson migrations "$migrations" \
    '{($label): {commit: $commit, legion_sha256: $legion, legiond_sha256: (if $legiond == "" then null else $legiond end), split: ($legiond != ""), tree: $tree, migrations: $migrations}}'
}

note "store precheck rig: building the binaries"
old_sha=$(git -C "$root" rev-parse --verify "$old_commit^{commit}")
old_tree=$work/old
old_bin=$work/old-bin
mkdir -p "$old_tree"
git -C "$root" archive "$old_sha" | tar -x -C "$old_tree"
build_tree "$old_tree" "$old_bin"
old_contract=$(bash "$old_tree/scripts/daemon-contract.sh")
binary_record old "$old_sha" "$old_bin" '{"archive": true}' "$old_tree" >"$work/binaries-old.json"
old_newest=$(find "$old_tree/packages/daemon/internal/store/migrations" -maxdepth 1 -name '*.up.sql' -printf '%f\n' | cut -d_ -f1 | sort -n | tail -n 1)
[[ $old_newest =~ ^[0-9]{14}$ ]] || fail "the old commit's tree names no migration version"

cand_bin=$work/candidate-bin
if [ -n "$candidate_tree" ]; then
  candidate_tree=$(cd "$candidate_tree" && pwd)
  cand_root=$candidate_tree
  cand_sha=$(git -C "$candidate_tree" rev-parse HEAD)
  cand_state=$(jq -n --arg path "$candidate_tree" \
    --argjson tracked "$(git -C "$candidate_tree" status --porcelain --untracked-files=no | wc -l)" \
    --argjson untracked "$(git -C "$candidate_tree" status --porcelain --untracked-files=all | awk '$1 == "??"' | wc -l)" \
    '{checkout: $path, modified_tracked_files: $tracked, untracked_files: $untracked}')
  build_tree "$candidate_tree" "$cand_bin"
  cand_contract=$(bash "$candidate_tree/scripts/daemon-contract.sh")
else
  cand_root=$root
  mkdir -p "$cand_bin"
  cp -L -- "$candidate_bin_dir/legion" "$cand_bin/legion"
  [ ! -f "$candidate_bin_dir/legiond" ] || cp -L -- "$candidate_bin_dir/legiond" "$cand_bin/legiond"
  cand_sha='given binaries'
  cand_state=$(jq -n --arg path "$candidate_bin_dir" '{binaries: $path}')
  read -r field cand_contract <<<"$("$cand_bin/legion" version --contracts)"
  [[ $field == contract && $cand_contract =~ ^[1-9][0-9]*$ ]] || fail 'the candidate legion version --contracts named no contract'
fi
binary_record candidate "$cand_sha" "$cand_bin" "$cand_state" "${candidate_tree:-}" >"$work/binaries-candidate.json"

rel_tree='' rel_bin='' rel_contract=''
if [ -n "$release_commit" ]; then
  rel_sha=$(git -C "$root" rev-parse --verify "$release_commit^{commit}")
  rel_tree=$work/release
  rel_bin=$work/release-bin
  mkdir -p "$rel_tree"
  git -C "$root" archive "$rel_sha" | tar -x -C "$rel_tree"
  build_tree "$rel_tree" "$rel_bin"
  rel_contract=$(bash "$rel_tree/scripts/daemon-contract.sh")
  binary_record release "$rel_sha" "$rel_bin" "$(jq -n --arg name "$release_commit" '{archive: true, name: $name}')" "$rel_tree" >"$work/binaries-release.json"
fi
jq -s 'add' "$work"/binaries-*.json >"$evidence_root/binaries.json"
cp -- "$evidence_root/binaries.json" "$work/binaries.json"

note "store precheck rig: starting a private PostgreSQL cluster"
superuser=$(id -un)
pg_data=$work/pg/data
pg_sock=$work/pg/sock
pg_log=$work/pg/log
pg_json=$pg_log/postgresql.json
mkdir -p "$pg_sock" "$pg_log"
chmod 700 "$pg_sock"
[ "${#pg_sock}" -lt 90 ] || fail "the socket directory $pg_sock is too long for a unix socket path; set TMPDIR to a shorter directory"
locale_name=C.UTF-8
if locale -a 2>/dev/null | grep -qix 'en_US.utf8'; then locale_name=en_US.UTF-8; fi
"$pg_bin/initdb" --pgdata "$pg_data" --username "$superuser" --auth-local=trust --auth-host=reject \
  --encoding=UTF8 --locale-provider=libc --locale="$locale_name" --no-sync >"$work/pg/initdb.log" 2>&1 ||
  fail "initdb failed; see $work/pg/initdb.log"
iam_user="precheck_iam_$(hex8)"
printf 'local all %s trust\nlocal all %s trust\nlocal all all scram-sha-256\n' "$superuser" "$iam_user" >"$pg_data/pg_hba.conf"
cat >>"$pg_data/postgresql.conf" <<EOF
listen_addresses = ''
port = 5432
unix_socket_directories = '$pg_sock'
unix_socket_permissions = 0700
max_connections = 200
shared_buffers = 128MB
shared_preload_libraries = 'pg_textsearch'
pg_textsearch.compress_segments = off
dynamic_shared_memory_type = mmap
huge_pages = off
jit = off
fsync = off
full_page_writes = off
synchronous_commit = off
password_encryption = 'scram-sha-256'
logging_collector = on
log_destination = 'stderr,jsonlog'
log_directory = '$pg_log'
log_filename = 'postgresql'
log_file_mode = 0600
log_rotation_age = 0
log_rotation_size = 0
log_statement = 'all'
log_line_prefix = '%m [%p] %c app=%a '
log_connections = 'all'
log_disconnections = on
EOF
"$pg_bin/pg_ctl" --pgdata "$pg_data" --log "$work/pg/pg_ctl.log" --wait --timeout 120 start >/dev/null ||
  fail "pg_ctl start failed; see $work/pg/pg_ctl.log"
pg_pid=$(head -n 1 "$pg_data/postmaster.pid")
record_start "$pg_pid" || fail "the postmaster $pg_pid exited at once"

psql_super() { psql -X -q -v ON_ERROR_STOP=1 -h "$pg_sock" -p 5432 -U "$superuser" -d "$1"; }
sql() { psql -X -qAt -v ON_ERROR_STOP=1 -h "$pg_sock" -p 5432 -U "$superuser" -d "$1" -c "$2"; }
pg_user="precheck_fixture_$(hex8)"
pg_password="Px:$(hex8)@/%$(hex8)"
wrong_password="Wx:$(hex8)@/%$(hex8)"
fake_host=fixture-host.example
decoy_host=127.0.0.2
psql_super template1 <<'SQL'
create extension if not exists vector;
create extension if not exists pg_textsearch;
SQL
psql_super postgres <<SQL
set log_statement = 'none';
create role "$pg_user" login password '$pg_password';
create role "$iam_user" login;
grant pg_signal_backend, pg_monitor to "$pg_user", "$iam_user";
grant set on parameter session_replication_role to "$pg_user", "$iam_user";
SQL
psql_super template1 <<SQL
grant usage on schema pg_toast to "$pg_user", "$iam_user";
SQL

sentinel() { jq -nc --arg label "$1" --arg value "$2" '{label: $label, value: $value}' >>"$work/sentinels.jsonl"; }
sentinel user "$pg_user"
sentinel iam-user "$iam_user"
sentinel password "$pg_password"
sentinel wrong-password "$wrong_password"
sentinel socket-host "$pg_sock"
sentinel decoy-host "$decoy_host"
sentinel fake-host "$fake_host"

declare -A dsn_files=() db_user=() db_secret=()
login_part() {
  if [ -n "$2" ]; then printf '%s:%s' "$(uri "$1")" "$(uri "$2")"; else uri "$1"; fi
}
daemon_dsn() { printf 'postgres://%s@/%s?host=%s' "$(login_part "${db_user[$1]}" "${db_secret[$1]}")" "$(uri "$1")" "$(uri "$pg_sock")"; }
file_dsn() { printf 'postgres://%s@%s:5432/%s?sslmode=require' "$(login_part "${db_user[$1]}" "$2")" "$decoy_host" "$(uri "$1")"; }
dsn_file() { printf '%s\n' "${dsn_files[$1]}"; }
json_array() { printf '%s\0' "$@" | jq -Rsc 'split("\u0000") | .[:-1]'; }

record_check() {
  jq -nc --arg status "$1" --arg what "$2" --arg detail "${3:-}" \
    '{status: $status, what: $what} + (if $detail == "" then {} else {detail: $detail} end)' >>"$case_work/checks.jsonl"
}
check() {
  local what=$1
  shift
  if "$@" >/dev/null 2>&1; then record_check pass "$what"; else record_check fail "$what"; fi
}
case_note() { jq -nc --arg note "$1" '$note' >>"$case_work/notes.jsonl"; }
step_is() {
  local step=$1 filter=$2
  shift 2
  jq -e "$@" "$filter" "$case_dir/steps/$step/step.json" >/dev/null 2>&1
}
expect_step() {
  local step=$1 what=$2 filter=$3
  shift 3
  check "$step: $what" step_is "$step" "$filter" "$@"
}
readback() {
  local name=$1 database=$2 query=$3 shown=${4:-$3} out
  out=$(sql "$database" "$query")
  jq -nc --arg name "$name" --arg sql "$shown" --arg result "$out" \
    '{name: $name, sql: $sql, result: ($result | try fromjson catch $result)}' >>"$case_work/readbacks.jsonl"
  printf '%s\n' "$out"
}
store_level() {
  sql "$1" "select case when exists (select 1 from schema_version where version > $old_newest) then 'upgrade-recorded'
    when exists (select 1 from schema_version where version = $old_newest) then 'old' else 'older' end"
}
candidate_embedded() {
  find "$cand_root/packages/daemon/internal/store/migrations" -maxdepth 1 -name '*.up.sql' -printf '%f\n' |
    cut -d_ -f1 | sort -un | jq -Rsc 'split("\n") | map(select(. != "") | tonumber)'
}
candidate_lossy() {
  local file=$cand_root/packages/daemon/internal/store/migrations/embed.go
  [ -f "$file" ] || { echo '[]'; return; }
  awk '/^var LossyVersions = \[\]int\{/ { on = 1; next } on && /^\}/ { exit } on' "$file" |
    tr -cs '0-9' '\n' | jq -Rsc 'split("\n") | map(select(. != "") | tonumber)'
}
candidate_converts() {
  local db=$1 recorded standing=''
  if [ -z "$candidate_tree" ]; then
    echo false
    return
  fi
  recorded=$(sql "$db" "$q_versions")
  if [ "$(sql "$db" "select to_regclass('upgrade_cutover') is not null")" = t ]; then
    standing=$(sql "$db" "select coalesce((select state from upgrade_cutover where state <> 'reversed'), '')")
  fi
  jq -n --argjson recorded "$recorded" --argjson embedded "$(candidate_embedded)" --argjson lossy "$(candidate_lossy)" \
    --arg standing "$standing" \
    '($recorded - $embedded | length) == 0 and any($lossy[]; . as $v | $recorded | index($v) == null)
     and $standing != "converted" and $standing != "native"'
}
cold_class_values() {
  cat <<'SQL'
  (10, 'claim.suspended.operator', '259:33 301:52', true),
  (11, 'claim.suspended.controller', '259:33 301:52', true),
  (12, 'claim.suspended.released_idle', '258:178 301:52', false),
  (13, 'claim.suspended.released_by_open_pause', '258:178 301:52', false),
  (14, 'claim.suspended.project_release', '301:49-52 306:31-36', false),
  (15, 'claim.suspended.daemon', '301:52', false),
  (16, 'claim.suspended.exit', '301:52,54', false),
  (17, 'claim.suspended.no_source', '301:52', false),
  (18, 'claim.suspended.kept_phase_task', '301:8-10 305:31-33', true),
  (19, 'claim.suspended.locator', '301:52', false),
  (20, 'claim.suspended.step_suspended', '301:56', false),
  (21, 'claim.retired.stop_marked', '303:23 304:93', true),
  (22, 'claim.retired.start_outlived', '303:24', true),
  (23, 'claim.retired.unmarked', '304:92-93 305:31-33', false),
  (24, 'claim.launch_uncertain', '304:94', false),
  (30, 'pause.open', '302:21-23', false),
  (31, 'pause.owed_stop', '302:21-23', false),
  (32, 'pause.held_wake', '258:192', false),
  (33, 'pause.pod_hold', '258:197', false),
  (34, 'pause.replacement_hold', '258:190', false),
  (40, 'release.idle.uncommitted', '258:155-159,186-187', false),
  (41, 'release.idle.uncommitted.start_added', '258:161-177', false),
  (42, 'release.idle.uncommitted.rows_deleted', '258:155-159', false),
  (43, 'release.idle.committed', '258:186 356:89,96', false),
  (44, 'release.idle.recorded', '356:95-96', false),
  (45, 'release.unowned', '356:89-96', false),
  (46, 'release.queued.teardown', '356:89', false),
  (47, 'release.queued.role_stop', '258:155-159,183', false),
  (48, 'release.queued.workspace_check', '258:155-159 356:90-92', false),
  (49, 'release.resume_mark', '258:160', false),
  (50, 'release.history', '356:95', false),
  (51, 'release.session_snapshot', '356:94', false),
  (52, 'release.give_up', '258:196', false),
  (53, 'release.unowned_operator_hold', '259:38', false),
  (60, 'wake.open', '258:192', false),
  (61, 'wake.backstop_armed', '258:194', false),
  (62, 'wake.backstop_start', '300:18', false),
  (63, 'wake.exit_start', '301:54', false),
  (64, 'stop.queued_suspend', '301:53', false),
  (65, 'wake.listener_report', '258:195', false),
  (70, 'hold.person', '231252:62-70,543-585', true),
  (71, 'hold.daemon', '231252:62-70,543-585', false),
  (72, 'notice.hold_notices', '231252:591', false),
  (80, 'task.branch_prep', '031636:88-92 031758:44-45', false),
  (81, 'task.git_writes', '031636:79-95', false),
  (82, 'task.join_wait', '031636:6', false),
  (90, 'notice.controller_provider_errors', '355:19', false)
SQL
}
cold_classes_sql() {
  cat <<SQL
with
marks as (
  select m.*, exists (select 1 from pod_releases p where p.issue_release_id = m.id) as recorded
  from issue_releases m
),
open_pause_claims as (
  select s.claim from project_pause_stops s join project_pauses p on p.id = s.pause_id where p.ended_at is null
),
found(name, issue) as (
  select case
      when c.suspended_by = 'operator' then 'claim.suspended.operator'
      when c.suspended_by = 'controller' then 'claim.suspended.controller'
      when c.suspended_by = 'released' and c.token in (select claim from open_pause_claims) then 'claim.suspended.released_by_open_pause'
      when c.suspended_by = 'released' then 'claim.suspended.released_idle'
      when c.suspended_by = 'project_release' then 'claim.suspended.project_release'
      when c.suspended_by = 'daemon' then 'claim.suspended.daemon'
      when c.suspended_by = 'exit' then 'claim.suspended.exit'
      else 'claim.suspended.no_source' end, c.issue
    from claims c where c.state = 'suspended'
  union all
  select 'claim.suspended.kept_phase_task', c.issue from claims c join pending_task_deliveries d on d.claim_token = c.token
    where c.state = 'suspended' and d.phase <> '' and c.suspended_by in ('operator', 'controller', 'released', 'project_release')
  union all
  select 'claim.suspended.locator', c.issue from claims c where c.state = 'suspended' and c.locator is not null
  union all
  select 'claim.suspended.step_suspended', c.issue from claims c where c.step_suspended
  union all
  select 'claim.retired.stop_marked', c.issue from claims c where c.state = 'retired' and c.retired_at_write_mark > 0
  union all
  select 'claim.retired.start_outlived', o.issue from outbox o
    join claims c on c.issue = o.issue and c.role = o.payload->>'role'
      and coalesce(o.payload->>'claim', 'legion-' || c.project || '-' || lower(c.issue) || '-' || c.role) = c.token
    where o.kind = 'supervise' and o.payload->>'op' = 'start'
      and c.state = 'retired' and c.retired_at_write_mark > 0 and o.write_mark <= c.retired_at_write_mark
  union all
  select 'claim.retired.unmarked', c.issue from claims c where c.state = 'retired' and c.retired_at_write_mark = 0
  union all
  select 'claim.launch_uncertain', c.issue from claims c where c.state = 'launch_uncertain'
  union all
  select 'pause.open', '' from project_pauses where ended_at is null
  union all
  select 'pause.owed_stop', s.issue from project_pause_stops s join project_pauses p on p.id = s.pause_id
    where p.ended_at is null and (s.ended_at is null or s.launch_owed)
  union all
  select 'pause.held_wake', r.issue from pod_resumes r where r.pause_id is not null and r.closed_at is null
  union all
  select 'pause.pod_hold', h.issue from project_pause_pod_holds h where h.ended_at is null
  union all
  select 'pause.replacement_hold', r.issue from pod_replacements r where r.pause_hold_id is not null
  union all
  select 'release.idle.uncommitted', m.issue from marks m where m.kind <> 'unowned' and not m.committed and not m.recorded
  union all
  select 'release.idle.uncommitted.start_added', c.issue
    from marks m join claims c on c.issue = m.issue and c.token = any(m.suspended) join issues i on i.key = c.issue
    where m.kind <> 'unowned' and not m.committed and not m.recorded
      and c.state = 'suspended' and c.suspended_by = 'released'
      and not exists (select 1 from outbox o where o.issue = c.issue and o.kind = 'supervise'
        and o.payload->>'op' = 'start' and o.payload->>'role' = c.role
        and coalesce(o.payload->>'claim', 'legion-' || c.project || '-' || lower(c.issue) || '-' || c.role) = c.token)
  union all
  select 'release.idle.uncommitted.rows_deleted', o.issue from outbox o join marks m on o.issue = m.issue and o.id between m.first_row and m.last_row
    where (o.kind in ('issue_bundle', 'issue_release') or (o.kind = 'supervise' and o.payload->>'op' = 'release'))
      and m.kind <> 'unowned' and not m.committed and not m.recorded
  union all
  select 'release.idle.committed', m.issue from marks m where m.kind <> 'unowned' and m.committed and not m.recorded
  union all
  select 'release.idle.recorded', m.issue from marks m where m.kind <> 'unowned' and m.recorded
  union all
  select 'release.unowned', m.issue from marks m where m.kind = 'unowned'
  union all
  select 'release.queued.teardown', o.issue from outbox o where o.kind = 'issue_release'
  union all
  select 'release.queued.role_stop', o.issue from outbox o where o.kind = 'supervise' and o.payload->>'op' = 'release'
  union all
  select 'release.queued.workspace_check', o.issue from outbox o where o.kind = 'issue_bundle'
    and not coalesce((o.payload->>'close')::boolean, false) and coalesce(jsonb_array_length(o.payload->'closeRoles'), 0) = 0
  union all
  select 'release.resume_mark', o.issue from outbox o where o.kind = 'supervise' and o.payload ? 'releaseResume'
  union all
  select 'release.history', p.issue from pod_releases p
  union all
  select 'release.session_snapshot', m.issue from issue_release_worker_sessions w join issue_releases m on m.id = w.issue_release_id
  union all
  select 'release.give_up', g.issue from pod_release_give_ups g
  union all
  select 'release.unowned_operator_hold', h.issue from pod_holds h where h.reason = 'unowned_operator_suspended'
  union all
  select 'wake.open', r.issue from pod_resumes r where r.pause_id is null and r.closed_at is null
  union all
  select 'wake.backstop_armed', b.issue from pod_wake_backstops b where not b.fired
  union all
  select 'wake.backstop_start', o.issue from outbox o where o.kind = 'supervise' and o.payload->>'wakeKind' = 'backstop'
  union all
  select 'wake.exit_start', o.issue from outbox o where o.kind = 'supervise' and o.payload ? 'exitWake'
  union all
  select 'stop.queued_suspend', o.issue from outbox o where o.kind = 'supervise' and o.payload->>'op' = 'suspend'
  union all
  select 'wake.listener_report', '' from listener_reports
  union all
  select case when coalesce(i.hold_reason, '') in ('', 'escalated') then 'hold.person' else 'hold.daemon' end, i.key
    from issues i
    where i.issue_state not in ('done', 'verifying') and i.phase not in ('done', 'verifying') and i.status <> 'done'
      and i.phase = 'held' and coalesce(i.hold_reason, '') in ('', 'escalated', 'children', 'plan-sinks')
  union all
  select case when t.hold_reason in ('', 'escalated') then 'hold.person' else 'hold.daemon' end, t.issue
    from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation
    where i.issue_state not in ('done', 'verifying') and i.phase not in ('done', 'verifying') and i.status <> 'done'
      and t.state = 'held' and t.hold_reason in ('', 'escalated', 'children')
  union all
  select 'notice.hold_notices', o.issue from outbox o where o.kind = 'notice' and o.payload->>'kind' in ('resting-root', 'retro-held')
  union all
  select 'task.branch_prep', o.issue from outbox o where o.kind = 'task_branch' and coalesce(o.payload->>'readAttestations', '') <> 'true'
  union all
  select 'task.git_writes', o.issue from outbox o where o.kind in ('issue_branch', 'task_pull_requests_close', 'task_copy_remove')
    or (o.kind in ('notice', 'controller_notice') and o.payload->>'kind' in ('branch-refused', 'task-join-failed', 'base-merged'))
  union all
  select 'task.join_wait', t.issue from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
    where t.state = 'running' and t.step_wait = 'join'
  union all
  select 'notice.controller_provider_errors', o.issue from outbox o
    where o.kind = 'controller_notice' and o.payload->>'kind' = 'provider-errors'
),
classes(ord, name, migration, stops) as (values
$(cold_class_values)
),
counted as (
  select c.ord, c.name, c.migration, c.stops,
    count(f.name) as total,
    count(f.name) filter (where not coalesce(i.status in ('triage', 'icebox', 'backlog', 'done'), false)) as in_workflow,
    count(f.name) filter (where i.status in ('triage', 'icebox', 'backlog', 'done')) as out_of_workflow,
    coalesce(array_agg(distinct f.issue) filter (where f.issue <> ''), '{}') as issues,
    coalesce(array_agg(distinct f.issue) filter (where f.issue <> '' and not coalesce(i.status in ('triage', 'icebox', 'backlog', 'done'), false)), '{}') as issues_in,
    coalesce(array_agg(distinct f.issue) filter (where f.issue <> '' and i.status in ('triage', 'icebox', 'backlog', 'done')), '{}') as issues_out
  from classes c
  left join found f on f.name = c.name
  left join issues i on i.key = f.issue
  group by c.ord, c.name, c.migration, c.stops
)
select json_agg(json_build_object('class', name, 'migration', migration, 'stops', stops, 'rows', total,
  'in_workflow', in_workflow, 'out_of_workflow', out_of_workflow, 'issues', issues, 'issues_in', issues_in, 'issues_out', issues_out) order by ord)
from counted
SQL
}
q_schema_state="select json_build_object('versions', count(*), 'newest', max(version), 'digest', md5(coalesce(string_agg(version::text, ',' order by version), ''))) from schema_version"
q_schema_shape="select json_build_object(
  'relations', (select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public'),
  'columns', (select md5(coalesce(string_agg(format('%s.%s %s %s', c.relname, a.attname, format_type(a.atttypid, a.atttypmod), a.attnotnull), ',' order by c.relname, a.attnum), '')) from pg_attribute a join pg_class c on c.oid = a.attrelid join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public' and a.attnum > 0 and not a.attisdropped),
  'indexes', (select md5(coalesce(string_agg(pg_get_indexdef(i.indexrelid), ',' order by pg_get_indexdef(i.indexrelid)), '')) from pg_index i join pg_class c on c.oid = i.indexrelid join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public'),
  'constraints', (select md5(coalesce(string_agg(r.conname || ' ' || pg_get_constraintdef(r.oid), ',' order by r.conname, pg_get_constraintdef(r.oid)), '')) from pg_constraint r join pg_namespace n on n.oid = r.connamespace where n.nspname = 'public'),
  'functions', (select md5(coalesce(string_agg(p.oid::regprocedure::text || ' ' || md5(coalesce(p.prosrc, '')), ',' order by p.oid::regprocedure::text), '')) from pg_proc p join pg_namespace n on n.oid = p.pronamespace where n.nspname = 'public'),
  'triggers', (select md5(coalesce(string_agg(pg_get_triggerdef(t.oid), ',' order by pg_get_triggerdef(t.oid)), '')) from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public' and not t.tgisinternal))"
q_leaders="select coalesce(json_agg(json_build_object('project', project, 'epoch', epoch, 'boot', boot) order by project), '[]') from leader"
q_boots="select coalesce(json_agg(json_build_object('id', id, 'project', project, 'stopped', stopped_at is not null) order by id), '[]') from daemon_boot"
q_versions="select coalesce(json_agg(version order by version), '[]') from schema_version"

new_database() {
  local var=$1 tag=$2 login=${3:-password} database user=$pg_user secret=$pg_password
  [ "$login" = password ] || { user=$iam_user secret=''; }
  database="precheck_${tag//-/_}_$(hex8)"
  sql postgres "create database \"$database\" owner \"$user\"" >/dev/null
  db_user[$database]=$user
  db_secret[$database]=$secret
  sentinel "database:$case_name:$tag" "$database"
  sentinel "daemon-dsn:$case_name:$tag" "$(daemon_dsn "$database")"
  sentinel "file-dsn:$case_name:$tag" "$(file_dsn "$database" "$secret")"
  mkdir -p "$case_work/dsn"
  dsn_files[$database]=$case_work/dsn/$tag
  (umask 077 && file_dsn "$database" "$secret" >"${dsn_files[$database]}" && printf '\n' >>"${dsn_files[$database]}")
  printf -v "$var" '%s' "$database"
}

scan_target() {
  jq -nc --arg case "$case_name" --arg step "$1" --arg kind "$2" --arg exit "$3" --arg path "$4" \
    '{case: $case, step: $step, kind: $kind, exit: $exit, path: $path}' >>"$work/scan-targets.jsonl"
}
await_disconnections() {
  local offset=$1 pids=$2 i
  [ "$pids" != '[]' ] || return 0
  for ((i = 0; i < 100; i++)); do
    tail -c "+$((offset + 1))" "$pg_json" | jq -Rne --argjson pids "$pids" '
      [inputs | fromjson? | select(type == "object" and ((.message // "") | startswith("disconnection:")) and (.pid as $p | $pids | index($p) != null)) | .pid]
      | unique | length == ($pids | unique | length)' >/dev/null && return 0
    sleep 0.2
  done
  return 1
}
session_of() {
  local offset=$1 pids=$2
  tail -c "+$((offset + 1))" "$pg_json" | jq -Rn --argjson pids "$pids" '
    [inputs | fromjson? | select(type == "object" and (.pid as $p | $pids | index($p) != null))] as $lines
    | [$lines[] | (.message // "") | capture("^(?:statement|execute [^:]*): (?<sql>[\\s\\S]*)$") | .sql] as $sql
    | [$sql[] | select(test("^\\s*(begin|start\\s+transaction)\\b"; "i"))] as $begins
    | {
        backend_pids: $pids,
        statements: $sql,
        begins: $begins,
        begin_count: ($begins | length),
        repeatable_read_read_only: (($begins | length) == 1 and ($begins[0] | test("repeatable\\s+read"; "i") and test("read\\s+only"; "i"))),
        writes: [$sql[] | select(test("^\\s*(insert|update|delete|merge|create|alter|drop|truncate|grant|revoke|copy|comment|vacuum|analyze|reindex|cluster|refresh|security\\s+label|call|do|import|reassign|prepare\\s+transaction|commit\\s+prepared)\\b"; "i") or test("\\b(nextval|setval|pg_advisory_lock|pg_advisory_xact_lock|pg_terminate_backend|pg_cancel_backend|lo_create|lo_import)\\s*\\("; "i"))],
        errors: [$lines[] | select(.error_severity == "ERROR" or .error_severity == "FATAL" or .error_severity == "PANIC") | .state_code],
        application_names: ([$lines[] | .application_name // empty] | unique),
        disconnections: ([$lines[] | select((.message // "") | startswith("disconnection:"))] | length)
      }'
}

netns_step() {
  local step=$1 forward=$2 display=$3 dir offset status=0 pids
  shift 3
  [ "${1:-}" != -- ] || shift
  dir=$case_dir/steps/$step
  mkdir -p "$dir" "$case_work/home"
  offset=$(stat -c %s "$pg_json")
  local socket_args=()
  [ "$forward" = none ] || socket_args=(--socket "$pg_sock/.s.PGSQL.5432")
  note "[$case_name] $step"
  unshare -rn sh -c '"$1" link set lo up && shift && exec "$@"' sh "$ip_bin" \
    env -i LEGION_E2E_RUN="$work" PATH=/usr/bin:/bin HOME="$case_work/home" LANG=C.UTF-8 \
    "$python_bin" "$e2e/store-precheck-proxy.py" "${socket_args[@]}" --forward 127.0.0.1:5432 --decoy "$decoy_host:5432" \
    --record "$dir/proxy.json" --stdout "$dir/stdout" --stderr "$dir/stderr" --timeout 120 -- "$@" >"$dir/proxy.log" 2>&1 || status=$?
  [ "$status" = 0 ] && [ -s "$dir/proxy.json" ] ||
    fail "$step: the namespace's forwarder and decoy did not run (exit $status, $dir/proxy.log)"
  pids=$(jq -c '[.forwarder.connections[]?.backend_pid | select(. != null)]' "$dir/proxy.json")
  await_disconnections "$offset" "$pids" ||
    fail "$step: the server logged no disconnection of the command's session within 20 seconds"
  session_of "$offset" "$pids" >"$dir/session.json"
  jq -n --arg step "$step" --argjson argv "$display" --slurpfile proxy "$dir/proxy.json" --slurpfile session "$dir/session.json" \
    --rawfile stdout "$dir/stdout" --rawfile stderr "$dir/stderr" --arg files "${dir#"$evidence_root"/}" '
    {
      step: $step,
      argv: $argv,
      exit: $proxy[0].command_exit,
      timed_out: $proxy[0].timed_out,
      stdout: $stdout,
      stderr: $stderr,
      result: ($stdout | try fromjson catch null),
      files: $files,
      proxy: {forwarder: ($proxy[0].forwarder | if . == null then null else del(.address) end), decoy: ($proxy[0].decoy | del(.address))},
      session: $session[0]
    }' >"$dir/step.json"
  jq -c . "$dir/step.json" >>"$case_work/steps.jsonl"
  status=$(jq -r .exit "$dir/step.json")
  scan_target "$step" stdout "$status" "$dir/stdout"
  scan_target "$step" stderr "$status" "$dir/stderr"
}
precheck_argv() {
  local file=$1 project=$2 mode=$3
  precheck_cmd=("$cand_bin/legion" store precheck --postgres-dsn-file "$file")
  [ "$mode" = control ] || precheck_cmd+=(--through-local-proxy)
  precheck_cmd+=(--project "$project")
}
precheck_file() {
  local step=$1 file=$2 project=$3 mode=${4:-proxy} forward=socket
  precheck_argv "$file" "$project" "$mode"
  [ "$mode" != unreachable ] || forward=none
  netns_step "$step" "$forward" "$(json_array "${precheck_cmd[@]}")" -- "${precheck_cmd[@]}"
}
precheck() { precheck_file "$1" "$(dsn_file "$2")" "$3" "${4:-proxy}"; }

expect_contract() {
  local step=$1 status=$2 code
  case $status in
    clean) code=0 ;;
    refused) code=2 ;;
    unknown) code=3 ;;
    *) fail "expect_contract: $step states the status '$status', which the output contract does not define" ;;
  esac
  expect_step "$step" "exits $code" '.exit == $code and (.timed_out | not)' --argjson code "$code"
  expect_step "$step" "status is $status" '.result.status == $status' --arg status "$status"
  expect_step "$step" "stderr is empty" '.stderr == ""'
  expect_step "$step" "stdout is one JSON object and one LF" \
    '(.stdout | endswith("\n")) and (.stdout | endswith("\n\n") | not) and (.result | type == "object")'
  expect_step "$step" "the keys are status, checks, findings, error, suspension_versions, reported in that order" \
    '.result | keys_unsorted == ["status", "checks", "findings", "error", "suspension_versions", "reported"]'
  expect_step "$step" "the checks are writer_census, legacy_agent_waits, obsolete_holds, suspension_preservation in that order" \
    '[.result.checks[] | keys_unsorted] == [range(4) | ["name", "status"]] and [.result.checks[].name] == ["writer_census", "legacy_agent_waits", "obsolete_holds", "suspension_preservation"]'
  expect_step "$step" "error is set exactly when the status is unknown" '(.result.status == "unknown") == (.result.error != null)'
  expect_step "$step" "a clean status has no finding" '.result.status != "clean" or .result.findings == []'
  expect_step "$step" "each finding's issues are sorted and distinct" 'all(.result.findings[]; .issues == (.issues | unique))'
  expect_step "$step" "each reported entry holds migration, condition, rows, issues and out_of_workflow, its issues sorted and distinct" \
    'all(.result.reported[]; (keys | sort) == (["migration", "condition", "rows", "issues", "out_of_workflow"] | sort)
       and (.out_of_workflow | type) == "boolean" and (.rows | type) == "number" and .rows >= 0 and .issues == (.issues | unique))'
}
server_error_filter='(.session.errors == [])
  or ($older
    and (.session.errors | all(. == "42703" or . == "42P01" or . == "42883" or . == "3F000"))
    and ([.result.checks[]? | select(.status == "unknown" or .status == "uninitialized")] | length) >= 1
    and (([.result.checks[]? | select(.status == "unknown" or .status == "uninitialized")] | length) >= (.session.errors | length))
    and (.result.error == null or .result.error == "schema"))'
server_error_ok() { jq -e --argjson older "$2" "$server_error_filter" "$case_dir/steps/$1/step.json" >/dev/null 2>&1; }
expect_reached() {
  local step=$1 older=${2:-false}
  expect_step "$step" "the forwarder on 127.0.0.1:5432 carried the command's connection" '.proxy.forwarder.accepted >= 1'
  expect_step "$step" "the decoy the file names took no connection" '.proxy.decoy.accepted == 0'
  expect_step "$step" "no connection asked for TLS" '[.proxy.forwarder.connections[].requests[]] == []'
  expect_step "$step" "every startup message sets default_transaction_read_only=on" '
    [.proxy.forwarder.connections[] | select(.startup != null) | .startup] as $s
    | ($s | length) >= 1 and all($s[];
        (to_entries | map(.key |= ascii_downcase)) as $e
        | [$e[] | select(.key == "default_transaction_read_only") | .value] as $keyed
        | ([$e[] | select(.key == "options") | .value] | join(" ")) as $options
        | (($keyed == ["on"]) or ($keyed == [] and ($options | test("default_transaction_read_only=on"; "i"))))
          and ($options | test("default_transaction_read_only=(off|false|0|no)"; "i") | not))'
  expect_step "$step" "the server logged the command's session" '(.session.backend_pids | length) >= 1 and .session.disconnections == (.session.backend_pids | length)'
  expect_step "$step" "the session ran exactly one BEGIN ... REPEATABLE READ READ ONLY" '.session.begin_count == 1 and .session.repeatable_read_read_only'
  expect_step "$step" "the session ran no write" '.session.writes == []'
  if [ "$older" = true ]; then
    check "$step: the session met no server error but a schema error of this store older than the old commit, each one a check that reports unknown or uninitialized and an error of null or schema" \
      server_error_ok "$step" true
  else
    check "$step: the session met no server error" server_error_ok "$step" false
  fi
}
expect_read() {
  local step=$1 status=$2 database=${3:-} older=false
  expect_contract "$step" "$status"
  if [ -n "$database" ] && [ "$(store_level "$database")" = older ]; then older=true; fi
  expect_reached "$step" "$older"
  [ -n "$database" ] || return 0
  if step_is "$step" '.result.status != "unknown" or (.result.suspension_versions | length) > 0'; then
    expect_versions "$step" "$database"
  else
    case_note "$step: the command read no version set, so no version was checked"
  fi
  expect_cold "$step" "$database"
}
expect_failure() {
  local step=$1 code=$2
  expect_contract "$step" unknown
  expect_step "$step" "error is $code" '.result.error == $code' --arg code "$code"
  expect_step "$step" "every check is unknown, with no finding, no version and nothing reported" \
    'all(.result.checks[]; .status == "unknown") and .result.findings == [] and .result.suspension_versions == [] and .result.reported == []'
}
cold_shown="the cold upgrade check's class predicates (cold_classes_sql in scripts/e2e/store-precheck.sh)"
expect_cold() {
  local step=$1 database=$2 level cold converts
  level=$(store_level "$database")
  if [ "$level" != old ]; then
    case_note "$step: the store is not one of the old commit with no upgrade version recorded ($level), so the cold check's classes were not read"
    return 0
  fi
  converts=$(candidate_converts "$database")
  case_note "$step: the candidate converts this store: $converts; where it does, no cold-check class refuses and every class is reported in and out of the workflow"
  cold=$(readback "$step: the cold upgrade check's classes" "$database" "$(cold_classes_sql)" "$cold_shown")
  expect_step "$step" "the findings of cold-check classes are exactly its refusing classes with in-workflow rows, with those rows and issues, and none where the candidate converts the store" '
    ($cold | map(.class)) as $names
    | ([.result.findings[] | select(.condition as $c | $names | index($c) != null) | {condition, rows, issues: (.issues | sort)}] | sort_by(.condition))
      == ([$cold[] | select(.stops and ($converts | not) and .in_workflow > 0) | {condition: .class, rows: .in_workflow, issues: (.issues_in | sort)}] | sort_by(.condition))' \
    --argjson cold "$cold" --argjson converts "$converts"
  expect_step "$step" "reported holds each class that never refuses twice, its in-workflow then its out-of-workflow rows, and each refusing class once, its out-of-workflow rows, or twice where the candidate converts the store, all at 0 rows too, with those rows and issues, and nothing else" '
    ([.result.reported[] | {condition, out_of_workflow, rows, issues: (.issues | sort)}] | sort_by(.condition, .out_of_workflow))
      == ([$cold[] | if .stops and ($converts | not) then {condition: .class, out_of_workflow: true, rows: .out_of_workflow, issues: (.issues_out | sort)}
           else ({condition: .class, out_of_workflow: false, rows: .in_workflow, issues: (.issues_in | sort)},
                 {condition: .class, out_of_workflow: true, rows: .out_of_workflow, issues: (.issues_out | sort)}) end]
          | sort_by(.condition, .out_of_workflow))' \
    --argjson cold "$cold" --argjson converts "$converts"
  expect_step "$step" "reported is in order of migration, then of the cold check's classes, then in-workflow before out-of-workflow" '
    ($cold | map(.class)) as $names
    | [.result.reported[] | [.migration, (.condition as $c | $names | index($c)), (if .out_of_workflow then 1 else 0 end)]] as $keys
    | all($keys[]; .[1] != null) and $keys == ($keys | sort)' \
    --argjson cold "$cold"
  if [ "$cold_map" != null ]; then
    expect_step "$step" "each finding and reported entry of a cold-check class names a migration the cold check names for it" '
      all((.result.findings + .result.reported)[] | select($map[.condition] != null); .migration as $m | $map[.condition].versions | index($m) != null)' \
      --argjson map "$cold_map"
  fi
}
expect_versions() {
  local step=$1 database=$2 listed applied version captured='{}'
  listed=$(jq -c '[.result.suspension_versions[]?.migration]' "$case_dir/steps/$step/step.json")
  applied=$(readback "$step: the listed versions schema_version records" "$database" \
    "select coalesce(json_agg(version order by version), '[]') from schema_version where version in (select jsonb_array_elements_text('$listed'::jsonb)::bigint)")
  expect_step "$step" "suspension_versions lists at least one version, ascending, each once" \
    '[.result.suspension_versions[].migration] as $v | ($v | length) >= 1 and $v == ($v | sort) and ($v | unique | length) == ($v | length)'
  if [ "$cold_map" != null ]; then
    expect_step "$step" "suspension_versions holds a version the cold check names for each refusing class" \
      '[.result.suspension_versions[].migration] as $v | all($map | to_entries[] | select(.value.stops) | .value.versions; any(.[]; . as $x | $v | index($x) != null))' \
      --argjson map "$cold_map"
  fi
  expect_step "$step" "each listed version's applied flag is what the store's schema_version holds" \
    'all(.result.suspension_versions[]; .applied == (.migration as $m | $applied | index($m) != null))' --argjson applied "$applied"
  if [ "$(sql "$database" "select to_regclass('upgrade_cutover') is not null")" = t ]; then
    captured=$(readback "$step: the capture map of the standing cutover row" "$database" \
      "select coalesce((select capture from upgrade_cutover where state <> 'reversed'), '{}'::jsonb)")
  fi
  expect_step "$step" "each listed version's history follows its applied flag, and is captured where the standing cutover row's capture map says so" \
    'all(.result.suspension_versions[]; .history == (if .applied then (if $captured[.migration | tostring] == "captured" then "captured" else "unavailable_history" end) else "not_applied" end))' \
    --argjson captured "$captured"
  if [ -n "$candidate_tree" ]; then
    for version in $(jq -r '.[]' <<<"$listed"); do
      check "$step: version $version is a migration of the candidate tree" \
        compgen -G "$candidate_tree/packages/daemon/internal/store/migrations/${version}_*.up.sql"
    done
  fi
}

case_daemons=()
migration_lock_pid=''
daemon_launch() {
  local label=$1 kind=$2 project=$3 database=$4 tree bin contract state
  case $kind in
    old) tree=$old_tree bin=$old_bin contract=$old_contract ;;
    candidate) tree=$cand_root bin=$cand_bin contract=$cand_contract ;;
    release) tree=$rel_tree bin=$rel_bin contract=$rel_contract ;;
  esac
  mkdir -p "$work/d"
  state=$(mktemp -d "$work/d/XXXX")
  [ "${#state}" -lt 80 ] || fail "the state directory $state is too long for the daemon's unix sockets; set TMPDIR to a shorter directory"
  mkdir -p "$state/state" "$state/xdg"
  case_daemons+=("$label")
  daemon_rig_plugin "$tree" "$case_work/$label-home" "$case_work/$label-omp" "$case_work/$label-token" "$project" "$contract"
  keep_port "${label}_keeper" "${label}_port"
  cat >"$case_work/$label.yaml" <<EOF
project: $project
port: $(daemon_port "$label")
state_dir: $state/state
operator_token_file: $case_work/$label-token
worker_wakes_per_minute: 0
EOF
  note "[$case_name] $label: $kind daemon of $project starts"
  start_kept "$label" "${label}_keeper" LEGION_LISTEN_FD --setting "LEGION_POSTGRES_DSN=$(daemon_dsn "$database")" -- \
    env -u OMP_PROFILE -u PI_PROFILE HOME="$case_work/$label-home" XDG_STATE_HOME="$state/xdg" \
    PATH="$(legion_path "$state/state")" LEGION_OMP_PATH="$case_work/$label-omp" \
    "$bin/legion" start --config "$case_work/$label.yaml"
}
daemon_finished() {
  scan_target "$1" daemon-log "$2" "$case_dir/logs/$1.log"
  printf -v "${1}_pid" '%s' ''
  stop_keeper "$1"
}
daemon_pid() { local var="${1}_pid"; printf '%s' "${!var:-}"; }
daemon_port() { local var="${1}_port"; printf '%s' "${!var:-}"; }
health_answers() { curl -fsS --max-time 2 "http://127.0.0.1:$1/healthz" >/dev/null 2>&1; }
daemon_start() {
  daemon_launch "$@"
  daemon_serves "$1"
}
daemon_serves() {
  local label=$1 pid port i
  pid=$(daemon_pid "$label")
  port=$(daemon_port "$label")
  for ((i = 0; i < 120; i++)); do
    health_answers "$port" && { note "[$case_name] $label serves"; return 0; }
    kill -0 "$pid" 2>/dev/null || fail "$label exited before it served; see $case_dir/logs/$label.log"
    sleep 1
  done
  fail "$label did not serve within 120 seconds"
}
stop_keeper() {
  local var="${1}_keeper_pid"
  [ -n "${!var:-}" ] || return 0
  kill -TERM "${!var}" 2>/dev/null || true
  wait "${!var}" 2>/dev/null || true
  printf -v "$var" '%s' ''
}
daemon_stop() {
  local label=$1 expected=$2 pid status=0 i
  pid=$(daemon_pid "$label")
  kill -TERM "$pid" 2>/dev/null || true
  for ((i = 0; i < 300; i++)); do
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.2
  done
  kill -0 "$pid" 2>/dev/null && fail "$label did not exit within 60 seconds of SIGTERM"
  wait "$pid" || status=$?
  daemon_finished "$label" "$status"
  check "$label exits $expected when stopped" [ "$status" = "$expected" ]
  note "[$case_name] $label stopped ($status)"
}
boot_outcome=''
boot_launch() {
  local label=$1 project=$2 database=$3
  read_table "the leader rows before the candidate's boot" "$database" leader
  read_table "the boots before the candidate's boot" "$database" daemon_boot
  daemon_launch "$label" candidate "$project" "$database"
}
boot_settle() {
  local label=$1 database=$2 pid port status=0 i
  pid=$(daemon_pid "$label")
  port=$(daemon_port "$label")
  boot_outcome=''
  for ((i = 0; i < 600; i++)); do
    if ! kill -0 "$pid" 2>/dev/null; then
      wait "$pid" || status=$?
      boot_outcome="exit $status"
      break
    fi
    if health_answers "$port"; then
      boot_outcome=served
      break
    fi
    sleep 0.2
  done
  [ -n "$boot_outcome" ] || boot_outcome='still booting after 120 seconds'
  case_note "$label: $boot_outcome"
  if [[ $boot_outcome == exit* ]]; then
    daemon_finished "$label" "$status"
  else
    daemon_stop "$label" 0
  fi
  check "$label: the candidate's boot refused and exited non-zero without serving" refused_without_serving
  read_table "the leader rows after the candidate's boot" "$database" leader
  read_table "the boots after the candidate's boot" "$database" daemon_boot
}
boot_refused() {
  local label=$1 project=$2 database=$3 state_before state_after shape_before shape_after
  state_before=$(readback "schema_version before the candidate's boot" "$database" "$q_schema_state")
  shape_before=$(readback "the schema before the candidate's boot" "$database" "$q_schema_shape")
  boot_launch "$label" "$project" "$database"
  boot_settle "$label" "$database"
  state_after=$(readback "schema_version after the candidate's boot" "$database" "$q_schema_state")
  shape_after=$(readback "the schema after the candidate's boot" "$database" "$q_schema_shape")
  check "$label: schema_version and its row count are unchanged by the refused boot" [ "$state_before" = "$state_after" ]
  check "$label: the schema is unchanged by the refused boot" [ "$shape_before" = "$shape_after" ]
}
refused_without_serving() { [[ $boot_outcome == exit* ]] && [ "$boot_outcome" != "exit 0" ]; }
read_table() {
  if [ "$(sql "$2" "select to_regclass('public.$3') is not null")" = t ]; then
    readback "$1" "$2" "select coalesce(json_agg(to_jsonb(r)), '[]') from $3 r" >/dev/null
  else
    case_note "$1: the store has no $3 table"
  fi
}
expect_boot_reason() {
  local label=$1 step=$2
  check "$label: the boot log has an error line naming the status, error and findings that $step printed" \
    jq -Rne --slurpfile step "$case_dir/steps/$step/step.json" '
      ($step[0].result) as $r
      | ([$r.status] + (if $r.error then [$r.error] else [] end) + [$r.findings[] | .condition, .issues[], (.projects // [])[]]) as $tokens
      | [inputs | fromjson? | select(type == "object" and ((.level // "") | ascii_upcase) == "ERROR") | [.. | strings] | join("\u0000")]
      | any(.[]; . as $text | all($tokens[]; . as $t | $text | contains($t)))' "$case_dir/logs/$label.log"
}

case_exit() {
  local status=$? label pid i status_of_daemon
  trap - EXIT
  set +e
  if [ "$status" != 0 ] && [ -z "$(jq -s 'map(select(.status == "unknown")) | length | select(. > 0)' "$case_work/checks.jsonl")" ]; then
    record_check unknown "the case stopped at an unexpected command (exit $status): ${case_failed_at:-unknown}"
  fi
  if [ -n "$migration_lock_pid" ]; then
    migration_lock_end
    wait "$migration_lock_pid" 2>/dev/null
  fi
  for label in "${case_daemons[@]}"; do
    pid=$(daemon_pid "$label")
    if [ -n "$pid" ]; then
      kill -CONT "$pid" 2>/dev/null
      kill -TERM "$pid" 2>/dev/null
      for ((i = 0; i < 150; i++)); do
        kill -0 "$pid" 2>/dev/null || break
        sleep 0.2
      done
      kill -KILL "$pid" 2>/dev/null
      status_of_daemon=0
      wait "$pid" 2>/dev/null || status_of_daemon=$?
      daemon_finished "$label" "$status_of_daemon"
    fi
    stop_keeper "$label"
  done
  jq -n --arg case "$case_name" --arg started "$case_started" --arg ended "$(now)" \
    --slurpfile steps "$case_work/steps.jsonl" --slurpfile readbacks "$case_work/readbacks.jsonl" \
    --slurpfile checks "$case_work/checks.jsonl" --slurpfile notes "$case_work/notes.jsonl" \
    --slurpfile binaries "$work/binaries.json" --arg dir "${case_dir#"$evidence_root"/}" '
    {
      case: $case,
      verdict: (if any($checks[]; .status == "fail") then "FAIL"
        elif ($checks | length) == 0 or any($checks[]; .status == "unknown") then "UNKNOWN"
        else "PASS" end),
      started: $started,
      ended: $ended,
      files: $dir,
      binaries: $binaries[0],
      steps: $steps,
      reported: [$steps[] | select((.result | type) == "object") | {step, status: .result.status, exit, reported: (.result.reported // null)}],
      readbacks: $readbacks,
      checks: $checks,
      notes: $notes
    }' >"$evidence_root/cases/$case_name.json"
  exit "$status"
}
run_case() {
  local name=$1 verdict
  shift
  if [ -n "$only" ] && [[ ",$only," != *",$name,"* ]]; then return 0; fi
  set +e
  (
    set -e
    case_name=$name
    case_started=$(now)
    case_dir=$evidence_root/cases/$name
    case_work=$work/cases/$name
    evidence=$case_dir
    case_failed_at=''
    mkdir -p "$case_dir/logs" "$case_work"
    : >"$case_work/steps.jsonl"
    : >"$case_work/readbacks.jsonl"
    : >"$case_work/checks.jsonl"
    : >"$case_work/notes.jsonl"
    trap case_exit EXIT
    trap 'case_failed_at="line $LINENO: $BASH_COMMAND"' ERR
    "$@"
  )
  set -e
  verdict=$(jq -r '.verdict' "$evidence_root/cases/$name.json" 2>/dev/null || echo UNKNOWN)
  printf '%s\t%s\t%s\n' "$name" "$verdict" "$evidence_root/cases/$name.json" >>"$work/verdicts.tsv"
  note "case $name: $verdict"
}

case_clean() {
  local db state_before state_after listed
  new_database db store
  daemon_start old_a old PROOF "$db"
  readback "the leader rows with the old daemon live" "$db" "$q_leaders" >/dev/null
  readback "the boots with the old daemon live" "$db" "$q_boots" >/dev/null
  check "the old daemon of PROOF holds the leader row with a boot it has not stopped" \
    [ "$(sql "$db" "select exists (select 1 from leader l join daemon_boot b on b.id = l.boot where l.project = 'PROOF' and b.stopped_at is null)")" = t ]
  precheck pre-stop "$db" PROOF
  expect_read pre-stop clean "$db"
  expect_step pre-stop "status is clean and the live old daemon's own hold is no finding" '.result.status == "clean" and .result.findings == []'
  check "PROOF's old daemon answers health after the precheck" health_answers "$(daemon_port old_a)"
  daemon_stop old_a 0
  precheck post-stop "$db" PROOF
  expect_read post-stop clean "$db"
  expect_step post-stop "status is clean" '.result.status == "clean" and .result.findings == []'
  state_before=$(readback "schema_version before the candidate's boot" "$db" "$q_schema_state")
  daemon_start cand candidate PROOF "$db"
  state_after=$(readback "schema_version after the candidate's boot" "$db" "$q_schema_state")
  check "the candidate migrated: schema_version grew" \
    jq -ne --argjson a "$state_before" --argjson b "$state_after" '$b.versions > $a.versions and $b.newest > $a.newest'
  listed=$(jq -c '[.result.suspension_versions[]?.migration]' "$case_dir/steps/post-stop/step.json")
  check "the candidate's boot applied every version the post-stop precheck listed" \
    [ "$(sql "$db" "select count(*) from schema_version where version in (select jsonb_array_elements_text('$listed'::jsonb)::bigint)")" = "$(jq length <<<"$listed")" ]
  daemon_stop cand 0
}

case_second_project() {
  local db before after
  new_database db store
  daemon_start old_a old PROOF "$db"
  daemon_start old_b old OTHER "$db"
  before=$(readback "OTHER's leader row before the refusal" "$db" "select json_build_object('epoch', epoch, 'boot', boot) from leader where project = 'OTHER'")
  readback "the boots with both old daemons live" "$db" "$q_boots" >/dev/null
  precheck pre-stop "$db" PROOF
  expect_read pre-stop refused "$db"
  expect_step pre-stop "status is refused by the writer census" '.result.status == "refused" and .result.checks[0].status == "refused"'
  expect_step pre-stop "the writer census finding names OTHER alone" '[.result.findings[] | select(.migration == 0) | .projects] == [["OTHER"]]'
  check "OTHER's old daemon still runs after the refusal" kill -0 "$(daemon_pid old_b)"
  check "OTHER's old daemon answers health after the refusal" health_answers "$(daemon_port old_b)"
  after=$(readback "OTHER's leader row after the refusal" "$db" "select json_build_object('epoch', epoch, 'boot', boot) from leader where project = 'OTHER'")
  check "OTHER's leader row is unchanged through the refusal" [ "$before" = "$after" ]
  check "PROOF's old daemon answers health after the refusal" health_answers "$(daemon_port old_a)"
  daemon_stop old_a 0
  precheck post-stop "$db" PROOF
  expect_read post-stop refused "$db"
  expect_step post-stop "the writer census finding names OTHER alone" '[.result.findings[] | select(.migration == 0) | .projects] == [["OTHER"]]'
  daemon_stop old_b 0
  readback "the boots after both old daemons stopped" "$db" "$q_boots" >/dev/null
  precheck after-other-stops "$db" PROOF
  expect_read after-other-stops unknown "$db"
  expect_step after-other-stops "error is writer_unknown" '.result.status == "unknown" and .result.error == "writer_unknown"'
  boot_refused cand PROOF "$db"
  expect_boot_reason cand after-other-stops
}

applied_store() {
  local step=$1 db=$2
  precheck "$step" "$db" PROOF
  expect_read "$step" clean "$db"
  expect_step "$step" "suspension_preservation is already_applied" \
    '.result.status == "clean" and (.result.checks[] | select(.name == "suspension_preservation") | .status) == "already_applied"'
  expect_step "$step" "every listed version is applied, with unavailable_history or, where a conversion captured it, captured" \
    '(.result.suspension_versions | length) >= 1 and all(.result.suspension_versions[]; .applied and (.history == "unavailable_history" or .history == "captured"))'
}
case_already_applied() {
  local db rdb
  new_database db candidate
  daemon_start old_a old PROOF "$db"
  daemon_stop old_a 0
  daemon_start cand candidate PROOF "$db"
  daemon_stop cand 0
  readback "schema_version after the candidate migrated the old store" "$db" "$q_schema_state" >/dev/null
  applied_store candidate-migrated "$db"
  if [ -z "$rel_bin" ]; then
    case_note 'no --release-commit was given, so no store the published release migrated was read'
    return 0
  fi
  new_database rdb release
  daemon_start old_r old PROOF "$rdb"
  daemon_stop old_r 0
  daemon_start rel release PROOF "$rdb"
  daemon_stop rel 0
  readback "schema_version after the published release migrated the old store" "$rdb" "$q_schema_state" >/dev/null
  applied_store release-migrated "$rdb"
}

case_unreachable_proxy() {
  local db
  new_database db store
  precheck unreachable "$db" PROOF unreachable
  expect_failure unreachable connect
  expect_step unreachable "nothing listened on 127.0.0.1:5432 and the decoy took no connection" '.proxy.forwarder == null and .proxy.decoy.accepted == 0'
}
case_wrong_password() {
  local db file
  new_database db store
  file=$case_work/dsn/wrong
  (umask 077 && file_dsn "$db" "$wrong_password" >"$file" && printf '\n' >>"$file")
  sentinel "file-dsn:$case_name:wrong" "$(file_dsn "$db" "$wrong_password")"
  precheck_file wrong-password "$file" PROOF
  expect_failure wrong-password permission
  expect_step wrong-password "the forwarder carried the attempt and the decoy took none" '.proxy.forwarder.accepted >= 1 and .proxy.decoy.accepted == 0'
  expect_step wrong-password "the server refused the password (SQLSTATE 28P01)" '[.proxy.forwarder.connections[].server_errors[]] | index("28P01") != null'
}
case_missing_file() {
  precheck_file missing-file "$case_work/absent/postgres-dsn" PROOF
  expect_failure missing-file dsn_file
  expect_step missing-file "no connection was made" '.proxy.forwarder.accepted == 0 and .proxy.decoy.accepted == 0'
}

case_invocation() {
  local db file fake step
  new_database db store
  file=$(dsn_file "$db")
  fake="postgres://$(uri "$pg_user"):$(uri "$pg_password")@$fake_host/$(uri "$db")"
  sentinel "fake-dsn:$case_name" "$fake"
  netns_step positional-dsn socket \
    "$(jq -nc --arg legion "$cand_bin/legion" --arg file "$file" '[$legion, "store", "precheck", "--postgres-dsn-file", $file, "--through-local-proxy", "--project", "PROOF", "<a postgres:// URL of the fixture user, password and database at the fake host>"]')" -- \
    "$cand_bin/legion" store precheck --postgres-dsn-file "$file" --through-local-proxy --project PROOF "$fake"
  precheck_cmd=("$cand_bin/legion" store precheck --postgres-dsn-file "$file" --through-local-proxy)
  netns_step missing-project socket "$(json_array "${precheck_cmd[@]}")" -- "${precheck_cmd[@]}"
  precheck_cmd=("$cand_bin/legion" store precheck --through-local-proxy --project PROOF)
  netns_step missing-dsn-file socket "$(json_array "${precheck_cmd[@]}")" -- "${precheck_cmd[@]}"
  for step in positional-dsn missing-project missing-dsn-file; do
    expect_step "$step" "exits 1 with nothing on stdout and a usage on stderr" '.exit == 1 and .stdout == "" and .stderr != ""'
    expect_step "$step" "no connection was made" '.proxy.forwarder.accepted == 0 and .proxy.decoy.accepted == 0'
    expect_step "$step" "the usage names legion store precheck and its flags" \
      '.stderr | contains("legion store precheck") and contains("--postgres-dsn-file") and contains("--project") and contains("--through-local-proxy")'
  done
  check "the usage is fixed: the three invocations print the same stderr" \
    jq -ne --slurpfile a "$case_dir/steps/positional-dsn/step.json" --slurpfile b "$case_dir/steps/missing-project/step.json" \
    --slurpfile c "$case_dir/steps/missing-dsn-file/step.json" '$a[0].stderr == $b[0].stderr and $b[0].stderr == $c[0].stderr'
}

case_loopback_proxy() {
  local db
  new_database db store
  daemon_start old_a old PROOF "$db"
  precheck through-proxy "$db" PROOF
  expect_read through-proxy clean "$db"
  expect_step through-proxy "status is clean" '.result.status == "clean"'
  precheck control-without-flag "$db" PROOF control
  expect_contract control-without-flag unknown
  expect_step control-without-flag "the control reached the decoy the file names" '.proxy.decoy.accepted > 0'
  expect_step control-without-flag "the control did not reach the forwarder" '.proxy.forwarder.accepted == 0'
  daemon_stop old_a 0
}

case_iam_proxy() {
  local db
  new_database db store iam
  daemon_start old_a old PROOF "$db"
  check "the DSN file names a login and no password" \
    jq -ne --rawfile dsn "$(dsn_file "$db")" '$dsn | rtrimstr("\n") | test("^postgres://[^:@/]+@[^@]+$")'
  precheck through-proxy "$db" PROOF
  expect_read through-proxy clean "$db"
  expect_step through-proxy "status is clean" '.result.status == "clean"'
  expect_step through-proxy "the server let the login in with no password asked" \
    '[.proxy.forwarder.connections[] | select(.startup != null) | .authentication] as $a | ($a | length) >= 1 and all($a[]; . == [0])'
  check "PROOF's old daemon answers health after the precheck" health_answers "$(daemon_port old_a)"
  precheck control-without-flag "$db" PROOF control
  expect_contract control-without-flag unknown
  expect_step control-without-flag "the control reached the decoy the file names" '.proxy.decoy.accepted > 0'
  expect_step control-without-flag "the control did not reach the forwarder" '.proxy.forwarder.accepted == 0'
  daemon_stop old_a 0
  precheck post-stop "$db" PROOF
  expect_read post-stop clean "$db"
  expect_step post-stop "status is clean" '.result.status == "clean"'
}

case_boot_late_finding() {
  local db
  new_database db store
  daemon_start old_a old PROOF "$db"
  daemon_stop old_a 0
  precheck post-stop "$db" PROOF
  expect_read post-stop clean "$db"
  expect_step post-stop "status is clean" '.result.status == "clean" and .result.findings == []'
  daemon_start old_b old OTHER "$db"
  boot_refused cand PROOF "$db"
  precheck after-boot "$db" PROOF
  expect_read after-boot refused "$db"
  expect_step after-boot "the writer census finding names OTHER alone" '[.result.findings[] | select(.migration == 0) | .projects] == [["OTHER"]]'
  expect_boot_reason cand after-boot
  check "OTHER's old daemon answers health after the refused boot" health_answers "$(daemon_port old_b)"
  daemon_stop old_b 0
}
migration_lock_app='store-precheck rig: migration lock'
migration_lock_held() {
  [ "$(sql "$1" "select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
    where l.locktype = 'advisory' and l.database = (select oid from pg_database where datname = current_database())
      and l.classid = 0 and l.objid = 1208001 and l.objsubid = 1 and l.granted and a.application_name = '$migration_lock_app'")" = 1 ]
}
migration_lock_take() {
  local db=$1 i
  psql -X -q -v ON_ERROR_STOP=1 -h "$pg_sock" -p 5432 -U "$superuser" -d "$db" >"$case_work/migration-lock.log" 2>&1 <<SQL &
set application_name = '$migration_lock_app';
select pg_advisory_lock(1208001);
select pg_sleep(3600);
SQL
  migration_lock_pid=$!
  for ((i = 0; i < 100; i++)); do
    migration_lock_held "$db" && { case_note "the rig's session holds the migration lock (1208001)"; return 0; }
    sleep 0.2
  done
  fail "the rig's session did not take the migration lock (1208001) within 20 seconds; see $case_work/migration-lock.log"
}
migration_lock_end() {
  sql postgres "select count(pg_terminate_backend(pid)) from pg_stat_activity where application_name = '$migration_lock_app'" >/dev/null
}
migration_lock_release() {
  migration_lock_end
  wait "$migration_lock_pid" || true
  migration_lock_pid=''
  case_note "the rig ended its session and so released the migration lock"
}
migration_lock_awaited() {
  local label=$1 db=$2 pid i
  pid=$(daemon_pid "$label")
  for ((i = 0; i < 600; i++)); do
    kill -0 "$pid" 2>/dev/null || return 1
    [ "$(sql "$db" "select count(*) from pg_locks where locktype = 'advisory'
      and database = (select oid from pg_database where datname = current_database())
      and classid = 0 and objid = 1208001 and objsubid = 1 and not granted")" = 0 ] || return 0
    sleep 0.2
  done
  return 1
}
case_boot_late_writer() {
  local cdb db candidate before after line converts
  candidate=$(find "$cand_root/packages/daemon/internal/store/migrations" -maxdepth 1 -name '*.up.sql' -printf '%f\n' |
    cut -d_ -f1 | sort -un | jq -Rsc 'split("\n") | map(select(. != "") | tonumber)')
  new_database cdb control
  daemon_start old_c old PROOF "$cdb"
  daemon_stop old_c 0
  precheck control-post-stop "$cdb" PROOF
  expect_read control-post-stop clean "$cdb"
  before=$(readback "the versions the control store records before the candidate's boot" "$cdb" "$q_versions")
  migration_lock_take "$cdb"
  daemon_launch cand_c candidate PROOF "$cdb"
  check "cand_c: the candidate's boot passed its precheck and waits for the migration lock the rig holds" migration_lock_awaited cand_c "$cdb"
  migration_lock_release
  daemon_serves cand_c
  after=$(readback "the versions the control store records after the candidate's boot" "$cdb" "$q_versions")
  check "cand_c: with no late write the boot recorded every candidate version the store lacked" \
    jq -ne --argjson before "$before" --argjson after "$after" --argjson candidate "$candidate" \
    '($after | length) > ($before | length) and $after == ($before + $candidate | unique)'
  daemon_stop cand_c 0
  new_database db store
  daemon_start old_a old PROOF "$db"
  daemon_stop old_a 0
  precheck post-stop "$db" PROOF
  expect_read post-stop clean "$db"
  before=$(readback "the versions the store records before the candidate's boot" "$db" "$q_versions")
  converts=$(candidate_converts "$db")
  case_note "the candidate converts this store: $converts; where it does, the census under the conversion's locks refuses before any schema change"
  migration_lock_take "$db"
  boot_launch cand PROOF "$db"
  check "cand: the candidate's boot passed its precheck and waits for the migration lock the rig holds" migration_lock_awaited cand "$db"
  daemon_start old_b old OTHER "$db"
  migration_lock_release
  boot_settle cand "$db"
  after=$(readback "the versions the store records after the candidate's boot" "$db" "$q_versions")
  line=$(jq -Rnc '[inputs | fromjson? | select(type == "object" and ((.level // "") | ascii_upcase) == "ERROR"
    and .status == "refused" and (.migration | type) == "number")] | last // null' "$case_dir/logs/cand.log")
  case_note "cand: the boot's refusal line: $line"
  if [ "$converts" = true ]; then
    check "cand: the conversion refused before any schema change: migration 0, and the store records exactly its old versions" \
      jq -ne --argjson line "$line" --argjson before "$before" --argjson after "$after" \
      '$line != null and $line.migration == 0 and $after == $before'
  else
    check "cand: the refusal came from a version's own transaction: migration names a candidate version the store did not record, not 0" \
      jq -ne --argjson line "$line" --argjson before "$before" --argjson after "$after" --argjson candidate "$candidate" \
      '$line != null and $line.migration > 0 and ($candidate | index($line.migration)) != null
       and ($before | index($line.migration)) == null and ($after | index($line.migration)) == null'
    check "cand: the boot recorded exactly the candidate versions below the one the line names that the store lacked" \
      jq -ne --argjson line "$line" --argjson before "$before" --argjson after "$after" --argjson candidate "$candidate" \
      '$line != null and $after == ($before + [$candidate[] | select(. < $line.migration)] | unique)'
  fi
  check "cand: the line's applied is the number of versions the boot recorded" \
    jq -ne --argjson line "$line" --argjson before "$before" --argjson after "$after" \
    '$line != null and $line.applied == (($after | length) - ($before | length))'
  check "cand: the line's last_applied is the newest version schema_version records" \
    jq -ne --argjson line "$line" --argjson after "$after" '$line != null and $line.last_applied == ($after | max)'
  precheck after-boot "$db" PROOF
  expect_read after-boot refused "$db"
  expect_step after-boot "the writer census finding names OTHER alone" '[.result.findings[] | select(.migration == 0) | .projects] == [["OTHER"]]'
  expect_boot_reason cand after-boot
  check "OTHER's old daemon answers health after the refused boot" health_answers "$(daemon_port old_b)"
  daemon_stop old_b 0
}

fixture_refusing='[]' fixture_legacy=null fixture_legacy_version='' fixture_obsolete='' fixture_reported=0
fixture_kept='[]' fixture_obsolete_issues='[]'
expect_conversion_kept() {
  local db=$1 kept
  check "the candidate converted the store: one converted cutover row stands" \
    test "$(sql "$db" "select count(*) from upgrade_cutover where state = 'converted'")" = 1
  kept=$(readback "the conversion's standing holds, and the claims they hold that are not queued" "$db" \
    "select json_build_object('claim_holds', (select count(*) from claim_holds where consumed_at is null),
      'person_holds', (select count(*) from person_holds where consumed_at is null),
      'held_not_queued', (select count(*) from claims c join claim_holds h on h.token = c.token and h.consumed_at is null
        where c.state <> 'queued'))")
  check "the conversion keeps each operator or controller stop of an issue in the workflow as a standing claim hold" \
    jq -ne --argjson kept "$kept" --argjson want "$fixture_kept" \
    '$kept.claim_holds >= ([$want[] | select(.class == "claim.suspended.operator" or .class == "claim.suspended.controller") | .rows] | add // 0)'
  check "the conversion keeps each person hold of an issue in the workflow as a standing person hold" \
    jq -ne --argjson kept "$kept" --argjson want "$fixture_kept" \
    '$kept.person_holds >= ([$want[] | select(.class == "hold.person") | .rows] | add // 0)'
  check "each claim a standing hold names stays queued: the served candidate started none of them" \
    jq -ne --argjson kept "$kept" '$kept.held_not_queued == 0'
}
oracle_psql() { psql -X -q -v ON_ERROR_STOP=1 -h "$pg_sock" -p 5432 -U "$superuser" "$@"; }
legacy_wait_oracle() {
  local db=$1 file=$2 dir version scratch name v status err issue task generation found='[]' applied=0 i
  local -A recorded=()
  dir=${file%/*}
  version=$(basename "$file" | cut -d_ -f1)
  scratch="precheck_oracle_$(hex8)"
  sentinel "database:$case_name:legacy-oracle" "$scratch"
  sql postgres "create database \"$scratch\" template \"$db\"" >/dev/null
  for v in $(sql "$scratch" "select version from schema_version"); do recorded[$v]=1; done
  while IFS= read -r name; do
    v=$((10#${name%%_*}))
    [ "$v" -lt "$version" ] || break
    [ -z "${recorded[$v]:-}" ] || continue
    { printf 'begin;\n'; cat "$dir/$name"; printf '\n;\ninsert into schema_version (version) values (%s);\ncommit;\n' "$v"; } |
      oracle_psql -d "$scratch" >/dev/null 2>"$case_work/legacy-oracle.err" ||
      fail "the candidate's $name, which comes before $(basename "$file"), did not apply to a copy of the store; see $case_work/legacy-oracle.err"
    applied=$((applied + 1))
  done < <(find "$dir" -maxdepth 1 -name '*.up.sql' -printf '%f\n' | sort -t_ -k1,1n)
  for ((i = 0; ; i++)); do
    [ "$i" -lt 1000 ] || fail "the candidate's $(basename "$file") stopped at 1000 rows of a copy of the store and the oracle gave up"
    status=0
    { printf '\\set VERBOSITY verbose\nbegin;\n'; cat "$file"; printf '\n;\nrollback;\n'; } |
      oracle_psql -d "$scratch" >/dev/null 2>"$case_work/legacy-oracle.err" || status=$?
    [ "$status" != 0 ] || break
    err=$(<"$case_work/legacy-oracle.err")
    [[ $err =~ ERROR:\ \ P0001:\ [^:]*:\ issue\ ([^,]+),\ task\ (.+),\ generation\ ([0-9]+),\ place ]] ||
      fail "the candidate's $(basename "$file") stopped on a copy of the store at something other than its raise; see $case_work/legacy-oracle.err"
    issue=${BASH_REMATCH[1]} task=${BASH_REMATCH[2]} generation=${BASH_REMATCH[3]}
    ! jq -e --arg issue "$issue" --arg task "$task" --argjson generation "$generation" \
      'any(.[]; . == {issue: $issue, task: $task, generation: $generation})' <<<"$found" >/dev/null ||
      fail "the candidate's $(basename "$file") stopped twice at issue $issue, task $task, generation $generation, so clearing the row's wait in the copy did not move it on"
    found=$(jq -c --arg issue "$issue" --arg task "$task" --argjson generation "$generation" '. + [{issue: $issue, task: $task, generation: $generation}]' <<<"$found")
    oracle_psql -d "$scratch" -v issue="$issue" -v task="$task" -v generation="$generation" >/dev/null <<'SQL'
update plan_tasks set step_wait = '', step_wait_since = null where issue = :'issue' and task = :'task' and generation = :'generation'::bigint;
SQL
  done
  sql postgres "drop database \"$scratch\"" >/dev/null
  jq -nc --arg name "the rows the candidate's $(basename "$file") stops at on a copy of the store" \
    --arg sql "the candidate's packages/daemon/internal/store/migrations/$(basename "$file"), in a transaction rolled back, on a copy of the store that the candidate's $applied earlier migrations it does not record were applied to; run again after clearing the wait of each row it stopped at in the copy, until it stops at none" \
    --argjson result "$found" '{name: $name, sql: $sql, result: $result}' >>"$case_work/readbacks.jsonl"
  fixture_legacy=$(jq -c '{rows: length, issues: (map(.issue) | unique)}' <<<"$found")
}
fixture_expectation() {
  local db=$1 level cold text obsolete migrations legacy_file obsolete_version
  fixture_refusing='[]' fixture_legacy=null fixture_legacy_version='' fixture_obsolete='' fixture_reported=0
  fixture_kept='[]' fixture_obsolete_issues='[]'
  migrations=$cand_root/packages/daemon/internal/store/migrations
  level=$(store_level "$db")
  text=$(<"$cand_root/packages/daemon/internal/store/obsolete_holds_precheck.sql")
  text=${text%;}
  if [ "$level" = old ]; then
    cold=$(readback "the cold upgrade check's classes on the restored store" "$db" "$(cold_classes_sql)" "$cold_shown")
    obsolete=$(readback "the issues of the nonzero rows of obsolete_holds_precheck.sql" "$db" \
      "select coalesce(json_agg(distinct i order by i), '[]') from ($text) q cross join unnest(q.issues) i where q.rows > 0" \
      "the candidate's packages/daemon/internal/store/obsolete_holds_precheck.sql: the issues of its nonzero rows")
    fixture_obsolete_issues=$obsolete
    fixture_refusing=$(jq -nc --argjson cold "$cold" --argjson obsolete "$obsolete" \
      '[$cold[] | select(.stops and .in_workflow > 0) | .issues_in[]] + $obsolete | unique')
    fixture_kept=$(jq -nc --argjson cold "$cold" '[$cold[] | select(.stops and .in_workflow > 0) | {class, rows: .in_workflow}]')
    fixture_reported=$(jq -n --argjson cold "$cold" '[$cold[] | select(if .stops then .out_of_workflow > 0 else .rows > 0 end)] | length')
  fi
  obsolete_version=$(find "$migrations" -maxdepth 1 -name '*_obsolete_holds.up.sql' -printf '%f\n' | cut -d_ -f1)
  [[ $obsolete_version =~ ^[0-9]{14}$ ]] || fail "the candidate tree holds no *_obsolete_holds.up.sql migration"
  if [ "$(sql "$db" "select count(*) from schema_version where version = $obsolete_version")" = 1 ]; then
    fixture_obsolete=applied
  elif sql "$db" "select count(*) from ($text) q" >/dev/null 2>&1; then
    fixture_obsolete=readable
  else
    fixture_obsolete=unreadable
  fi
  legacy_file=$(find "$migrations" -maxdepth 1 -name '*_legacy_agent_waits.up.sql')
  [ -f "$legacy_file" ] || fail "the candidate tree holds no *_legacy_agent_waits.up.sql migration"
  fixture_legacy_version=$(basename "$legacy_file" | cut -d_ -f1)
  if [ "$(sql "$db" "select count(*) from schema_version where version = $fixture_legacy_version")" = 0 ]; then
    legacy_wait_oracle "$db" "$legacy_file"
  fi
  case_note "the store is $level; it must refuse naming $fixture_refusing, refuse the legacy waits the candidate's $fixture_legacy_version stops at ($fixture_legacy), and report $fixture_reported classes with rows; obsolete_holds_precheck.sql is $fixture_obsolete on it"
}
expect_names() {
  local step=$1
  if [ "$fixture_refusing" != '[]' ]; then
    expect_step "$step" "the findings name every issue the store's refusing conditions hold" \
      '[.result.findings[].issues[]] | unique as $named | all($want[]; . as $i | $named | index($i) != null)' \
      --argjson want "$fixture_refusing"
  fi
  if jq -e '. != null and .rows > 0' <<<"$fixture_legacy" >/dev/null; then
    expect_step "$step" "legacy_agent_waits refused, with one finding of $fixture_legacy_version holding the rows and issues its migration stops at" \
      '(.result.checks[] | select(.name == "legacy_agent_waits") | .status) == "refused"
       and [.result.findings[] | select(.migration == $version) | {rows, issues: (.issues | sort)}] == [$want]' \
      --argjson version "$fixture_legacy_version" --argjson want "$fixture_legacy"
    if [ "$fixture_obsolete" = unreadable ]; then
      expect_step "$step" "a refusal before a check that cannot be read: legacy_agent_waits refused and obsolete_holds unknown print refused, exit 2 and error null" \
        '(.result.checks[] | select(.name == "legacy_agent_waits") | .status) == "refused"
         and (.result.checks[] | select(.name == "obsolete_holds") | .status) == "unknown"
         and .result.status == "refused" and .exit == 2 and .result.error == null'
    fi
  elif [ "$fixture_legacy" != null ]; then
    expect_step "$step" "legacy_agent_waits did not refuse and no finding names $fixture_legacy_version, as its migration stops at no row" \
      '(.result.checks[] | select(.name == "legacy_agent_waits") | .status) != "refused" and all(.result.findings[]; .migration != $version)' \
      --argjson version "$fixture_legacy_version"
  fi
}
restore_dump() {
  local dump=$1 var=$2 restored
  new_database restored restored
  pg_restore -l "$dump" | awk '!/^[0-9]+; [0-9]+ [0-9]+ (EXTENSION|COMMENT - EXTENSION) /' >"$case_work/restore.list"
  PGPASSWORD=$pg_password pg_restore --exit-on-error --no-owner --no-privileges -L "$case_work/restore.list" \
    -h "$pg_sock" -p 5432 -U "$pg_user" -d "$restored" "$dump" >"$case_dir/restore.log" 2>&1 ||
    fail "pg_restore --exit-on-error of $dump failed; see $case_dir/restore.log"
  case_note "restored $(basename "$dump") ($(sha256 "$dump"))"
  printf -v "$var" '%s' "$restored"
}
case_fixture() {
  local dump=$1 db project old_versions missing expected state_before state_after converts
  restore_dump "$dump" db
  readback "schema_version of the restored store" "$db" "$q_schema_state" >/dev/null
  readback "the boots of the restored store" "$db" "$q_boots" >/dev/null
  project=$(readback "the projects of the restored store's boots" "$db" "select coalesce(string_agg(distinct project, ','), '') from daemon_boot")
  [[ $project =~ ^[A-Z][A-Z0-9]*$ ]] || fail "the restored store's boots name '$project', not one project"
  fixture_expectation "$db"
  converts=$(candidate_converts "$db")
  if [ "$converts" = true ]; then
    fixture_refusing=$fixture_obsolete_issues
    case_note "the candidate converts this store, so the stops of $fixture_kept are kept by the conversion and reported, not refused"
  fi
  if [ "$fixture_refusing" != '[]' ] || jq -e '. != null and .rows > 0' <<<"$fixture_legacy" >/dev/null; then
    expected=refused
  elif [ "$fixture_reported" -gt 0 ] || { [ "$converts" = true ] && [ "$fixture_kept" != '[]' ]; }; then
    expected=clean
  else
    fail "the readbacks found no row of a condition the command refuses or reports in the restored store"
  fi
  old_versions=$(find "$old_tree/packages/daemon/internal/store/migrations" -maxdepth 1 -name '*.up.sql' -printf '%f\n' | cut -d_ -f1 | sort -u | jq -Rsc 'split("\n") | map(select(. != "") | tonumber)')
  missing=$(sql "$db" "select count(*) from jsonb_array_elements_text('$old_versions'::jsonb) v where v::bigint not in (select version from schema_version)")
  if [ "$missing" = 0 ]; then
    daemon_start old_a old "$project" "$db"
    precheck pre-stop "$db" "$project"
    expect_read pre-stop "$expected" "$db"
    expect_names pre-stop
    check "the old daemon answers health after the precheck" health_answers "$(daemon_port old_a)"
    daemon_stop old_a 0
  else
    case_note "the old daemon would apply $missing migrations to this store before it served, so no precheck ran with it live"
  fi
  precheck post-stop "$db" "$project"
  expect_read post-stop "$expected" "$db"
  expect_names post-stop
  if [ "$expected" = refused ]; then
    boot_refused cand "$project" "$db"
    expect_boot_reason cand post-stop
  else
    state_before=$(readback "schema_version before the candidate's boot" "$db" "$q_schema_state")
    daemon_start cand candidate "$project" "$db"
    state_after=$(readback "schema_version after the candidate's boot" "$db" "$q_schema_state")
    check "the candidate's boot passed the backstop and migrated: schema_version grew" \
      jq -ne --argjson a "$state_before" --argjson b "$state_after" '$b.versions > $a.versions and $b.newest > $a.newest'
    if [ "$converts" = true ]; then
      expect_conversion_kept "$db"
    fi
    daemon_stop cand 0
  fi
}
case_no_fixtures() {
  fail "no workflow-produced dump was given (--fixtures names a directory of <case>.dump files)"
}
server_error_fails() { ! server_error_ok "$@"; }
case_server_error_filter() {
  local name older want body
  while IFS='|' read -r name older want body; do
    mkdir -p "$case_dir/steps/$name"
    printf '%s\n' "$body" >"$case_dir/steps/$name/step.json"
    if [ "$want" = pass ]; then
      check "the server-error check accepts $name (store older than the old commit: $older)" server_error_ok "$name" "$older"
    else
      check "the server-error check refuses $name (store older than the old commit: $older)" server_error_fails "$name" "$older"
    fi
  done <<'ROWS'
no-error|false|pass|{"session":{"errors":[]},"result":{"status":"clean","error":null,"checks":[{"name":"writer_census","status":"clean"},{"name":"legacy_agent_waits","status":"already_applied"},{"name":"obsolete_holds","status":"clean"},{"name":"suspension_preservation","status":"clean"}]}}
legacy-store-schema-error|true|pass|{"session":{"errors":["42703"]},"result":{"status":"refused","error":null,"checks":[{"name":"writer_census","status":"clean"},{"name":"legacy_agent_waits","status":"refused"},{"name":"obsolete_holds","status":"unknown"},{"name":"suspension_preservation","status":"clean"}]}}
schema-error-no-unknown-check|true|fail|{"session":{"errors":["42703"]},"result":{"status":"refused","error":null,"checks":[{"name":"writer_census","status":"clean"},{"name":"legacy_agent_waits","status":"refused"},{"name":"obsolete_holds","status":"clean"},{"name":"suspension_preservation","status":"clean"}]}}
refused-write|true|fail|{"session":{"errors":["25006"]},"result":{"status":"refused","error":null,"checks":[{"name":"writer_census","status":"clean"},{"name":"legacy_agent_waits","status":"refused"},{"name":"obsolete_holds","status":"unknown"},{"name":"suspension_preservation","status":"clean"}]}}
other-sqlstate|true|fail|{"session":{"errors":["XX000"]},"result":{"status":"refused","error":null,"checks":[{"name":"writer_census","status":"clean"},{"name":"legacy_agent_waits","status":"refused"},{"name":"obsolete_holds","status":"unknown"},{"name":"suspension_preservation","status":"clean"}]}}
schema-error-on-a-store-not-older|false|fail|{"session":{"errors":["42703"]},"result":{"status":"unknown","error":"schema","checks":[{"name":"writer_census","status":"clean"},{"name":"legacy_agent_waits","status":"already_applied"},{"name":"obsolete_holds","status":"unknown"},{"name":"suspension_preservation","status":"clean"}]}}
more-errors-than-unknown-checks|true|fail|{"session":{"errors":["42703","42P01"]},"result":{"status":"refused","error":null,"checks":[{"name":"writer_census","status":"clean"},{"name":"legacy_agent_waits","status":"refused"},{"name":"obsolete_holds","status":"unknown"},{"name":"suspension_preservation","status":"clean"}]}}
schema-error-with-another-error-code|true|fail|{"session":{"errors":["42703"]},"result":{"status":"unknown","error":"query","checks":[{"name":"writer_census","status":"clean"},{"name":"legacy_agent_waits","status":"clean"},{"name":"obsolete_holds","status":"unknown"},{"name":"suspension_preservation","status":"clean"}]}}
ROWS
  case_note "each synthetic receipt is steps/<name>/step.json; the filter is server_error_filter, the one the cases use"
}
case_server_error_control() {
  local dump=$fixtures/suspended-claims.dump db project
  [ -n "$fixtures" ] && [ -f "$dump" ] || fail "the control restores suspended-claims.dump, which --fixtures does not hold"
  restore_dump "$dump" db
  project=$(readback "the projects of the restored store's boots" "$db" "select coalesce(string_agg(distinct project, ','), '') from daemon_boot")
  [[ $project =~ ^[A-Z][A-Z0-9]*$ ]] || fail "the restored store's boots name '$project', not one project"
  [ "$(store_level "$db")" = old ] || fail "the restored store is not a store of the old commit, so it cannot show a schema error where the column should exist"
  grep -q 'held_from' "$cand_root/packages/daemon/internal/store/obsolete_holds_precheck.sql" ||
    fail "the candidate's obsolete_holds_precheck.sql reads no held_from, so renaming it plants nothing"
  [ "$(sql "$db" "select count(*) from information_schema.columns where table_schema = 'public' and table_name = 'issues' and column_name = 'held_from'")" = 1 ] ||
    fail "the restored store has no issues.held_from to rename"
  sql "$db" "alter table issues rename column held_from to held_from_renamed_by_the_rig" >/dev/null
  case_note "planted fault: issues.held_from, which obsolete_holds_precheck.sql reads, renamed to held_from_renamed_by_the_rig in this copy of a store of the old commit"
  precheck post-stop "$db" "$project"
  check "the planted rename made the command's session meet a schema error (42703)" step_is post-stop '.session.errors | index("42703") != null'
  check "the command reported a check unknown or uninitialized for it" step_is post-stop 'any(.result.checks[]; .status == "unknown" or .status == "uninitialized")'
  check "the rig's server-error check fails here, on a store of the old commit whose column should exist" server_error_fails post-stop false
  check "the same session would pass if the store were older than the old commit, so only the store's age decides" server_error_ok post-stop true
}
case_unknown_before_refusal() {
  local dump=$fixtures/suspended-claims.dump db project old_versions converts
  [ -n "$fixtures" ] && [ -f "$dump" ] || fail "the case restores suspended-claims.dump, which --fixtures does not hold"
  restore_dump "$dump" db
  project=$(readback "the projects of the restored store's boots" "$db" "select coalesce(string_agg(distinct project, ','), '') from daemon_boot")
  [[ $project =~ ^[A-Z][A-Z0-9]*$ ]] && [ "$project" != OTHER ] || fail "the restored store's boots name '$project', not one project other than OTHER"
  old_versions=$(find "$old_tree/packages/daemon/internal/store/migrations" -maxdepth 1 -name '*.up.sql' -printf '%f\n' | cut -d_ -f1 | sort -u | jq -Rsc 'split("\n") | map(select(. != "") | tonumber)')
  [ "$(sql "$db" "select count(*) from jsonb_array_elements_text('$old_versions'::jsonb) v where v::bigint not in (select version from schema_version)")" = 0 ] ||
    fail "the restored store lacks a migration of the old commit, so an old daemon of OTHER would migrate it first"
  converts=$(candidate_converts "$db")
  if [ "$converts" = true ]; then
    case_note "the candidate converts this store, so suspension_preservation refuses nothing here: the case shows the unknown census beside a check the conversion keeps clean"
    precheck refusal-alone "$db" "$project"
    expect_read refusal-alone clean "$db"
    expect_step refusal-alone "writer_census clean, suspension_preservation clean with the stopped claims reported" \
      '.result.checks[0].status == "clean" and .result.checks[3].status == "clean" and .result.findings == []
       and any(.result.reported[]; .out_of_workflow == false and .rows > 0)'
  else
    precheck refusal-alone "$db" "$project"
    expect_read refusal-alone refused "$db"
    expect_step refusal-alone "writer_census clean, suspension_preservation refused with a finding" \
      '.result.checks[0].status == "clean" and .result.checks[3].status == "refused" and ([.result.findings[] | select(.migration != 0)] | length) > 0'
  fi
  daemon_start old_b old OTHER "$db"
  daemon_stop old_b 0
  readback "the boots after OTHER's old daemon stopped" "$db" "$q_boots" >/dev/null
  precheck unknown-first "$db" "$project"
  expect_read unknown-first unknown "$db"
  if [ "$converts" = true ]; then
    expect_step unknown-first "writer_census unknown with writer_unknown beside a clean suspension_preservation prints unknown and exits 3, with no finding" \
      '.result.checks[0].status == "unknown" and .result.error == "writer_unknown" and .result.checks[3].status == "clean" and .result.status == "unknown" and .exit == 3 and .result.findings == []'
  else
    expect_step unknown-first "an unknown before a refusal: writer_census unknown with writer_unknown and suspension_preservation still refused print unknown and exit 3" \
      '.result.checks[0].status == "unknown" and .result.error == "writer_unknown" and .result.checks[3].status == "refused" and .result.status == "unknown" and .exit == 3'
    check "unknown-first lists the refusal's findings as refusal-alone printed them" \
      jq -ne --slurpfile a "$case_dir/steps/refusal-alone/step.json" --slurpfile b "$case_dir/steps/unknown-first/step.json" \
      '($a[0].result.findings | length) > 0 and $a[0].result.findings == $b[0].result.findings'
  fi
}

case_leak_scan() {
  local n=0 sentinels=0 label value form path seed status=0
  local -a targets=()
  jq -s . "$work/sentinels.jsonl" >"$work/sentinels.json"
  seed=$case_dir/seed
  mkdir -p "$seed" "$case_dir/near-miss"
  while IFS=$'\t' read -r label value; do
    n=$((n + 1))
    printf '%s\n' "$value" >"$seed/$n.plain"
    uri "$value" >"$seed/$n.uri"
    rev <<<"$value" >"$case_dir/near-miss/$n.reversed"
    printf '%s\t%s\n' "$n" "$label" >>"$case_work/seed-labels.tsv"
    sentinels=$n
  done < <(jq -r '.[] | [.label, .value] | @tsv' "$work/sentinels.json")
  check "the scan has sentinels to look for" [ "$n" -gt 0 ]
  python3 "$e2e/store-precheck-leaks.py" --sentinels "$work/sentinels.json" --record "$case_dir/control.json" "$seed"/* || status=$?
  check "the positive control read every seeded file" [ "$status" = 0 ]
  while IFS=$'\t' read -r n label; do
    for form in plain uri; do
      check "the positive control finds sentinel $label in its $form form" \
        jq -e --arg path "$seed/$n.$form" --arg label "$label" 'any(.hits[]; .path == $path and .label == $label)' "$case_dir/control.json"
    done
  done <"$case_work/seed-labels.tsv"
  python3 "$e2e/store-precheck-leaks.py" --sentinels "$work/sentinels.json" --record "$case_dir/near-miss.json" "$case_dir/near-miss"/* || status=$?
  check "the near-miss control (each sentinel reversed) reads every file and finds nothing" \
    jq -e '.scanned == .files and .files > 0 and .hits == []' "$case_dir/near-miss.json"
  jq -s . "$work/scan-targets.jsonl" >"$case_dir/targets.json"
  mapfile -t targets < <(jq -r '.[].path' "$case_dir/targets.json")
  for path in "$evidence_root"/cases/*.json; do
    [ "$path" = "$evidence_root/cases/$case_name.json" ] || targets+=("$path")
  done
  check "the scan has outputs, daemon logs and receipts to read" [ "${#targets[@]}" -gt 0 ]
  status=0
  python3 "$e2e/store-precheck-leaks.py" --sentinels "$work/sentinels.json" --record "$case_dir/scan.json" "${targets[@]}" || status=$?
  check "the scan read every output, daemon log and receipt" jq -e '.unread == [] and .scanned == .files and .files > 0' "$case_dir/scan.json"
  jq --slurpfile scan "$case_dir/scan.json" '
    map(. as $t | . + {hits: [$scan[0].hits[] | select(.path == $t.path) | {label, form, count}]})' \
    "$case_dir/targets.json" >"$case_dir/by-case.json"
  check "no output, daemon log or receipt holds a sentinel" jq -e '.hits == []' "$case_dir/scan.json"
  case_note "$sentinels sentinels, each in every form store-precheck-leaks.py derives; $(jq '.files' "$case_dir/scan.json") files scanned"
}

cold_map=null
if [ -n "$candidate_tree" ]; then
  new_versions=$(find "$candidate_tree/packages/daemon/internal/store/migrations" -maxdepth 1 -name '*.up.sql' -printf '%f\n' |
    cut -d_ -f1 | sort -un | awk -v old="$old_newest" '$1 > old' | jq -Rsc 'split("\n") | map(select(. != "") | tonumber)')
  lossy=$(candidate_lossy)
  if [ "$lossy" != '[]' ]; then
    new_versions=$(jq -nc --argjson all "$new_versions" --argjson lossy "$lossy" '[$all[] | select(. as $v | $lossy | index($v) != null)]')
  fi
  cold_map=$(sql postgres "select json_agg(json_build_object('class', name, 'migration', migration, 'stops', stops) order by ord)
      from (values $(cold_class_values)) as c(ord, name, migration, stops)" |
    jq -c --argjson versions "$new_versions" 'map({key: .class, value: {stops, migration, versions: [.migration | split(" ")[] | split(":")[0] as $s
      | select($s | test("^[0-9]+$")) | [$versions[] | select(tostring | endswith($s))] | select(length == 1) | .[0]]}}) | from_entries')
fi
jq -n --argjson map "$cold_map" '$map' >"$evidence_root/cold-classes.json"
run_case clean case_clean
run_case second-project case_second_project
run_case already-applied case_already_applied
run_case unreachable-proxy case_unreachable_proxy
run_case wrong-password case_wrong_password
run_case missing-file case_missing_file
run_case invocation case_invocation
run_case loopback-proxy case_loopback_proxy
run_case iam-proxy case_iam_proxy
run_case boot-late-finding case_boot_late_finding
run_case boot-late-writer case_boot_late_writer
run_case unknown-before-refusal case_unknown_before_refusal
run_case server-error-filter case_server_error_filter
if [[ ",$only," == *",server-error-control,"* ]]; then
  run_case server-error-control case_server_error_control
fi
dumps=()
[ -z "$fixtures" ] || mapfile -t dumps < <(find "$fixtures" -maxdepth 1 -name '*.dump' | sort)
if [ "${#dumps[@]}" = 0 ]; then
  run_case workflow-stores case_no_fixtures
else
  for dump in "${dumps[@]}"; do
    run_case "fixture-$(basename "$dump" .dump)" case_fixture "$dump"
  done
fi
run_case leak-scan case_leak_scan

running=$(marked_processes "$work" 2>&1) || running="marked_processes could not name the run's processes: $running"
stop_postgres
left=$(marked_processes "$work" 2>&1) || left="marked_processes could not name the run's processes: $left"
jq -Rn --arg running "$running" --arg left "$left" --slurpfile binaries "$evidence_root/binaries.json" '
  {binaries: $binaries[0],
   cases: [inputs | split("\t") | {case: .[0], verdict: .[1], receipt: .[2]}],
   processes_of_the_run_while_the_server_ran: ($running | split("\n") | map(select(. != ""))),
   processes_of_the_run_left: ($left | split("\n") | map(select(. != "")))}' \
  <"$work/verdicts.tsv" >"$evidence_root/summary.json"
cut -f1,2 "$work/verdicts.tsv"
jq -r '"processes of the run: \(.processes_of_the_run_while_the_server_ran | length) while the server ran, \(.processes_of_the_run_left | length) after it stopped"' "$evidence_root/summary.json"
note "evidence: $evidence_root"
jq -e 'all(.cases[]; .verdict == "PASS") and (.cases | length) > 0 and (.processes_of_the_run_while_the_server_ran | length) > 0 and .processes_of_the_run_left == []' \
  "$evidence_root/summary.json" >/dev/null
