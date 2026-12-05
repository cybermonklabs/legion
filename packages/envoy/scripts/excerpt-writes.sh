#!/usr/bin/env bash
# packages/envoy/scripts/excerpt-writes.sh
#
# Measures what a document version writes to refs under two builds of Dispatch on one seeded
# database, the write measurement of dispatch://INFRA-7790: the base commit's server first, then
# the head commit's, which migrates the database at its boot. On each server it creates, through
# POST /api/v1/issues/SEED1-1/artifacts as a person, a document of a heading, one paragraph that
# cites nothing and 50 paragraphs that each cite one other issue of the seed as dispatch://<key>,
# then writes two versions of it the same way: version 2 edits only the paragraph that cites
# nothing, so it changes no excerpt, and version 3 edits only the text of the first paragraph that
# cites an issue, so it changes that one mention's excerpt. For each of the two it reads the
# document's mention rows of refs the version wrote (each row whose xmin moved) and how far
# n_tup_upd, n_tup_hot_upd and n_dead_tup of refs moved (pg_stat_user_tables). After each server
# it runs BenchmarkExcerptStatementPlans (internal/dispatch/refs) from the head commit's tree on
# the same database, which prints the plan of each excerpt statement the change alters: the before
# side after the base server, since the database is still at the base schema, and the after side
# after the head server.
#
#   scripts/excerpt-writes.sh --base <commit> --head <commit> [--scale <f>]
#
# Both commits are commits of the clone it runs in. --scale (default 1) is the seed's
# (cmd/dispatch-seed): at 1 the seed takes about an hour and twenty minutes and leaves about 14 GB.
#
# It is what a Job in the cluster's builds namespace runs, from packages/envoy of a clone, on the
# worker image, which carries Go, the PostgreSQL 18 server with pgvector and legion-testpg. Never
# run it in an issue pod: the pod's own test server already holds 127.0.0.1:5433, and the seed is
# more disk than the pod may use, so the script refuses to start where a server already answers
# there.
#
# EXCERPT_WRITES_SCRATCH (default /scratch) is the Job's scratch disk: the server's data directory
# (LEGION_TESTPG_DIR), GOCACHE, GOTMPDIR, GOMODCACHE, the two commits' trees (git archive) and
# binaries, the seed's, Postgres's and the two servers' logs, each run of the benchmark's output
# (plans-before.log, plans-after.log) and the result file (excerpt-writes.tsv) go under it.
#
# Postgres. `legion-testpg ensure` makes the cluster, its role and `vector` in template1; the script
# stops it and starts the same data directory again, with the server binaries legion-testpg runs,
# keeping the port, the socket directory, listen_addresses=127.0.0.1, the max_connections it
# serves, huge_pages=off, dynamic_shared_memory_type=mmap and jit=off, and setting what a
# measurement is taken under (cmd/dispatch/README.md, "A large test database"): fsync,
# full_page_writes and synchronous_commit on, which legion-testpg starts off; max_wal_size=8GB;
# autovacuum=off, so that n_dead_tup of refs moves only by the row versions the measured writes
# leave and no vacuum takes them back between two readings; and
#   EXCERPT_WRITES_SHARED_BUFFERS        shared_buffers, default 4GB
#   EXCERPT_WRITES_MAINTENANCE_WORK_MEM  maintenance_work_mem, default 1GB
#   EXCERPT_WRITES_EFFECTIVE_CACHE_SIZE  effective_cache_size, default 12GB
# It prints `select version()` and those settings as the server reads them.
#
# The builds are `go build` of ./cmd/dispatch (envoy-dispatch) of both commits and of
# ./cmd/dispatch-seed of the base commit, each from packages/envoy of its tree, with
# GOTOOLCHAIN=auto. The seed is the base commit's, so it migrates the new database to the base
# schema itself.
#
# Each server runs with header identity (X-Dispatch-User, trusted), NATS disabled, a fixed agent
# token that is no credential, DISPATCH_TEST_HOOKS=1 and DISPATCH_TEST_HOLD_DECISIONS_STEP=1 (the
# base seed leaves 80,000 asks and 80,000 ask_followers with node_kind null, whose boot backfill
# ran past 90 minutes at --scale 1; holding it changes nothing of documents, refs or excerpts),
# its settings in its environment and none on a command line, a home under the scratch disk, and a
# port on 127.0.0.1 the kernel chose and held until the server serves on it
# (scripts/e2e/lib/held-port.py), read back from its port file (read_port_file,
# scripts/e2e/lib/port-file.sh). Before it measures, the script waits for the server's /healthz,
# then, for the head server, for its log to carry the line its first marking of stale excerpts
# writes (`dispatch: marked stale reference excerpts owed` or `dispatch: checked stale reference
# excerpts`, naming batches and longest_batch), which it prints, and then until the counters of
# refs hold still. Each server is stopped with SIGTERM and waited for once its measurement is done,
# before the benchmark runs on the database it leaves.
#
# The counters hold still when n_tup_upd, n_tup_hot_upd and n_dead_tup of refs, each read in a
# psql session of its own every 5 s (a session reads the statistics once and keeps that snapshot),
# read the same for EXCERPT_WRITES_SETTLE_SECONDS (default 30): the boot passes and the writes'
# own background work have settled, and a backend's pending counts have reached the shared
# statistics, which an idle backend sends within 10 s. Each wait has a bound in seconds of wall
# time, read from bash's SECONDS, and a wait that passes it fails the run:
#   EXCERPT_WRITES_START_BOUND   seconds for a server's /healthz (default 1800; the head migrates)
#   EXCERPT_WRITES_MARK_BOUND    seconds for the head's marking line (default 3600)
#   EXCERPT_WRITES_SETTLE_BOUND  seconds for the counters to hold still (default 3600)
# and a server that has not exited 300 s after its SIGTERM fails the run; a server the exit trap
# stops is given the same bound and then killed. A failed run prints the last 80 lines of the log
# of the server it started last, since the scratch disk that holds the logs goes with the Job.
#
# For each version the script reads, before the write, the xmin of each of the document's mention
# rows and the three counters; writes it with the document's current token as its precondition;
# fails unless the answer is 2xx, names a version number above the one before it, and the version
# was rendered in its request (document_block_versions.version of the document is that number once
# the write answers); waits for the counters to hold still; and reads both again. It prints one
# tab-separated line per side and version:
#
#   side  commit  UTC time  version  rows written  n_tup_upd  n_tup_hot_upd  n_dead_tup
#
# the rows written being the document's mention rows whose xmin changed and the last three the
# deltas of refs' counters across the write. Each side's version 2 and version 3 are the lines the
# pull request's table holds.
#
# Every step prints what it does as an `excerpt-writes:` line. At the end the script prints the
# result table again, under a line naming its columns, and exits 0 only when every step ran. A
# failure of any step, a benchmark failure among them, exits non-zero after printing the table as
# far as it got and naming the step that failed; the logs stay under the scratch disk.
set -euo pipefail

