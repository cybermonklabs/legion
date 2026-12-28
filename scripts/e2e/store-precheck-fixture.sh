#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
drivers=$root/scripts/e2e/store-precheck-fixtures
script_sha256=$(sha256sum "$0" | cut -d' ' -f1)
invocation=$(printf '%q ' "$0" "$@")
invocation=${invocation% }
fixture_usage() {
  echo 'usage: store-precheck-fixture.sh <case> --out <dir> [--work <dir>] [--readback <file>] [--pg-bin <dir>]' >&2
  echo "cases: $(cd "$drivers" && find . -maxdepth 1 -name '*.go.in' -printf '%f\n' | sed 's/\.go\.in$//' | sort | paste -sd' ')" >&2
  exit 2
}
[ "$#" -ge 1 ] || fixture_usage
case_name=$1
shift
out='' work_parent='' previous_readback='' pg_bin=''
while [ "$#" -gt 0 ]; do
  [ "$#" -ge 2 ] || fixture_usage
  case "$1" in
    --out) out=$2 ;;
    --work) work_parent=$2 ;;
    --readback) previous_readback=$2 ;;
    --pg-bin) pg_bin=$2 ;;
    *) fixture_usage ;;
  esac
  shift 2
done
[ -n "$out" ] || fixture_usage

predecessor=6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865
release='' cli=false
case $case_name in
  suspended-claims) commit=$predecessor package=internal/daemon test=TestFixtureSuspendedClaims project=PROOF cli=true ;;
  stopped-claim) commit=$predecessor package=internal/daemon test=TestFixtureStoppedClaim project=PROOF cli=true ;;
  reported-only) commit=$predecessor package=internal/daemon test=TestFixtureReportedOnly project=PROOF ;;
  idle-release-sessions) commit=$predecessor package=internal/daemon test=TestFixtureIdleReleaseSessions project=PROOF ;;
  kept-phase-task) commit=$predecessor package=internal/daemon test=TestFixtureKeptPhaseTask project=PROOF cli=true ;;
  obsolete-holds) commit=$predecessor package=internal/workflow test=TestFixtureObsoleteHolds project=LEGION ;;
  legacy-wait)
    commit=dd5508d202dce3d0782e839fb890034344a4cb1e package=internal/workflow test=TestFixtureLegacyWait project=LEGION
    release=legion-v26.111.1
    ;;
  *) fixture_usage ;;
esac
driver=$drivers/$case_name.go.in
shared=$drivers/shared/fixture_dump.go.in
[ -f "$driver" ] || { echo "store-precheck-fixture.sh: no driver $driver" >&2; exit 2; }
[ -f "$shared" ] || { echo "store-precheck-fixture.sh: no shared driver file $shared" >&2; exit 2; }
package_clause=$(sed -n '1{/^package [a-z][a-z0-9_]*$/p;}' "$driver")
[ -n "$package_clause" ] || { echo "store-precheck-fixture.sh: the first line of $driver is no package clause" >&2; exit 2; }

for tool in go git tar jq sha256sum; do
  command -v "$tool" >/dev/null || { echo "store-precheck-fixture.sh: $tool is required" >&2; exit 2; }
done
if [ -z "$pg_bin" ]; then
  if command -v initdb >/dev/null; then
    pg_bin=$(dirname "$(command -v initdb)")
  elif command -v pg_config >/dev/null; then
    pg_bin=$(pg_config --bindir)
  else
    echo 'store-precheck-fixture.sh: no initdb on PATH; name the PostgreSQL 18 bin directory with --pg-bin' >&2
    exit 2
  fi
fi
for tool in initdb pg_ctl postgres psql pg_dump pg_restore; do
  [ -x "$pg_bin/$tool" ] || { echo "store-precheck-fixture.sh: $pg_bin holds no $tool" >&2; exit 2; }
done
pg_major=$("$pg_bin/postgres" --version | sed -E 's/.* ([0-9]+)(\.[0-9]+)*.*/\1/')
[ "$pg_major" = 18 ] || { echo "store-precheck-fixture.sh: $pg_bin/postgres is PostgreSQL $pg_major, not 18" >&2; exit 2; }
git -C "$root" cat-file -e "$commit^{commit}" 2>/dev/null ||
  { echo "store-precheck-fixture.sh: the checkout at $root does not hold $commit" >&2; exit 2; }
