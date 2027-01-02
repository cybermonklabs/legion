#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'usage: %s --base <commit> --head <commit> [--scale <f>] [--large | --repair]\n' "$0" >&2
  printf '       %s --registration-check <database url>\n' "$0" >&2
  printf 'Both commits serve GET and POST /api/v2/artifacts.\n' >&2
  exit 2
}

base=''
head=''
scale=1
large=0
repair=0
registration_url=''
while (($# > 0)); do
  case "$1" in
    --base) base="${2:?--base takes a commit}"; shift 2 ;;
    --head) head="${2:?--head takes a commit}"; shift 2 ;;
    --scale) scale="${2:?--scale takes a number}"; shift 2 ;;
    --large) large=1; shift ;;
    --repair) repair=1; shift ;;
    --registration-check) registration_url="${2:?--registration-check takes a database URL}"; shift 2 ;;
    *) usage ;;
  esac
done
if [[ -n "$registration_url" ]]; then
  [[ -z "$base" && -z "$head" ]] && ((large == 0 && repair == 0)) || usage
else
  [[ -n "$base" && -n "$head" ]] || usage
fi
[[ "$scale" =~ ^[0-9]+([.][0-9]+)?$ ]] || usage
if ((repair)); then
  ((large == 0)) && [[ "$scale" == 1 ]] || usage
fi
readonly large repair

fail() {
  printf 'excerpt-writes: %s\n' "$*" >&2
  exit 1
}

psql_batch() {
  psql "$database_url" -X -A -t -q -v ON_ERROR_STOP=1 "$@"
}

sql() {
  if ((repair)); then
    local evidence
    evidence="$(mktemp -d "$scratch/repair-evidence/sql.XXXXXX")"
    repair_sql_capture "$evidence" "$1" || return $?
    cat "$evidence/stdout"
  else
    psql_batch -c "$1"
  fi
}

repair_evidence() {
  local dir=$1 part
  printf 'excerpt-writes: raw response evidence %s\n' "$dir" >&2
  for part in command request status http headers stdout stderr; do
    [[ ! -f "$dir/$part" ]] || { printf '%s:\n' "$part" >&2; cat "$dir/$part" >&2; printf '\n' >&2; }
  done
}

repair_sql_capture() {
  local dir=$1 query=$2 status=0
  mkdir -p "$dir"
  printf '%q ' psql "$database_url" -X -A -t -q -v ON_ERROR_STOP=1 -c "$query" >"$dir/command"
  printf '\n' >>"$dir/command"
  psql "$database_url" -X -A -t -q -v ON_ERROR_STOP=1 -c "$query" >"$dir/stdout" 2>"$dir/stderr" || status=$?
  printf '%s\n' "$status" >"$dir/status"
  repair_evidence "$dir"
  return "$status"
}

repair_http() {
  local method=$1 path=$2 payload=$3 answer=$4 dir="$4.evidence" code status=0
  local command=(curl -sS --fail-with-body --max-time 600 -X "$method" -H 'X-Dispatch-Test-Call: 1' -H "X-Dispatch-User: $person")
  mkdir -p "$dir"
  if [[ -n "$payload" ]]; then
    command+=(-H 'Content-Type: application/json' --data-binary "@$payload")
    cp "$payload" "$dir/request"
  fi
  command+=(-D "$dir/headers" -o "$answer" -w '%{http_code}' "$url$path")
  printf '%q ' "${command[@]}" >"$dir/command"
  printf '\n' >>"$dir/command"
  code="$("${command[@]}" 2>"$dir/stderr")" || status=$?
  printf '%s\n' "$status" >"$dir/status"
  printf '%s\n' "$code" >"$dir/http"
  [[ ! -f "$answer" ]] || cp "$answer" "$dir/stdout"
  repair_evidence "$dir"
  if ((status != 0)) && [[ "$code" == 2?? ]]; then
    code=000
  fi
  printf '%s' "$code"
}

table_present() {
  local present
  present="$(sql "select to_regclass('public.$1') is not null")"
  case $present in
    t) printf '1\n' ;;
    f) printf '0\n' ;;
    *) fail "to_regclass('public.$1') answered '$present'" ;;
  esac
}

function_present() {
  local present
  present="$(sql "select to_regprocedure('public.$1') is not null")" || return
  case $present in
    t) printf '1\n' ;;
    f) printf '0\n' ;;
    *) fail "to_regprocedure('public.$1') answered '$present'" ;;
  esac
}

fleet_check() {
  local counts live unregistered status=0
  counts="$(psql_batch -f - <<'PSQL'
select to_regclass('public.server_process_excerpts_owed_by_document') is not null as present \gset
\if :present
select count(*) || ' ' || count(*) filter (where not exists (
    select from server_process_excerpts_owed_by_document e where e.instance = p.instance))
  from server_processes p where p.heartbeat_at > now() - make_interval(secs => 15);
\else
select 'absent';
\endif
PSQL
)" || status=$?
  ((status != 2)) || fail "to_regclass('public.server_process_excerpts_owed_by_document') answered '$counts'"
  ((status == 0)) || exit 1
  if [[ "$counts" == absent ]]; then
    printf 'excerpt-writes: registration check skipped: the schema predates server_process_excerpts_owed_by_document\n'
    return 0
  fi
  [[ "$counts" =~ ^[0-9]+\ [0-9]+$ ]] || fail "server_processes answered '$counts' for its live processes and those with no registration row"
  read -r live unregistered <<<"$counts"
  ((unregistered == 0)) || fail "registration check refused: $unregistered of the $live live server processes have no row in server_process_excerpts_owed_by_document, so a version too large to cut would also set every mention row null"
  printf 'excerpt-writes: registration check passed: each of the %s live server processes has a row in server_process_excerpts_owed_by_document\n' "$live"
}

if [[ -n "$registration_url" ]]; then
  command -v psql >/dev/null || fail "psql is required"
  database_url=$registration_url
  fleet_check
  exit 0
fi

cd "$(dirname "$0")/.."
root="$(cd ../.. && pwd)"
readonly root
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/port-file.sh
. "$root/scripts/e2e/lib/port-file.sh"
entry_fields=$(<"$root/packages/dispatch/e2e/acceptance/dispatch-lines.jq")
readonly entry_fields

list_items=0
if ((large)); then
  list_items=2000
fi
readonly list_items

for tool in go git tar curl jq psql createdb pg_isready python3 legion-testpg comm; do
  command -v "$tool" >/dev/null || { printf 'excerpt-writes: %s is required\n' "$tool" >&2; exit 1; }
done

if ((BASH_VERSINFO[0] < 5 || (BASH_VERSINFO[0] == 5 && BASH_VERSINFO[1] < 1))); then
  printf 'excerpt-writes: bash 5.1 or later is required, not %s\n' "$BASH_VERSION" >&2
  exit 1
fi

scratch="${EXCERPT_WRITES_SCRATCH:-/scratch}"
shared_buffers="${EXCERPT_WRITES_SHARED_BUFFERS:-4GB}"
maintenance_work_mem="${EXCERPT_WRITES_MAINTENANCE_WORK_MEM:-1GB}"
effective_cache_size="${EXCERPT_WRITES_EFFECTIVE_CACHE_SIZE:-12GB}"
settle_seconds="${EXCERPT_WRITES_SETTLE_SECONDS:-30}"
settle_bound="${EXCERPT_WRITES_SETTLE_BOUND:-3600}"
start_bound="${EXCERPT_WRITES_START_BOUND:-1800}"
mark_bound="${EXCERPT_WRITES_MARK_BOUND:-3600}"
drain_bound="${EXCERPT_WRITES_DRAIN_BOUND:-1800}"
day_versions="${EXCERPT_WRITES_DAY_VERSIONS:-19000}"
[[ "$day_versions" =~ ^[1-9][0-9]*$ ]] ||
  { printf 'excerpt-writes: EXCERPT_WRITES_DAY_VERSIONS is %s, not a whole number above 0\n' "$day_versions" >&2; exit 1; }
readonly poll_seconds=5 stop_bound=300
readonly day_jobs=8
readonly server='postgres://legion_test@127.0.0.1:5433'
readonly database=excerpt_writes
readonly database_url="$server/$database?sslmode=disable"
readonly person='excerpt-writes@example.test'
readonly issue='SEED1-1'
readonly results="$scratch/excerpt-writes.tsv"
readonly repair_columns=$'side\tBASE\tHEAD\tcommit\tcase\tartifact\tversion\tinserts\texcerpt_updates\tsource_seq_only_updates\tother_updates\tno_value_updates\ttotal_updates\tn_tup_upd\tn_tup_hot_upd\tn_dead_tup\tdatabase\tstats_reset\tbefore_db_utc\tafter_db_utc\tbefore_client_utc\tafter_client_utc\taudit_cursor_before\taudit_cursor_after\tsource_event\tversion_source_time'
export LEGION_TESTPG_DIR="$scratch/testpg"
export LEGION_TEST_PG_DSN="$server/legion_test?sslmode=disable"
export GOCACHE="$scratch/go-build"
export GOTMPDIR="$scratch/go-tmp"
export GOMODCACHE="$scratch/go-mod"
export GOTOOLCHAIN=auto
mkdir -p "$LEGION_TESTPG_DIR" "$GOCACHE" "$GOTMPDIR" "$GOMODCACHE" "$scratch/bin" "$scratch/trees"
if ((repair)); then
  mkdir -p "$scratch/repair-evidence"