cd "$(dirname "$0")/.."
root="$(cd ../.. && pwd)"
readonly root
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/port-file.sh
. "$root/scripts/e2e/lib/port-file.sh"

usage() {
  printf 'usage: %s --base <commit> --head <commit> [--scale <f>]\n' "$0" >&2
  exit 2
}

base=''
head=''
scale=1
while (($# > 0)); do
  case "$1" in
    --base) base="${2:?--base takes a commit}"; shift 2 ;;
    --head) head="${2:?--head takes a commit}"; shift 2 ;;
    --scale) scale="${2:?--scale takes a number}"; shift 2 ;;
    *) usage ;;
  esac
done
[[ -n "$base" && -n "$head" ]] || usage
[[ "$scale" =~ ^[0-9]+([.][0-9]+)?$ ]] || usage

for tool in go git tar curl jq psql createdb pg_isready python3 legion-testpg comm; do
  command -v "$tool" >/dev/null || { printf 'excerpt-writes: %s is required\n' "$tool" >&2; exit 1; }
done

scratch="${EXCERPT_WRITES_SCRATCH:-/scratch}"
shared_buffers="${EXCERPT_WRITES_SHARED_BUFFERS:-4GB}"
maintenance_work_mem="${EXCERPT_WRITES_MAINTENANCE_WORK_MEM:-1GB}"
effective_cache_size="${EXCERPT_WRITES_EFFECTIVE_CACHE_SIZE:-12GB}"
settle_seconds="${EXCERPT_WRITES_SETTLE_SECONDS:-30}"
settle_bound="${EXCERPT_WRITES_SETTLE_BOUND:-3600}"
start_bound="${EXCERPT_WRITES_START_BOUND:-1800}"
mark_bound="${EXCERPT_WRITES_MARK_BOUND:-3600}"
readonly poll_seconds=5 stop_bound=300
readonly server='postgres://legion_test@127.0.0.1:5433'
readonly database=excerpt_writes
readonly database_url="$server/$database?sslmode=disable"
readonly person='excerpt-writes@example.test'
readonly issue='SEED1-1'
readonly results="$scratch/excerpt-writes.tsv"
export LEGION_TESTPG_DIR="$scratch/testpg"
export LEGION_TEST_PG_DSN="$server/legion_test?sslmode=disable"
export GOCACHE="$scratch/go-build"
export GOTMPDIR="$scratch/go-tmp"
export GOMODCACHE="$scratch/go-mod"
export GOTOOLCHAIN=auto
mkdir -p "$LEGION_TESTPG_DIR" "$GOCACHE" "$GOTMPDIR" "$GOMODCACHE" "$scratch/bin" "$scratch/trees"
: >"$results"