if [ -n "$release" ]; then
  tagged=$(git -C "$root" rev-parse --verify --quiet "refs/tags/$release^{commit}" || true)
  [ -z "$tagged" ] || [ "$tagged" = "$commit" ] ||
    { echo "store-precheck-fixture.sh: the tag $release names $tagged, not $commit" >&2; exit 2; }
fi
mkdir -p "$out"
out=$(cd "$out" && pwd)
if [ -z "$previous_readback" ] && [ -f "$out/$case_name.readback.json" ]; then
  previous_readback=$out/$case_name.readback.json
fi
if [ -n "$previous_readback" ]; then
  previous_readback=$(cd "$(dirname "$previous_readback")" 2>/dev/null && pwd)/$(basename "$previous_readback")
  jq -e '.readback | type == "object"' "$previous_readback" >/dev/null 2>&1 ||
    { echo "store-precheck-fixture.sh: $previous_readback holds no readback to compare with" >&2; exit 2; }
fi
work_parent=$(cd "${work_parent:-$out}" 2>/dev/null && pwd) ||
  { echo "store-precheck-fixture.sh: --work names no directory: $work_parent" >&2; exit 2; }

work=$(mktemp -d "$work_parent/store-precheck-fixture.XXXXXXXX")
pg_data=$work/pg
pg_sock=$work/s
pg_pid='' pg_start=''
fixture_note() { printf 'store-precheck-fixture.sh: %s\n' "$1" >&2; }
fixture_fail() {
  fixture_note "FAIL: $1"
  exit 1
}
# shellcheck source-path=SCRIPTDIR source=lib/process-tree.sh
. "$root/scripts/e2e/lib/process-tree.sh"
fixture_stop_postgres() {
  local i
  [ -n "$pg_pid" ] || return 0
  "$pg_bin/pg_ctl" --pgdata "$pg_data" --mode fast --wait --timeout 60 stop >/dev/null 2>&1 || true
  for ((i = 0; i < 100; i++)); do
    [ "$(proc_start "$pg_pid")" = "$pg_start" ] || break
    sleep 0.2
  done
  if [ "$(proc_start "$pg_pid")" = "$pg_start" ]; then
    kill -KILL "$pg_pid" 2>/dev/null || true
  fi
  pg_pid=''
}
fixture_cleanup() {
  local status=$?
  trap - EXIT
  set +e
  fixture_stop_postgres
  rm -rf -- "$work"
  exit "$status"
}
trap fixture_cleanup EXIT
fixture_sha256() { sha256sum "$1" | cut -d' ' -f1; }
fixture_now() { date -u +%Y-%m-%dT%H:%M:%SZ; }

started=$(date +%s)
fixture_note "$case_name: archiving $commit"
tree=$work/tree
mkdir -p "$tree" "$work/tmp"
export TMPDIR=$work/tmp
git -C "$root" archive "$commit" | tar -x -C "$tree"
producer_tree=$(git -C "$root" rev-parse "$commit^{tree}")
[ -d "$tree/packages/daemon/$package" ] || fixture_fail "the tree of $commit holds no packages/daemon/$package"
added=$tree/packages/daemon/$package/zz_store_precheck_fixture_test.go
cp -- "$driver" "$added"
{ printf '%s\n' "$package_clause"; tail -n +2 "$shared"; } >"$tree/packages/daemon/$package/zz_store_precheck_fixture_dump_test.go"

fixture_note "$case_name: building the driver into $package's test binary"
go_version=$(go version)
go -C "$tree/packages/daemon" test -c -o "$work/fixture.test" "./$package" >"$work/build.log" 2>&1 ||
  fixture_fail "go test -c ./$package failed in the tree of $commit: $(tail -n 30 "$work/build.log")"
binaries=$(jq -n --arg sha "$(fixture_sha256 "$work/fixture.test")" --arg package "$package" \
  '[{name: "fixture.test", sha256: $sha, built_by: ("go test -c -o fixture.test ./" + $package + " (packages/daemon of the archived tree, with the driver added)")}]')