fi
: >"$results"

current_step='starting'
postgres_started=0
server_pid=''
server_status=0
server_side=''
server_log=''
url=''

step() {
  current_step="$*"
  printf 'excerpt-writes: %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"
}

# shellcheck disable=SC2329 # cleanup runs through the EXIT trap below
cleanup() {
  local status=$?
  trap - EXIT
  set +e
  if [[ -n "$server_pid" ]]; then
    end_server || printf 'excerpt-writes: the %s server had not exited %s s after its SIGTERM and was killed\n' "$server_side" "$stop_bound" >&2
  fi
  printf '\nexcerpt-writes: the result table\n'
  if ((repair)); then
    printf '%s\n' "$repair_columns"
  else
    printf 'side\tcommit\tutc\tversion\trows_written\tn_tup_upd\tn_tup_hot_upd\tn_dead_tup\n'
  fi
  cat "$results" 2>/dev/null
  if ((postgres_started)); then
    legion-testpg stop >/dev/null 2>&1 || printf 'excerpt-writes: the Postgres server did not stop\n' >&2
  fi
  if ((status == 0)); then
    printf 'excerpt-writes: every step ran\n'
  else
    if [[ -n "$server_log" && -f "$server_log" ]]; then
      printf 'excerpt-writes: the last 80 lines of %s\n' "$server_log" >&2
      tail -n 80 "$server_log" >&2
    fi
    printf 'excerpt-writes: failed (status %s) at: %s; %s holds the logs\n' "$status" "$current_step" "$scratch" >&2
  fi
  exit "$status"
}
trap cleanup EXIT

refs_counters() {
  local counters
  counters="$(sql "select n_tup_upd || ' ' || n_tup_hot_upd || ' ' || n_dead_tup from pg_stat_user_tables
    where schemaname = 'public' and relname = 'refs'")"
  [[ "$counters" =~ ^[0-9]+\ [0-9]+\ [0-9]+$ ]] || fail "pg_stat_user_tables answered '$counters' for refs"
  printf '%s\n' "$counters"
}

settle() {
  local what=$1 last current held=0 deadline=$((SECONDS + settle_bound))
  last="$(refs_counters)"
  while ((held < settle_seconds)); do
    ((SECONDS < deadline)) || fail "refs' counters did not hold still for ${settle_seconds} s within ${settle_bound} s ($what)"
    sleep "$poll_seconds"
    current="$(refs_counters)"
    if [[ "$current" == "$last" ]]; then
      held=$((held + poll_seconds))
    else
      held=0
      last=$current
    fi
  done
  printf 'excerpt-writes: refs counters n_tup_upd n_tup_hot_upd n_dead_tup held at %s for %s s (%s)\n' "$last" "$settle_seconds" "$what"
}

base_sha="$(git -C "$root" rev-parse --verify --quiet "$base^{commit}")" || fail "--base $base names no commit of $root"
head_sha="$(git -C "$root" rev-parse --verify --quiet "$head^{commit}")" || fail "--head $head names no commit of $root"
readonly base_sha head_sha

step "refuse a Postgres already answering on 127.0.0.1:5433"
pg_status=0
pg_isready -q -h 127.0.0.1 -p 5433 || pg_status=$?
if ((pg_status == 0 || pg_status == 1)); then
  fail "a Postgres already answers on 127.0.0.1:5433; this script starts its own there, in a Job, never beside another server (an issue pod's own)"
fi

step "make the cluster with legion-testpg ensure"
postgres_started=1
legion-testpg ensure
max_connections="$(psql "$LEGION_TEST_PG_DSN" -X -A -t -c 'show max_connections')"
[[ "$max_connections" =~ ^[0-9]+$ ]] || fail "the cluster answered max_connections '$max_connections'"
legion-testpg stop

pgbin="${PGBIN:-}"
if [[ -z "$pgbin" ]]; then
  newest=''
  for candidate in /usr/lib/postgresql/*/bin; do
    [[ -x "$candidate/postgres" ]] || continue
    major="${candidate#/usr/lib/postgresql/}"
    major="${major%/bin}"
    [[ "$major" =~ ^[0-9]+$ ]] || continue
    if [[ -z "$newest" ]] || ((major > newest)); then
      newest=$major
    fi
  done
  [[ -n "$newest" ]] || fail "no PostgreSQL server under /usr/lib/postgresql/*/bin"
  pgbin="/usr/lib/postgresql/$newest/bin"
fi
data="$LEGION_TESTPG_DIR/data"
sockets="$LEGION_TESTPG_DIR/sockets"

step "start $data again with durability on (fsync, full_page_writes, synchronous_commit), shared_buffers=$shared_buffers, maintenance_work_mem=$maintenance_work_mem, effective_cache_size=$effective_cache_size, max_wal_size=8GB, autovacuum=off"
"$pgbin/initdb" --pgdata "$data" --sync-only
"$pgbin/pg_ctl" --pgdata "$data" --log "$scratch/postgres.log" --wait --timeout 300 \
  --options "-p 5433 -k $sockets -c listen_addresses=127.0.0.1 -c max_connections=$max_connections -c huge_pages=off -c dynamic_shared_memory_type=mmap -c jit=off -c fsync=on -c full_page_writes=on -c synchronous_commit=on -c shared_buffers=$shared_buffers -c maintenance_work_mem=$maintenance_work_mem -c effective_cache_size=$effective_cache_size -c max_wal_size=8GB -c autovacuum=off -c pg_textsearch.compress_segments=off" \
  start
psql "$LEGION_TEST_PG_DSN" -X -A -t -c 'select version()'
psql "$LEGION_TEST_PG_DSN" -X -A -t -c "select name || ' = ' || current_setting(name) from pg_settings
  where name in ('fsync', 'full_page_writes', 'synchronous_commit', 'shared_buffers', 'maintenance_work_mem', 'effective_cache_size', 'autovacuum', 'jit')
  order by name"

base_tree="$scratch/trees/base"
head_tree="$scratch/trees/head"

take_tree() {
  local commit=$1 tree=$2
  rm -rf "$tree"
  mkdir -p "$tree"
  git -C "$root" archive --format=tar "$commit" | tar -x -C "$tree"
}

step "build the base commit $base_sha's envoy-dispatch and dispatch-seed"
take_tree "$base_sha" "$base_tree"
mkdir -p "$scratch/bin/base" "$scratch/bin/head"
(cd "$base_tree/packages/envoy" && go build -tags testhooks -o "$scratch/bin/base/envoy-dispatch" ./cmd/dispatch)
(cd "$base_tree/packages/envoy" && go build -o "$scratch/bin/base/dispatch-seed" ./cmd/dispatch-seed)

step "build the head commit $head_sha's envoy-dispatch"
take_tree "$head_sha" "$head_tree"
(cd "$head_tree/packages/envoy" && go build -tags testhooks -o "$scratch/bin/head/envoy-dispatch" ./cmd/dispatch)

step "make the database $database and seed it at --scale $scale with the base commit's dispatch-seed"
createdb -h 127.0.0.1 -p 5433 -U legion_test "$database"
seed_started=$SECONDS
seed_status=0
"$scratch/bin/base/dispatch-seed" --database-url "$database_url" --scale "$scale" >"$scratch/seed.log" 2>&1 || seed_status=$?
printf 'excerpt-writes: the seed took %s s and exited %s; its last lines:\n' "$((SECONDS - seed_started))" "$seed_status"
tail -n 25 "$scratch/seed.log"
((seed_status == 0)) || fail "the seed failed; $scratch/seed.log holds its output"