current_step='starting'
postgres_started=0
server_pid=''
server_status=0
server_side=''
server_log=''
url=''

# step names the step the run is in and prints it, so a failure names the step it ended in.
step() {
  current_step="$*"
  printf 'excerpt-writes: %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"
}

fail() {
  printf 'excerpt-writes: %s\n' "$*" >&2
  exit 1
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
  printf 'side\tcommit\tutc\tversion\trows_written\tn_tup_upd\tn_tup_hot_upd\tn_dead_tup\n'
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

# sql runs one statement on the measured database, in a psql session of its own, and prints its
# rows unaligned, one value per line.
sql() {
  psql "$database_url" -X -A -t -q -v ON_ERROR_STOP=1 -c "$1"
}

# refs_counters prints n_tup_upd, n_tup_hot_upd and n_dead_tup of refs on one line, read in a
# session of its own, which is what makes each reading fresh.
refs_counters() {
  local counters
  counters="$(sql "select n_tup_upd || ' ' || n_tup_hot_upd || ' ' || n_dead_tup from pg_stat_user_tables
    where schemaname = 'public' and relname = 'refs'")"
  [[ "$counters" =~ ^[0-9]+\ [0-9]+\ [0-9]+$ ]] || fail "pg_stat_user_tables answered '$counters' for refs"
  printf '%s\n' "$counters"
}

# settle waits until refs' counters read the same for settle_seconds, read every poll_seconds,
# and fails once settle_bound seconds of wall time have passed.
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

# The two commits, resolved before anything starts, so a name the clone does not hold costs
# nothing.
base_sha="$(git -C "$root" rev-parse --verify --quiet "$base^{commit}")" || fail "--base $base names no commit of $root"
head_sha="$(git -C "$root" rev-parse --verify --quiet "$head^{commit}")" || fail "--head $head names no commit of $root"
readonly base_sha head_sha

# 1. The refusal, then Postgres under the measurement's settings.
step "refuse a Postgres already answering on 127.0.0.1:5433"
pg_status=0
pg_isready -q -h 127.0.0.1 -p 5433 || pg_status=$?
# 0 is a server accepting connections and 1 one starting or recovering: either holds the port.
if ((pg_status == 0 || pg_status == 1)); then
  fail "a Postgres already answers on 127.0.0.1:5433; this script starts its own there, in a Job, never beside another server (an issue pod's own)"
fi

step "make the cluster with legion-testpg ensure"
postgres_started=1
legion-testpg ensure
max_connections="$(psql "$LEGION_TEST_PG_DSN" -X -A -t -c 'show max_connections')"
[[ "$max_connections" =~ ^[0-9]+$ ]] || fail "the cluster answered max_connections '$max_connections'"
legion-testpg stop

# pgbin is the server bin directory legion-testpg runs (its bindir): PGBIN, or the newest
# /usr/lib/postgresql/<major>/bin that holds a postgres.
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
# legion-testpg made and ran the cluster with fsync off; what it wrote is flushed once before the
# server runs with fsync on, as the Postgres documentation asks of a cluster that turns it back on.
"$pgbin/initdb" --pgdata "$data" --sync-only
"$pgbin/pg_ctl" --pgdata "$data" --log "$scratch/postgres.log" --wait --timeout 300 \
  --options "-p 5433 -k $sockets -c listen_addresses=127.0.0.1 -c max_connections=$max_connections -c huge_pages=off -c dynamic_shared_memory_type=mmap -c jit=off -c fsync=on -c full_page_writes=on -c synchronous_commit=on -c shared_buffers=$shared_buffers -c maintenance_work_mem=$maintenance_work_mem -c effective_cache_size=$effective_cache_size -c max_wal_size=8GB -c autovacuum=off" \
  start
psql "$LEGION_TEST_PG_DSN" -X -A -t -c 'select version()'
psql "$LEGION_TEST_PG_DSN" -X -A -t -c "select name || ' = ' || current_setting(name) from pg_settings
  where name in ('fsync', 'full_page_writes', 'synchronous_commit', 'shared_buffers', 'maintenance_work_mem', 'effective_cache_size', 'autovacuum', 'jit')
  order by name"

# 2. The builds.
base_tree="$scratch/trees/base"
head_tree="$scratch/trees/head"

# take_tree unpacks the whole tree of a commit (git archive from the clone's root, which takes the
# whole tree where a subdirectory would take only itself) into a directory of its own.
take_tree() {
  local commit=$1 tree=$2
  rm -rf "$tree"
  mkdir -p "$tree"
  git -C "$root" archive --format=tar "$commit" | tar -x -C "$tree"
}

step "build the base commit $base_sha's envoy-dispatch and dispatch-seed"
take_tree "$base_sha" "$base_tree"
mkdir -p "$scratch/bin/base" "$scratch/bin/head"
(cd "$base_tree/packages/envoy" && go build -o "$scratch/bin/base/envoy-dispatch" ./cmd/dispatch)
(cd "$base_tree/packages/envoy" && go build -o "$scratch/bin/base/dispatch-seed" ./cmd/dispatch-seed)

step "build the head commit $head_sha's envoy-dispatch"
take_tree "$head_sha" "$head_tree"
(cd "$head_tree/packages/envoy" && go build -o "$scratch/bin/head/envoy-dispatch" ./cmd/dispatch)

# 3. The database and its seed.
step "make the database $database and seed it at --scale $scale with the base commit's dispatch-seed"
createdb -h 127.0.0.1 -p 5433 -U legion_test "$database"
seed_started=$SECONDS
seed_status=0
"$scratch/bin/base/dispatch-seed" --database-url "$database_url" --scale "$scale" >"$scratch/seed.log" 2>&1 || seed_status=$?
printf 'excerpt-writes: the seed took %s s and exited %s; its last lines:\n' "$((SECONDS - seed_started))" "$seed_status"
tail -n 25 "$scratch/seed.log"
((seed_status == 0)) || fail "the seed failed; $scratch/seed.log holds its output"

# start_server starts side's envoy-dispatch on the database and waits for its /healthz. Its
# settings reach it through the environment a subshell exports, and held-port.py hands it exactly
# those (--pass), so nothing of the Job's environment reaches it and no setting is on a command
# line.
start_server() {
  local side=$1 binary="$scratch/bin/$1/envoy-dispatch" port='' held=0 started deadline report
  server_side=$side
  server_log="$scratch/server-$side.log"
  mkdir -p "$scratch/home-$side" "$scratch/tmp-$side"
  rm -f "$scratch/port-$side"
  (
    # The agent setting is a fixed value that is no credential: the server refuses to start without
    # one, and the measurement signs in with header identity alone.
    no_credential=excerpt-writes-not-a-credential
    # The base seed leaves asks and ask_followers with node_kind null; holding the decisions step
    # keeps both servers from spending over 90 minutes backfilling them before listening and
    # touches nothing of documents, refs or reference excerpts.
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
      DISPATCH_TEST_HOLD_DECISIONS_STEP=1
    )
    export "${settings[@]}"
    exec python3 "$root/scripts/e2e/lib/held-port.py" exec --port-file "$scratch/port-$side" \
      --fd-env DISPATCH_LISTEN_FD \
      --pass PATH --pass HOME --pass TMPDIR --pass DATABASE_URL --pass DISPATCH_AGENT_TOKEN \
      --pass DISPATCH_IDENTITY --pass DISPATCH_IDENTITY_HEADER_TRUSTED --pass DISPATCH_NATS_DISABLED \
      --pass DISPATCH_LISTEN_HOST --pass DISPATCH_TEST_HOOKS --pass DISPATCH_TEST_HOLD_DECISIONS_STEP \
      --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' \
      -- "$binary"
  ) >"$server_log" 2>&1 &
  server_pid=$!
  # held-port.py writes the port file before it executes the server, so it is there at once
  # unless the helper failed; read_port_file waits port_file_seconds for it.
  read_port_file "$scratch/port-$side" "$server_pid" port || held=$?
  case $held in
    0) ;;
    1) fail "the $side server exited before its port was held; $server_log holds its log" ;;
    *) fail "no port was held for the $side server within $port_file_seconds s" ;;
  esac
  [[ "$port" =~ ^[0-9]+$ ]] || fail "the $side server's port file holds '$port'"
  url="http://127.0.0.1:$port"
  # Each attempt can take its whole --max-time against a held socket the boot has not begun to
  # accept on, so the bound is read from SECONDS, not counted in attempts. Once a minute the wait
  # prints the newest line of the server's log, so the Job's own log shows where a long boot is.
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

