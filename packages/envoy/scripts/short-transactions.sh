#!/usr/bin/env bash
# packages/envoy/scripts/short-transactions.sh
#
# The transaction recipe: it reproduces the long database transactions of Dispatch's server on a
# production-sized local fixture, and measures every transaction the server holds open while a
# fixed HTTP load runs, so one recipe judges a baseline build and a head build on identical inputs.
# packages/envoy/loadtest/README.md, "The transaction recipe", is its manual: the order of the
# commands, what each writes, and how a baseline run and a head run are compared. Its load runs at
# least 10 minutes on a production-sized database, so it runs in a Job, never in an issue pod.
#
#   postgres-start  initdb and start a loopback PostgreSQL with the settings the recipe reads
#                   (durable writes, full query text, pg_stat_statements, auto_explain and a
#                   statement log), and write its administrative and application DSNs
#   postgres-stop   stop that PostgreSQL
#   fixture         make the fixture database once: the named server migrates an empty database,
#                   cmd/dispatch-seed --no-migrate fills it at the expert-press profile, writing
#                   its vectors under the stub embedder's identity, the server fills its counts and
#                   Dispatch's API writes the editable documents, whose issues and windows then
#                   take seeded vectors; the search queries take one seeded vector
#                   (query-vectors.json); then the database becomes a template
#   checkpoint      pack the stopped cluster of postgres-start's --dir, which holds the sealed
#                   fixture, with the fixture's record and the loadgen it was made with, into one
#                   archive, and write the archive's sha256 beside it
#   restore         check an archive against the sha256 it is given and unpack it into a new,
#                   empty directory, whose cluster postgres-start then starts for a drive
#   drive           copy the fixture, start the named server on the copy through
#                   lib-baseline.sh beside this file, restart it at the window's
#                   start, sample pg_stat_activity, drive the load, read pg_stat_statements and
#                   shared_buffers at its load span's end, then (unless --lock-waits none) hold each
#                   lock the head moves out of its transaction while the request or pass that takes
#                   it waits, and analyze the run
#   cold-case       a drive's preparation, first boot and cold phase, then the measured load, under
#                   which PostgreSQL stops (cleanly for restart, with no shutdown checkpoint for
#                   failover), every file of its data directory is dropped from the page cache, and
#                   PostgreSQL starts again on the same data directory while Dispatch reconnects;
#                   the window after the start is sampled, read by R3 and analysed as the case's
#   analyze         analyze a run directory again, against the baseline or the head expectation
#
# Every database the recipe writes is one it creates, named by the caller, on the server the
# administrative DSN names; scripts/e2e/lib/loopback-dsn.sh refuses a DSN that is not this
# machine's, and the recipe refuses the names postgres, template0, template1 and the DSN's own
# database. No row of the recipe or of Dispatch goes into the database a DSN names. The JSON work
# and the load are short-transactions.ts, beside this file, run with bun.
#
# R1, R2 and R3 here are the requirements of dispatch://LINUX-2878/spec: R1's groups of long
# transactions, R2's 5 s bound and R3's long-transaction log, which the R3 reader
# (`envoy-dispatch long-transactions`, --r3-reader) reads.
#
# Exit status: 0 done (drive and analyze: the expectation holds, or none was asked), 1 a step failed
# or the expectation does not hold, 2 a bad or missing input.

# lib-baseline.sh clears PATH and TMPDIR only inside each server's subshell; this caller keeps
# its own values. ShellCheck follows that sourced function's assignments into the caller.
# shellcheck disable=SC2031
set -euo pipefail

st_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd)"
st_ts="$st_root/packages/envoy/scripts/short-transactions.ts"
st_self="$st_root/packages/envoy/scripts/short-transactions.sh"

usage() {
  cat >&2 <<'USAGE'
usage: short-transactions.sh postgres-start --pgbin DIR --dir DIR --port N
                                            [--shared-buffers SIZE] [--max-connections N]
                                            [--commit-timestamps on|off]
       short-transactions.sh postgres-stop --pgbin DIR --dir DIR
       short-transactions.sh fixture --admin-dsn-env NAME --app-dsn-env NAME --database NAME
                                     --server-commit SHA [--server-binary PATH]
                                     --seed-binary PATH --loadgen-binary PATH --tooling-commit SHA
                                     --out DIR [--scale F] [--embedded-fraction F]
                                     [--editable-docs N] [--large-every N]
                                     [--stub-port N] [--settle-timeout S] [--listen-limit S]
       short-transactions.sh checkpoint --pgbin DIR --dir DIR --fixture-dir DIR
                                        --loadgen-binary PATH --out FILE
       short-transactions.sh restore --archive FILE --sha256 HEX --dir DIR --port N
       short-transactions.sh stage-legion-facts --admin-dsn-env NAME --app-dsn-env NAME
                                                --fixture-dir DIR --out DIR --server-binary PATH
                                                --server-commit SHA --fixture-server-binary PATH
                                                --loadgen-binary PATH [--part all|writes|preflight|after]
                                                [FIGURE FLAGS (README)]
       short-transactions.sh drive --admin-dsn-env NAME --app-dsn-env NAME --fixture-dir DIR
                                   --database NAME --server-commit SHA [--server-binary PATH]
                                   --loadgen-binary PATH --out DIR
                                   ([--lock-waits drives] --natsd-binary PATH
                                    --listener-binary PATH --oidc-issuer-binary PATH
                                    --fixture-buckets-binary PATH
                                    [--lock-wait-limit S] [--site-times FILE]
                                    [--diagnostic --witness-sites ID,...] |
                                    --lock-waits none [--diagnostic [--meaning-only]])
                                   [--rate kind=r,...] [--concurrency N] [--cold-s N]
                                   [--duration-s N] [--sample-interval-ms N]
                                   [--match-run DIR | --match-manifest FILE]
                                   [--r3-reader PATH] [--expect baseline|head|none]
                                   [--production-io FILE] [--server-repo DIR]
                                   [--historical-fixes GROUP=COMMIT,...] [--listen-limit S]
                                   [--fill-limit S] [--keep-database]
                                   [--min-ms-per-block MS] [--min-blocks N]
                                   [--meaning-catalog-command PATH | --meaning-catalog-test PATH]
                                   [--stub-loadgen-binary PATH --stub-loadgen-commit SHA]
                                   [--top-issue-per-hour R] [--top-issue-shares KIND=S,...]
       short-transactions.sh cold-case --case restart|failover --pgbin DIR --dir DIR
                                       [--event-at-s N] [--reconnect-limit S]
                                       --admin-dsn-env NAME --app-dsn-env NAME --fixture-dir DIR
                                       --database NAME --server-commit SHA [--server-binary PATH]
                                       --loadgen-binary PATH --r3-reader PATH --out DIR
                                       [--rate kind=r,...] [--concurrency N] [--cold-s N]
                                       [--duration-s N] [--sample-interval-ms N]
                                       [--match-run DIR | --match-manifest FILE]
                                       [--expect head|control|none] [--production-io FILE]
                                       [--listen-limit S] [--fill-limit S] [--keep-database]
                                       [--meaning-catalog-command PATH |
                                        --meaning-catalog-test PATH]
       short-transactions.sh analyze --run DIR [--expect baseline|head|control|none]
                                     [--historical-fixes GROUP=COMMIT,...]
                                     [--production-io FILE] [--compared-run DIR]

--admin-dsn-env and --app-dsn-env name environment variables holding loopback PostgreSQL DSNs:
the administrative role creates and drops the recipe's databases, and the application role, the
one Dispatch, the seed and the sampler connect as, owns them. --server-commit is the commit the
server was built from, which its /healthz must report; --server-binary boots a binary built and
stamped from it (go build -ldflags "-X main.buildCommit=<commit>") instead of building one.
--meaning-catalog-test runs the meaning catalog generator of the api package's test binary built
from the same checkout (go test -c -o api.test ./internal/dispatch/api), or records that it holds
none. packages/envoy/loadtest/README.md, "The transaction recipe", gives every flag's meaning.
--postgres-control DIR is common to restore, checkpoint, postgres-start, postgres-stop, drive and
cold-case. The PostgreSQL container runs postgres-serve DIR; every request and output path is
on their shared volume. Without it, commands run locally and the analysis refuses counted results.
USAGE
}

# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/loopback-dsn.sh disable=SC1091 # followed under shellcheck -x
. "$st_root/scripts/e2e/lib/loopback-dsn.sh"
# The harness for a server of a given commit or binary, beside this file. It sources the acceptance
# drivers' lib.sh and keeps this file's usage; every name this file defines starts with st_, so
# none of lib.sh's names is replaced.
# shellcheck source-path=SCRIPTDIR source=lib-baseline.sh disable=SC1091 # followed under shellcheck -x
. "$st_root/packages/envoy/scripts/lib-baseline.sh"

# The connection settings that send libpq somewhere other than the DSN it is given
# (require_loopback_dsn in scripts/e2e/lib/loopback-dsn.sh says why each goes).
unset PGHOSTADDR PGSERVICE PGSERVICEFILE

# The stub embedder's deployment name and quota: production's (DISPATCH_AZURE_EMBED_DEPLOYMENT's
# default and the production deployment's 1,000,000 tokens a minute, loadtest/stubembed.go).
readonly st_deployment=embed-v-4-0
readonly st_tokens_per_minute=1000000
# The lock-wait phase's sites a meaning-only drive runs: the window write's, the task-progress
# publish's and the owner repair's drives, whose refusals no meaning case stages
# (short-transactions.ts MEANING_ONLY_SITES).
readonly st_meaning_only_sites=meaning-owner-window-write,meaning-task-progress-try,meaning-repair-try
# The seconds sampled after the load, which R3's reading covers too.
readonly st_tail_s=5
# The seconds the sampler goes on after that tail, past R2's 5 s and two sampling gaps, so that
# every transaction open at the window's end is seen to end or to pass 5 s, never cut off unknown.
readonly st_settle_s=6
# How long the embedding commit must stand still, once a cold case has paused the stub embedder,
# before the case reads pg_stat_statements and stops PostgreSQL (short-transactions.ts
# commit-drain): a pass that took its vectors before the pause commits them a row a statement, and
# this span is far longer than the gap between two of them or a claim renewal between them.
readonly st_drain_quiet_ms=10000
# The most a cold case waits for that: a full batch of 96 rows, each up to the queue's 5 s client
# deadline, is 480 s.
readonly st_drain_limit_s=600
# What a command made, each empty until it exists, for st_cleanup to undo.
st_work=""
st_out=""
st_stub_pid=""
st_sampler_pid=""
# Each sampler runs as its own process; a lock-manager stall must not delay activity reads.
st_clock_pid=""
st_lock_sampler_pid=""
# The turned tries' refusal and backlog sampler (short-transactions.ts refusal-backlog).
st_backlog_pid=""
# The project-key fill's drive at a head diagnostic's first boot (short-transactions.ts
# key-fill-drive), which holds a row's owner key across the boot.
st_key_fill_pid=""
# The lock-wait phase's NATS server and Envoy listener (st_start_listener), and the listener's URL.
st_natsd_pid=""
st_listener_pid=""
st_oidc_pid=""
st_listener_url=""
st_nats_url=""
st_listener_identity=""
st_conninfo=""
st_created_databases=()
# How long st_drop_database waits for a database's last sessions to end before it gives up.
st_drop_wait=1800
# The statement statistics' database, which every drive drops, kept or not.
st_stats_database=""
# The archive checkpoint is still writing, which st_cleanup removes: only the whole one is kept.
st_partial=""
# Set: keep the databases this command created. A fixture sets it once it is whole; a drive sets
# it from --keep-database.
st_keep_databases=""
# The editable documents' ids, comma-separated, which the fixture waits for the windows of.
st_doc_ids=""
# The server's clock before R25's fix boot in a fixture and after its stop: the fix's comments and
# changed issues are those written between them (st_parent_fix_owed).
st_parent_fix_from=""
st_parent_fix_to=""
st_admin_env=""
# The api package's test that is also the meaning catalog's generator
# (internal/dispatch/api/meaning_scan_catalog_test.go), which --meaning-catalog-test runs.
st_meaning_catalog_test_name=TestTheMeaningCatalogTiesEveryMeaningStatementToItsLiveQueryID
# A cold case (st_cold_case): its case, PostgreSQL's bin directory and the directory postgres-start
# or restore made, the seconds into the measured load the stop comes, the most seconds Dispatch
# may take to reach its database again, and the measured load running in the background.
st_case=""
st_case_pgbin=""
st_case_dir=""
st_event_at=60
st_reconnect_limit=300
st_load_pid=""
# The top-issue drive running beside the measured load (short-transactions.ts top-issue-drive).
st_top_issue_pid=""
# The vectors owed before stage-legion-facts writes its artifacts, which their settling waits back to.
st_pending_vectors=""
# stage-legion-facts' further fixture servers on the fixture's database, which drain its queues
# beside the first, and its two writers running side by side (short-transactions.ts
# issue-artifacts and search-tails).
st_drain_pids=()
st_writer_pids=()
# Set while a cold case holds the stub embedder paused (SIGSTOP), for st_cleanup to resume it.
st_stub_paused=""
# Private credentials and exact auth/config backups for the isolated recovery snapshot.
st_barrier_state=""
# A shared directory served by postgres-serve in PostgreSQL's own container. Empty is local mode,
# which remains available for diagnosis but cannot produce a counted verdict (plan v27).
st_postgres_control=""
st_postgres_data=""

# Send an argv vector, never executable shell text, over the shared volume. The supervisor
# publishes a heartbeat while a command runs; a dead container fails instead of hanging the drive.
st_postgres_request() {
  local control=$1 id request started beat now status
  shift
  [[ "$control" == /* ]] || st_die "PostgreSQL control directory must be absolute"
  mkdir -p "$control"
  id="$(date +%s%N)-$$-$RANDOM"
  request="$control/$id"
  printf '%s\0' "$@" >"$request.partial"
  mv "$request.partial" "$request.request"
  printf -v started '%(%s)T' -1
  while [[ ! -f "$request.status" ]]; do
    sleep 0.1
    printf -v now '%(%s)T' -1
    beat=$(stat -c %Y "$control/alive" 2>/dev/null || printf '%s' "$started")
    ((now - beat <= 60)) || st_die "PostgreSQL container stopped answering (request $id)"
  done
  cat "$request.output"
  status="$(<"$request.status")"
  [[ "$status" =~ ^[0-9]+$ ]] || st_die "invalid PostgreSQL response $id"
  return "$status"
}

# Stream each PostgreSQL collector log from its beginning as it appears, including after a
# restart. This runs in PostgreSQL's container, not the runner; it changes no fixture setting.
# On TERM it stops each tail it started, by PID, and waits for it, so no tail outlives the stream.
st_postgres_log_stream() {
  local dir=$1 log
  local -A streamed=()
  trap 'kill "${streamed[@]}" 2>/dev/null; wait "${streamed[@]}" 2>/dev/null; exit 0' TERM
  while :; do
    for log in "$dir/log/"*; do
      [[ -f "$log" && -z "${streamed[$log]:-}" ]] || continue
      printf '%s postgres-log %s\n' "$(date -u +%FT%TZ)" "$log"
      tail -n +1 -F "$log" &
      streamed["$log"]=$!
    done
    sleep 1
  done
}

# PostgreSQL-container supervisor. The control directory is private to this Job's two containers;
# only these recipe commands may run. Receipt and response files stay with the result. In
# particular restore (including extraction's writes) runs here, so the data-file page cache is
# charged to PostgreSQL's cgroup, never the runner's.
st_postgres_serve() {
  [[ $# == 1 && "$1" == /* ]] || st_refuse "postgres-serve takes an absolute shared control directory"
  local control=$1 heartbeat request status command dir index
  local args=()
  local -A log_watchers=()
  mkdir -p "$control"
  export ST_POSTGRES_SERVE="$control"
  (while :; do touch "$control/alive"; sleep 2; done) &
  heartbeat=$!
  # The supervisor stops what it started, by PID, and waits for it, however it ends: the heartbeat
  # and each log stream, which stops and waits for its own tails first (st_postgres_log_stream).
  # shellcheck disable=SC2064 # Capture this local PID before the function returns.
  trap "kill $heartbeat 2>/dev/null; wait $heartbeat 2>/dev/null; true" EXIT
  while :; do
    for request in "$control"/*.request; do
      [[ -f "$request" ]] || continue
      [[ ! -f "${request%.request}.status" ]] || continue
      mapfile -d '' -t args <"$request"
      command="${args[0]:-}"
      status=0
      case "$command" in
        restore | checkpoint | postgres-start | postgres-stop | postgres-act)
          bash "$st_self" "${args[@]}" >"${request%.request}.output" 2>&1 || status=$?
          ;;
        *)
          printf 'unsupported PostgreSQL command: %s\n' "$command" >"${request%.request}.output"
          status=2
          ;;
      esac
      if [[ "$command" == restore || "$command" == postgres-start ]]; then
        for ((index=1; index < ${#args[@]} - 1; index++)); do
          [[ "${args[$index]}" == --dir ]] || continue
          dir="${args[$((index + 1))]}"
          if [[ -z "${log_watchers[$dir]:-}" ]]; then
            st_postgres_log_stream "$dir" &
            log_watchers["$dir"]=$!
            # shellcheck disable=SC2064 # Capture these local PIDs before returning.
            trap "kill $heartbeat ${log_watchers[*]} 2>/dev/null; wait $heartbeat ${log_watchers[*]} 2>/dev/null; true" EXIT
          fi
        done
      fi
      bun "$st_ts" manifest --out "${request%.request}.receipt" -- \
        "served_by:s=postgres-serve" "control:s=$control" "command:s=$command" "status:n=$status" \
        "completed_us:n=$(st_now_us)"
      printf '%s\n' "$status" >"${request%.request}.status.partial"
      mv "${request%.request}.status.partial" "${request%.request}.status"
    done
    if [[ -f "$control/done" ]]; then
      trap - EXIT
      kill "$heartbeat" "${log_watchers[@]}" 2>/dev/null || true
      wait "$heartbeat" "${log_watchers[@]}" 2>/dev/null || true
      return 0
    fi
    sleep 0.1
  done
}

# Process/file actions used by cold-case and the boundary recorder. Called here only in local
# mode or by postgres-serve, never directly in the runner container of a counted run.
st_postgres_act() {
  local action=${1:-}
  [[ $# == 0 ]] || shift
  case "$action" in
    ctl)
      local pgbin=$1
      shift
      "$pgbin/pg_ctl" "$@"
      ;;
    page-cache) bun "$st_ts" page-cache "$@" ;;
    record) bun "$st_ts" postgres-record "$@" ;;
    barrier)
      local credentials=$1 values=()
      shift
      if [[ "$credentials" != none ]]; then
        mapfile -d '' -t values <"$credentials"
        export ST_RECOVERY_DATABASE="${values[0]}" ST_RECOVERY_APP="${values[1]}"
      fi
      bun "$st_ts" recovery-barrier "$@"
      ;;
    *) st_refuse "postgres-act takes ctl, page-cache, record or barrier" ;;
  esac
}

st_pg() {
  if [[ -n "$st_postgres_control" ]]; then
    st_postgres_request "$st_postgres_control" postgres-act "$@"
  else
    st_postgres_act "$@"
  fi
}

# Read only configuration/protocol files on the runner side. The postmaster and every data-file
# operation remain in the supervisor's container; SQL queries execute in its backends too.
st_postgres_setup_record() {
  local shared mode=local
  st_postgres_data="$(st_admin_psql -tAc 'show data_directory')" ||
    st_die "could not read PostgreSQL's data directory"
  shared="$(st_admin_psql -tAc "select pg_size_bytes(current_setting('shared_memory_size'))")" ||
    st_die "could not read PostgreSQL's shared memory size"
  [[ -z "$st_postgres_control" ]] || mode=two-container
  local receipt="$st_postgres_data/../restore-receipt.json"
  local args=("mode:s=$mode" "data_directory:s=$st_postgres_data" "shared_memory_bytes:n=$shared")
  [[ ! -f "$receipt" ]] || args+=("restore:json=$receipt")
  bun "$st_ts" manifest --out "$st_out/postgres-container.json" -- "${args[@]}"
  st_pg record --label start --data "$st_postgres_data" --device yes --out "$st_out/postgres-start.json"
}

st_refuse() {
  printf 'short-transactions.sh: %s\n' "$*" >&2
  usage
  exit 2
}

st_die() {
  printf 'short-transactions.sh: %s\n' "$*" >&2
  exit 1
}

st_log() {
  printf '%s short-transactions.sh: %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"
}

st_now_us() {
  date +%s%6N
}

# A retry bound must not move with the wall clock whose boundary the reads are checking.
st_monotonic_ms() {
  local uptime
  read -r uptime _ </proc/uptime || return 1
  printf '%s\n' "$((${uptime%.*} * 1000 + 10#${uptime#*.} * 10))"
}

# st_rfc3339_us US: US, microseconds since the epoch, as an RFC 3339 time in UTC with all six digits
# of its fraction, which R3's reader (`envoy-dispatch long-transactions`, time.RFC3339Nano) reads to
# the microsecond.
st_rfc3339_us() {
  printf '%s.%06dZ\n' "$(date -u -d "@$(($1 / 1000000))" +%Y-%m-%dT%H:%M:%S)" "$(($1 % 1000000))"
}

st_sha256() {
  local sum
  sum="$(sha256sum "$1")" || st_die "could not read $1"
  printf '%s\n' "${sum%% *}"
}

# st_value NAME VALUE: refuses an empty value for flag NAME.
st_value() {
  [[ -n "$2" ]] || st_refuse "$1 takes a value"
}

st_database_name() {
  local flag=$1 name=$2
  [[ "$name" =~ ^[a-z][a-z0-9_]{0,50}$ ]] ||
    st_refuse "$flag must be a lower-case database name of letters, digits and _ (at most 51)"
  case "$name" in
    postgres | template0 | template1) st_refuse "$flag must not name $name" ;;
  esac
}

st_executable() {
  [[ -f "$2" && -x "$2" ]] || st_refuse "$1 '$2' is not an executable file"
}

st_commit() {
  [[ "$2" =~ ^[0-9a-f]{40}$ ]] || st_refuse "$1 must be a full 40-digit lower-case commit"
}

st_positive() {
  [[ "$2" =~ ^[1-9][0-9]{0,6}$ ]] || st_refuse "$1 must be a whole number above 0"
}

# st_admin_psql ARG…: psql on the administrative DSN, which psql_env reads by its variable's name.
st_admin_psql() {
  psql_env "$st_admin_env" -X -q -v ON_ERROR_STOP=1 "$@"
}

# st_psql CONNINFO ARG…: psql on a connection string run_database_url rebuilt.
st_psql() {
  local conninfo=$1
  shift
  psql "$conninfo" -X -q -v ON_ERROR_STOP=1 "$@"
}

# st_guard_dsns ADMIN APP: refuses either DSN unless it is a loopback server's, and sets
# st_admin_env, st_app_env, st_app_role and st_admin_database.
st_guard_dsns() {
  local answer super
  st_admin_env=$1
  st_app_env=$2
  [[ "$st_admin_env" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || st_refuse "--admin-dsn-env must name a variable"
  [[ "$st_app_env" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || st_refuse "--app-dsn-env must name a variable"
  require_loopback_env answer "$st_admin_env" "this recipe creates and drops its databases there" ||
    st_refuse "$answer"
  require_loopback_env answer "$st_app_env" "this recipe's server, seed and sampler connect there" ||
    st_refuse "$answer"
  st_admin_database="$(st_admin_psql -tAc 'select current_database()')" ||
    st_die "the administrative DSN does not connect"
  answer="$(psql_env "$st_app_env" -X -q -tA -F ' ' -c 'select current_user, rolsuper from pg_roles where rolname = current_user')" ||
    st_die "the application DSN does not connect"
  st_app_role="${answer%% *}"
  super="${answer##* }"
  [[ "$st_app_role" =~ ^[a-z_][a-z0-9_]*$ ]] || st_die "the application role's name is not a plain identifier"
  st_app_super="$super"
}

# st_check_postgres WHAT: refuses a server whose settings would change what the recipe measures,
# and writes the settings it read into $st_out/postgres-settings.json. Writes stay durable, as
# production's are, and pg_stat_activity must hold whole statements. A drive also needs the
# statement statistics and plans its evidence reads.
st_check_postgres() {
  local what=$1 line fsync sync fpw size preload
  line="$(st_admin_psql -tA -F ' ' -c "select current_setting('fsync'), current_setting('synchronous_commit'), current_setting('full_page_writes'), current_setting('track_activity_query_size'), replace(current_setting('shared_preload_libraries'), ' ', '')")" ||
    st_die "could not read the server's settings"
  read -r fsync sync fpw size preload <<<"$line"
  [[ "$fsync" == on && "$fpw" == on && "$sync" != off && "$sync" != local ]] ||
    st_die "the server runs with fsync=$fsync, synchronous_commit=$sync, full_page_writes=$fpw: the recipe measures durable writes"
  [[ "$size" =~ ^([0-9]+)(kB|MB)?$ ]] || st_die "could not read track_activity_query_size ('$size')"
  local bytes="${BASH_REMATCH[1]}"
  if [[ "${BASH_REMATCH[2]}" == kB ]]; then
    bytes=$((bytes * 1024))
  elif [[ "${BASH_REMATCH[2]}" == MB ]]; then
    bytes=$((bytes * 1024 * 1024))
  fi
  [[ "$bytes" -ge 32768 ]] ||
    st_die "track_activity_query_size is $size; the samples need whole statements, at least 32kB"
  if [[ "$what" == drive ]]; then
    [[ ",$preload," == *,pg_stat_statements,* && ",$preload," == *,auto_explain,* ]] ||
      st_die "shared_preload_libraries is '$preload'; a drive needs pg_stat_statements and auto_explain (postgres-start sets both)"
    local logging
    logging="$(st_admin_psql -tAc "select current_setting('log_lock_waits') = 'on' and setting::int between 0 and 5000 from pg_settings where name = 'log_min_duration_statement'")" ||
      st_die "could not read PostgreSQL's lock/slow-statement logging settings"
    [[ "$logging" == t ]] || st_die "the recipe needs log_lock_waits on and log_min_duration_statement between 0 and 5000 ms; it changes neither setting"
  fi
  st_admin_psql -tAc "select json_object_agg(name, current_setting(name))::jsonb || jsonb_build_object('shared_buffers_bytes', pg_size_bytes(current_setting('shared_buffers'))) from pg_settings where name in ('server_version', 'fsync', 'synchronous_commit', 'full_page_writes', 'track_activity_query_size', 'track_io_timing', 'shared_preload_libraries', 'shared_buffers', 'work_mem', 'maintenance_work_mem', 'autovacuum_work_mem', 'autovacuum_max_workers', 'max_connections', 'max_wal_size', 'effective_cache_size', 'max_parallel_workers_per_gather', 'max_worker_processes', 'dynamic_shared_memory_type', 'auto_explain.log_min_duration', 'auto_explain.log_analyze', 'log_min_duration_statement', 'log_lock_waits', 'pg_stat_statements.track', 'debug_io_direct', 'io_method', 'io_workers', 'effective_io_concurrency', 'maintenance_io_concurrency', 'io_combine_limit', 'io_max_concurrency')" \
    >"$st_out/postgres-settings.json" || st_die "could not record the server's settings"
}

# st_create_database NAME [TEMPLATE]: creates a database the application role owns, from TEMPLATE
# when given (copied file by file: a production-sized template copied through the WAL takes far
# longer), and remembers it for st_cleanup. A database of that name that exists already is
# refused, as PostgreSQL refuses its creation, and is never one st_cleanup drops.
st_create_database() {
  local name=$1 template=${2:-} said
  [[ "$name" != "$st_admin_database" ]] || st_refuse "$name is the administrative DSN's own database"
  if [[ -n "$template" ]]; then
    said="$(st_admin_psql -c "create database \"$name\" template \"$template\" owner \"$st_app_role\" strategy file_copy" 2>&1)" || {
      [[ "$said" != *"already exists"* ]] || st_die "the database $name exists already; drop it or name another"
      st_die "could not copy $template into $name: $said"
    }
  else
    said="$(st_admin_psql -c "create database \"$name\" owner \"$st_app_role\"" 2>&1)" || {
      [[ "$said" != *"already exists"* ]] || st_die "the database $name exists already; drop it or name another"
      st_die "could not create $name: $said"
    }
  fi
  st_created_databases+=("$name")
}

# st_drop_database NAME: drops the database NAME, first ending every session still on it, and
# fails if the database still stands. A stopped server's backend can run on: the head's server
# leaves its search index build to finish past its stop, and a backend inside such a build reads no
# interrupt for longer than the five seconds DROP DATABASE ... WITH (FORCE) waits. Each session is
# asked to end and logged every minute, for at most st_drop_wait seconds.
st_drop_database() {
  local name=$1 waited=0 sessions
  while :; do
    sessions="$(st_admin_psql -tA -F ' ' -v db="$name" <<'SQL'
select pid, backend_type, coalesce(application_name, ''), coalesce(state, ''), coalesce(wait_event, ''),
  left(regexp_replace(coalesce(query, ''), '\s+', ' ', 'g'), 120), pg_terminate_backend(pid)
from pg_stat_activity where datname = :'db' and pid <> pg_backend_pid() order by pid;
SQL
    )" || {
      printf 'short-transactions.sh: could not read the sessions on the database %s\n' "$name" >&2
      return 1
    }
    [[ -n "$sessions" ]] || break
    if ((waited >= st_drop_wait)); then
      printf 'short-transactions.sh: the database %s still has sessions after %ss: %s\n' "$name" "$waited" "$(tr '\n' ';' <<<"$sessions")" >&2
      return 1
    fi
    ((waited % 60 != 0)) || st_log "the database $name has sessions after ${waited}s, each asked to end: $(tr '\n' ';' <<<"$sessions")"
    sleep 5
    waited=$((waited + 5))
  done
  st_admin_psql -c "drop database if exists \"$name\" with (force)" && return 0
  printf 'short-transactions.sh: could not drop the database %s\n' "$name" >&2
  return 1
}

st_stop_pid() {
  local pid=${1:-} waited=0
  [[ -n "$pid" ]] || return 0
  kill -TERM "$pid" 2>/dev/null || return 0
  while [[ "$waited" -lt 100 ]] && kill -0 "$pid" 2>/dev/null; do
    sleep 0.2
    waited=$((waited + 1))
  done
  kill -KILL "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
}

# st_copy_server_logs: copies the named server logs and every second boot and command log,
# including earlier attempts preserved by st_write_boot_script before another invocation reuses
# a name. R3 reads every serving-process log, and command logs that contain an observer start.
declare -A st_log_names=()
st_copy_server_logs() {
  local name log
  [[ -n "$baseline_work" && -n "$st_out" ]] || return 0
  for name in "${!st_log_names[@]}"; do
    if [[ -f "$baseline_work/logs/$name.log" ]]; then
      cp "$baseline_work/logs/$name.log" "$st_out/logs/${st_log_names[$name]}" || return 1
    fi
  done
  for log in "$baseline_work"/logs/boot-*.log "$baseline_work"/logs/command-*.log; do
    [[ -f "$log" ]] || continue
    cp "$log" "$st_out/logs/" || return 1
  done
  return 0
}

# st_rollback_rows CONNINFO: once no Dispatch process writes, reads by key the rows that the
# server logs' statement-timeout rollback lines name (short-transactions.ts rollback-rows), for the
# analysis' table of them; a failed read leaves that table's committed counts unknown.
st_rollback_rows() {
  ST_ROLLBACK_DATABASE="$1" bun "$st_ts" rollback-rows --database-env ST_ROLLBACK_DATABASE \
    --run "$st_out" --out "$st_out/rollback-rows.json" >>"$st_out/logs/rollback-rows.log" 2>&1 ||
    st_log "the rows of the statement-timeout rollbacks were not read (logs/rollback-rows.log)"
}

# st_write_boot_script FILE: writes the program the lock-wait phase boots a second server under
# test with (short-transactions.ts bootServer): `bash FILE NAME [NAME=VALUE...]` boots the drive's
# binary on the run's database through lib-baseline.sh's own baseline_boot, with the harness's
# settings, bearer and sign-in key, BASELINE_EXTRA_ENV's pairs and each NAME=VALUE pair added,
# which baseline_read_extra_env checks as it checks the caller's; a BASELINE_ENVOY_URL pair is
# the harness's own input instead, the listener that server delivers through (lib-baseline.sh);
# logs it as NAME.log among the harness's logs; prints `listening <address> <pid>` once it
# listens; and on SIGTERM stops it and exits. It reads what it boots from the ST_BOOT_* variables
# the lock-wait phase's command sets, so no bearer or key is written into the file.
st_write_boot_script() {
  cat >"$1" <<'BOOT' || st_die "could not write $1"
set -euo pipefail
# shellcheck source=/dev/null
. "$ST_BOOT_LIB"
baseline_workspace=$ST_BOOT_WORKSPACE
baseline_work=$ST_BOOT_WORK
baseline_token=$ST_BOOT_TOKEN
baseline_signin_key=$ST_BOOT_SIGNIN_KEY
BASELINE_LISTEN_LIMIT=$ST_BOOT_LISTEN_LIMIT
BASELINE_EXTRA_ENV=$ST_BOOT_EXTRA_ENV
BASELINE_ENVOY_URL=""
BASELINE_NATS_URL=""
name=$1
shift
# A retry or another invocation can reuse NAME. Preserve the completed process's whole log
# before baseline_boot or the command's redirection can truncate it. The current invocation
# keeps NAME.log because the site's proof reads that path.
if [[ -f "$baseline_work/logs/$name.log" ]]; then
  attempt=1
  while [[ -e "$baseline_work/logs/$name-paused-attempt-$attempt.log" ]]; do
    attempt=$((attempt + 1))
  done
  mv "$baseline_work/logs/$name.log" "$baseline_work/logs/$name-paused-attempt-$attempt.log"
fi
if [[ "${1:-}" == --command ]]; then
  shift
  case "${1:-}" in
    backfill-block-ids) [[ "$#" == 1 ]] || exit 2; application=short-transactions-backfill ;;
    project-owner) [[ "$#" == 3 ]] || exit 2; application=short-transactions-project-owner ;;
    lens-kind-add) [[ "$#" == 9 ]] || exit 2; application=short-transactions-lens-kind-add ;;
    backfill-graph-store) [[ "$#" == 1 ]] || exit 2; application=short-transactions-backfill-graph-store ;;
    backfill-anchor-blocks) [[ "$#" == 1 ]] || exit 2; application=short-transactions-backfill-anchor-blocks ;;
    restore-answered-asks) [[ "$#" == 3 && "$2" == --project ]] || exit 2; application=short-transactions-restore-answered-asks ;;
    *) exit 2 ;;
  esac
  # ST_COMMAND_SPEC_ROOTS is the command's DISPATCH_SPEC_ROOTS (short-transactions.ts runCommand):
  # the restore reads the roots of The Spec as the server does.
  exec env -i PATH="$PATH" HOME=/nonexistent TMPDIR="$baseline_work" \
    DATABASE_URL="$ST_BOOT_DATABASE_URL" PGAPPNAME="$application" \
    DISPATCH_SPEC_ROOTS="${ST_COMMAND_SPEC_ROOTS:-}" \
    "$ST_BOOT_BINARY" "$@" >"$baseline_work/logs/$name.log" 2>&1
fi
for pair in "$@"; do
  case "$pair" in
    BASELINE_ENVOY_URL=*) BASELINE_ENVOY_URL=${pair#BASELINE_ENVOY_URL=} ;;
    BASELINE_NATS_URL=*) BASELINE_NATS_URL=${pair#BASELINE_NATS_URL=} ;;
    *) BASELINE_EXTRA_ENV+=$'\n'"$pair" ;;
  esac
done
baseline_read_listen_limit
baseline_read_extra_env
baseline_boot_pid=""
# stop_boot ends the server: SIGTERM, then the server's own stop grace (stopGrace, 30 s in
# cmd/dispatch/shutdown.go) and 5 s more before SIGKILL, so that its transaction observer writes
# its stop record. baseline_stop_pid kills at 10 s, which a shutdown still settling documents or
# finishing a delivery outlasts, and R3 then reads the killed process as interrupted.
stop_boot() {
  local pid=${1:-} waited=0
  [[ -n "$pid" ]] || return 0
  kill -TERM "$pid" 2>/dev/null || return 0
  while [[ "$waited" -lt 175 ]] && kill -0 "$pid" 2>/dev/null; do
    sleep 0.2
    waited=$((waited + 1))
  done
  kill -KILL "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
}
# The server goes whenever this program ends: on SIGTERM, and on a boot baseline_boot failed.
trap 'stop_boot "$baseline_boot_pid"' EXIT
trap 'exit 0' TERM
baseline_boot "$name" "$ST_BOOT_BINARY" "$ST_BOOT_DATABASE_URL"
printf 'listening %s %s\n' "$baseline_boot_url" "$baseline_boot_pid"
wait "$baseline_boot_pid" || true
BOOT
}

# st_start_listener NATSD LISTENER ISSUER BUCKETS: starts, for the lock-wait phase alone, a NATS
# server with JetStream on a store of this run's own and an Envoy listener on it, as
# scripts/e2e's own runs start them (envoy-session-delivery.sh): natsd binds a port the kernel
# chooses on a loopback address it claims for itself, never 127.0.0.1 on Linux
# (internal/testnats/cmd/natsd), and names both in its log, so the listener and the load dial the
# address that line names; the listener adopts a loopback socket held-port.py passes to it, with
# no gap in which another process can take its port. Each inherits no caller's credentials. No
# listener creates a bucket it copies, so BUCKETS (internal/testnats/cmd/fixturebuckets) makes them
# on natsd before the listener starts.
# It sets st_listener_url once the listener reports itself healthy. Only the auxiliary server
# boots against it; the measured server keeps the refused port 1 throughout the load.
st_start_listener() {
  local natsd=$1 listener=$2 oidc_issuer=$3 buckets=$4 waited=0 line nats_address port issuer_url=""
  # The same local issuer, audience and principal as scripts/e2e/lib/dispatch-identity.sh.
  # It rotates the token file for the whole phase, including an hourly sweep's wait.
  local audience=envoy-listener-e2e principal=system:serviceaccount:e2e:dispatch
  st_listener_identity="$st_work/dispatch-listener-token"
  env -i PATH="$PATH" HOME=/nonexistent "$oidc_issuer" \
    --token "$audience=$principal=$st_listener_identity" >"$st_out/logs/dev-oidc-issuer.log" 2>&1 &
  st_oidc_pid=$!
  until [[ -n "$issuer_url" && -s "$st_listener_identity" ]]; do
    line="$(grep -m 1 'issuer listening url=' "$st_out/logs/dev-oidc-issuer.log" 2>/dev/null)" || line=""
    [[ "$line" =~ url=([^[:space:]]+) ]] && issuer_url=${BASH_REMATCH[1]}
    kill -0 "$st_oidc_pid" 2>/dev/null || st_die "the local identity issuer exited; see logs/dev-oidc-issuer.log"
    [[ "$waited" -lt 300 ]] || st_die "the local identity issuer gave no URL and token within 60 s"
    sleep 0.2
    waited=$((waited + 1))
  done
  waited=0
  mkdir -p "$st_work/nats-store" "$st_work/nats-home" "$st_work/listener-home" ||
    st_die "could not make the listener's directories"
  env -i PATH="$PATH" HOME="$st_work/nats-home" "$natsd" -p -1 -m -1 -js -store_dir "$st_work/nats-store" \
    >"$st_out/logs/natsd.log" 2>&1 &
  st_natsd_pid=$!
  nats_address=""
  until [[ -n "$nats_address" ]]; do
    line="$(grep -m 1 'Listening for client connections on' "$st_out/logs/natsd.log" 2>/dev/null)" || line=""
    [[ "$line" =~ connections\ on\ ([^[:space:]]+:[0-9]+)[[:space:]]*$ ]] && nats_address=${BASH_REMATCH[1]} && break
    kill -0 "$st_natsd_pid" 2>/dev/null || st_die "natsd exited: $(tail -n 5 "$st_out/logs/natsd.log")"
    [[ "$waited" -lt 150 ]] || st_die "natsd reported no client address within 30 s"
    sleep 0.2
    waited=$((waited + 1))
  done
  env -i PATH="$PATH" HOME=/nonexistent "$buckets" -url "nats://$nats_address" \
    >"$st_out/logs/fixture-buckets.log" 2>&1 ||
    st_die "the listener's buckets could not be made: $(tail -n 5 "$st_out/logs/fixture-buckets.log")"
  env -i PATH="$PATH" HOME="$st_work/listener-home" ENVOY_LISTEN_HOST=127.0.0.1 \
    ENVOY_OIDC_ISSUER="$issuer_url" ENVOY_OIDC_AUDIENCE="$audience" ENVOY_DISPATCH_PRINCIPAL="$principal" \
    ENVOY_MACHINE_ID=short-transactions NATS_URLS="nats://$nats_address" \
    python3 "$st_root/scripts/e2e/lib/held-port.py" exec --fd-env ENVOY_LISTEN_FD \
    --port-file "$st_work/listener.port" --env 'PORT={port}' -- "$listener" \
    >"$st_out/logs/listener.log" 2>&1 &
  st_listener_pid=$!
  waited=0
  until [[ -s "$st_work/listener.port" ]]; do
    kill -0 "$st_listener_pid" 2>/dev/null || st_die "the listener exited before adopting its socket"
    [[ "$waited" -lt 150 ]] || st_die "the listener adopted no socket within 30 s"
    sleep 0.2
    waited=$((waited + 1))
  done
  port="$(<"$st_work/listener.port")"
  waited=0
  until curl -fsS --max-time 2 "http://127.0.0.1:$port/healthz" 2>/dev/null | grep -q '"healthy"'; do
    kill -0 "$st_listener_pid" 2>/dev/null || st_die "the listener exited: $(tail -n 5 "$st_out/logs/listener.log")"
    [[ "$waited" -lt 450 ]] || st_die "the listener was not healthy within 90 s"
    sleep 0.2
    waited=$((waited + 1))
  done
  st_listener_url="http://127.0.0.1:$port"
  st_nats_url="nats://$nats_address"
}

# st_sampler_failure NAME STATUS LOG: why a sampler process the recipe waited for ended badly, for
# st_die: its exit status, or the signal that ended the process its $! named (status 128+N), and
# its log's last lines, or that its log is empty.
st_sampler_failure() {
  local how="exited $2" said
  (($2 > 128)) && how="was ended by signal $(($2 - 128)) (exit $2)"
  said="$(tail -n 5 "$3")"
  printf 'the %s %s: %s' "$1" "$how" "${said:-its log is empty}"
}

# st_start_samplers: the activity, clock and lock samplers of the drive's database, each its own
# process, inside st_drive, whose locals it reads, until st_stop_samplers. A lock-wait phase's
# drives read their live journals for each drive's node-pause evidence (short-transactions.ts
# LiveSamplerReader), so every lock-wait phase runs under them, a meaning-only drive's too.
st_start_samplers() {
  # The samplers and the lock-wait phase's holders log in as the administrative role, never as the
  # Dispatch role: its role default of transaction_timeout (role-timer) would cut a holder past 5 s,
  # and a backend of the Dispatch role is Dispatch's code alone (Verification v30 rule (1)).
  st_log "sampling pg_stat_activity of $database every ${interval_ms} ms"
  ST_SAMPLE_DATABASE="$admin_conninfo" bun "$st_ts" sample --database-env ST_SAMPLE_DATABASE \
    --interval-ms "$interval_ms" --out "$st_out/samples.ndjson.gz" --ready "$st_work/sampler.ready" \
    >"$st_out/logs/sampler.log" 2>&1 &
  st_sampler_pid=$!
  local waited=0
  until [[ -s "$st_work/sampler.ready" ]]; do
    kill -0 "$st_sampler_pid" 2>/dev/null || st_die "the sampler exited: $(tail -n 5 "$st_out/logs/sampler.log")"
    [[ "$waited" -lt 300 ]] || st_die "the sampler took no sample within 60 s"
    sleep 0.2
    waited=$((waited + 1))
  done
  # The clock and lock readers have their own processes, connections and schedules.
  ST_SAMPLE_DATABASE="$admin_conninfo" bun "$st_ts" clock-sample --database-env ST_SAMPLE_DATABASE \
    --interval-ms "$interval_ms" --out "$st_out/clock-samples.ndjson.gz" --ready "$st_work/clock-sampler.ready" \
    >"$st_out/logs/clock-sampler.log" 2>&1 &
  st_clock_pid=$!
  waited=0
  until [[ -s "$st_work/clock-sampler.ready" ]]; do
    kill -0 "$st_clock_pid" 2>/dev/null ||
      st_die "the clock sampler exited: $(tail -n 5 "$st_out/logs/clock-sampler.log")"
    [[ "$waited" -lt 300 ]] || st_die "the clock sampler took no sample within 60 s"
    sleep 0.2
    waited=$((waited + 1))
  done
  ST_SAMPLE_DATABASE="$admin_conninfo" bun "$st_ts" lock-sample --database-env ST_SAMPLE_DATABASE \
    --interval-ms "$interval_ms" --out "$st_out/lock-samples.ndjson.gz" --ready "$st_work/lock-sampler.ready" \
    >"$st_out/logs/lock-sampler.log" 2>&1 &
  st_lock_sampler_pid=$!
  waited=0
  until [[ -s "$st_work/lock-sampler.ready" ]]; do
    kill -0 "$st_lock_sampler_pid" 2>/dev/null ||
      st_die "the lock sampler exited: $(tail -n 5 "$st_out/logs/lock-sampler.log")"
    [[ "$waited" -lt 300 ]] || st_die "the lock sampler took no sample within 60 s"
    sleep 0.2
    waited=$((waited + 1))
  done
}

# Stop the sampler processes, letting each close its stream and write its counts; the window's
# refusal backlog sampler takes its last read and writes refusal-backlog.json on the same signal. A
# meaning-only drive starts none: it has no window whose refusals it would read.
st_stop_samplers() {
  local sampler_status=0 clock_status=0 lock_status=0 backlog_status=0
  kill -TERM "$st_sampler_pid" "$st_clock_pid" "$st_lock_sampler_pid" 2>/dev/null || true
  [[ -z "$st_backlog_pid" ]] || kill -TERM "$st_backlog_pid" 2>/dev/null || true
  wait "$st_sampler_pid" || sampler_status=$?
  wait "$st_clock_pid" || clock_status=$?
  wait "$st_lock_sampler_pid" || lock_status=$?
  [[ -z "$st_backlog_pid" ]] || wait "$st_backlog_pid" || backlog_status=$?
  st_sampler_pid=""
  st_clock_pid=""
  st_lock_sampler_pid=""
  st_backlog_pid=""
  [[ "$sampler_status" -eq 0 ]] ||
    st_die "$(st_sampler_failure sampler "$sampler_status" "$st_out/logs/sampler.log")"
  [[ "$clock_status" -eq 0 ]] ||
    st_die "$(st_sampler_failure "clock sampler" "$clock_status" "$st_out/logs/clock-sampler.log")"
  [[ "$lock_status" -eq 0 ]] ||
    st_die "$(st_sampler_failure "lock sampler" "$lock_status" "$st_out/logs/lock-sampler.log")"
  [[ "$backlog_status" -eq 0 ]] ||
    st_die "$(st_sampler_failure "refusal backlog sampler" "$backlog_status" "$st_out/logs/refusal-backlog.log")"
}

st_cleanup() {
  local rc=$1 name pid
  trap - EXIT INT TERM
  set +e
  st_stop_pid "$st_sampler_pid"
  st_stop_pid "$st_clock_pid"
  st_stop_pid "$st_lock_sampler_pid"
  st_stop_pid "$st_backlog_pid"
  st_stop_pid "$st_key_fill_pid"
  st_stop_pid "$st_load_pid"
  st_stop_pid "$st_top_issue_pid"
  st_stop_pid "$st_listener_pid"
  st_stop_pid "$st_oidc_pid"
  st_stop_pid "$st_natsd_pid"
  for pid in "${st_writer_pids[@]}" "${st_drain_pids[@]}"; do
    st_stop_pid "$pid"
  done
  baseline_stop_server
  st_copy_server_logs || rc=1
  baseline_stop
  [[ -z "$st_stub_paused" || -z "$st_stub_pid" ]] || kill -CONT "$st_stub_pid" 2>/dev/null
  st_stop_pid "$st_stub_pid"
  if [[ -n "$st_out" && -n "$st_work" && -f "$st_work/stub-embed.log" ]]; then
    cp "$st_work/stub-embed.log" "$st_out/logs/stub-embed.log"
  fi
  # In a subshell: a supervisor that stopped answering ends the request with st_die, which then
  # fails this restore, prints why and leaves the drops and removals below to run, the private
  # recovery credentials and barrier state in st_work among them.
  if [[ -n "$st_barrier_state" && -f "$st_barrier_state" ]]; then
    (st_pg barrier none --action restore --state "$st_barrier_state" \
      --out "$st_out/recovery-snapshot.json") || rc=1
  fi
  # A failed drop fails the command, but the removals below still run.
  [[ -z "$st_stats_database" ]] || st_drop_database "$st_stats_database" || rc=1
  if [[ -z "$st_keep_databases" ]]; then
    for name in "${st_created_databases[@]}"; do
      st_drop_database "$name" || rc=1
    done
  fi
  [[ -z "$st_partial" ]] || rm -f "$st_partial"
  [[ -z "$st_work" ]] || rm -rf "$st_work"
  exit "$rc"
}

st_arm_cleanup() {
  trap 'st_cleanup "$?"' EXIT
  trap 'st_cleanup 130' INT
  trap 'st_cleanup 143' TERM
}

# st_start_stub LOADGEN PORT [QUERY_VECTORS [CONTROL]]: starts loadgen's stub embedder
# (loadtest/stubembed.go) on PORT with a key and certificate of this run's own, and waits for it
# to serve. The port is fixed rather than chosen by the kernel: it is part of the embedder's
# identity (azure:<host:port>/<deployment>), which every vector of the fixture carries. With
# QUERY_VECTORS the stub answers each search query that file names with its vector
# (-query-vectors): a drive gives it the fixture's, and a fixture, which sends no search, none.
# With CONTROL it serves its throttle control (-throttle-control), which a diagnostic's writer
# drives arm for their own target's text alone (short-transactions.ts armThrottle); armed by
# nothing, it answers every batch as without it.
st_start_stub() {
  local loadgen=$1 port=$2 query_vectors=${3:-} control=${4:-} waited=0
  local calibration=()
  [[ -z "$query_vectors" ]] || calibration=(-query-vectors "$query_vectors")
  [[ -z "$control" ]] || calibration+=(-throttle-control)
  (umask 077 && openssl rand -hex 24 >"$st_work/stub-key") || st_die "could not make the stub's key"
  "$loadgen" stub-embed -key-file "$st_work/stub-key" -listen "127.0.0.1:$port" \
    -cert-out "$st_work/stub-embed.pem" "${calibration[@]}" >"$st_work/stub-embed.log" 2>&1 &
  st_stub_pid=$!
  until grep -q "serving https://127.0.0.1:$port" "$st_work/stub-embed.log" 2>/dev/null; do
    kill -0 "$st_stub_pid" 2>/dev/null ||
      st_die "the stub embedder exited: $(tail -n 5 "$st_work/stub-embed.log")"
    [[ "$waited" -lt 300 ]] || st_die "the stub embedder did not serve within 60 s"
    sleep 0.2
    waited=$((waited + 1))
  done
}

# st_server_inputs COMMIT BINARY PORT LISTEN_LIMIT: sets what baseline_start reads: the server by
# commit or binary, the run's database (st_conninfo), the stub embedder's settings as
# BASELINE_EXTRA_ENV pairs, and the listening limit. DISPATCH_TOKEN is empty, so lib-baseline.sh
# makes a random bearer, which every server of the run accepts. None is exported: baseline_start
# reads the shell's own variables, and its boot clears the environment of every server. The
# measured server runs with NATS off (BASELINE_NATS_URL empty), so neither its outbox nor its
# mention sends read the copy rule; a run that inherits BASELINE_NATS_URL is refused, since
# lib-baseline.sh would boot it with NATS.
# shellcheck disable=SC2034 # lib-baseline.sh reads them
st_server_inputs() {
  local commit=$1 binary=$2 port=$3
  [[ -z "${BASELINE_NATS_URL:-}" ]] ||
    st_refuse "BASELINE_NATS_URL is set, but the measured server runs with NATS off: the recipe starts NATS for its second boots alone"
  BASELINE_NATS_URL=""
  BASELINE_SHA=""
  BASELINE_BINARY=""
  if [[ -n "$binary" ]]; then
    BASELINE_BINARY="$binary"
  else
    BASELINE_SHA="$commit"
  fi
  DATABASE_URL="$st_conninfo"
  DISPATCH_TOKEN=""
  BASELINE_LISTEN_LIMIT="$4"
  BASELINE_EXTRA_ENV="DISPATCH_EMBEDDER=azure
DISPATCH_AZURE_EMBED_ENDPOINT=https://127.0.0.1:$port
DISPATCH_AZURE_EMBED_KEY_FILE=$st_work/stub-key
DISPATCH_AZURE_EMBED_DEPLOYMENT=$st_deployment
DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=$st_tokens_per_minute
SSL_CERT_FILE=$st_work/stub-embed.pem
DISPATCH_TRANSACTION_EVIDENCE_AFTER=2500ms
DISPATCH_TRANSACTION_SPANS_AFTER=1s
DISPATCH_TRANSACTION_SPANS_ROUND_TRIPS_AFTER=70"
}

# st_reboot NAME: starts the same server again, on the same database with the same bearer and
# signing key, through the harness's own boot, with NATS off as st_server_inputs left it, and waits
# for it to listen.
# shellcheck disable=SC2154 # lib-baseline.sh assigns them
st_reboot() {
  BASELINE_NATS_URL="" baseline_boot "$1" "$baseline_binary" "$baseline_database_url"
  baseline_pid="$baseline_boot_pid"
  baseline_url="$baseline_boot_url"
}

# st_check_commit COMMIT: the server's /healthz must report the commit the run names.
st_check_commit() {
  local body served
  body="$(curl -fsS --max-time 30 "$baseline_url/healthz")" || st_die "GET /healthz failed"
  served="$(printf '%s' "$body" | bun -e 'let d = ""; process.stdin.on("data", (c) => { d += c; }); process.stdin.on("end", () => { const v = JSON.parse(d).commit; console.log(typeof v === "string" ? v : ""); });')" ||
    st_die "could not read /healthz: $body"
  [[ "$served" == "$1" ]] ||
    st_die "the server reports commit '${served:-none}', not $1: boot a binary built and stamped from that commit"
}

# st_wait_for SECONDS WHAT COMMAND…: runs COMMAND every 10 s until it succeeds, for at most SECONDS.
st_wait_for() {
  local limit=$1 what=$2 waited=0
  shift 2
  until "$@"; do
    [[ "$waited" -lt "$limit" ]] || st_die "$what did not happen within ${limit}s"
    kill -0 "$baseline_pid" 2>/dev/null || st_die "the server exited while waiting for $what"
    sleep 10
    waited=$((waited + 10))
  done
}

# st_wait_draining STALL EVERY WHAT LOG COMMAND…: runs COMMAND every EVERY seconds until it
# succeeds. COMMAND prints one line whose NAME=N words are the counts still owed. The wait goes on
# while any count reaches a new low, and dies once none has for STALL seconds, naming them. Each
# poll appends to LOG the seconds waited, the line and how fast each count fell since the poll
# before, an hour, which is also printed every five minutes. Every server the stage booted must
# stay up.
st_wait_draining() {
  local stall=$1 every=$2 what=$3 log=$4 waited=0 progressed=0 counts word name value rates pid
  local -a words
  local -A low=() last=()
  shift 4
  while true; do
    counts="$("$@")" && break
    rates=""
    read -ra words <<<"$counts"
    for word in "${words[@]}"; do
      [[ "$word" =~ ^([a-z_]+)=([0-9]+)$ ]] || continue
      name=${BASH_REMATCH[1]} value=${BASH_REMATCH[2]}
      if [[ -z "${low[$name]:-}" ]]; then
        low[$name]=$value
      elif ((value < low[$name])); then
        low[$name]=$value
        progressed=$waited
      fi
      [[ -z "${last[$name]:-}" ]] || rates+=" $name $(((last[$name] - value) * 3600 / every))"
      last[$name]=$value
    done
    printf '%s %s;%s\n' "$waited" "${counts:-unread}" "${rates:+ falling an hour:$rates}" >>"$log" ||
      st_die "could not write $log"
    ((waited - progressed < stall)) ||
      st_die "$what stalled: no owed count fell for ${stall}s; still owed: ${counts:-unread}"
    ((waited % 300 >= every)) || st_log "$what: ${waited}s, still owed: ${counts:-unread};${rates:+ falling an hour:$rates}"
    for pid in "$baseline_pid" "${st_drain_pids[@]}"; do
      kill -0 "$pid" 2>/dev/null || st_die "a server exited while waiting for $what"
    done
    sleep "$every"
    waited=$((waited + every))
  done
  printf '%s %s\n' "$waited" "$counts" >>"$log" || st_die "could not write $log"
  st_log "$what happened after ${waited}s: $counts"
}

st_counts_filled() {
  [[ "$(st_psql "$st_conninfo" -tAc 'select exists (select 1 from search_coverage_filled where id)')" == t ]]
}

# st_docs_windowed: every editable document has its block state row and owes no windows.
st_docs_windowed() {
  local answer
  answer="$(st_psql "$st_conninfo" -tA -v ids="$st_doc_ids" <<<"select count(*) filter (where windows_owed_at is null) = cardinality(string_to_array(:'ids', ',')) from document_block_versions where artifact_id = any(string_to_array(:'ids', ',')::uuid[])")" ||
    return 1
  [[ "$answer" == t ]]
}

# The queues a comment's text owes work in, each keyed (kind, id) and drained oldest enqueued_at
# first; st_parent_fix_owed counts those of them the fixture's schema has.
st_comment_queues=(refs_grammar_owed refs_forms_owed refs_result_forms_owed refs_store_forms_owed
  refs_decisions_forms_owed block_grammar_owed)

# st_parent_fix_owed FROM TO: prints, as JSON, the work R25's fix left owed in the fixture: the
# comments it wrote (created from FROM to TO), the issues it changed (updated from FROM to TO),
# their rows still in a comment queue, their comment blocks still owed or owing windows, their rows
# in search_items_queue and search_term_queue, and the document settlements marked from FROM to TO.
# settled is true only once every count of owed work is 0.
st_parent_fix_owed() {
  local from=$1 to=$2 tables queue owed="0"
  tables="$(st_psql "$st_conninfo" -tA <<<"select string_agg(t, ' ') from unnest(string_to_array('${st_comment_queues[*]}', ' ')) t where to_regclass(t) is not null")" ||
    return 1
  for queue in $tables; do
    owed+=" + (select count(*) from $queue q join fix on q.kind = 'comment' and q.id = fix.id)"
  done
  st_psql "$st_conninfo" -tA -v from="$from" -v to="$to" <<SQL
with fix as (select id from comments where created_at between :'from'::timestamptz and :'to'::timestamptz),
changed as (select key from issues where updated_at between :'from'::timestamptz and :'to'::timestamptz),
counted as (
  select (select count(*) from fix) as comments,
         (select count(*) from changed) as issues,
         $owed as queued,
         (select count(*) from comment_block_state s join fix on s.comment_id = fix.id
           where s.owed_at is not null or s.windows_owed_at is not null) as blocks_owed,
         (select count(*) from search_items_queue q
           where (q.kind = 'comment' and q.item_id in (select id::text from fix))
              or (q.kind = 'issue' and q.item_id in (select key from changed))) as search_items_queued,
         (select count(*) from search_term_queue q
           where (q.kind = 'comment' and q.item_id in (select id from fix))
              or (q.kind = 'issue' and q.issue_key in (select key from changed))) as search_terms_queued,
         (select count(*) from doc_settlements_pending
           where marked_at between :'from'::timestamptz and :'to'::timestamptz) as settlements
)
select json_build_object('comments', comments, 'issues', issues, 'queued', queued,
  'blocks_owed', blocks_owed, 'search_items_queued', search_items_queued,
  'search_terms_queued', search_terms_queued, 'settlements', settlements,
  'settled', queued = 0 and blocks_owed = 0 and search_items_queued = 0
             and search_terms_queued = 0 and settlements = 0)
from counted;
SQL
}

# st_parent_fix_settled: the fix's work, as st_parent_fix_owed counts it, all done. The last count
# stays in $st_out/parent-fix-owed.json.
st_parent_fix_settled() {
  st_parent_fix_owed "$st_parent_fix_from" "$st_parent_fix_to" >"$st_out/parent-fix-owed.json" || return 1
  [[ "$(bun "$st_ts" get --file "$st_out/parent-fix-owed.json" --key settled)" == true ]]
}

# st_recipe_sha256: one digest of the recipe's own three files, which the inputs of every run
# carry, so a baseline run and a head run are made by the same recipe.
st_recipe_sha256() {
  printf '%s\n' "$(st_sha256 "$st_root/packages/envoy/scripts/short-transactions.sh")" \
    "$(st_sha256 "$st_ts")" \
    "$(st_sha256 "$st_root/packages/envoy/scripts/lib-baseline.sh")" | sha256sum | cut -d' ' -f1
}

# st_statements CONNINFO DATABASE FILE: writes pg_stat_statements of DATABASE, as the statistics
# database CONNINFO reads them, to FILE: each statement's identity (queryid, userid, dbid,
# toplevel) and the time its counters started (stats_since), its calls, rows, times and shared
# buffers, with the time its shared-block reads took (shared_blk_read_time, PostgreSQL 17's name
# for it; track_io_timing is on). A drive reads them at each boundary of its window, and the
# analysis takes a span's statements as the difference of two readings of the same entry.
# Right after it, it writes the extension's own state beside FILE (FILE less .json, then
# -info.json): the server's clock just before the read of FILE began (read_us), so an entry whose
# stats_since is earlier existed when that read began, pg_stat_statements.max and .save,
# pg_stat_statements_info's dealloc count and stats_reset, and the postmaster's start.
# All three times are microseconds since the epoch. read_us is also left in st_statements_read_us,
# for a caller that orders the read against other events on the server's clock.
# The analysis takes two reads as a pair of the same entries only where both records show the same
# dealloc count, stats_reset and postmaster start: no entry was evicted to make room for another,
# and no reset or restart fell between them. .save is recorded since only with it on does an entry
# outlive a clean restart.
st_statements() {
  local read_us
  read_us=$(st_psql "$1" -tA -c 'select (extract(epoch from clock_timestamp()) * 1000000)::bigint') ||
    st_die "could not read the server's clock before reading pg_stat_statements into $3"
  st_statements_read_us=$read_us
  st_psql "$1" -tA -v name="$2" >"$3" <<'SQL' || st_die "could not read pg_stat_statements into $3"
select coalesce(json_agg(json_build_object('queryid', queryid::text, 'userid', userid::text,
  'dbid', dbid::text, 'toplevel', toplevel, 'stats_since', stats_since::text, 'calls', calls,
  'total_exec_time', total_exec_time, 'max_exec_time', max_exec_time,
  'mean_exec_time', mean_exec_time, 'rows', rows, 'shared_blks_hit', shared_blks_hit,
  'shared_blks_read', shared_blks_read, 'shared_blk_read_time', shared_blk_read_time,
  'query', case when query ~* '^[[:space:]]*(create|alter)[[:space:]]+role[[:space:]]'
    then regexp_replace(query, $$password '[^']*'$$, $$password '<redacted>'$$, 'i')
    else query end) order by total_exec_time desc), '[]')
from pg_stat_statements
where dbid = (select oid from pg_database where datname = :'name');
SQL
  local info="${3%.json}-info.json"
  st_psql "$1" -tA -v read_us="$read_us" >"$info" <<'SQL' || st_die "could not read pg_stat_statements' own state into $info"
select json_build_object('read_us', :'read_us'::bigint,
  'pg_stat_statements_max', current_setting('pg_stat_statements.max')::int,
  'pg_stat_statements_save', current_setting('pg_stat_statements.save')::bool,
  'dealloc', dealloc, 'stats_reset_us', (extract(epoch from stats_reset) * 1000000)::bigint,
  'postmaster_start_us', (extract(epoch from pg_postmaster_start_time()) * 1000000)::bigint)
from pg_stat_statements_info;
SQL
}

# st_storage_gate BEFORE AFTER OUT UNPROVEN: the storage gate over two reads st_statements wrote in
# st_out (short-transactions.ts storage-gate, written to st_out/OUT): it stops the drive, refusing
# with the figure, where the embedding commit read faster than min_ms_per_block over at least
# min_blocks blocks between them. A pair of fewer blocks, or no valid pair, proves nothing: with
# UNPROVEN refuse it stops the drive too, since an unknown speed admits no run; with UNPROVEN
# read-again it leaves the decision to the caller's later read.
st_storage_gate() {
  local status=0 verdict=""
  bun "$st_ts" storage-gate --run "$st_out" --before "$1" --after "$2" \
    --min-ms-per-block "$min_ms_per_block" --min-blocks "$min_blocks" \
    --out "$st_out/$3" >>"$st_out/logs/storage-gate.log" 2>&1 || status=$?
  if [[ "$status" -eq 0 || "$status" -eq 2 || "$status" -eq 3 ]]; then
    verdict="$(bun "$st_ts" get --file "$st_out/$3" --key verdict 2>/dev/null)" || verdict=""
  fi
  case "$verdict" in
    pass) ;;
    refuse) st_refuse "the storage reads faster than $min_ms_per_block ms a block ($3): $(tail -n 1 "$st_out/logs/storage-gate.log")" ;;
    unproven)
      [[ "$4" == read-again ]] ||
        st_refuse "the storage gate proves no speed between $1 and $2 ($3), and an unknown speed admits no run: $(tail -n 1 "$st_out/logs/storage-gate.log")"
      ;;
    *) st_die "the storage gate could not read $1 and $2 (logs/storage-gate.log)" ;;
  esac
  st_log "$(tail -n 1 "$st_out/logs/storage-gate.log")"
}

# st_evidence_boot: the server baseline_boot started last (its log, baseline_log) must have taken
# DISPATCH_TRANSACTION_EVIDENCE_AFTER at 2500 ms (its "dispatch: transaction evidence threshold"
# line, short-transactions.ts transaction-evidence --log), or the drive stops at once, before any
# work whose transactions might need its evidence lines. With --server-repo, a baseline or control
# drive whose server's cmd/dispatch at --server-commit never reads the setting is waived instead
# (evidenceWaiver), and evidence-waiver.json says why; a head keeps the check.
st_evidence_boot() {
  local arm=head waiver=()
  [[ "$expect" != baseline && "$expect" != control ]] || arm=base
  [[ -z "$server_repo" ]] || waiver=(--arm "$arm" --server-repo "$server_repo" --server-commit "$commit"
    --url "$baseline_boot_url" --token-env ST_EVIDENCE_TOKEN --waiver-out "$st_out/evidence-waiver.json")
  # shellcheck disable=SC2154 # lib-baseline.sh assigns them
  ST_EVIDENCE_TOKEN="$baseline_token" bun "$st_ts" transaction-evidence --log "$baseline_log" "${waiver[@]}" \
    >>"$st_out/logs/transaction-evidence.log" 2>&1 ||
    st_refuse "the server of $baseline_log did not take the transaction evidence setting: $(tail -n 1 "$st_out/logs/transaction-evidence.log")"
}

# st_counted_base: whether this drive is the counted base (--expect baseline with no lock-wait
# phase), inside st_drive, whose locals it reads. It runs as main runs in production, with no role
# default: a commit the role's 5 s cuts never enters pg_stat_statements, so under it the base would
# give no time per block read. Every other drive and every cold case runs under the role's timer.
st_counted_base() {
  [[ "${expect:-}" == baseline && "${lock_waits:-}" == none ]]
}

# st_timer_mark WINDOW start|end: reads the Dispatch role's defaults at a window's start, with the
# census of every backend of the run's database, or at its end, into role-timer.json
# (short-transactions.ts role-timer --action mark), inside st_drive, whose locals it reads. A read
# that fails leaves the mark missing, which the analysis fails the run on. The counted base, which
# makes no role default, reads none.
st_timer_mark() {
  ! st_counted_base || return 0
  ST_TIMER_DATABASE="$admin_conninfo" bun "$st_ts" role-timer --action mark --database-env ST_TIMER_DATABASE \
    --role "$st_app_role" --window "$1" --at "$2" --record "$st_out/role-timer.json" \
    >>"$st_out/logs/role-timer.log" 2>&1 ||
    st_log "the role's defaults were not read at $1's $2 (logs/role-timer.log): the analysis fails the run on it"
}

# st_timer_setup: the length proof by the database's own timer (Verification v30,
# short-transactions.ts timerJudgement), inside st_drive, whose locals it reads: the inventory of
# the tested commit's timers, read through git from --server-repo or else the workspace, and the
# Dispatch role's defaults in the run's database, made after the first boot's migrations and
# background builds and before the measured boot, so every Dispatch login of the window takes
# them. Dispatch's own connection string is read for startup options of either. The counted base
# makes none (st_counted_base).
st_timer_setup() {
  ! st_counted_base || return 0
  bun "$st_ts" timer-inventory --repo "${server_repo:-$baseline_workspace}" --commit "$commit" \
    --out "$st_out/timer-inventory.json" >"$st_out/logs/timer-inventory.log" 2>&1 ||
    st_log "the inventory of $commit's timers could not be read (logs/timer-inventory.log): the analysis fails the run on it"
  ST_TIMER_DATABASE="$admin_conninfo" ST_TIMER_APP="$st_conninfo" bun "$st_ts" role-timer --action set \
    --database-env ST_TIMER_DATABASE --app-dsn-env ST_TIMER_APP --role "$st_app_role" --window cold \
    --timeout-ms 5000 --record "$st_out/role-timer.json" >>"$st_out/logs/role-timer.log" 2>&1 ||
    st_die "the Dispatch role's timeouts could not be set (logs/role-timer.log)"
}

# st_spans_wait: a span still open at the window's end counts until it ends, so the measured
# server serves until each span its log names open has its end record, for at most 60 s
# (short-transactions.ts spans-wait); one still open then is unproven in the analysis.
st_spans_wait() {
  bun "$st_ts" spans-wait --log "$baseline_log" --limit-s 60 >>"$st_out/logs/spans-wait.log" 2>&1 ||
    st_log "$(tail -n 1 "$st_out/logs/spans-wait.log")"
}

# st_index_ratio CONNINFO: as the administrative role, on the run's copy CONNINFO names, refuses
# the run unless the fixture's embeddings_cosine is at least 2.58 times shared_buffers, the
# pressure production's index put on its buffer cache in the sampled hour, so that the measured
# window reads that index from outside the buffer cache as production did rather than from a cache
# that holds it. Before the check it logs the fixture's ratio, and writes it to index-ratio.json,
# beside that hour's 2.58 and today's: production's index of 47,028,830,208 bytes against the
# 68 GB of shared_buffers INFRA read since, about 0.69. Today's figure is information only.
st_index_ratio() {
  local sizes
  sizes="$(st_psql "$1" -tA -F' ' -c "select pg_relation_size('embeddings_cosine'::regclass),
    pg_size_bytes(current_setting('shared_buffers'))")" || st_die "could not read embeddings_cosine's size"
  local index_bytes=${sizes% *} buffers_bytes=${sizes#* }
  [[ "$index_bytes" =~ ^[0-9]+$ && "$buffers_bytes" =~ ^[1-9][0-9]*$ ]] ||
    st_die "could not read embeddings_cosine's size and shared_buffers ('$sizes')"
  local hundredths=$((index_bytes * 100 / buffers_bytes))
  local ratio
  printf -v ratio '%d.%02d' $((hundredths / 100)) $((hundredths % 100))
  printf '{"fixture_embeddings_cosine_bytes": %s, "shared_buffers_bytes": %s, "fixture_ratio": %s, "sampled_hour_ratio": 2.58, "today_ratio": 0.69}\n' \
    "$index_bytes" "$buffers_bytes" "$ratio" >"$st_out/index-ratio.json" || st_die "could not write index-ratio.json"
  st_log "embeddings_cosine is $index_bytes bytes, $ratio times shared_buffers ($buffers_bytes bytes); production's index was 2.58 times its shared_buffers in the sampled hour, the bound this run is held to, and is about 0.69 times today's 68 GB (information only; index-ratio.json)"
  ((index_bytes * 100 >= buffers_bytes * 258)) ||
    st_refuse "embeddings_cosine is $index_bytes bytes, less than 2.58 times shared_buffers ($buffers_bytes bytes): start PostgreSQL with shared_buffers of at most $((index_bytes * 100 / 258)) bytes"
}

# st_cache_state CONNINFO LABEL: as the administrative role, on the run's copy CONNINFO names,
# writes cache-state-LABEL.json: what shared_buffers held at that moment, read through
# pg_buffercache (created where the copy lacks it), which reads the buffers' headers and moves no
# page: PostgreSQL's start time, shared_buffers in bytes, the buffers in use, the run database's
# buffers, its twenty relations holding most of them, and each HNSW index of embeddings with its
# size and its buffers; and every index of embeddings with its block reads and hits so far
# (pg_statio_user_indexes) and the database's statistics reset, from which the analysis takes a
# window's share of block accesses that were reads from outside the buffer cache. The session
# that read it is the recipe's own, named in the file. The operating system's page cache is not
# read, and nothing here changes it. It then writes postgres-LABEL.json, PostgreSQL's own
# container's memory at that moment (postgres-record, in that container through st_pg), on the
# data directory st_postgres_setup_record read before any caller runs.
# It records too whether pg_prewarm's automatic prewarm is in force (its library preloaded, its
# setting, any worker of it) and the Dispatch role's oid, by which pg_stat_statements names a
# statement's role, so the analysis tells a pg_prewarm call of the recipe's own from the server's.
st_cache_state() {
  PGAPPNAME=short-transactions-cache-state st_psql "$1" -tA -v label="$2" -v role="$st_app_role" \
    >"$st_out/cache-state-$2.json" <<'SQL' || st_die "could not read shared_buffers' state ($2)"
select pg_backend_pid() as pid, (extract(epoch from backend_start) * 1000000)::bigint as backend_start_us
  from pg_stat_activity where pid = pg_backend_pid() \gset
create extension if not exists pg_buffercache;
with here as materialized (
  select b.relfilenode from pg_buffercache b
   where b.reldatabase = (select oid from pg_database where datname = current_database())
), counted as (
  select c.oid, c.relname, count(*) as buffers
    from here h join pg_class c on h.relfilenode = pg_relation_filenode(c.oid)
   group by c.oid, c.relname
)
select json_build_object(
  'label', :'label', 'pid', :pid, 'backend_start_us', :backend_start_us,
  'application_name', current_setting('application_name'),
  'taken_us', (extract(epoch from clock_timestamp()) * 1000000)::bigint,
  'postmaster_start_us', (extract(epoch from pg_postmaster_start_time()) * 1000000)::bigint,
  'shared_buffers_bytes', pg_size_bytes(current_setting('shared_buffers')),
  'autovacuum', (select json_build_object('count', coalesce(sum(autovacuum_count), 0),
     'autoanalyze_count', coalesce(sum(autoanalyze_count), 0),
     'last_autovacuum', max(last_autovacuum)) from pg_stat_all_tables),
  'block_size', current_setting('block_size')::int,
  'buffers', (select row_to_json(s) from pg_buffercache_summary() s),
  'database_buffers', (select count(*) from here),
  'relations', (select coalesce(json_agg(json_build_object('relation', relname, 'buffers', buffers)
                                         order by buffers desc), '[]')
                  from (select relname, buffers from counted order by buffers desc limit 20) top),
  'hnsw_indexes', (select json_agg(json_build_object('index', c.relname, 'bytes', pg_relation_size(c.oid),
                                                     'buffers', coalesce(n.buffers, 0)) order by c.relname)
                     from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am a on a.oid = c.relam
                     left join counted n on n.oid = c.oid
                    where i.indrelid = 'embeddings'::regclass and a.amname = 'hnsw'),
  'database_stats_reset', (select stats_reset::text from pg_stat_database where datname = current_database()),
  'prewarm', json_build_object('shared_preload_libraries', current_setting('shared_preload_libraries'),
     'autoprewarm', current_setting('pg_prewarm.autoprewarm', true),
     'autoprewarm_workers', (select count(*) from pg_stat_activity where backend_type like 'autoprewarm%')),
  'dispatch_role_oid', (select oid::text from pg_roles where rolname = :'role'),
  'index_statio', (select json_agg(json_build_object('indexrelid', s.indexrelid::text, 'index', s.indexrelname,
                                                     'bytes', pg_relation_size(s.indexrelid),
                                                     'idx_blks_read', s.idx_blks_read, 'idx_blks_hit', s.idx_blks_hit)
                                   order by s.indexrelname)
                     from pg_statio_user_indexes s where s.relid = 'embeddings'::regclass));
SQL
  st_pg record --label "$2" --data "$st_postgres_data" --out "$st_out/postgres-$2.json"
}

# st_database_blocks CONNINFO OUT: as the administrative role, on the run's copy CONNINFO names,
# writes to OUT the database's block hits and reads as pg_stat_database counts them now. A backend
# adds its counts as it exits, so it first waits, at most 30 s, until no other client backend is
# connected to the database, and records how many still were. The counts are every session's, so
# a difference around a step bounds that step's own reads of this database from above, and of no
# other. Beside them, for observation only, it records the sums of blks_hit and blks_read over
# every row of pg_stat_database (a database dropped between two reads takes its counts with it, so
# their difference bounds nothing) and pg_current_wal_lsn().
st_database_blocks() {
  local waited=0 others
  while :; do
    others="$(st_psql "$1" -tAc "select count(*) from pg_stat_activity where datname = current_database() and backend_type = 'client backend' and pid <> pg_backend_pid()")" ||
      st_die "could not read the database's other client backends"
    [[ "$others" == 0 || "$waited" -ge 30 ]] && break
    sleep 1
    waited=$((waited + 1))
  done
  PGAPPNAME=short-transactions-database-blocks st_psql "$1" -tA >"$2" <<'SQL' ||
select json_build_object('blks_hit', blks_hit, 'blks_read', blks_read,
  'other_client_backends', (select count(*) from pg_stat_activity
                             where datname = current_database() and backend_type = 'client backend'
                               and pid <> pg_backend_pid()),
  'cluster_blks_hit', (select sum(blks_hit) from pg_stat_database)::bigint,
  'cluster_blks_read', (select sum(blks_read) from pg_stat_database)::bigint,
  'wal_lsn', pg_current_wal_lsn()::text,
  'taken_us', (extract(epoch from clock_timestamp()) * 1000000)::bigint)
from pg_stat_database where datname = current_database();
SQL
    st_die "could not read pg_stat_database ($2)"
}

# st_resources FILE: writes what the drive ran on to FILE: the processors this machine reports
# (which a container sees whatever its CPU quota) and its CPU model (/proc/cpuinfo's first model
# name), the cgroup's CPU and memory limits where its files say them (v2 cpu.max and memory.max,
# else v1's quota, period and limit), the limits a Job hands in through its Downward API
# (ST_LIMITS_CPU, ST_LIMITS_MEMORY), unset where none, and GOMAXPROCS as this shell has it:
# lib-baseline.sh clears every variable before it starts a server, so a server runs with Go's own
# default, which it reports nowhere. A value no file holds is written null, never guessed.
# A container's CPU is its quota and GOMAXPROCS, which a compared run must share; a node's online
# processors vary with its size within one machine family, and the CPU model fixes the per-core
# speed, so a compared run may run on a node of another size with the same CPU model
# (short-transactions.ts resourcesDiffer).
st_resources() {
  local file=$1 cpu_max="" memory_max="" quota="" period="" limit="" cpu_model=""
  cpu_model="$(grep -m 1 '^model name' /proc/cpuinfo 2>/dev/null)" || cpu_model=""
  cpu_model="${cpu_model#*:}"
  cpu_model="${cpu_model# }"
  # gVisor's /proc/cpuinfo names no model: its model name line says "unknown".
  [[ "$cpu_model" != unknown ]] || cpu_model=""
  [[ ! -r /sys/fs/cgroup/cpu.max ]] || cpu_max="$(</sys/fs/cgroup/cpu.max)"
  [[ ! -r /sys/fs/cgroup/memory.max ]] || memory_max="$(</sys/fs/cgroup/memory.max)"
  [[ ! -r /sys/fs/cgroup/cpu/cpu.cfs_quota_us ]] || quota="$(</sys/fs/cgroup/cpu/cpu.cfs_quota_us)"
  [[ ! -r /sys/fs/cgroup/cpu/cpu.cfs_period_us ]] || period="$(</sys/fs/cgroup/cpu/cpu.cfs_period_us)"
  [[ ! -r /sys/fs/cgroup/memory/memory.limit_in_bytes ]] || limit="$(</sys/fs/cgroup/memory/memory.limit_in_bytes)"
  # PostgreSQL's own container's limits, as postgres-start.json records them: a limit no cgroup
  # file held (cgroup v1, a root cgroup) stays null.
  local pg_limits=()
  [[ ! -f "$st_out/postgres-start.json" ]] ||
    pg_limits=("postgres.memory_max:json-member=$st_out/postgres-start.json:memory_max"
      "postgres.cpu_max:json-member=$st_out/postgres-start.json:cpu_max")
  bun "$st_ts" manifest --out "$file" -- \
    "processors_online:s=$(getconf _NPROCESSORS_ONLN 2>/dev/null || printf '')" \
    "cpu_model:s=$cpu_model" \
    "cgroup.cpu_max:s=$cpu_max" \
    "cgroup.memory_max:s=$memory_max" \
    "cgroup.cpu_cfs_quota_us:s=$quota" \
    "cgroup.cpu_cfs_period_us:s=$period" \
    "cgroup.memory_limit_in_bytes:s=$limit" \
    "downward_api.limits_cpu:s=${ST_LIMITS_CPU:-}" \
    "downward_api.limits_memory:s=${ST_LIMITS_MEMORY:-}" \
    "gomaxprocs_environment:s=${GOMAXPROCS:-}" "${pg_limits[@]}" ||
    st_die "could not record the drive's resources"
}

# st_r3_reading READER NAME FROM TO LOG...: R3's reading program over LOG... from FROM to TO, with
# the measured boot's log as the process that serves the span: NAME.json (its verdict), NAME.txt
# (its text report) and NAME.status (its exit status: 0 pass, 1 nonpassing evidence, 2 unreadable).
st_r3_reading() {
  local reader=$1 name=$2 from=$3 to=$4 status=0
  shift 4
  local args=(long-transactions --from "$from" --to "$to" --process "$st_out/logs/measured.log")
  env -i PATH="$PATH" HOME=/nonexistent "$reader" "${args[@]}" --format json "$@" \
    >"$st_out/$name.json" 2>"$st_out/$name.txt" || status=$?
  env -i PATH="$PATH" HOME=/nonexistent "$reader" "${args[@]}" "$@" >>"$st_out/$name.txt" 2>&1 || true
  printf '%s\n' "$status" >"$st_out/$name.status"
  st_log "R3's reading program over $from to $to exited $status ($name.json, $name.txt)"
}

# --- postgres-start, postgres-stop -----------------------------------------------------------------

# ST_MAINTENANCE_WORK_MEM is production's maintenance_work_mem: its Cloud SQL instance holds
# PostgreSQL's default, 64 MB (pgmigrate.IndexBuildMaintenanceWorkMem cites the reading), and the
# server raises each of its own concurrent index builds to 1 GB. A restored fixture's cluster can
# name another size in its configuration files: the sealed fixture names 16 GB, under which the
# head's background build of the search indexes outgrew PostgreSQL's container and was killed, and
# autovacuum, which takes maintenance_work_mem, could too. So every start of the recipe's
# PostgreSQL passes production's size, and both arms run with it.
ST_MAINTENANCE_WORK_MEM=64MB

# ST_IO_SETTINGS are production's settings of PostgreSQL 18's reads, which decide how long a cold
# read waits behind the other cold readers. Production's pg_settings reads PostgreSQL 18's own
# values for each of them, not the lower effective_io_concurrency and maintenance_io_concurrency
# that Cloud SQL's documentation lists: io_method worker, io_workers 3, effective_io_concurrency 16,
# maintenance_io_concurrency 16 and io_combine_limit 16 blocks (128kB). Every start passes them, so
# both arms read as production does whatever the cluster's files name, and postgres-settings.json
# records them.
ST_IO_SETTINGS="-c io_method=worker -c io_workers=3 -c effective_io_concurrency=16 -c maintenance_io_concurrency=16 -c io_combine_limit=128kB"

# st_postgres_start: initdb where --dir holds no cluster yet, writing the recipe's settings, and
# start it. A --shared-buffers given is passed to the server at every start (-c), so it holds on a
# cluster made earlier or restored from an archive, whose postgresql.conf names the size it was
# made with; with none given, a new cluster gets 2GB and an existing one keeps its own.
# maintenance_work_mem and the I/O settings are passed at every start too (ST_MAINTENANCE_WORK_MEM,
# ST_IO_SETTINGS), whatever the cluster's files name. --commit-timestamps on records each commit's
# time (track_commit_timestamp), which a diagnostic's meaning cases read; a counted run keeps
# PostgreSQL's default, off.
st_postgres_start() {
  local pgbin="" dir="" port="" shared_buffers="" max_connections=400 commit_timestamps=off
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --pgbin) pgbin=${2:-}; st_value "$1" "$pgbin"; shift 2 ;;
      --dir) dir=${2:-}; st_value "$1" "$dir"; shift 2 ;;
      --port) port=${2:-}; st_value "$1" "$port"; shift 2 ;;
      --shared-buffers) shared_buffers=${2:-}; st_value "$1" "$shared_buffers"; shift 2 ;;
      --max-connections) max_connections=${2:-}; st_value "$1" "$max_connections"; shift 2 ;;
      --commit-timestamps) commit_timestamps=${2:-}; st_value "$1" "$commit_timestamps"; shift 2 ;;
      *) st_refuse "postgres-start does not take $1" ;;
    esac
  done
  [[ "$commit_timestamps" == on || "$commit_timestamps" == off ]] ||
    st_refuse "--commit-timestamps takes on or off"
  [[ -n "$pgbin" && -n "$dir" && -n "$port" ]] || st_refuse "postgres-start needs --pgbin, --dir and --port"
  st_executable --pgbin "$pgbin/initdb"
  st_executable --pgbin "$pgbin/pg_ctl"
  st_positive --port "$port"
  st_positive --max-connections "$max_connections"
  [[ -z "$shared_buffers" || "$shared_buffers" =~ ^[0-9]+(kB|MB|GB)$ ]] ||
    st_refuse "--shared-buffers takes a size such as 2GB"
  [[ "$dir" == /* ]] || st_refuse "--dir must be an absolute path"
  [[ "$dir" != *"'"* ]] || st_refuse "--dir must not hold a ' (postgresql.conf quotes it)"
  if [[ ! -f "$dir/data/PG_VERSION" ]]; then
    mkdir -p "$dir/log" || st_die "could not make $dir"
    "$pgbin/initdb" -D "$dir/data" -U postgres --auth=trust --encoding=UTF8 --locale=C.UTF-8 \
      >"$dir/initdb.log" 2>&1 || st_die "initdb failed: $(tail -n 20 "$dir/initdb.log")"
    # Each setting is one the recipe reads or one that keeps its measurement production's:
    # - durable writes (fsync, synchronous_commit, full_page_writes), as Cloud SQL's are;
    # - whole statements in pg_stat_activity (track_activity_query_size), which the samples hold;
    # - pg_stat_statements over every statement, nested ones included, for which paths ran;
    # - auto_explain's plan, with row counts and buffers, of every statement past 5 s, and the
    #   statement log past 1 s, for which part of a long transaction cost the time;
    # - dynamic shared memory in files: a container's /dev/shm is too small for a parallel plan
    #   over a production-sized table, and a parallel worker refused there changes the plan.
    cat >>"$dir/data/postgresql.conf" <<CONF

# short-transactions.sh postgres-start
listen_addresses = '127.0.0.1'
port = $port
unix_socket_directories = '$dir'
max_connections = $max_connections
shared_buffers = '${shared_buffers:-2GB}'
maintenance_work_mem = '$ST_MAINTENANCE_WORK_MEM'
max_wal_size = '16GB'
checkpoint_timeout = '15min'
fsync = on
synchronous_commit = on
full_page_writes = on
dynamic_shared_memory_type = mmap
track_activity_query_size = 65536
track_io_timing = on
shared_preload_libraries = 'pg_stat_statements,auto_explain'
pg_stat_statements.max = 10000
pg_stat_statements.track = all
auto_explain.log_min_duration = '5s'
auto_explain.log_analyze = on
auto_explain.log_timing = off
auto_explain.log_buffers = on
auto_explain.log_nested_statements = on
logging_collector = on
log_directory = '$dir/log'
log_filename = 'postgresql-%Y%m%dT%H%M%S.log'
log_rotation_age = 0
log_rotation_size = 0
log_min_duration_statement = 1000
log_checkpoints = on
log_autovacuum_min_duration = 1000
CONF
  fi
  # The length proof's log (Verification v30, short-transactions.ts timerLog): each line names its
  # user, backend, virtual transaction and session (%c, the backend's start and pid), every login
  # and disconnection is logged, the disconnection after the backend's locks were released, and
  # every lock wait past 100 ms, so a 25P04 or 25P03 is tied to its backend and a backend's end is
  # read from the log. A cluster restored from an archive takes the block at its first start here.
  if ! grep -qx '# short-transactions.sh timer log' "$dir/data/postgresql.conf"; then
    cat >>"$dir/data/postgresql.conf" <<'CONF' || st_die "could not write the timer's log settings"

# short-transactions.sh timer log
log_line_prefix = '%m [%p] %u@%d %a xid=%x vxid=%v session=%c '
log_connections = on
log_disconnections = on
log_lock_waits = on
deadlock_timeout = '100ms'
CONF
  fi
  local settings="-c maintenance_work_mem=$ST_MAINTENANCE_WORK_MEM $ST_IO_SETTINGS -c track_commit_timestamp=$commit_timestamps"
  [[ -z "$shared_buffers" ]] || settings+=" -c shared_buffers=$shared_buffers"
  local options=(-o "$settings")
  "$pgbin/pg_ctl" -D "$dir/data" -l "$dir/postmaster.log" -w -t 300 "${options[@]}" start >/dev/null ||
    st_die "the server did not start: $(tail -n 20 "$dir/postmaster.log")"
  local admin="postgres://postgres@127.0.0.1:$port/postgres?sslmode=disable"
  local app="postgres://dispatch@127.0.0.1:$port/postgres?sslmode=disable"
  psql "$admin" -X -q -v ON_ERROR_STOP=1 \
    -c "do \$\$ begin if not exists (select 1 from pg_roles where rolname = 'dispatch') then create role dispatch login; end if; end \$\$" ||
    st_die "could not create the application role dispatch"
  printf '%s\n' "$admin" >"$dir/admin.dsn"
  printf '%s\n' "$app" >"$dir/app.dsn"
  printf 'administrative DSN (superuser postgres): %s\n' "$admin"
  printf 'application DSN (role dispatch, no superuser): %s\n' "$app"
}

st_postgres_stop() {
  local pgbin="" dir=""
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --pgbin) pgbin=${2:-}; st_value "$1" "$pgbin"; shift 2 ;;
      --dir) dir=${2:-}; st_value "$1" "$dir"; shift 2 ;;
      *) st_refuse "postgres-stop does not take $1" ;;
    esac
  done
  [[ -n "$pgbin" && -n "$dir" ]] || st_refuse "postgres-stop needs --pgbin and --dir"
  "$pgbin/pg_ctl" -D "$dir/data" -m fast -w -t 300 stop
}

# --- fixture ---------------------------------------------------------------------------------------

st_fixture() {
  local admin_env="" app_env="" database="" commit="" binary="" seed="" loadgen="" tooling=""
  local out="" scale=1 fraction="" docs=64 large_every=8 stub_port=18443 settle=7200 listen_limit=3600
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --admin-dsn-env) admin_env=${2:-}; st_value "$1" "$admin_env"; shift 2 ;;
      --app-dsn-env) app_env=${2:-}; st_value "$1" "$app_env"; shift 2 ;;
      --database) database=${2:-}; st_value "$1" "$database"; shift 2 ;;
      --server-commit) commit=${2:-}; st_value "$1" "$commit"; shift 2 ;;
      --server-binary) binary=${2:-}; st_value "$1" "$binary"; shift 2 ;;
      --seed-binary) seed=${2:-}; st_value "$1" "$seed"; shift 2 ;;
      --loadgen-binary) loadgen=${2:-}; st_value "$1" "$loadgen"; shift 2 ;;
      --tooling-commit) tooling=${2:-}; st_value "$1" "$tooling"; shift 2 ;;
      --out) out=${2:-}; st_value "$1" "$out"; shift 2 ;;
      --scale) scale=${2:-}; st_value "$1" "$scale"; shift 2 ;;
      --embedded-fraction) fraction=${2:-}; st_value "$1" "$fraction"; shift 2 ;;
      --editable-docs) docs=${2:-}; st_value "$1" "$docs"; shift 2 ;;
      --large-every) large_every=${2:-}; st_value "$1" "$large_every"; shift 2 ;;
      --stub-port) stub_port=${2:-}; st_value "$1" "$stub_port"; shift 2 ;;
      --settle-timeout) settle=${2:-}; st_value "$1" "$settle"; shift 2 ;;
      --listen-limit) listen_limit=${2:-}; st_value "$1" "$listen_limit"; shift 2 ;;
      *) st_refuse "fixture does not take $1" ;;
    esac
  done
  [[ -n "$admin_env" && -n "$app_env" && -n "$database" && -n "$commit" && -n "$seed" && -n "$loadgen" && -n "$tooling" && -n "$out" ]] ||
    st_refuse "fixture needs --admin-dsn-env, --app-dsn-env, --database, --server-commit, --seed-binary, --loadgen-binary, --tooling-commit and --out"
  require_commands bun curl openssl psql python3 sha256sum
  st_database_name --database "$database"
  st_commit --server-commit "$commit"
  st_commit --tooling-commit "$tooling"
  [[ -z "$binary" ]] || st_executable --server-binary "$binary"
  st_executable --seed-binary "$seed"
  st_executable --loadgen-binary "$loadgen"
  [[ "$scale" =~ ^[0-9]+(\.[0-9]+)?$ ]] || st_refuse "--scale takes a number, such as 1"
  # dispatch-seed judges the fraction too, before it opens the database; this refuses it before
  # the recipe creates one. The shape check keeps anything but a number away from python3, which
  # reads it as the same float64 the seed's strconv.ParseFloat does.
  if [[ -n "$fraction" ]]; then
    if ! [[ "$fraction" =~ ^[0-9]*\.?[0-9]+([eE][-+]?[0-9]+)?$ ]] ||
      ! python3 -c 'import sys; sys.exit(0 if 0 < float(sys.argv[1]) <= 1 else 1)' "$fraction"; then
      st_refuse "--embedded-fraction takes a number above 0 and at most 1, such as 0.99"
    fi
  fi
  st_positive --editable-docs "$docs"
  st_positive --large-every "$large_every"
  [[ "$stub_port" =~ ^[1-9][0-9]{3,4}$ && "$stub_port" -ge 1024 && "$stub_port" -le 65535 ]] ||
    st_refuse "--stub-port must be a port from 1024 to 65535, as every drive's inputs take it"
  st_positive --settle-timeout "$settle"
  BASELINE_LISTEN_LIMIT="$listen_limit" baseline_read_listen_limit
  [[ ! -e "$out" ]] || st_refuse "--out $out exists already: a fixture's record is written once"
  st_guard_dsns "$admin_env" "$app_env"
  mkdir -p "$out/logs" || st_die "could not make $out"
  st_out="$(cd "$out" && pwd)"
  st_check_postgres fixture
  st_work="$(mktemp -d "${TMPDIR:-/tmp}/short-transactions.XXXXXXXX")"
  st_arm_cleanup
  run_database_url_env st_conninfo "$st_app_env" "$database" "this recipe writes the fixture database there" ||
    st_refuse "$st_conninfo"
  local admin_conninfo
  run_database_url_env admin_conninfo "$st_admin_env" "$database" "this recipe writes the fixture database there" ||
    st_refuse "$admin_conninfo"

  st_log "creating the fixture database $database, owned by $st_app_role"
  st_create_database "$database"
  # The extensions Dispatch's migrations take as given, which a deployment's bootstrap installs as
  # the cluster's master role (0072_embeddings_core.up.sql and the btree_gin migration).
  st_psql "$admin_conninfo" -c 'create extension if not exists vector' -c 'create extension if not exists btree_gin' ||
    st_die "could not install vector and btree_gin in $database"
  st_start_stub "$loadgen" "$stub_port"
  local identity="azure:127.0.0.1:$stub_port/$st_deployment"
  st_server_inputs "$commit" "$binary" "$stub_port" "$listen_limit"

  st_log "the server migrates the empty database (log fixture-schema.log)"
  st_log_names["baseline-server"]="fixture-schema.log"
  baseline_start
  st_check_commit "$commit"
  local served_identity="" waited=0
  until [[ -n "$served_identity" ]]; do
    served_identity="$(st_psql "$st_conninfo" -tAc "select embedder_identity from server_processes where embedder_identity <> '' limit 1")" ||
      st_die "could not read server_processes"
    [[ -n "$served_identity" ]] && break
    [[ "$waited" -lt 120 ]] || st_die "the server registered no embedder identity within 120 s"
    sleep 1
    waited=$((waited + 1))
  done
  [[ "$served_identity" == "$identity" ]] ||
    st_die "the server's embedder identity is '$served_identity', not $identity"
  baseline_stop_server
  st_psql "$st_conninfo" -tAc 'select version from schema_migrations order by version' >"$st_out/schema-versions.txt" ||
    st_die "could not read schema_migrations"

  # Without --embedded-fraction the seed embeds by its own rule (half the issues, one window of
  # half the owners); with it, that share of the issues and of every window row. The report's
  # "embedded rows" line names the rule it took, and fixture.json keeps it and the seed's arguments.
  # Every vector the seed writes carries the stub's identity (--embedding-model): the identity pass
  # drops every vector whose model is not the configured identity (embedqueue dropForeignVectors),
  # which would send the whole corpus to be embedded again.
  local seed_args=(--profile expert-press --scale "$scale" --no-migrate --embedding-model "$identity")
  [[ -z "$fraction" ]] || seed_args+=(--embedded-fraction "$fraction")
  st_log "dispatch-seed fills the database: ${seed_args[*]} (log dispatch-seed.log)"
  local seed_started=$SECONDS
  env -i PATH="$PATH" HOME=/nonexistent TMPDIR="$st_work" \
    "$seed" --database-url "$st_conninfo" "${seed_args[@]}" \
    >"$st_out/seed-report.txt" 2>"$st_out/logs/dispatch-seed.log" ||
    st_die "dispatch-seed failed: $(tail -n 20 "$st_out/logs/dispatch-seed.log")"
  st_log "dispatch-seed took $((SECONDS - seed_started)) s"
  local embedded_rows
  embedded_rows="$(grep -m 1 '^dispatch-seed: embedded rows: ' "$st_out/seed-report.txt")" ||
    st_die "the seed's report names no rule of embedded rows (seed-report.txt): build dispatch-seed from a tooling commit that reports it"

  # The embedder_active row names the stub's identity, so the server's queue works for it, and no
  # vector may carry another.
  st_log "the stub's identity $identity is the active embedder's"
  st_psql "$st_conninfo" -v identity="$identity" <<'SQL' ||
insert into embedder_active (identity) values (:'identity')
  on conflict (one) do update set identity = excluded.identity, since = now();
SQL
    st_die "could not record the stub's identity in embedder_active"
  local foreign
  foreign="$(st_psql "$st_conninfo" -tA -v identity="$identity" <<<"select count(*) from embeddings where embedding is not null and model is distinct from :'identity'")" ||
    st_die "could not count the vectors of another identity"
  [[ "$foreign" == 0 ]] || st_die "$foreign seeded vectors carry another identity than $identity"
  # Every vector the seed writes carries one embedding time (cmd/dispatch-seed's writeEmbeddings),
  # which no vector the server's queue commits later shares, so a row that still holds that time
  # holds the seed's own vector. It is read now, before any server boots on the seeded database.
  local seeded_at
  seeded_at="$(st_psql "$st_conninfo" -tA <<<"select min(embedded_at) from embeddings where embedding is not null having count(distinct embedded_at) = 1")" ||
    st_die "could not read the seeded vectors' embedding time"
  [[ -n "$seeded_at" ]] || st_die "the seeded vectors share no one embedding time"

  # R25's parent status fix, run as production has run it, so the fixture holds its record in
  # parent_status_fix and the seed's own chains are fixed. It runs in a boot of its own with
  # DISPATCH_PARENT_STATUS_RULE=on, before the server listens (api.RunParentStatusFixAtBoot),
  # within --settle-timeout. A drive's parent-status-fix site empties that record and stages one
  # pair, so its boot's fix has that pair as its only work; over an unfixed seed, that boot's plan
  # locked 3,943 owners in xbkbt and wrote no record within its bound. The fix's own rows in the
  # comment queues go to the front of each queue, so the settle boot drains them before the seed's
  # backlog, which stays as the seed left it, and the fixture is sealed only once the fix's work is
  # done (st_parent_fix_settled) and its comments' windows hold vectors, as below.
  st_parent_fix_from="$(st_psql "$st_conninfo" -tAc 'select clock_timestamp()')" ||
    st_die "could not read the server's clock before the parent status fix"
  st_log "R25's parent status fix runs over the seed before the server listens, within ${settle} s (log fixture-parent-status-fix.log)"
  st_log_names["fixture-parent-status-fix"]="fixture-parent-status-fix.log"
  local -a kept_extra_env=("${baseline_extra_env[@]}")
  local kept_listen_limit="$baseline_listen_limit"
  baseline_extra_env+=(DISPATCH_PARENT_STATUS_RULE=on)
  baseline_listen_limit="$settle"
  st_reboot fixture-parent-status-fix
  baseline_extra_env=("${kept_extra_env[@]}")
  baseline_listen_limit="$kept_listen_limit"
  baseline_stop_server
  st_parent_fix_to="$(st_psql "$st_conninfo" -tAc 'select clock_timestamp()')" ||
    st_die "could not read the server's clock after the parent status fix"
  st_psql "$st_conninfo" -tA -v commit="$commit" -v binary_sha256="$(st_sha256 "$baseline_binary")" \
    -v from="$st_parent_fix_from" -v to="$st_parent_fix_to" >"$st_out/parent-status-fix.json" <<'SQL' ||
select json_build_object('ran_at', f.ran_at, 'unlinked', f.unlinked, 'moved', f.moved,
  'server_commit', :'commit', 'server_binary_sha256', :'binary_sha256',
  'boot_log', 'logs/fixture-parent-status-fix.log', 'from', :'from', 'to', :'to')
from parent_status_fix f
where f.ran_at between :'from'::timestamptz and :'to'::timestamptz;
SQL
    st_die "could not read the parent status fix's record"
  [[ -s "$st_out/parent-status-fix.json" ]] ||
    st_die "the parent status fix's boot listened but wrote no record of its own in parent_status_fix (logs/fixture-parent-status-fix.log)"
  local queue queues
  queues="$(st_psql "$st_conninfo" -tA <<<"select string_agg(t, ' ') from unnest(string_to_array('${st_comment_queues[*]}', ' ')) t where to_regclass(t) is not null")" ||
    st_die "could not read which comment queues the schema has"
  for queue in $queues; do
    st_psql "$st_conninfo" -v from="$st_parent_fix_from" -v to="$st_parent_fix_to" <<SQL >/dev/null ||
update $queue q set enqueued_at = (select min(enqueued_at) from $queue) - interval '1 microsecond'
  from comments c
 where q.kind = 'comment' and q.id = c.id
   and c.created_at between :'from'::timestamptz and :'to'::timestamptz;
SQL
      st_die "could not put the parent status fix's rows at the front of $queue"
  done
  st_log "the parent status fix ran: $(cat "$st_out/parent-status-fix.json")"

  st_log "the server fills its counts, the editable documents are written and the parent status fix's work settles (log fixture-settle.log)"
  st_log_names["fixture-settle"]="fixture-settle.log"
  st_reboot fixture-settle
  local project person
  project="$(st_psql "$st_conninfo" -tAc 'select project_key from issues group by project_key order by count(*) desc, project_key limit 1')" ||
    st_die "could not read the largest project"
  person="$(st_psql "$st_conninfo" -tA -v project="$project" <<<"select default_assignee from projects where key = :'project'")" ||
    st_die "could not read the project's default assignee"
  [[ -n "$project" && -n "$person" ]] || st_die "the seeded database names no project with a default assignee"
  st_psql "$st_conninfo" -tAc 'select key from projects order by key' >"$st_work/projects.txt" ||
    st_die "could not read the projects"
  ST_AGENT_TOKEN="$baseline_token" bun "$st_ts" docs --url "$baseline_url" --token-env ST_AGENT_TOKEN \
    --project "$project" --count "$docs" --large-every "$large_every" --out "$st_out/docs.json" ||
    st_die "the editable documents were not written"
  st_doc_ids="$(bun "$st_ts" get --file "$st_out/docs.json" --key docs --join artifact_id)" ||
    st_die "could not read the editable documents' ids"
  st_wait_for "$settle" "the coverage counts' fill" st_counts_filled
  st_wait_for "$settle" "the block index's windows of the editable documents" st_docs_windowed
  st_wait_for "$settle" "the parent status fix's work (parent-fix-owed.json)" st_parent_fix_settled
  baseline_stop_server
  st_stop_pid "$st_stub_pid"
  st_stub_pid=""

  # The search queries: the seed's own rare, medium and common words (its report's words lines),
  # alone, paired and as a phrase, so keyword search reads lists of every length.
  local rare="" medium="" common="" line
  while IFS= read -r line; do
    [[ "$line" =~ ^[[:space:]]+(rare|medium|common)[[:space:]]+([^[:space:]]+)[[:space:]]+[0-9]+[[:space:]]documents ]] || continue
    case "${BASH_REMATCH[1]}" in
      rare) rare=${BASH_REMATCH[2]} ;;
      medium) medium=${BASH_REMATCH[2]} ;;
      common) common=${BASH_REMATCH[2]} ;;
    esac
  done <"$st_out/seed-report.txt"
  [[ -n "$rare" && -n "$medium" && -n "$common" ]] ||
    st_die "the seed's report names no rare, medium and common word (seed-report.txt, its words lines)"
  printf '%s\n' "$common" "$medium" "$rare" "$common $medium" "$medium $rare" "\"$common $medium\"" \
    >"$st_work/queries.txt"

  # The search queries' vector. The stub hashes a text into a vector near orthogonal to every
  # seeded one, so a query it hashed would find no row above meaning search's floor. Each query is
  # answered instead with the embedding of the row the seed's report names as its query vector,
  # one of the seed's cluster centres (cmd/dispatch-seed/embeddings.go): query-vectors.json, which
  # every drive gives the stub (-query-vectors) and fixture.json records by its sha256.
  local vector_line='^[[:space:]]+query vector[[:space:]]+the embedding of ([a-z_]+) ([^;[:space:]]+);'
  local vector_kind="" vector_id=""
  while IFS= read -r line; do
    [[ "$line" =~ $vector_line ]] || continue
    vector_kind=${BASH_REMATCH[1]}
    vector_id=${BASH_REMATCH[2]}
  done <"$st_out/seed-report.txt"
  [[ -n "$vector_kind" ]] || st_die "the seed's report names no query vector's row (seed-report.txt, its query vector line)"
  st_psql "$st_conninfo" -tA -v kind="$vector_kind" -v id="$vector_id" -v identity="$identity" \
    >"$st_work/query-vector.txt" <<<"select embedding::text from embeddings where kind = :'kind' and id = :'id' and model = :'identity' and embedding is not null" ||
    st_die "could not read the query vector's row"
  [[ -s "$st_work/query-vector.txt" ]] ||
    st_die "the query vector's row, $vector_kind $vector_id, holds no vector under $identity"
  bun "$st_ts" query-vectors --queries "$st_work/queries.txt" --vector "$st_work/query-vector.txt" \
    --out "$st_out/query-vectors.json" || st_die "could not write query-vectors.json"

  # The editable documents' vectors, and those of the windows of the parent status fix's comments.
  # The stub embeds at production's quota behind every row the seed left without a vector, so the
  # issues and windows the API and the fix wrote above can hold no vector all through a drive, and
  # an edit of such a document then rewrites no stored vector. With the server and the stub
  # stopped, each editable document's issue row and every window of its blocks, and every window
  # of a comment the fix wrote, take one of the seed's own vectors: the n-th target row of a kind,
  # in id order, takes the vector of the n-th row of that kind that still holds a seeded vector
  # (one whose embedding time is the seed's, read above), in id order, wrapping round where the
  # seed embedded fewer; a comment window takes a document window's where the seed embedded no
  # comment window. The query vector's own row is a source only where no other row of its kind
  # holds a seeded vector, as at a small enough scale or fraction, and is read, never written. Each
  # target is written as the server's queue commits a vector: under the stub's identity, at the
  # row's current hash, with its retries cleared. No other row changes, and the HNSW indexes take
  # these rows one at a time, as they take the queue's commits; none is built again.
  local doc_keys
  doc_keys="$(bun "$st_ts" get --file "$st_out/docs.json" --key docs --join key)" ||
    st_die "could not read the editable documents' issue keys"
  st_log "the editable documents' issues and windows, and the parent status fix's comment windows, take seeded vectors"
  st_psql "$st_conninfo" -v ids="$st_doc_ids" -v keys="$doc_keys" -v identity="$identity" \
    -v seeded_at="$seeded_at" -v query_kind="$vector_kind" -v query_id="$vector_id" \
    -v fix_from="$st_parent_fix_from" -v fix_to="$st_parent_fix_to" <<'SQL' ||
begin;
create temporary table st_targets on commit drop as
  select kind, id, row_number() over (partition by kind order by id) - 1 as n
  from (select kind, id from embeddings
         where kind = 'issue' and id = any(string_to_array(:'keys', ','))
        union all
        select kind, id from embeddings
         where kind = 'document_block'
           and split_part(id, '#', 1) = any(string_to_array(:'ids', ',')::uuid[]::text[])
        union all
        select e.kind, e.id from embeddings e
         where e.kind = 'comment_block'
           and split_part(e.id, '#', 1) in (
             select c.id::text from comments c
              where c.created_at between :'fix_from'::timestamptz and :'fix_to'::timestamptz)) targets;
create temporary table st_seeded on commit drop as
  select kind, id from embeddings
   where kind in ('issue', 'document_block', 'comment_block')
     and embedded_at = :'seeded_at'::timestamptz
     and embedding is not null and model = :'identity' and embedded_hash = content_hash
     and not (kind = :'query_kind' and id = :'query_id');
create temporary table st_sources on commit drop as
  select t.kind, s.source_kind, s.id, row_number() over (partition by t.kind order by s.id) - 1 as n
  from (select distinct kind from st_targets) t
  cross join lateral (
    select seeded.kind as source_kind, seeded.id from st_seeded seeded
     where seeded.kind = case
             when t.kind = 'comment_block'
              and not exists (select 1 from st_seeded c where c.kind = 'comment_block')
             then 'document_block' else t.kind end
     order by seeded.id limit (select count(*) from st_targets x where x.kind = t.kind)) s;
insert into st_sources (kind, source_kind, id, n)
  select kind, kind, id, 0 from embeddings
   where kind = :'query_kind' and id = :'query_id' and embedded_at = :'seeded_at'::timestamptz
     and embedding is not null and model = :'identity' and embedded_hash = content_hash
     and exists (select 1 from st_targets t where t.kind = embeddings.kind)
     and not exists (select 1 from st_sources s where s.kind = embeddings.kind);
with totals as (select kind, count(*) as total from st_sources group by kind)
update embeddings e
   set embedding = seeded.embedding, embedded_hash = e.content_hash, model = :'identity',
       embedded_at = now(), attempt_count = 0, confirmed_failures = 0, next_attempt_at = now()
  from st_targets t
  join totals on totals.kind = t.kind
  join st_sources s on s.kind = t.kind and s.n = t.n % totals.total
  join embeddings seeded on seeded.kind = s.source_kind and seeded.id = s.id
 where e.kind = t.kind and e.id = t.id;
commit;
SQL
    st_die "could not give the editable documents' rows and the parent status fix's comment windows seeded vectors"
  st_psql "$st_conninfo" -tA -v identity="$identity" -v fix_from="$st_parent_fix_from" \
    -v fix_to="$st_parent_fix_to" >"$st_out/parent-fix-vectors.json" <<'SQL' ||
with windows as (
  select e.embedding is not null and e.model = :'identity' and e.embedded_hash = e.content_hash
         and not e.dead as is_current
    from embeddings e
   where e.kind = 'comment_block'
     and split_part(e.id, '#', 1) in (
       select c.id::text from comments c
        where c.created_at between :'fix_from'::timestamptz and :'fix_to'::timestamptz)
)
select json_build_object('window_rows', (select count(*) from windows),
  'window_rows_current', (select count(*) from windows where is_current),
  'holds', not exists (select 1 from windows where not is_current))
from (select 1) one;
SQL
    st_die "could not read back the parent status fix's comment windows"
  [[ "$(bun "$st_ts" get --file "$st_out/parent-fix-vectors.json" --key holds)" == true ]] ||
    st_die "a window of a parent status fix comment holds no current vector under $identity: $(cat "$st_out/parent-fix-vectors.json")"

  # The fixture is sealed only once those rows are read back: every editable document owes no
  # windows and has at least one, every editable issue has its row, and each of those rows holds
  # a vector under the stub's identity at its current hash, an issue's being the hash of the text
  # its title and latest spec build now (issue_embedding_text, which the server's trigger embeds).
  # editable-vectors.json keeps the counts, and fixture.json records it.
  st_psql "$st_conninfo" -tA -v ids="$st_doc_ids" -v keys="$doc_keys" -v identity="$identity" \
    -v seeded_at="$seeded_at" >"$st_out/editable-vectors.json" <<'SQL' ||
with documents as (
  select unnest(string_to_array(:'ids', ',')::uuid[]) as artifact_id
), issue_rows as (
  select e.embedding is not null and e.model = :'identity' and e.embedded_hash = e.content_hash
         and not e.dead
         and e.content_hash = encode(sha256(convert_to(
               issue_embedding_text(i.title, issue_embedding_spec(i.key)), 'UTF8')), 'hex') as is_current
    from issues i join embeddings e on e.kind = 'issue' and e.id = i.key
   where i.key = any(string_to_array(:'keys', ','))
), window_rows as (
  select split_part(id, '#', 1) as owner_key,
         embedding is not null and model = :'identity' and embedded_hash = content_hash
         and not dead as is_current
    from embeddings
   where kind = 'document_block'
     and split_part(id, '#', 1) = any(string_to_array(:'ids', ',')::uuid[]::text[])
), counted as (
  select (select count(*) from documents) as documents,
         (select count(*) from document_block_versions v join documents using (artifact_id)
           where v.windows_owed_at is null) as documents_windowed,
         (select count(distinct owner_key) from window_rows) as documents_with_windows,
         (select count(*) from window_rows) as window_rows,
         (select count(*) from window_rows where is_current) as window_rows_current,
         cardinality(string_to_array(:'keys', ',')) as issues,
         (select count(*) from issue_rows) as issue_rows,
         (select count(*) from issue_rows where is_current) as issue_rows_current
)
select json_build_object(
  'documents', documents, 'documents_windowed', documents_windowed,
  'documents_with_windows', documents_with_windows,
  'window_rows', window_rows, 'window_rows_current', window_rows_current,
  'issues', issues, 'issue_rows', issue_rows, 'issue_rows_current', issue_rows_current,
  'seeded_vectors_at', :'seeded_at',
  'holds', documents > 0 and issues = documents and documents_windowed = documents
           and documents_with_windows = documents and window_rows_current = window_rows
           and issue_rows = issues and issue_rows_current = issues)
from counted;
SQL
    st_die "could not read back the editable documents' vectors"
  [[ "$(bun "$st_ts" get --file "$st_out/editable-vectors.json" --key holds)" == true ]] ||
    st_die "an editable document's issue or window holds no current vector under $identity: $(cat "$st_out/editable-vectors.json")"
  st_log "the editable documents' vectors: $(cat "$st_out/editable-vectors.json")"

  st_psql "$st_conninfo" -tA -v identity="$identity" >"$st_out/counts.json" <<'SQL' ||
select json_build_object(
  'projects', (select count(*) from projects),
  'issues', (select count(*) from issues),
  'artifacts', (select count(*) from artifacts),
  'artifact_versions', (select count(*) from artifact_versions),
  'comments', (select count(*) from comments),
  'asks', (select count(*) from asks),
  'messages', (select count(*) from messages),
  'events', (select count(*) from events),
  'graph_nodes', (select count(*) from graph_nodes),
  'graph_tuples', (select count(*) from graph_tuples),
  'embeddings', (select count(*) from embeddings),
  'embeddings_with_vector', (select count(*) from embeddings where embedding is not null),
  'embeddings_by_kind', (select json_object_agg(kind, json_build_object('rows', n, 'with_vector', v) order by kind)
                         from (select kind, count(*) as n, count(embedding) as v from embeddings group by kind) k),
  'embeddings_pending', (select count(*) from embeddings where embedding is null and not dead),
  'embeddings_dead', (select count(*) from embeddings where dead),
  'embeddings_dead_under_another_model', (select count(*) from embeddings where dead and dead_model is distinct from :'identity'),
  'search_coverage_filled', (select exists (select 1 from search_coverage_filled where id)),
  'schema_migrations', (select count(*) from schema_migrations),
  'database_bytes', pg_database_size(current_database())
);
SQL
    st_die "could not count the fixture's rows"

  bun "$st_ts" manifest --out "$st_out/fixture.json" --fingerprint yes -- \
    "database:s=$database" \
    "created_at:s=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    "server_commit:s=$commit" \
    "server_binary_sha256:s=$(st_sha256 "$baseline_binary")" \
    "tooling_commit:s=$tooling" \
    "seed_sha256:s=$(st_sha256 "$seed")" \
    "loadgen_sha256:s=$(st_sha256 "$loadgen")" \
    "profile:s=expert-press" \
    "scale:n=$scale" \
    "stub_port:n=$stub_port" \
    "deployment:s=$st_deployment" \
    "embedder_identity:s=$identity" \
    "project:s=$project" \
    "person:s=$person" \
    "projects:lines=$st_work/projects.txt" \
    "search_queries:lines=$st_work/queries.txt" \
    "docs:json-member=$st_out/docs.json:docs" \
    "counts:json=$st_out/counts.json" \
    "editable_vectors:json=$st_out/editable-vectors.json" \
    "parent_status_fix:json=$st_out/parent-status-fix.json" \
    "parent_status_fix_settled:json=$st_out/parent-fix-owed.json" \
    "parent_status_fix_vectors:json=$st_out/parent-fix-vectors.json" \
    "schema_versions:lines=$st_out/schema-versions.txt" \
    "seed_args:s=${seed_args[*]}" \
    "embedded_rows:s=${embedded_rows#dispatch-seed: embedded rows: }" \
    "seed_report_sha256:s=$(st_sha256 "$st_out/seed-report.txt")" \
    "query_vector_row:s=$vector_kind $vector_id" \
    "query_vectors_sha256:s=$(st_sha256 "$st_out/query-vectors.json")" ||
    st_die "could not write fixture.json"
  local fingerprint
  fingerprint="$(bun "$st_ts" get --file "$st_out/fixture.json" --key fingerprint)" || st_die "could not read the fingerprint"
  # The fixture is read only as a template from here on: no connection may change it, and its
  # comment names the record that describes it.
  st_admin_psql -c "comment on database \"$database\" is 'short-transactions fixture $fingerprint'" \
    -c "alter database \"$database\" with allow_connections false is_template true" ||
    st_die "could not mark $database as the fixture"
  st_keep_databases=1
  st_log "fixture $database ready: $st_out/fixture.json (fingerprint $fingerprint)"
}

# --- checkpoint, restore ---------------------------------------------------------------------------

# st_fixture_files FIXTURE_DIR LOADGEN: refuses a fixture record whose query-vectors.json, or the
# loadgen LOADGEN, is not the file its fixture.json records by sha256, as every drive refuses it.
st_fixture_files() {
  local record="$1/fixture.json" want
  [[ -f "$record" && -f "$1/query-vectors.json" ]] || st_refuse "$1 holds no fixture.json and query-vectors.json"
  want="$(bun "$st_ts" get --file "$record" --key loadgen_sha256)" || st_die "could not read $record"
  [[ "$(st_sha256 "$2")" == "$want" ]] ||
    st_refuse "$2 is not the loadgen the fixture was made with (fixture.json's loadgen_sha256)"
  want="$(bun "$st_ts" get --file "$record" --key query_vectors_sha256)" || st_die "could not read $record"
  [[ "$(st_sha256 "$1/query-vectors.json")" == "$want" ]] ||
    st_refuse "$1/query-vectors.json is not the file fixture.json records (query_vectors_sha256)"
}

# st_checkpoint packs one sealed fixture for every drive to restore byte for byte: the cluster of
# postgres-start's --dir (data/, which holds the fixture database and the comment a drive checks
# against fixture.json's fingerprint), the fixture's record (--fixture-dir, as fixture/) and the
# loadgen the fixture was made with (as bin/loadgen), which every drive must run. The cluster must
# be shut down cleanly, as postgres-stop leaves it, so a restore starts it with no recovery. It
# writes nothing in --dir or --fixture-dir, writes FILE once, through FILE.partial, and writes
# FILE.sha256 last: the digest a restore is given.
st_checkpoint() {
  local pgbin="" dir="" fixture_dir="" loadgen="" out="" state sha
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --pgbin) pgbin=${2:-}; st_value "$1" "$pgbin"; shift 2 ;;
      --dir) dir=${2:-}; st_value "$1" "$dir"; shift 2 ;;
      --fixture-dir) fixture_dir=${2:-}; st_value "$1" "$fixture_dir"; shift 2 ;;
      --loadgen-binary) loadgen=${2:-}; st_value "$1" "$loadgen"; shift 2 ;;
      --out) out=${2:-}; st_value "$1" "$out"; shift 2 ;;
      *) st_refuse "checkpoint does not take $1" ;;
    esac
  done
  [[ -n "$pgbin" && -n "$dir" && -n "$fixture_dir" && -n "$loadgen" && -n "$out" ]] ||
    st_refuse "checkpoint needs --pgbin, --dir, --fixture-dir, --loadgen-binary and --out"
  require_commands bun sha256sum tar
  st_executable --pgbin "$pgbin/pg_controldata"
  st_executable --loadgen-binary "$loadgen"
  [[ -f "$dir/data/PG_VERSION" ]] || st_refuse "--dir $dir holds no cluster postgres-start made (no data/PG_VERSION)"
  [[ ! -e "$dir/data/postmaster.pid" ]] ||
    st_refuse "the PostgreSQL of --dir $dir is running: stop it with postgres-stop first"
  state="$(LC_ALL=C "$pgbin/pg_controldata" -D "$dir/data" | sed -n 's/^Database cluster state: *//p')" ||
    st_die "pg_controldata could not read $dir/data"
  [[ "$state" == "shut down" ]] ||
    st_refuse "the cluster of --dir $dir is '$state', not shut down: stop it with postgres-stop first"
  st_fixture_files "$fixture_dir" "$loadgen"
  local out_dir
  out_dir="$(cd "$(dirname -- "$out")" && pwd)" || st_refuse "--out $out is in no directory that exists"
  out="$out_dir/$(basename -- "$out")"
  [[ ! -e "$out" && ! -e "$out.partial" && ! -e "$out.sha256" ]] ||
    st_refuse "--out $out, $out.partial or $out.sha256 exists already: an archive is written once"
  st_work="$(mktemp -d "${TMPDIR:-/tmp}/short-transactions.XXXXXXXX")"
  st_arm_cleanup
  # Copy the record and loadgen under their archive names, following every symbolic link (cp -L),
  # so the archive holds their contents however the fixture directory reaches them, and no tar call
  # needs to follow a link. The cluster is appended directly.
  mkdir -p "$st_work/stage/bin" || st_die "could not make $st_work/stage"
  cp -RL "$fixture_dir" "$st_work/stage/fixture" || st_die "could not copy $fixture_dir"
  cp -L "$loadgen" "$st_work/stage/bin/loadgen" || st_die "could not copy $loadgen"
  st_partial="$out.partial"
  st_log "packing the fixture's record, its loadgen and the cluster of $dir into $out"
  tar -cf "$st_partial" -C "$st_work/stage" fixture bin || st_die "could not write $st_partial"
  tar -rf "$st_partial" -C "$dir" data || st_die "could not add the cluster of $dir to $st_partial"
  mv "$st_partial" "$out" || st_die "could not move $st_partial to $out"
  st_partial=""
  sha="$(st_sha256 "$out")"
  printf '%s  %s\n' "$sha" "$(basename -- "$out")" >"$out.sha256" || st_die "could not write $out.sha256"
  st_log "checkpoint $out: sha256 $sha (also in $out.sha256); restore it with: restore --archive $out --sha256 $sha --dir <new empty directory> --port <port>"
}

# st_restore unpacks an archive checkpoint wrote into --dir, a directory that does not exist yet or
# is empty, and only once the archive's sha256 is the one --sha256 names, so every drive starts
# from the same bytes and nothing a person keeps is written over. postgres-start writes the port
# and the absolute paths of the directory a cluster was made in into its postgresql.conf, once,
# at initdb, and reuses that file on every later start; restore appends this copy's own port,
# socket directory and log directory, which PostgreSQL takes over the earlier lines. postgres-start
# then starts the copy, given the same --dir and --port, and a drive reads --dir's fixture/ and
# bin/loadgen.
st_restore() {
  local archive="" sha="" dir="" port=""
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --archive) archive=${2:-}; st_value "$1" "$archive"; shift 2 ;;
      --sha256) sha=${2:-}; st_value "$1" "$sha"; shift 2 ;;
      --dir) dir=${2:-}; st_value "$1" "$dir"; shift 2 ;;
      --port) port=${2:-}; st_value "$1" "$port"; shift 2 ;;
      *) st_refuse "restore does not take $1" ;;
    esac
  done
  [[ -n "$archive" && -n "$sha" && -n "$dir" && -n "$port" ]] ||
    st_refuse "restore needs --archive, --sha256, --dir and --port"
  require_commands bun find sha256sum tar
  [[ -f "$archive" ]] || st_refuse "--archive $archive is not a file"
  archive="$(cd "$(dirname -- "$archive")" && pwd)/$(basename -- "$archive")"
  [[ "$sha" =~ ^[0-9a-f]{64}$ ]] || st_refuse "--sha256 must be a 64-digit lower-case sha256, the one checkpoint wrote"
  st_positive --port "$port"
  [[ "$dir" == /* ]] || st_refuse "--dir must be an absolute path"
  [[ "$dir" != *"'"* ]] || st_refuse "--dir must not hold a ' (postgresql.conf quotes it)"
  if [[ -e "$dir" || -L "$dir" ]]; then
    [[ -d "$dir" && ! -L "$dir" && -z "$(find "$dir" -mindepth 1 -maxdepth 1 -print -quit)" ]] ||
      st_refuse "--dir $dir exists and is not an empty directory: restore writes only into a new or empty one"
  fi
  st_log "checking $archive against sha256 $sha"
  [[ "$(st_sha256 "$archive")" == "$sha" ]] || st_refuse "--archive $archive is not the archive whose sha256 --sha256 names"
  mkdir -p "$dir" || st_die "could not make $dir"
  st_log "unpacking $archive into $dir"
  tar -xpf "$archive" -C "$dir" || st_die "could not unpack $archive into $dir: remove $dir before restoring again"
  [[ -f "$dir/data/PG_VERSION" && -x "$dir/bin/loadgen" ]] ||
    st_die "$archive holds no data/PG_VERSION or bin/loadgen: it is no archive checkpoint wrote"
  st_fixture_files "$dir/fixture" "$dir/bin/loadgen"
  mkdir -p "$dir/log" || st_die "could not make $dir/log"
  cat >>"$dir/data/postgresql.conf" <<CONF ||

# short-transactions.sh restore: this copy's own port and directories, which win over the lines above
port = $port
unix_socket_directories = '$dir'
log_directory = '$dir/log'
CONF
    st_die "could not write $dir/data/postgresql.conf"
  st_log "restored a PostgreSQL $(<"$dir/data/PG_VERSION") cluster into $dir: start it with postgres-start --pgbin <PostgreSQL $(<"$dir/data/PG_VERSION")'s bin> --dir $dir --port $port, and drive with --fixture-dir $dir/fixture --loadgen-binary $dir/bin/loadgen"
  bun "$st_ts" manifest --out "$dir/restore-receipt.json" -- \
    "served_by:s=${ST_POSTGRES_SERVE:+postgres-serve}" "control:s=${ST_POSTGRES_SERVE:-}" \
    "command:s=restore" "status:n=0" "completed_us:n=$(st_now_us)"
}

# st_stage_meaning_graph stages in a restored fixture, running as postgres-start left it, its
# project's meaning vector partition as the meaning cases' B2 takes it in (short-transactions.ts
# STAGED_GRAPH, stagedGraphSwap), so no case builds the project's graph, which takes SEED1 more than
# 30 minutes at the server's 64 MB maintenance_work_mem and took this stage 22 minutes on 8 CPUs with
# 2560 MB and 7 workers. public.short_transactions_meaning_graph has meaning_vectors' columns as the
# head's migration makes them (--migrations, the tested tree's store/migrations), the project's
# vectors with each owner as meaning_vectors_owner resolves it (that migration's function, made in a
# schema of the stage's own and dropped after), the key and the two btree indexes the attach takes
# as the partition's, the owner seek index (kind, owner_id, id) the server's attach builds on a new
# partition, which B2 gives the server's name (<partition>_owner_seek) and without which each owner
# repair batch on the partition refuses with 55P03, a check on the project, so the attach scans none
# of its rows, and the HNSW graph the server builds (m 48, ef_construction 400). It prints the rows
# it staged, the project's rows, and those it left out as another kind or with no vector yet (any
# rest have an owner outside the project), writes nothing else in the fixture database and gives it
# back to its template state; the fixture's fingerprint comment stands, so every drive takes the
# staged fixture as the fixture fixture.json describes. checkpoint then packs it.
st_stage_meaning_graph() {
  local admin_env="" fixture_dir="" migrations="" memory="2560MB" workers=7
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --admin-dsn-env) admin_env=${2:-}; st_value "$1" "$admin_env"; shift 2 ;;
      --fixture-dir) fixture_dir=${2:-}; st_value "$1" "$fixture_dir"; shift 2 ;;
      --migrations) migrations=${2:-}; st_value "$1" "$migrations"; shift 2 ;;
      --maintenance-work-mem) memory=${2:-}; st_value "$1" "$memory"; shift 2 ;;
      --workers) workers=${2:-}; st_value "$1" "$workers"; shift 2 ;;
      *) st_refuse "stage-meaning-graph does not take $1" ;;
    esac
  done
  [[ -n "$admin_env" && -n "$fixture_dir" && -n "$migrations" ]] ||
    st_refuse "stage-meaning-graph needs --admin-dsn-env, --fixture-dir and --migrations"
  [[ "$memory" =~ ^[1-9][0-9]*(kB|MB|GB)$ ]] || st_refuse "--maintenance-work-mem takes a size such as 2560MB"
  st_positive --workers "$workers"
  require_commands bun psql
  local dsn="${!admin_env:-}" source="$migrations/20261212052520_meaning_vectors.up.sql" database project owner
  [[ -n "$dsn" ]] || st_refuse "--admin-dsn-env $admin_env names no set variable"
  [[ -f "$fixture_dir/fixture.json" ]] || st_refuse "--fixture-dir holds no fixture.json"
  [[ -f "$source" ]] || st_refuse "--migrations holds no $(basename -- "$source")"
  database="$(bun "$st_ts" get --file "$fixture_dir/fixture.json" --key database)" || st_die "could not read fixture.json"
  project="$(bun "$st_ts" get --file "$fixture_dir/fixture.json" --key project)" || st_die "could not read fixture.json"
  owner="$(sed -n '/^create function public\.meaning_vectors_owner(/,/^\$\$;$/p' "$source")"
  [[ -n "$owner" ]] || st_die "$source holds no meaning_vectors_owner function"
  owner="${owner/create function public.meaning_vectors_owner(/create function short_transactions_stage.meaning_vectors_owner(}"
  st_log "staging $project's meaning vector partition and graph in the fixture $database"
  psql "$dsn" -X -v ON_ERROR_STOP=1 -v db="$database" -v project="$project" -v memory="$memory" \
    -v workers="$workers" <<SQL || st_die "could not stage $project's meaning vector graph in $database"
alter database :"db" with allow_connections true;
select current_database() as admin_db \gset
\connect :"db"
create schema short_transactions_stage;
$owner
create table public.short_transactions_meaning_graph (
  project_key text not null,
  kind text not null,
  id text not null,
  owner_id text not null,
  author_kind text,
  model text not null,
  embedding public.halfvec(1536) not null,
  embedding_prefix public.halfvec(1024) not null
    generated always as (public.subvector(embedding, 1, 1024)::public.halfvec(1024)) stored,
  primary key (project_key, kind, id),
  constraint short_transactions_meaning_graph_project_check check (project_key = :'project')
);
insert into public.short_transactions_meaning_graph (project_key, kind, id, owner_id, author_kind, model, embedding)
select o.project_key, e.kind, e.id, o.owner_id, o.author_kind, e.model, e.embedding::public.halfvec(1536)
from public.embeddings e cross join lateral short_transactions_stage.meaning_vectors_owner(e.kind, e.id) o
where e.project_key = :'project' and e.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
  and e.embedding is not null and e.model is not null and o.project_key = :'project';
create index short_transactions_meaning_graph_owner on public.short_transactions_meaning_graph (kind, owner_id);
create index short_transactions_meaning_graph_id on public.short_transactions_meaning_graph (kind, id);
create index short_transactions_meaning_graph_owner_seek on public.short_transactions_meaning_graph (kind, owner_id, id);
set maintenance_work_mem = :'memory';
set max_parallel_maintenance_workers = :workers;
create index short_transactions_meaning_graph_hnsw on public.short_transactions_meaning_graph
  using hnsw (embedding_prefix public.halfvec_cosine_ops) with (m = 48, ef_construction = 400);
drop schema short_transactions_stage cascade;
analyze public.short_transactions_meaning_graph;
select (select count(*) from public.short_transactions_meaning_graph) as staged_rows,
  count(*) as project_rows,
  count(*) filter (where e.kind not in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')) as other_kinds,
  count(*) filter (where e.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')
    and (e.embedding is null or e.model is null)) as no_vector
from public.embeddings e where e.project_key = :'project';
-- PostgreSQL refuses to disallow connections to the database the session is connected to.
\connect :"admin_db"
alter database :"db" with allow_connections false;
SQL
}

# st_stage_author_nodes reshapes, in a restored fixture running as postgres-start left it, the graph
# store's authorship and its author-reserved nodes to production's shape at a growth factor, the
# figures its flags give. Production's author-reserved nodes are command-bar runs alone, and its
# authored_by ties into persons spread over a few persons, most into one; the seed writes every
# item as one person. So it ranks the nodes tied by authored_by into a person in an order of their
# own (md5 of kind:id), keeps the first ones' ties into the person most tied now, ties the next ones
# to the other --persons less one in decreasing shares (1/k of the rest), each a person node the
# stage makes as the store makes one where the fixture lacks it, and ties every one past
# --person-ties less --interactions to the fixture's session nodes in turn: a moved node's tuples
# and made_by name its new author, and its relational author columns stay as they were. It then
# writes --interactions gone command-bar runs as the store holds them an hour after they were
# asked, author-reserved, each made by one of those persons in turn, with its base attributes, its
# words, ends_at and source, its authored_by into its person and the sweep's state tuple. The
# staged rows stand as production's do once its workers have drained what their writes queued, so
# no trigger runs. It refuses a fixture that already holds a node of another visibility than
# project, an interaction or a changed_by_run tuple, and stops unless the nodes of another
# visibility afterwards are exactly the runs it wrote and no moved node changed visibility, the one
# column every access read of a moved node reads. It prints the shape before and after, vacuums
# and analyzes graph_nodes and graph_tuples, and gives the database back to its template state; the
# fixture's fingerprint comment stands. checkpoint then packs it.
st_stage_author_nodes() {
  local admin_env="" fixture_dir="" interactions="" person_ties="" top_ties="" persons=""
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --admin-dsn-env) admin_env=${2:-}; st_value "$1" "$admin_env"; shift 2 ;;
      --fixture-dir) fixture_dir=${2:-}; st_value "$1" "$fixture_dir"; shift 2 ;;
      --interactions) interactions=${2:-}; st_value "$1" "$interactions"; shift 2 ;;
      --person-ties) person_ties=${2:-}; st_value "$1" "$person_ties"; shift 2 ;;
      --top-ties) top_ties=${2:-}; st_value "$1" "$top_ties"; shift 2 ;;
      --persons) persons=${2:-}; st_value "$1" "$persons"; shift 2 ;;
      *) st_refuse "stage-author-nodes does not take $1" ;;
    esac
  done
  [[ -n "$admin_env" && -n "$fixture_dir" && -n "$interactions" && -n "$person_ties" && -n "$top_ties" && -n "$persons" ]] ||
    st_refuse "stage-author-nodes needs --admin-dsn-env, --fixture-dir, --interactions, --person-ties, --top-ties and --persons"
  st_positive --interactions "$interactions"
  st_positive --person-ties "$person_ties"
  st_positive --top-ties "$top_ties"
  st_positive --persons "$persons"
  ((persons >= 2)) || st_refuse "--persons takes 2 or more: the person most tied and those the rest spread over"
  ((top_ties < person_ties)) || st_refuse "--top-ties must be fewer than --person-ties: the rest spread over the other persons"
  ((person_ties - top_ties >= persons - 1)) || st_refuse "--person-ties less --top-ties must give each of the other $((persons - 1)) persons a tie"
  require_commands bun psql
  local dsn="${!admin_env:-}" database
  [[ -n "$dsn" ]] || st_refuse "--admin-dsn-env $admin_env names no set variable"
  [[ -f "$fixture_dir/fixture.json" ]] || st_refuse "--fixture-dir holds no fixture.json"
  database="$(bun "$st_ts" get --file "$fixture_dir/fixture.json" --key database)" || st_die "could not read fixture.json"
  st_log "staging $interactions author-reserved runs and $person_ties authored_by ties into $persons persons (the most into one $top_ties) in the fixture $database"
  psql "$dsn" -X -v ON_ERROR_STOP=1 -v db="$database" -v interactions="$interactions" \
    -v person_ties="$person_ties" -v top_ties="$top_ties" -v persons="$persons" <<'SQL' ||
alter database :"db" with allow_connections true;
select current_database() as admin_db \gset
\connect :"db"
set session_replication_role = replica;
begin;
create temporary table stage_figures as
select :interactions::int as interactions, :person_ties::int as person_ties, :top_ties::int as top_ties,
  :persons::int as persons;
create temporary table stage_tuples_before as
select count(*) filter (where kind = 'changed_by_run') as changed_by_run,
  count(*) filter (where kind = 'authored_by' and to_kind = 'person') as person_tie_rows,
  count(*) filter (where kind = 'authored_by' and to_kind = 'session') as session_tie_rows
from graph_tuples;
create temporary table stage_hidden_before as
select kind, id, visibility from graph_nodes where visibility <> 'project';
create temporary table stage_sources as
select g.from_kind, g.from_id, min(g.to_id) as person, count(*) as tie_rows, count(distinct g.to_id) as tied_persons
from graph_tuples g where g.to_kind = 'person' and g.kind = 'authored_by'
group by g.from_kind, g.from_id;
analyze stage_sources;
\echo == before: the shape of the fixture
select (select count(*) from graph_nodes) as graph_nodes, (select count(*) from stage_hidden_before) as hidden_nodes,
  (select count(*) from graph_nodes where kind = 'interaction') as interactions, t.changed_by_run,
  t.person_tie_rows, t.session_tie_rows, (select count(*) from stage_sources) as person_tied_nodes,
  (select count(*) from stage_sources where tied_persons > 1) as nodes_tied_to_several_persons,
  (select count(*) from graph_nodes where kind = 'person') as person_nodes,
  (select count(*) from graph_nodes where kind = 'session') as session_nodes
from stage_tuples_before t;
select person, count(*) as tied_nodes, sum(tie_rows) as tie_rows from stage_sources group by person order by 2 desc, 1 limit 20;
do $$
declare
  f stage_figures%rowtype;
  held bigint;
begin
  select * into f from stage_figures;
  select count(*) into held from stage_hidden_before;
  if held > 0 then
    raise exception 'the fixture holds % nodes of another visibility than project: stage-author-nodes stages a fixture that holds none', held;
  end if;
  select count(*) into held from graph_nodes where kind = 'interaction';
  if held > 0 then
    raise exception 'the fixture holds % interaction nodes: stage-author-nodes stages a fixture that holds none', held;
  end if;
  select changed_by_run into held from stage_tuples_before;
  if held > 0 then
    raise exception 'the fixture holds % changed_by_run tuples: production holds none', held;
  end if;
  select count(*) into held from stage_sources;
  if held < f.person_ties - f.interactions then
    raise exception 'the fixture ties % nodes into persons, fewer than the % the persons take besides their runs', held, f.person_ties - f.interactions;
  end if;
  if held > f.person_ties - f.interactions and not exists (select 1 from graph_nodes where kind = 'session') then
    raise exception 'the fixture holds no session node to tie the % nodes past the persons'' ties to', held - (f.person_ties - f.interactions);
  end if;
end $$;
-- The persons, most tied first: the fixture's, then made ones up to --persons. Each made one is
-- recorded as the user actor the fixture's most tied person's nodes carry, under its own login.
select n.made_by::text as person_actor
from stage_sources s join graph_nodes n on n.kind = s.from_kind and n.id = s.from_id
where s.person = (select person from stage_sources group by person order by count(*) desc, person limit 1)
order by s.from_kind, s.from_id limit 1 \gset
create temporary table stage_persons as
with held as (
  select person as login, count(*) as tied from stage_sources group by person
), made as (
  select format('staged-person-%s@dispatch.invalid', lpad(position::text, 2, '0')) as login, 0::bigint as tied
  from generate_series(1, (select persons from stage_figures)) position
), ranked as (
  select login, row_number() over (order by tied desc, login) as position
  from (select * from held union all select * from made where login not in (select login from held)) persons
)
select position::int, login, jsonb_set(:'person_actor'::jsonb, '{id}', to_jsonb(login)) as actor,
  exists (select 1 from graph_nodes n where n.kind = 'person' and n.id = login) as existed,
  0 as ties, 0 as runs
from ranked where position <= (select persons from stage_figures);
with spread as (
  select position, 1.0 / (position - 1) as weight from stage_persons where position > 1
), share as (
  select position, floor((f.person_ties - f.top_ties) * weight / sum(weight) over ())::int as ties
  from spread cross join stage_figures f
)
update stage_persons p set ties = share.ties from share where p.position = share.position;
update stage_persons set ties = (select top_ties from stage_figures) where position = 1;
update stage_persons set ties = ties + (select person_ties from stage_figures) - (select sum(ties) from stage_persons)
where position = 2;
update stage_persons p set runs = (select count(*) from generate_series(1, f.interactions) run
  where (run - 1) % f.persons + 1 = p.position)
from stage_figures f;
do $$
declare short record;
begin
  select position, ties, runs into short from stage_persons where ties - runs < 0 or ties < 1 order by position limit 1;
  if found then
    raise exception 'person % takes % ties, fewer than its % runs or none', short.position, short.ties, short.runs;
  end if;
end $$;
create temporary table stage_sessions as
select (row_number() over (order by id) - 1)::int as position, id from graph_nodes where kind = 'session';
analyze stage_persons;
analyze stage_sessions;
create temporary table stage_moves as
with ranked as (
  select s.from_kind, s.from_id, s.person,
    row_number() over (order by md5(s.from_kind || ':' || s.from_id), s.from_kind, s.from_id) as rank
  from stage_sources s
), bounds as (
  select login, actor, sum(ties - runs) over (order by position) as upto,
    coalesce(sum(ties - runs) over (order by position rows between unbounded preceding and 1 preceding), 0) as after
  from stage_persons
), assigned as (
  select r.from_kind, r.from_id, r.person, r.rank, 'person' as to_kind, b.login as to_id, b.actor
  from ranked r join bounds b on r.rank > b.after and r.rank <= b.upto
  union all
  select r.from_kind, r.from_id, r.person, r.rank, 'session', ss.id, jsonb_build_object('id', ss.id, 'kind', 'session')
  from ranked r
  join stage_sessions ss
    on ss.position = (r.rank - (select sum(ties - runs) from stage_persons) - 1) % (select count(*) from stage_sessions)
  where r.rank > (select sum(ties - runs) from stage_persons)
)
select a.*, n.visibility as visibility_before, (a.to_kind, a.to_id) is distinct from ('person', a.person) as moved
from assigned a join graph_nodes n on n.kind = a.from_kind and n.id = a.from_id;
create index on stage_moves (from_kind, from_id);
analyze stage_moves;
do $$
begin
  if (select count(*) from stage_moves) <> (select count(*) from stage_sources) then
    raise exception 'the stage assigned % of the % person-tied nodes an author', (select count(*) from stage_moves),
      (select count(*) from stage_sources);
  end if;
end $$;
update graph_tuples g set to_kind = m.to_kind, to_id = m.to_id, who = m.actor
from stage_moves m
where g.to_kind = 'person' and g.kind = 'authored_by' and g.from_kind = m.from_kind and g.from_id = m.from_id and m.moved;
update graph_nodes n set made_by = m.actor
from stage_moves m
where n.kind = m.from_kind and n.id = m.from_id and m.moved;
select made_at::text as person_made_at from graph_nodes
where kind = 'person' and id = (select login from stage_persons where position = 1) \gset
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
select 'person', login, 'person', 'project', 'live', '{}', :'person_made_at'::timestamptz, actor, 0
from stage_persons where not existed order by login;
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'person', p.login, attribute.kind, 'value', attribute.value, :'person_made_at'::timestamptz, p.actor, 0, null, true
from stage_persons p cross join (values (1, 'visibility', 'project'), (2, 'state', 'live')) as attribute(ordinal, kind, value)
where not p.existed order by p.login, attribute.ordinal;
-- The runs, an hour apart, the last an hour before the newest item the fixture holds.
create temporary table stage_runs as
with newest as (
  select date_trunc('second', max(made_at)) as at from graph_nodes where kind in ('comment', 'ask', 'issue', 'message')
)
select run, md5('short-transactions staged run ' || run)::uuid::text as id, p.login,
  jsonb_build_object('id', p.login, 'kind', 'user', 'proven', true) as actor,
  newest.at - make_interval(hours => f.interactions - run + 1) as asked,
  'the staged command-bar question ' || run as words
from stage_figures f cross join newest cross join generate_series(1, f.interactions) run
join stage_persons p on p.position = (run - 1) % f.persons + 1;
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
select 'interaction', id, 'interaction', 'author', 'gone',
  jsonb_build_object('words', words, 'ends_at', to_char((asked + interval '30 seconds') at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
    'source', 'going_requests'),
  asked, actor, 0
from stage_runs order by id;
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'interaction', r.id, stated.kind, stated.to_kind, stated.to_id, stated.at, stated.who, 0, null, true
from stage_runs r cross join lateral (values
  (1, 'visibility', 'value', 'author', r.asked, r.actor),
  (2, 'state', 'value', 'live', r.asked, r.actor),
  (3, 'words', 'value', r.words, r.asked, r.actor),
  (4, 'ends_at', 'value', to_char((r.asked + interval '30 seconds') at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), r.asked, r.actor),
  (5, 'source', 'value', 'going_requests', r.asked, r.actor),
  (6, 'authored_by', 'person', r.login, r.asked, r.actor),
  (7, 'state', 'value', 'gone', r.asked + interval '1 hour', '{"id": "going-sweep", "kind": "system"}'::jsonb)
) as stated(ordinal, kind, to_kind, to_id, at, who)
order by r.run, stated.ordinal;
\echo == the access reads: the nodes of another visibility than project, and the visibility of each moved node under each predicate an access read takes of it
create temporary table stage_hidden_after as
select kind, id, visibility from graph_nodes where visibility <> 'project';
select (select count(*) from stage_hidden_before) as hidden_before, (select count(*) from stage_hidden_after) as hidden_after,
  (select count(*) from (select kind, id from stage_hidden_after except select kind, id from stage_hidden_before
    except select 'interaction', id from stage_runs) added) as added_besides_the_runs,
  (select count(*) from (select kind, id from stage_hidden_before except select kind, id from stage_hidden_after) gone) as removed;
select count(*) as moved_nodes,
  count(*) filter (where m.visibility_before = 'author') as author_reserved_before,
  count(*) filter (where n.visibility = 'author') as author_reserved_after,
  count(*) filter (where m.visibility_before = 'project') as visible_to_every_reader_before,
  count(*) filter (where n.visibility = 'project') as visible_to_every_reader_after,
  count(*) filter (where m.visibility_before <> 'project') as in_graph_nodes_hidden_before,
  count(*) filter (where n.visibility <> 'project') as in_graph_nodes_hidden_after
from stage_moves m join graph_nodes n on n.kind = m.from_kind and n.id = m.from_id
where m.moved;
do $$
begin
  if exists (select kind, id from stage_hidden_after except select kind, id from stage_hidden_before
      except select 'interaction', id from stage_runs)
    or exists (select kind, id from stage_hidden_before except select kind, id from stage_hidden_after)
    or (select count(*) from stage_hidden_after where kind = 'interaction' and visibility = 'author')
      <> (select count(*) from stage_runs) then
    raise exception 'the nodes of another visibility than project are not the fixture''s and the staged runs alone';
  end if;
  if exists (select 1 from stage_moves m join graph_nodes n on n.kind = m.from_kind and n.id = m.from_id
      where m.moved and n.visibility is distinct from m.visibility_before) then
    raise exception 'a moved node changed visibility';
  end if;
  if exists (select 1 from stage_moves where moved and visibility_before <> 'project') then
    raise exception 'a moved node is not project-visible, so its made_by enters an access read';
  end if;
end $$;
commit;
\echo == after: the staged shape
select count(*) filter (where kind = 'changed_by_run') as changed_by_run,
  count(*) filter (where kind = 'authored_by' and to_kind = 'person') as person_tie_rows,
  count(*) filter (where kind = 'authored_by' and to_kind = 'session') as session_tie_rows
from graph_tuples;
\echo == ties into each person (authored_by, by tied node), the most tied first
select g.to_id as person, count(distinct (g.from_kind, g.from_id)) as tied_nodes, count(*) as tie_rows,
  count(*) filter (where g.from_kind = 'interaction') as runs
from graph_tuples g where g.to_kind = 'person' and g.kind = 'authored_by'
group by g.to_id order by 2 desc, 1;
select sum(tied) as person_tied_nodes, max(tied) as most_into_one_person, count(*) as persons_tied
from (select count(distinct (g.from_kind, g.from_id)) as tied from graph_tuples g
  where g.to_kind = 'person' and g.kind = 'authored_by' group by g.to_id) per;
\echo == ties into sessions
select count(*) as session_tie_rows, count(distinct to_id) as sessions_tied, max(tied) as most_into_one_session
from (select to_id, count(*) over (partition by to_id) as tied from graph_tuples
  where to_kind = 'session' and kind = 'authored_by') t;
\echo == the moved nodes, whose graph authorship now differs from their relational author columns
select from_kind, to_kind as new_author_kind, count(*) as nodes from stage_moves where moved group by 1, 2 order by 1, 2;
\echo == author-reserved runs
select count(*) as runs, count(*) filter (where n.visibility = 'author') as author_reserved,
  count(*) filter (where n.state = 'gone') as gone,
  count(*) filter (where n.made_by->>'kind' = 'user' and exists (select 1 from graph_nodes p
    where p.kind = 'person' and p.id = n.made_by->>'id')) as made_by_a_person
from graph_nodes n where n.kind = 'interaction';
\echo == graph_nodes by kind and visibility
select kind, visibility, count(*) from graph_nodes group by 1, 2 order by 1, 2;
vacuum (analyze) graph_nodes;
vacuum (analyze) graph_tuples;
-- PostgreSQL refuses to disallow connections to the database the session is connected to.
\connect :"admin_db"
alter database :"db" with allow_connections false;
SQL
    st_die "could not stage the author-reserved runs and authorship in $database"
}

# st_stage_legion_facts stages, in a restored fixture running as postgres-start left it, the
# Legion facts' inputs and production's top issue's artifacts at production's shape times the
# growth factor, from the figures its flags give, and the facts rows the head's consumer computes
# from those inputs. --part names how much of it one run does: all (the default) every step;
# writes the steps up to the writes' settling; after the steps after it, on a fixture a writes run
# left, so that checkpoint can pack the fixture between the two and a rerun restore it and run only
# the steps after; and preflight the preflight's own writes and their settling alone, which after
# follows at the preflight's figures. A run that writes refuses a fixture that already holds a
# Legion observation, a workflow tuple, a facts row or record, a filing, a Legion session title, a
# staged artifact, a top-issue.json or a writes run's record, before it writes anything; after
# refuses a fixture with no such record, with no staged artifact or with any of the Legion facts'
# rows. In order:
#
#   - A preflight (st_preflight) writes one item of every kind the writes below make and settles
#     them; then, on a copy of the fixture, it runs every step after the writes at its own figures
#     (st_after_writes). It stops the stage at the first step that fails, within its first hour
#     rather than after hours of writes.
#   - The fixture's own server (--fixture-server-binary, built from fixture.json's server_commit)
#     serves the fixture database, with --drain-servers more of it on the same database, whose
#     queues claim their own batches. short-transactions.ts issue-artifacts writes through its
#     upload route production's top issue's artifacts on the largest project's first open issue,
#     and the artifact of the most versions on its second, the size-null share of the versions as
#     documents of --document-bytes (the fixture's median document version where not given) and
#     the rest as files. Beside it short-transactions.ts search-tails writes production's search
#     tails: --tail-comments comments over --tail-bound distinct lexemes, counting the fixture's
#     own, each on an issue of its own, the largest of --tail-comment-max; and on an open issue of
#     the project whose spec version the server takes a document of --tail-document-max lexemes and
#     a version of its spec of --tail-issue-max. The servers run while what their queues owe of the
#     writes' work keeps falling, until it is none, each minute's counts and rates in
#     logs/settle.log, and the stage dies when none of it has fallen for --settle-stall seconds. A
#     writes or preflight run then keeps in fixture/stage-writes/ what the steps after read: the
#     newest event and the comments over the bound before the writes, every table's bytes before
#     them and the top-issue record.
#   - The steps after the writes: the stage dies unless search_items holds every tail and no
#     message or ask over the bound. The events the writes appended stand published as the seed
#     leaves every event, and the stage prints the bytes every table gained, dying past
#     --max-added-bytes. fixture/top-issue.json names the two issues and their artifacts for the
#     top-issue drive.
#   - In one transaction it makes every issue a Legion issue: each issue's first seed-session pairs
#     (by md5) become its six Legion roles' sessions, their events carrying the role's title as an
#     event's actor does, and an issue with no such pair gets one event of each role. Each issue
#     takes the workflow tuples and observations short-transactions.ts legion-shape gives its rank
#     (by md5): a plan node and runs as workflowstore's writes leave them, by the daemon's session,
#     and observations as the intake records them (94% claim states, then tree, phase, slot and
#     wait), whose trigger keeps legion_current; each project takes its share of the admission
#     blocks and one settings observation and read. The transaction stops unless every issue
#     carries a Legion session event, each issue holds its shape's counts and an issue reaches each
#     of the two largest figures.
#   - The head's server (--server-binary, stamped with --server-commit) serves a copy of the
#     fixture, migrating it, until its Legion facts consumer has recorded every project with an
#     observation as read whole by this build and every issue has its facts row; the rows, the
#     whole-read records and the filings it wrote are copied into the fixture as stored, and the
#     copy is dropped once every session on it has ended (st_drop_database); a copy that cannot
#     be dropped stops the stage.
#
# Every part ends by refusing a cluster that holds any database but the fixture's
# (st_cluster_databases_check), since checkpoint packs the whole cluster.
#
# It prints the shape before and after (per project and in total: Legion issues, facts rows,
# workflow tuples per issue, observations), the consumer's pass lines and the largest issues,
# vacuums and analyzes what it wrote and gives the database back to its template state; the
# fixture's fingerprint comment stands. checkpoint then packs it.
st_stage_legion_facts() {
  local admin_env="" app_env="" fixture_dir="" out="" binary="" commit="" fixture_binary="" loadgen=""
  # The settling is a staging wait: it goes on while what the servers owe keeps falling, and stops
  # only when none of it has fallen for --settle-stall seconds, or at the Job's own deadline.
  local listen_limit=3600 settle_stall=1200 facts_limit=3600 drain_servers=5 preflight_ranks=32
  local tuples_total=3968124 tuples_share=0.5537 tuples_p50=312 tuples_p99=2112 tuples_max=10680
  local observations_total=10198663 observations_p50=313 observations_p99=4868 observations_max=47448
  local admission_blocks=111624 issue_artifacts=30430 issue_versions=31140 top_versions=28290
  local size_null_share=0.72427 document_bytes="" file_bytes=256 max_added_bytes=10737418240
  # Production's search tails times 2.4, rounded up, in distinct lexemes (length(search) of a
  # search_items row): 1,941 comments over the 750-lexeme bound, the largest comment 11,885, the
  # largest document 35,151 and the largest issue 8,249, exact counts; 27,484 documents over the
  # bound, which the stage reports beside the fixture's and does not write.
  local tail_bound=750 tail_comments=4659 tail_comment_max=28524 tail_document_max=84363
  local tail_issue_max=19798 tail_documents=65962
  # What the parts share: the issues they write on, what the fixture owed and held before them, the
  # search tail's issue and spec, which the preflight's search-tails chooses, and the figures the
  # steps after the writes are held to (st_after_writes' MODE).
  local first="" second="" before_id="" over_before="" writes="" tail_issue="" tail_spec_artifact="" tail_spec_name=""
  local part=all mode=full
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --admin-dsn-env) admin_env=${2:-}; st_value "$1" "$admin_env"; shift 2 ;;
      --app-dsn-env) app_env=${2:-}; st_value "$1" "$app_env"; shift 2 ;;
      --fixture-dir) fixture_dir=${2:-}; st_value "$1" "$fixture_dir"; shift 2 ;;
      --part) part=${2:-}; st_value "$1" "$part"; shift 2 ;;
      --out) out=${2:-}; st_value "$1" "$out"; shift 2 ;;
      --server-binary) binary=${2:-}; st_value "$1" "$binary"; shift 2 ;;
      --server-commit) commit=${2:-}; st_value "$1" "$commit"; shift 2 ;;
      --fixture-server-binary) fixture_binary=${2:-}; st_value "$1" "$fixture_binary"; shift 2 ;;
      --loadgen-binary) loadgen=${2:-}; st_value "$1" "$loadgen"; shift 2 ;;
      --listen-limit) listen_limit=${2:-}; st_value "$1" "$listen_limit"; shift 2 ;;
      --settle-stall) settle_stall=${2:-}; st_value "$1" "$settle_stall"; shift 2 ;;
      --facts-limit) facts_limit=${2:-}; st_value "$1" "$facts_limit"; shift 2 ;;
      --drain-servers) drain_servers=${2:-}; st_value "$1" "$drain_servers"; shift 2 ;;
      --preflight-ranks) preflight_ranks=${2:-}; st_value "$1" "$preflight_ranks"; shift 2 ;;
      --tuples-total) tuples_total=${2:-}; st_value "$1" "$tuples_total"; shift 2 ;;
      --tuples-share) tuples_share=${2:-}; st_value "$1" "$tuples_share"; shift 2 ;;
      --tuples-p50) tuples_p50=${2:-}; st_value "$1" "$tuples_p50"; shift 2 ;;
      --tuples-p99) tuples_p99=${2:-}; st_value "$1" "$tuples_p99"; shift 2 ;;
      --tuples-max) tuples_max=${2:-}; st_value "$1" "$tuples_max"; shift 2 ;;
      --observations-total) observations_total=${2:-}; st_value "$1" "$observations_total"; shift 2 ;;
      --observations-p50) observations_p50=${2:-}; st_value "$1" "$observations_p50"; shift 2 ;;
      --observations-p99) observations_p99=${2:-}; st_value "$1" "$observations_p99"; shift 2 ;;
      --observations-max) observations_max=${2:-}; st_value "$1" "$observations_max"; shift 2 ;;
      --admission-blocks) admission_blocks=${2:-}; st_value "$1" "$admission_blocks"; shift 2 ;;
      --issue-artifacts) issue_artifacts=${2:-}; st_value "$1" "$issue_artifacts"; shift 2 ;;
      --issue-versions) issue_versions=${2:-}; st_value "$1" "$issue_versions"; shift 2 ;;
      --top-artifact-versions) top_versions=${2:-}; st_value "$1" "$top_versions"; shift 2 ;;
      --size-null-share) size_null_share=${2:-}; st_value "$1" "$size_null_share"; shift 2 ;;
      --document-bytes) document_bytes=${2:-}; st_value "$1" "$document_bytes"; shift 2 ;;
      --file-bytes) file_bytes=${2:-}; st_value "$1" "$file_bytes"; shift 2 ;;
      --max-added-bytes) max_added_bytes=${2:-}; st_value "$1" "$max_added_bytes"; shift 2 ;;
      --tail-bound) tail_bound=${2:-}; st_value "$1" "$tail_bound"; shift 2 ;;
      --tail-comments) tail_comments=${2:-}; st_value "$1" "$tail_comments"; shift 2 ;;
      --tail-comment-max) tail_comment_max=${2:-}; st_value "$1" "$tail_comment_max"; shift 2 ;;
      --tail-document-max) tail_document_max=${2:-}; st_value "$1" "$tail_document_max"; shift 2 ;;
      --tail-issue-max) tail_issue_max=${2:-}; st_value "$1" "$tail_issue_max"; shift 2 ;;
      --tail-documents) tail_documents=${2:-}; st_value "$1" "$tail_documents"; shift 2 ;;
      *) st_refuse "stage-legion-facts does not take $1" ;;
    esac
  done
  [[ -n "$admin_env" && -n "$app_env" && -n "$fixture_dir" && -n "$out" && -n "$binary" && -n "$commit" && -n "$fixture_binary" && -n "$loadgen" ]] ||
    st_refuse "stage-legion-facts needs --admin-dsn-env, --app-dsn-env, --fixture-dir, --out, --server-binary, --server-commit, --fixture-server-binary and --loadgen-binary"
  local name value
  for name in listen_limit settle_stall facts_limit preflight_ranks tuples_total tuples_p50 tuples_p99 tuples_max \
    observations_total observations_p50 observations_p99 observations_max admission_blocks issue_artifacts \
    issue_versions top_versions file_bytes max_added_bytes ${document_bytes:+document_bytes} tail_bound \
    tail_comments tail_comment_max tail_document_max tail_issue_max tail_documents; do
    value=${!name}
    [[ "$value" =~ ^[1-9][0-9]{0,11}$ ]] || st_refuse "--${name//_/-} must be a whole number above 0"
  done
  for name in tuples_share size_null_share; do
    value=${!name}
    [[ "$value" =~ ^0?\.[0-9]+$|^1(\.0+)?$ ]] || st_refuse "--${name//_/-} takes a share from 0 to 1, such as 0.5537"
  done
  ((admission_blocks >= 20)) || st_refuse "--admission-blocks must give each of up to ten projects its settings and an admission block"
  ((issue_versions >= issue_artifacts)) || st_refuse "--issue-versions must be at least --issue-artifacts: every artifact holds a version"
  [[ "$drain_servers" =~ ^[0-9]$ ]] || st_refuse "--drain-servers takes 0 to 9 further fixture servers"
  [[ "$part" =~ ^(all|writes|preflight|after)$ ]] || st_refuse "--part takes all, writes, preflight or after, not $part"
  for name in tail_comment_max tail_document_max tail_issue_max; do
    ((${!name} > tail_bound)) || st_refuse "--${name//_/-} must be above --tail-bound $tail_bound: it is a tail's largest row"
  done
  # The documents are the size-null share of every staged version: the top artifact's versions and
  # then, on the first issue, the extra versions and one version each of the rest.
  local split documents files extra
  split="$(python3 -c 'import sys
artifacts, versions, top, share = int(sys.argv[1]), int(sys.argv[2]), int(sys.argv[3]), float(sys.argv[4])
extra = versions - artifacts
documents = round(share * (versions + top)) - top - extra
print(documents, artifacts - documents, extra)' "$issue_artifacts" "$issue_versions" "$top_versions" "$size_null_share")" ||
    st_die "could not split the staged artifacts"
  read -r documents files extra <<<"$split"
  ((documents >= extra && files >= 0)) ||
    st_refuse "--size-null-share $size_null_share leaves $documents documents and $files files on the first issue, which its $extra extra versions do not fit"
  st_commit --server-commit "$commit"
  st_executable --server-binary "$binary"
  st_executable --fixture-server-binary "$fixture_binary"
  st_executable --loadgen-binary "$loadgen"
  require_commands bun curl openssl psql python3 sha256sum
  BASELINE_LISTEN_LIMIT="$listen_limit" baseline_read_listen_limit
  [[ -f "$fixture_dir/fixture.json" ]] || st_refuse "--fixture-dir holds no fixture.json"
  [[ ! -e "$fixture_dir/top-issue.json" ]] ||
    st_refuse "--fixture-dir holds a top-issue.json already: stage-legion-facts stages a fixture once"
  local state="$fixture_dir/stage-writes"
  if [[ "$part" == after ]]; then
    [[ -f "$state/state.json" ]] ||
      st_refuse "--fixture-dir holds no stage-writes/state.json: --part after runs on a fixture a writes or preflight run left"
  else
    [[ ! -e "$state" ]] || st_refuse "--fixture-dir holds a writes run's stage-writes already: only --part after runs on it"
  fi
  [[ ! -e "$out" ]] || st_refuse "--out $out exists already: a stage's record is written once"
  local keys database fixture_commit stub_port issues
  keys="$(bun "$st_ts" get --file "$fixture_dir/fixture.json" --keys database,server_commit,stub_port)" ||
    st_die "could not read fixture.json"
  { read -r database; read -r fixture_commit; read -r stub_port; } <<<"$keys"
  issues="$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["counts"]["issues"])' "$fixture_dir/fixture.json")" ||
    st_die "fixture.json records no issue count"
  mkdir -p "$out/logs" || st_die "could not make $out"
  st_out="$(cd "$out" && pwd)"
  st_work="$(mktemp -d "${TMPDIR:-/tmp}/short-transactions.XXXXXXXX")"
  st_arm_cleanup
  # The shape is computed, and figures no shape reaches are refused, before anything connects.
  local held
  held="$(python3 -c 'import sys; print(round(float(sys.argv[1]) * int(sys.argv[2])))' "$tuples_share" "$issues")" ||
    st_die "could not count the issues that hold workflow tuples"
  bun "$st_ts" legion-shape --issues "$issues" --tuples-total "$tuples_total" --tuples-held "$held" \
    --tuples-p50 "$tuples_p50" --tuples-p99 "$tuples_p99" --tuples-max "$tuples_max" \
    --observations-total "$observations_total" --observations-p50 "$observations_p50" \
    --observations-p99 "$observations_p99" --observations-max "$observations_max" \
    --out-issues "$st_work/shape-issues.csv" --out-runs "$st_work/shape-runs.csv" \
    --out-summary "$st_out/legion-shape.json" || exit $?
  st_log "the shape (legion-shape.json): $(tr -d ' \n' <"$st_out/legion-shape.json")"
  st_guard_dsns "$admin_env" "$app_env"
  st_check_postgres fixture
  local probe legion_rows staged_rows probed_issues
  probe="$(st_admin_psql -tA -F ' ' -v db="$database" <<'SQL'
alter database :"db" with allow_connections true;
select current_database() as admin_db \gset
\connect :"db"
select 'held', (select count(*) from legion_observations) + (select count(*) from workflow_tuples)
  + (select count(*) from workflow_nodes) + (select count(*) from issue_facts)
  + (select count(*) from issue_facts_computed) + (select count(*) from issue_filings)
  + (select count(*) from session_titles where title like 'Legion %'),
  (select count(*) from artifacts where slug like 'staged-%'), (select count(*) from issues);
\connect :"admin_db"
alter database :"db" with allow_connections false;
SQL
  )" || st_die "could not read the fixture $database"
  read -r _ legion_rows staged_rows probed_issues <<<"$probe"
  [[ "$legion_rows" =~ ^[0-9]+$ && "$staged_rows" =~ ^[0-9]+$ && "$probed_issues" =~ ^[0-9]+$ ]] ||
    st_die "could not read the fixture $database: '$probe'"
  ((probed_issues == issues)) || st_die "the fixture $database holds $probed_issues issues, not fixture.json's $issues"
  if [[ "$part" == after ]]; then
    ((legion_rows == 0)) ||
      st_refuse "the fixture $database already holds $legion_rows rows of the Legion facts' inputs or facts: the steps after the writes run once"
    ((staged_rows > 0)) || st_refuse "the fixture $database holds no staged artifact: no writes run staged it"
  else
    ((legion_rows + staged_rows == 0)) ||
      st_refuse "the fixture $database already holds $((legion_rows + staged_rows)) rows of the Legion facts' inputs, facts or staged artifacts: stage-legion-facts stages a fixture that holds none"
  fi
  local db_admin
  run_database_url_env db_admin "$st_admin_env" "$database" "this recipe stages the fixture there" ||
    st_refuse "$db_admin"
  if [[ "$part" == after ]]; then
    st_stage_resume "$state"
  else
    st_stage_choose
    st_preflight
    if [[ "$part" == preflight ]]; then
      st_stage_record "$state" preflight "$st_out/preflight-top-issue.json"
      st_cluster_databases_check
      return
    fi
    st_stage_issue_artifacts
    if [[ "$part" == writes ]]; then
      st_stage_record "$state" full "$st_out/top-issue.json"
      st_cluster_databases_check
      return
    fi
  fi
  st_after_writes "$database" "$db_admin" "$mode"
  [[ "$part" != after ]] || rm -r -- "$state" || st_die "could not remove $state"
  st_cluster_databases_check
}

# st_stage_record STATE MODE RECORD: a writes or preflight run's record of what the steps after
# its writes read, whose locals it reads, in the directory STATE inside the fixture's record, which
# checkpoint packs: the MODE those steps run in, the newest event and the comments over the bound
# before the writes (state.json), every table's bytes before them and the top-issue record RECORD.
st_stage_record() {
  mkdir "$1" || st_die "could not make $1"
  cp "$st_work/bytes-before.txt" "$1/bytes-before.txt" || st_die "could not keep the bytes before the writes in $1"
  cp "$3" "$1/top-issue.json" || st_die "could not keep $3 in $1"
  python3 -c 'import json, sys
json.dump({"mode": sys.argv[1], "before_id": int(sys.argv[2]), "over_before": int(sys.argv[3])}, open(sys.argv[4], "w"))' \
    "$2" "$before_id" "${over_before:-0}" "$1/state.json" || st_die "could not write $1/state.json"
  st_log "the steps after the writes read $1: mode $2, the events above $before_id, ${over_before:-0} comments over $tail_bound before them"
}

# st_stage_resume STATE: the locals and files st_stage_record kept in STATE, back where the writes
# left them for st_after_writes, and the fixture database open again (the rerun probe closed it).
st_stage_resume() {
  local keys record="$st_out/top-issue.json"
  keys="$(bun "$st_ts" get --file "$1/state.json" --keys mode,before_id,over_before)" || st_die "could not read $1/state.json"
  { read -r mode; read -r before_id; read -r over_before; } <<<"$keys"
  [[ "$mode" == full || "$mode" == preflight ]] || st_die "$1/state.json names the mode '$mode', not full or preflight"
  [[ "$mode" == full ]] || record="$st_out/preflight-top-issue.json"
  cp "$1/bytes-before.txt" "$st_work/bytes-before.txt" || st_die "could not read $1/bytes-before.txt"
  cp "$1/top-issue.json" "$record" || st_die "could not read $1/top-issue.json"
  st_admin_psql -c "alter database \"$database\" with allow_connections true" || st_die "could not open the fixture $database"
  st_log "the steps after the writes, from $1: mode $mode, the events above $before_id, $over_before comments over $tail_bound before them"
}

# st_cluster_databases_check: logs the cluster's databases and dies unless they are exactly the
# fixture's: template0, template1, the administrative DSN's database and the fixture database. A
# part ends with it because checkpoint packs the whole cluster after it: a copy the stage left
# behind would be packed with the fixture.
st_cluster_databases_check() {
  local held want
  held="$(st_admin_psql -tA <<<'select datname from pg_database order by datname collate "C"')" ||
    st_die "could not list the cluster's databases"
  want="$(printf '%s\n' template0 template1 "$st_admin_database" "$database" | LC_ALL=C sort -u)"
  st_log "the cluster's databases: $(tr '\n' ' ' <<<"$held")"
  [[ "$held" == "$want" ]] ||
    st_die "the cluster holds the databases $(tr '\n' ' ' <<<"$held")rather than exactly $(tr '\n' ' ' <<<"$want")(no copy may be packed with the fixture)"
}

# st_staged_bytes FILE DSN: each table's bytes, heap, TOAST and indexes, in the database DSN
# connects to, into FILE as `name bytes`, sorted for join.
st_staged_bytes() {
  local sizes
  sizes="$(st_psql "$2" -tA -F ' ' -c "select c.relname, pg_total_relation_size(c.oid) from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'm', 'p')")" ||
    st_die "could not read the table sizes of $2"
  LC_ALL=C sort <<<"$sizes" >"$1" || st_die "could not write $1"
}

# st_publish_staged_events DSN: every event the stage's writes appended (above before_id) stands
# published in the database DSN connects to, as the seed leaves every event (dispatch-seed's
# writeEvents) and production's outbox one it delivered; the servers here ran with NATS off. psql
# reads the statement from its input, the one place it substitutes a variable.
st_publish_staged_events() {
  st_psql "$1" -v before="$before_id" <<<'update events set notify = false, published_at = created_at where id > :before and published_at is null' ||
    st_die "could not mark the staged writes' events published"
}

# st_staged_artifacts_owed: prints what the fixture servers' queues still owe of the staged writes'
# work, each count as NAME=N, which st_wait_draining follows, and succeeds once they owe none of it:
# no search item or term owed, no document settlement pending, no staged document or the search
# tail's spec owing its block windows, and no more vectors unembedded than before the writes. It
# also prints the allowance and the rows the embedding queue holds, re-embeddings of a changed text
# among them, which the settling does not wait for.
st_staged_artifacts_owed() {
  local answer counts settled
  answer="$(st_psql "$db_admin" -tA -F '|' -v pending="$st_pending_vectors" -v spec="$tail_spec_artifact" <<'SQL'
with vectors as (
  select count(*) filter (where embedding is null and not dead) as unembedded,
    count(*) filter (where embedded_hash is distinct from content_hash and not dead) as queued
  from embeddings
), owed as (
  select (select count(*) from search_items_queue) as search_items,
    (select count(*) from search_term_queue) as search_terms,
    (select count(*) from doc_settlements_pending) as settlements,
    (select count(*) from document_block_versions v join artifacts a on a.id = v.artifact_id
      where (a.slug like 'staged-%' or a.id = nullif(:'spec', '')::uuid) and v.windows_owed_at is not null) as windows,
    unembedded, queued
  from vectors
)
select format('search_items_queue=%s search_term_queue=%s doc_settlements_pending=%s staged_windows_owed=%s vectors_unembedded=%s (allowance %s, embedding queue %s)',
    search_items, search_terms, settlements, windows, unembedded, :pending, queued),
  search_items = 0 and search_terms = 0 and settlements = 0 and windows = 0 and unembedded <= :pending
from owed;
SQL
  )" || return 1
  IFS='|' read -r counts settled <<<"$answer"
  printf '%s\n' "$counts"
  [[ "$settled" == t ]]
}

# st_search_tails_read DSN: one line for each kind of search_items row in the database DSN
# connects to: the kind, its rows, its rows over --tail-bound distinct lexemes and its largest row's
# lexemes.
st_search_tails_read() {
  st_psql "$1" -tA -F ' ' -v bound="$tail_bound" <<'SQL'
select kind, count(*), count(*) filter (where length(search) > :bound), coalesce(max(length(search)), 0)
from search_items group by kind order by kind;
SQL
}

# st_search_tails_check FILE COMMENTS: FILE holds st_search_tails_read's lines once the writes
# settled. It prints the tails and dies unless the database holds COMMENTS comments over the
# bound, a comment, a document and an issue each at least its tail's largest figure, and no message
# or ask over the bound.
st_search_tails_check() {
  local comments=$2 kind over most comments_over=0 comment_max=0 documents_over=0 document_max=0 issue_max=0
  local short=()
  while read -r kind _ over most; do
    case "$kind" in
      comment) comments_over=$over comment_max=$most ;;
      document) documents_over=$over document_max=$most ;;
      issue) issue_max=$most ;;
      message | ask) ((most <= tail_bound)) || short+=("its largest $kind holds $most lexemes, over $tail_bound") ;;
    esac
  done <"$1"
  st_log "the search tails, in distinct lexemes of search_items rows: $comments_over comments over $tail_bound (at least $comments owed), the largest comment $comment_max (--tail-comment-max $tail_comment_max), the largest document $document_max (--tail-document-max $tail_document_max), the largest issue $issue_max (--tail-issue-max $tail_issue_max); $documents_over documents over $tail_bound, beside production's $tail_documents at the growth factor, which the stage does not write"
  ((comments_over >= comments)) || short+=("$comments_over comments over $tail_bound, not $comments")
  ((comment_max >= tail_comment_max)) || short+=("its largest comment holds $comment_max lexemes, not $tail_comment_max")
  ((document_max >= tail_document_max)) || short+=("its largest document holds $document_max lexemes, not $tail_document_max")
  ((issue_max >= tail_issue_max)) || short+=("its largest issue holds $issue_max lexemes, not $tail_issue_max")
  ((${#short[@]} == 0)) || st_die "the staged fixture lacks production's search tails: $(IFS=';'; printf '%s' "${short[*]}")"
}

# st_boot_drains COUNT: boots COUNT more of the fixture's servers on the database the first one
# serves, with its bearer and signing key, so that their queues claim batches beside its own; each
# logs to logs/fixture-drain-N.log.
# shellcheck disable=SC2154 # lib-baseline.sh assigns them
st_boot_drains() {
  local n kept=$baseline_log
  for ((n = 1; n <= $1; n++)); do
    st_log_names["fixture-drain-$n"]="fixture-drain-$n.log"
    BASELINE_NATS_URL="" baseline_boot "fixture-drain-$n" "$baseline_binary" "$baseline_database_url"
    st_drain_pids+=("$baseline_boot_pid")
  done
  baseline_log=$kept
}

# st_wait_writers PID:WHAT:LOG…: waits for every writer, and dies at the first that fails, with
# the end of its log.
st_wait_writers() {
  local left=("$@") next item pid what log status
  while ((${#left[@]} > 0)); do
    next=()
    for item in "${left[@]}"; do
      IFS=: read -r pid what log <<<"$item"
      if kill -0 "$pid" 2>/dev/null; then
        next+=("$item")
        continue
      fi
      status=0
      wait "$pid" || status=$?
      ((status == 0)) || st_die "$what were not written: $(tail -n 5 "$log")"
      st_log "$what were written"
    done
    left=("${next[@]}")
    ((${#left[@]} == 0)) || sleep 5
  done
  st_writer_pids=()
}

# st_stage_choose: what stage-legion-facts writes on, read from the fixture before any write into
# the stage's locals: the top issue and its second, the median document version, the vectors owed
# and the newest event before the writes, the fixture's own search tails, the search tail's spec
# candidates and the comments' issues, and each table's bytes. It dies if a message or an ask is
# over the bound, which no write here could undo.
st_stage_choose() {
  local chosen
  st_admin_psql -c "alter database \"$database\" with allow_connections true" ||
    st_die "could not open the fixture $database"
  chosen="$(st_psql "$db_admin" -tA <<'SQL'
with largest as (select project_key from issues group by 1 order by count(*) desc, 1 limit 1)
select string_agg(key, ' ' order by md5(key), key) from (
  select key from issues where project_key = (select project_key from largest) and closed_at is null
  order by md5(key), key limit 2) chosen
SQL
  )" || st_die "could not choose the top issue"
  read -r first second <<<"$chosen"
  [[ -n "$first" && -n "$second" ]] || st_die "the largest project holds no two open issues to stage the top issue's artifacts on"
  if [[ -z "$document_bytes" ]]; then
    document_bytes="$(st_psql "$db_admin" -tAc 'select percentile_disc(0.5) within group (order by octet_length(markdown)) from artifact_versions where markdown is not null')" ||
      st_die "could not read the fixture's median document version"
  fi
  st_pending_vectors="$(st_psql "$db_admin" -tAc 'select count(*) from embeddings where embedding is null and not dead')" ||
    st_die "could not count the vectors owed"
  before_id="$(st_psql "$db_admin" -tAc 'select coalesce(max(id), 0) from events')" || st_die "could not read the newest event"
  # The fixture's own comments over the bound count toward --tail-comments.
  st_search_tails_read "$db_admin" >"$st_work/tails-before.txt" || st_die "could not read the fixture's search_items"
  ! awk -v bound="$tail_bound" '($1 == "message" || $1 == "ask") && $4 > bound { found = 1 } END { exit !found }' "$st_work/tails-before.txt" ||
    st_die "the fixture holds a message or an ask over $tail_bound lexemes, which production's tails hold none of: $(tr '\n' ';' <"$st_work/tails-before.txt")"
  over_before="$(awk '$1 == "comment" { print $3 }' "$st_work/tails-before.txt")"
  writes=$((tail_comments - ${over_before:-0}))
  ((writes >= 1)) || writes=1
  # The spec candidates: open issues of the largest project whose spec is a document. An issue
  # Legion runs takes a spec version from a person or an architect alone, so roots whose labels do
  # not name Legion come first.
  st_psql "$db_admin" -tA -F $'\t' -v first="$first" -v second="$second" >"$st_work/tail-spec-candidates.txt" <<'SQL' ||
with largest as (select project_key from issues group by 1 order by count(*) desc, 1 limit 1)
select i.key, a.id, a.name from issues i join artifacts a on a.issue_key = i.key and a.is_primary
where i.project_key = (select project_key from largest) and i.closed_at is null
  and i.key not in (:'first', :'second')
  and exists (select 1 from artifact_versions v where v.artifact_id = a.id and v.markdown is not null)
order by i.parent_key is not null or exists (select 1 from unnest(i.labels) l where lower(l collate "C") = 'legion'),
  md5(i.key), i.key
limit 20
SQL
    st_die "could not choose the search tail's spec candidates"
  [[ -s "$st_work/tail-spec-candidates.txt" ]] ||
    st_die "the largest project holds no third open issue with a document as its spec for the search tail"
  st_psql "$db_admin" -tA -v first="$first" -v second="$second" -v n="$writes" \
    >"$st_work/tail-comment-issues.txt" <<'SQL' ||
select key from issues where key not in (:'first', :'second') order by md5(key), key limit :n
SQL
    st_die "could not choose the search tail's comments' issues"
  st_staged_bytes "$st_work/bytes-before.txt" "$db_admin"
}

# st_fixture_server_start LOG: the stub embedder and the fixture's own server on the fixture
# database, its log logs/LOG.
st_fixture_server_start() {
  st_start_stub "$loadgen" "$stub_port"
  run_database_url_env st_conninfo "$st_app_env" "$database" "the fixture's own server writes the staged artifacts there" ||
    st_refuse "$st_conninfo"
  st_server_inputs "$fixture_commit" "$fixture_binary" "$stub_port" "$listen_limit"
  st_log_names["baseline-server"]="$1"
  baseline_start
  st_check_commit "$fixture_commit"
}

# st_fixture_servers_stop STUB_LOG: stops every fixture server and the stub embedder, and keeps
# their logs, the stub's as logs/STUB_LOG, since each start of the stub writes its log afresh.
st_fixture_servers_stop() {
  local pid
  for pid in "${st_drain_pids[@]}"; do
    st_stop_pid "$pid"
  done
  st_drain_pids=()
  baseline_stop_server
  st_copy_server_logs || st_die "could not keep the fixture servers' logs"
  baseline_stop
  st_log_names=()
  st_stop_pid "$st_stub_pid"
  st_stub_pid=""
  cp "$st_work/stub-embed.log" "$st_out/logs/$1" || st_die "could not keep the stub embedder's log"
}

# st_artifacts_writer PHASE OUT: short-transactions.ts issue-artifacts' PHASE through the fixture's
# server, its top-issue record to OUT.
st_artifacts_writer() {
  ST_AGENT_TOKEN="$baseline_token" bun "$st_ts" issue-artifacts --url "$baseline_url" --token-env ST_AGENT_TOKEN \
    --issue "$first" --documents "$documents" --files "$files" --extra-versions "$extra" --top-issue "$second" \
    --top-versions "$top_versions" --document-bytes "$document_bytes" --file-bytes "$file_bytes" --phase "$1" \
    --preflight-record "$st_out/issue-artifacts-preflight.json" --out "$2"
}

# st_tails_writer PHASE: short-transactions.ts search-tails' PHASE through the fixture's server.
st_tails_writer() {
  ST_AGENT_TOKEN="$baseline_token" bun "$st_ts" search-tails --url "$baseline_url" --token-env ST_AGENT_TOKEN \
    --comment-issues "$st_work/tail-comment-issues.txt" --comments "$writes" --comment-max "$tail_comment_max" \
    --bound "$tail_bound" --spec-candidates "$st_work/tail-spec-candidates.txt" \
    --document-lexemes "$tail_document_max" --spec-lexemes "$tail_issue_max" --phase "$1" \
    --preflight-record "$st_out/search-tails-preflight.json" --out "$st_out/search-tails.json"
}

# st_preflight: stage-legion-facts' preflight, whose locals it reads: one item of every kind each
# later part writes, and every step that follows the writes, before any long write, so a part that
# cannot run stops the stage in its first hour. st_preflight_writes writes and settles the items;
# then, unless --part preflight stops there, st_after_writes runs every step that follows the
# writes on a copy of the fixture, as the whole stage runs them, at the preflight's figures, and
# the copy is dropped. Each probe's result is logged, and the first that fails stops the stage.
st_preflight() {
  local copy="${database}_preflight" copy_admin
  st_preflight_writes
  [[ "$part" != preflight ]] || return 0
  st_log "preflight: every step after the writes, in $copy, a copy of the fixture"
  st_create_database "$copy" "$database"
  run_database_url_env copy_admin "$st_admin_env" "$copy" "this recipe copies the fixture there for the preflight" ||
    st_refuse "$copy_admin"
  st_after_writes "$copy" "$copy_admin" preflight
  st_drop_database "$copy" || st_die "could not drop $copy"
  st_log "preflight passed"
}

# st_preflight_writes: the preflight's writes, whose locals it reads: the fixture's server writes
# the top issue's first document, file, second version and top-artifact version, and the search
# tails' largest comment, spec version and document, which count among the stage's writes, and
# the settling waits for their work as it waits for all of it.
st_preflight_writes() {
  local keys
  st_log "preflight: one item of every kind the stage writes, before its long writes (logs/preflight-*.log)"
  st_fixture_server_start preflight-fixture-server.log
  st_artifacts_writer preflight "$st_out/preflight-top-issue.json" >"$st_out/logs/preflight-issue-artifacts.log" 2>&1 ||
    st_die "preflight: the top issue's first document, file, second version and top-artifact version were not written: $(tail -n 5 "$st_out/logs/preflight-issue-artifacts.log")"
  st_log "preflight: the top issue's first document, file, second version and top-artifact version are written"
  st_tails_writer preflight >"$st_out/logs/preflight-search-tails.log" 2>&1 ||
    st_die "preflight: the search tails' largest comment, spec version and document were not written: $(tail -n 5 "$st_out/logs/preflight-search-tails.log")"
  keys="$(bun "$st_ts" get --file "$st_out/search-tails-preflight.json" --keys spec_issue,spec_artifact,spec_name)" ||
    st_die "could not read search-tails-preflight.json"
  { read -r tail_issue; read -r tail_spec_artifact; read -r tail_spec_name; } <<<"$keys"
  st_log "preflight: the search tails' largest comment, $tail_issue's spec ($tail_spec_name) and a document on it are written ($(grep -c 'answered 404' "$st_out/logs/preflight-search-tails.log") spec candidates refused before it)"
  st_wait_draining "$settle_stall" 60 "preflight: the settling of those writes" "$st_out/logs/preflight-settle.log" st_staged_artifacts_owed
  st_fixture_servers_stop stub-embed-preflight.log
}

# st_stage_issue_artifacts: st_stage_legion_facts' writes after the preflight, whose locals it
# reads: the rest of the top issue's artifacts and of production's search tails, through the
# fixture's own servers, until their work has settled.
st_stage_issue_artifacts() {
  local artifacts_pid tails_pid
  st_log "the top issue's artifacts: $issue_artifacts on $first ($documents documents of $document_bytes bytes, $files files of $file_bytes bytes, $extra second versions), and $top_versions versions of one document on $second; the fixture's server writes them (logs/fixture-server.log, logs/issue-artifacts.log)"
  st_log "the search tails: $writes comments over $tail_bound lexemes, the largest of $tail_comment_max, beside the fixture's ${over_before:-0}, one on each of $writes issues; on $tail_issue a document of $tail_document_max lexemes and its spec ($tail_spec_name) of $tail_issue_max (logs/search-tails.log); $drain_servers more fixture servers drain the queues beside the first (logs/fixture-drain-N.log)"
  st_fixture_server_start fixture-server.log
  # The two writers touch other issues, whose owner locks the server takes apart, so they run side
  # by side; the top artifact's versions, one after another on one issue, are the longest.
  st_artifacts_writer rest "$st_out/top-issue.json" >"$st_out/logs/issue-artifacts.log" 2>&1 &
  artifacts_pid=$!
  st_writer_pids+=("$artifacts_pid")
  st_tails_writer rest >"$st_out/logs/search-tails.log" 2>&1 &
  tails_pid=$!
  st_writer_pids+=("$tails_pid")
  st_boot_drains "$drain_servers"
  st_wait_writers "$artifacts_pid:the top issue's artifacts:$st_out/logs/issue-artifacts.log" \
    "$tails_pid:the search tails:$st_out/logs/search-tails.log"
  st_wait_draining "$settle_stall" 60 "the staged writes' settling" "$st_out/logs/settle.log" st_staged_artifacts_owed
  st_fixture_servers_stop stub-embed-fixture.log
}

# st_after_writes TARGET TARGET_ADMIN MODE: every step that follows the writes and their settling,
# in the database TARGET (TARGET_ADMIN, the administrative DSN's connection to it), whose locals it
# reads: the writes' events stand published; search_items holds the tails; the bytes every table
# gained since before the writes stay within --max-added-bytes; the top-issue record goes beside
# the fixture's record and the top-issue drive describes it; the Legion facts' inputs are written;
# and the head's consumer computes their rows, which come into TARGET. MODE full holds the steps
# to the stage's figures. MODE preflight, the preflight's, holds them to its own: the comments over
# the bound the preflight wrote, its top-issue record into a directory of the stage's own, the
# --preflight-ranks largest ranks' inputs and the observed issues' facts.
st_after_writes() {
  local target=$1 target_admin=$2 mode=$3 comments record destination ranks="" scope=all prefix=legion-facts
  local grown added
  comments=$tail_comments record="$st_out/top-issue.json" destination=$fixture_dir
  if [[ "$mode" == preflight ]]; then
    comments=$((${over_before:-0} + 1)) record="$st_out/preflight-top-issue.json"
    destination="$st_work/preflight-fixture" ranks=$preflight_ranks scope=observed prefix=preflight-facts
  fi
  st_publish_staged_events "$target_admin"
  st_log "$mode: the staged writes' events stand published in $target"
  st_search_tails_read "$target_admin" >"$st_work/tails-$mode.txt" || st_die "could not read the search_items of $target"
  st_search_tails_check "$st_work/tails-$mode.txt" "$comments"
  st_staged_bytes "$st_work/bytes-$mode.txt" "$target_admin"
  grown="$(LC_ALL=C join -a 2 "$st_work/bytes-before.txt" "$st_work/bytes-$mode.txt" |
    awk 'NF == 3 { print $1, $3 - $2 } NF == 2 { print $1, $2 }' | sort -k2,2nr)" ||
    st_die "could not compare the table sizes of $target"
  added="$(awk '{ s += $2 } END { print s + 0 }' <<<"$grown")"
  st_log "$mode: the staged writes added $added bytes to $target (heap, TOAST and indexes); the tables that grew most:"
  awk '$2 > 0 && NR <= 20' <<<"$grown"
  ((added <= max_added_bytes)) ||
    st_die "the staged writes added $added bytes, past --max-added-bytes $max_added_bytes: the fixture is not sealed"
  mkdir -p "$destination" || st_die "could not make $destination"
  cp "$record" "$destination/top-issue.json" || st_die "could not write $destination/top-issue.json"
  bun "$st_ts" top-issue-drive --record "$destination/top-issue.json" --describe yes ||
    st_die "could not describe the top-issue drive"
  st_stage_legion_inputs "$target" "$target_admin" "$ranks"
  st_stage_legion_rows "$target" "$target_admin" "$scope" "$prefix"
  st_log "$mode: every step after the writes ran in $target"
}

# st_stage_legion_inputs DATABASE ADMIN_DSN [RANKS]: st_stage_legion_facts' second part, the Legion
# facts' inputs in one transaction in DATABASE (ADMIN_DSN, the administrative DSN's connection to
# it), whose locals it reads; with RANKS, those of the RANKS largest ranks alone, as the preflight
# writes them in a copy. The staged rows are the rows production's writers leave: events' actors
# as the event broker stores a session's, session_titles and issue_sessions as their triggers keep
# them, the plan and run nodes and tuples as workflowstore's writes leave them, by the project's
# daemon session, and observations under the observations' lock, as the intake's writes leave them
# with legion_current kept by its trigger.
st_stage_legion_inputs() {
  local target=$1 target_admin=$2 ranks=${3:-}
  st_log "the Legion facts' inputs in $target${ranks:+, of the largest $ranks ranks}: Legion sessions, workflow tuples and observations, and $admission_blocks admission blocks"
  # psql reads a \copy's file name as written, so the shape goes into a schema of the stage's own
  # first, which the transaction below takes it from and drops.
  st_admin_psql -c "alter database \"$target\" with allow_connections true" ||
    st_die "could not open $target"
  st_psql "$target_admin" -1 -c 'create schema short_transactions_stage' \
    -c 'create table short_transactions_stage.shape (rank int primary key, tuples int not null, observations int not null, plan_versions int not null)' \
    -c 'create table short_transactions_stage.runs (rank int, ordinal int, kind text, place int, role text, typed boolean, start_commit boolean, failed boolean, end_commit boolean, running boolean, primary key (rank, ordinal))' \
    -c "\\copy short_transactions_stage.shape from '$st_work/shape-issues.csv' with (format csv)" \
    -c "\\copy short_transactions_stage.runs from '$st_work/shape-runs.csv' with (format csv)" ||
    st_die "could not load the shape into $target"
  st_admin_psql -v db="$target" -v tuples_max="$tuples_max" -v observations_max="$observations_max" \
    -v admission_blocks="$admission_blocks" -v ranks="${ranks:-2147483647}" <<'SQL' ||
select current_database() as admin_db \gset
\connect :"db"
begin;
create temporary table stage_figures as
select :tuples_max::bigint as tuples_max, :observations_max::bigint as observations_max,
  :admission_blocks::bigint as admission_blocks;
create temporary table stage_shape as select * from short_transactions_stage.shape;
create temporary table stage_runs as select * from short_transactions_stage.runs;
drop schema short_transactions_stage cascade;
create unique index on stage_shape (rank);
create unique index on stage_runs (rank, ordinal);
select date_trunc('second', max(created_at)) as newest from events \gset
-- Each issue's life runs from its creation to its close, or to the fixture's newest event, and its
-- root is the top of its parent chain, which its `tree` names as a daemon names it.
create temporary table stage_issues as
with recursive up (key, at, depth) as (
  select key, key, 0 from issues
  union all
  select up.key, p.key, up.depth + 1
  from up join issues i on i.key = up.at join issues p on p.key = i.parent_key
  where up.depth < 64
), roots as (
  select distinct on (key) key, at as root from up order by key, depth desc
)
select i.key, i.project_key, i.created_at, i.closed_at, r.root,
  greatest(coalesce(i.closed_at, :'newest'::timestamptz), i.created_at + interval '1 hour') as life_end,
  (row_number() over (order by md5(i.key), i.key) - 1)::int as rank
from issues i join roots r using (key);
create unique index on stage_issues (rank);
analyze stage_issues;
do $$
begin
  if (select count(*) from stage_issues) <> (select count(*) from stage_shape) then
    raise exception 'the fixture holds % issues and the shape % ranks', (select count(*) from stage_issues),
      (select count(*) from stage_shape);
  end if;
end $$;
-- The largest ranks come first (legion-shape), so a preflight's ranks hold both largest figures.
delete from stage_issues where rank >= :ranks;
delete from stage_shape where rank >= :ranks;
delete from stage_runs where rank >= :ranks;
-- The sessions: each issue's first seed-session pairs by md5 become its Legion roles' sessions,
-- their events carrying the role's title as an event's actor carries it (actor.origin.session_title).
create temporary table stage_roles as
select role, (ordinality - 1)::int as position
from unnest(array['architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger']) with ordinality as r(role, ordinality);
create temporary table stage_sessions as
select p.issue_key, p.session_id as seed_session, r.role,
  md5('short-transactions legion session ' || p.issue_key || ' ' || r.role)::uuid::text as session_id,
  'Legion ' || r.role || ' · ' || p.issue_key as title
from (select issue_key, session_id,
        (row_number() over (partition by issue_key order by md5(issue_key || ':' || session_id), session_id) - 1)::int as position
      from issue_sessions where session_id like 'seed-session-%' and issue_key in (select key from stage_issues)) p
join stage_roles r on r.position = p.position;
create index on stage_sessions (issue_key, seed_session);
analyze stage_sessions;
update events e
set actor = jsonb_build_object('kind', 'session', 'id', s.session_id, 'origin', jsonb_build_object('session_title', s.title))
from stage_sessions s
where e.issue_key = s.issue_key and e.actor->>'kind' = 'session' and e.actor->>'id' = s.seed_session;
-- An event's insert records its session's title (events_session_title); a moved event's is
-- recorded as that trigger leaves it, the title of the session's newest event.
insert into session_titles (session_id, title, titled_at)
select s.session_id, s.title, max(e.created_at)
from stage_sessions s join events e on e.issue_key = s.issue_key and e.actor->>'id' = s.session_id
group by s.session_id, s.title;
-- An issue with no seed-session pair gets one event of each role, appended on the issue as the
-- event broker appends one: the next seq of the issue, which the issue's row then names.
create temporary table stage_appended as
select i.key as issue_key, r.role, r.position,
  md5('short-transactions legion session ' || i.key || ' ' || r.role)::uuid::text as session_id,
  'Legion ' || r.role || ' · ' || i.key as title,
  coalesce(x.last_seq, 0) + r.position + 1 as seq,
  greatest(x.created_at, coalesce(x.last_event_at, x.created_at)) + make_interval(secs => r.position + 1) as at
from stage_issues i join issues x on x.key = i.key cross join stage_roles r
where not exists (select 1 from stage_sessions s where s.issue_key = i.key);
insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
select issue_key, seq, 'comment.resolved',
  jsonb_build_object('kind', 'session', 'id', session_id, 'origin', jsonb_build_object('session_title', title)),
  '{"seeded": true}', false, at, at
from stage_appended order by issue_key, position;
update issues x set last_seq = a.seq, last_event_at = a.at, last_event_at_seq = a.seq,
  updated_at = greatest(x.updated_at, a.at)
from (select distinct on (issue_key) issue_key, seq, at from stage_appended order by issue_key, position desc) a
where x.key = a.issue_key;
insert into stage_sessions (issue_key, seed_session, role, session_id, title)
select issue_key, null, role, session_id, title from stage_appended;
-- issue_sessions and the appended events' titles are kept by deferred triggers, run here so the
-- checks below read them.
set constraints all immediate;
-- The workflow: each node and tuple by the project's daemon session, as the steps and plans routes
-- write them; no event (source_event 0).
create temporary table stage_daemon as
select project_key, jsonb_build_object('kind', 'session', 'id', 'legion-daemon:' || project_key) as who
from (select distinct project_key from stage_issues) p;
create temporary table stage_plan_writes as
select i.key, i.project_key, i.rank, s.plan_versions, v.version,
  md5('short-transactions legion plan ' || i.key)::uuid::text as id,
  date_trunc('second', i.created_at + (i.life_end - i.created_at) * ((v.version - 0.95) / s.plan_versions)) as at,
  coalesce((select a.id::text from artifacts a where a.issue_key = i.key and a.is_primary limit 1),
    md5('short-transactions legion plan document ' || i.key)::uuid::text) as document,
  '[{"id":"work","steps":' || (array['["planner","implementer","tester","reviewer"]',
    '["planner","implementer","checker","tester","reviewer"]',
    '["planner","implementer","checker","tester","reviewer","acceptance:owner"]',
    '["planner","implementer","checker","reviewer","tester","acceptance:owner"]',
    '["planner","implementer","checker","tester","reviewer","acceptance:owner"]'])[(v.version - 1) % 5 + 1] || '}]' as tasks
from stage_issues i join stage_shape s using (rank) cross join generate_series(1, s.plan_versions) v(version)
where s.plan_versions > 0;
insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
select 'plan', f.id, 'plan', 'project', 'live',
  jsonb_build_object('issue', f.key, 'project', f.project_key, 'generation', 1, 'source', 'owner',
    'artifact_id', f.document, 'version', f.plan_versions,
    'tasks', (select w.tasks from stage_plan_writes w where w.key = f.key and w.version = f.plan_versions)::jsonb),
  f.at, d.who, 0
from stage_plan_writes f join stage_daemon d using (project_key)
where f.version = 1 order by f.rank;
insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select 'plan', w.id, t.kind, t.to_kind, t.to_id, w.at, d.who, 0, true
from stage_plan_writes w join stage_daemon d using (project_key)
cross join lateral (values
  (1, 'issue', 'value', w.key, w.version = 1),
  (2, 'project', 'value', w.project_key, w.version = 1),
  (3, 'generation', 'value', '1', w.version = 1),
  (4, 'source', 'value', 'owner', true),
  (5, 'artifact_id', 'value', w.document, true),
  (6, 'version', 'value', w.version::text, true),
  (7, 'tasks', 'value', w.tasks, true),
  (8, 'part_of', 'issue', w.key, w.version = 1)
) t(ordinal, kind, to_kind, to_id, stated)
where t.stated
order by w.rank, w.version, t.ordinal;
create temporary table stage_run_nodes as
select i.key, i.project_key, i.rank, r.ordinal, r.kind, r.place, r.role, r.typed, r.start_commit, r.failed,
  r.end_commit, r.running,
  md5('short-transactions legion run ' || i.key || ' ' || r.ordinal)::uuid::text as id,
  coalesce(s.session_id, md5('short-transactions legion run session ' || i.key || ' ' || r.ordinal)::uuid::text) as session_id,
  date_trunc('second', i.created_at + (i.life_end - i.created_at) * ((r.ordinal + 0.1) / c.runs)) as started,
  date_trunc('second', i.created_at + (i.life_end - i.created_at) * ((r.ordinal + 0.9) / c.runs)) as ended,
  md5('short-transactions legion handoff ' || i.key || ' ' || r.ordinal)::uuid::text as report,
  md5('start ' || i.key || ' ' || r.ordinal) || left(md5('start commit ' || i.key || ' ' || r.ordinal), 8) as start_sha,
  md5('end ' || i.key || ' ' || r.ordinal) || left(md5('end commit ' || i.key || ' ' || r.ordinal), 8) as end_sha
from stage_runs r join stage_issues i using (rank)
join (select rank, count(*)::float8 as runs from stage_runs group by rank) c using (rank)
left join stage_sessions s on s.issue_key = i.key and s.role = r.role;
insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
select 'step', n.id, 'step', 'project', 'live', jsonb_strip_nulls(jsonb_build_object(
    'issue', n.key, 'project', n.project_key, 'generation', 1, 'task', 'work', 'kind', n.kind, 'step', n.place,
    'role', n.role, 'type', case when n.typed then n.role end, 'agent', 'omp', 'session', n.session_id,
    'model', 'anthropic/claude-opus-4-5', 'started_at', to_char(n.started at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
    'start_commit', case when n.start_commit then n.start_sha end,
    'set_model', case when not n.running then 'anthropic/claude-opus-4-5' end,
    'answers', case when not n.running then '[{"model":"anthropic/claude-opus-4-5","calls":12}]'::jsonb end,
    'result', case when n.running then null when n.failed then 'failed' else 'passed' end,
    'ended_at', case when not n.running then to_char(n.ended at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') end,
    'returned_to', case when n.failed then 2 end,
    'report', case when not n.running then n.report end,
    'end_commit', case when n.end_commit then n.end_sha end)),
  n.started, d.who, 0
from stage_run_nodes n join stage_daemon d using (project_key)
order by n.rank, n.ordinal;
insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select 'step', n.id, t.kind, t.to_kind, t.to_id, t.at, d.who, 0, true
from stage_run_nodes n join stage_daemon d using (project_key)
cross join lateral (values
  (1, 'issue', 'value', n.key, n.started, true),
  (2, 'project', 'value', n.project_key, n.started, true),
  (3, 'generation', 'value', '1', n.started, true),
  (4, 'task', 'value', 'work', n.started, true),
  (5, 'kind', 'value', n.kind, n.started, true),
  (6, 'step', 'value', n.place::text, n.started, true),
  (7, 'role', 'value', n.role, n.started, true),
  (8, 'type', 'value', n.role, n.started, n.typed),
  (9, 'agent', 'value', 'omp', n.started, true),
  (10, 'session', 'value', n.session_id, n.started, true),
  (11, 'model', 'value', 'anthropic/claude-opus-4-5', n.started, true),
  (12, 'started_at', 'value', to_char(n.started at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), n.started, true),
  (13, 'start_commit', 'value', n.start_sha, n.started, n.start_commit),
  (14, 'part_of', 'issue', n.key, n.started, true),
  (15, 'set_model', 'value', 'anthropic/claude-opus-4-5', n.ended, not n.running),
  (16, 'answers', 'value', '[{"model":"anthropic/claude-opus-4-5","calls":12}]', n.ended, not n.running),
  (17, 'result', 'value', case when n.failed then 'failed' else 'passed' end, n.ended, not n.running),
  (18, 'ended_at', 'value', to_char(n.ended at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), n.ended, not n.running),
  (19, 'returned_to', 'value', '2', n.ended, n.failed),
  (20, 'report', 'value', n.report, n.ended, not n.running),
  (21, 'end_commit', 'value', n.end_sha, n.ended, n.end_commit),
  (22, 'reports', 'handoff', n.report, n.ended, not n.running)
) t(ordinal, kind, to_kind, to_id, at, stated)
where t.stated
order by n.rank, n.ordinal, t.ordinal;
-- The observations, as the seed's Legion history writes an issue's (cmd/dispatch-seed's
-- legionObservationRows): spread evenly over the issue's life, 94% its roles' claim states, each
-- role's in turn, and the rest its tree first, then its phase, its slot, its phase again and its
-- wait in turn, no value one after the same; every 41st row lands before the one ahead of it, as a
-- daemon whose clock leads Dispatch's writes it. The insert takes the observations' lock first, as
-- every writer of the table does (legion.ObservationsLockKey).
do $$ begin perform pg_advisory_xact_lock(6901, 0); end $$;
insert into legion_observations (project, issue_key, field, value, observed_at)
select b.project_key, b.key, o.field, o.value, b.at
from (
  select i.project_key, i.key, i.rank, i.root, i.closed_at, j.j, s.observations as n, k.others, k.claims,
    (j.j * k.others + s.observations - 1) / s.observations as before,
    ((j.j + 1) * k.others + s.observations - 1) / s.observations as through,
    case when j.j % 41 = 40 then j.j - 1 when j.j % 41 = 39 and j.j + 1 < s.observations then j.j + 1 else j.j end as ord,
    i.created_at + ((extract(epoch from i.life_end - i.created_at) * 1000000)::numeric * (j.j + 1)
      / (s.observations + 1))::bigint * interval '1 microsecond' as at
  from stage_issues i join stage_shape s using (rank)
  cross join lateral (select s.observations - s.observations * 94 / 100 as others, s.observations * 94 / 100 as claims) k
  cross join lateral generate_series(0, s.observations - 1) j(j)
) b
cross join lateral (
  select case
      when b.through = b.before then 'claim.' || (array['architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger'])[c.role + 1]
      when b.before = 0 then 'tree'
      when (b.before - 1) % 2 = 0 then 'phase'
      when (b.before - 1) % 4 = 1 then 'slot'
      else 'waiting_on'
    end as field,
    case
      when b.through = b.before then to_jsonb(case
        when c.total > 1 and c.at = c.total - 1 then 'retired'
        when c.at < 4 then (array['launching', 'shim_connected', 'registered', 'ready'])[c.at + 1]
        when (c.at - 4) % 2 = 0 then 'working'
        else 'suspended' end)
      when b.before = 0 then to_jsonb(b.root)
      when (b.before - 1) % 2 = 0 then to_jsonb(case
        when b.closed_at is not null and (b.before - 1) / 2 = b.others / 2 - 1 then 'done'
        else (array['admitted', 'planning', 'implementing', 'testing', 'reviewing', 'awaiting_person', 'implementing',
          'testing', 'reviewing', 'accepting', 'merging'])[(b.before - 1) / 2 % 11 + 1] end)
      when (b.before - 1) % 4 = 1 then case when (b.before - 2) / 4 % 2 = 0 then to_jsonb(b.rank % 6) else 'null'::jsonb end
      when (b.before - 4) / 4 % 2 = 0 then jsonb_build_object('kind', 'ask',
        'ask', md5('short-transactions legion wait ' || b.key || ' ' || b.j)::uuid::text,
        'since', to_char(b.at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'))
      else 'null'::jsonb
    end as value
  from (select claimed.role, (b.j - b.before) - (claimed.role * b.claims + 5) / 6 as at,
          ((claimed.role + 1) * b.claims + 5) / 6 - (claimed.role * b.claims + 5) / 6 as total
        from (select case when b.claims = 0 then 0 else (b.j - b.before) * 6 / b.claims end as role) claimed) c
) o
order by b.rank, b.ord;
-- Each project's own observations under the empty issue key: its settings once, at its first
-- issue's creation, and its share of the admission blocks spread from then to the newest event, each
-- in the members the intake records, every two in a row apart.
create temporary table stage_projects as
select project_key, count(*) as issues, min(created_at) as first_at,
  coalesce(array_agg(key order by md5(key), key) filter (where closed_at is null), '{}') as open_keys,
  coalesce(array_agg(key order by md5(key), key) filter (where closed_at is null and root = key), '{}') as roots
from stage_issues group by project_key;
create temporary table stage_project_rows as
with shares as (
  select project_key, greatest(2, (f.admission_blocks * issues) / (select sum(issues) from stage_projects))::bigint as rows
  from stage_projects cross join stage_figures f
)
select s.project_key, s.rows + case when s.project_key = (select project_key from stage_projects order by issues desc, project_key limit 1)
  then (select admission_blocks from stage_figures) - (select sum(rows) from shares) else 0 end as rows
from shares s;
do $$
begin
  if exists (select 1 from stage_project_rows where rows < 2) then
    raise exception 'the admission blocks give a project fewer than its settings and one block';
  end if;
end $$;
insert into legion_observations (project, issue_key, field, value, observed_at)
select p.project_key, '', 'settings', '{"admission_cap": 6}', p.first_at
from stage_projects p order by p.project_key;
insert into legion_observations (project, issue_key, field, value, observed_at)
select p.project_key, '', 'admission', jsonb_build_object('cap', 6, 'p0Holders', k.k % 2,
    'active', (select coalesce(jsonb_agg(p.open_keys[(k.k + x) % cardinality(p.open_keys) + 1] order by x), '[]')
      from generate_series(0, least(2, cardinality(p.open_keys) - 1)) x),
    'waiting', (select coalesce(jsonb_agg(p.open_keys[(k.k - k.k / 3 + x) % cardinality(p.open_keys) + 1] order by x), '[]')
      from generate_series(0, least(4, cardinality(p.open_keys) - 1)) x),
    'trees', to_jsonb(p.roots[1:20])),
  p.first_at + (:'newest'::timestamptz - p.first_at) * (k.k::float8 / r.rows)
from stage_projects p join stage_project_rows r using (project_key)
cross join lateral generate_series(1, r.rows - 1) k(k)
order by p.project_key, k.k;
insert into legion_reads (project, read_at, ok, error, bytes, kind, reason, recorded_at)
select project_key, :'newest'::timestamptz, true, null, 0, 'read', null, :'newest'::timestamptz
from stage_projects order by project_key;
-- Every issue carries a Legion session's event, holds its shape's counts, and an issue reaches each
-- of the two largest figures, or nothing stands.
do $$
declare
  f stage_figures%rowtype;
  missing bigint;
  wrong bigint;
  most bigint;
begin
  select * into f from stage_figures;
  select count(*) into missing from stage_issues i where not exists (
    select 1 from issue_sessions s join session_titles t on t.session_id = s.session_id
    where s.issue_key = i.key and t.title like 'Legion % · ' || i.key);
  if missing > 0 then
    raise exception '% issues carry no Legion session''s event', missing;
  end if;
  with nodes as (select from_kind, from_id, to_id as key from workflow_tuples where kind = 'part_of' and to_kind = 'issue'),
  held as (select n.key, count(*) as tuples from workflow_tuples t join nodes n using (from_kind, from_id) group by n.key)
  select count(*) filter (where coalesce(h.tuples, 0) <> s.tuples), max(h.tuples) into wrong, most
  from stage_issues i join stage_shape s using (rank) left join held h on h.key = i.key;
  if wrong > 0 then
    raise exception '% issues hold other workflow tuples than their shape gives', wrong;
  end if;
  if coalesce(most, 0) < f.tuples_max then
    raise exception 'no issue reaches % workflow tuples: the most is %', f.tuples_max, most;
  end if;
  with held as (select issue_key as key, count(*) as observations from legion_observations where issue_key <> '' group by 1)
  select count(*) filter (where coalesce(h.observations, 0) <> s.observations), max(h.observations) into wrong, most
  from stage_issues i join stage_shape s using (rank) left join held h on h.key = i.key;
  if wrong > 0 then
    raise exception '% issues hold other observations than their shape gives', wrong;
  end if;
  if coalesce(most, 0) < f.observations_max then
    raise exception 'no issue reaches % observations: the most is %', f.observations_max, most;
  end if;
  if (select count(*) from legion_observations where issue_key = '') <> f.admission_blocks then
    raise exception 'the projects hold % observations under the empty key, not %',
      (select count(*) from legion_observations where issue_key = ''), f.admission_blocks;
  end if;
end $$;
commit;
\echo == the staged inputs: rows by table
select (select count(*) from session_titles where title like 'Legion %') as legion_sessions,
  (select count(*) from issue_sessions) as issue_sessions, (select count(*) from events) as events,
  (select count(*) from workflow_nodes where kind = 'plan') as plan_nodes,
  (select count(*) from workflow_nodes where kind = 'step') as step_nodes,
  (select count(*) from workflow_tuples) as workflow_tuples,
  (select count(*) from legion_observations) as observations,
  (select count(*) from legion_current) as legion_current, (select count(*) from legion_reads) as legion_reads;
vacuum (analyze) events;
vacuum (analyze) issues;
vacuum (analyze) issue_sessions;
vacuum (analyze) session_titles;
vacuum (analyze) workflow_nodes;
vacuum (analyze) workflow_tuples;
vacuum (analyze) legion_observations;
vacuum (analyze) legion_current;
vacuum (analyze) legion_reads;
-- PostgreSQL refuses to disallow connections to the database the session is connected to.
\connect :"admin_db"
alter database :"db" with allow_connections false;
SQL
    st_die "could not stage the Legion facts' inputs in $target"
}

# st_staged_facts_written SCOPE: the head's consumer, serving the copy st_conninfo names, has
# recorded every project with an observation as read whole by this build, and every issue has its
# row (SCOPE all), or every issue with an observation (SCOPE observed, the preflight's).
st_staged_facts_written() {
  [[ "$(st_psql "$st_conninfo" -tA -v commit="$commit" -v scope="$1" <<'SQL'
select not exists (select 1 from issues i
    where (:'scope' = 'all' or exists (select 1 from legion_observations o where o.issue_key = i.key))
      and not exists (select 1 from issue_facts f where f.issue_key = i.key))
  and not exists (select 1 from projects p
    where exists (select 1 from legion_observations o where o.project = p.key)
      and not exists (select 1 from issue_facts_computed c where c.project_key = p.key and c.computed_build = :'commit'))
SQL
  )" == t ]]
}

# st_head_facts COPY SCOPE PREFIX: the head's server (--server-binary, stamped with
# --server-commit) serves the database COPY, migrating it, until st_staged_facts_written SCOPE
# holds; it prints the times and the consumer's first pass lines, and stops. Its log is
# logs/PREFIX-server.log and its pass lines logs/PREFIX-passes.log.
st_head_facts() {
  local copy=$1 scope=$2 prefix=$3 started listening finished
  st_start_stub "$loadgen" "$stub_port"
  run_database_url_env st_conninfo "$st_app_env" "$copy" "the head's server computes the Legion facts there" ||
    st_refuse "$st_conninfo"
  st_server_inputs "$commit" "$binary" "$stub_port" "$listen_limit"
  st_log_names["baseline-server"]="$prefix-server.log"
  started="$(st_now_us)"
  baseline_start
  listening="$(st_now_us)"
  st_check_commit "$commit"
  st_wait_for "$facts_limit" "the head's Legion facts consumer's rows ($scope issues) in $copy" st_staged_facts_written "$scope"
  finished="$(st_now_us)"
  st_log "the consumer's rows stand in $copy: the server listened $(((listening - started) / 1000000)) s after its start, and every row stood $(((finished - listening) / 1000000)) s after it listened (read every 10 s); its passes:"
  grep -F 'Legion facts pass' "$baseline_log" >"$st_out/logs/$prefix-passes.log" ||
    st_die "the server's log holds no Legion facts pass line"
  awk 'NR <= 20' "$st_out/logs/$prefix-passes.log"
  st_log "$(wc -l <"$st_out/logs/$prefix-passes.log") pass lines in all (logs/$prefix-passes.log)"
  baseline_stop_server
  st_copy_server_logs || st_die "could not keep the head's server's log"
  baseline_stop
  st_log_names=()
  st_stop_pid "$st_stub_pid"
  st_stub_pid=""
}

# st_stage_legion_rows TARGET TARGET_ADMIN SCOPE PREFIX: st_stage_legion_facts' last part, whose
# locals it reads: the head's consumer computes the rows of SCOPE (st_staged_facts_written) on a
# copy of the database TARGET (TARGET_ADMIN, the administrative DSN's connection to it), its logs
# named by PREFIX (st_head_facts); the rows it wrote come into TARGET as it stored them, and the
# stage prints what TARGET holds and dies unless every issue SCOPE names has its facts row there.
st_stage_legion_rows() {
  local target=$1 target_admin=$2 scope=$3 prefix=$4 copy="${1}_legion_facts" copy_admin table columns theirs copies=()
  st_log "the head's server serves a copy of $target, $copy, until its Legion facts consumer has written every row ($scope issues; logs/$prefix-server.log)"
  st_create_database "$copy" "$target"
  run_database_url_env copy_admin "$st_admin_env" "$copy" "this recipe copies the fixture there for the head's consumer" ||
    st_refuse "$copy_admin"
  # Only a superuser creates either, and the head's migrations take both as given (the drive's own
  # copies get them the same way).
  st_psql "$copy_admin" -c 'create extension if not exists pg_textsearch' -c 'create extension if not exists pg_prewarm' ||
    st_die "could not create pg_textsearch and pg_prewarm in $copy"
  st_head_facts "$copy" "$scope" "$prefix"
  st_psql "$copy_admin" -c 'select project_key, computed_at, computed_rows, computed_build from issue_facts_computed order by 1' ||
    st_die "could not read the consumer's whole-read records"
  st_admin_psql -c "alter database \"$target\" with allow_connections true" ||
    st_die "could not open $target"
  # The rows come into the fixture as the consumer stored them, column for column, with no trigger
  # run: production's change log has drained the changes they logged, as the staged inputs' have.
  for table in issue_facts issue_facts_computed issue_filings; do
    columns="$(st_psql "$copy_admin" -tA -v table="$table" <<<"select string_agg(quote_ident(column_name), ',' order by ordinal_position) from information_schema.columns where table_schema = 'public' and table_name = :'table' and is_generated = 'NEVER'")" ||
      st_die "could not read the columns of $table in $copy"
    theirs="$(st_psql "$target_admin" -tA -v table="$table" <<<"select string_agg(quote_ident(column_name), ',' order by ordinal_position) from information_schema.columns where table_schema = 'public' and table_name = :'table' and is_generated = 'NEVER'")" ||
      st_die "could not read the columns of $table in $target"
    [[ "$columns" == "$theirs" ]] ||
      st_die "$table's columns in the migrated copy ($columns) are not those of $target ($theirs): its rows cannot come across as stored"
    st_psql "$copy_admin" -c "\\copy (select $columns from $table) to '$st_work/$table.csv' with (format csv)" ||
      st_die "could not read $table out of $copy"
    copies+=(-c "\\copy $table ($columns) from '$st_work/$table.csv' with (format csv)")
  done
  st_psql "$target_admin" -1 -c 'set local session_replication_role = replica' "${copies[@]}" ||
    st_die "could not copy the consumer's rows into $target"
  st_admin_psql -v db="$target" -v scope="$scope" <<'SQL' ||
select current_database() as admin_db \gset
\connect :"db"
vacuum (analyze) issue_facts;
vacuum (analyze) issue_facts_computed;
vacuum (analyze) issue_filings;
\echo == the staged Legion facts per project: Legion issues, facts rows, workflow tuples per issue that holds any, observations per issue
with nodes as (select from_kind, from_id, to_id as key from workflow_tuples where kind = 'part_of' and to_kind = 'issue'),
tuples as (select n.key, count(*) as n from workflow_tuples t join nodes n using (from_kind, from_id) group by n.key),
observed as (select issue_key as key, count(*) as n from legion_observations where issue_key <> '' group by 1),
legion as (select distinct s.issue_key as key from issue_sessions s join session_titles t on t.session_id = s.session_id
  where t.title like 'Legion % · ' || s.issue_key),
per as (select i.project_key as project, (l.key is not null) as legion, (f.issue_key is not null) as facts,
    coalesce(t.n, 0) as tuples, coalesce(o.n, 0) as observations
  from issues i left join legion l on l.key = i.key left join issue_facts f on f.issue_key = i.key
  left join tuples t on t.key = i.key left join observed o on o.key = i.key)
select coalesce(project, 'total') as project, count(*) as issues, count(*) filter (where legion) as legion_issues,
  count(*) filter (where facts) as facts_rows, sum(tuples) as workflow_tuples,
  count(*) filter (where tuples > 0) as holding_tuples, round(avg(tuples) filter (where tuples > 0), 1) as tuples_mean,
  percentile_disc(0.5) within group (order by tuples) filter (where tuples > 0) as tuples_p50,
  percentile_disc(0.99) within group (order by tuples) filter (where tuples > 0) as tuples_p99,
  max(tuples) as tuples_max, sum(observations) as observations,
  round(avg(observations), 1) as observations_mean,
  percentile_disc(0.5) within group (order by observations) as observations_p50,
  percentile_disc(0.99) within group (order by observations) as observations_p99,
  max(observations) as observations_max
from per group by rollup (project) order by project nulls last;
\echo == the projects' own observations (the admission key '')
select coalesce(project, 'total') as project, count(*) filter (where field = 'admission') as admission_blocks,
  count(*) filter (where field = 'settings') as settings
from legion_observations where issue_key = '' group by rollup (project) order by project nulls last;
\echo == the largest issues
with nodes as (select from_kind, from_id, to_id as key from workflow_tuples where kind = 'part_of' and to_kind = 'issue'),
tuples as (select n.key, count(*) as n, count(distinct n.from_id) as nodes from workflow_tuples t join nodes n using (from_kind, from_id) group by n.key),
observed as (select issue_key as key, count(*) as n from legion_observations where issue_key <> '' group by 1)
select 'most workflow tuples' as largest, t.key, t.n as workflow_tuples, t.nodes, o.n as observations
from tuples t left join observed o using (key) where t.n = (select max(n) from tuples)
union all
select 'most observations', o.key, t.n, t.nodes, o.n
from observed o left join tuples t using (key) where o.n = (select max(n) from observed);
\echo == rows by table
select (select count(*) from issue_facts) as issue_facts, (select count(*) from issue_facts_computed) as issue_facts_computed,
  (select count(*) from issue_filings) as issue_filings, (select count(*) from workflow_nodes) as workflow_nodes,
  (select count(*) from workflow_tuples) as workflow_tuples, (select count(*) from legion_observations) as legion_observations,
  (select count(*) from legion_current) as legion_current, (select count(*) from legion_reads) as legion_reads,
  (select count(*) from legion_event_parts) as legion_event_parts, (select count(*) from issue_sessions) as issue_sessions,
  (select count(*) from session_titles where title like 'Legion %') as legion_session_titles,
  (select count(*) from events) as events, (select count(*) from artifacts) as artifacts,
  (select count(*) from artifact_versions) as artifact_versions;
-- A DO block reads no psql variable, so the scope reaches it as a setting of this session.
select set_config('short_transactions.scope', :'scope', false);
do $$
begin
  if exists (select 1 from issues i
      where (current_setting('short_transactions.scope') = 'all'
          or exists (select 1 from legion_observations o where o.issue_key = i.key))
        and not exists (select 1 from issue_facts f where f.issue_key = i.key)) then
    raise exception 'an issue has no facts row in %', current_database();
  end if;
end $$;
-- PostgreSQL refuses to disallow connections to the database the session is connected to.
\connect :"admin_db"
alter database :"db" with allow_connections false;
SQL
    st_die "could not bring the consumer's rows into $target"
  st_drop_database "$copy" || st_die "could not drop $copy"
}

# --- drive -----------------------------------------------------------------------------------------

# st_meaning_catalog_wrapper TEST_BINARY SCRIPT LIST_LOG: where TEST_BINARY, the api package's
# test binary built from the tested checkout (go test -c ./internal/dispatch/api), lists
# st_meaning_catalog_test_name, writes SCRIPT, the recipe's own meaning catalog generator, and
# returns 0; where it lists none, a tree without the generator (such as 605c67fb), writes nothing
# and returns 1. The list (-test.list, which runs TestMain and no test, and makes no database) goes
# to LIST_LOG; a binary that cannot list its tests stops the drive. SCRIPT holds no credential: it
# maps the variables the recipe gives every generator (st_meaning_catalog_generation) to the ones
# the test reads, the run's database through its administrative DSN, the run's server through its
# own administrative DSN for the database storetest makes its callers' runs on, and runs that one
# test, whose status and output are the generator's.
st_meaning_catalog_wrapper() {
  local binary=$1 script=$2 list_log=$3 listed
  listed="$("$binary" -test.list "^${st_meaning_catalog_test_name}\$" 2>"$list_log")" ||
    st_die "$binary could not list its tests ($list_log)"
  printf '%s\n' "$listed" >>"$list_log" || st_die "could not write $list_log"
  grep -qxF "$st_meaning_catalog_test_name" <<<"$listed" || return 1
  {
    cat <<'WRAPPER'
#!/usr/bin/env bash
# The transaction recipe's meaning catalog generator (short-transactions.sh --meaning-catalog-test):
# the api package's catalog test, built from the tested checkout, run under the variables the
# recipe gives a generator. storetest reads DISPATCH_TEST_DATABASE_URL_FROM before
# DISPATCH_TEST_DATABASE_URL, so it is unset here.
set -euo pipefail
unset DISPATCH_TEST_DATABASE_URL_FROM
export DISPATCH_TEST_DATABASE_URL="$ST_MEANING_CATALOG_ADMIN_SERVER"
export DISPATCH_MEANING_CATALOG_DATABASE_URL="$ST_MEANING_CATALOG_ADMIN_DATABASE"
export DISPATCH_MEANING_CATALOG_OUT="$ST_MEANING_CATALOG_OUT"
export DISPATCH_MEANING_CATALOG_COMMIT="$ST_MEANING_CATALOG_COMMIT"
export DISPATCH_MEANING_CATALOG_BINARY_SHA256="$ST_MEANING_CATALOG_BINARY_SHA256"
WRAPPER
    printf 'export DISPATCH_MEANING_CATALOG_GENERATOR="packages/envoy/internal/dispatch/api %s at %s"\n' \
      "^${st_meaning_catalog_test_name}\\\$" "\$ST_MEANING_CATALOG_COMMIT"
    printf 'exec %q -test.run %q -test.v -test.timeout=20m\n' "$binary" "^${st_meaning_catalog_test_name}\$"
  } >"$script" || st_die "could not write $script"
  chmod 700 "$script" || st_die "could not make $script executable"
}

# st_meaning_catalog_generation COMMAND TEST_BINARY TEST_SHA256 ADMIN_SERVER ADMIN APP COMMIT
# SERVER_SHA256: the meaning catalog generation hook, after the first boot's stop and before the
# measured boot. COMMAND is the generator, the caller's (--meaning-catalog-command) or the recipe's
# own (st_meaning_catalog_wrapper, of TEST_BINARY, whose sha256 is TEST_SHA256); none means no
# generated catalog. It runs with the run's application and administrative DSNs
# (ST_MEANING_CATALOG_DATABASE, ST_MEANING_CATALOG_ADMIN_DATABASE), the server's administrative DSN
# (ST_MEANING_CATALOG_ADMIN_SERVER), the tested commit and the tested server binary's sha256
# (ST_MEANING_CATALOG_COMMIT, ST_MEANING_CATALOG_BINARY_SHA256) and the catalog's path
# (ST_MEANING_CATALOG_OUT), its output in logs/meaning-catalog.log. The generator reads the run's
# database, so it can warm shared_buffers and the page cache the cold phase and the measured
# window start from: meaning-catalog-generation.json records, ran or not, whether it ran (with the
# reason where a test binary lists no generator) and, where it ran, the command and its sha256, its
# status and times, the sha256 of the catalog it left (the one file analyze reads) and the
# run database's block hits and reads just before and after it (st_database_blocks, with the
# cluster's sums and WAL position beside them, observation only); and TEST_BINARY and TEST_SHA256
# where given. The analysis holds a head that ran one its base did not to the base's read-share floor
# (short-transactions.ts, generationFloorReason), and a catalog only from a generation that ran and
# exited 0 can exclude anything.
st_meaning_catalog_generation() {
  local command=$1 test_binary=$2 test_sha256=$3 admin_server=$4 admin=$5 app=$6 commit=$7
  local server_sha256=$8 status=0 generation=("ran:b=false") tested=()
  [[ -z "$test_binary" ]] || tested=("test_binary:s=$test_binary" "test_binary_sha256:s=$test_sha256")
  if [[ -z "$command" && -n "$test_binary" ]]; then
    generation+=("reason:s=the test binary lists no $st_meaning_catalog_test_name: the tested tree holds no meaning catalog generator")
  elif [[ -n "$command" ]]; then
    local started ended command_sha256 catalog_sha256=""
    command_sha256="$(st_sha256 "$command")" || st_die "could not hash the meaning catalog command"
    st_database_blocks "$admin" "$st_work/meaning-catalog-blocks-before.json"
    started="$(st_now_us)"
    ST_MEANING_CATALOG_DATABASE="$app" ST_MEANING_CATALOG_ADMIN_DATABASE="$admin" \
      ST_MEANING_CATALOG_ADMIN_SERVER="$admin_server" \
      ST_MEANING_CATALOG_COMMIT="$commit" ST_MEANING_CATALOG_BINARY_SHA256="$server_sha256" \
      ST_MEANING_CATALOG_OUT="$st_out/meaning-catalog.json" \
      "$command" >"$st_out/logs/meaning-catalog.log" 2>&1 || status=$?
    ended="$(st_now_us)"
    st_database_blocks "$admin" "$st_work/meaning-catalog-blocks-after.json"
    if [[ -f "$st_out/meaning-catalog.json" ]]; then
      catalog_sha256="$(st_sha256 "$st_out/meaning-catalog.json")" || st_die "could not hash the meaning catalog"
    fi
    generation=(
      "ran:b=true"
      "command:s=$command" "command_sha256:s=$command_sha256"
      "status:n=$status"
      "started_us:n=$started" "ended_us:n=$ended"
      "catalog_sha256:s=$catalog_sha256"
      "blocks_before:json=$st_work/meaning-catalog-blocks-before.json"
      "blocks_after:json=$st_work/meaning-catalog-blocks-after.json"
    )
    st_log "meaning catalog generator exited $status (logs/meaning-catalog.log)"
  fi
  bun "$st_ts" manifest --out "$st_out/meaning-catalog-generation.json" -- "${generation[@]}" "${tested[@]}" ||
    st_die "could not record meaning-catalog generation"
}

st_drive() {
  local admin_env="" app_env="" fixture_dir="" database="" commit="" binary="" loadgen="" out=""
  local rates="" concurrency="" cold="" duration="" interval="" match="" r3="" expect=none fixes=""
  local production_io="" match_manifest=""
  local meaning_catalog_command="" meaning_catalog_test="" meaning_catalog_test_sha256=""
  local server_binary_sha256=""
  local listen_limit=3600 fill_limit=3600 lock_wait_limit=14400 keep="" natsd="" listener="" oidc_issuer="" buckets=""
  local lock_waits=drives lock_wait_limit_given="" site_times="" diagnostic="" witness_sites="" meaning_only=""
  local min_ms_per_block=0.687 min_blocks=1000 main_binary="" main_commit="" server_repo=""
  local stub_loadgen="" stub_loadgen_commit="" top_issue_args=()
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --admin-dsn-env) admin_env=${2:-}; st_value "$1" "$admin_env"; shift 2 ;;
      --app-dsn-env) app_env=${2:-}; st_value "$1" "$app_env"; shift 2 ;;
      --fixture-dir) fixture_dir=${2:-}; st_value "$1" "$fixture_dir"; shift 2 ;;
      --database) database=${2:-}; st_value "$1" "$database"; shift 2 ;;
      --server-commit) commit=${2:-}; st_value "$1" "$commit"; shift 2 ;;
      --server-binary) binary=${2:-}; st_value "$1" "$binary"; shift 2 ;;
      --loadgen-binary) loadgen=${2:-}; st_value "$1" "$loadgen"; shift 2 ;;
      --natsd-binary) natsd=${2:-}; st_value "$1" "$natsd"; shift 2 ;;
      --listener-binary) listener=${2:-}; st_value "$1" "$listener"; shift 2 ;;
      --oidc-issuer-binary) oidc_issuer=${2:-}; st_value "$1" "$oidc_issuer"; shift 2 ;;
      --fixture-buckets-binary) buckets=${2:-}; st_value "$1" "$buckets"; shift 2 ;;
      --out) out=${2:-}; st_value "$1" "$out"; shift 2 ;;
      --historical-fixes) fixes=${2:-}; st_value "$1" "$fixes"; shift 2 ;;
      --production-io) production_io=${2:-}; st_value "$1" "$production_io"; shift 2 ;;
      --server-repo) server_repo=${2:-}; st_value "$1" "$server_repo"; shift 2 ;;
      --meaning-catalog-command) meaning_catalog_command=${2:-}; st_value "$1" "$meaning_catalog_command"; shift 2 ;;
      --meaning-catalog-test) meaning_catalog_test=${2:-}; st_value "$1" "$meaning_catalog_test"; shift 2 ;;
      --rate) rates=${2:-}; st_value "$1" "$rates"; shift 2 ;;
      --concurrency) concurrency=${2:-}; st_value "$1" "$concurrency"; shift 2 ;;
      --cold-s) cold=${2:-}; st_value "$1" "$cold"; shift 2 ;;
      --duration-s) duration=${2:-}; st_value "$1" "$duration"; shift 2 ;;
      --sample-interval-ms) interval=${2:-}; st_value "$1" "$interval"; shift 2 ;;
      --match-run) match=${2:-}; st_value "$1" "$match"; shift 2 ;;
      --match-manifest) match_manifest=${2:-}; st_value "$1" "$match_manifest"; shift 2 ;;
      --r3-reader) r3=${2:-}; st_value "$1" "$r3"; shift 2 ;;
      --expect) expect=${2:-}; st_value "$1" "$expect"; shift 2 ;;
      --listen-limit) listen_limit=${2:-}; st_value "$1" "$listen_limit"; shift 2 ;;
      --fill-limit) fill_limit=${2:-}; st_value "$1" "$fill_limit"; shift 2 ;;
      --lock-wait-limit) lock_wait_limit=${2:-}; st_value "$1" "$lock_wait_limit"; lock_wait_limit_given=1; shift 2 ;;
      --lock-waits) lock_waits=${2:-}; st_value "$1" "$lock_waits"; shift 2 ;;
      --site-times) site_times=${2:-}; st_value "$1" "$site_times"; shift 2 ;;
      --diagnostic) diagnostic=1; shift ;;
      --meaning-only) meaning_only=1; shift ;;
      --witness-sites) witness_sites=${2:-}; st_value "$1" "$witness_sites"; shift 2 ;;
      --min-ms-per-block) min_ms_per_block=${2:-}; st_value "$1" "$min_ms_per_block"; shift 2 ;;
      --min-blocks) min_blocks=${2:-}; st_value "$1" "$min_blocks"; shift 2 ;;
      --main-server-binary) main_binary=${2:-}; st_value "$1" "$main_binary"; shift 2 ;;
      --main-server-commit) main_commit=${2:-}; st_value "$1" "$main_commit"; shift 2 ;;
      --stub-loadgen-binary) stub_loadgen=${2:-}; st_value "$1" "$stub_loadgen"; shift 2 ;;
      --stub-loadgen-commit) stub_loadgen_commit=${2:-}; st_value "$1" "$stub_loadgen_commit"; shift 2 ;;
      --top-issue-per-hour) st_value "$1" "${2:-}"; top_issue_args+=(--per-hour "$2"); shift 2 ;;
      --top-issue-shares) st_value "$1" "${2:-}"; top_issue_args+=(--shares "$2"); shift 2 ;;
      --keep-database) keep=1; shift ;;
      *) st_refuse "drive does not take $1" ;;
    esac
  done
  [[ -n "$admin_env" && -n "$app_env" && -n "$fixture_dir" && -n "$database" && -n "$commit" && -n "$loadgen" && -n "$out" ]] ||
    st_refuse "drive needs --admin-dsn-env, --app-dsn-env, --fixture-dir, --database, --server-commit, --loadgen-binary and --out"
  # A drive runs its lock-wait phase after the load span (--lock-waits drives, the default), with a
  # NATS server, an Envoy listener and an identity issuer, or none (--lock-waits none), as a base
  # may: its measured window then ends with the load span. A cold case runs no lock-wait phase and
  # needs R3's reader, since its window is judged on R3's coverage.
  [[ "$lock_waits" == drives || "$lock_waits" == none ]] || st_refuse "--lock-waits must be drives or none"
  # A meaning-only diagnostic, the smoke stage of the meaning cases, runs no window: after the first
  # boot it boots the server again, runs its load cases under the recipe's load, its three lock-wait
  # sites and the meaning cases and their writer drives against it, and stops (st_meaning_only).
  # --site-times gives its sites' budget their measured times.
  if [[ -n "$meaning_only" ]]; then
    [[ -z "$st_case" && -n "$diagnostic" ]] || st_refuse "--meaning-only belongs to drive, with --diagnostic"
    [[ "$lock_waits" == none && -z "$witness_sites$main_binary$main_commit" ]] ||
      st_refuse "--meaning-only runs no window, lock-wait phase or comment-list timing: give it --lock-waits none and no --witness-sites or --main-server-binary"
  fi
  if [[ -n "$st_case" ]]; then
    [[ -n "$r3" ]] || st_refuse "cold-case needs --r3-reader"
    lock_waits=none
  elif [[ "$lock_waits" == drives ]]; then
    [[ -n "$natsd" && -n "$listener" && -n "$oidc_issuer" && -n "$buckets" ]] ||
      st_refuse "drive needs --natsd-binary, --listener-binary, --oidc-issuer-binary and --fixture-buckets-binary"
  else
    [[ -z "$natsd" && -z "$listener" && -z "$oidc_issuer" && -z "$buckets" && -z "$lock_wait_limit_given" ]] ||
      st_refuse "--lock-waits none runs no lock-wait phase and takes no --natsd-binary, --listener-binary, --oidc-issuer-binary, --fixture-buckets-binary or --lock-wait-limit"
  fi
  # A diagnostic drive counts for no check: it times the sites it names, each alone, under the load.
  [[ -z "$witness_sites" || -n "$diagnostic" ]] || st_refuse "--witness-sites needs --diagnostic"
  # A diagnostic times the warm comment-list read at main's server too, after its window, from a
  # build of main's commit (st_comment_list_speed).
  if [[ -n "$main_binary$main_commit" ]]; then
    [[ -n "$diagnostic" ]] || st_refuse "--main-server-binary and --main-server-commit need --diagnostic"
    [[ -n "$main_binary" && -n "$main_commit" ]] ||
      st_refuse "--main-server-binary and --main-server-commit go together"
  fi
  # A diagnostic's stub embedder serves the throttle control its writer drives arm, which a sealed
  # fixture's loadgen predates: it runs a loadgen built from the tested tree, whose binary and
  # commit run.json records, while the fixture's own loadgen stays the one the fixture is checked
  # against.
  if [[ -n "$diagnostic" ]]; then
    [[ -n "$stub_loadgen" && -n "$stub_loadgen_commit" ]] ||
      st_refuse "--diagnostic needs --stub-loadgen-binary and --stub-loadgen-commit: its stub's throttle control is newer than a sealed fixture's loadgen"
  else
    [[ -z "$stub_loadgen$stub_loadgen_commit" ]] ||
      st_refuse "--stub-loadgen-binary and --stub-loadgen-commit need --diagnostic"
  fi
  # A run is compared with a run (--match-run) or, where none stands for one, with an expected
  # environment (--match-manifest, short-transactions.ts expected-environment); never both.
  [[ -z "$match" || -z "$match_manifest" ]] || st_refuse "--match-run and --match-manifest each name what the run must match: give one"
  [[ -z "$match_manifest" || -f "$match_manifest" ]] || st_refuse "--match-manifest names no file"
  [[ -z "$site_times" || -f "$site_times" ]] || st_refuse "--site-times names no file"
  require_commands bun cmp curl diff grep openssl psql python3 sha256sum timeout
  st_database_name --database "$database"
  st_commit --server-commit "$commit"
  [[ -z "$binary" ]] || st_executable --server-binary "$binary"
  [[ -z "$meaning_catalog_command" ]] || st_executable --meaning-catalog-command "$meaning_catalog_command"
  [[ -z "$meaning_catalog_test" ]] || st_executable --meaning-catalog-test "$meaning_catalog_test"
  [[ -z "$meaning_catalog_command" || -z "$meaning_catalog_test" ]] ||
    st_refuse "--meaning-catalog-command and --meaning-catalog-test each name the generator: give one"
  st_executable --loadgen-binary "$loadgen"
  [[ -z "$natsd" ]] || st_executable --natsd-binary "$natsd"
  [[ -z "$listener" ]] || st_executable --listener-binary "$listener"
  [[ -z "$oidc_issuer" ]] || st_executable --oidc-issuer-binary "$oidc_issuer"
  [[ -z "$buckets" ]] || st_executable --fixture-buckets-binary "$buckets"
  [[ -z "$r3" ]] || st_executable --r3-reader "$r3"
  [[ -z "$main_binary" ]] || st_executable --main-server-binary "$main_binary"
  [[ -z "$main_commit" ]] || st_commit --main-server-commit "$main_commit"
  [[ -z "$stub_loadgen" ]] || st_executable --stub-loadgen-binary "$stub_loadgen"
  [[ -z "$stub_loadgen_commit" ]] || st_commit --stub-loadgen-commit "$stub_loadgen_commit"
  if [[ -z "$st_case" ]]; then
    [[ "$expect" == baseline || "$expect" == head || "$expect" == none ]] ||
      st_refuse "--expect must be baseline, head or none"
  else
    [[ "$expect" == head || "$expect" == control || "$expect" == none ]] ||
      st_refuse "cold-case's --expect must be head, control or none"
  fi
  BASELINE_LISTEN_LIMIT="$listen_limit" baseline_read_listen_limit
  st_positive --fill-limit "$fill_limit"
  # lock-waits takes --phase-limit-s from 1 to 86400 s; a value past it is refused here, before the
  # setup, the boots and the load that would run ahead of the phase's own refusal.
  st_positive --lock-wait-limit "$lock_wait_limit"
  ((lock_wait_limit <= 86400)) || st_refuse "--lock-wait-limit must be 1 to 86400"
  [[ -f "$fixture_dir/fixture.json" ]] || st_refuse "--fixture-dir holds no fixture.json"
  [[ -z "$match" || -f "$match/inputs.json" ]] || st_refuse "--match-run holds no inputs.json"
  [[ -z "$production_io" || -f "$production_io" ]] || st_refuse "--production-io names no file"
  [[ ! -e "$out" ]] || st_refuse "--out $out exists already: a run's record is written once"
  local fixture_json fixture fingerprint stub_port fixture_loadgen identity stats_database query_vectors_sha
  local fixture_keys
  fixture_json="$(cd "$fixture_dir" && pwd)/fixture.json"
  fixture_keys="$(bun "$st_ts" get --file "$fixture_json" --keys database,fingerprint,stub_port,loadgen_sha256,embedder_identity)" ||
    st_die "could not read $fixture_json"
  { read -r fixture; read -r fingerprint; read -r stub_port; read -r fixture_loadgen; read -r identity; } <<<"$fixture_keys"
  query_vectors_sha="$(bun "$st_ts" get --file "$fixture_json" --key query_vectors_sha256)" ||
    st_refuse "$fixture_json records no query_vectors_sha256: make the fixture again with this recipe"
  [[ "$database" != "$fixture" ]] || st_refuse "--database must name the run's own copy, not the fixture $fixture"
  st_fixture_files "$fixture_dir" "$loadgen"
  # A fixture stage-legion-facts staged names its top issues, which the measured window reads at
  # production's top issue's rate and routes (short-transactions.ts top-issue-drive); its figures
  # are judged here, before the copy.
  if [[ -f "$fixture_dir/top-issue.json" ]]; then
    local top_issue_line
    top_issue_line="$(bun "$st_ts" top-issue-drive --record "$fixture_dir/top-issue.json" "${top_issue_args[@]}" --describe yes)" ||
      exit $?
    st_log "$top_issue_line"
  elif [[ ${#top_issue_args[@]} -gt 0 ]]; then
    st_refuse "--top-issue-per-hour and --top-issue-shares read a fixture's top-issue.json, which $fixture_dir holds none of"
  fi
  stats_database="${database}_stats"
  [[ "${#stats_database}" -le 63 ]] || st_refuse "--database is too long to name its statistics database"

  st_guard_dsns "$admin_env" "$app_env"
  mkdir -p "$out/logs" "$out/load/cold" "$out/load/measured" || st_die "could not make $out"
  st_out="$(cd "$out" && pwd)"
  st_check_postgres drive
  # The meaning cases end each committed server transaction at its commit timestamp
  # (short-transactions.ts readCaseLog), so a diagnostic needs them recorded.
  if [[ -n "$diagnostic" ]]; then
    local commit_ts
    commit_ts="$(st_admin_psql -tAc 'show track_commit_timestamp')" ||
      st_die "could not read track_commit_timestamp"
    [[ "$commit_ts" == on ]] ||
      st_die "a diagnostic needs track_commit_timestamp on (postgres-start --commit-timestamps on); it is $commit_ts"
  fi
  st_postgres_setup_record
  st_resources "$st_out/resources.json"
  st_work="$(mktemp -d "${TMPDIR:-/tmp}/short-transactions.XXXXXXXX")"
  st_keep_databases="$keep"
  st_arm_cleanup
  # The recipe's own generator, decided before the first boot so the hook's window holds the
  # generator's run alone: the test binary is built beforehand from the tested checkout, and a
  # binary that lists no generator test (a tree without it) runs nothing and records ran false.
  if [[ -n "$meaning_catalog_test" ]]; then
    meaning_catalog_test_sha256="$(st_sha256 "$meaning_catalog_test")" ||
      st_die "could not hash the meaning catalog test binary"
    if st_meaning_catalog_wrapper "$meaning_catalog_test" "$st_out/meaning-catalog-generator" \
      "$st_out/logs/meaning-catalog-list.log"; then
      meaning_catalog_command="$st_out/meaning-catalog-generator"
    else
      st_log "$meaning_catalog_test lists no $st_meaning_catalog_test_name, so this run generates no meaning catalog"
    fi
  fi

  local comment
  comment="$(st_admin_psql -tA -v name="$fixture" <<<"select shobj_description(oid, 'pg_database') from pg_database where datname = :'name'")" ||
    st_die "could not read the fixture's comment"
  [[ "$comment" == "short-transactions fixture $fingerprint" ]] ||
    st_refuse "the database $fixture is not the fixture $fixture_json describes (its comment is '$comment')"
  # The stub reads the copy whose digest was checked, so the vectors it answers are the ones the
  # fixture's fingerprint covers.
  cp "$fixture_dir/query-vectors.json" "$st_work/query-vectors.json" || st_die "could not copy query-vectors.json"
  [[ "$(st_sha256 "$st_work/query-vectors.json")" == "$query_vectors_sha" ]] ||
    st_refuse "$fixture_dir/query-vectors.json is not the file fixture.json records (query_vectors_sha256)"

  local inputs_args=(--fixture-fingerprint "$fingerprint" --loadgen-sha256 "$fixture_loadgen"
    --stub-port "$stub_port" --query-vectors-sha256 "$query_vectors_sha" --recipe-sha256 "$(st_recipe_sha256)")
  [[ -z "$r3" ]] || inputs_args+=(--r3-reader-sha256 "$(st_sha256 "$r3")")
  [[ -z "$natsd" ]] || inputs_args+=(--natsd-sha256 "$(st_sha256 "$natsd")")
  [[ -z "$listener" ]] || inputs_args+=(--listener-sha256 "$(st_sha256 "$listener")")
  [[ -z "$oidc_issuer" ]] || inputs_args+=(--oidc-issuer-sha256 "$(st_sha256 "$oidc_issuer")")
  [[ -z "$rates" ]] || inputs_args+=(--rate "$rates")
  [[ -z "$concurrency" ]] || inputs_args+=(--concurrency "$concurrency")
  [[ -z "$cold" ]] || inputs_args+=(--cold-s "$cold")
  [[ -z "$duration" ]] || inputs_args+=(--duration-s "$duration")
  [[ -z "$interval" ]] || inputs_args+=(--sample-interval-ms "$interval")
  [[ -z "$site_times" ]] || inputs_args+=(--site-times "$site_times")
  inputs_args+=(--lock-waits "$lock_waits")
  if st_counted_base; then inputs_args+=(--role-timer-ms 0); else inputs_args+=(--role-timer-ms 5000); fi
  # A cold-case restart's cache preparation names its admission session, which a drive's and a
  # failover's do not run.
  [[ -z "$st_case" ]] || inputs_args+=(--case "$st_case")
  local inputs_status=0
  bun "$st_ts" inputs "${inputs_args[@]}" >"$st_out/inputs.json" || inputs_status=$?
  [[ "$inputs_status" -eq 0 ]] || exit "$inputs_status"
  if [[ -n "$match" ]]; then
    # The compared run's inputs but the lock-wait phase's (short-transactions.ts inputsDiffer): a
    # base whose window ends with the load span stands beside a head whose window goes on through
    # its drives, on the same fixture, cache preparation, cold phase, load span, rates and
    # concurrency.
    local differ
    differ="$(bun "$st_ts" match-inputs --inputs "$st_out/inputs.json" --compared "$match/inputs.json")" ||
      st_refuse "the inputs differ from --match-run's: $(printf '%s' "$differ" | tr '\n' ' ')"
    # A compared run runs on the same machine as the run it is compared with: the same CPU quota,
    # GOMAXPROCS, memory and CPU model, its node's online processors apart where both name that
    # model (short-transactions.ts resourcesDiffer); and on the same PostgreSQL settings
    # (shared_buffers and track_io_timing among them).
    local same
    for same in resources.json postgres-settings.json; do
      [[ -f "$match/$same" ]] || st_refuse "--match-run holds no $same"
    done
    differ="$(bun "$st_ts" match-resources --resources "$st_out/resources.json" --compared "$match/resources.json")" ||
      st_refuse "resources.json differs from --match-run's: $(printf '%s' "$differ" | tr '\n' ' ')"
    cmp -s "$st_out/postgres-settings.json" "$match/postgres-settings.json" ||
      st_refuse "postgres-settings.json differs from --match-run's: $(diff "$match/postgres-settings.json" "$st_out/postgres-settings.json" | tr '\n' ' ')"
  fi
  if [[ -n "$match_manifest" ]]; then
    # Where no compared run stands for one, the run is held, before its setup, to the expected
    # environment the manifest names (short-transactions.ts environmentDiffer): the same machine
    # and PostgreSQL version and settings, the fixture its fingerprint, query vectors and loadgen
    # name, and the recipe's own digest, byte for byte. The run keeps the manifest it was held to
    # (match-manifest.json, which run.json names), so a diagnostic's summary checks it again on
    # the run's own records (short-transactions.ts manifestCheck).
    local manifest_differ
    manifest_differ="$(bun "$st_ts" match-manifest --manifest "$match_manifest" --inputs "$st_out/inputs.json" \
      --resources "$st_out/resources.json" --postgres-settings "$st_out/postgres-settings.json")" ||
      st_refuse "the run differs from --match-manifest's expected environment: $(printf '%s' "$manifest_differ" | tr '\n' ' ')"
    cp "$match_manifest" "$st_out/match-manifest.json" || st_die "could not keep --match-manifest in the run"
  fi
  # The lock-wait schedule fits its bound with its margin, or the drive stops before the fixture
  # is copied: every site needs a whole-site time of this recipe's own (short-transactions.ts
  # lock-wait-budget). A diagnostic records the same check, with the bounds of its cases after the
  # window (post_window), and goes on.
  if [[ "$lock_waits" == drives ]]; then
    local budget_args=(--inputs "$st_out/inputs.json" --phase-limit-s "$lock_wait_limit"
      --out "$st_out/lock-wait-budget.json")
    if [[ -n "$diagnostic" ]]; then
      bun "$st_ts" lock-wait-budget "${budget_args[@]}" --diagnostic true >"$st_out/logs/lock-wait-budget.log" ||
        st_log "the full lock-wait schedule does not fit (lock-wait-budget.json); this diagnostic counts for no check and goes on"
    else
      bun "$st_ts" lock-wait-budget "${budget_args[@]}" >"$st_out/logs/lock-wait-budget.log" ||
        st_refuse "the lock-wait schedule lacks whole-site times or does not fit $lock_wait_limit s with its margin (lock-wait-budget.json)"
    fi
  elif [[ -n "$meaning_only" ]]; then
    # A meaning-only drive's sites, each driven alone, fit their bound with the schedule's margin
    # at their measured times (--site-times), an unmeasured one at the default, or the drive stops
    # before the fixture is copied.
    local sites_limit
    bun "$st_ts" post-window-bounds >"$st_out/post-window-bounds.json" || st_die "could not write the meaning-only sites' bound"
    sites_limit="$(bun "$st_ts" get --file "$st_out/post-window-bounds.json" --key meaning_only_sites_s)" ||
      st_die "could not read the meaning-only sites' bound"
    bun "$st_ts" lock-wait-budget --inputs "$st_out/inputs.json" --phase-limit-s "$sites_limit" --diagnostic true \
      --witness-sites "$st_meaning_only_sites" --out "$st_out/lock-wait-budget.json" >"$st_out/logs/lock-wait-budget.log" ||
      st_refuse "the meaning-only lock-wait sites, each driven alone, do not fit $sites_limit s with the schedule's margin (lock-wait-budget.json)"
  fi
  local interval_ms duration_s cold_s input_keys
  input_keys="$(bun "$st_ts" get --file "$st_out/inputs.json" --keys sample_interval_ms,duration_s,cold_s)" ||
    st_die "could not read the inputs"
  { read -r interval_ms; read -r duration_s; read -r cold_s; } <<<"$input_keys"
  [[ -z "$st_case" ]] || ((st_event_at < duration_s)) ||
    st_refuse "--event-at-s $st_event_at does not fall inside the measured load's ${duration_s} s"

  run_database_url_env st_conninfo "$st_app_env" "$database" "this recipe writes the run's copy of the fixture there" ||
    st_refuse "$st_conninfo"
  local stats_conninfo admin_conninfo
  run_database_url_env stats_conninfo "$st_admin_env" "$stats_database" "this recipe reads the statement statistics there" ||
    st_refuse "$stats_conninfo"
  run_database_url_env admin_conninfo "$st_admin_env" "$database" "this recipe reads the buffer cache's state and the index statistics of the run's copy there" ||
    st_refuse "$admin_conninfo"
  st_log "copying the fixture $fixture into $database"
  st_create_database "$database" "$fixture"
  # A fixture holds R25's fix as production does (st_fixture), so the parent-status-fix site's boot
  # has the pair it stages as its only work. A fixture sealed before that holds no record, and its
  # site would run the fix over the whole seed, as in xbkbt: such a fixture is refused.
  [[ "$(st_psql "$st_conninfo" -tAc 'select count(*) from parent_status_fix')" == 1 ]] ||
    st_refuse "the fixture $fixture holds no parent_status_fix record: it was sealed before st_fixture ran R25's fix over the seed; build it again"
  st_index_ratio "$admin_conninfo"
  # pg_prewarm, which the head's cache replay calls (migration 20261216173438): on Cloud SQL the
  # Dispatch login, a member of cloudsqlsuperuser, creates it itself; on this server only a
  # superuser can, so the administrative role creates it before the first boot (run.json's
  # pg_prewarm_extension). Creating it loads no block.
  st_psql "$admin_conninfo" -c 'create extension if not exists pg_prewarm' ||
    st_die "could not create pg_prewarm in $database"
  # pg_stat_statements is read from a database of its own, so the run's copy holds nothing the
  # fixture does not.
  st_admin_psql -c "create database \"$stats_database\"" || st_die "could not create $stats_database"
  st_stats_database="$stats_database"
  st_psql "$stats_conninfo" -c 'create extension if not exists pg_stat_statements' ||
    st_die "could not install pg_stat_statements in $stats_database"
  local foreign
  foreign="$(st_psql "$st_conninfo" -tA -v identity="$identity" <<<"select count(*) from embeddings where embedding is not null and model is distinct from :'identity'")" ||
    st_die "could not count the vectors of another identity"
  [[ "$foreign" == 0 ]] || st_die "$foreign vectors of the copy carry another identity than the stub's"

  st_start_stub "${stub_loadgen:-$loadgen}" "$stub_port" "$st_work/query-vectors.json" ${diagnostic:+control}
  st_server_inputs "$commit" "$binary" "$stub_port" "$listen_limit"
  local boot1_start
  boot1_start="$(st_now_us)"
  # A head diagnostic stages the project-key fill's refusal at this first boot, whose fill pass the
  # recipe controls and no later boot runs (short-transactions.ts key-fill-drive): before the boot
  # it unlabels one row, puts the fill's cursor before it and holds the row's owner key; once the
  # booted server logs the fill's refusal of it, it lets go and follows the row to its project
  # (key-fill-drive.json, which the meaning cases read).
  local key_fill=""
  if [[ -n "$diagnostic" && "$expect" != baseline ]]; then
    key_fill="$st_work/key-fill"
    ST_KEY_FILL_DATABASE="$admin_conninfo" bun "$st_ts" key-fill-drive --database-env ST_KEY_FILL_DATABASE \
      --logs-file "$key_fill.logs" --ready "$key_fill.ready" --out "$st_out/key-fill-drive.json" \
      >"$st_out/logs/key-fill-drive.log" 2>&1 &
    st_key_fill_pid=$!
    local key_waited=0
    until [[ -s "$key_fill.ready" ]] || ! kill -0 "$st_key_fill_pid" 2>/dev/null; do
      [[ "$key_waited" -lt 600 ]] || st_die "the project-key fill's drive did not hold its row within 120 s"
      sleep 0.2
      key_waited=$((key_waited + 1))
    done
  fi
  st_log "first boot: the server migrates and fills what it owes (log boot1.log)"
  st_log_names["baseline-server"]=boot1.log
  baseline_start
  [[ -z "$key_fill" ]] || printf '%s\n' "$baseline_work/logs" >"$key_fill.logs" ||
    st_die "could not name the first boot's logs to the project-key fill's drive"
  st_check_commit "$commit"
  st_evidence_boot
  # The first boot serves until every leased fill pass it started has run (short-transactions.ts
  # FILL_LEASES), until a background build of the search indexes it started has ended
  # (searchIndexBuildState), and, at the head, until every project has its meaning vector
  # partition attached (meaningVectorsVerdict), for at most --fill-limit seconds, so the measured
  # boot owes none of them: a fill this boot's stop cut short would leave its period unserved and
  # run whole inside the window, an unfinished build would start again there, eleven CREATE INDEX
  # CONCURRENTLY over search_items, and an attach would run there under ACCESS EXCLUSIVE on the
  # default partition. The base has no meaning vectors and reads none; a cold case's control runs
  # the base's server.
  local fills_arm=head
  [[ "$expect" != baseline && "$expect" != control ]] || fills_arm=base
  st_log "the first boot runs its fills, any background search index build and, at the head, every project's meaning vector partition attach to their end, within ${fill_limit} s (fills.json)"
  ST_FILLS_DATABASE="$admin_conninfo" bun "$st_ts" fills --log "$baseline_log" --pid "$baseline_pid" \
    --limit-s "$fill_limit" --arm "$fills_arm" --database-env ST_FILLS_DATABASE \
    --out "$st_out/fills.json" ||
    st_die "the first boot's fills did not all run (fills.json): $(bun "$st_ts" get --file "$st_out/fills.json" --key verdict 2>/dev/null || printf 'no record')"
  # The drive follows its row while the server that labels it still serves.
  if [[ -n "$key_fill" ]]; then
    wait "$st_key_fill_pid" ||
      st_log "the project-key fill's drive exited $? (logs/key-fill-drive.log, key-fill-drive.json)"
    st_key_fill_pid=""
  fi
  # The preflight runs once fills has succeeded, on the same boot before it stops: while the
  # search indexes build in the background the server refuses a search 503
  # SEARCH_ITEMS_NOT_FILLED, which fails the preflight as any refusal but the two below does. A
  # search the server answers 503 SEARCH_TIMEOUT, or a coverage read it answers 503
  # SEARCH_COVERAGE_TIMEOUT, at each of the preflight's tries is a slow fixture cache, not a broken
  # server: preflight.json and the analysis note it, with this boot's log lines of it
  # ($baseline_log, the harness's log of the server it booted last), and the drive goes on. Every
  # other failure stops it.
  ST_AGENT_TOKEN="$baseline_token" bun "$st_ts" preflight --url "$baseline_url" --token-env ST_AGENT_TOKEN \
    --fixture "$fixture_json" --commit "$commit" --out "$st_out/preflight.json" --server-log "$baseline_log" ||
    st_die "the preflight failed (preflight.json): no route may fail before the window starts"
  baseline_stop_server
  server_binary_sha256="$(st_sha256 "$baseline_binary")" || st_die "could not hash the tested server binary"
  st_psql "$admin_conninfo" -tA >"$st_out/database-identity.json" 2>"$st_out/logs/database-identity.log" <<'SQL' ||
select json_build_object('name', current_database(), 'system_identifier', c.system_identifier::text,
  'oid', d.oid::text)
from pg_control_system() c join pg_database d on d.datname = current_database();
SQL
    {
      printf '%s\n' null >"$st_out/database-identity.json"
      st_log "database identity is unavailable. A meaning catalog cannot exclude transactions."
    }
  # Meaning-catalog generation hook: after the first boot's stop, before the measured boot.
  st_meaning_catalog_generation "$meaning_catalog_command" "$meaning_catalog_test" \
    "$meaning_catalog_test_sha256" "${!st_admin_env}" "$admin_conninfo" "$st_conninfo" "$commit" \
    "$server_binary_sha256"
  st_timer_setup
  # A drive's write capture (short-transactions.ts installWriteCapture) is made now, with no
  # Dispatch process running: making a trigger while the load writes would queue that table's
  # writers behind it, and the lock-wait phase runs inside the measured load. A drive with no
  # lock-wait phase makes it too, so the load span of either arm runs under the same triggers. It
  # is removed once the measured server has stopped (st_drive_window).
  if [[ -z "$st_case" ]]; then
    ST_CAPTURE_DATABASE="$admin_conninfo" bun "$st_ts" capture install --database-env ST_CAPTURE_DATABASE \
      --record "$st_out/capture.json" >"$st_out/logs/capture.log" 2>&1 ||
      st_die "the write capture could not be made: $(tail -n 5 "$st_out/logs/capture.log")"
  fi
  if [[ -n "$meaning_only" ]]; then
    st_meaning_only
    return
  fi

  st_start_samplers
  # The turned tries' refusals, from every serving process's log, and the backlogs they leave,
  # read now, every 60 s and when the samplers stop (refusal-backlog.json).
  ST_BACKLOG_DATABASE="$admin_conninfo" bun "$st_ts" refusal-backlog --database-env ST_BACKLOG_DATABASE \
    --logs "$baseline_work/logs" --ready "$st_work/refusal-backlog.ready" \
    --out "$st_out/refusal-backlog.json" >"$st_out/logs/refusal-backlog.log" 2>&1 &
  st_backlog_pid=$!
  local waited=0
  until [[ -s "$st_work/refusal-backlog.ready" ]]; do
    kill -0 "$st_backlog_pid" 2>/dev/null ||
      st_die "the refusal backlog sampler exited: $(tail -n 5 "$st_out/logs/refusal-backlog.log")"
    [[ "$waited" -lt 300 ]] || st_die "the refusal backlog sampler read nothing within 60 s"
    sleep 0.2
    waited=$((waited + 1))
  done

  # The window, from the measured boot to the tail after it: a drive's (st_drive_window) or a cold
  # case's (st_cold_window). Each sets the times below, which run.json records. Nothing resets
  # pg_stat_statements before it, so an entry the first boot made is still there, with its
  # stats_since, when the window reads it (st_statements).
  local window_start="" cold_load_start_us="" cold_load_end_us="" load_start_us="" load_end_us=""
  local load_span_end_us="" load_span_read_us="" lock_start_us="" lock_end_us="" lock_status=0
  local stop_us="" stopped_us="" postmaster_start_us="" ready_us="" statements_start_us="" reconnected_us=""
  local embedder_paused_us="" embedder_resumed_us="" primed_calls=0
  local client_release_us="" load_until_us="" server_pid_at_stop="" server_pid_at_end=""
  local post_window_start_us="" post_window_end_us=""
  local control_boot_cut="" control_boot_exited_us="" control_boot_measured_us="" control_boot_listened_us=""
  local control_boot_cold_from_us=""
  if [[ -n "$st_case" ]]; then
    st_cold_window
  else
    st_drive_window
  fi

  local manifest=(
    "server_commit:s=$commit"
    "server_binary_sha256:s=$server_binary_sha256"
    "recipe_commit:s=$(git -C "$st_root" rev-parse HEAD 2>/dev/null || printf 'none')"
    "fixture:s=$fixture"
    "fixture_fingerprint:s=$fingerprint"
    "database:s=$database"
    "database_identity:json=$st_out/database-identity.json"
    "app_role:s=$st_app_role"
    "app_role_superuser:s=$st_app_super"
    "boot1_start_us:n=$boot1_start"
    "window_start_us:n=$window_start"
    "cold_load_start_us:n=$cold_load_start_us"
    "cold_load_end_us:n=$cold_load_end_us"
    "load_start_us:n=$load_start_us"
    "load_end_us:n=$load_end_us"
    "tail_s:n=$st_tail_s"
    "fill_limit_s:n=$fill_limit"
    "fills:json=$st_out/fills.json"
    "logs.boot1:s=logs/boot1.log"
    "logs.measured:s=logs/measured.log"
    "logs.stub:s=logs/stub-embed.log"
    "r3_reader:s=$r3"
    "r3_reader_sha256:s=$([[ -z "$r3" ]] || st_sha256 "$r3")"
    "inputs:json=$st_out/inputs.json"
    "pg_prewarm_extension:s=created in the run's copy by the administrative role before the first boot, as a Cloud SQL deployment's Dispatch login (a cloudsqlsuperuser member) creates it itself"
  )
  if [[ -n "$st_case" ]]; then
    local stop_mode=fast
    [[ "$st_case" == restart ]] || stop_mode=immediate
    manifest+=(
      "cold_case.case:s=$st_case"
      "cold_case.stop_mode:s=$stop_mode"
      "cold_case.event_at_s:n=$st_event_at"
      "cold_case.stop_us:n=$stop_us"
      "cold_case.stopped_us:n=$stopped_us"
      "cold_case.postmaster_start_us:n=$postmaster_start_us"
      "cold_case.ready_us:n=$ready_us"
      "cold_case.statements_start_us:n=$statements_start_us"
      "cold_case.reconnected_us:n=$reconnected_us"
      "cold_case.embedder_paused_us:n=$embedder_paused_us"
      "cold_case.embedder_resumed_us:n=$embedder_resumed_us"
      "cold_case.primed_calls:n=$primed_calls"
      "cold_case.residency:s=residency.json"
      "cold_case.recovery:s=recovery.txt"
      "cold_case.client_release_us:n=$client_release_us"
      "cold_case.load_until_us:n=$load_until_us"
      "cold_case.acknowledged_writes:s=acknowledged-writes.json"
      "logs.postgresql_before:s=logs/postgresql-before.log"
    )
    # A process the recipe did not see alive at the stop or at the window's end is recorded as none.
    [[ -z "$server_pid_at_stop" ]] || manifest+=("cold_case.server_pid_at_stop:n=$server_pid_at_stop")
    [[ -z "$server_pid_at_end" ]] || manifest+=("cold_case.server_pid_at_end:n=$server_pid_at_end")
    if [[ "$st_case" == failover ]]; then
      manifest+=(
        "cold_case.recovery_snapshot:s=recovery-snapshot.json"
        "cold_case.await_read:s=await-read.json"
      )
    else
      manifest+=("cold_case.restart_admission:s=restart-admission.json")
    fi
    if [[ -n "$control_boot_exited_us" ]]; then
      manifest+=(
        "cold_case.control_boot.log:s=logs/boot-cut.log"
        "cold_case.control_boot.cut:b=$control_boot_cut"
        "cold_case.control_boot.started_us:n=$window_start"
        "cold_case.control_boot.exited_us:n=$control_boot_exited_us"
        "cold_case.control_boot.cold_from_us:n=$control_boot_cold_from_us"
      )
      [[ "$control_boot_cut" != true ]] || manifest+=(
        "cold_case.control_boot.measured_boot_us:n=$control_boot_measured_us"
        "cold_case.control_boot.listened_us:n=$control_boot_listened_us"
      )
    fi
  else
    manifest+=(
      "load_span_end_us:n=$load_span_end_us"
      "load_span_read_us:n=$load_span_read_us"
    )
    if [[ "$lock_waits" == drives ]]; then
      manifest+=(
        "lock_waits_start_us:n=$lock_start_us"
        "lock_waits_end_us:n=$lock_end_us"
        "lock_waits_status:n=$lock_status"
      )
    fi
    if [[ -n "$post_window_end_us" ]]; then
      manifest+=(
        "post_window_start_us:n=$post_window_start_us"
        "post_window_end_us:n=$post_window_end_us"
      )
    fi
  fi
  # Every boot of the run had DISPATCH_TRANSACTION_EVIDENCE_AFTER (st_server_inputs); a boot took it
  # where its log holds the server's threshold line, and the analysis's v25 exclusion fails closed
  # unless every boot did (short-transactions.ts transaction-evidence).
  bun "$st_ts" transaction-evidence --run "$st_out" --out "$st_out/transaction-evidence.json" ||
    st_die "could not read the boots' transaction evidence lines"
  manifest+=(
    "transaction_evidence:json=$st_out/transaction-evidence.json"
    "meaning_catalog_generation:json=$st_out/meaning-catalog-generation.json"
    "r3_sources:json=$st_out/r3-sources.json"
  )
  [[ -z "$meaning_catalog_command" ]] || manifest+=("meaning_catalog:s=meaning-catalog.json")
  [[ -z "$match_manifest" ]] || manifest+=("match_manifest:s=match-manifest.json")
  [[ ! -f "$st_out/evidence-waiver.json" ]] || manifest+=("evidence_waiver:json=$st_out/evidence-waiver.json")
  # A cold case's control whose server source holds no R3 observer (a base before this change) is
  # judged by the database's timer alone (short-transactions.ts r3Waiver), which r3-waiver.json says.
  if [[ -n "$st_case" && "$expect" == control && -n "$server_repo" ]]; then
    bun "$st_ts" r3-waiver --arm base --server-repo "$server_repo" --server-commit "$commit" \
      --out "$st_out/r3-waiver.json" >>"$st_out/logs/r3-waiver.log" 2>&1 ||
      st_die "could not read the control's source for R3's observer: $(tail -n 1 "$st_out/logs/r3-waiver.log")"
  fi
  [[ ! -f "$st_out/r3-waiver.json" ]] || manifest+=("r3_waiver:json=$st_out/r3-waiver.json")
  [[ -z "$stub_loadgen" ]] || manifest+=(
    "stub_loadgen.binary_sha256:s=$(st_sha256 "$stub_loadgen")"
    "stub_loadgen.commit:s=$stub_loadgen_commit"
  )
  bun "$st_ts" manifest --out "$st_out/run.json" -- "${manifest[@]}" ||
    st_die "could not write run.json"

  st_log "analysing the run against the $expect expectation"
  local analysis_status=0 analyze_args=(--run "$st_out" --expect "$expect")
  [[ -z "$fixes" ]] || analyze_args+=(--historical-fixes "$fixes")
  [[ -z "$production_io" ]] || analyze_args+=(--production-io "$production_io")
  [[ -z "$match" ]] || analyze_args+=(--compared-run "$match")
  bun "$st_ts" analyze "${analyze_args[@]}" || analysis_status=$?
  st_log "run $st_out: analysis exited $analysis_status (analysis.md, analysis.json)"
  if [[ -n "$diagnostic" ]]; then
    # A diagnostic counts for no check: its one summary and that summary's verdict are its result
    # (diagnostic-summary.json), which keeps every failure of observation the analysis found.
    local verdict=""
    bun "$st_ts" diagnostic-summary --run "$st_out" --out "$st_out/diagnostic-summary.json" || :
    verdict="$(bun "$st_ts" get --file "$st_out/diagnostic-summary.json" --key verdict 2>/dev/null)" ||
      st_die "could not write the diagnostic summary"
    st_log "run $st_out: a diagnostic, counted for no check: $verdict (diagnostic-summary.json)"
    [[ "$verdict" == pass ]] && return 0
    return 1
  fi
  return "$analysis_status"
}

# st_lock_wait_phase LIMIT COMMAND...: runs the lock-wait phase's COMMAND (lock-waits, given
# --phase-limit-s LIMIT) under a process-group timeout of LIMIT seconds from now, TERM to the whole
# group at the bound and KILL 30 s later if the command is still running, with its output teed to
# logs/lock-waits.log and the Job's own output, and sets the caller's lock_status to its exit
# status. lock-waits' own clock starts after its sign-in, connections and setup, so this timeout is
# the phase's cutoff. An exit of 124 (the timeout) or 137 (a KILL) writes lock-waits-bound.json,
# which fails the analysis: the status, the seconds the phase ran, whether it reached its bound (a
# KILL before the bound is none of the timeout's), and the site attempt lock-waits.json named in
# flight (in_flight) or, where lock-waits had written no lock-waits.json, that it was still in its
# setup, before its first site.
st_lock_wait_phase() {
  local limit=$1 started ran_us reached=false failure
  shift
  local bound=("limit_s:n=$limit")
  started="$(st_now_us)"
  timeout --signal=TERM --kill-after=30 "${limit}s" "$@" 2>&1 | tee "$st_out/logs/lock-waits.log" ||
    lock_status=$?
  [[ "$lock_status" == 124 || "$lock_status" == 137 ]] || return 0
  ran_us=$(($(st_now_us) - started))
  if [[ "$lock_status" == 124 ]] || ((ran_us >= limit * 1000000)); then
    reached=true
    failure="the lock-wait phase reached its $limit s bound and ended with exit $lock_status after $((ran_us / 1000000)) s"
  else
    failure="the lock-wait phase was killed (exit $lock_status) after $((ran_us / 1000000)) s, before its $limit s bound, so not by its timeout"
  fi
  if [[ -f "$st_out/lock-waits.json" ]]; then
    bound+=("in_flight:json-member=$st_out/lock-waits.json:in_flight")
  else
    failure+="; it wrote no lock-waits.json, so it ended in its setup, before its first site"
  fi
  failure+="; unfinished sites cannot count"
  st_log "FAIL: $failure"
  bun "$st_ts" manifest --out "$st_out/lock-waits-bound.json" -- "${bound[@]}" \
    "status:n=$lock_status" "elapsed_s:n=$((ran_us / 1000000))" "deadline_reached:b=$reached" \
    "failure:s=$failure"
}

# st_load_span_reads END_US STATS_CONNINFO ADMIN_CONNINFO DATABASE [LOAD_PID]: the reads at the load
# span's end, END_US (the measured load's start and the inputs' duration_s). It waits until then,
# in steps of at most a second, while the load goes on, and fails the drive should LOAD_PID, a load
# that must outlast the span, exit first. It then sets the caller's load_span_read_us to the moment
# it begins and reads pg_stat_statements (statements-load-span-end.json, with its -info.json) and
# shared_buffers' state with every index's block reads and hits (cache-state-load-span-end.json),
# as at the measured window's start and end. It stops nothing: the load runs on through the reads.
st_load_span_reads() {
  local end_us=$1 stats=$2 admin=$3 database=$4 load_pid=${5:-} now_us left_us cache_us
  local began_ms now_ms elapsed_ms attempt status statements_file cache_file
  while :; do
    now_us="$(st_now_us)" || st_die "could not read the clock while waiting for the load span"
    ((now_us >= end_us)) && break
    [[ -z "$load_pid" ]] || kill -0 "$load_pid" 2>/dev/null ||
      st_die "the measured load exited before the load span ended: $(tail -n 5 "$st_out/logs/load-measured.log" 2>/dev/null)"
    left_us=$((end_us - now_us))
    ((left_us <= 1000000)) || left_us=1000000
    sleep "$((left_us / 1000000)).$(printf '%06d' "$((left_us % 1000000))")"
  done
  began_ms="$(st_monotonic_ms)" || st_die "could not read the load-span retry clock"
  : >"$st_out/load-span-reads.ndjson"
  for attempt in 1 2 3; do
    if ((attempt > 1)); then
      while :; do
        now_ms="$(st_monotonic_ms)" || st_die "could not read the load-span retry clock"
        ((now_ms - began_ms < 5000)) ||
          st_die "no load-span boundary read reached its end within 5 s"
        now_us="$(st_now_us)" || st_die "could not read the clock before a load-span retry"
        ((now_us >= end_us)) && break
        [[ -z "$load_pid" ]] || kill -0 "$load_pid" 2>/dev/null ||
          st_die "the measured load exited while the load-span clock was behind its end"
        sleep 0.05
      done
    fi
    statements_file="$st_out/statements-load-span-end-try-$attempt.json"
    cache_file="$st_out/cache-state-load-span-end-try-$attempt.json"
    st_statements "$stats" "$database" "$statements_file"
    st_cache_state "$admin" load-span-end
    cp "$st_out/cache-state-load-span-end.json" "$cache_file" ||
      st_die "could not preserve load-span cache read $attempt"
    cache_us="$(bun -e 'console.log(JSON.parse(await Bun.file(process.argv[1]).text()).taken_us)' \
      "$cache_file")" || st_die "could not read the time of load-span cache read $attempt"
    now_ms="$(st_monotonic_ms)" || st_die "could not read the load-span retry clock"
    elapsed_ms=$((now_ms - began_ms))
    status=selected
    if ((elapsed_ms > 5000)); then
      status=refused-bound
    elif ((st_statements_read_us < end_us || cache_us < end_us)); then
      status=refused-before-end
    fi
    printf '{"attempt":%s,"end_us":%s,"read_us":%s,"statements_us":%s,"cache_us":%s,"elapsed_ms":%s,"status":"%s"}\n' \
      "$attempt" "$end_us" "$now_us" "$st_statements_read_us" "$cache_us" "$elapsed_ms" "$status" \
      >>"$st_out/load-span-reads.ndjson"
    if [[ "$status" == selected ]]; then
      if ! cp "$statements_file" "$st_out/statements-load-span-end.json" ||
        ! cp "${statements_file%.json}-info.json" "$st_out/statements-load-span-end-info.json"; then
        st_die "could not select load-span statements read $attempt"
      fi
      load_span_read_us=$now_us
      return 0
    fi
    ((elapsed_ms < 5000)) || break
  done
  st_die "no load-span boundary read reached its end in 3 tries within 5 s"
}

# st_drive_window: a drive's window, inside st_drive, whose locals it reads and sets.
st_drive_window() {
  # The window: the cold phase from the measured boot, then the measured window of the same load,
  # with no prewarm and no other cache preparation between them (inputs.json, cache_preparation).
  # The measured window's first ${duration_s} s are its load span, which the base and the head
  # compare. pg_stat_statements is read before the measured boot (statements-cold-start.json), at
  # the measured window's start, at the load span's end, at the measured window's end and after the
  # tail, and nothing resets it, so the embedding commit's entry the first boot or the cold phase
  # made is in the read at the measured window's start: a span's statements are the difference of
  # two readings of the same entries (short-transactions.ts statementPair), and the cold phase's
  # the difference from the read before the measured boot to the one at the measured window's
  # start. shared_buffers' state and the block reads and hits of every index of embeddings are read
  # before the measured boot, at the measured window's start, at the load span's end and at the
  # measured window's end (cache-state-*.json). No step restarts PostgreSQL or drops a cache: the
  # cold phase runs on what the copy and the first boot left in shared_buffers and in the page
  # cache.
  st_cache_state "$admin_conninfo" cold-start
  st_statements "$stats_conninfo" "$database" "$st_out/statements-cold-start.json"
  window_start="$(st_now_us)"
  st_log "the window starts: the server boots again, starting its recount and object pass (log measured.log)"
  st_log_names["measured"]=measured.log
  st_timer_mark cold start
  st_reboot measured
  st_evidence_boot
  st_log "the cold phase: the load runs for ${cold_s} s once the server listens"
  ST_AGENT_TOKEN="$baseline_token" bun "$st_ts" load --url "$baseline_url" --token-env ST_AGENT_TOKEN \
    --inputs "$st_out/inputs.json" --fixture "$fixture_json" --phase cold --out "$st_out/load/cold" ||
    st_die "the cold phase's load failed"
  st_statements "$stats_conninfo" "$database" "$st_out/statements-measured-start.json"
  st_cache_state "$admin_conninfo" measured-start
  # The storage gate: the cold phase's embedding commits, read from pg_stat_statements alone, must
  # read no faster than --min-ms-per-block over at least --min-blocks blocks, as the analysis
  # judges the load span (short-transactions.ts storage-gate), or the drive stops here. A cold phase
  # that proves no speed leaves it to the load span's first five minutes below.
  st_storage_gate statements-cold-start.json statements-measured-start.json storage-gate.json read-again
  st_timer_mark cold end
  st_timer_mark measured start
  # The measured window: the load runs ${duration_s} s, the load span, at the inputs' rates and
  # concurrency, from the start it writes to its --ready file. A drive with its lock-wait phase
  # (--lock-waits drives) then runs the phase under the same load, which goes on at the same rates
  # until the phase has ended (load --until): every drive runs under the load, and the load span
  # holds none of them, as the load span of a base run without them holds none. A drive with no
  # lock-wait phase (--lock-waits none) ends its measured window with the load span. The window and
  # R3's span run to the tail after the load.
  local load_until=()
  if [[ "$lock_waits" == drives ]]; then
    load_until=(--until "$st_work/lock-waits.done")
    st_log "the measured window: the load span runs ${duration_s} s, and the load on until the lock-wait phase after it ends (logs/load-measured.log)"
  else
    st_log "the measured window: the load span runs ${duration_s} s, and the window ends with it (logs/load-measured.log)"
  fi
  ST_AGENT_TOKEN="$baseline_token" bun "$st_ts" load --url "$baseline_url" --token-env ST_AGENT_TOKEN \
    --inputs "$st_out/inputs.json" --fixture "$fixture_json" --phase measured \
    --revisions "$st_out/load/cold/summary.json" --out "$st_out/load/measured" \
    "${load_until[@]}" --ready "$st_work/load.ready" >"$st_out/logs/load-measured.log" 2>&1 &
  st_load_pid=$!
  local load_waited=0
  until [[ -s "$st_work/load.ready" ]]; do
    kill -0 "$st_load_pid" 2>/dev/null || st_die "the measured load exited before it started: $(tail -n 5 "$st_out/logs/load-measured.log")"
    [[ "$load_waited" -lt 300 ]] || st_die "the measured load did not start within 60 s"
    sleep 0.2
    load_waited=$((load_waited + 1))
  done
  local load_ready_us
  load_ready_us="$(<"$st_work/load.ready")"
  [[ "$load_ready_us" =~ ^[0-9]+$ ]] || st_die "the measured load's ready file holds no start: '$load_ready_us'"
  load_span_end_us=$((load_ready_us + duration_s * 1000000))
  # The top-issue drive reads the staged top issues for as long as the measured load runs.
  if [[ -f "$fixture_dir/top-issue.json" ]]; then
    st_log "the top-issue drive starts under the measured load (logs/top-issue-drive.log, top-issue-drive.json)"
    ST_AGENT_TOKEN="$baseline_token" bun "$st_ts" top-issue-drive --url "$baseline_url" --token-env ST_AGENT_TOKEN \
      --record "$fixture_dir/top-issue.json" "${top_issue_args[@]}" --until "$st_work/top-issue.done" \
      --out "$st_out/top-issue-drive.json" >"$st_out/logs/top-issue-drive.log" 2>&1 &
    st_top_issue_pid=$!
  fi
  st_log "the load span ends at $(date -u -d "@$((load_span_end_us / 1000000))" +%Y-%m-%dT%H:%M:%SZ), where pg_stat_statements and shared_buffers are read while the load goes on (statements-load-span-end.json, cache-state-load-span-end.json)"
  if [[ "$(bun "$st_ts" get --file "$st_out/storage-gate.json" --key verdict)" == unproven ]]; then
    # Too few blocks in the cold phase: the load span's first five minutes may refuse faster
    # storage early; the load span's own pair decides below.
    while (($(st_now_us) < load_ready_us + 300000000)); do
      kill -0 "$st_load_pid" 2>/dev/null || st_die "the measured load exited before the storage gate's read"
      sleep 1
    done
    st_statements "$stats_conninfo" "$database" "$st_out/statements-storage-gate.json"
    st_storage_gate statements-measured-start.json statements-storage-gate.json storage-gate-early.json read-again
  fi
  if [[ "$lock_waits" == drives ]]; then
    # The load runs on past the load span until the phase has ended, so it must outlast the span.
    st_load_span_reads "$load_span_end_us" "$stats_conninfo" "$admin_conninfo" "$database" "$st_load_pid"
    # The load span's own pair, as the analysis judges it, before the lock-wait phase's hours: it
    # must prove storage no faster than production's, or the drive stops (storage-gate-load-span.json).
    st_storage_gate statements-measured-start.json statements-load-span-end.json storage-gate-load-span.json refuse
    # The lock-wait phase runs inside the measured window after the load span, under its load:
    # each lock wait the head moves out of its transaction that a request reaches
    # (short-transactions.ts SITES) is held by a session of the recipe's own while the real
    # request, the pass it arms or a second boot of the server, that takes it waits
    # (short-transactions.ts lock-waits). Its NATS server, Envoy listener and identity issuer start
    # here too, after the load span. A second boot runs the program st_write_boot_script writes,
    # which boots this drive's binary through the harness with the ST_BOOT_* settings below and
    # stops it once its site has ended; its log is kept as logs/boot-<site>.log. The phase writes
    # lock-waits.json whatever it finds; a wait it could not drive whole fails the analysis rather
    # than the drive, so the run's evidence is kept whole.
    st_write_boot_script "$st_work/second-boot.sh"
    st_log "the lock-wait phase's NATS server and Envoy listener start (logs/natsd.log, logs/listener.log)"
    st_start_listener "$natsd" "$listener" "$oidc_issuer" "$buckets"
    lock_start_us="$(st_now_us)"
    # Each site's start and end line, with its time, goes to the Job's own output as well as the
    # phase's log, and --lock-wait-limit bounds the whole phase (st_lock_wait_phase).
    st_log "the lock-wait phase: each moved lock held while the request or pass that takes it waits (logs/lock-waits.log), within $lock_wait_limit s"
    local lock_arm=head
    [[ "$expect" != baseline ]] || lock_arm=base
    # shellcheck disable=SC2154 # lib-baseline.sh assigns it
    ST_AGENT_TOKEN="$baseline_token" ST_LOCK_DATABASE="$admin_conninfo" ST_LOCK_STATS="$stats_conninfo" \
      ST_BOOT_LIB="$st_root/packages/envoy/scripts/lib-baseline.sh" \
      ST_BOOT_WORKSPACE="$baseline_workspace" ST_BOOT_WORK="$baseline_work" \
      ST_BOOT_TOKEN="$baseline_token" ST_BOOT_SIGNIN_KEY="$baseline_signin_key" \
      ST_BOOT_LISTEN_LIMIT="$baseline_listen_limit" ST_BOOT_EXTRA_ENV="$BASELINE_EXTRA_ENV" \
      ST_BOOT_BINARY="$baseline_binary" ST_BOOT_DATABASE_URL="$baseline_database_url" \
      st_lock_wait_phase "$lock_wait_limit" bun "$st_ts" lock-waits --arm "$lock_arm" --url "$baseline_url" --token-env ST_AGENT_TOKEN \
      --database-env ST_LOCK_DATABASE --stats-env ST_LOCK_STATS --inputs "$st_out/inputs.json" \
      --fixture "$fixture_json" --capture "$st_out/capture.json" --out "$st_out/lock-waits.json" \
      --boot-script "$st_work/second-boot.sh" --listener-url "$st_listener_url" --nats-url "$st_nats_url" \
      --listener-token-file "$st_listener_identity" --phase-limit-s "$lock_wait_limit" \
      ${diagnostic:+--diagnostic true} ${witness_sites:+--witness-sites "$witness_sites"}
    lock_end_us="$(st_now_us)"
    : >"$st_work/lock-waits.done"
  else
    st_load_span_reads "$load_span_end_us" "$stats_conninfo" "$admin_conninfo" "$database"
  fi
  local load_status=0
  wait "$st_load_pid" || load_status=$?
  st_load_pid=""
  [[ "$load_status" -eq 0 ]] || st_die "the measured window's load failed: $(tail -n 5 "$st_out/logs/load-measured.log")"
  if [[ -n "$st_top_issue_pid" ]]; then
    : >"$st_work/top-issue.done"
    local top_issue_status=0
    wait "$st_top_issue_pid" || top_issue_status=$?
    st_top_issue_pid=""
    # A read answered other than 200 is the drive's record, not the drive's failure: the analysis
    # judges the transactions the reads held.
    [[ "$top_issue_status" -eq 0 ]] ||
      st_log "the top-issue drive exited $top_issue_status: $(tail -n 3 "$st_out/logs/top-issue-drive.log")"
  fi
  st_statements "$stats_conninfo" "$database" "$st_out/statements-measured-end.json"
  st_cache_state "$admin_conninfo" measured-end
  st_stop_pid "$st_listener_pid"
  st_listener_pid=""
  st_stop_pid "$st_natsd_pid"
  st_natsd_pid=""
  st_stop_pid "$st_oidc_pid"
  st_oidc_pid=""
  local load_keys
  load_keys="$(bun "$st_ts" get --file "$st_out/load/cold/summary.json" --keys load_start_us,load_end_us)" ||
    st_die "could not read the cold phase's load summary"
  { read -r cold_load_start_us; read -r cold_load_end_us; } <<<"$load_keys"
  load_keys="$(bun "$st_ts" get --file "$st_out/load/measured/summary.json" --keys load_start_us,load_end_us)" ||
    st_die "could not read the measured window's load summary"
  { read -r load_start_us; read -r load_end_us; } <<<"$load_keys"
  if [[ "$lock_waits" == drives ]]; then
    [[ "$lock_status" -ne 2 ]] ||
      st_die "the lock-wait phase refused its inputs: $(tail -n 5 "$st_out/logs/lock-waits.log")"
    st_log "the lock-wait phase exited $lock_status (logs/lock-waits.log, lock-waits.json)"
  fi
  sleep "$st_tail_s"
  st_statements "$stats_conninfo" "$database" "$st_out/statements.json"
  st_spans_wait
  st_timer_mark measured end
  sleep "$st_settle_s"
  st_stop_samplers
  if [[ -n "$diagnostic" ]]; then
    # A diagnostic's small cases run once the measured window has closed and its samplers have
    # stopped, so its window holds what a counted wave's holds, and nothing a case causes falls in
    # a judged span (st_post_window_cases).
    st_post_window_cases
  fi
  baseline_stop_server
  st_capture_remove
  [[ -z "$diagnostic" ]] || st_comment_list_speed
  st_keep_run_logs

  st_drive_r3_readings
}

# st_capture_remove: takes the write capture's triggers off, inside st_drive, whose locals it reads.
# It runs once no Dispatch process writes any more, so none queues behind them.
st_capture_remove() {
  ST_CAPTURE_DATABASE="$admin_conninfo" bun "$st_ts" capture remove --database-env ST_CAPTURE_DATABASE \
    --record "$st_out/capture.json" >>"$st_out/logs/capture.log" 2>&1 ||
    st_log "the write capture was not removed whole (capture.json, logs/capture.log)"
}

# st_keep_run_logs: once the servers under test have stopped, inside st_drive, whose locals it
# reads: keeps their logs, reads the rows of their statement-timeout rollbacks, stops the stub
# embedder and keeps its log and PostgreSQL's own.
st_keep_run_logs() {
  st_copy_server_logs
  st_rollback_rows "$admin_conninfo"
  st_stop_pid "$st_stub_pid"
  st_stub_pid=""
  cp "$st_work/stub-embed.log" "$st_out/logs/stub-embed.log"
  local pg_log
  pg_log="$(st_admin_psql -tAc 'select pg_current_logfile()')" || pg_log=""
  if [[ -n "$pg_log" && -r "$pg_log" ]]; then
    cp "$pg_log" "$st_out/logs/postgresql.log"
  else
    st_log "the server's own log is not readable here ('$pg_log'): its statement log and plans are not kept"
  fi
}

# st_drive_r3_readings: R3's reading program over both boots' logs, inside st_drive, whose locals
# it reads: r3-cold.json judges the measured boot from its observer's start record (the window's
# start where it wrote none) to the measured window's start, the cold phase; r3.json judges the
# measured window, from its load's start to its close, the later of the load's end and the
# lock-wait phase's then the tail, to the microsecond, the very close the analysis takes
# (short-transactions.ts windowEndUs), as R3 keeps a transaction opened at or before --to. A
# diagnostic's reading of its cases after the window, r3-post-window.json, runs from that same
# close to their end and judges nothing: the summary lists the long transactions it holds that
# opened after the close. The restart between the two boots is a stretch no process covers, which
# the reader never passes. Each writes its verdict as JSON and as text, and exits 0 only on a pass.
st_drive_r3_readings() {
  local observed cold_from="" cold_to="" measured_from="" to="" post_to=""
  if [[ -n "$r3" ]]; then
    observed="$(sed -n '/msg="dispatch: transaction observer started"/{s/^time=\([^ ]*\) .*/\1/p;q;}' "$st_out/logs/measured.log")"
    cold_from="${observed:-$(date -u -d "@$((window_start / 1000000))" +%Y-%m-%dT%H:%M:%SZ)}"
    cold_to="$(date -u -d "@$(((load_start_us / 1000000) + 1))" +%Y-%m-%dT%H:%M:%SZ)"
    measured_from="$(date -u -d "@$((load_start_us / 1000000))" +%Y-%m-%dT%H:%M:%SZ)"
    to="$(st_rfc3339_us "$(((load_end_us > lock_end_us ? load_end_us : lock_end_us) + st_tail_s * 1000000))")"
    [[ -z "$post_window_end_us" ]] || post_to="$(st_rfc3339_us "$post_window_end_us")"
  fi
  st_r3_drive_readings "$r3" "$cold_from" "$cold_to" "$measured_from" "$to" "$to" "$post_to"
}

# st_post_window_cases: a diagnostic's small cases after its measured window has closed, inside
# st_drive, whose locals it reads and sets (post_window_start_us, post_window_end_us). A second
# load at the recipe's rates and concurrency starts from the revisions the measured load left
# (short-transactions.ts load --phase post-window); version-insert, claim-commit and
# search-coverage run under it, with their statement log and their own sampler (small-cases.json),
# then main's meaning vector cases, which resume the fill on this copy alone, make its cache cold
# through PostgreSQL's own container and each read their own speed (meaning-cases.json).
# The embedding commit's pair around them, read when the load has started and again after them,
# every 30 s while it proves no speed until the load has run a load span's length, is that span's
# storage, which post-window-storage records in small-cases.json and the summary judges the cases
# on. The load is then told to stop, and the drive waits until it has stopped
# (load/post-window/summary.json); window-row, which needs the block-index tick and the embedder,
# not the load, confirms from the summary that the load sent every request it scheduled and got an
# HTTP answer to each before it stages (window-row.json); search-exclusion runs last
# (search-exclusion.json). Each case runs under its
# own bound, and the reads and the load's stop under theirs (short-transactions.ts
# post-window-bounds, post-window-bounds.json); the summary judges the cases, so a failed case
# stops nothing here.
st_post_window_cases() {
  local bounds small_s meaning_s window_s search_s stop_s ready_us verdict
  bun "$st_ts" post-window-bounds --duration-s "$duration_s" >"$st_out/post-window-bounds.json" ||
    st_die "could not write the post-window cases' bounds"
  bounds="$(bun "$st_ts" get --file "$st_out/post-window-bounds.json" \
    --keys small_cases_s,meaning_cases_s,window_row_s,search_exclusion_s,load_stop_s)" ||
    st_die "could not read the post-window cases' bounds"
  { read -r small_s; read -r meaning_s; read -r window_s; read -r search_s; read -r stop_s; } <<<"$bounds"
  post_window_start_us="$(st_now_us)"
  st_post_window_load_start "$st_out/load/measured/summary.json"
  st_statements "$stats_conninfo" "$database" "$st_out/statements-post-window-start.json"
  st_log "the load cases run under it (logs/small-cases.log, small-cases.json)"
  ST_AGENT_TOKEN="$baseline_token" ST_SMALL_ADMIN="$admin_conninfo" \
    timeout --signal=TERM --kill-after=30 "${small_s}s" bun "$st_ts" small-cases \
    --url "$baseline_url" --token-env ST_AGENT_TOKEN --admin-env ST_SMALL_ADMIN \
    --fixture "$fixture_json" --out "$st_out/small-cases.json" >"$st_out/logs/small-cases.log" 2>&1 ||
    st_log "the load cases ended in an error or at their ${small_s} s bound (logs/small-cases.log); the summary finds no small-cases.json"
  st_log "the meaning vector cases run under it (logs/meaning-cases.log, meaning-cases.json)"
  st_meaning_cases "$meaning_s"
  while :; do
    st_statements "$stats_conninfo" "$database" "$st_out/statements-post-window-end.json"
    bun "$st_ts" post-window-storage --run "$st_out" --before statements-post-window-start.json \
      --after statements-post-window-end.json --min-ms-per-block "$min_ms_per_block" \
      --min-blocks "$min_blocks" >>"$st_out/logs/storage-gate.log" 2>&1 ||
      st_die "could not judge the post-window load's storage (logs/storage-gate.log)"
    verdict="$(bun "$st_ts" get --file "$st_out/storage-gate-post-window.json" --key verdict)" ||
      st_die "could not read storage-gate-post-window.json"
    # shellcheck disable=SC2015 # the wait goes on only while both hold, so break is right whichever fails
    [[ "$verdict" == unproven ]] && (($(st_now_us) < ready_us + duration_s * 1000000)) || break
    sleep 30
  done
  st_log "$(tail -n 1 "$st_out/logs/storage-gate.log")"
  st_post_window_load_stop "$stop_s"
  st_log "the window-row case runs with no load (logs/window-row.log, window-row.json)"
  ST_SMALL_ADMIN="$admin_conninfo" timeout --signal=TERM --kill-after=30 "${window_s}s" \
    bun "$st_ts" window-row --admin-env ST_SMALL_ADMIN --fixture "$fixture_json" \
    --server-log "$baseline_log" --load-summary "$st_out/load/post-window/summary.json" \
    --out "$st_out/window-row.json" >"$st_out/logs/window-row.log" 2>&1 ||
    st_log "the window-row case ended in an error, was refused or reached its ${window_s} s bound (logs/window-row.log); the summary finds no window-row.json"
  st_log "the search-exclusion case runs last (logs/search-exclusion.log, search-exclusion.json)"
  ST_AGENT_TOKEN="$baseline_token" ST_SMALL_ADMIN="$admin_conninfo" \
    timeout --signal=TERM --kill-after=30 "${search_s}s" bun "$st_ts" search-exclusion \
    --url "$baseline_url" --token-env ST_AGENT_TOKEN --admin-env ST_SMALL_ADMIN \
    --fixture "$fixture_json" --server-log "$baseline_log" --out "$st_out/search-exclusion.json" \
    >"$st_out/logs/search-exclusion.log" 2>&1 ||
    st_log "the search-exclusion case ended in an error or at its ${search_s} s bound (logs/search-exclusion.log); the summary finds no search-exclusion.json"
  post_window_end_us="$(st_now_us)"
}

# st_post_window_load_start [REVISIONS]: the post-window load at the recipe's rates and concurrency
# (short-transactions.ts load --phase post-window), from the revisions REVISIONS records, else
# the fixture's own, inside a drive whose locals it reads and sets (ready_us, the load's start).
st_post_window_load_start() {
  local waited=0 revisions=()
  [[ -z "${1:-}" ]] || revisions=(--revisions "$1")
  mkdir -p "$st_out/load/post-window" || st_die "could not make load/post-window"
  st_log "the post-window load starts at the recipe's rates (logs/load-post-window.log)"
  ST_AGENT_TOKEN="$baseline_token" bun "$st_ts" load --url "$baseline_url" --token-env ST_AGENT_TOKEN \
    --inputs "$st_out/inputs.json" --fixture "$fixture_json" --phase post-window \
    "${revisions[@]}" --out "$st_out/load/post-window" \
    --until "$st_work/post-window-load.done" --ready "$st_work/post-window-load.ready" \
    >"$st_out/logs/load-post-window.log" 2>&1 &
  st_load_pid=$!
  until [[ -s "$st_work/post-window-load.ready" ]]; do
    kill -0 "$st_load_pid" 2>/dev/null ||
      st_die "the post-window load exited before it started: $(tail -n 5 "$st_out/logs/load-post-window.log")"
    [[ "$waited" -lt 300 ]] || st_die "the post-window load did not start within 60 s"
    sleep 0.2
    waited=$((waited + 1))
  done
  ready_us="$(<"$st_work/post-window-load.ready")"
}

# st_post_window_load_stop STOP_S: tells the post-window load to stop and waits until it has
# (load/post-window/summary.json), TERM past STOP_S seconds.
st_post_window_load_stop() {
  local waited=0 status=0
  : >"$st_work/post-window-load.done" || st_die "could not tell the post-window load to stop"
  while kill -0 "$st_load_pid" 2>/dev/null && ((waited < $1 * 5)); do
    sleep 0.2
    waited=$((waited + 1))
  done
  kill -0 "$st_load_pid" 2>/dev/null && kill -TERM "$st_load_pid" 2>/dev/null
  wait "$st_load_pid" || status=$?
  st_load_pid=""
  st_log "the post-window load stopped with exit $status (load/post-window/summary.json)"
}

# st_meaning_load_cases: a meaning-only drive's storage preflight under the recipe's load and its
# failing paths, each alone under that load, inside st_drive, whose locals it reads
# (st_meaning_only). The load starts from the fixture's revisions, a meaning-only drive having no
# measured load (st_post_window_load_start). The embedding commit's pair from its start, read
# every 30 s, must read no faster than min_ms_per_block a block over min_blocks blocks: a pair
# that proves a faster speed stops the drive at once, and so does one that proves none
# once the load has run a load span's length (st_storage_gate, storage-gate-meaning-load.json),
# since an unknown speed admits no run. version-insert, claim-commit and search-coverage then run
# under it (small-cases.json), judged on the pair over their whole span (post-window-storage); the
# load stops, and window-row, which needs the block-index tick and the embedder, not the load,
# runs with none (window-row.json). Each runs under its bound (post-window-bounds), and the
# summary judges the cases, so a failed case stops nothing here.
st_meaning_load_cases() {
  local bounds small_s window_s stop_s ready_us verdict mode=read-again
  bounds="$(bun "$st_ts" get --file "$st_out/post-window-bounds.json" --keys small_cases_s,window_row_s,load_stop_s)" ||
    st_die "could not read the load cases' bounds"
  { read -r small_s; read -r window_s; read -r stop_s; } <<<"$bounds"
  st_post_window_load_start
  st_statements "$stats_conninfo" "$database" "$st_out/statements-post-window-start.json"
  while [[ "$mode" == read-again ]]; do
    sleep 30
    st_statements "$stats_conninfo" "$database" "$st_out/statements-meaning-load.json"
    (($(st_now_us) < ready_us + duration_s * 1000000)) || mode=refuse
    st_storage_gate statements-post-window-start.json statements-meaning-load.json storage-gate-meaning-load.json "$mode"
    verdict="$(bun "$st_ts" get --file "$st_out/storage-gate-meaning-load.json" --key verdict)" ||
      st_die "could not read storage-gate-meaning-load.json"
    [[ "$verdict" == unproven ]] || mode=proven
  done
  st_log "the load cases run under it (logs/small-cases.log, small-cases.json)"
  ST_AGENT_TOKEN="$baseline_token" ST_SMALL_ADMIN="$admin_conninfo" \
    timeout --signal=TERM --kill-after=30 "${small_s}s" bun "$st_ts" small-cases \
    --url "$baseline_url" --token-env ST_AGENT_TOKEN --admin-env ST_SMALL_ADMIN \
    --fixture "$fixture_json" --out "$st_out/small-cases.json" >"$st_out/logs/small-cases.log" 2>&1 ||
    st_log "the load cases ended in an error or at their ${small_s} s bound (logs/small-cases.log); the summary finds no small-cases.json"
  st_statements "$stats_conninfo" "$database" "$st_out/statements-post-window-end.json"
  bun "$st_ts" post-window-storage --run "$st_out" --before statements-post-window-start.json \
    --after statements-post-window-end.json --min-ms-per-block "$min_ms_per_block" \
    --min-blocks "$min_blocks" >>"$st_out/logs/storage-gate.log" 2>&1 ||
    st_die "could not judge the load's storage (logs/storage-gate.log)"
  st_post_window_load_stop "$stop_s"
  st_log "the window-row case runs with no load (logs/window-row.log, window-row.json)"
  ST_SMALL_ADMIN="$admin_conninfo" timeout --signal=TERM --kill-after=30 "${window_s}s" \
    bun "$st_ts" window-row --admin-env ST_SMALL_ADMIN --fixture "$fixture_json" \
    --server-log "$baseline_log" --load-summary "$st_out/load/post-window/summary.json" \
    --out "$st_out/window-row.json" >"$st_out/logs/window-row.log" 2>&1 ||
    st_log "the window-row case ended in an error, was refused or reached its ${window_s} s bound (logs/window-row.log); the summary finds no window-row.json"
}

# st_meaning_cases BOUND: main's meaning vector cases against the serving server, under BOUND
# seconds, inside st_drive, whose locals it reads (short-transactions.ts meaning-cases,
# meaning-cases.json). The writer drives put the queue's token budget in debt (its rate from the
# stub's quota) and arm the stub's throttle for their own target's text (its URL, and its key,
# certificate and log in --work); the project-key fill's drive ran at the first boot
# (key-fill-drive.json). A failed case stops nothing: the summary judges the record. The cases'
# cold resets read and empty shared_buffers through pg_buffercache, which st_cache_state creates
# on the diagnostic's route and nothing creates on a meaning-only one, so it is created here first.
st_meaning_cases() {
  st_psql "$admin_conninfo" -c 'create extension if not exists pg_buffercache' ||
    st_die "could not create pg_buffercache for the meaning cases' cold resets in $database"
  ST_AGENT_TOKEN="$baseline_token" ST_SMALL_ADMIN="$admin_conninfo" \
    timeout --signal=TERM --kill-after=30 "${1}s" bun "$st_ts" meaning-cases \
    --url "$baseline_url" --token-env ST_AGENT_TOKEN --admin-env ST_SMALL_ADMIN \
    --fixture "$fixture_json" --server-log "$baseline_log" --min-ms-per-block "$min_ms_per_block" \
    --recipe-sh "$st_self" --postgres-control "$st_postgres_control" --postgres-data "$st_postgres_data" \
    --work "$st_work" --backup-ref "short-transactions-diagnostic-$(basename -- "$st_out")" \
    --lock-waits "$st_out/lock-waits.json" --tokens-per-minute "$st_tokens_per_minute" \
    --stub-url "https://127.0.0.1:$stub_port" \
    --key-fill-drive "$st_out/key-fill-drive.json" \
    --out "$st_out/meaning-cases.json" >"$st_out/logs/meaning-cases.log" 2>&1 ||
    st_log "the meaning vector cases ended in an error or at their ${1} s bound (logs/meaning-cases.log); the summary finds no meaning-cases.json"
}

# st_meaning_only: a meaning-only diagnostic after its first boot (drive --meaning-only), inside
# st_drive, whose locals it reads: the smoke stage of the meaning cases, with no window.
# The server boots again as the measured boot does (measured.log), and runs the recipe's load, under
# which the drive stops unless the storage reads no faster than production's, and the load cases,
# each failing path alone (st_meaning_load_cases). The drive then waits for the block-index tick to
# drain the window backlog the boot and the load left (short-transactions.ts window-backlog,
# window-backlog.json), since the window write's site waits for its comment's windows behind it.
# The three converted writers whose refusal no meaning case stages, the window write, the
# task-progress publish and the owner repair, are staged by the lock-wait phase's own drives of
# them (st_meaning_only_sites, lock-waits.json, under meaning_only_sites_s), so the liveness record
# covers every writer. Those
# drives read the activity, clock and lock samplers' live journals for their node-pause evidence,
# so the samplers run from just before the sites until they end (st_start_samplers); then the
# meaning cases and their writer drives run against the server alone, with no load or window
# sampler, under their bound (short-transactions.ts post-window-bounds). Then the server stops, the
# write capture comes off, the logs are kept, run.json records the boots and the cases' span, and
# the cases' summary (short-transactions.ts meaning-summary, meaning-summary.json), which counts
# for no check, decides the exit: 0 on a pass, 1 on a fail.
st_meaning_only() {
  local meaning_s sites_s verdict window_start post_window_start_us post_window_end_us lock_status=0
  bun "$st_ts" post-window-bounds --duration-s "$duration_s" >"$st_out/post-window-bounds.json" ||
    st_die "could not write the meaning cases' bound"
  meaning_s="$(bun "$st_ts" get --file "$st_out/post-window-bounds.json" --key meaning_cases_s)" ||
    st_die "could not read the meaning cases' bound"
  sites_s="$(bun "$st_ts" get --file "$st_out/post-window-bounds.json" --key meaning_only_sites_s)" ||
    st_die "could not read the meaning-only sites' bound"
  window_start="$(st_now_us)"
  st_log "the meaning-only run: the server boots again (log measured.log)"
  st_log_names["measured"]=measured.log
  st_reboot measured
  st_evidence_boot
  st_log "the meaning-only run's storage and load cases under the recipe's load (storage-gate-meaning-load.json, small-cases.json, window-row.json)"
  st_meaning_load_cases
  post_window_start_us="$(st_now_us)"
  st_write_boot_script "$st_work/second-boot.sh"
  st_log "the meaning-only run waits for the boot's block-index window backlog (logs/window-backlog.log, window-backlog.json)"
  ST_SMALL_ADMIN="$admin_conninfo" bun "$st_ts" window-backlog --admin-env ST_SMALL_ADMIN \
    --out "$st_out/window-backlog.json" >"$st_out/logs/window-backlog.log" 2>&1 ||
    st_log "the window backlog's reads ended in an error (logs/window-backlog.log)"
  st_start_samplers
  st_log "the meaning-only lock-wait sites: $st_meaning_only_sites (logs/lock-waits.log, lock-waits.json), within $sites_s s"
  ST_AGENT_TOKEN="$baseline_token" ST_LOCK_DATABASE="$admin_conninfo" ST_LOCK_STATS="$stats_conninfo" \
    ST_BOOT_LIB="$st_root/packages/envoy/scripts/lib-baseline.sh" \
    ST_BOOT_WORKSPACE="$baseline_workspace" ST_BOOT_WORK="$baseline_work" \
    ST_BOOT_TOKEN="$baseline_token" ST_BOOT_SIGNIN_KEY="$baseline_signin_key" \
    ST_BOOT_LISTEN_LIMIT="$baseline_listen_limit" ST_BOOT_EXTRA_ENV="$BASELINE_EXTRA_ENV" \
    ST_BOOT_BINARY="$baseline_binary" ST_BOOT_DATABASE_URL="$baseline_database_url" \
    st_lock_wait_phase "$sites_s" bun "$st_ts" lock-waits --arm head --url "$baseline_url" --token-env ST_AGENT_TOKEN \
    --database-env ST_LOCK_DATABASE --stats-env ST_LOCK_STATS --inputs "$st_out/inputs.json" \
    --fixture "$fixture_json" --capture "$st_out/capture.json" --out "$st_out/lock-waits.json" \
    --boot-script "$st_work/second-boot.sh" --phase-limit-s "$sites_s" \
    --diagnostic true --witness-sites "$st_meaning_only_sites"
  st_stop_samplers
  st_log "the meaning-only lock-wait sites exited $lock_status (logs/lock-waits.log, lock-waits.json)"
  st_log "the meaning vector cases run alone (logs/meaning-cases.log, meaning-cases.json)"
  st_meaning_cases "$meaning_s"
  post_window_end_us="$(st_now_us)"
  baseline_stop_server
  st_capture_remove
  st_keep_run_logs
  local manifest=(
    "meaning_only:b=true"
    "server_commit:s=$commit"
    "server_binary_sha256:s=$server_binary_sha256"
    "recipe_commit:s=$(git -C "$st_root" rev-parse HEAD 2>/dev/null || printf 'none')"
    "fixture:s=$fixture"
    "fixture_fingerprint:s=$fingerprint"
    "database:s=$database"
    "database_identity:json=$st_out/database-identity.json"
    "boot1_start_us:n=$boot1_start"
    "window_start_us:n=$window_start"
    "post_window_start_us:n=$post_window_start_us"
    "post_window_end_us:n=$post_window_end_us"
    "fill_limit_s:n=$fill_limit"
    "fills:json=$st_out/fills.json"
    "logs.boot1:s=logs/boot1.log"
    "logs.measured:s=logs/measured.log"
    "logs.stub:s=logs/stub-embed.log"
    "stub_loadgen.binary_sha256:s=$(st_sha256 "$stub_loadgen")"
    "stub_loadgen.commit:s=$stub_loadgen_commit"
    "inputs:json=$st_out/inputs.json"
    "meaning_only_sites:s=$st_meaning_only_sites"
    "lock_waits_status:n=$lock_status"
  )
  [[ -z "$match_manifest" ]] || manifest+=("match_manifest:s=match-manifest.json")
  bun "$st_ts" manifest --out "$st_out/run.json" -- "${manifest[@]}" || st_die "could not write run.json"
  bun "$st_ts" meaning-summary --run "$st_out" --out "$st_out/meaning-summary.json" || :
  verdict="$(bun "$st_ts" get --file "$st_out/meaning-summary.json" --key verdict 2>/dev/null)" ||
    st_die "could not write the meaning-only summary"
  st_log "run $st_out: a meaning-only diagnostic, counted for no check: $verdict (meaning-summary.json)"
  [[ "$verdict" == pass ]] && return 0
  return 1
}

# st_comment_list_speed: a diagnostic's timing of the warm comment-list read at the head's server
# and at main's, inside st_drive, whose locals it reads, once the measured server has stopped and
# the write capture is off, so its reads and the comments it writes fall in no judged span and on
# no capture (short-transactions.ts comment-list-speed, comment-list-speed.json). Both servers are
# booted through the second boots' program on the run's database: this drive's binary and main's
# (--main-server-binary, built from --main-server-commit). Their logs, comment-list-head.log and
# comment-list-main.log, are neither R3 sources nor boots of the server under test. A drive given
# no main build records nothing, and the summary names the measurement missing; the summary
# reports it and counts it for nothing, so a failure here stops nothing.
st_comment_list_speed() {
  local limit name
  if [[ -z "$main_binary" ]]; then
    st_log "no --main-server-binary: the comment-list read is not timed against main (the summary names it missing)"
    return 0
  fi
  limit="$(bun "$st_ts" get --file "$st_out/post-window-bounds.json" --key comment_list_s)" ||
    st_die "could not read the comment-list measurement's bound"
  [[ -f "$st_work/second-boot.sh" ]] || st_write_boot_script "$st_work/second-boot.sh"
  st_log "the comment-list read is timed at the head's server and at main's (logs/comment-list-speed.log, comment-list-speed.json)"
  ST_AGENT_TOKEN="$baseline_token" ST_SPEED_ADMIN="$admin_conninfo" ST_SPEED_STATS="$stats_conninfo" \
    ST_BOOT_LIB="$st_root/packages/envoy/scripts/lib-baseline.sh" \
    ST_BOOT_WORKSPACE="$baseline_workspace" ST_BOOT_WORK="$baseline_work" \
    ST_BOOT_TOKEN="$baseline_token" ST_BOOT_SIGNIN_KEY="$baseline_signin_key" \
    ST_BOOT_LISTEN_LIMIT="$baseline_listen_limit" ST_BOOT_EXTRA_ENV="$BASELINE_EXTRA_ENV" \
    ST_BOOT_BINARY="$baseline_binary" ST_BOOT_DATABASE_URL="$baseline_database_url" \
    timeout --signal=TERM --kill-after=60 "${limit}s" bun "$st_ts" comment-list-speed \
    --boot-script "$st_work/second-boot.sh" --head-commit "$commit" \
    --main-binary "$main_binary" --main-commit "$main_commit" --token-env ST_AGENT_TOKEN \
    --admin-env ST_SPEED_ADMIN --stats-env ST_SPEED_STATS --database "$database" \
    --fixture "$fixture_json" --out "$st_out/comment-list-speed.json" \
    >"$st_out/logs/comment-list-speed.log" 2>&1 ||
    st_log "the comment-list measurement fell short, failed or reached its ${limit} s bound (logs/comment-list-speed.log); the summary names what it lacks"
  for name in comment-list-head comment-list-main; do
    [[ ! -f "$baseline_work/logs/$name.log" ]] || cp "$baseline_work/logs/$name.log" "$st_out/logs/$name.log" ||
      st_die "could not keep logs/$name.log"
  done
}

# st_r3_drive_readings READER COLD_FROM COLD_TO FROM TO [POST_FROM POST_TO]: records every
# serving-process log as an R3 source, including boots preserved before retries, even if its
# observer start is missing. A command log becomes a source only when it contains an observer
# start. Other command logs are recorded as "no R3 observer", not submitted to R3, and remain
# subject to the site's own witness. r3-sources.json records each source's kind and every excluded
# command log. If READER is empty, record the inventory without running the readings; otherwise
# read each span as JSON and text, and a diagnostic's cases after the window (POST_FROM to POST_TO)
# as r3-post-window.
st_r3_drive_readings() {
  local reader=$1 cold_from=$2 cold_to=$3 from=$4 to=$5 post_from=${6:-} post_to=${7:-} log status
  local serving="$st_work/r3-serving.list" commands="$st_work/r3-commands.list"
  local unobserved="$st_work/r3-unobserved-commands.list"
  local r3_logs=("$st_out/logs/boot1.log" "$st_out/logs/measured.log")
  printf '%s\n' logs/boot1.log logs/measured.log >"$serving" || st_die "could not record serving R3 sources"
  : >"$commands" || st_die "could not record command R3 sources"
  : >"$unobserved" || st_die "could not record commands with no R3 observer"
  for log in "$st_out"/logs/boot-*.log; do
    [[ -f "$log" ]] || continue
    r3_logs+=("$log")
    printf 'logs/%s\n' "${log##*/}" >>"$serving" || st_die "could not record serving R3 source $log"
  done
  for log in "$st_out"/logs/command-*.log; do
    [[ -f "$log" ]] || continue
    status=0
    grep -Eq '(^|[[:space:]])msg="dispatch: transaction observer started"|"msg"[[:space:]]*:[[:space:]]*"dispatch: transaction observer started"' "$log" || status=$?
    case "$status" in
      0)
        r3_logs+=("$log")
        printf 'logs/%s\n' "${log##*/}" >>"$commands" || st_die "could not record command R3 source $log"
        ;;
      1) printf 'logs/%s\n' "${log##*/}" >>"$unobserved" || st_die "could not record command with no R3 observer $log" ;;
      *) st_die "could not read command observer evidence $log" ;;
    esac
  done
  bun "$st_ts" manifest --out "$st_out/r3-sources.json" -- \
    "sources.serving:lines=$serving" "sources.command:lines=$commands" \
    "not_sources.command:lines=$unobserved" "not_sources.reason:s=no R3 observer" ||
    st_die "could not write R3 source inventory"
  [[ -n "$reader" ]] || return 0
  st_r3_reading "$reader" r3-cold "$cold_from" "$cold_to" "${r3_logs[@]}"
  st_r3_reading "$reader" r3 "$from" "$to" "${r3_logs[@]}"
  [[ -z "$post_to" ]] || st_r3_reading "$reader" r3-post-window "$post_from" "$post_to" "${r3_logs[@]}"
}

# st_cold_window: a cold case's window, inside st_drive, whose locals it reads and sets. The measured
# boot and the cold phase's load run as a drive's. The measured load then runs in the background,
# from before the stop through the start and on for the inputs' load span after the client release
# (its --until file), so requests are in flight across the event (Verification v34). --event-at-s
# seconds into it PostgreSQL stops: cleanly, with a shutdown checkpoint, for restart (pg_ctl stop
# -m fast); with none for failover (-m immediate), as a crashed primary leaves its disk to the node
# that takes over, once a backend of the Dispatch role runs a read (await-read.json), so the crash
# cuts one in flight. With the cluster stopped, page-cache drops every file of its data directory
# from the page cache and reads the residency left (residency.json); PostgreSQL then starts on the
# same data directory, and the start's log lines of the shutdown it found and the recovery it ran
# are kept (recovery.txt). A barrier keeps every client out of the new start until it releases
# them: the failover's after its isolated snapshot (recovery-snapshot.json), the restart's after one
# session of its own has connected (restart-admission.json). Dispatch keeps running, with no restart
# and no step of the recipe's: its connections fail and it reconnects, which /healthz's db shows.
# pg_stat_statements and shared_buffers' state are read at the start and at the measured load's
# end, so the window after the start has a pair of reads of its own; R3 reads the window from the
# start to the tail. Once the server has stopped, every write the load got a success answer for is
# read back (acknowledged-writes.json). As in a drive, pg_stat_statements is also read before the
# measured boot (statements-cold-start.json) and nothing resets it, so the cold phase's statements
# are the difference from that read to the one at the start. A control boots through
# st_control_boot, whose first boot under the role's limit is a window of its own.
st_cold_window() {
  local case_data="$st_case_dir/data" mode=fast
  [[ "$st_case" == restart ]] || mode=immediate
  # st_postgres_setup_record read the served data directory on the same administrative DSN, and
  # nothing has restarted PostgreSQL since.
  [[ "$(cd "$st_postgres_data" && pwd -P)" == "$(cd "$case_data" && pwd -P)" ]] ||
    st_refuse "the administrative DSN's cluster serves $st_postgres_data, not --dir's $case_data"
  st_cache_state "$admin_conninfo" cold-start
  st_statements "$stats_conninfo" "$database" "$st_out/statements-cold-start.json"
  window_start="$(st_now_us)"
  st_log "the window starts: the server boots again (log measured.log)"
  st_log_names["measured"]=measured.log
  if [[ "$expect" == control ]]; then
    st_control_boot
  else
    st_timer_mark cold start
    st_reboot measured
  fi
  st_evidence_boot
  st_log "the cold phase: the load runs for ${cold_s} s once the server listens"
  ST_AGENT_TOKEN="$baseline_token" bun "$st_ts" load --url "$baseline_url" --token-env ST_AGENT_TOKEN \
    --inputs "$st_out/inputs.json" --fixture "$fixture_json" --phase cold --out "$st_out/load/cold" ||
    st_die "the cold phase's load failed"
  # shellcheck disable=SC2178 # a scalar local to this function; the array of that name is st_drive_window's own local
  local load_until="$st_work/load.until"
  st_log "the measured load runs; PostgreSQL stops after ${st_event_at} s (logs/load-measured.log)"
  # shellcheck disable=SC2128 # load_until is this function's scalar
  ST_AGENT_TOKEN="$baseline_token" bun "$st_ts" load --url "$baseline_url" --token-env ST_AGENT_TOKEN \
    --inputs "$st_out/inputs.json" --fixture "$fixture_json" --phase measured \
    --revisions "$st_out/load/cold/summary.json" --out "$st_out/load/measured" \
    --until "$load_until" >"$st_out/logs/load-measured.log" 2>&1 &
  st_load_pid=$!
  sleep "$st_event_at"
  kill -0 "$st_load_pid" 2>/dev/null ||
    st_die "the measured load ended before the stop (logs/load-measured.log): $(tail -n 5 "$st_out/logs/load-measured.log")"
  # The barrier that keeps the window's pair of statement reads whole: the stub embedder stops
  # answering (SIGSTOP) before the stop and answers again only after the baseline read below. An
  # embedding commit needs its vectors, and Dispatch waits for them outside any transaction, so no
  # embedding write lands before that read, while the sampler and R3 observe from PostgreSQL's
  # readiness on. The drain (commit-drain) waits until a pass that took its vectors before the pause
  # has committed them, so the read before the stop counts every commit before the baseline.
  kill -STOP "$st_stub_pid" || st_die "could not pause the stub embedder"
  st_stub_paused=1
  embedder_paused_us="$(st_now_us)"
  ST_DRAIN_DATABASE="$stats_conninfo" bun "$st_ts" commit-drain --database-env ST_DRAIN_DATABASE \
    --database "$database" --quiet-ms "$st_drain_quiet_ms" --limit-s "$st_drain_limit_s" \
    --out "$st_out/commit-drain.json" >"$st_out/logs/commit-drain.log" 2>&1 ||
    st_log "the embedding commit had not stopped ${st_drain_limit_s} s after the stub embedder's pause (commit-drain.json): a commit can land after the read before the stop, which the analysis refuses"
  local restart_settings before_log after_log oid
  restart_settings="$(st_restart_settings)" || st_die "could not read the settings the stopped server runs with"
  before_log="$(st_admin_psql -tAc 'select pg_current_logfile()')" || before_log=""
  local before_log_size=0 before_log_inode=""
  if [[ -n "$before_log" && -f "$before_log" ]]; then
    before_log_size="$(stat -c %s "$before_log")"
    before_log_inode="$(stat -c %i "$before_log")"
  fi
  oid="$(st_admin_psql -tA -v name="$database" <<<"select oid from pg_database where datname = :'name'")" ||
    st_die "could not read the oid of $database"
  st_psql "$admin_conninfo" -tA >"$st_work/relations.json" <<'SQL' ||
select coalesce(json_agg(json_build_object('relation', c.relname, 'filenode', pg_relation_filenode(c.oid)::text)), '[]')
  from pg_class c
 where c.oid = 'embeddings'::regclass
    or c.oid in (select indexrelid from pg_index where indrelid = 'embeddings'::regclass)
    or c.oid = 'document_search'::regclass
    or c.oid in (select indexrelid from pg_index where indrelid = 'document_search'::regclass);
SQL
    st_die "could not read the filenodes of embeddings and its indexes"
  st_statements "$stats_conninfo" "$database" "$st_out/statements-before-stop.json"
  # The barrier that keeps every client out of the new start: HBA rules that admit only a private
  # role, written before the stop and read by the start (short-transactions.ts recovery-barrier).
  # The failover's barrier holds while its isolated snapshot reads the recovered buffers. The
  # restart's (--kind restart) changes no setting and holds while one session of that role connects
  # and builds its catalog caches; until its release the samplers are refused as every client is,
  # so no client reaches the new start before they can, and the start side of the outage is judged
  # from the release.
  st_barrier_state="$st_work/recovery-barrier.json"
  printf '%s\0%s\0' "$admin_conninfo" "$st_conninfo" >"$st_work/recovery-credentials"
  chmod 600 "$st_work/recovery-credentials"
  if [[ "$st_case" == failover ]]; then
    st_pg barrier "$st_work/recovery-credentials" --action prepare --database-env ST_RECOVERY_DATABASE \
      --app-database-env ST_RECOVERY_APP --data "$case_data" --state "$st_barrier_state" \
      --out "$st_out/recovery-snapshot.json" >"$st_out/logs/recovery-barrier.log" 2>&1 ||
      st_die "the isolated recovery barrier could not be prepared"
  else
    st_pg barrier "$st_work/recovery-credentials" --kind restart --action prepare \
      --database-env ST_RECOVERY_DATABASE --app-database-env ST_RECOVERY_APP --data "$case_data" \
      --state "$st_barrier_state" --out "$st_out/restart-admission.json" \
      >"$st_out/logs/restart-admission.log" 2>&1 ||
      st_die "the restart's admission barrier could not be prepared: $(tail -n 5 "$st_out/logs/restart-admission.log")"
  fi
  st_log "PostgreSQL stops (pg_ctl stop -m $mode) under the load"
  st_timer_mark cold end
  if [[ "$st_case" == failover ]]; then
    ST_AWAIT_DATABASE="$admin_conninfo" bun "$st_ts" await-read --database-env ST_AWAIT_DATABASE \
      --database "$database" --role "$st_app_role" --limit-s 120 --out "$st_out/await-read.json" \
      >"$st_out/logs/await-read.log" 2>&1 ||
      st_log "no read of the Dispatch role ran within 120 s (await-read.json): the stop comes with none awaited, and the analysis judges what the crash cut"
  fi
  ! kill -0 "$baseline_pid" 2>/dev/null || server_pid_at_stop=$baseline_pid
  stop_us="$(st_now_us)"
  st_pg ctl "$st_case_pgbin" -D "$case_data" -m "$mode" -w -t 600 stop >"$st_out/logs/pg-stop.log" 2>&1 ||
    st_die "PostgreSQL did not stop: $(tail -n 5 "$st_out/logs/pg-stop.log")"
  stopped_us="$(st_now_us)"
  st_log "every file of $case_data dropped from the page cache, its residency read with mincore (residency.json)"
  st_pg page-cache --data "$case_data" --database-oid "$oid" --relations "$st_work/relations.json" \
    --out "$st_out/residency.json" ||
    st_log "the page-cache write-back or hint failed on a file or found the database empty (residency.json): the analysis keeps the case incomplete"
  st_pg ctl "$st_case_pgbin" -D "$case_data" -l "$st_case_dir/postmaster.log" -w -t 900 \
    -o "$restart_settings" start \
    >"$st_out/logs/pg-start.log" 2>&1 ||
    st_die "PostgreSQL did not start: $(tail -n 20 "$st_case_dir/postmaster.log")"
  if [[ "$st_case" == failover ]]; then
    st_pg barrier none --action snapshot --state "$st_barrier_state" \
      --out "$st_out/recovery-snapshot.json" >>"$st_out/logs/recovery-barrier.log" 2>&1 ||
      st_die "the post-recovery buffer snapshot was not isolated"
    st_pg barrier none --action release --state "$st_barrier_state" \
      --out "$st_out/recovery-snapshot.json" >>"$st_out/logs/recovery-barrier.log" 2>&1 ||
      st_die "the recovery barrier did not restore the original auth/config"
    local recovery_keys
    recovery_keys="$(bun "$st_ts" get --file "$st_out/recovery-snapshot.json" \
      --keys postmaster_start_us,recovery_ready_us,statements_started_us,client_release_us)" ||
      st_die "could not read the recovery snapshot's boundaries"
    { read -r postmaster_start_us; read -r ready_us; read -r statements_start_us; read -r client_release_us; } <<<"$recovery_keys"
    st_timer_mark failover start
  else
    # The admission session connects as the private role, records what restart-admission.json
    # holds, and releases every client; the reads below all run after that release.
    st_pg barrier none --kind restart --action admit --state "$st_barrier_state" \
      --out "$st_out/restart-admission.json" >>"$st_out/logs/restart-admission.log" 2>&1 ||
      st_die "the restart's admission barrier did not release the clients and restore the original auth/config: $(tail -n 5 "$st_out/logs/restart-admission.log")"
    client_release_us="$(bun "$st_ts" get --file "$st_out/restart-admission.json" --keys client_release_us)" ||
      st_die "could not read the restart's client release"
    postmaster_start_us="$(st_admin_psql -tAc 'select (extract(epoch from pg_postmaster_start_time()) * 1000000)::bigint')" ||
      st_die "could not read PostgreSQL's start time"
    st_timer_mark restart start
  fi
  # Restart retains its no-row prime, whose planning can read index metadata.
  # Failover preserves the actual isolated pre-prime counter row and performs no prime:
  # a missing row is a real collection gap, never replaced with fabricated zero counters.
  primed_calls=0
  if [[ "$st_case" == failover ]]; then
    printf '%s\n' '{"primed":false,"not_run":true,"reason":"no priming or planning warm-up in the emulated failover"}' \
      >"$st_out/prime.json"
  elif ST_PRIME_DATABASE="$st_conninfo" bun "$st_ts" prime --database-env ST_PRIME_DATABASE \
    --statements "$st_out/statements-before-stop.json" --out "$st_out/prime.json" >"$st_out/logs/prime.log" 2>&1; then
    primed_calls=1
  else
    st_log "the embedding commit's entry was not primed (prime.json): the window's pair stands on the entry as the start left it"
  fi
  # statements_start_us and embedder_resumed_us are read on the server's clock, as the failover's
  # snapshot records its read: the analysis orders them against each other and against the
  # server's own times, and the runner's date has read hundreds of milliseconds away from that
  # clock across the restart.
  if [[ "$st_case" != failover ]]; then
    st_statements "$stats_conninfo" "$database" "$st_out/statements-measured-start.json"
    statements_start_us=$st_statements_read_us
  fi
  st_cache_state "$admin_conninfo" measured-start
  kill -CONT "$st_stub_pid" || st_die "could not resume the stub embedder"
  st_stub_paused=""
  embedder_resumed_us="$(st_admin_psql -tAc 'select (extract(epoch from clock_timestamp()) * 1000000)::bigint')" ||
    st_die "could not read the server's clock after resuming the stub embedder"
  after_log="$(st_admin_psql -tAc 'select pg_current_logfile()')" || after_log=""
  if [[ -n "$after_log" && -r "$after_log" ]]; then
    # The startup process's own lines: the shutdown it found, the recovery it ran and when it began
    # to accept connections; the refusals of clients that connected before then are left out.
    local recovery_offset=1
    if [[ "$after_log" == "$before_log" && "$(stat -c %i "$after_log")" == "$before_log_inode" &&
      "$(stat -c %s "$after_log")" -ge "$before_log_size" ]]; then
      recovery_offset=$((before_log_size + 1))
    fi
    tail -c "+$recovery_offset" "$after_log" |
      grep -E 'LOG: +(database system (was|is ready)|redo |checkpoint (starting|complete): end-of-recovery)' \
        >"$st_out/recovery.txt" || true
  else
    st_log "the new start's log is not readable here ('$after_log'): the case keeps no recovery lines"
  fi
  # No client transaction can begin before PostgreSQL accepts connections: the log's line of it
  # (log_line_prefix's %m, milliseconds) bounds the window's first sample gap, and where the line
  # is missing the postmaster's start does, a wider bound.
  local ready_line=""
  [[ ! -f "$st_out/recovery.txt" ]] ||
    ready_line="$(grep 'database system is ready to accept connections' "$st_out/recovery.txt" | tail -n 1 || true)"
  ready_us="$postmaster_start_us"
  if [[ -n "$ready_line" ]]; then
    # %m is "YYYY-MM-DD HH:MM:SS.mmm UTC"; the milliseconds are added apart, since not every date
    # takes %N's width with -d.
    local stamp="${ready_line%% UTC*}"
    if [[ "$stamp" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}\ [0-9]{2}:[0-9]{2}:[0-9]{2}\.([0-9]{3})$ ]]; then
      local seconds
      seconds="$(date -u -d "${stamp%.*} UTC" +%s)" &&
        ready_us=$((seconds * 1000000 + 10#${BASH_REMATCH[1]} * 1000))
    fi
  fi
  st_log "waiting for Dispatch to reach its database again, within ${st_reconnect_limit} s"
  local waited=0 health=""
  until health="$(curl -fsS --max-time 5 "$baseline_url/healthz" 2>/dev/null)" && [[ "$health" == *'"db":true'* ]]; do
    kill -0 "$baseline_pid" 2>/dev/null || st_die "the server exited after PostgreSQL's start"
    [[ "$waited" -lt $((st_reconnect_limit * 5)) ]] ||
      st_die "Dispatch did not reach its database within ${st_reconnect_limit} s of PostgreSQL's start"
    sleep 0.2
    waited=$((waited + 1))
  done
  reconnected_us="$(st_now_us)"
  # The load goes on for the inputs' load span after the client release, then stops at its --until
  # file; client_release_us is the runner's clock, as st_now_us is.
  local until_us=$((client_release_us + duration_s * 1000000)) now_us
  now_us="$(st_now_us)"
  ((until_us <= now_us)) || sleep "$(((until_us - now_us + 999999) / 1000000))"
  # shellcheck disable=SC2128 # load_until is this function's scalar
  : >"$load_until" || st_die "could not end the measured load ($load_until)"
  load_until_us="$(st_now_us)"
  local load_status=0
  wait "$st_load_pid" || load_status=$?
  st_load_pid=""
  [[ "$load_status" -eq 0 ]] || st_die "the measured load failed: $(tail -n 5 "$st_out/logs/load-measured.log")"
  st_statements "$stats_conninfo" "$database" "$st_out/statements-measured-end.json"
  st_cache_state "$admin_conninfo" measured-end
  local load_keys
  load_keys="$(bun "$st_ts" get --file "$st_out/load/cold/summary.json" --keys load_start_us,load_end_us)" ||
    st_die "could not read the cold phase's load summary"
  { read -r cold_load_start_us; read -r cold_load_end_us; } <<<"$load_keys"
  load_keys="$(bun "$st_ts" get --file "$st_out/load/measured/summary.json" --keys load_start_us,load_end_us)" ||
    st_die "could not read the measured load's summary"
  { read -r load_start_us; read -r load_end_us; } <<<"$load_keys"
  sleep "$st_tail_s"
  st_statements "$stats_conninfo" "$database" "$st_out/statements.json"
  st_spans_wait
  st_timer_mark "$st_case" end
  sleep "$st_settle_s"
  st_stop_samplers
  ! kill -0 "$baseline_pid" 2>/dev/null || server_pid_at_end=$baseline_pid
  baseline_stop_server
  st_copy_server_logs
  ST_ACK_DATABASE="$admin_conninfo" bun "$st_ts" acknowledged-writes --database-env ST_ACK_DATABASE \
    --requests "$st_out/load/measured/requests.ndjson.gz" --fixture "$fixture_json" \
    --stop-us "$stop_us" --out "$st_out/acknowledged-writes.json" \
    >"$st_out/logs/acknowledged-writes.log" 2>&1 ||
    st_log "the acknowledged writes were not read back (logs/acknowledged-writes.log): the analysis keeps the case incomplete"
  st_rollback_rows "$admin_conninfo"
  st_stop_pid "$st_stub_pid"
  st_stub_pid=""
  cp "$st_work/stub-embed.log" "$st_out/logs/stub-embed.log"
  [[ -z "$before_log" || ! -r "$before_log" ]] || cp "$before_log" "$st_out/logs/postgresql-before.log"
  [[ -z "$after_log" || ! -r "$after_log" ]] || cp "$after_log" "$st_out/logs/postgresql.log"
  # R3 over the measured boot's log: r3-cold.json from its observer's start to PostgreSQL's start,
  # through the stop, and r3.json from PostgreSQL's start to the tail, the window the case decides on.
  # r3.json starts at the new postmaster's start to its microsecond (pg_postmaster_start_time()):
  # a span from that start's whole second would take in the outage's records from before it. It
  # ends at the window's close to the microsecond, the close the analysis takes (windowEndUs).
  local observed cold_from cold_to measured_from to
  observed="$(sed -n '/msg="dispatch: transaction observer started"/{s/^time=\([^ ]*\) .*/\1/p;q;}' "$st_out/logs/measured.log")"
  cold_from="${observed:-$(date -u -d "@$((window_start / 1000000))" +%Y-%m-%dT%H:%M:%SZ)}"
  cold_to="$(date -u -d "@$(((postmaster_start_us / 1000000) + 1))" +%Y-%m-%dT%H:%M:%SZ)"
  measured_from="$(st_rfc3339_us "$postmaster_start_us")"
  to="$(st_rfc3339_us "$((load_end_us + st_tail_s * 1000000))")"
  st_r3_drive_readings "$r3" "$cold_from" "$cold_to" "$measured_from" "$to"
}

# st_role_timer ACTION WINDOW: makes the Dispatch role's defaults again (set), resets them (reset)
# or ends every backend of the role and waits until none is listed (replace), into role-timer.json
# (short-transactions.ts role-timer), inside st_drive, whose locals it reads.
st_role_timer() {
  local timeout=()
  [[ "$1" != set ]] || timeout=(--timeout-ms 5000)
  ST_TIMER_DATABASE="$admin_conninfo" bun "$st_ts" role-timer --action "$1" --database-env ST_TIMER_DATABASE \
    --role "$st_app_role" --window "$2" "${timeout[@]}" --record "$st_out/role-timer.json" \
    >>"$st_out/logs/role-timer.log" 2>&1 ||
    st_die "role-timer --action $1 failed for the Dispatch role: $(tail -n 1 "$st_out/logs/role-timer.log")"
}

# st_control_boot: a cold control's measured boot, inside st_cold_window, whose locals it reads and
# sets. Its first boot runs under the role's 5 s limit, as st_timer_setup made it (logs/boot-cut.log,
# the window "boot"). Main 31c43bc4's boot runs the decisions step's backfill in one transaction past
# 5 s on the fixture, which the limit cuts (25P04) before the server listens: that cut is the base's
# evidence, and the run goes on. The role's defaults are reset, the measured boot ends its backfill
# uncut, and once it listens the defaults are made again and every backend of the role is ended, so
# each one serving the cold window logs in after that making (role-timer.json, run.json's
# cold_case.control_boot). A boot that listens under the limit is stopped, and the measured boot
# runs under the same defaults. The first boot runs in a subshell, since lib-baseline.sh exits on
# a server that exits before it listens.
st_control_boot() {
  local status=0 attempt="$st_work/boot-cut.pid" waited=0 health=""
  st_timer_mark boot start
  (st_reboot boot-cut && printf '%s\n' "$baseline_pid" >"$attempt") || status=$?
  control_boot_cut=false
  if [[ "$status" -eq 0 ]]; then
    st_stop_pid "$(<"$attempt")"
  elif grep -q 'SQLSTATE 25P04' "$baseline_work/logs/boot-cut.log"; then
    control_boot_cut=true
  else
    st_die "the control's boot exited before it listened, and no limit of the role's cut it (logs/boot-cut.log): $(tail -n 5 "$baseline_work/logs/boot-cut.log")"
  fi
  control_boot_exited_us="$(st_now_us)"
  st_timer_mark boot end
  if [[ "$control_boot_cut" == true ]]; then
    st_log "the role's limit cut the control's boot (logs/boot-cut.log): the defaults are reset, and the measured boot ends its backfill uncut"
    st_role_timer reset boot
    control_boot_measured_us="$(st_now_us)"
    st_reboot measured
    control_boot_listened_us="$(st_now_us)"
    st_role_timer set cold
    st_role_timer replace cold
    until health="$(curl -fsS --max-time 5 "$baseline_url/healthz" 2>/dev/null)" && [[ "$health" == *'"db":true'* ]]; do
      kill -0 "$baseline_pid" 2>/dev/null || st_die "the control's server exited once the role's backends were ended"
      ((waited++ < 300)) || st_die "the control's server did not reach its database within 60 s of the role's backends' end"
      sleep 0.2
    done
    control_boot_cold_from_us="$(st_now_us)"
    st_timer_mark cold start
  else
    control_boot_cold_from_us="$(st_now_us)"
    st_timer_mark cold start
    st_reboot measured
  fi
}

# st_restart_settings prints the -c options the start after a cold case's stop passes: the sizes,
# the I/O settings and track_commit_timestamp the stopped server runs with, which postgres-start
# set on its command line, so the cluster's own files cannot change them across the event.
st_restart_settings() {
  local shared_buffers maintenance_work_mem others
  shared_buffers="$(st_admin_psql -tAc 'show shared_buffers')" || return 1
  maintenance_work_mem="$(st_admin_psql -tAc 'show maintenance_work_mem')" || return 1
  others="$(st_admin_psql -tAc "select string_agg(format('-c %s=%s', name, current_setting(name)), ' ' order by name) from pg_settings where name in ('io_method', 'io_workers', 'effective_io_concurrency', 'maintenance_io_concurrency', 'io_combine_limit', 'track_commit_timestamp')")" ||
    return 1
  printf '%s\n' "-c shared_buffers=$shared_buffers -c maintenance_work_mem=$maintenance_work_mem $others"
}

# st_cold_case: a cold case (packages/envoy/loadtest/README.md, "The cold cases"): its own flags,
# then drive's, whose preparation, first boot, sampler and analysis it runs with st_cold_window as
# the window. --dir is the directory postgres-start or restore made, whose cluster the DSNs name.
st_cold_case() {
  local args=()
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --case) st_case=${2:-}; st_value "$1" "$st_case"; shift 2 ;;
      --pgbin) st_case_pgbin=${2:-}; st_value "$1" "$st_case_pgbin"; shift 2 ;;
      --dir) st_case_dir=${2:-}; st_value "$1" "$st_case_dir"; shift 2 ;;
      --event-at-s) st_event_at=${2:-}; st_value "$1" "$st_event_at"; shift 2 ;;
      --reconnect-limit) st_reconnect_limit=${2:-}; st_value "$1" "$st_reconnect_limit"; shift 2 ;;
      --natsd-binary | --listener-binary | --oidc-issuer-binary | --fixture-buckets-binary | --lock-waits)
        st_refuse "cold-case runs no lock-wait phase and takes no $1" ;;
      *) args+=("$1"); shift ;;
    esac
  done
  [[ "$st_case" == restart || "$st_case" == failover ]] || st_refuse "cold-case needs --case restart or --case failover"
  [[ -n "$st_case_pgbin" && -n "$st_case_dir" ]] ||
    st_refuse "cold-case needs --pgbin and --dir: PostgreSQL's bin directory and the directory postgres-start or restore made"
  st_executable --pgbin "$st_case_pgbin/pg_ctl"
  [[ -f "$st_case_dir/data/postmaster.pid" ]] || st_refuse "--dir $st_case_dir holds no running cluster (data/postmaster.pid)"
  st_positive --event-at-s "$st_event_at"
  st_positive --reconnect-limit "$st_reconnect_limit"
  st_drive "${args[@]}"
}

# --- analyze ---------------------------------------------------------------------------------------

st_analyze() {
  local run_dir="" expect=none fixes="" production_io="" compared=""
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --run) run_dir=${2:-}; st_value "$1" "$run_dir"; shift 2 ;;
      --expect) expect=${2:-}; st_value "$1" "$expect"; shift 2 ;;
      --historical-fixes) fixes=${2:-}; st_value "$1" "$fixes"; shift 2 ;;
      --production-io) production_io=${2:-}; st_value "$1" "$production_io"; shift 2 ;;
      --compared-run) compared=${2:-}; st_value "$1" "$compared"; shift 2 ;;
      --meaning-catalog) st_refuse "analyze reads only the run's own meaning catalog, whose sha256 run.json records; --meaning-catalog is refused" ;;
      *) st_refuse "analyze does not take $1" ;;
    esac
  done
  [[ -n "$run_dir" ]] || st_refuse "analyze needs --run"
  require_commands bun
  local analyze_args=(--run "$run_dir" --expect "$expect")
  [[ -z "$fixes" ]] || analyze_args+=(--historical-fixes "$fixes")
  [[ -z "$production_io" ]] || analyze_args+=(--production-io "$production_io")
  [[ -z "$compared" ]] || analyze_args+=(--compared-run "$compared")
  exec bun "$st_ts" analyze "${analyze_args[@]}"
}

st_command="${1:-}"
[[ $# -eq 0 ]] || shift
# --postgres-control is common to commands that use PostgreSQL. The supervisor invokes them
# without the flag in its own container; the drive retains it for cold-case and boundary reads.
st_args=()
while [[ $# -gt 0 ]]; do
  if [[ "$1" == --postgres-control ]]; then
    st_postgres_control="${2:-}"
    st_value "$1" "$st_postgres_control"
    shift 2
  else
    st_args+=("$1")
    shift
  fi
done
set -- "${st_args[@]}"
if [[ -n "$st_postgres_control" ]]; then
  case "$st_command" in
    restore | checkpoint | postgres-start | postgres-stop | postgres-act)
      st_postgres_request "$st_postgres_control" "$st_command" "$@"
      exit $?
      ;;
  esac
fi
case "$st_command" in
  postgres-serve) st_postgres_serve "$@" ;;
  postgres-act) st_postgres_act "$@" ;;
  postgres-start) st_postgres_start "$@" ;;
  postgres-stop) st_postgres_stop "$@" ;;
  fixture) st_fixture "$@" ;;
  checkpoint) st_checkpoint "$@" ;;
  restore) st_restore "$@" ;;
  stage-meaning-graph) st_stage_meaning_graph "$@" ;;
  stage-author-nodes) st_stage_author_nodes "$@" ;;
  stage-legion-facts) st_stage_legion_facts "$@" ;;
  drive) st_drive "$@" ;;
  cold-case) st_cold_case "$@" ;;
  analyze) st_analyze "$@" ;;
  -h | --help | help)
    usage
    exit 0
    ;;
  *) st_refuse "unknown command '${st_command}'" ;;
esac
