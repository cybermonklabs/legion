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
  if [ -n "$case_name" ]; then
    printf '%s' "$*" >"$case_work/fail-reason"
    jq -nc --rawfile what "$case_work/fail-reason" '{status: "unknown", what: $what}' >>"$case_work/checks.jsonl"
  fi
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
cleartext_user="precheck_cleartext_$(hex8)"
printf 'local all %s trust\nlocal all %s trust\nlocal all %s password\nlocal all all scram-sha-256\n' "$superuser" "$iam_user" "$cleartext_user" >"$pg_data/pg_hba.conf"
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
cleartext_password="Cx:$(hex8)@/%$(hex8)"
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
create role "$cleartext_user" login password '$cleartext_password';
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
sentinel cleartext-user "$cleartext_user"
sentinel cleartext-password "$cleartext_password"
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
  (18, 'claim.suspended.kept_phase_task', '258:178 259:33 301:8-10 305:31-33', true),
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
  (46, 'release.queued.teardown', '258:155-159 356:89', false),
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
cold_marks="(select m.*, exists (select 1 from pod_releases p where p.issue_release_id = m.id) as recorded from issue_releases m)"
cold_open_pause_claims="select s.claim from project_pause_stops s join project_pauses p on p.id = s.pause_id where p.ended_at is null"
cold_open_issue="i.issue_state not in ('done', 'verifying') and i.phase not in ('done', 'verifying') and i.status <> 'done'"
cold_claim_named="coalesce(o.payload->>'claim', 'legion-' || c.project || '-' || lower(c.issue) || '-' || c.role) = c.token"
declare -A cold_class_rows=(
  ["claim.suspended.operator"]="select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'operator'"
  ["claim.suspended.controller"]="select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'controller'"
  ["claim.suspended.released_by_open_pause"]="select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'released'
    and c.token in ($cold_open_pause_claims)"
  ["claim.suspended.released_idle"]="select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'released'
    and (c.token in ($cold_open_pause_claims)) is not true"
  ["claim.suspended.project_release"]="select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'project_release'"
  ["claim.suspended.daemon"]="select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'daemon'"
  ["claim.suspended.exit"]="select c.issue from claims c where c.state = 'suspended' and c.suspended_by = 'exit'"
  ["claim.suspended.no_source"]="select c.issue from claims c where c.state = 'suspended'
    and (c.suspended_by in ('operator', 'controller', 'released', 'project_release', 'daemon', 'exit')) is not true"
  ["claim.suspended.kept_phase_task"]="select c.issue from claims c join pending_task_deliveries d on d.claim_token = c.token
    where c.state = 'suspended' and d.phase <> '' and c.suspended_by in ('operator', 'controller', 'released', 'project_release')"
  ["claim.suspended.locator"]="select c.issue from claims c where c.state = 'suspended' and c.locator is not null"
  ["claim.suspended.step_suspended"]="select c.issue from claims c where c.step_suspended"
  ["claim.retired.stop_marked"]="select c.issue from claims c where c.state = 'retired' and c.retired_at_write_mark > 0"
  ["claim.retired.start_outlived"]="select o.issue from outbox o
    join claims c on c.issue = o.issue and c.role = o.payload->>'role' and $cold_claim_named
    where o.kind = 'supervise' and o.payload->>'op' = 'start'
      and c.state = 'retired' and c.retired_at_write_mark > 0 and o.write_mark <= c.retired_at_write_mark"
  ["claim.retired.unmarked"]="select c.issue from claims c where c.state = 'retired' and c.retired_at_write_mark = 0"
  ["claim.launch_uncertain"]="select c.issue from claims c where c.state = 'launch_uncertain'"
  ["pause.open"]="select '' as issue from project_pauses where ended_at is null"
  ["pause.owed_stop"]="select s.issue from project_pause_stops s join project_pauses p on p.id = s.pause_id
    where p.ended_at is null and (s.ended_at is null or s.launch_owed)"
  ["pause.held_wake"]="select r.issue from pod_resumes r where r.pause_id is not null and r.closed_at is null"
  ["pause.pod_hold"]="select h.issue from project_pause_pod_holds h where h.ended_at is null"
  ["pause.replacement_hold"]="select r.issue from pod_replacements r where r.pause_hold_id is not null"
  ["release.idle.uncommitted"]="select m.issue from $cold_marks m where m.kind <> 'unowned' and not m.committed and not m.recorded"
  ["release.idle.uncommitted.start_added"]="select c.issue
    from $cold_marks m join claims c on c.issue = m.issue and c.token = any(m.suspended) join issues i on i.key = c.issue
    where m.kind <> 'unowned' and not m.committed and not m.recorded
      and c.state = 'suspended' and c.suspended_by = 'released'
      and not exists (select 1 from outbox o where o.issue = c.issue and o.kind = 'supervise'
        and o.payload->>'op' = 'start' and o.payload->>'role' = c.role and $cold_claim_named)"
  ["release.idle.uncommitted.rows_deleted"]="select o.issue from outbox o join $cold_marks m on o.issue = m.issue and o.id between m.first_row and m.last_row
    where (o.kind in ('issue_bundle', 'issue_release') or (o.kind = 'supervise' and o.payload->>'op' = 'release'))
      and m.kind <> 'unowned' and not m.committed and not m.recorded"
  ["release.idle.committed"]="select m.issue from $cold_marks m where m.kind <> 'unowned' and m.committed and not m.recorded"
  ["release.idle.recorded"]="select m.issue from $cold_marks m where m.kind <> 'unowned' and m.recorded"
  ["release.unowned"]="select m.issue from $cold_marks m where m.kind = 'unowned'"
  ["release.queued.teardown"]="select o.issue from outbox o where o.kind = 'issue_release'"
  ["release.queued.role_stop"]="select o.issue from outbox o where o.kind = 'supervise' and o.payload->>'op' = 'release'"
  ["release.queued.workspace_check"]="select o.issue from outbox o where o.kind = 'issue_bundle'
    and not coalesce((o.payload->>'close')::boolean, false) and coalesce(jsonb_array_length(o.payload->'closeRoles'), 0) = 0"
  ["release.resume_mark"]="select o.issue from outbox o where o.kind = 'supervise' and o.payload ? 'releaseResume'"
  ["release.history"]="select p.issue from pod_releases p"
  ["release.session_snapshot"]="select m.issue from issue_release_worker_sessions w join issue_releases m on m.id = w.issue_release_id"
  ["release.give_up"]="select g.issue from pod_release_give_ups g"
  ["release.unowned_operator_hold"]="select h.issue from pod_holds h where h.reason = 'unowned_operator_suspended'"
  ["wake.open"]="select r.issue from pod_resumes r where r.pause_id is null and r.closed_at is null"
  ["wake.backstop_armed"]="select b.issue from pod_wake_backstops b where not b.fired"
  ["wake.backstop_start"]="select o.issue from outbox o where o.kind = 'supervise' and o.payload->>'wakeKind' = 'backstop'"
  ["wake.exit_start"]="select o.issue from outbox o where o.kind = 'supervise' and o.payload ? 'exitWake'"
  ["stop.queued_suspend"]="select o.issue from outbox o where o.kind = 'supervise' and o.payload->>'op' = 'suspend'"
  ["wake.listener_report"]="select '' as issue from listener_reports"
  ["hold.person"]="select i.key as issue from issues i
    where $cold_open_issue and i.phase = 'held' and coalesce(i.hold_reason, '') in ('', 'escalated')
    union all
    select t.issue from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation
    where $cold_open_issue and t.state = 'held' and t.hold_reason in ('', 'escalated')"
  ["hold.daemon"]="select i.key as issue from issues i
    where $cold_open_issue and i.phase = 'held' and coalesce(i.hold_reason, '') in ('children', 'plan-sinks')
    union all
    select t.issue from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation
    where $cold_open_issue and t.state = 'held' and t.hold_reason = 'children'"
  ["notice.hold_notices"]="select o.issue from outbox o where o.kind = 'notice' and o.payload->>'kind' in ('resting-root', 'retro-held')"
  ["task.branch_prep"]="select o.issue from outbox o where o.kind = 'task_branch' and coalesce(o.payload->>'readAttestations', '') <> 'true'"
  ["task.git_writes"]="select o.issue from outbox o where o.kind in ('issue_branch', 'task_pull_requests_close', 'task_copy_remove')
    or (o.kind in ('notice', 'controller_notice') and o.payload->>'kind' in ('branch-refused', 'task-join-failed', 'base-merged'))"
  ["task.join_wait"]="select t.issue from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
    where t.state = 'running' and t.step_wait = 'join'"
  ["notice.controller_provider_errors"]="select o.issue from outbox o
    where o.kind = 'controller_notice' and o.payload->>'kind' = 'provider-errors'"
)
mapfile -t cold_class_names < <(cold_class_values | sed -n "s/^ *([0-9][0-9]*, '\([^']*\)'.*/\1/p")
cold_found_sql() {
  local name joint=''
  for name in "${cold_class_names[@]}"; do
    printf "%s  select '%s'::text, q.issue from (\n    %s) q\n" "$joint" "$name" "${cold_class_rows[$name]}"
    joint='  union all
'
  done
}
cold_classes_sql() {
  cat <<SQL
with
found(name, issue) as (
$(cold_found_sql)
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
q_versions_newest="select coalesce(json_agg(version order by applied_at desc, version desc), '[]') from schema_version"

register_database() {
  local database=$1 tag=$2 user=$3 secret=$4
  db_user[$database]=$user
  db_secret[$database]=$secret
  sentinel "database:$case_name:$tag" "$database"
  sentinel "daemon-dsn:$case_name:$tag" "$(daemon_dsn "$database")"
  sentinel "file-dsn:$case_name:$tag" "$(file_dsn "$database" "$secret")"
  mkdir -p "$case_work/dsn"
  dsn_files[$database]=$case_work/dsn/$tag
  (umask 077 && file_dsn "$database" "$secret" >"${dsn_files[$database]}" && printf '\n' >>"${dsn_files[$database]}")
}
new_database() {
  local var=$1 tag=$2 login=${3:-password} database user=$pg_user secret=$pg_password
  [ "$login" = password ] || { user=$iam_user secret=''; }
  database="precheck_${tag//-/_}_$(hex8)"
  sql postgres "create database \"$database\" owner \"$user\"" >/dev/null
  register_database "$database" "$tag" "$user" "$secret"
  printf -v "$var" '%s' "$database"
}
no_session_on() {
  local i
  for ((i = 0; i < 100; i++)); do
    [ "$(sql postgres "select count(*) from pg_stat_activity where datname = '$1'")" = 0 ] && return 0
    sleep 0.2
  done
  return 1
}
copy_database() {
  local var=$1 tag=$2 source=$3 database
  database="precheck_${tag//-/_}_$(hex8)"
  no_session_on "$source" || fail "a session was still connected to the store after 20 seconds, so the rig could not copy it for $tag"
  sql postgres "create database \"$database\" owner \"${db_user[$source]}\" template \"$source\"" >/dev/null
  register_database "$database" "$tag" "${db_user[$source]}" "${db_secret[$source]}"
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
    | ([.result.findings[] | select(.condition as $c | $names | index($c) != null)] | group_by(.condition)
       | map({condition: .[0].condition, rows: (map(.rows) | add), issues: (map(.issues[]) | unique)}))
      == ([$cold[] | select(.stops and ($converts | not) and .in_workflow > 0) | {condition: .class, rows: .in_workflow, issues: (.issues_in | unique)}] | sort_by(.condition))' \
    --argjson cold "$cold" --argjson converts "$converts"
  expect_step "$step" "reported holds each class that never refuses twice, its in-workflow then its out-of-workflow rows, and each refusing class once, its out-of-workflow rows, or twice where the candidate converts the store, all at 0 rows too, with those rows and issues summed over the migrations it is read at, and nothing else" '
    ([.result.reported[]] | group_by(.condition, .out_of_workflow)
      | map({condition: .[0].condition, out_of_workflow: .[0].out_of_workflow, rows: (map(.rows) | add), issues: (map(.issues[]) | unique)}))
      == ([$cold[] | if .stops and ($converts | not) then {condition: .class, out_of_workflow: true, rows: .out_of_workflow, issues: (.issues_out | unique)}
           else ({condition: .class, out_of_workflow: false, rows: .in_workflow, issues: (.issues_in | unique)},
                 {condition: .class, out_of_workflow: true, rows: .out_of_workflow, issues: (.issues_out | unique)}) end]
          | sort_by(.condition, .out_of_workflow))' \
    --argjson cold "$cold" --argjson converts "$converts"
  expect_step "$step" "reported is in order of migration, then of the cold check's classes, then in-workflow before out-of-workflow" '
    ($cold | map(.class)) as $names
    | [.result.reported[] | [.migration, (.condition as $c | $names | index($c)), (if .out_of_workflow then 1 else 0 end)]] as $keys
    | all($keys[]; .[1] != null) and $keys == ($keys | sort)' \
    --argjson cold "$cold"
  if [ "$cold_map" != null ]; then
    expect_step "$step" "each finding and reported entry of a cold-check class names a migration the cold check names for it, or one at which the real migrations take rows of that class from the idle-release-sessions store (effect-classes.json)" '
      all((.result.findings + .result.reported)[] | select($map[.condition] != null);
        .migration as $m | ($map[.condition].versions | index($m) != null) or (($effect[.condition] // []) | index($m) != null))' \
      --argjson map "$cold_map" --argjson effect "$effect_map"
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
daemon_pid() {
  case $1 in
  old_a) printf '%s' "${old_a_pid:-}" ;;
  old_b) printf '%s' "${old_b_pid:-}" ;;
  old_c) printf '%s' "${old_c_pid:-}" ;;
  old_r) printf '%s' "${old_r_pid:-}" ;;
  rel) printf '%s' "${rel_pid:-}" ;;
  cand) printf '%s' "${cand_pid:-}" ;;
  cand_c) printf '%s' "${cand_c_pid:-}" ;;
  cand_b) printf '%s' "${cand_b_pid:-}" ;;
  old_d) printf '%s' "${old_d_pid:-}" ;;
  old_e) printf '%s' "${old_e_pid:-}" ;;
  old_f) printf '%s' "${old_f_pid:-}" ;;
  *) fail "no daemon of the rig is labelled $1" ;;
  esac
}
daemon_port() {
  case $1 in
  old_a) printf '%s' "${old_a_port:-}" ;;
  old_b) printf '%s' "${old_b_port:-}" ;;
  old_c) printf '%s' "${old_c_port:-}" ;;
  old_r) printf '%s' "${old_r_port:-}" ;;
  rel) printf '%s' "${rel_port:-}" ;;
  cand) printf '%s' "${cand_port:-}" ;;
  cand_c) printf '%s' "${cand_c_port:-}" ;;
  cand_b) printf '%s' "${cand_b_port:-}" ;;
  old_d) printf '%s' "${old_d_port:-}" ;;
  old_e) printf '%s' "${old_e_port:-}" ;;
  old_f) printf '%s' "${old_f_port:-}" ;;
  *) fail "no daemon of the rig is labelled $1" ;;
  esac
}
keeper_pid() {
  case $1 in
  old_a) printf '%s' "${old_a_keeper_pid:-}" ;;
  old_b) printf '%s' "${old_b_keeper_pid:-}" ;;
  old_c) printf '%s' "${old_c_keeper_pid:-}" ;;
  old_r) printf '%s' "${old_r_keeper_pid:-}" ;;
  rel) printf '%s' "${rel_keeper_pid:-}" ;;
  cand) printf '%s' "${cand_keeper_pid:-}" ;;
  cand_c) printf '%s' "${cand_c_keeper_pid:-}" ;;
  cand_b) printf '%s' "${cand_b_keeper_pid:-}" ;;
  old_d) printf '%s' "${old_d_keeper_pid:-}" ;;
  old_e) printf '%s' "${old_e_keeper_pid:-}" ;;
  old_f) printf '%s' "${old_f_keeper_pid:-}" ;;
  *) fail "no daemon of the rig is labelled $1" ;;
  esac
}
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
daemon_served() {
  local label=$1 pid port status=0 i
  pid=$(daemon_pid "$label")
  port=$(daemon_port "$label")
  for ((i = 0; i < 120; i++)); do
    health_answers "$port" && return 0
    if ! kill -0 "$pid" 2>/dev/null; then
      wait "$pid" || status=$?
      daemon_finished "$label" "$status"
      case_note "$label exited $status before it served; see $case_dir/logs/$label.log"
      return 1
    fi
    sleep 1
  done
  case_note "$label did not serve within 120 seconds"
  return 1
}
daemon_stop_running() {
  [ -z "$(daemon_pid "$1")" ] || daemon_stop "$1" "$2"
}
stop_keeper() {
  local pid
  pid=$(keeper_pid "$1")
  [ -n "$pid" ] || return 0
  kill -TERM "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
  printf -v "${1}_keeper_pid" '%s' ''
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
  for label in "${rig_session_apps[@]}"; do
    rig_session_end "$label"
  done
  for pid in "${rig_session_pids[@]}"; do
    wait "$pid" 2>/dev/null
  done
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
  if [ -n "$only" ] && [[ ",$only," != *",$1,"* ]]; then return 0; fi
  run_case_now "$@"
}
run_case_now() {
  local name=$1 verdict
  shift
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

rollback_target_probe() {
  local dir module pkg
  dir=$(mktemp -d "$case_work/probe.XXXX")
  module=$(awk '$1 == "module" { print $2; exit }' "$candidate_tree/packages/daemon/go.mod")
  pkg=internal/storeprecheckrigprobe$(hex8)
  cat >"$dir/main.go" <<EOF
package main

import (
	"encoding/json"
	"os"

	"$module/internal/store"
)

func main() {
	if err := json.NewEncoder(os.Stdout).Encode(store.RollbackTargetVersions(store.RollbackTo6ca8f1c4)); err != nil {
		os.Exit(1)
	}
}
EOF
  jq -n --arg disk "$candidate_tree/packages/daemon/$pkg/main.go" --arg backing "$dir/main.go" '{Replace: {($disk): $backing}}' >"$dir/overlay.json"
  go -C "$candidate_tree/packages/daemon" run -trimpath -overlay "$dir/overlay.json" "./$pkg" 2>"$case_dir/rollback-target-probe.err"
}
target_versions_are() {
  jq -ne --arg t "$1" --argjson v "$2" '($t | try fromjson catch null) as $t
    | ($t | type) == "array" and ($v | length) > 0 and ($t | length) == ($v | length) and ($t | sort) == $v'
}
not() { ! "$@"; }
case_clean() {
  local db state_before state_after listed versions target='' after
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
  if [ -n "$candidate_tree" ] && [[ $old_sha == "$rollback_tag"* ]]; then
    versions=$(readback "the versions the old daemon's own migrations recorded on the fresh store" "$db" "$q_versions")
    target=$(rollback_target_probe) || target=''
    jq -nc --arg name "the candidate's store.RollbackTargetVersions(store.RollbackTo6ca8f1c4)" \
      --arg sql "a main package that prints it as JSON, laid into the candidate tree's packages/daemon with go run -overlay (its stderr is rollback-target-probe.err)" \
      --arg result "$target" '{name: $name, sql: $sql, result: ($result | try fromjson catch $result)}' >>"$case_work/readbacks.jsonl"
    check "the candidate's RollbackTargetVersions(RollbackTo6ca8f1c4) holds exactly the versions the old daemon's own migrations recorded on a fresh store, each once" \
      target_versions_are "$target" "$versions"
  else
    case_note "the old commit is not $rollback_tag or no --candidate-tree was given, so RollbackTargetVersions was not read against the store"
  fi
  state_before=$(readback "schema_version before the candidate's boot" "$db" "$q_schema_state")
  daemon_start cand candidate PROOF "$db"
  state_after=$(readback "schema_version after the candidate's boot" "$db" "$q_schema_state")
  check "the candidate migrated: schema_version grew" \
    jq -ne --argjson a "$state_before" --argjson b "$state_after" '$b.versions > $a.versions and $b.newest > $a.newest'
  listed=$(jq -c '[.result.suspension_versions[]?.migration]' "$case_dir/steps/post-stop/step.json")
  check "the candidate's boot applied every version the post-stop precheck listed" \
    [ "$(sql "$db" "select count(*) from schema_version where version in (select jsonb_array_elements_text('$listed'::jsonb)::bigint)")" = "$(jq length <<<"$listed")" ]
  if [ -n "$target" ]; then
    after=$(readback "the versions the store records after the candidate's boot" "$db" "$q_versions")
    check "control: the same comparison fails against the store the candidate migrated" \
      not target_versions_are "$target" "$after"
  fi
  daemon_stop cand 0
}

case_second_project() {
  local db before after recorded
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
  recorded=$(readback "the projects other than PROOF that the store's boots record" "$db" \
    "select coalesce(json_agg(distinct project order by project), '[]') from daemon_boot where project <> 'PROOF'")
  expect_step after-other-stops "a census finding (migration 0) names each project the case left recorded, $recorded, with no issue" '
    [.result.findings[] | select(.migration == 0)] as $census
    | ($recorded | length) > 0 and ($census | length) > 0 and all($census[]; .issues == [])
    and ($recorded - [$census[] | (.projects // [])[]]) == []' --argjson recorded "$recorded"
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

cleartext_file() {
  local name=$1 host=$2 extra=$3 file
  file=$case_work/dsn/$name
  mkdir -p "$case_work/dsn"
  (umask 077 && printf 'postgres://%s@%s:5432/postgres?sslmode=disable%s\n' "$(login_part "$cleartext_user" "$cleartext_password")" "$host" "$extra" >"$file")
  sentinel "file-dsn:$case_name:$name" "$(<"$file")"
  printf '%s' "$file"
}
case_require_auth() {
  local mode host extra step file
  for mode in proxy direct; do
    host=$decoy_host
    [ "$mode" = proxy ] || host=127.0.0.1
    step=$mode-control
    file=$(cleartext_file "$step" "$host" '')
    if [ "$mode" = proxy ]; then precheck_file "$step" "$file" PROOF; else precheck_file "$step" "$file" PROOF control; fi
    expect_step "$step" "the server asked for a clear-text password and let the login in, so the password went to it" \
      '[.proxy.forwarder.connections[] | select(.startup != null) | .authentication] as $a | ($a | length) >= 1 and all($a[]; . == [3, 0])'
    expect_step "$step" "the decoy took no connection" '.proxy.decoy.accepted == 0'
    for extra in '&require_auth=scram-sha-256' '&channel_binding=require'; do
      step=$mode-${extra#&}
      step=${step%%=*}
      file=$(cleartext_file "$step" "$host" "$extra")
      if [ "$mode" = proxy ]; then precheck_file "$step" "$file" PROOF; else precheck_file "$step" "$file" PROOF control; fi
      expect_step "$step" "exits 3 with connect or permission" '.exit == 3 and (.result.error == "connect" or .result.error == "permission") and .stderr == ""'
      expect_step "$step" "the server asked for a clear-text password and got nothing back: no login, no refused password" \
        '[.proxy.forwarder.connections[] | select(.startup != null)] as $c | ($c | length) >= 1
         and all($c[]; .authentication == [3] and (.server_errors | index("28P01")) == null)'
      expect_step "$step" "the decoy took no connection" '.proxy.decoy.accepted == 0'
    done
  done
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
rollback_guide=docs/kubernetes/the-ways-back-a-rollback-runs.md
guide_list=null
pgpass_file() {
  local db=$1 file=$2/pgpass secret=${db_secret[$1]}
  secret=${secret//\\/\\\\}
  secret=${secret//:/\\:}
  (umask 077 && printf '*:*:*:%s:%s\n' "${db_user[$db]}" "$secret" >"$file")
  printf '%s' "$file"
}
login_url() { printf 'postgres://%s@/%s?host=%s' "$(uri "${db_user[$1]}")" "$(uri "$1")" "$(uri "$pg_sock")"; }
guide_rollback_command() {
  local db=$1 tag=$2 label=$3 guide block text pgpass dir status=0 placeholders
  guide=$cand_root/$rollback_guide
  [ -f "$guide" ] || fail "the candidate tree holds no $rollback_guide"
  block=$(awk '
    $0 == "**The command that prints them.**" { heading = 1; next }
    heading && !open && /^\*\*/ { exit }
    heading && !open && /^```sh[ \t]*$/ { open = 1; next }
    open && /^```[ \t]*$/ { closed = 1; exit }
    open { print }
    END { if (!closed) exit 1 }' "$guide") ||
    fail "$rollback_guide holds no fenced sh block under \"The command that prints them.\" before its next heading"
  [[ $tag =~ ^[A-Za-z0-9._/-]+$ ]] || fail "guide_rollback_command: '$tag' is no tag"
  dir=$case_work/guide/$label
  mkdir -p "$dir" "$case_dir/guide"
  pgpass=$(pgpass_file "$db" "$dir")
  [[ $pgpass != *"'"* ]] || fail "the pgpass file's path $pgpass holds a quote"
  text=${block//<tag>/"$tag"}
  text=${text//<pgpass file>/"'$pgpass'"}
  text=${text//<postgres_url>/"$(login_url "$db")"}
  placeholders=$(grep -oE '<[A-Za-z_][A-Za-z_ ]*>' <<<"$text" | sort -u | paste -sd' ' || true)
  [ -z "$placeholders" ] || fail "the guide's command holds a placeholder the rig does not fill: $placeholders"
  printf '%s\n' "$block" >"$case_dir/guide/command.sh"
  printf '%s\n' "$text" >"$dir/command.sh"
  (cd "$cand_root" && env -i PATH="$PATH" HOME="$case_work/home" LANG=C.UTF-8 LEGION_E2E_RUN="$work" sh "$dir/command.sh") \
    >"$case_dir/guide/$label.out" 2>"$case_dir/guide/$label.err" || status=$?
  [ "$status" = 0 ] || fail "the guide's command for $tag exited $status on the store; see $case_dir/guide/$label.err"
  guide_list=$(jq -Rsc '
    sub("\n+$"; "") | if . == "" then [] else split("\n\n") | map(split("\n") as $lines
      | ($lines[0] | [capture("^-- (?<migration>(?<version>[0-9]+)_[^ ]+)(?<none> carries no way back)?$")] | first) as $c
      | if $c == null then {unparsed: $lines[0]}
        else {version: ($c.version | tonumber), migration: $c.migration, way_back: ($c.none == null), block: ($lines[1:] | join("\n"))} end) end' \
    "$case_dir/guide/$label.out")
  ! jq -e 'any(.[]; has("unparsed") or (.way_back and .block == "") or ((.way_back | not) and .block != ""))' <<<"$guide_list" >/dev/null ||
    fail "the guide's command printed an entry the rig cannot read; see $case_dir/guide/$label.out"
  jq -nc --arg name "$label: the guide command's output for $tag" \
    --arg sql "the fenced sh block under \"The command that prints them.\" of the candidate tree's $rollback_guide (guide/command.sh), with <tag> $tag and the store's URL and a pgpass file of its login filled in, run with sh from the candidate tree's root" \
    --argjson result "$(jq -c 'map(del(.block))' <<<"$guide_list")" '{name: $name, sql: $sql, result: $result}' >>"$case_work/readbacks.jsonl"
}
refusal_line() {
  jq -Rnc '[inputs | fromjson? | select(type == "object" and ((.level // "") | ascii_upcase) == "ERROR"
    and .status == "refused" and (.migration | type) == "number")] | last // null' "$case_dir/logs/$1.log"
}
rollback_matches_guide() {
  jq -ne --argjson line "$1" --argjson guide "$guide_list" '
    $line != null and ($line.rollback | type) == "array"
    and ($line.rollback | map({version, migration, way_back: (.action == "way_back")})) == ($guide | map({version, migration, way_back}))
    and all($line.rollback[]; (keys - ["version", "migration", "action", "reason"]) == []
      and if .action == "way_back" then (has("reason") | not)
        else (.action == "standing" or .action == "unknown") and (.reason | type) == "string" and .reason != "" end)'
}
expect_refusal_rollback() {
  local label=$1 db=$2 line=$3 newest target
  newest=$(readback "$label: the versions the store records after the boot, newest first by applied_at" "$db" "$q_versions_newest")
  check "$label: the line's recorded_versions are the store's versions, newest first by applied_at, then by version" \
    jq -ne --argjson line "$line" --argjson newest "$newest" '$line != null and $line.recorded_versions == $newest'
  check "$label: the line carries no ways_back" jq -ne --argjson line "$line" '$line != null and ($line | has("ways_back") | not)'
  [ "$rollback_tag_versions" != null ] ||
    fail "the checkout holds no commit $rollback_tag, so the rig cannot tell whether the store records every version of it"
  target=$(jq -nr --argjson recorded "$newest" --argjson held "$rollback_tag_versions" --arg tag "$rollback_tag" \
    'if ($held - $recorded) == [] then $tag else "" end')
  check "$label: the line's rollback_target is '$target': $rollback_tag where the store records every version of $rollback_tag's tree, and empty otherwise" \
    jq -ne --argjson line "$line" --arg target "$target" '$line != null and $line.rollback_target == $target'
  if [ -z "$target" ]; then
    check "$label: the line's rollback is empty where it names no target" jq -ne --argjson line "$line" '$line != null and $line.rollback == []'
    return 0
  fi
  guide_rollback_command "$db" "$target" "$label"
  check "$label: the line's rollback is the guide command's output for $target: the same versions in the same order, way_back exactly where the guide prints a way back, and standing or unknown with a reason where it prints none" \
    rollback_matches_guide "$line"
}
case_boot_late_writer() {
  local cdb db candidate before after line converts newest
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
  [ "$rollback_tag_versions" != null ] || fail "the checkout holds no commit $rollback_tag, so the guide's command has no tag to read"
  guide_rollback_command "$cdb" "$rollback_tag" control-store
  newest=$(readback "the versions the control store records, newest first by applied_at" "$cdb" "$q_versions_newest")
  check "control: on the store the candidate migrated, the guide's command for $rollback_tag prints each version the store records that $rollback_tag's tree lacks, newest first, and at least one" \
    jq -ne --argjson guide "$guide_list" --argjson newest "$newest" --argjson held "$rollback_tag_versions" \
    '($guide | length) > 0 and ($guide | map(.version)) == ($newest - $held)'
  new_database db store
  daemon_start old_a old PROOF "$db"
  daemon_stop old_a 0
  precheck post-stop "$db" PROOF
  expect_read post-stop clean "$db"
  sql "$db" "update schema_version set applied_at = (select min(applied_at) from schema_version) - interval '1 second'
    where version = (select max(version) from schema_version)" >/dev/null
  case_note "the rig moved schema_version.applied_at of the store's newest version before every other one's, as a store records a late-numbered migration that applied early"
  newest=$(readback "the versions the store records, newest first by applied_at" "$db" "$q_versions_newest")
  before=$(readback "the versions the store records before the candidate's boot" "$db" "$q_versions")
  check "the store's order by applied_at differs from its order by version, so the line's order can be told apart" \
    jq -ne --argjson newest "$newest" --argjson before "$before" '($newest | length) > 1 and $newest != ($before | reverse)'
  converts=$(candidate_converts "$db")
  case_note "the candidate converts this store: $converts; where it does, the census under the conversion's locks refuses before any schema change"
  migration_lock_take "$db"
  boot_launch cand PROOF "$db"
  check "cand: the candidate's boot passed its precheck and waits for the migration lock the rig holds" migration_lock_awaited cand "$db"
  daemon_start old_b old OTHER "$db"
  migration_lock_release
  boot_settle cand "$db"
  after=$(readback "the versions the store records after the candidate's boot" "$db" "$q_versions")
  line=$(refusal_line cand)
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
  check "cand: the line's applied_versions are the versions the boot recorded, in the order it applied them" \
    jq -ne --argjson line "$line" --argjson before "$before" --argjson after "$after" \
    '$line != null and $line.applied_versions == ([$after[] | select(. as $v | $before | index($v) == null)] | sort)'
  check "cand: the line's applied is the number of versions the boot recorded" \
    jq -ne --argjson line "$line" --argjson before "$before" --argjson after "$after" \
    '$line != null and $line.applied == (($after | length) - ($before | length))'
  check "cand: the line's last_applied is the last version the boot applied, or 0 where it applied none" \
    jq -ne --argjson line "$line" '$line != null and $line.last_applied == ($line.applied_versions | last // 0)'
  expect_refusal_rollback cand "$db" "$line"
  check "cand: this boot applied nothing and the store needs no rollback for it: applied_versions and rollback are empty, and the guide's command prints nothing to take back" \
    jq -ne --argjson line "$line" --argjson guide "$guide_list" '$line != null and $line.applied_versions == [] and $line.rollback == [] and $guide == []'
  precheck after-boot "$db" PROOF
  expect_read after-boot refused "$db"
  expect_step after-boot "the writer census finding names OTHER alone" '[.result.findings[] | select(.migration == 0) | .projects] == [["OTHER"]]'
  expect_boot_reason cand after-boot
  check "OTHER's old daemon answers health after the refused boot" health_answers "$(daemon_port old_b)"
  daemon_stop old_b 0
}

rig_session_apps=() rig_session_pids=()
rig_session_start() {
  local app=$1 db=$2 body=$3
  psql -X -q -v ON_ERROR_STOP=1 -h "$pg_sock" -p 5432 -U "$superuser" -d "$db" >"$case_work/session-${#rig_session_pids[@]}.log" 2>&1 <<SQL &
set application_name = '$app';
$body
SQL
  rig_session_pids+=("$!")
  rig_session_apps+=("$app")
}
rig_session_await() {
  local db=$1 app=$2 filter=$3 what=$4 i
  for ((i = 0; i < 100; i++)); do
    [ "$(sql "$db" "select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
      where a.application_name = '$app' and l.granted and $filter")" = 0 ] || { case_note "the rig's session '$app' holds $what"; return 0; }
    sleep 0.2
  done
  fail "the rig's session '$app' did not take $what within 20 seconds"
}
rig_session_end() {
  sql postgres "select count(pg_terminate_backend(pid)) from pg_stat_activity where application_name = '$1'" >/dev/null
}
boot_waits_on_table() {
  local label=$1 db=$2 table=$3 version=$4 pid i
  pid=$(daemon_pid "$label")
  for ((i = 0; i < 600; i++)); do
    kill -0 "$pid" 2>/dev/null || return 1
    [ "$(sql "$db" "select exists (select 1 from pg_locks l where l.locktype = 'relation' and not l.granted
        and l.database = (select oid from pg_database where datname = current_database()) and l.relation = to_regclass('public.$table'))
      and exists (select 1 from schema_version where version = $version)")" != t ] || return 0
    sleep 0.2
  done
  return 1
}
old_cli() {
  local label=$1 step=$2 dir config status=0
  shift 2
  dir=$case_dir/cli/$label
  config=$case_work/$label-cli.yaml
  mkdir -p "$dir"
  if [ ! -f "$config" ]; then
    (umask 077 && { cat "$case_work/$label.yaml"; printf 'postgres_dsn: %s\n' "$(jq -Rn --arg d "$(daemon_dsn "$old_cli_db")" '$d')"; } >"$config")
  fi
  env -i PATH=/usr/bin:/bin HOME="$case_work/$label-home" LANG=C.UTF-8 LEGION_E2E_RUN="$work" \
    "$old_bin/legion" "$@" --config "$config" --operator-token-file "$case_work/$label-token" \
    >"$dir/$step.out" 2>"$dir/$step.err" || status=$?
  scan_target "$label: claims $step" cli-stdout "$status" "$dir/$step.out"
  scan_target "$label: claims $step" cli-stderr "$status" "$dir/$step.err"
  case_note "$label: the old CLI's claims $step exited $status"
  return "$status"
}
old_claim_state() {
  old_cli "$1" "$3" claims list --json --issue PROOF-1 || return 1
  jq -r --arg token "$2" '[.claims[]? | select(.token == $token) | .state] | if length == 1 then .[0] else error("not one claim") end' "$case_dir/cli/$1/$3.out"
}
old_claim_cycle() {
  local label=$1 token state
  old_cli "$label" spawn claims spawn --json --tree PROOF-1 --issue PROOF-1 --role architect || return 1
  token=$(jq -r '(.token // .claim.token // empty)' "$case_dir/cli/$label/spawn.out") && [ -n "$token" ] || return 1
  old_cli "$label" suspend claims suspend --json --wait 60s --claim "$token" || return 1
  state=$(old_claim_state "$label" "$token" after-suspend) || return 1
  case_note "$label: after the suspend the claim is $state"
  [ "$state" = suspended ] || return 1
  old_cli "$label" resume claims resume --json --claim "$token" || return 1
  state=$(old_claim_state "$label" "$token" after-resume) || return 1
  case_note "$label: after the resume the claim is $state"
  [ -n "$state" ] && [ "$state" != suspended ]
}
old_cli_db=''
old_daemon_works() {
  local label=$1 db=$2
  old_cli_db=$db
  daemon_launch "$label" old PROOF "$db"
  daemon_served "$label" && old_claim_cycle "$label"
}
ways_run='[]'
run_ways_back() {
  local db=$1 label=$2 order=$3 skip=$4 dir pgpass n i entry version block status
  dir=$case_work/ways/$label
  mkdir -p "$dir" "$case_dir/ways/$label"
  pgpass=$(pgpass_file "$db" "$dir")
  ways_run='[]'
  n=$(jq length <<<"$guide_list")
  for ((i = 0; i < n; i++)); do
    if [ "$order" = oldest ]; then
      entry=$(jq -c --argjson i "$((n - 1 - i))" '.[$i]' <<<"$guide_list")
    else
      entry=$(jq -c --argjson i "$i" '.[$i]' <<<"$guide_list")
    fi
    jq -e '.way_back' <<<"$entry" >/dev/null || continue
    version=$(jq -r .version <<<"$entry")
    [ "$version" != "$skip" ] || continue
    block=$(jq -r .block <<<"$entry")
    block=${block//<PROJECT>/PROOF}
    ! grep -qE '<[A-Z][A-Z_]*>' <<<"$block" || fail "the way back of $version holds a placeholder the rig does not fill"
    printf '%s\n' "$block" >"$dir/$version.sql"
    status=0
    env -i PATH="$PATH" HOME="$case_work/home" LANG=C.UTF-8 PGPASSFILE="$pgpass" \
      psql "$(login_url "$db")" -X -q -v ON_ERROR_STOP=1 -f "$dir/$version.sql" \
      >"$case_dir/ways/$label/$version.out" 2>"$case_dir/ways/$label/$version.err" || status=$?
    ways_run=$(jq -c --argjson version "$version" --argjson status "$status" '. + [{version: $version, exit: $status}]' <<<"$ways_run")
  done
  jq -nc --arg name "$label: the ways back the guide's command printed, run on a copy of the refused store" \
    --arg sql "each block alone, as the guide's step 5 runs it, with psql -X -v ON_ERROR_STOP=1 as the store's login; order $order$([ "$skip" = 0 ] || printf ', skipping %s' "$skip")" \
    --argjson result "$ways_run" '{name: $name, sql: $sql, result: $result}' >>"$case_work/readbacks.jsonl"
}
apply_versions_on_copy() {
  local db=$1 versions=$2 dir v file
  dir=$cand_root/packages/daemon/internal/store/migrations
  for v in $(jq -r 'sort[]' <<<"$versions"); do
    file=$(find "$dir" -maxdepth 1 -name "${v}_*.up.sql" -print)
    [ -n "$file" ] && [ "$(printf '%s\n' "$file" | wc -l)" = 1 ] || fail "the candidate tree holds no single migration of version $v"
    { printf 'begin;\n'; cat "$file"; printf '\n;\ninsert into schema_version (version) values (%s);\ncommit;\n' "$v"; } |
      oracle_psql -d "$db" >/dev/null 2>"$case_work/apply-versions.err" ||
      fail "the candidate's $(basename "$file") did not apply to the reference store; see $case_work/apply-versions.err"
  done
}
store_versions_are() {
  jq -ne --argjson got "$(readback "$3: the versions the copy records" "$1" "$q_versions")" --argjson want "$2" '$got == $want' >/dev/null
}
q_columns="select coalesce(json_agg(format('%s.%s %s %s', c.relname, a.attname, format_type(a.atttypid, a.atttypmod), a.attnotnull) order by c.relname, a.attnum), '[]')
  from pg_attribute a join pg_class c on c.oid = a.attrelid join pg_namespace n on n.oid = c.relnamespace
  where n.nspname = 'public' and a.attnum > 0 and not a.attisdropped"
q_indexes="select coalesce(json_agg(pg_get_indexdef(i.indexrelid) order by pg_get_indexdef(i.indexrelid)), '[]')
  from pg_index i join pg_class c on c.oid = i.indexrelid join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public'"
q_schema_set=${q_schema_shape/"',' order by c.relname, a.attnum)"/"',' order by c.relname, a.attname)"}
[ "$q_schema_set" != "$q_schema_shape" ] || fail "q_schema_set: the columns' order clause of q_schema_shape was not found"
same_shape() {
  local copy reference reordered
  copy=$(readback "$3: the schema of the copy, its columns as a set" "$1" "$q_schema_set")
  reference=$(readback "$3: the schema of the reference store, its columns as a set" "$2" "$q_schema_set")
  reordered=$(jq -nc --arg name "$3: the columns of the copy and of the reference that differ" --arg sql "$q_columns, on each store, compared" \
    --argjson a "$(sql "$1" "$q_columns")" --argjson b "$(sql "$2" "$q_columns")" '
    def byrel: group_by(split(".")[0]) | map({key: (.[0] | split(".")[0]), value: .}) | from_entries;
    ($a | byrel) as $A | ($b | byrel) as $B
    | {name: $name, sql: $sql, result: {only_copy: ($a - $b), only_reference: ($b - $a),
        reordered: [$A | keys[] | select($A[.] != ($B[.] // []) and ($A[.] | sort) == (($B[.] // []) | sort))
          | {relation: ., copy: $A[.], reference: $B[.]}]}}' | tee -a "$case_work/readbacks.jsonl" | jq -c '[.result.reordered[].relation]')
  [ "$reordered" = '[]' ] || case_note "$3: the copy holds the reference's columns, but the columns of $reordered stand in another order (attnum): a way back that adds back a dropped column adds it last"
  if [ "$copy" != "$reference" ]; then
    jq -nc --arg name "$3: the indexes of the copy and of the reference that differ" --arg sql "$q_indexes, on each store, compared" \
      --argjson a "$(sql "$1" "$q_indexes")" --argjson b "$(sql "$2" "$q_indexes")" \
      '{name: $name, sql: $sql, result: {only_copy: ($a - $b), only_reference: ($b - $a)}}' >>"$case_work/readbacks.jsonl"
    return 1
  fi
}
rolled_back() {
  store_versions_are "$1" "$3" "$4" && same_shape "$1" "$2" "$4"
}
pause_app='store-precheck rig: pod_resumes lock'
other_app='legion OTHER boot 9 pid 9 host rig'
case_boot_refused_mid_run() {
  local migrations dropped pause next below candidate old_versions db ref before after first second noway expected
  local way order skip d_order=pass e_order=pass d_skip=pass e_skip=pass
  migrations=$cand_root/packages/daemon/internal/store/migrations
  [ "$rollback_tag_versions" != null ] && [[ $old_sha == "$rollback_tag"* ]] ||
    fail "the case needs --old-commit $rollback_tag, the release the refusal names as its target"
  dropped=$(find "$migrations" -maxdepth 1 -name '*_idle_release_removed.up.sql' -printf '%f\n')
  [[ $dropped =~ ^[0-9]{14}_[a-z_]+\.up\.sql$ ]] || fail "the candidate tree holds no single *_idle_release_removed.up.sql"
  grep -qx 'drop table if exists pod_resumes;' "$migrations/$dropped" ||
    fail "the candidate's $dropped drops no pod_resumes, so a lock on that table does not pause it"
  pause=${dropped%%_*}
  candidate=$(find "$migrations" -maxdepth 1 -name '*.up.sql' -printf '%f\n' | cut -d_ -f1 | sort -un | jq -Rsc 'split("\n") | map(select(. != "") | tonumber)')
  below=$(jq -n --argjson c "$candidate" --argjson v "$pause" '[$c[] | select(. < $v)] | max')
  next=$(jq -n --argjson c "$candidate" --argjson v "$pause" '[$c[] | select(. > $v)] | min')
  old_versions=$(find "$old_tree/packages/daemon/internal/store/migrations" -maxdepth 1 -name '*.up.sql' -printf '%f\n' | cut -d_ -f1 | sort -un | jq -Rsc 'split("\n") | map(select(. != "") | tonumber)')
  new_database db store
  daemon_start old_a old PROOF "$db"
  daemon_stop old_a 0
  precheck post-stop "$db" PROOF
  expect_read post-stop clean "$db"
  copy_database ref reference "$db"
  before=$(readback "the versions the store records before the candidate's boot" "$db" "$q_versions")
  rig_session_start "$pause_app" "$db" "begin; lock table pod_resumes in access share mode; select pg_sleep(3600);"
  rig_session_await "$db" "$pause_app" "l.locktype = 'relation' and l.relation = 'public.pod_resumes'::regclass" "an access share lock on pod_resumes"
  boot_launch cand PROOF "$db"
  boot_waits_on_table cand "$db" pod_resumes "$below" ||
    fail "cand did not come to wait for pod_resumes, which $dropped drops, with $below recorded"
  case_note "cand applied the candidate versions through $below and waits inside $dropped for the rig's lock on pod_resumes"
  rig_session_start "$other_app" "$db" "select pg_advisory_lock(hashtextextended('legion.daemon:OTHER', 0)); select pg_sleep(3600);"
  rig_session_await "$db" "$other_app" "l.locktype = 'advisory'" "OTHER's hold key"
  rig_session_end "$pause_app"
  boot_settle cand "$db"
  after=$(readback "the versions the store records after the candidate's boot" "$db" "$q_versions")
  first=$(refusal_line cand)
  case_note "cand: the boot's refusal line: $first"
  check "cand: the refusal came from the transaction of $next, the candidate version after $pause" \
    jq -ne --argjson line "$first" --argjson next "$next" '$line != null and $line.migration == $next'
  check "cand: the boot recorded $pause and each candidate version below it that the store lacked, and nothing above it" \
    jq -ne --argjson before "$before" --argjson after "$after" --argjson c "$candidate" --argjson v "$pause" \
    '$after != $before and $after == ($before + [$c[] | select(. <= $v)] | unique)'
  check "cand: the line's applied_versions are the versions the boot recorded, in the order it applied them, the last of them $pause" \
    jq -ne --argjson line "$first" --argjson before "$before" --argjson after "$after" --argjson v "$pause" \
    '$line != null and $line.applied_versions == ($after - $before) and ($line.applied_versions | last) == $v'
  expect_refusal_rollback cand "$db" "$first"
  check "(a) the guide's command prints each version this boot applied, and nothing else, for the store records no other version $rollback_tag lacks" \
    jq -ne --argjson line "$first" --argjson guide "$guide_list" \
    '$line != null and ($guide | length) > 0 and ($guide | map(.version) | sort) == ($line.applied_versions | sort)'
  boot_refused cand_b PROOF "$db"
  second=$(refusal_line cand_b)
  case_note "cand_b: the second boot's refusal line: $second"
  check "(b) cand_b: a second boot refuses with applied_versions [] and the first boot's rollback_target and rollback" \
    jq -ne --argjson first "$first" --argjson second "$second" \
    '$first != null and $second != null and $second.applied_versions == [] and ($first.rollback | length) > 0
     and $second.rollback_target == $first.rollback_target and $second.rollback == $first.rollback'
  rig_session_end "$other_app"
  noway=$(jq -c '[.[] | select(.way_back | not) | .version]' <<<"$guide_list")
  expected=$(jq -nc --argjson old "$old_versions" --argjson noway "$noway" '$old + $noway | unique')
  case_note "the guide printed $(jq length <<<"$guide_list") versions to take back, $(jq length <<<"$noway") of them with no way back ($noway)"
  copy_database way rolled-back "$db"
  run_ways_back "$way" newest-first newest 0
  check "(c) with every daemon stopped, each way back the guide printed ran on a template copy of the store, newest first, with no error" \
    jq -ne --argjson ran "$ways_run" --argjson guide "$guide_list" \
    '($ran | length) > 0 and ($ran | map(.version)) == [$guide[] | select(.way_back) | .version] and all($ran[]; .exit == 0)'
  apply_versions_on_copy "$ref" "$noway"
  check "(d) the copy records the old commit's versions and each version the guide printed as carrying no way back, and nothing else" \
    store_versions_are "$way" "$expected" "(d)"
  check "(d) the reference, a fresh store of the old commit with only those migrations' files applied, records the same versions" \
    store_versions_are "$ref" "$expected" "(d) reference"
  check "(d) the copy's schema is that of the reference: relations, columns as a set (name, type, not null), indexes, constraints, functions and triggers" same_shape "$way" "$ref" "(d)"
  if old_daemon_works old_d "$way"; then
    record_check pass "(e) the old daemon boots on the copy, answers health, and its CLI spawns, suspends and resumes a claim"
    check "(e) each rollback entry the guide prints with no way back is standing, as the old daemon runs with that version recorded" \
      jq -ne --argjson line "$first" '$line != null and all($line.rollback[] | select(.action != "way_back"); .action == "standing")'
  else
    record_check fail "(e) the old daemon boots on the copy, answers health, and its CLI spawns, suspends and resumes a claim"
  fi
  daemon_stop_running old_d 0
  copy_database order oldest-first "$db"
  run_ways_back "$order" oldest-first oldest 0
  rolled_back "$order" "$ref" "$expected" "control oldest-first" || d_order=fail
  if [ "$d_order" = pass ]; then
    old_daemon_works old_e "$order" || e_order=fail
    daemon_stop_running old_e 0
  fi
  case_note "control oldest-first: ways back $ways_run, (d) $d_order, (e) $([ "$d_order" = fail ] && echo 'not run' || echo "$e_order")"
  check "control: on a copy whose ways back ran oldest first, (d) or (e) fails" [ "$d_order" = fail ] || [ "$e_order" = fail ]
  copy_database skip "without-$pause" "$db"
  run_ways_back "$skip" "without-$pause" newest "$pause"
  rolled_back "$skip" "$ref" "$expected" "control without $pause" || d_skip=fail
  old_daemon_works old_f "$skip" || e_skip=fail
  daemon_stop_running old_f 0
  case_note "control without the way back of $pause: ways back $ways_run, (d) $d_skip, (e) $e_skip"
  check "control: on a copy whose way back of $pause was skipped, (d) or (e) fails" [ "$d_skip" = fail ] || [ "$e_skip" = fail ]
  if [ "$e_skip" = pass ]; then
    case_note "UNKNOWN: (e) passed on the copy that still records $pause, so the old daemon's probe cannot see that version; only (d) can fail there"
  fi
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
oracle_copy() {
  local db=$1 var=$2 label=$3 copy_name
  copy_name="precheck_oracle_$(hex8)"
  sentinel "database:$case_name:$label" "$copy_name"
  no_session_on "$db" || fail "a session was still connected to the store after 20 seconds, so the $label could not copy it"
  sql postgres "create database \"$copy_name\" template \"$db\"" >/dev/null
  printf -v "$var" '%s' "$copy_name"
}
pending_applied=0
apply_pending_on_copy() {
  local scratch=$1 below=$2 after=${3:-} dir name v
  local -A recorded=()
  dir=$cand_root/packages/daemon/internal/store/migrations
  pending_applied=0
  for v in $(sql "$scratch" "select version from schema_version"); do recorded[$v]=1; done
  while IFS= read -r name; do
    v=$((10#${name%%_*}))
    [ -z "$below" ] || [ "$v" -lt "$below" ] || break
    [ -z "${recorded[$v]:-}" ] || continue
    { printf 'begin;\n'; cat "$dir/$name"; printf '\n;\ninsert into schema_version (version) values (%s);\ncommit;\n' "$v"; } |
      oracle_psql -d "$scratch" >/dev/null 2>"$case_work/apply-pending.err" ||
      fail "the candidate's $name did not apply to a copy of the store after the $pending_applied earlier candidate migrations it did not record; see $case_work/apply-pending.err"
    pending_applied=$((pending_applied + 1))
    [ -z "$after" ] || "$after" "$scratch" "$v" </dev/null
  done < <(find "$dir" -maxdepth 1 -name '*.up.sql' -printf '%f\n' | sort -t_ -k1,1n)
}
effect_read() {
  local scratch=$1 class=$2 status=0
  oracle_psql -d "$scratch" -At -c '\set VERBOSITY verbose' \
    -c "select coalesce(json_object_agg(g.issue, g.n), '{}') from (select coalesce(q.issue, '') as issue, count(*) as n from (${cold_class_rows[$class]}) q group by 1) g" \
    2>"$case_work/effect-read.err" || status=$?
  [ "$status" != 0 ] || return 0
  if grep -qE '^ERROR:  (42P01|42703):' "$case_work/effect-read.err"; then
    printf 'null\n'
    return 0
  fi
  fail "the predicate of $class failed on a copy of the store with an error that is no missing table or column; see $case_work/effect-read.err"
}
effect_classes=() effect_first=() effect_last=() effect_taken='[]' effect_measured=null
effect_after_version() {
  local scratch=$1 version=$2 i now
  for ((i = 0; i < ${#effect_classes[@]}; i++)); do
    now=$(effect_read "$scratch" "${effect_classes[$i]}")
    effect_taken=$(jq -c --arg class "${effect_classes[$i]}" --argjson version "$version" --argjson last "${effect_last[$i]}" --argjson now "$now" '
      [($last // {}) | to_entries[] | {issue: .key, rows: (.value - (($now // {})[.key] // 0))} | select(.rows > 0)] as $t
      | if $t == [] then . else . + [{class: $class, migration: $version, rows: ($t | map(.rows) | add),
          issues: ([$t[].issue | select(. != "")] | unique)}] end' <<<"$effect_taken")
    effect_last[i]=$now
  done
}
class_effect_oracle() {
  local db=$1 scratch class now i
  shift
  effect_classes=("$@") effect_first=() effect_last=() effect_taken='[]' effect_measured=null
  [ "${#effect_classes[@]}" -gt 0 ] || fail "class_effect_oracle was given no class"
  oracle_copy "$db" scratch effect-oracle
  for class in "${effect_classes[@]}"; do
    [ -n "${cold_class_rows[$class]:-}" ] || fail "class_effect_oracle: the cold check has no class $class"
    now=$(effect_read "$scratch" "$class")
    effect_first+=("$now")
  done
  effect_last=("${effect_first[@]}")
  apply_pending_on_copy "$scratch" '' effect_after_version
  sql postgres "drop database \"$scratch\"" >/dev/null
  effect_measured=$(for ((i = 0; i < ${#effect_classes[@]}; i++)); do
    jq -nc --arg class "${effect_classes[$i]}" --argjson first "${effect_first[$i]}" --argjson last "${effect_last[$i]}" '
      def tally: (. // {}) as $m | {rows: ([$m[]] | add // 0), issues: ([$m | keys[] | select(. != "")] | unique)};
      {class: $class} + ($first | tally) + {left: ($last | tally)}'
  done | jq -sc --argjson taken "$effect_taken" --argjson applied "$pending_applied" '
    {applied: $applied, classes: (map(. as $c | {key: .class, value: {rows, issues, left,
      taken: [$taken[] | select(.class == $c.class) | {migration, rows, issues}]}}) | from_entries)}')
  jq -nc --arg name "the rows of each cold-check class that each candidate migration the store does not record takes, on a copy of the store" \
    --arg sql "$cold_shown, read on a copy of the store (create database … template) before and after each candidate migration it does not record, applied in version order, each in its own transaction with its schema_version row; a row of a class that leaves its predicate is taken by that migration, and where the predicate meets SQLSTATE 42P01 or 42703 every row left is" \
    --argjson result "$effect_measured" '{name: $name, sql: $sql, result: $result}' >>"$case_work/readbacks.jsonl"
}
legacy_wait_oracle() {
  local db=$1 file=$2 version scratch status row found='[]' i
  version=$(basename "$file" | cut -d_ -f1)
  oracle_copy "$db" scratch legacy-oracle
  apply_pending_on_copy "$scratch" "$version"
  for ((i = 0; ; i++)); do
    [ "$i" -lt 1000 ] || fail "the candidate's $(basename "$file") stopped at 1000 rows of a copy of the store and the oracle gave up"
    status=0
    { printf '\\set VERBOSITY verbose\nbegin;\n'; cat "$file"; printf '\n;\nrollback;\n'; } |
      oracle_psql -d "$scratch" >/dev/null 2>"$case_work/legacy-oracle.err" || status=$?
    [ "$status" != 0 ] || break
    row=$(jq -Rsc 'capture("ERROR:  P0001: [^:]*: issue (?<issue>[^,]+), task (?<task>.+), generation (?<generation>[0-9]+), place") | .generation |= tonumber' "$case_work/legacy-oracle.err") ||
      fail "the candidate's $(basename "$file") stopped on a copy of the store at something other than its raise; see $case_work/legacy-oracle.err"
    [ -n "$row" ] ||
      fail "the candidate's $(basename "$file") stopped on a copy of the store at something other than its raise; see $case_work/legacy-oracle.err"
    ! jq -e --argjson row "$row" 'any(.[]; . == $row)' <<<"$found" >/dev/null ||
      fail "the candidate's $(basename "$file") stopped twice at the same row, so clearing the row's wait in the copy did not move it on; see $case_work/legacy-oracle.err"
    found=$(jq -c --argjson row "$row" '. + [$row]' <<<"$found")
    jq -r --arg q "'" 'def lit: $q + gsub($q; $q + $q) + $q;
      "update plan_tasks set step_wait = \($q + $q), step_wait_since = null where issue = \(.issue | lit) and task = \(.task | lit) and generation = \(.generation);"' <<<"$row" |
      oracle_psql -d "$scratch" >/dev/null
  done
  sql postgres "drop database \"$scratch\"" >/dev/null
  jq -nc --arg name "the rows the candidate's $(basename "$file") stops at on a copy of the store" \
    --arg sql "the candidate's packages/daemon/internal/store/migrations/$(basename "$file"), in a transaction rolled back, on a copy of the store that the candidate's $pending_applied earlier migrations it does not record were applied to; run again after clearing the wait of each row it stopped at in the copy, until it stops at none" \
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
effect_fixture=idle-release-sessions
classes_with_rows() {
  local step=$1 db=$2 cold
  cold=$(readback "$step: the cold upgrade check's classes, for the effect oracle" "$db" "$(cold_classes_sql)" "$cold_shown")
  jq -r '.[] | select(.rows > 0) | .class' <<<"$cold"
}
expect_effect() {
  local step=$1 db=$2
  local -a classes=()
  mapfile -t classes < <(classes_with_rows "$step" "$db")
  [ "${#classes[@]}" -gt 0 ] || fail "$step: the store holds no row of a cold-check class, so the effect oracle has nothing to measure"
  class_effect_oracle "$db" "${classes[@]}"
  check "$step: the effect oracle applied at least one candidate migration the store does not record" [ "$pending_applied" -gt 0 ]
  expect_step "$step" "each finding and reported entry of a class with rows, its rows and issues summed over the workflow split, holds what the real migrations take of that class at its migration" '
    [(.result.findings + .result.reported)[] | select($m.classes[.condition] != null)] | group_by([.condition, .migration])
    | length > 0 and all(.[]; .[0].condition as $c | .[0].migration as $v
        | {rows: (map(.rows) | add), issues: (map(.issues[]) | unique)}
          == ([$m.classes[$c].taken[] | select(.migration == $v) | {rows, issues}] | first // {rows: 0, issues: []}))' \
    --argjson m "$effect_measured"
  expect_step "$step" "each migration at which the real migrations take rows of a class has an entry of that class" '
    [(.result.findings + .result.reported)[] | [.condition, .migration]] as $named
    | all($m.classes | to_entries[] | .key as $c | .value.taken[] | [$c, .migration]; . as $p | any($named[]; . == $p))' \
    --argjson m "$effect_measured"
}
case_effect_map() {
  local dump=$fixtures/$effect_fixture.dump db
  local -a classes=()
  [ -n "$fixtures" ] && [ -f "$dump" ] ||
    fail "--fixtures holds no $effect_fixture.dump, so effect-classes.json names no migration a class is taken at"
  restore_dump "$dump" db
  [ "$(store_level "$db")" = old ] || fail "the restored $effect_fixture.dump is not a store of the old commit"
  check "the store holds a session snapshot under an idle release that neither committed nor recorded its teardown, and one under a committed release" \
    [ "$(readback "the session snapshots under an uncommitted unrecorded idle release, and under a committed one" "$db" \
      "select exists (select 1 from issue_release_worker_sessions w join issue_releases m on m.id = w.issue_release_id
          where m.kind <> 'unowned' and not m.committed and not exists (select 1 from pod_releases p where p.issue_release_id = m.id))
        and exists (select 1 from issue_release_worker_sessions w join issue_releases m on m.id = w.issue_release_id where m.committed)")" = t ]
  mapfile -t classes < <(classes_with_rows effect-map "$db")
  [ "${#classes[@]}" -gt 0 ] || fail "the restored $effect_fixture.dump holds no row of a cold-check class"
  class_effect_oracle "$db" "${classes[@]}"
  jq -n --arg fixture "$effect_fixture.dump" --arg sha "$(sha256 "$dump")" --argjson measured "$effect_measured" '
    {fixture: $fixture, sha256: $sha, measured: $measured,
     map: ($measured.classes | with_entries(.value |= [.taken[].migration]) | with_entries(select(.value != [])))}' \
    >"$evidence_root/effect-classes.json"
  check "the oracle applied at least one candidate migration the store does not record" [ "$pending_applied" -gt 0 ]
  check "the map names at least one class and a migration that takes its rows" jq -e '.map != {}' "$evidence_root/effect-classes.json"
  case_note "effect-classes.json: $(jq -c '.map' "$evidence_root/effect-classes.json")"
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
  if [ "$(basename "$dump" .dump)" = "$effect_fixture" ]; then
    expect_effect post-stop "$db"
  fi
  if [ "$expected" = refused ]; then
    boot_refused cand "$project" "$db"
    expect_boot_reason cand post-stop
    expect_refusal_rollback cand "$db" "$(refusal_line cand)"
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
    expect_step unknown-first "writer_census unknown with writer_unknown beside a clean suspension_preservation prints unknown and exits 3, with no finding beside the census findings (migration 0)" \
      '.result.checks[0].status == "unknown" and .result.error == "writer_unknown" and .result.checks[3].status == "clean" and .result.status == "unknown" and .exit == 3
       and [.result.findings[] | select(.migration != 0)] == []'
  else
    expect_step unknown-first "an unknown before a refusal: writer_census unknown with writer_unknown and suspension_preservation still refused print unknown and exit 3" \
      '.result.checks[0].status == "unknown" and .result.error == "writer_unknown" and .result.checks[3].status == "refused" and .result.status == "unknown" and .exit == 3'
    check "unknown-first lists the refusal's findings as refusal-alone printed them, beside the census findings (migration 0) it adds" \
      jq -ne --slurpfile a "$case_dir/steps/refusal-alone/step.json" --slurpfile b "$case_dir/steps/unknown-first/step.json" \
      '($a[0].result.findings | length) > 0 and $a[0].result.findings == [$b[0].result.findings[] | select(.migration != 0)]'
  fi
  expect_step unknown-first "a census finding (migration 0) names OTHER, the project the case left recorded with no daemon holding its key" \
    'any(.result.findings[]; .migration == 0 and ((.projects // []) | index("OTHER")) != null)'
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

[ "${#cold_class_names[@]}" -gt 0 ] || fail "cold_class_values names no class"
for name in "${cold_class_names[@]}"; do
  [ -n "${cold_class_rows[$name]:-}" ] || fail "the cold check's class $name has no predicate in cold_class_rows"
done
[ "${#cold_class_rows[@]}" = "${#cold_class_names[@]}" ] || fail "cold_class_rows holds a predicate of a class cold_class_values does not list"
rollback_tag=6ca8f1c4
rollback_tag_versions=null
if git -C "$root" rev-parse -q --verify "$rollback_tag^{commit}" >/dev/null; then
  rollback_tag_versions=$(git -C "$root" ls-tree -r --name-only "$rollback_tag" -- packages/daemon/internal/store/migrations |
    sed -n 's|.*/0*\([1-9][0-9]*\)_[^/]*\.up\.sql$|\1|p' | sort -un | jq -Rsc 'split("\n") | map(select(. != "") | tonumber)')
fi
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
effect_map_wanted() {
  local name
  [ -n "$only" ] || return 0
  for name in ${only//,/ }; do
    case $name in
      unreachable-proxy | wrong-password | missing-file | invocation | require-auth | server-error-filter | leak-scan) ;;
      *) return 0 ;;
    esac
  done
  return 1
}
jq -n '{fixture: null, measured: null, map: {}}' >"$evidence_root/effect-classes.json"
if [ -n "$candidate_tree" ] && effect_map_wanted; then
  run_case_now effect-map case_effect_map
fi
effect_map=$(jq -c '.map' "$evidence_root/effect-classes.json")
run_case clean case_clean
run_case second-project case_second_project
run_case already-applied case_already_applied
run_case unreachable-proxy case_unreachable_proxy
run_case wrong-password case_wrong_password
run_case missing-file case_missing_file
run_case invocation case_invocation
run_case loopback-proxy case_loopback_proxy
run_case iam-proxy case_iam_proxy
run_case require-auth case_require_auth
run_case boot-late-finding case_boot_late_finding
run_case boot-late-writer case_boot_late_writer
run_case boot-refused-mid-run case_boot_refused_mid_run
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