# end_server sends the running server SIGTERM and waits for it, at most stop_bound seconds, and
# kills it with SIGKILL past that bound. It sets server_status to the server's exit status and
# answers 1 where it had to kill the server, 0 otherwise; it fails nothing itself, so the exit trap
# can call it too.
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

# stop_server stops the running server (end_server) and fails the run where it had not exited
# stop_bound seconds after its SIGTERM.
stop_server() {
  end_server || fail "the $server_side server had not exited $stop_bound s after its SIGTERM; $server_log holds its log"
  printf 'excerpt-writes: the %s server stopped, exit status %s\n' "$server_side" "$server_status"
}

# post_document sends one upload's JSON body to the issue's artifacts as the person, writes the
# answer to a file and fails unless it is 2xx.
post_document() {
  local payload=$1 answer=$2 code
  code="$(curl -sS -o "$answer" -w '%{http_code}' --max-time 600 -X POST \
    -H "X-Dispatch-User: $person" -H 'Content-Type: application/json' \
    --data-binary "@$payload" "$url/api/v1/issues/$issue/artifacts")" || code=000
  [[ "$code" == 2?? ]] || fail "POST /api/v1/issues/$issue/artifacts answered $code: $(cat "$answer" 2>/dev/null)"
}

# document_token is the token of the document's latest version, which the next upload names as
# its precondition.
document_token() {
  local token
  token="$(curl -fsS --max-time 60 -H "X-Dispatch-User: $person" \
    "$url/api/v1/issues/$issue/artifacts/$document_slug/text" | jq -r '.token // empty')"
  [[ -n "$token" ]] || fail "GET /api/v1/issues/$issue/artifacts/$document_slug/text answered no token"
  printf '%s' "$token"
}