legion_bin=''
if [ "$cli" = true ]; then
  go -C "$tree/packages/daemon" build -trimpath -o "$work/legion" ./cmd/legion >>"$work/build.log" 2>&1 ||
    fixture_fail "go build ./cmd/legion failed in the tree of $commit: $(tail -n 30 "$work/build.log")"
  legion_bin=$work/legion
  binaries=$(jq --arg sha "$(fixture_sha256 "$legion_bin")" \
    '. + [{name: "legion", sha256: $sha, built_by: "go build -trimpath -o legion ./cmd/legion (packages/daemon of the archived tree)"}]' <<<"$binaries")
fi

fixture_note "$case_name: starting a private PostgreSQL cluster"
superuser=$(id -un)
fixture_role=legion_fixture
mkdir -p "$pg_sock" "$work/tmp" "$work/home"
chmod 700 "$pg_sock"
[ "${#pg_sock}" -lt 90 ] || fixture_fail "the socket directory $pg_sock is too long for a unix socket path; give --work a shorter directory"
"$pg_bin/initdb" --pgdata "$pg_data" --username "$superuser" --auth-local=trust --auth-host=reject \
  --encoding=UTF8 --locale-provider=libc --locale=C.UTF-8 --no-sync >"$work/initdb.log" 2>&1 ||
  fixture_fail "initdb failed: $(tail -n 20 "$work/initdb.log")"
cat >>"$pg_data/postgresql.conf" <<EOF
listen_addresses = ''
port = 5432
unix_socket_directories = '$pg_sock'
unix_socket_permissions = 0700
max_connections = 200
shared_preload_libraries = 'pg_textsearch'
dynamic_shared_memory_type = mmap
huge_pages = off
jit = off
fsync = off
full_page_writes = off
synchronous_commit = off
EOF
"$pg_bin/pg_ctl" --pgdata "$pg_data" --log "$work/postgres.log" --wait --timeout 120 start >/dev/null ||
  fixture_fail "pg_ctl start failed: $(tail -n 20 "$work/postgres.log")"
pg_pid=$(head -n 1 "$pg_data/postmaster.pid")
pg_start=$(proc_start "$pg_pid")
[ -n "$pg_start" ] || fixture_fail "the postmaster $pg_pid exited at once"
psql_as() {
  local user=$1 db=$2
  shift 2
  "$pg_bin/psql" -X -qAt -v ON_ERROR_STOP=1 -h "$pg_sock" -p 5432 -U "$user" -d "$db" "$@"
}
psql_as "$superuser" template1 -c 'create extension if not exists vector' -c 'create extension if not exists pg_textsearch' >/dev/null
psql_as "$superuser" postgres -c "create role $fixture_role login createdb" >/dev/null
server=$(psql_as "$superuser" postgres -c 'show server_version')

fixture_note "$case_name: running $test"
dump=$work/$case_name.dump
dsn="postgres://$fixture_role@/postgres?host=$pg_sock&port=5432&sslmode=disable"
driver_command="fixture.test -test.run '^$test\$' -test.v -test.count=1 -test.timeout 45m"
set +e
(
  cd "$tree/packages/daemon/$package" || exit 1
  for name in $(compgen -e); do
    case $name in PATH | HOME | USER | LOGNAME | GOMAXPROCS) ;; *) unset "$name" ;; esac
  done
  HOME=$work/home TMPDIR=$work/tmp LANG=C.UTF-8 LEGION_TEST_PG_DSN=$dsn \
    STORE_PRECHECK_FIXTURE_DUMP=$dump STORE_PRECHECK_FIXTURE_PG_DUMP=$pg_bin/pg_dump \
    STORE_PRECHECK_FIXTURE_LEGION=$legion_bin \
    "$work/fixture.test" -test.run "^$test\$" -test.v -test.count=1 -test.timeout 45m
) >"$work/driver.log" 2>&1
driver_status=$?
set -e
cp -- "$work/driver.log" "$out/$case_name.driver.log"
[ "$driver_status" = 0 ] || fixture_fail "$test exited $driver_status; see $out/$case_name.driver.log"
grep -qx -- "--- PASS: $test ([0-9.]*s)" "$work/driver.log" ||
  fixture_fail "$test did not report a pass (a skip or no run reads as exit 0); see $out/$case_name.driver.log"