start_server() {
  local side=$1 binary="$scratch/bin/$1/envoy-dispatch" port='' held=0 started deadline report
  server_side=$side
  server_log="$scratch/server-$side.log"
  mkdir -p "$scratch/home-$side" "$scratch/tmp-$side"
  rm -f "$scratch/port-$side"
  (
    no_credential=excerpt-writes-not-a-credential
    settings=(
      "HOME=$scratch/home-$side"
      "TMPDIR=$scratch/tmp-$side"
      "DATABASE_URL=$database_url"
      "DISPATCH_AGENT_TOKEN=$no_credential"
      DISPATCH_IDENTITY=header:X-Dispatch-User
      DISPATCH_IDENTITY_HEADER_TRUSTED=1
      DISPATCH_NATS_DISABLED=1
      DISPATCH_LISTEN_HOST=127.0.0.1
      DISPATCH_TEST_HOOKS=1
    )
    export "${settings[@]}"
    exec python3 "$root/scripts/e2e/lib/held-port.py" exec --port-file "$scratch/port-$side" \
      --fd-env DISPATCH_LISTEN_FD \
      --pass PATH --pass HOME --pass TMPDIR --pass DATABASE_URL --pass DISPATCH_AGENT_TOKEN \
      --pass DISPATCH_IDENTITY --pass DISPATCH_IDENTITY_HEADER_TRUSTED --pass DISPATCH_NATS_DISABLED \
      --pass DISPATCH_LISTEN_HOST --pass DISPATCH_TEST_HOOKS \
      --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' \
      -- "$binary"
  ) >"$server_log" 2>&1 &
  server_pid=$!
  read_port_file "$scratch/port-$side" "$server_pid" port || held=$?
  case $held in
    0) ;;
    1) fail "the $side server exited before its port was held; $server_log holds its log" ;;
    *) fail "no port was held for the $side server within $port_file_seconds s" ;;
  esac
  [[ "$port" =~ ^[0-9]+$ ]] || fail "the $side server's port file holds '$port'"
  url="http://127.0.0.1:$port"
  started=$SECONDS
  deadline=$((started + start_bound))
  report=$((started + 60))
  until curl -fsS --max-time 2 "$url/healthz" >/dev/null 2>&1; do
    kill -0 "$server_pid" 2>/dev/null || fail "the $side server exited; $server_log holds its log"
    ((SECONDS < deadline)) || fail "the $side server did not answer /healthz within $start_bound s"
    if ((SECONDS >= report)); then
      printf 'excerpt-writes: %s s without /healthz from the %s server; its newest log line: %s\n' \
        "$((SECONDS - started))" "$side" "$(tail -n 1 "$server_log" | cut -c1-300)"
      report=$((SECONDS + 60))
    fi
    sleep 1
  done
  printf 'excerpt-writes: the %s server serves %s (pid %s, log %s)\n' "$side" "$url" "$server_pid" "$server_log"
}

end_server() {
  local pid=$server_pid waited=0
  server_pid=''
  server_status=0
  kill -TERM "$pid" 2>/dev/null || true
  while kill -0 "$pid" 2>/dev/null; do
    if ((waited >= stop_bound)); then
      kill -KILL "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
      return 1
    fi
    sleep 1
    waited=$((waited + 1))
  done
  wait "$pid" || server_status=$?
}

stop_server() {
  end_server || fail "the $server_side server had not exited $stop_bound s after its SIGTERM; $server_log holds its log"
  printf 'excerpt-writes: the %s server stopped, exit status %s\n' "$server_side" "$server_status"
}

upload_code() {
  local key=$1 payload=$2 answer=$3 code
  if ((repair)); then
    repair_http POST "/api/v2/artifacts?issue=$key" "$payload" "$answer"
    return
  fi
  code="$(curl -sS -o "$answer" -w '%{http_code}' --max-time 600 -X POST \
    -H 'X-Dispatch-Test-Call: 1' -H "X-Dispatch-User: $person" -H 'Content-Type: application/json' \
    --data-binary "@$payload" "$url/api/v2/artifacts?issue=$key")" || code=000
  printf '%s' "$code"
}

post_document() {
  local payload=$1 answer=$2 code
  code="$(upload_code "$issue" "$payload" "$answer")"
  [[ "$code" == 2?? ]] || fail "POST /api/v2/artifacts?issue=$issue answered $code: $(cat "$answer" 2>/dev/null)"
}

document_token() {
  local token code evidence
  if ((repair)); then
    evidence="$(mktemp -d "$scratch/repair-evidence/token-$server_side.XXXXXX")"
    code="$(repair_http GET "/api/v2/artifacts?issue=$issue&slug=$document_slug&include=text" '' "$evidence/body")"
    [[ "$code" == 2?? ]] || fail "the fresh token read answered $code"
    jq -e '.items[0] | type == "object" and (.markdown | type == "string") and (.token | type == "string" and length > 0)' \
      "$evidence/body" >/dev/null || fail "the fresh token read held no markdown/token"
    jq -r '.items[0].token' "$evidence/body"
    return
  fi
  token="$(curl -fsS --max-time 60 -H 'X-Dispatch-Test-Call: 1' -H "X-Dispatch-User: $person" \
    "$url/api/v2/artifacts?issue=$issue&slug=$document_slug&include=text" | jq -r '.items[0].token // empty')"
  [[ -n "$token" ]] || fail "GET /api/v2/artifacts?issue=$issue&slug=$document_slug&include=text answered no token"
  printf '%s' "$token"
}

document_text() {
  local version=$1 index=0 key
  printf '# Excerpt writes on the %s server\n\n' "$server_side"
  if ((version >= 2)); then
    printf 'This paragraph cites nothing, and version 2 edited it.\n\n'
  else
    printf 'This paragraph cites nothing.\n\n'
  fi
  for key in "${issue_keys[@]}"; do
    index=$((index + 1))
    if ((repair && index == 51 && version < 4)); then
      break
    fi
    if ((index == 1 && version >= 3)); then
      printf 'Paragraph %d, which version 3 edited, cites dispatch://%s.\n\n' "$index" "$key"
    else
      printf 'Paragraph %d cites dispatch://%s.\n\n' "$index" "$key"
    fi
  done
  for ((index = 1; index <= list_items; index++)); do
    printf -- '- item %d\n' "$index"
  done
}

mention_xmins() {
  sql "select r.to_kind || '/' || r.to_id || ' ' || r.xmin::text from refs r
    where r.from_kind = 'artifact' and r.from_id = '$document_id'" | LC_ALL=C sort >"$1"
}

deferral_line() {
  local line
  line="$(jq -Rrn --arg doc "$document_id" --arg version "$1" "$entry_fields"'first(inputs | . as $raw
    | line_fields
    | select((.message | strings | endswith("it holds more blocks than a write indexes in its own request"))
        and (.artifact | tostring) == $doc and (.version | tostring) == $version
        and (.blocks | tostring | test("^[0-9]+$")))
    | $raw)' "$server_log")" || return 1
  [[ -n "$line" ]] || return 1
  printf '%s\n' "$line"
}

drain_state() {
  local forms="'absent'" owed="'absent'" freshness="'absent'"
  if ((forms_table)); then
    forms="(select count(*) from refs_forms_owed where kind = 'artifact' and id = '$document_id'::uuid)::text"
  fi
  if ((owed_table)); then
    owed="(select count(*) from reference_excerpt_owed o where o.artifact_id = '$document_id'::uuid
      and o.version > coalesce((select f.version from reference_excerpt_freshness f where f.artifact_id = o.artifact_id), 0))::text"
  fi
  if ((freshness_table)); then
    freshness="coalesce((select version::text from reference_excerpt_freshness where artifact_id = '$document_id'::uuid), 'none')"
  fi
  sql "select coalesce((select coalesce(version::text, 'null') from document_block_versions where artifact_id = '$document_id'::uuid), 'none')
    || ' ' || coalesce((select (store_owed_at is not null)::text from document_block_versions where artifact_id = '$document_id'::uuid), 'none')
    || ' ' || (select count(*) from refs where from_kind = 'artifact' and from_id = '$document_id' and excerpt_version is null)::text
    || ' ' || $forms || ' ' || $owed || ' ' || $freshness"
}

drain() {
  local version=$1 state block store nulls forms owed freshness started=$SECONDS deadline report
  step "measure $server_side: wait for the drains of version $version of $document_name"
  deadline=$((started + drain_bound))
  report=$((started + 60))
  while :; do
    state="$(drain_state)"
    read -r block store nulls forms owed freshness <<<"$state"
    [[ "$nulls" =~ ^[0-9]+$ && -n "$freshness" ]] || fail "the drain state of $document_id reads '$state'"
    if [[ "$block" == "$version" && "$store" == false && "$nulls" == 0 && "$forms" =~ ^(0|absent)$ &&
      "$owed" =~ ^(0|absent)$ ]]; then
      break
    fi
    kill -0 "$server_pid" 2>/dev/null || fail "the $server_side server exited; $server_log holds its log"
    ((SECONDS < deadline)) ||
      fail "version $version of $document_name was not drained within $drain_bound s: block index at $block, store mark $store, $nulls mention rows owed, forms rows $forms, owed rows above the freshness $owed, freshness $freshness"
    if ((SECONDS >= report)); then
      printf 'excerpt-writes: %s s into the drains of version %s: block index at %s, store mark %s, %s mention rows owed, forms rows %s, owed rows above the freshness %s, freshness %s\n' \
        "$((SECONDS - started))" "$version" "$block" "$store" "$nulls" "$forms" "$owed" "$freshness"
      report=$((SECONDS + 60))
    fi
    sleep "$poll_seconds"
  done
  printf 'excerpt-writes: version %s of %s drained within %s s: block index at %s, forms rows %s, owed rows above the freshness %s, freshness %s\n' \
    "$version" "$document_name" "$((SECONDS - started))" "$block" "$forms" "$owed" "$freshness"
}