# document_text is the document's markdown at version: a heading, the paragraph that cites
# nothing (edited from version 2 on), and one paragraph per issue key, each citing it (the first
# edited from version 3 on).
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
    if ((index == 1 && version >= 3)); then
      printf 'Paragraph %d, which version 3 edited, cites dispatch://%s.\n\n' "$index" "$key"
    else
      printf 'Paragraph %d cites dispatch://%s.\n\n' "$index" "$key"
    fi
  done
}

# mention_xmins writes each of the document's mention rows of refs, its target and its xmin, in
# byte order, which comm reads.
mention_xmins() {
  sql "select r.to_kind || '/' || r.to_id || ' ' || r.xmin::text from refs r
    where r.from_kind = 'artifact' and r.from_id = '$document_id'" | LC_ALL=C sort >"$1"
}

# write_version writes version of the document over the API and prints its result line.
write_version() {
  local version=$1 commit=$2 dir=$3 token at number rendered written counters
  local upd hot dead upd_after hot_after dead_after
  step "measure $server_side: write version $version of $document_name"
  token="$(document_token)"
  document_text "$version" >"$dir/v$version.md"
  jq -n --arg name "$document_name" --rawfile content "$dir/v$version.md" --arg token "$token" \
    '{name: $name, content: $content, precondition: {document: $token}}' >"$dir/v$version.json"
  mention_xmins "$dir/v$version.before"
  # Each reading is taken into a variable first: a failed read inside a here-string would leave
  # read its empty answer and no error to stop on.
  counters="$(refs_counters)"
  read -r upd hot dead <<<"$counters"
  at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  post_document "$dir/v$version.json" "$dir/v$version.answer"
  number="$(jq -r '.version.number // empty' "$dir/v$version.answer")"
  if ! [[ "$number" =~ ^[0-9]+$ ]] || ((number <= document_version)); then
    fail "the write of version $version answered version '$number', not one above $document_version: $(cat "$dir/v$version.answer")"
  fi
  rendered="$(sql "select coalesce(version, 0) from document_block_versions where artifact_id = '$document_id'")"
  [[ "$rendered" == "$number" ]] ||
    fail "version $number was not rendered in its request: document_block_versions.version of $document_id reads '$rendered' once the write answered"
  document_version=$number
  settle "after version $number on the $server_side server"
  counters="$(refs_counters)"
  read -r upd_after hot_after dead_after <<<"$counters"
  mention_xmins "$dir/v$version.after"
  written="$(LC_ALL=C comm -13 "$dir/v$version.before" "$dir/v$version.after" | wc -l)"
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$server_side" "$commit" "$at" "$number" "$((written))" \
    "$((upd_after - upd))" "$((hot_after - hot))" "$((dead_after - dead))" >>"$results"
  printf 'excerpt-writes: result\t%s\n' "$(tail -n 1 "$results")"
}