[ -s "$dump" ] || fixture_fail "$test passed but wrote no dump at $dump"

fixture_note "$case_name: restoring the dump and reading it back"
readback_db=fixture_readback_$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
psql_as "$superuser" postgres -c "create database $readback_db" >/dev/null
"$pg_bin/pg_restore" -l "$dump" | awk '!/^[0-9]+; [0-9]+ [0-9]+ (EXTENSION|COMMENT - EXTENSION) /' >"$work/restore.list"
"$pg_bin/pg_restore" --exit-on-error --no-owner --no-privileges -L "$work/restore.list" \
  -h "$pg_sock" -p 5432 -U "$superuser" -d "$readback_db" "$dump" >"$work/restore.log" 2>&1 ||
  fixture_fail "pg_restore --exit-on-error of the dump failed: $(tail -n 20 "$work/restore.log")"

names=() queries=()
query() {
  names+=("$1")
  queries+=("$2")
}
guarded='20261218200127, 20261223231252, 20261225235258, 20261225235259, 20261225235300, 20261225235301'
boots='select project, count(*) as boots from daemon_boot group by project order by project'
case $case_name in
  suspended-claims | reported-only)
    query schema_version 'select version from schema_version order by version'
    query daemon_boot "$boots"
    query claims 'select token, issue, role, state, suspended_by from claims order by token'
    query plan_tasks 'select issue, generation, task, state, running_kind, position, step_wait, agent_wait_effect, needs, hold_reason from plan_tasks order by issue, task'
    query issues 'select key, generation, phase, issue_state, status, hold_reason, held_from from issues order by key'
    query run_retros 'select issue, generation, retro_beside_merge, opened_at from run_retros order by issue'
    query guarded_present "select version from schema_version where version in ($guarded) order by version"
    ;;
  stopped-claim)
    query schema_version 'select count(*) as count, max(version) as newest from schema_version'
    query daemon_boot 'select project, count(*) as boots, count(*) filter (where stopped_at is not null) as stopped from daemon_boot group by project order by project'
    query leader 'select project, boot, epoch from leader order by project'
    query claims "select token, issue, role, state, suspended_by, generation, locator is null as no_locator, session <> '' as has_session from claims order by token"
    query stopped_claim "select token, state, suspended_by, generation, locator is null as no_locator, session <> '' as has_session, (to_jsonb(c) ->> 'stopped_at') is not null as stopped, to_jsonb(c) -> 'retired_at_write_mark' as retired_at_write_mark from claims c where state = 'retired' order by token"
    query guarded_present "select version from schema_version where version in ($guarded) order by version"
    ;;
  idle-release-sessions)
    query schema_version 'select count(*) as count, max(version) as newest from schema_version'
    query daemon_boot "$boots"
    query claims "select token, issue, role, state, suspended_by, session from claims order by token"
    query releases "select m.issue, m.kind, m.role, m.committed, m.teardown, m.suspended,
        (select count(*) from pod_releases p where p.issue_release_id = m.id) as pod_releases,
        (select coalesce(json_agg(json_build_object('claim', s.claim, 'role', s.role, 'session', s.session) order by s.claim), '[]'::json)
           from issue_release_worker_sessions s where s.issue_release_id = m.id) as worker_sessions,
        (select coalesce(json_agg(json_build_object('kind', o.kind, 'op', coalesce(o.payload ->> 'op', ''), 'attempts', o.attempts,
           'waits', o.last_error <> '') order by o.id), '[]'::json)
           from outbox o where o.issue = m.issue and o.id between m.first_row and m.last_row) as queued
      from issue_releases m order by m.issue"
    query guarded_present "select version from schema_version where version in ($guarded) order by version"
    ;;
  kept-phase-task)
    query schema_version 'select count(*) as count, max(version) as newest from schema_version'
    query daemon_boot "$boots"
    query claims 'select token, issue, role, state, suspended_by from claims order by token'
    query suspended_deliveries "select c.token, c.issue, c.role, c.suspended_by, d.delivery_id, d.phase, d.generation, d.task,
        d.delivered_at is not null as delivered, d.confirmed_at is not null as confirmed
      from claims c join pending_task_deliveries d on d.claim_token = c.token where c.state = 'suspended' order by c.token"
    query kept_phase_task "select c.issue, c.suspended_by from claims c join pending_task_deliveries d on d.claim_token = c.token
      where c.state = 'suspended' and d.phase <> '' and c.suspended_by in ('operator', 'controller', 'released', 'project_release') order by c.issue"
    query project_releases "select id, project, finished_at is not null as finished, ended_by,
        (select coalesce(json_agg(json_build_object('token', l ->> 'token', 'ended', l ->> 'ended', 'bootStarts', l -> 'bootStarts') order by l ->> 'token'), '[]'::json)
           from jsonb_array_elements(coalesce(r.result -> 'claims', '[]'::jsonb)) l) as claims
      from project_releases r order by id"
    query outbox "select kind, count(*) as queued, count(*) filter (where last_error <> '') as failed from outbox group by kind order by kind"
    query guarded_present "select version from schema_version where version in ($guarded) order by version"
    ;;
  obsolete-holds)
    precheck=$(sed -e 's/[[:space:]]*;[[:space:]]*$//' "$root/packages/daemon/internal/store/obsolete_holds_precheck.sql")
    query issues 'select key, generation, phase, issue_state, status, held_from, hold_reason from issues order by key'
    query issue_plans 'select issue, generation, version from issue_plans order by issue'
    query plan_tasks 'select issue, generation, task, state, running_kind, position, step_wait, hold_reason from plan_tasks order by issue, task'
    query plan_steps 'select issue, generation, task, position, role from plan_steps order by issue, task, position'
    query daemon_boot "$boots"
    query schema_version 'select count(*) as applied, max(version) as newest, count(*) filter (where version = 20261218200127) as legacy_waits, count(*) filter (where version = 20261223231252) as obsolete_holds from schema_version'
    query obsolete_holds_found "select condition, rows, issues from ($precheck) precheck where rows > 0"
    query obsolete_holds_all "select condition, rows from ($precheck) precheck"
    ;;
  legacy-wait)
    query plan_tasks 'select issue, generation, task, state, running_kind, position, step_wait, step_wait_since is not null as wait_since, needs from plan_tasks order by issue, task'
    query issues 'select key, generation, phase, held_from, hold_reason, status from issues order by key'
    query run_retros 'select issue, generation from run_retros order by issue, generation'
    query daemon_boot "$boots"
    query schema_version 'select count(*) as applied, max(version) as newest, count(*) filter (where version = 20261218200127) as legacy_waits from schema_version'
    query guard "select p.issue, p.task, p.generation, p.running_kind, p.position, p.state, p.step_wait,
        (select count(*) from plan_steps s where s.issue = p.issue and s.generation = p.generation and s.task = p.task) as steps,
        (with sinks as (select t.task from plan_tasks t where t.issue = p.issue and t.generation = p.generation
          and not exists (select 1 from plan_tasks o where o.issue = t.issue and o.generation = t.generation and t.task = any(o.needs)))
          select case when (select count(*) from sinks) = 1 then exists (select 1 from sinks where task = p.task) else true end) as merges,
        coalesce((select (to_jsonb(r) ->> 'retro_beside_merge')::boolean from run_retros r
          where r.issue = p.issue and r.generation = p.generation), false) as beside
      from plan_tasks p join issues i on i.key = p.issue and i.generation = p.generation
      where p.state = 'running' and p.step_wait = 'agent'
      order by p.issue, p.task"
    ;;