report_marking() {
  local marking
  if marking="$(grep -m 1 -E 'dispatch: (marked stale reference excerpts owed|checked stale reference excerpts)' "$server_log")"; then
    printf 'excerpt-writes: the %s server marked: %s\n' "$server_side" "$marking"
  else
    printf 'excerpt-writes: the %s server logged no marking line by the end of its boot\n' "$server_side"
  fi
}

write_version() {
  local version=$1 commit=$2 dir=$3 token at number rendered written counters line
  local upd hot dead upd_after hot_after dead_after
  step "measure $server_side: write version $version of $document_name"
  token="$(document_token)"
  document_text "$version" >"$dir/v$version.md"
  jq -n --arg name "$document_name" --rawfile content "$dir/v$version.md" --arg token "$token" \
    '{name: $name, content: $content, precondition: {document: $token}}' >"$dir/v$version.json"
  if ((large)); then
    fleet_check
  fi
  mention_xmins "$dir/v$version.before"
  counters="$(refs_counters)"
  read -r upd hot dead <<<"$counters"
  at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  post_document "$dir/v$version.json" "$dir/v$version.answer"
  number="$(jq -r '.version.number // empty' "$dir/v$version.answer")"
  if ! [[ "$number" =~ ^[0-9]+$ ]] || ((number <= document_version)); then
    fail "the write of version $version answered version '$number', not one above $document_version: $(cat "$dir/v$version.answer")"
  fi
  if ((large)); then
    line="$(deferral_line "$number")" ||
      fail "the $server_side server's log holds no line saying version $number of $document_id left its blocks to the block-index reconciliation; $server_log holds its log"
    printf 'excerpt-writes: version %s left its blocks to the block-index reconciliation: %s\n' "$number" "$line"
  else
    rendered="$(sql "select coalesce(version, 0) from document_block_versions where artifact_id = '$document_id'")"
    [[ "$rendered" == "$number" ]] ||
      fail "version $number was not rendered in its request: document_block_versions.version of $document_id reads '$rendered' once the write answered"
  fi
  document_version=$number
  if ((large)); then
    drain "$number"
  fi
  settle "after version $number on the $server_side server"
  counters="$(refs_counters)"
  read -r upd_after hot_after dead_after <<<"$counters"
  mention_xmins "$dir/v$version.after"
  written="$(LC_ALL=C comm -13 "$dir/v$version.before" "$dir/v$version.after" | wc -l)"
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$result_side" "$commit" "$at" "$number" "$((written))" \
    "$((upd_after - upd))" "$((hot_after - hot))" "$((dead_after - dead))" >>"$results"
  printf 'excerpt-writes: result\t%s\n' "$(tail -n 1 "$results")"
}