# measure creates the side's document on the running server and measures its versions 2 and 3.
measure() {
  local side=$1 commit=$2 dir="$scratch/measure-$1" keys mentions
  mkdir -p "$dir"
  step "measure $side: read 50 issue keys"
  keys="$(sql "select key from issues where key <> '$issue' order by key limit 50")"
  mapfile -t issue_keys <<<"$keys"
  ((${#issue_keys[@]} == 50)) || fail "the database holds ${#issue_keys[@]} issues besides $issue, not 50"
  document_name="excerpt-writes-$side.md"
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
  settle "after $document_name was created on the $side server"
  mentions="$(sql "select count(*) from refs where from_kind = 'artifact' and from_id = '$document_id'")"
  ((mentions == 50)) || fail "$document_name holds $mentions mention rows of refs, not its 50"
  write_version 2 "$commit" "$dir"
  write_version 3 "$commit" "$dir"
}

# plans runs BenchmarkExcerptStatementPlans from the head tree on the database, its output to a
# file and to the log, and fails unless it passed and printed a row of the side the schema holds.
plans() {
  local side=$1 output="$scratch/plans-$1.log" status
  step "run BenchmarkExcerptStatementPlans from the head tree on the database, the $side side"
  # The benchmark's own status, read from PIPESTATUS: tee's would say only that the file was
  # written.
  set +e
  (cd "$head_tree/packages/envoy" && DISPATCH_BENCH_DATABASE_URL="$database_url" \
    go test -count=1 -v -timeout 2h -run '^$' -bench '^BenchmarkExcerptStatementPlans$' -benchtime 1x ./internal/dispatch/refs/) 2>&1 | tee "$output"
  status=${PIPESTATUS[0]}
  set -e
  ((status == 0)) || fail "BenchmarkExcerptStatementPlans failed (status $status); $output holds its output"
  grep -q "reference excerpts: .*: the $side text, " "$output" ||
    fail "BenchmarkExcerptStatementPlans printed no row of the $side side; $output holds its output"
}

# 4. The base side.
step "start the base server"
start_server base
settle "after the base server's boot"
measure base "$base_sha"
step "stop the base server"
stop_server
plans before

# 5. The head side.
step "start the head server, which migrates the database"
start_server head
step "wait for the head server's first marking of stale excerpts"
deadline=$((SECONDS + mark_bound))
until marking="$(grep -m 1 -E 'dispatch: (marked stale reference excerpts owed|checked stale reference excerpts)' "$server_log")"; do
  kill -0 "$server_pid" 2>/dev/null || fail "the head server exited; $server_log holds its log"
  ((SECONDS < deadline)) || fail "the head server's log carried no marking line within $mark_bound s"
  sleep "$poll_seconds"
done
printf 'excerpt-writes: the head server marked: %s\n' "$marking"
settle "after the head server's boot"
measure head "$head_sha"
step "stop the head server"
stop_server
plans after

step "done"