esac
readback='{}'
for ((i = 0; i < ${#names[@]}; i++)); do
  rows=$(psql_as "$superuser" "$readback_db" -c "select coalesce(json_agg(readback), '[]'::json) from (${queries[i]}) readback") ||
    fixture_fail "the readback ${names[i]} failed on the restored dump"
  readback=$(jq -c --arg name "${names[i]}" --argjson rows "$rows" '. + {($name): $rows}' <<<"$readback")
done
versions=$(psql_as "$superuser" "$readback_db" -c 'select coalesce(json_agg(version order by version), $$[]$$::json) from schema_version')
boot_projects=$(psql_as "$superuser" "$readback_db" -c 'select coalesce(string_agg(distinct project, $$,$$), $$$$) from daemon_boot')
[ "$boot_projects" = "$project" ] || fixture_fail "the restored store's boots name '$boot_projects', want the one project $project"
compared=null
if [ -n "$previous_readback" ]; then
  if ! jq -e --argjson now "$readback" '.readback == $now' "$previous_readback" >/dev/null; then
    jq -n --argjson now "$readback" '$now' >"$out/$case_name.readback-rejected.json"
    diff <(jq -S .readback "$previous_readback") <(jq -S . "$out/$case_name.readback-rejected.json") >"$work/readback.diff" || true
    fixture_fail "the restored store's readback differs from $previous_readback, so the case's dump, readback and manifest entry stay as they were; the new readback is $out/$case_name.readback-rejected.json:
$(head -n 60 "$work/readback.diff")"
  fi
  compared=$(jq -c --arg file "$previous_readback" \
    '{file: $file, dump_sha256: .dump_sha256, producer_commit: .producer_commit, equal: true}' "$previous_readback")
  fixture_note "$case_name: the readback equals the one in $previous_readback"
fi
rm -f -- "$out/$case_name.readback-rejected.json"

cp -- "$dump" "$out/$case_name.dump"
dump_sha=$(fixture_sha256 "$out/$case_name.dump")
dump_bytes=$(stat -c %s "$out/$case_name.dump")
jq -n --arg case "$case_name" --arg commit "$commit" --arg sha "$dump_sha" --argjson bytes "$dump_bytes" --argjson readback "$readback" \
  '{case: $case, producer_commit: $commit, dump_sha256: $sha, dump_bytes: $bytes, readback: $readback}' >"$out/$case_name.readback.json"
entry=$(jq -n --arg case "$case_name" --arg sha "$dump_sha" --argjson bytes "$dump_bytes" --arg project "$project" \
  --arg commit "$commit" --arg release "$release" --arg tree "$producer_tree" --arg package "$package" --arg test "$test" \
  --arg driver "scripts/e2e/store-precheck-fixtures/$case_name.go.in" --arg driver_sha "$(fixture_sha256 "$driver")" \
  --arg shared_sha "$(fixture_sha256 "$shared")" --arg script_sha "$script_sha256" \
  --arg checkout "$(git -C "$root" rev-parse HEAD)" --argjson binaries "$binaries" --arg go "$go_version" \
  --arg command "$invocation" --arg driver_command "$driver_command" --arg server "PostgreSQL $server" \
  --argjson versions "$versions" --argjson readback "$readback" --argjson compared "$compared" \
  --arg at "$(fixture_now)" --argjson seconds "$(($(date +%s) - started))" \
  '{case: $case, file: ($case + ".dump"), sha256: $sha, bytes: $bytes, readback_file: ($case + ".readback.json"), project: $project,
    producer: ({commit: $commit, tree: $tree, package: $package, test: $test, driver: $driver, driver_sha256: $driver_sha,
      shared: "scripts/e2e/store-precheck-fixtures/shared/fixture_dump.go.in", shared_sha256: $shared_sha,
      script: "scripts/e2e/store-precheck-fixture.sh", script_sha256: $script_sha,
      checkout: $checkout, go: $go} + (if $release == "" then {} else {release: $release} end)),
    binaries: $binaries, command: $command, driver_command: $driver_command, server: $server,
    dump_command: "pg_dump --format=custom --no-owner --no-privileges (run by the driver before its test drops the database)",
    applied_versions: {count: ($versions | length), newest: ($versions | max), versions: $versions},
    readback: $readback, readback_compared: $compared, written_at: $at, seconds: $seconds}')
manifest=$out/manifest.json
[ -f "$manifest" ] || printf '{"cases": []}\n' >"$manifest"
jq --argjson entry "$entry" '.cases = ([.cases[] | select(.case != $entry.case)] + [$entry] | sort_by(.case))' "$manifest" >"$work/manifest.json"
mv -- "$work/manifest.json" "$manifest"
fixture_note "$case_name: wrote $out/$case_name.dump ($dump_bytes bytes, sha256 $dump_sha), $case_name.readback.json and its manifest entry in $(($(date +%s) - started)) s"