measure() {
  local side=$1 commit=$2 dir="$scratch/measure-$1" keys mentions line
  mkdir -p "$dir"
  step "measure $side: read 50 issue keys"
  keys="$(sql "select key from issues where key <> '$issue' order by key limit 50")"
  mapfile -t issue_keys <<<"$keys"
  ((${#issue_keys[@]} == 50)) || fail "the database holds ${#issue_keys[@]} issues besides $issue, not 50"
  document_name="excerpt-writes-$side.md"
  result_side=$side
  if ((large)); then
    document_name="excerpt-writes-large-$side.md"
    result_side="$side-large"
    forms_table="$(table_present refs_forms_owed)"
    owed_table="$(table_present reference_excerpt_owed)"
    freshness_table="$(table_present reference_excerpt_freshness)"
    registration_table="$(table_present server_process_excerpts_owed_by_document)"
    printf 'excerpt-writes: the %s schema holds (1) or lacks (0): refs_forms_owed %s, reference_excerpt_owed %s, reference_excerpt_freshness %s, server_process_excerpts_owed_by_document %s\n' \
      "$side" "$forms_table" "$owed_table" "$freshness_table" "$registration_table"
  fi
  step "measure $side: create $document_name on $issue through the API as $person"
  document_text 1 >"$dir/v1.md"
  jq -n --arg name "$document_name" --rawfile content "$dir/v1.md" '{name: $name, content: $content}' >"$dir/v1.json"
  post_document "$dir/v1.json" "$dir/v1.answer"
  document_id="$(jq -r '.artifact.id // empty' "$dir/v1.answer")"
  document_slug="$(jq -r '.artifact.slug // empty' "$dir/v1.answer")"
  document_version="$(jq -r '.version.number // empty' "$dir/v1.answer")"
  [[ "$document_id" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ && -n "$document_slug" &&
    "$document_version" =~ ^[0-9]+$ ]] || fail "the create answered no document id, slug and version: $(cat "$dir/v1.answer")"
  printf 'excerpt-writes: %s is document %s (slug %s) at version %s\n' "$document_name" "$document_id" "$document_slug" "$document_version"
  if ((large)); then
    if line="$(deferral_line "$document_version")"; then
      printf 'excerpt-writes: version %s left its blocks to the block-index reconciliation: %s\n' "$document_version" "$line"
    else
      printf 'excerpt-writes: the create of version %s logged no deferral of its blocks\n' "$document_version"
    fi
    drain "$document_version"
  fi
  settle "after $document_name was created on the $side server"
  mentions="$(sql "select count(*) from refs where from_kind = 'artifact' and from_id = '$document_id'")"
  ((mentions == 50)) || fail "$document_name holds $mentions mention rows of refs, not its 50"
  write_version 2 "$commit" "$dir"
  write_version 3 "$commit" "$dir"
}

answer_head() {
  head -c 300 "$1" 2>/dev/null | tr '\t\r\n' '   ' || true
}

day_list=()
day_dir="$scratch/day-of-versions"
declare -A day_running=()
day_document_of=()
day_sequence=0
day_settle_text='markdown'
phase_written_to=()
phase_written=0
phase_failures=0
declare -A phase_failure_codes=()
phase_failures_file=''

day_failed() {
  local base=$1 where=$2 what=$3 code=$4 answer=$5 named
  named="$(jq -r '.code | strings' "$answer" 2>/dev/null)" || named=''
  [[ "$code" != 000 ]] || answer="$base.err"
  printf 'failed\t%s\t%s\t%s: %s: %s\n' "$code" "${named:--}" "$where" "$what" "$(answer_head "$answer")" >"$base.result"
}

day_post() {
  local base=$1 where=$2 key=$3 code number
  code="$(upload_code "$key" "$base.json" "$base.answer" 2>"$base.err")"
  if [[ "$code" != 2?? ]]; then
    day_failed "$base" "$where" "POST /api/v2/artifacts?issue=$key failed" "$code" "$base.answer"
    return 0
  fi
  number="$(jq -r '.version.number // empty' "$base.answer" 2>/dev/null)" || number=''
  if ! [[ "$number" =~ ^[0-9]+$ ]]; then
    day_failed "$base" "$where" "POST /api/v2/artifacts?issue=$key answered no version number" "$code" "$base.answer"
    return 0
  fi
  printf 'written\t%s\n' "$where" >"$base.result"
}

day_settle() {
  local sequence=$1 base="$day_dir/$1" id key slug name where
  IFS=$'\t' read -r id key slug name <<<"$2"
  where="$key/$slug"
  if ! sql "select to_json($day_settle_text)::text from artifact_versions where artifact_id = '$id'
    order by number desc limit 1" >"$base.markdown" 2>"$base.err"; then
    day_failed "$base" "$where" "the read of its latest stored markdown failed" - "$base.err"
    return 0
  fi
  if ! jq -n --argjson name "$name" --slurpfile markdown "$base.markdown" \
    --arg paragraph $'\n\nA paragraph that cites nothing, written to settle the document before the day of versions.\n' \
    'if ($markdown[0] | type) == "string" then {name: $name, content: ($markdown[0] + $paragraph)}
     else error("its latest stored version holds no markdown") end' >"$base.json" 2>"$base.err"; then
    day_failed "$base" "$where" "jq made no version of its latest stored markdown" - "$base.err"
    return 0
  fi
  day_post "$base" "$where" "$key"
}

day_version() {
  local sequence=$1 base="$day_dir/$1" id key slug name where code paragraph
  IFS=$'\t' read -r id key slug name <<<"$2"
  where="$key/$slug"
  code="$(curl -sS -o "$base.text" -w '%{http_code}' --max-time 60 -H 'X-Dispatch-Test-Call: 1' -H "X-Dispatch-User: $person" \
    "$url/api/v2/artifacts/$id?include=text" 2>"$base.err")" || code=000
  if [[ "$code" != 2?? ]]; then
    day_failed "$base" "$where" "GET /api/v2/artifacts/$id?include=text failed" "$code" "$base.text"
    return 0
  fi
  if ! jq -e '(.token | type) == "string" and (.token | length) > 0 and (.markdown | type) == "string"' \
    "$base.text" >/dev/null 2>&1; then
    day_failed "$base" "$where" "GET /api/v2/artifacts/$id?include=text answered no token" "$code" "$base.text"
    return 0
  fi
  printf -v paragraph '\n\nA paragraph that cites nothing, written by the day of versions as its version %d.\n' "$sequence"
  if ! jq --argjson name "$name" --arg paragraph "$paragraph" \
    '{name: $name, content: (.markdown + $paragraph), precondition: {document: .token}}' \
    "$base.text" >"$base.json" 2>"$base.err"; then
    day_failed "$base" "$where" "jq made no version of the text's answer" - "$base.err"
    return 0
  fi
  day_post "$base" "$where" "$key"
}

day_harvest() {
  local finished='' sequence place outcome='' code='' named='' detail='' key
  wait -n -p finished "${!day_running[@]}" || true
  [[ -n "$finished" && -n "${day_running[$finished]:-}" ]] ||
    fail "the day of versions waited for its running requests and none of them ended"
  sequence=${day_running[$finished]}
  unset "day_running[$finished]"
  place=${day_document_of[sequence]}
  if [[ -f "$day_dir/$sequence.result" ]]; then
    IFS=$'\t' read -r outcome code named detail <"$day_dir/$sequence.result" || true
  fi
  if [[ "$outcome" == written ]]; then
    phase_written=$((phase_written + 1))
    phase_written_to[place]=1
    rm -f "$day_dir/$sequence".{markdown,text,json,answer,err,result}
    return 0
  fi
  if [[ "$outcome" != failed ]]; then
    code='-' named='-' detail='its request left no result'
  fi
  key="HTTP $code, code $named"
  phase_failures=$((phase_failures + 1))
  phase_failure_codes["$key"]=$((${phase_failure_codes["$key"]:-0} + 1))
  printf 'version %s, %s: %s\n' "$sequence" "$key" "$detail" >>"$phase_failures_file"
}

day_phase() {
  local id=$1 what=$2 worker=$3 versions=$4 rounds=$5 allowed=$6 count=${#day_list[@]}
  local index started elapsed rate key
  ((count > 0)) || fail "the $what has no document to write"
  phase_written_to=()
  phase_written=0
  phase_failures=0
  phase_failure_codes=()
  phase_failures_file="$day_dir/failures-$id"
  : >"$phase_failures_file"
  step "$what: write $versions versions to $count documents through the $server_side server's API as $person, $day_jobs requests at once"
  started=$SECONDS
  while ((phase_written < versions && phase_failures <= allowed)); do
    for ((index = 0; index < count; index++)); do
      while ((${#day_running[@]} >= day_jobs || (${#day_running[@]} > 0 && phase_written + ${#day_running[@]} >= versions))); do
        day_harvest
      done
      ((phase_written < versions && phase_failures <= allowed)) || break
      day_sequence=$((day_sequence + 1))
      day_document_of[day_sequence]=$index
      "$worker" "$day_sequence" "${day_list[index]}" &
      day_running[$!]=$day_sequence
    done
    while ((${#day_running[@]} > 0)); do
      day_harvest
    done
    [[ "$rounds" != once ]] || break
  done
  elapsed=$((SECONDS - started))
  rate=$((phase_written * 100 / (elapsed > 0 ? elapsed : 1)))
  printf 'excerpt-writes: the %s wrote %s versions with %s failures to %s distinct documents in %s s of wall time, %d.%02d versions a second\n' \
    "$what" "$phase_written" "$phase_failures" "${#phase_written_to[@]}" "$elapsed" "$((rate / 100))" "$((rate % 100))"
  if ((phase_failures > 0)); then
    printf 'excerpt-writes: the failures of the %s by HTTP code and the code the answer named:\n' "$what"
    for key in "${!phase_failure_codes[@]}"; do
      printf 'excerpt-writes:   %s: %s\n' "$key" "${phase_failure_codes[$key]}"
    done | LC_ALL=C sort
    printf 'excerpt-writes: the first five failures of the %s:\n' "$what"
    head -n 5 "$phase_failures_file"
  fi
  ((phase_failures <= allowed)) ||
    fail "the $what failed $phase_failures requests, more than the $allowed it allows; $phase_failures_file holds every failure"
}

day_of_versions() {
  local documents settled=() index accessor
  mkdir -p "$day_dir"
  step "day of versions: read the documents it writes"
  documents="$(sql "select a.id::text || E'\t' || a.issue_key || E'\t' || a.slug || E'\t' || to_json(a.name)::text
    from artifacts a
    where a.kind = 'doc' and a.issue_key is not null
      and exists (select 1 from issues i where i.key = a.issue_key and i.closed_at is null)
      and a.name not in ('excerpt-writes-base.md', 'excerpt-writes-head.md')
      and exists (select 1 from refs r where r.from_kind = 'artifact' and r.from_id = a.id::text)
      and (select count(*) from document_blocks b where b.artifact_id = a.id) < 1900
      and not exists (select 1 from asks k where k.block_artifact_id = a.id)
      and not exists (select 1 from asks k where k.anchor->>'artifact_id' = a.id::text)
      and not exists (select 1 from comments c where c.anchor->>'artifact_id' = a.id::text)
    order by a.id limit $day_versions")"
  [[ -n "$documents" ]] || fail "no document passes the day of versions' selection"
  mapfile -t day_list <<<"$documents"
  accessor="$(function_present 'artifact_version_text(uuid, integer)')" || exit
  if ((accessor)); then
    day_settle_text='artifact_version_text(artifact_id, number)'
  else
    day_settle_text='markdown'
  fi
  day_phase settle "settling of the day's documents" day_settle "${#day_list[@]}" once "${#day_list[@]}"
  for ((index = 0; index < ${#day_list[@]}; index++)); do
    [[ -z "${phase_written_to[index]:-}" ]] || settled+=("${day_list[index]}")
  done
  ((${#settled[@]} > 0)) || fail "the settling of the day's documents settled none of them"
  day_list=("${settled[@]}")
  day_phase day "day of versions" day_version "$day_versions" until_written "$((day_versions / 100))"
  settle "after the day of versions on the $server_side server"
}

plans() {
  local side=$1 output="$scratch/plans-$1.log" status
  step "run TestExcerptStatementPlans from the head tree on the database, the $side side"
  set +e
  (cd "$head_tree/packages/envoy" && DISPATCH_BENCH_DATABASE_URL="$database_url" \
    go test -count=1 -v -tags testhooks -timeout 2h -run '^TestExcerptStatementPlans$' ./internal/dispatch/refs/) 2>&1 | tee "$output"
  status=${PIPESTATUS[0]}
  set -e
  ((status == 0)) || fail "TestExcerptStatementPlans failed (status $status); $output holds its output"
  grep -q "reference excerpts: .*: the $side text, " "$output" ||
    fail "TestExcerptStatementPlans printed no row of the $side side; $output holds its output"
}

repair_sql_controls() {
  local dir="$scratch/repair-evidence/sql-controls" status=0
  repair_sql_capture "$dir/success" "select jsonb_build_object('major', current_setting('server_version_num')::int / 10000,
    'database', current_database(), 'read_at', clock_timestamp())"
  jq -e --arg db "$database" 'type == "object" and .major == 18 and .database == $db and (.read_at | type == "string")' \
    "$dir/success/stdout" >/dev/null || fail "repair measurement requires a real PostgreSQL 18 response"
  repair_sql_capture "$dir/empty" "select id from artifacts where false"
  [[ ! -s "$dir/empty/stdout" ]] || fail "the real empty SQL control returned rows"
  repair_sql_capture "$dir/refused" "select 1 / 0" || status=$?
  ((status != 0)) && [[ -s "$dir/refused/stderr" && ! -s "$dir/refused/stdout" ]] ||
    fail "the refused SQL control did not preserve its failure and empty stdout"
}

repair_http_controls() {
  local dir="$scratch/repair-evidence/http-$server_side" code empty_project="EXR${server_side^^}"
  mkdir -p "$dir"
  code="$(repair_http GET "/api/v2/artifacts?issue=$issue" '' "$dir/success.body")"
  [[ "$code" == 200 ]] && jq -e '.items | type == "array" and length > 0' "$dir/success.body" >/dev/null ||
    fail "the real successful HTTP control was not a nonempty artifact list"
  jq -n --arg key "$empty_project" --arg name "Excerpt repair empty-result control $server_side" \
    '{key: $key, name: $name}' >"$dir/empty-project.json"
  code="$(repair_http POST /api/v1/projects "$dir/empty-project.json" "$dir/empty-project.body")"
  [[ "$code" == 201 ]] || fail "the HTTP empty-result fixture create answered $code"
  jq -e --arg key "$empty_project" '.key == $key' "$dir/empty-project.body" >/dev/null ||
    fail "the empty-result fixture create did not answer project $empty_project"
  [[ "$(sql "select count(*) from projects where key = '$empty_project'")" == 1 ]] ||
    fail "the empty-result fixture is not a real project"
  [[ "$(sql "select count(*) from artifacts where project_key = '$empty_project'")" == 0 ]] ||
    fail "the empty-result fixture already holds an artifact"
  code="$(repair_http GET "/api/v2/artifacts?project=$empty_project" '' "$dir/empty.body")"
  [[ "$code" == 200 ]] && jq -e '.items | type == "array" and length == 0' "$dir/empty.body" >/dev/null ||
    fail "the real empty HTTP control was not a 200 empty artifact list"
  code="$(repair_http GET /api/v2/artifacts/00000000-0000-4000-8000-000000000000 '' "$dir/refused.body")"
  [[ "$code" == 404 && "$(cat "$dir/refused.body.evidence/status")" == 22 ]] &&
    jq -e 'type == "object" and (.code | type == "string")' "$dir/refused.body" >/dev/null ||
    fail "the real refused HTTP control was not a captured curl failure/404"
  code="$(repair_http GET /healthz '' "$dir/health.body")"
  [[ "$code" == 200 ]] || fail "the $server_side server ceased to be healthy during protocol controls"
}

repair_install_audit() {
  local columns
  columns="$(sql "select string_agg(attname, ',' order by attname) from pg_attribute
    where attrelid = 'refs'::regclass and attnum > 0 and not attisdropped")"
  [[ "$columns" == created_at,excerpt_block_id,excerpt_text,excerpt_version,from_id,from_kind,kind,source_seq,to_id,to_kind ]] ||
    fail "refs columns changed; update the repair audit, which inspected '$columns'"
  sql "$(cat <<'SQL'
create table excerpt_repair_audit (
  seq bigserial primary key,
  operation text not null,
  from_kind text not null, from_id text not null, to_kind text not null, to_id text not null,
  changed_columns text[] not null,
  old_row jsonb, new_row jsonb not null,
  database_at timestamptz not null default clock_timestamp()
);
create function excerpt_repair_record() returns trigger language plpgsql as $$
declare
  cols text[] := array[]::text[];
  col text;
  previous jsonb;
  current_row jsonb := to_jsonb(new);
begin
  if tg_op = 'UPDATE' then previous := to_jsonb(old); end if;
  foreach col in array array['from_kind', 'from_id', 'to_kind', 'to_id', 'kind', 'created_at',
                            'source_seq', 'excerpt_block_id', 'excerpt_text', 'excerpt_version']
  loop
    if tg_op = 'INSERT' or previous->col is distinct from current_row->col then
      cols := array_append(cols, col);
    end if;
  end loop;
  insert into excerpt_repair_audit
    (operation, from_kind, from_id, to_kind, to_id, changed_columns, old_row, new_row)
  values (tg_op, new.from_kind, new.from_id, new.to_kind, new.to_id, cols, previous, current_row);
  return null;
end $$;
create trigger excerpt_repair_record after insert or update on refs
  for each row execute function excerpt_repair_record();
SQL
  )"
}

repair_audit_controls() {
  local dir="$scratch/repair-evidence/audit-controls"
  mkdir -p "$dir"
  sql "begin;
    insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version)
      values ('ask', 'excerpt-repair-audit-control', 'issue', '$issue', 1);
    update refs set kind = kind where from_kind = 'ask' and from_id = 'excerpt-repair-audit-control';
    update refs set source_seq = 1 where from_kind = 'ask' and from_id = 'excerpt-repair-audit-control';
    select jsonb_agg(to_jsonb(a) order by seq) from excerpt_repair_audit a
      where from_kind = 'ask' and from_id = 'excerpt-repair-audit-control';
    rollback" >"$dir/audit.json"
  repair_attribute "$dir/audit.json" >"$dir/counts.json"
  jq -e '.inserts == 1 and .excerpt_updates == 0 and .source_seq_only_updates == 1 and
    .other_updates == 1 and .no_value_updates == 1 and .total_updates == 2' "$dir/counts.json" >/dev/null ||
    fail "the real audit controls did not distinguish a no-value UPDATE from a source_seq-only UPDATE"
  printf 'excerpt-writes: real audit controls: %s\n' "$(cat "$dir/counts.json")"
}

repair_attribute() {
  jq -e '
    if type != "array" then error("audit reply is not an array") else . end |
    reduce .[] as $r
      ({inserts: 0, excerpt_updates: 0, source_seq_only_updates: 0, other_updates: 0, no_value_updates: 0, total_updates: 0};
       if $r.operation == "INSERT" then .inserts += 1
       elif $r.operation == "UPDATE" and ($r.changed_columns | type) == "array" then
         .total_updates += 1 |
         if $r.changed_columns == ["source_seq"] then .source_seq_only_updates += 1
         elif ($r.changed_columns | length) > 0 and
           ($r.changed_columns - ["excerpt_version", "excerpt_block_id", "excerpt_text"] | length) == 0
         then .excerpt_updates += 1
         else .other_updates += 1 |
           if $r.changed_columns == [] then .no_value_updates += 1 else . end
         end
       else error("audit reply holds an unknown operation or missing columns") end)' \
    "$1"
}

repair_cursor() {
  local cursor
  cursor="$(sql "select coalesce(max(seq), 0) from excerpt_repair_audit")"
  [[ "$cursor" =~ ^[0-9]+$ ]] || fail "the audit cursor was '$cursor', not an integer"
  printf '%s\n' "$cursor"
}

repair_sample() {
  local client_at
  client_at="$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)"
  sql "select jsonb_build_object('database', current_database(),
    'database_utc', to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"'),
    'client_utc', '$client_at', 'stats_reset', d.stats_reset,
    'n_tup_upd', r.n_tup_upd, 'n_tup_hot_upd', r.n_tup_hot_upd, 'n_dead_tup', r.n_dead_tup)
    from pg_stat_user_tables r cross join pg_stat_database d
    where r.schemaname = 'public' and r.relname = 'refs' and d.datname = current_database()"
}

repair_boot() {
  local state deadline=$((SECONDS + drain_bound))
  forms_table="$(table_present refs_forms_owed)"
  owed_table="$(table_present reference_excerpt_owed)"
  freshness_table="$(table_present reference_excerpt_freshness)"
  ((freshness_table == 1 && owed_table == 1 && forms_table == 1)) ||
    fail "repair mode needs the modern BASE's freshness, whole-document owed and forms tables"
  while :; do
    state="$(sql "select
      (select count(*) from document_block_versions where version is null or store_owed_at is not null) || ' ' ||
      (select count(*) from refs where from_kind = 'artifact' and excerpt_version is null) || ' ' ||
      (select count(*) from reference_excerpt_owed o
        where o.version > coalesce((select f.version from reference_excerpt_freshness f where f.artifact_id = o.artifact_id), 0)
          and (select 1 from refs m where m.from_kind = 'artifact' and m.from_id = o.artifact_id::text limit 1) is not null) || ' ' ||
      (select count(*) from refs_forms_owed where kind = 'artifact')")"
    [[ "$state" =~ ^[0-9]+\ [0-9]+\ [0-9]+\ [0-9]+$ ]] ||
      fail "the real boot drain state was '$state', not four counts"
    [[ "$state" != '0 0 0 0' ]] || break
    kill -0 "$server_pid" 2>/dev/null || fail "the $server_side server exited during boot drains"
    ((SECONDS < deadline)) || fail "the $server_side boot did not settle its actual database state: $state"
    sleep "$poll_seconds"
  done
  settle "after actual database drains on the $server_side server (no marking-log requirement)"
}

repair_targets() {
  jq --argjson version "$1" '
    .[:(if $version >= 4 then 51 else 50 end)] | to_entries |
    map({to_kind: "issue", to_id: .value,
      text: (if $version >= 3 and .key == 0 then
        "Paragraph \(.key + 1), which version 3 edited, cites dispatch://\(.value)."
      else "Paragraph \(.key + 1) cites dispatch://\(.value)." end)}) |
    sort_by(.to_kind, .to_id)
  ' "$scratch/repair-keys.json"
}

repair_snapshot() {
  local version=$1 predicate
  if ((version == 1)); then
    predicate="type = 'artifact.created' and payload->'artifact'->>'id' = '$document_id'"
  else
    predicate="type = 'artifact.version' and payload->>'artifact_id' = '$document_id'
      and payload->'version'->>'number' = '$version'"
  fi
  sql "select jsonb_build_object(
    'refs', coalesce((select jsonb_agg(to_jsonb(r) || jsonb_build_object('xmin', r.xmin::text,
      'block_excerpt', b.excerpt, 'block_target', exists (select from block_refs br
        where br.artifact_id = '$document_id'::uuid and br.block_id = r.excerpt_block_id
          and br.to_kind = r.to_kind and br.to_id = r.to_id and br.kind = 'mentions'))
      order by r.to_kind, r.to_id)
      from refs r left join document_blocks b on b.artifact_id = '$document_id'::uuid and b.block_id = r.excerpt_block_id
      where r.from_kind = 'artifact' and r.from_id = '$document_id'), '[]'::jsonb),
    'latest_version', (select max(number) from artifact_versions where artifact_id = '$document_id'::uuid),
    'version_at', (select created_at from artifact_versions where artifact_id = '$document_id'::uuid and number = $version),
    'block_version', (select version from document_block_versions where artifact_id = '$document_id'::uuid),
    'store_owed', (select store_owed_at is not null from document_block_versions where artifact_id = '$document_id'::uuid),
    'freshness', (select version from reference_excerpt_freshness where artifact_id = '$document_id'::uuid),
    'owed', (select count(*) from reference_excerpt_owed o where o.artifact_id = '$document_id'::uuid
      and o.version > coalesce((select f.version from reference_excerpt_freshness f where f.artifact_id = o.artifact_id), 0)),
    'forms', (select count(*) from refs_forms_owed where kind = 'artifact' and id = '$document_id'::uuid),
    'events', (select count(*) from events where issue_key = '$issue' and $predicate),
    'event', (select jsonb_build_object('id', id, 'type', type, 'created_at', created_at)
      from events where issue_key = '$issue' and $predicate order by id desc limit 1))"
}

repair_validate_snapshot() {
  local version=$1 snapshot=$2 targets=$3 expected
  expected=$((version >= 4 ? 51 : 50))
  jq -e --arg id "$document_id" --argjson version "$version" --argjson expected "$expected" --slurpfile targets "$targets" '
    type == "object" and .latest_version == $version and .block_version == $version and
    .store_owed == false and .freshness == $version and .owed == 0 and .forms == 0 and
    .events == 1 and (.event.id | type == "number" and . > 0) and
    (.version_at | type == "string") and (.refs | length) == $expected and
    ([.refs[] | {to_kind, to_id}] == [$targets[0][] | {to_kind, to_id}]) and
    ([.refs[].excerpt_block_id] | unique | length) == $expected and
    all(.refs[]; .from_kind == "artifact" and .from_id == $id and .kind == "mentions" and
      (.excerpt_version | type == "number" and . > 0 and . <= $version) and
      (.excerpt_block_id | type == "string" and length > 0) and
      (.excerpt_text | type == "string") and .block_target == true and .block_excerpt == .excerpt_text) and
    ([.refs[] | {to_kind, to_id, text: .excerpt_text}] == $targets[0])
  ' "$snapshot" >/dev/null || fail "version $version failed its exact target, cut, event, block-index, freshness or owed-state check ($snapshot)"
}

repair_write() {
  local side=$1 commit=$2 version=$3 label=$4
  local prefix="$scratch/measure-repair-$1/v$3" token='' number rendered cursor after event
  step "repair $side: $label (exact version $version)"
  if ((version > 1)); then
    token="$(document_token)"
    repair_snapshot "$document_version" >"$prefix.before-state.json"
  fi
  document_text "$version" >"$prefix.md"
  repair_targets "$version" >"$prefix.targets.json"
  if ((version == 1)); then
    jq -n --arg name "$document_name" --rawfile content "$prefix.md" '{name: $name, content: $content}' >"$prefix.json"
  else
    jq -n --arg name "$document_name" --rawfile content "$prefix.md" --arg token "$token" \
      '{name: $name, content: $content, precondition: {document: $token}}' >"$prefix.json"
  fi
  repair_sample >"$prefix.before-sample.json"
  cursor="$(repair_cursor)"
  if ((version == 4)); then
    jq -e --arg newkey "${issue_keys[50]}" '
      all(.refs[]; .to_kind != "issue" or .to_id != $newkey)
    ' "$prefix.before-state.json" >/dev/null ||
      fail "N requires ${issue_keys[50]} to be absent from the saved before-state"
  fi
  post_document "$prefix.json" "$prefix.answer"
  number="$(jq -er '.version.number | numbers' "$prefix.answer")" || fail "the upload named no numeric version"
  [[ "$number" == "$version" ]] || fail "the $label upload answered version $number, expected exactly $version"
  if ((version == 1)); then
    document_id="$(jq -er '.artifact.id | strings' "$prefix.answer")" || fail "creation named no artifact id"
    document_slug="$(jq -er '.artifact.slug | strings | select(length > 0)' "$prefix.answer")" || fail "creation named no slug"
    [[ "$document_id" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] ||
      fail "creation named an invalid artifact id"
  else
    jq -e --arg id "$document_id" --arg slug "$document_slug" '.artifact.id == $id and .artifact.slug == $slug' \
      "$prefix.answer" >/dev/null || fail "the upload moved the measured artifact's identity"
  fi
  rendered="$(sql "select version from document_block_versions where artifact_id = '$document_id'::uuid")"
  printf '%s\n' "$rendered" >"$prefix.in-request-block-version"
  [[ "$rendered" == "$version" ]] || fail "the $label upload was not rendered in its request (block version '$rendered')"
  repair_snapshot "$version" >"$prefix.immediate-state.json"
  jq -e --argjson version "$version" '
    .latest_version == $version and .block_version == $version and
    (.freshness | type == "number" and . > 0 and . <= $version)
  ' "$prefix.immediate-state.json" >/dev/null || fail "the in-request state held no valid version/freshness"
  document_version=$version
  drain "$version"
  settle "repair $side after $label, including drains"
  repair_sample >"$prefix.after-sample.json"
  repair_snapshot "$version" >"$prefix.after-state.json"
  repair_validate_snapshot "$version" "$prefix.after-state.json" "$prefix.targets.json"
  jq -e --slurpfile immediate "$prefix.immediate-state.json" '
    .refs == $immediate[0].refs and .freshness >= $immediate[0].freshness
  ' "$prefix.after-state.json" >/dev/null || fail "drains moved the already-rendered $label artifact cuts/stamps or moved freshness backwards"
  after="$(repair_cursor)"
  sql "select coalesce(jsonb_agg(to_jsonb(a) order by seq), '[]'::jsonb) from excerpt_repair_audit a
    where seq > $cursor and seq <= $after and
      ((from_kind = 'artifact' and from_id = '$document_id') or
       (old_row->>'from_kind' = 'artifact' and old_row->>'from_id' = '$document_id'))" >"$prefix.audit.json"
  repair_attribute "$prefix.audit.json" >"$prefix.counts.json"
  event="$(jq -er '.event.id | numbers' "$prefix.after-state.json")"
  jq -e --arg id "$document_id" --slurpfile targets "$prefix.targets.json" '
    all(.[]; .from_kind == "artifact" and .from_id == $id and .to_kind == "issue" and
      (.to_id as $id | any($targets[0][]; .to_id == $id)))
  ' "$prefix.audit.json" >/dev/null || fail "the request changed a refs primary key or an unexpected target"
  if ((version == 1 || version == 4)); then
    jq -e --argjson event "$event" --argjson version "$version" --slurpfile state "$prefix.after-state.json" '
      all(.[] | select(.operation == "INSERT"); .new_row.source_seq == null and
        .new_row.created_at == $state[0].version_at) and
      all(.[] | select(.operation == "UPDATE" and .changed_columns == ["source_seq"]);
        .old_row.source_seq == null and .new_row.source_seq == $event) and
      all($state[0].refs[] | select($version == 1 or .to_id == $newkey);
        .source_seq == $event and .created_at == $state[0].version_at and .excerpt_version == $version)
    ' --arg newkey "${issue_keys[50]}" "$prefix.audit.json" >/dev/null ||
      fail "creation/new-mention provenance was not exactly the version's event and source time"
  fi
  if ((version > 1)); then
    jq -e --arg first "${issue_keys[0]}" --argjson version "$version" --slurpfile before "$prefix.before-state.json" '
      .freshness > $before[0].freshness and
      all($before[0].refs[]; . as $old |
        any($after[0].refs[]; .to_kind == $old.to_kind and .to_id == $old.to_id and
          (if $version == 3 and .to_id == $first then
             del(.xmin, .excerpt_version, .excerpt_block_id, .excerpt_text, .block_excerpt) ==
               ($old | del(.xmin, .excerpt_version, .excerpt_block_id, .excerpt_text, .block_excerpt)) and
             .excerpt_version == 3 and .excerpt_text != $old.excerpt_text
           else . == $old end)))
    ' --slurpfile after "$prefix.after-state.json" "$prefix.after-state.json" >/dev/null ||
      fail "the $label request moved a survivor cut/stamp or failed to advance document freshness"
  fi
  case "$label" in
    create) jq -e '.inserts == 50 and .source_seq_only_updates == 50 and .other_updates == 0' "$prefix.counts.json" >/dev/null ;;
    U) jq -e '.inserts == 0 and .total_updates == 0' "$prefix.counts.json" >/dev/null ;;
    C) jq -e '.inserts == 0 and .excerpt_updates == 1 and .total_updates == 1' "$prefix.counts.json" >/dev/null ;;
    N) jq -e '.inserts == 1 and .source_seq_only_updates == 1 and .other_updates == 0' "$prefix.counts.json" >/dev/null ;;
  esac || fail "the $side $label UPDATE/INSERT components failed: $(cat "$prefix.counts.json")"
  jq -en --arg side "$side" --arg base "$base_sha" --arg head "$head_sha" --arg commit "$commit" \
    --arg label "$label" --arg id "$document_id" --argjson version "$version" \
    --argjson cursor "$cursor" --argjson after "$after" --slurpfile b "$prefix.before-sample.json" \
    --slurpfile a "$prefix.after-sample.json" --slurpfile c "$prefix.counts.json" --slurpfile s "$prefix.after-state.json" '
    def sample: type == "object" and (.database | type == "string") and has("stats_reset") and
      (.database_utc | type == "string") and (.client_utc | type == "string") and
      all(.n_tup_upd, .n_tup_hot_upd, .n_dead_tup; type == "number" and . >= 0);
    if ($b | length) != 1 or ($a | length) != 1 or ($b[0] | sample | not) or ($a[0] | sample | not) or
      $a[0].database != $b[0].database or $a[0].stats_reset != $b[0].stats_reset or
      $a[0].n_tup_upd < $b[0].n_tup_upd or $a[0].n_tup_hot_upd < $b[0].n_tup_hot_upd or
      $a[0].database_utc < $b[0].database_utc or $after < $cursor
    then error("missing/failed/reset/nonmonotone raw statistics sample") else
      [$side, $base, $head, $commit, $label, $id, $version, $c[0].inserts, $c[0].excerpt_updates,
       $c[0].source_seq_only_updates, $c[0].other_updates, $c[0].no_value_updates, $c[0].total_updates,
       ($a[0].n_tup_upd - $b[0].n_tup_upd), ($a[0].n_tup_hot_upd - $b[0].n_tup_hot_upd),
       ($a[0].n_dead_tup - $b[0].n_dead_tup), $a[0].database, ($a[0].stats_reset | tojson),
       $b[0].database_utc, $a[0].database_utc, $b[0].client_utc, $a[0].client_utc,
       $cursor, $after, $s[0].event.id, $s[0].version_at] | @tsv end
  ' -r >"$prefix.result.tsv" || fail "the real raw samples were not valid comparable statistics"
  cat "$prefix.result.tsv" >>"$results"
  printf 'excerpt-writes: result\t%s\n' "$(cat "$prefix.result.tsv")"
}

repair_measure() {
  local side=$1 commit=$2
  mkdir -p "$scratch/measure-repair-$side"
  document_name="excerpt-writes-repair-$side.md"
  document_id='' document_slug='' document_version=0
  repair_write "$side" "$commit" 1 create
  repair_write "$side" "$commit" 2 U
  repair_write "$side" "$commit" 3 C
  repair_write "$side" "$commit" 4 N
}

repair_compare() {
  local version
  for version in 1 4; do
    jq -en --argjson version "$version" \
      --slurpfile b "$scratch/measure-repair-base/v$version.counts.json" \
      --slurpfile h "$scratch/measure-repair-head/v$version.counts.json" '
      $b[0].inserts == $h[0].inserts and
      $b[0].source_seq_only_updates == $h[0].source_seq_only_updates and
      $b[0].other_updates == 0 and $h[0].other_updates == 0 and
      $b[0].excerpt_updates == (if $version == 1 then 50 else 1 end) and
      $h[0].excerpt_updates == 0 and $h[0].total_updates < $b[0].total_updates
    ' >/dev/null || fail "HEAD did not remove the ready excerpt UPDATEs at version $version with unchanged insertion/stamp multiplicity"
  done
  printf 'excerpt-writes: BASE N negative control fails HEAD strict saving, as required; HEAD saved ready excerpt UPDATEs without omitting provenance\n'
}

repair_plans() {
  local output="$scratch/plans-repair.log" MEASUREMENT_DSN=$database_url
  local -a statuses
  step "explain actual production generic/ready insertions with bound values and forced generic plans"
  if (cd "$head_tree/packages/envoy" &&
    DISPATCH_BENCH_DATABASE_URL="$MEASUREMENT_DSN" DISPATCH_EXCERPT_REPAIR_PLANS=1 \
      go test -count=1 -v -tags testhooks -run '^TestExcerptStatementPlans$' ./internal/dispatch/refs/) 2>&1 | tee "$output"; then
    statuses=("${PIPESTATUS[@]}")
  else
    statuses=("${PIPESTATUS[@]}")
  fi
  ((statuses[0] == 0 && statuses[1] == 0)) ||
    fail "the repair insertion-plan check/evidence capture failed (statuses ${statuses[*]})"
  local name mode
  for name in generic-insert ready-insert; do
    for mode in bound forced-generic; do
      grep -q "reference excerpts: repair $name $mode full EXPLAIN" "$output" ||
        fail "the repair plan check emitted no full $name $mode plan"
    done
  done
}

if ((repair)); then
  step "repair protocol controls, audit and 51 distinct resolved seed keys; BASE=$base_sha HEAD=$head_sha"
  repair_sql_controls
  sql "select jsonb_agg(key order by key) from
    (select key from issues where key <> '$issue' order by key limit 51) keys" >"$scratch/repair-keys.json"
  jq -e 'type == "array" and length == 51 and (unique | length) == 51 and
    all(.[]; type == "string" and test("^[A-Z][A-Z0-9]*-[0-9]+$"))' "$scratch/repair-keys.json" >/dev/null ||
    fail "the real seed did not supply 51 distinct resolved issue keys"
  mapfile -t issue_keys < <(jq -r '.[]' "$scratch/repair-keys.json")
  printf 'excerpt-writes: key 51, added only by N, is %s; all keys: %s\n' "${issue_keys[50]}" "$(cat "$scratch/repair-keys.json")"
  repair_install_audit
  repair_audit_controls
  start_server base
  repair_boot
  repair_http_controls
  settle "after BASE protocol controls, outside measured windows"
  repair_measure base "$base_sha"
  stop_server
  start_server head
  repair_boot
  repair_http_controls
  settle "after HEAD protocol controls, outside measured windows"
  repair_measure head "$head_sha"
  stop_server
  repair_compare
  repair_plans
  step "done (repair local measurement only; production threshold and window are unchanged)"
  exit 0
fi

step "start the base server"
start_server base
settle "after the base server's boot"
if ((large)); then
  report_marking
fi
measure base "$base_sha"
step "stop the base server"
stop_server
if ((large)); then
  printf 'excerpt-writes: --large runs no TestExcerptStatementPlans\n'
else
  plans before
fi

step "start the head server, which migrates the database"
start_server head
if ((large)); then
  printf 'excerpt-writes: --large waits for no marking line: the seed records the freshness of every document it writes, so a first marking may find none to log\n'
else
  step "wait for the head server's first marking of stale excerpts"
  deadline=$((SECONDS + mark_bound))
  until marking="$(grep -m 1 -E 'dispatch: (marked stale reference excerpts owed|checked stale reference excerpts)' "$server_log")"; do
    kill -0 "$server_pid" 2>/dev/null || fail "the head server exited; $server_log holds its log"
    ((SECONDS < deadline)) || fail "the head server's log carried no marking line within $mark_bound s"
    sleep "$poll_seconds"
  done
  printf 'excerpt-writes: the head server marked: %s\n' "$marking"
fi
settle "after the head server's boot"
if ((large)); then
  report_marking
fi
measure head "$head_sha"
if ((large)); then
  printf 'excerpt-writes: --large writes no day of versions: it runs no TestExcerptStatementPlans, whose after side the day is for\n'
else
  day_of_versions
fi
step "stop the head server"
stop_server
if ((large)); then
  printf 'excerpt-writes: --large runs no analyze and no TestExcerptStatementPlans\n'
else
  step "analyze refs and artifact_versions"
  sql 'analyze refs, artifact_versions'
  plans after
fi

step "done"
