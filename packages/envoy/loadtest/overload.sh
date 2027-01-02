#!/usr/bin/env bash
# The overload check on one machine: two Dispatch servers of one build behind one address, Postgres,
# the event bus and the load generator, each on CPUs of its own (overload.md says how to run it).
#
#   overload.sh prepare            build both servers, fill and copy the rows, make the credentials; a
#                                  second prepare goes on at the stage at which the first one stopped
#   overload.sh install base|head  set the rows back and start two servers of that build
#   overload.sh run NAME RATE STEPS [loadgen run flags]
#                                  one run of STEPS at RATE times the mix's hour, and its verdict
#   overload.sh search             the highest load that the base holds
#   overload.sh series base|head [LOAD]  that load, twice it, that load again and a frozen database; the base
#                                  first, since it settles the load
#   overload.sh page base|head [POOLS]  a live page while the pools that requests use, or the named ones, are held for 20 s
#   overload.sh four|burst|overload|stalls [base|head]
#   overload.sh live base|head [LOAD]  the live pages reconnect at once, and the database freezes with them open
#                                  other parts, which `all` leaves out
#   overload.sh burst base|head SEED
#                                  the burst with other arrivals than the check's own, kept beside it
#   overload.sh all                prepare, search, the series and the live page on the base and on the
#                                  head, report
#   overload.sh listener           what the loss of the listener costs GitHub's deliveries
#   overload.sh report             one page of every verdict so far
#   overload.sh stop               stop everything
#
# Environment:
#   OVERLOAD_BASE_SRC, OVERLOAD_HEAD_SRC  checkouts of the two builds (required by prepare)
#   OVERLOAD_BRIDGE        the builds that take the rig's schema to a head that starts from a baseline, in their
#                          order: a commit that holds each migration which that baseline covers, and each whose
#                          first start copies rows that a later migration asks for (default: two of 1 January 2027)
#   OVERLOAD_MIX, OVERLOAD_MIX_HOUR       the mix file, a path or a name in testdata/mix, and its UTC
#                          hour (default: mix-2026-12-29-routes.json, 0)
#   OVERLOAD_SEARCH_PROFILE  what the searches look for: a search profile, a path or a name in
#                          testdata/mix (default search-profile.json; empty: two common words each)
#   OVERLOAD_LARGE_ISSUES  on: the seed holds 20 issues of production's size, and the mix reads and edits
#                          them; off: small issues alone (default on)
#   OVERLOAD_MULTIPLE      copies of the made-up rows (default 4)
#   OVERLOAD_INBOX_COPIES  how many copies' questions and threads one person's Inbox holds (default 1)
#   OVERLOAD_BURST         the burst's multiple of the mean rate (default 4.6: production's busiest
#                          10 s of the peak hour of 24 to 31 December 2026)
#   OVERLOAD_LIVE_PAGES    live pages that stand open in the live part (default 150)
#   OVERLOAD_CPUS          CPUs of each part (default "server=4 worker=9 postgres=8 generator=8 address=4
#                          proxy=4 rest=4": Postgres is a quarter of production's, so that it is used up)
#   OVERLOAD_MEMORY_GIB    memory limit of each server (default 24)
#   OVERLOAD_WORKER_MEMORY_GIB  memory limit of the worker (default 47)
#   OVERLOAD_MINUTE_SCALE  1 for the check's own lengths; a trial may shorten each to one minute (default 1).
#                          A trial may share its machine: work outside it is then told and voids no run
#   OVERLOAD_WARMUP        the load before each run that does not count (default 5m)
#   OVERLOAD_FIRST_RATE    the search's first rate (default 6)
#   OVERLOAD_PG_MEMORY     directory in memory that holds Postgres's data and log (default /dev/shm/overload-pg)
#   OVERLOAD_PG_BUFFERS    shared_buffers (default 8GB)
#   OVERLOAD_PG_SETTINGS   more lines for postgresql.conf, for a run that asks what Postgres did
#   OVERLOAD_DELIVERIES    GitHub's deliveries a second in the listener part (default 117: a tenth of
#                          the 4.2 million an hour of the test at ten times)
#   OVERLOAD_LISTENER_GONE seconds between the listener's end and its next start (default 0)
#   OVERLOAD_LEFT_OUT      entries of the mix that the rig cannot send, separated by commas, beside those
#                          that prepare finds and names in left-out.txt
#   OVERLOAD_UNSENT        entries of the mix that no run sends, separated by commas (default: POST
#                          /api/v1/deploys, since each recorded deploy writes an event to each
#                          issue with an open production check, a fifth of the made-up ones, and
#                          reads of all events then wait for those writes)
#   OVERLOAD_MOST          the highest overload, as a multiple of the highest load (default 4)
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source=packages/envoy/loadtest/common.sh
# shellcheck disable=SC1091
source "$here/common.sh"
[ "${1:-}" != --help ] && [ "${1:-}" != -h ] || help_text
[ $# -gt 0 ] || usage
resolve_paths
export LOADTEST_ROOT=$ROOT LOADTEST_PG_DIRECT=1
OV=$ROOT/overload
BIN=$ROOT/bin
LOADGEN=$BIN/loadgen
STACK=$ROOT/stack.json
RUNS=$OV/runs
STATE=$OV/state.json
MIX=${OVERLOAD_MIX:-mix-2026-12-29-routes.json}
[[ $MIX == */* ]] || MIX=$here/testdata/mix/$MIX
MIX_GIVEN=$MIX
UNSENT=${OVERLOAD_UNSENT-POST /api/v1/deploys}
SEARCH_PROFILE=${OVERLOAD_SEARCH_PROFILE-search-profile.json}
[[ -z $SEARCH_PROFILE || $SEARCH_PROFILE == */* ]] || SEARCH_PROFILE=$here/testdata/mix/$SEARCH_PROFILE
MIX_HOUR=${OVERLOAD_MIX_HOUR:-0}
[[ $MIX_HOUR != [0-9] ]] || MIX_HOUR=0$MIX_HOUR
SCALE=${OVERLOAD_MINUTE_SCALE:-1}
WARMUP=${OVERLOAD_WARMUP:-5m}
BRIDGE=${OVERLOAD_BRIDGE:-ef1e674e1dcd95011b7541b554dcde125fcaa93c d30b62b0f5f7e52811827a78a9bb3ea7e8ffb44d}
CPUS=${OVERLOAD_CPUS:-server=4 worker=9 postgres=8 generator=8 address=4 proxy=4 rest=4}
declare -A CPU_COUNT=([worker]=2) CPU_LIST=()

lay_out_cpus() {
  local item part n next=0
  local -a all
  mapfile -t all < <(pod_cpus | sort -nu)
  for item in $CPUS; do CPU_COUNT[${item%%=*}]=${item#*=}; done
  for part in server0 server1 postgres generator address proxy rest worker; do
    n=${CPU_COUNT[${part%[01]}]:-}
    [[ $n =~ ^[1-9][0-9]*$ ]] || die "OVERLOAD_CPUS='$CPUS' gives ${part%[01]} no number of CPUs"
    ((next + n <= ${#all[@]})) || die "OVERLOAD_CPUS='$CPUS' asks for more than the ${#all[@]} CPUs of this machine"
    CPU_LIST[$part]=$(IFS=,; echo "${all[*]:next:n}")
    next=$((next + n))
  done
}
lay_out_cpus
export LOADTEST_SERVER_CPUS=${CPU_LIST[postgres]} LOADTEST_GENERATOR_CPUS=${CPU_LIST[generator]}

port() { jq -er --arg n "$1" '.ports[$n]' "$STACK"; }
state() { jq -er "$1" "$STATE" 2>/dev/null; }
state_set() {
  local next
  [ -f "$STATE" ] || echo '{}' >"$STATE"
  next=$(jq "$@" "$STATE")
  printf '%s\n' "$next" >"$STATE"
}
pg() {
  local db=$1
  shift
  "$(jq -r .pg_bindir "$STACK")/psql" -X -q -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$(port postgres)" -U postgres -d "$db" "$@"
}
whole() { local m; m=$(minutes "$1"); printf '%s\n' "${m%m}"; }
minutes() { printf '%sm\n' "$(awk -v n="$1" -v s="$SCALE" 'BEGIN { m = int(n * s + 0.5); print (m < 1 ? 1 : m) }')"; }
times() { awk -v a="$1" -v b="$2" 'BEGIN { printf "%.4g\n", a * b }'; }
background() {
  local name=$1 cpus=$2 log=$3
  shift 3
  setsid taskset -c "$cpus" "$@" >>"$log" 2>&1 </dev/null &
  echo $! >"$OV/$name.pid"
}
end_background() {
  local pid
  pid=$(cat "$OV/$1.pid" 2>/dev/null) || return 0
  kill "$pid" 2>/dev/null || true
  for _ in $(seq 1 700); do
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.1
  done
  rm -f "$OV/$1.pid"
}

build_server() {
  local name=$1 src=$2 commit
  [ -d "$src/packages/envoy/cmd/dispatch" ] || die "$name: $src holds no packages/envoy/cmd/dispatch"
  commit=$(git -C "$src" rev-parse HEAD) || die "$name: $src is no checkout"
  note "building the $name server at $commit"
  # The build under test names its own Go version, which can be newer than the machine's.
  (cd -- "$src/packages/envoy" && GOTOOLCHAIN=auto GOFLAGS=-buildvcs=false go build -o "$OV/dispatch-$name" ./cmd/dispatch)
  state_set --arg n "$name" --arg c "$commit" --arg s "$(sha256_of "$OV/dispatch-$name")" '.builds[$n] = {commit: $c, sha256: $s}'
}

pin() {
  local list=$1 pid=$2 child
  taskset -acp "$list" "$pid" >/dev/null
  for child in $(pgrep -P "$pid"); do pin "$list" "$child"; done
}

# stack.sh looks for free ports first, so what this script put on them ends before it starts.
start_parts() {
  local name
  for name in proxy broker listener; do end_background "$name"; done
  "$here/stack.sh" start
  for name in nats listener issuer; do
    pin "${CPU_LIST[rest]}" "$(cat "$ROOT/run/$name.pid")"
  done
  "$here/stack.sh" stop proxy
  background proxy "${CPU_LIST[proxy]}" "$OV/proxy.log" "$LOADGEN" proxy -listen "127.0.0.1:$(port proxy)" -target "127.0.0.1:$(port postgres)" \
    -rtt "${OVERLOAD_PROXY_RTT:-1ms}" -control "127.0.0.1:$(port proxy_stats)"
  if [ -f "$OV/secrets/introspections.json" ]; then
    background broker "${CPU_LIST[rest]}" "$OV/broker.log" "$LOADGEN" stub-broker -listen "127.0.0.1:$(port envoy_proxy)" -token-file "$OV/secrets/broker-account-token" \
      -introspections "$OV/secrets/introspections.json" -no-record "made-up rows of the overload check" -latency 5ms
    wait_port "$(port envoy_proxy)" broker
  fi
  wait_port "$(port proxy)" proxy
}
wait_port() {
  local i
  for i in $(seq 1 300); do
    ! (: <"/dev/tcp/127.0.0.1/$1") 2>/dev/null || return 0
    sleep 0.1
  done
  tail -n 5 "$OV/$2.log" >&2
  die "the $2 did not listen on port $1 within 30 s"
}

# The servers' environment is the one that stack.sh gives Dispatch, with ports and CPUs of their own.
# As in production, the two servers run the roles api and rooms, and process 2 is the worker beside them.
write_server_env() {
  local i pid var procs roles
  LOADTEST_DISPATCH_ENV=$OV/broker.env "$here/stack.sh" start-dispatch "$OV/first-start.log"
  pid=$(cat "$ROOT/run/dispatch.pid")
  for i in 0 1 2; do
    procs=${CPU_COUNT[server]} roles=api,rooms
    [ "$i" != 2 ] || procs=${CPU_COUNT[worker]} roles=worker
    (
      umask 077
      printf '%s\n' "DISPATCH_ROLES=$roles"
      while IFS= read -r -d '' var; do
        case $var in
          DATABASE_URL=*) var="DATABASE_URL=postgres://postgres@127.0.0.1:$(port proxy)/dispatch?sslmode=disable" ;;
          DISPATCH_PORT=*) var=DISPATCH_PORT=$(server_port "$i") ;;
          DISPATCH_PPROF_PORT=*) var=DISPATCH_PPROF_PORT=$(pprof_port "$i") ;;
          GOMAXPROCS=*) var=GOMAXPROCS=$procs ;;
          DISPATCH_ROLES=*) continue ;;
        esac
        printf '%s\n' "$var"
      done <"/proc/$pid/environ" >"$OV/server-$i.env"
    )
  done
  "$here/stack.sh" stop dispatch
}
server_port() { echo $(($(port pprof) + 40 + $1)); }
pprof_port() { echo $(($(server_port "$1") + 10)); }

# stage NAME COMMAND: runs one stage of prepare, unless an earlier prepare on this root ended it.
stage() {
  local name=$1
  shift
  if [ "$(state ".stages.$name")" = true ]; then
    note "prepare: $name was done before"
    return
  fi
  note "prepare: $name"
  "$@"
  state_set --arg n "$name" '.stages[$n] = true'
}

prepare_stack() {
  local memory=${OVERLOAD_PG_MEMORY:-/dev/shm/overload-pg}
  mkdir -p "$RUNS" "$memory"
  [ -e "$ROOT/pg" ] || ln -s "$memory" "$ROOT/pg"
  # The rows are written and copied with the rig's own build: the copy knows the rig's schema, and the
  # two builds under test may be newer. The head's migrate step then takes the rows to its schema.
  "$here/stack.sh" setup
  cat >>"$ROOT/pg/data/postgresql.conf" <<EOF

# overload.sh: no statement log, and room for a run without a checkpoint that stalls it.
log_min_duration_statement = -1
log_lock_waits = off
max_connections = 1000
shared_buffers = ${OVERLOAD_PG_BUFFERS:-8GB}
effective_cache_size = ${OVERLOAD_PG_BUFFERS:-8GB}
max_wal_size = 16GB
checkpoint_timeout = 15min
log_autovacuum_min_duration = 0
${OVERLOAD_PG_SETTINGS:-}
EOF
}

prepare_builds() {
  build_server base "$OVERLOAD_BASE_SRC"
  build_server head "$OVERLOAD_HEAD_SRC"
}

# The pass that packs stored document versions stays off: the copy cannot repeat a packed version,
# and on the copied rows the pass would keep the background busy for hours, on both builds.
prepare_seed() {
  start_parts
  printf '%s\n' DISPATCH_VERSION_PASS=off >"$OV/seed.env"
  LOADTEST_LARGE_ISSUES=${OVERLOAD_LARGE_ISSUES:-on} LOADTEST_DISPATCH_ENV=$OV/seed.env "$here/stack.sh" seed
}

prepare_copy() {
  local taken
  taken=$(jq -er .created_at "$ROOT/seed.meta.json")
  note "copying the seed ${OVERLOAD_MULTIPLE:-4} times"
  taskset -c "${CPU_LIST[generator]}" "$LOADGEN" overload-copy -stack "$STACK" -database dispatch_seed -multiple "${OVERLOAD_MULTIPLE:-4}" -recovery-point "$taken" -out "$OV"
}

prepare_credentials() {
  (
    umask 077
    mkdir -p "$OV/secrets"
    chmod 700 "$OV/secrets"
    openssl rand -hex 24 >"$OV/secrets/broker-account-token"
    jq -r .dispatch_token "$STACK" >"$OV/secrets/token"
    jq -r .listener_token "$STACK" >"$OV/secrets/listener-token"
    printf 'postgres://postgres@127.0.0.1:%s/dispatch?sslmode=disable\n' "$(port postgres)" >"$OV/secrets/pg"
  )
  "$LOADGEN" overload-credentials -stack "$STACK" -database dispatch_seed -copy "$OV/copy.json" -out "$OV/secrets" -lifetime 168h
  printf '%s\n' DISPATCH_VERSION_PASS=off "DISPATCH_AGENT_SECRETS_URL=http://127.0.0.1:$(port envoy_proxy)" "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=$OV/secrets/broker-account-token" >"$OV/broker.env"
  pg postgres -c 'drop database if exists dispatch' -c 'alter database dispatch_seed rename to dispatch'
}

prepare_processes() {
  start_parts
  write_server_env
}

prepare_people() {
  local people=$(((${OVERLOAD_MULTIPLE:-4} + ${OVERLOAD_INBOX_COPIES:-1} - 1) / ${OVERLOAD_INBOX_COPIES:-1}))
  note "sharing out the questions and threads of each person among $people"
  pg dispatch --single-transaction -v people="$people" -f - <<'SQL'
create function pg_temp.shared(login text, owner text, people int) returns text language sql immutable
  return login || coalesce('-' || nullif(abs(hashtext(owner)::bigint) % people, 0), '');
update asks a
set asked_of = pg_temp.shared(w.person, w.owner, :people), asked_of_by = w.person, asked_of_at = a.created_at
from (
  select a.id, coalesce(a.issue_key, a.artifact_id::text) as owner, coalesce(a.asked_of, i.assignee, p.default_assignee) as person
  from asks a
  left join issues i on i.key = a.issue_key
  left join artifacts ar on ar.id = a.artifact_id
  left join projects p on p.key = coalesce(i.project_key, ar.project_key)
  where a.state = 'open'
) w
where w.id = a.id and pg_temp.shared(w.person, w.owner, :people) <> w.person;
update user_threads t
set login = pg_temp.shared(t.login, coalesce(t.issue_key, t.artifact_id::text), :people)
where pg_temp.shared(t.login, coalesce(t.issue_key, t.artifact_id::text), :people) <> t.login;
SQL
  pg dispatch -At -F ' ' -c "select login, count(*) filter (where replied_at is not null and dismissed_at is null), count(*) filter (where unread), count(*) from user_threads group by 1 order by 1" |
    while read -r login inbox unread all; do note "$login has $inbox threads in the Inbox, $unread unread, $all in all"; done
}
# A build refuses a database that lacks a migration which its baseline covers, and holds no file of it.
# The rig's schema is older than that baseline, so a build that still holds the files goes before the head.
prepare_bridge() {
  local commit src
  [ ! -f "$OVERLOAD_HEAD_SRC/packages/envoy/internal/dispatch/store/migrations/0001_init.up.sql" ] || return 0
  for commit in $BRIDGE; do
    src=$ROOT/src-bridge-${commit:0:12}
    note "the head starts from a baseline; $commit takes the rows on towards it"
    git -C "$here" cat-file -e "$commit^{commit}" 2>/dev/null || git -C "$here" fetch --quiet --depth 1 https://github.com/cybermonklabs/legion.git "$commit"
    [ -d "$src" ] || git -C "$here" worktree add --quiet --detach "$src" "$commit" >&2
    stop_servers
    build_server bridge "$src"
    migrate bridge
    start_servers bridge
    [ "$commit" != "${BRIDGE##* }" ] || wait_copied
    wait_quiet "the first start of ${commit:0:12} on the copied rows"
    stop_servers
    # A base that is this same build then runs on its own schema, as it did when it was main.
    [ "$(git -C "$OVERLOAD_BASE_SRC" rev-parse HEAD)" = "$commit" ] || continue
    end_background sampler
    pg dispatch -c 'vacuum analyze'
    analyze_as_production
    pg postgres -c 'drop database if exists dispatch_seed_base' -c 'create database dispatch_seed_base template dispatch'
  done
}

# A later build refuses rows whose delivery state the builds before it have not copied from the events. The
# last bridge copies them; the table can stand there before, from a step of the head that ended early.
wait_copied() {
  local began=$SECONDS
  [ -n "$(pg dispatch -At -c "select to_regclass('public.event_delivery_rollout')")" ] || return 0
  until [ "$(pg dispatch -At -c 'select seeded from event_delivery_rollout where one')" = t ]; do
    ((SECONDS - began < 1800)) || die "the delivery state of the old events was not copied within 1800 s: $(pg dispatch -At -c 'select event_delivery_rollout from event_delivery_rollout')"
    sleep 5
  done
  note "the delivery state of the old events is copied after $((SECONDS - began)) s: $(pg dispatch -At -c 'select count(*) from event_delivery_state') rows"
}

prepare_schema() {
  prepare_bridge
  stop_servers
  migrate head
  start_servers head
  wait_quiet "the head's first start on the copied rows"
  stop_servers
  migrate base
}

# Autovacuum analyzes a table once a tenth of its rows have changed. The copied tables are a small part
# of production's, so the traffic would bring that on many times as often, and each time every session
# plans its statements on that table again. Each large one gets the count that its size in production gives.
analyze_as_production() {
  local rows
  rows=$(awk -v q="'" '{ printf "%s(%s%s%s, %d)", sep, q, $1, q, $2; sep = ", " }' "$here/testdata/overload-rows.tsv")
  pg dispatch <<SQL
select format('alter table public.%I set (autovacuum_analyze_scale_factor = 0, autovacuum_analyze_threshold = %s)', c.relname, r.rows / 10)
from (values $rows) r(name, rows) join pg_class c on c.relname = r.name and c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
where c.reltuples >= 10000 and c.reltuples < r.rows \\gexec
SQL
  note "tables that are analyzed after as many changes as in production: $(pg dispatch -At -c "select count(*) from pg_class where reloptions::text like '%autovacuum_analyze_threshold%'")"
}

prepare_template() {
  end_background sampler
  pg dispatch -c 'vacuum analyze'
  analyze_as_production
  pg postgres -c 'alter database dispatch rename to dispatch_seed'
}

# What the base answers already would make the control prove less.
base_refusals() {
  grep -rlE '"(OVERLOADED|DATABASE_BUSY)"' "$OVERLOAD_BASE_SRC/packages/envoy/internal/dispatch" "$OVERLOAD_BASE_SRC/packages/envoy/cmd/dispatch" --include='*.go' --exclude='*_test.go' | grep -v /toolspec/ | sed "s|^$OVERLOAD_BASE_SRC/||" | paste -sd ' ' || true
}

prepare_record() {
  state_set --arg f "$(base_refusals)" '.base_refusals = $f'
  count_rows
  own_mix
  "$LOADGEN" replay-plan -source mix -mix "$MIX" -copy "$OV/copy.json" -mix-hour "$MIX_HOUR" -rate-multiple 1 -session-multiple 1 -duration 1m >"$OV/plan.json"
  {
    jq -r '.left_out[]?.name' "$OV/plan.json"
    tr ',' '\n' <<<"${OVERLOAD_LEFT_OUT:-},$UNSENT"
    [ ! -f "${MIX_GIVEN%.json}.left-out.txt" ] || cat "${MIX_GIVEN%.json}.left-out.txt"
  } | awk 'NF' | sort -u >"$OV/left-out.txt"
  note "named before the first run as entries that the rig cannot send: $(wc -l <"$OV/left-out.txt")"
}

cmd_prepare() {
  [ -n "${OVERLOAD_BASE_SRC:-}" ] && [ -n "${OVERLOAD_HEAD_SRC:-}" ] || die "prepare needs OVERLOAD_BASE_SRC and OVERLOAD_HEAD_SRC"
  local started=$SECONDS name
  for name in stack builds seed copy credentials people processes schema template record; do
    stage "$name" "prepare_$name"
  done
  state_set --argjson s "$((SECONDS - started))" --arg m "${OVERLOAD_MULTIPLE:-4}" --arg mix "$(sha256_of "$MIX_GIVEN")" '.prepared = {seconds: $s, multiple: $m, mix_sha256: $mix}'
  note "prepared in $((SECONDS - started)) s"
}

# migrate BUILD: its migrate step. An older build's step leaves a newer schema as it is.
migrate() {
  local -a env
  mapfile -t env <"$OV/server-0.env"
  env -i "${env[@]}" taskset -c "${CPU_LIST[server0]}" "$OV/dispatch-$1" migrate >>"$OV/migrate-$1.log" 2>&1 ||
    { tail -n 20 "$OV/migrate-$1.log" >&2; die "the migrate step of $1 failed"; }
}

count_rows() {
  pg dispatch_seed -c analyze
  # reltuples, since production's side of the record is read the same way: an estimate of the last ANALYZE, -1 before the first.
  pg dispatch_seed -At -F $'\t' -c "select relname, reltuples::bigint, relkind, relispartition from pg_class where relkind in ('r','p') and relnamespace = 'public'::regnamespace order by 2 desc" >"$OV/rows.tsv"
  local bare
  bare=$(pg dispatch_seed -At -c "select count(*) from artifacts a where kind = 'doc' and not exists (select 1 from doc_updates u where u.artifact_id = a.id)
    and not exists (select 1 from doc_snapshots s where s.artifact_id = a.id)")
  state_set --arg n "$bare" --arg i "$(awk '$1 == "issues" { print $2 }' "$OV/rows.tsv")" '.rows = {issues: ($i | tonumber), documents_without_editor_state: ($n | tonumber)}'
  note "rows: $(jq -c .rows "$STATE")"
}

start_servers() {
  local build=$1 i dir=$OV/servers-$1
  mkdir -p "$dir"
  rm -f "$OV/pods-state.json"
  jq -n --arg listen "127.0.0.1:$(port dispatch)" --arg dir "$dir" --arg ov "$OV" --arg bin "$OV/dispatch-$build" --argjson limit "$((${OVERLOAD_MEMORY_GIB:-24} << 30))" \
    --arg c0 "${CPU_LIST[server0]}" --arg c1 "${CPU_LIST[server1]}" --argjson p0 "$(server_port 0)" --argjson p1 "$(server_port 1)" \
    --arg c2 "${CPU_LIST[worker]}" --argjson p2 "$(server_port 2)" --argjson worker_limit "$((${OVERLOAD_WORKER_MEMORY_GIB:-47} << 30))" \
    '{listen: [$listen], events: ($ov + "/pods-events.jsonl"), state: ($ov + "/pods-state.json"), pods: [
      {name: "dispatch-0", binary: $bin, env_file: ($ov + "/server-0.env"), cpus: $c0, port: $p0, log: ($dir + "/server-0.log"), memory_limit: $limit},
      {name: "dispatch-1", binary: $bin, env_file: ($ov + "/server-1.env"), cpus: $c1, port: $p1, log: ($dir + "/server-1.log"), memory_limit: $limit},
      {name: "worker", binary: $bin, env_file: ($ov + "/server-2.env"), cpus: $c2, port: $p2, log: ($dir + "/worker.log"), memory_limit: $worker_limit, aside: true}]}' >"$OV/pods.json"
  background pods "${CPU_LIST[address]}" "$OV/pods.log" "$LOADGEN" pods -spec "$OV/pods.json"
  for i in $(seq 1 300); do
    if jq -e 'length == 3 and all(.[]; .ready)' "$OV/pods-state.json" >/dev/null 2>&1; then
      state_set --arg b "$build" '.installed = $b'
      note "two servers and a worker of $build are ready after $i s"
      return
    fi
    sleep 1
  done
  tail -n 20 "$OV/pods.log" >&2
  die "the servers of $build were not ready within 300 s"
}
stop_servers() { end_background pods; }

sampling() {
  end_background sampler
  background sampler "${CPU_LIST[rest]}" "$OV/sampler.log" "$LOADGEN" overload-sample -pods "$OV/pods-state.json" -out "$OV/samples.jsonl" -pools-out "$OV/pools.jsonl" -pg-file "$OV/secrets/pg"
}

# wait_quiet: the servers and Postgres together used under one CPU in each of the last two minutes.
wait_quiet() {
  local began=$SECONDS bound=${OVERLOAD_QUIET_SECONDS:-3600} used told=$SECONDS
  sampling
  while ((SECONDS - began < bound)); do
    sleep 15
    used=$(tail -n 25 "$OV/samples.jsonl" | jq -s --argjson from "$(($(date +%s) - (SECONDS - began)))" '
      map(select((.at[0:19] + "Z" | fromdate) >= $from)) | if length < 24 then 99 else
      ([(.[-1].cpu_s, .[0].cpu_s) | [to_entries[] | select(.key == "postgres" or (.key | startswith("server:"))) | .value] | add] | .[0] - .[1]) /
      ((.[-1].at[0:19] + "Z" | fromdate) - (.[0].at[0:19] + "Z" | fromdate)) end')
    if awk -v u="$used" 'BEGIN { exit !(u < 1) }'; then
      note "quiet after $((SECONDS - began)) s ($1): $used CPUs"
      return
    fi
    if ((SECONDS - told >= 180)); then
      told=$SECONDS
      note "not quiet yet ($1): the servers and Postgres use $(tail -n 13 "$OV/samples.jsonl" | jq -sc '(.[-1].at[0:19] + "Z" | fromdate) - (.[0].at[0:19] + "Z" | fromdate) as $s | .[0].cpu_s as $a | .[-1].cpu_s | with_entries(select(.key == "postgres" or (.key | startswith("server:"))) | .value = ((.value - ($a[.key] // 0)) / $s * 10 | round / 10))') CPUs"
    fi
  done
  die "$1: the servers and Postgres still used $used CPUs after $bound s"
}

cmd_install() {
  local build=$1 rows=dispatch_seed
  [ "$build" != base ] || [ "$(pg postgres -At -c "select count(*) from pg_database where datname = 'dispatch_seed_base'")" = 0 ] || rows=dispatch_seed_base
  [ -x "$OV/dispatch-$build" ] || die "no build $build; prepare makes base and head"
  stop_servers
  end_background sampler
  "$here/stack.sh" stop listener nats
  pg postgres -c 'drop database if exists dispatch' -c "create database dispatch template $rows"
  "$LOADGEN" trigger-sql | pg dispatch -f - >/dev/null
  start_parts
  migrate "$build"
  rm -rf "$OV/servers-$build"
  start_servers "$build"
  wait_quiet "$build after the reset"
}

# cmd_restart: the servers and the worker of the installed build start again on the rows as they are.
# Beside a run from a fresh copy it tells what an empty database cache costs from what a server's own
# empty memory costs.
cmd_restart() {
  local build
  build=$(state .installed) || die "no build is installed"
  stop_servers
  start_servers "$build"
  wait_quiet "$build after the restart"
}

# cmd_rebuild BUILD COMMIT: that build at another commit, on the rows that prepare made. It is for a
# first look at a repair: the copied rows keep the schema of the builds that prepare had.
cmd_rebuild() {
  local src=$ROOT/src-$1-${2:0:12} repo
  repo=$(git -C "$here" rev-parse --show-toplevel)
  git -C "$repo" cat-file -e "$2^{commit}" 2>/dev/null || git -C "$repo" fetch --quiet --depth 1 https://github.com/cybermonklabs/legion.git "$2"
  [ -d "$src" ] || git -C "$repo" worktree add --quiet --detach "$src" "$2" >&2
  build_server "$1" "$src"
}

# cmd_lab: each line of testdata/overload-lab.txt that it has not run yet, as shell in this script, with
# o for the script itself. Then it fails, so that the Job takes the next commit of the rig and its new lines.
cmd_lab() {
  local line ran=$OV/lab-ran.txt
  touch "$ran"
  while read -r line; do
    [ -n "$line" ] && [[ $line != \#* ]] && ! grep -qxF -- "$line" "$ran" || continue
    printf '%s\n' "$line" >>"$ran"
    note "lab from $(date -u +%T): $line"
    (eval "$line") </dev/null || note "lab: that line failed"
  done <"$here/testdata/overload-lab.txt"
  die "the lab waits for its next lines"
}
o() { "$here/overload.sh" "$@"; }

# look NAME: what sessions, statements and goroutines did in the run NAME, for the log.
look() {
  local from to
  from=$(date -u -d "$(jq -r '.[0].from' "$RUNS/$1/overload-steps.json")" +%s)
  to=$(stat -c %Y "$RUNS/$1/verdict.json")
  python3 -I "$here/job/overload_lab.py" sessions "$OVERLOAD_OUT" "$from" "$to" || true
  python3 -I "$here/job/overload_lab.py" statements "$OVERLOAD_OUT" "$from" "$to" || true
  python3 -I "$here/job/overload_lab.py" session-writes "$OVERLOAD_OUT" "$from" "$to" || true
}

# each_window RUN BUILD: the run judged again with each five minutes of it as a step of its own, and where
# the slowest references reads of each spent their time. It needs the build's server logs of that run.
each_window() {
  local d=$RUNS/$1-windows logs=$OV/servers-$2
  rm -rf "$d"
  cp -r "$RUNS/$1" "$d"
  python3 -I "$here/job/overload_lab.py" split "$d"
  "$LOADGEN" overload-judge -run "$d" -pods-events "$OV/pods-events.jsonl" -samples "$OV/samples.jsonl" -pools "$OV/pools.jsonl" -logs "$logs/server-0.log,$logs/server-1.log" \
    -left-out "@$OV/left-out.txt" -failures-alone "$(state '.failures_alone // ""' || true)" \
    -cpus "server=$((2 * CPU_COUNT[server])),worker=${CPU_COUNT[worker]},postgres=${CPU_COUNT[postgres]},generator=${CPU_COUNT[generator]},address=${CPU_COUNT[address]},proxy=${CPU_COUNT[proxy]},rest=${CPU_COUNT[rest]}" >"$d/judge.log" 2>&1 || true
  jq -r --arg r "$1" '.lines[] | select(.limits) | "window \($r) \(.step) \(if .pass then "holds" else "FAILS" end): \(.says) | " + (.limits | map(select(.p95_ms > 0) | "\(.of) \(.p95_ms)/\(.p99_ms)") | join(", "))' "$d/overload-judge.json" || tail -n 5 "$d/judge.log"
  python3 -I "$here/job/overload_lab.py" where "$RUNS/$1" "$logs/server-0.log" "$logs/server-1.log"
  pg dispatch -At -F ' ' -c "select 'table', relname, 'rows', n_live_tup, 'dead', n_dead_tup, 'new since a vacuum', n_ins_since_vacuum, 'last vacuum', coalesce(to_char(last_autovacuum at time zone 'UTC', 'HH24:MI:SS'), 'none') from pg_stat_user_tables order by n_dead_tup + n_ins_since_vacuum desc limit 12"
}

# session_rows: the rows that Dispatch keeps for sessions, and the writes of them since Postgres counts.
session_rows() {
  pg dispatch -At -F ' ' -c "select to_char(now() at time zone 'UTC', 'HH24:MI:SS'), relname, 'rows', n_live_tup, 'inserted', n_tup_ins, 'updated', n_tup_upd from pg_stat_user_tables where relname in ('agent_sessions', 'session_owners') order by 2" \
    -c "select to_char(now() at time zone 'UTC', 'HH24:MI:SS'), 'sessions of the load with an owner', count(distinct session_id) from session_owners where session_id like 'ses\\_loadgen\\_replay%'" | sed 's/^/  | /' >&2
}

# stacks_after SECONDS: the goroutines of the first server, that many seconds from now.
stacks_after() {
  sleep "$1"
  curl -fsS --max-time 20 "http://127.0.0.1:$(pprof_port 0)/debug/pprof/goroutine?debug=2" >"$OVERLOAD_OUT/stacks-$(date +%s).txt" || true
}

# own_mix: from here on the mix is the run's own copy, which names the large issues of the seed, where
# it has any, and holds no entry of OVERLOAD_UNSENT.
own_mix() {
  [ "$MIX" != "$OV/mix.json" ] || return 0
  cp "$MIX" "$OV/mix.given.json"
  [ ! -s "$ROOT/large.json" ] || "$LOADGEN" overload-mix -mix "$MIX" -large "$ROOT/large.json" -out "$OV/mix.given.json"
  jq -c --arg unsent "$UNSENT" '($unsent | split(",")) as $names | .routes |= map(select((.method + " " + .route) as $name | any($names[]; . == $name) | not))' \
    "$OV/mix.given.json" >"$OV/mix.json"
  MIX=$OV/mix.json
}

prepare_searches() {
  [ -n "$SEARCH_PROFILE" ] || return 0
  searches=(-search-profile "$SEARCH_PROFILE" -search-pools "$OV/search-pools.json" -search-replace-missing)
  [ ! -s "$OV/search-pools.json" ] || return 0
  note "picking the words that searches draw from the copied rows"
  "$LOADGEN" search-prepare -profile "$SEARCH_PROFILE" -copy "$OV/copy.json" -pg-file "$OV/secrets/pg" -out "$OV/search-pools.json" -plan-dir "$OV" -replace-missing
}

cmd_run() {
  local name=$1 rate=$2 steps=$3 dir build rc=0 worker_from sent_from shared="" warmup=${RUN_WARMUP:-$WARMUP} searches=()
  shift 3
  build=$(state .installed) || die "no build is installed"
  dir=$RUNS/$name
  rm -rf "$dir"
  mkdir -p "$dir"
  own_mix
  prepare_searches
  sampling
  worker_from=$(stat -c %s "$OV/servers-$build/worker.log")
  note "$name: $build at rate $rate, steps $steps ${*}"
  sent_from=$(date -u +%FT%TZ)
  env -u LOADTEST_SERVER_CPUS taskset -c "${CPU_LIST[generator]}" "$LOADGEN" run -source mix -name "$name" -out "$dir" -events 0 -requests 0 -allow-foreign \
    -url "http://127.0.0.1:$(port dispatch)" -listener "http://127.0.0.1:$(port listener)" -nats "nats://127.0.0.1:$(port nats)" -nats-mon "http://127.0.0.1:$(port nats_monitor)" \
    -pprof "http://127.0.0.1:$(pprof_port 0)" -metrics "http://127.0.0.1:$(server_port 0)" -pg-file "$OV/secrets/pg" -token-file "$OV/secrets/token" -listener-token-file "$OV/secrets/listener-token" \
    -mix "$MIX" -copy "$OV/copy.json" -mix-hour "$MIX_HOUR" -rate-multiple "$rate" -session-multiple 1 -warmup "$warmup" -grace 20s -rng-seed 1 \
    -build-commit "$(state ".builds.$build.commit")" -personal-token-file "$OV/secrets/personal-token" -service-token-file "$OV/secrets/personal-token" -broker-token-file "$OV/secrets/broker-token" \
    -broker-key-file "$OV/secrets/broker-key.pem" -daemon-broker-tokens-file "$OV/secrets/daemon-broker-tokens.json" \
    -steps "$steps" -agent-sessions "${OVERLOAD_AGENT_SESSIONS:-$here/testdata/agent-sessions.json}" ${searches[@]+"${searches[@]}"} -repeats clients -inflight-cap "${OVERLOAD_INFLIGHT:-25000}" -proxy-control "http://127.0.0.1:$(port proxy_stats)" "$@" >"$dir/loadgen.log" 2>&1 || rc=$?
  if ((rc != 0)); then
    tail -n 15 "$dir/loadgen.log" >&2
    die "$name: loadgen run ended with exit $rc; log $dir/loadgen.log"
  fi
  tail -c "+$((worker_from + 1))" "$OV/servers-$build/worker.log" | grep -aoE '"(message|msg)": ?"[^"]*"|msg="[^"]*"' | sed -E 's/^[^"]*"(message|msg)": ?"|^msg="//; s/"$//' | sort | uniq -c | sort -rn | head -n 25 >"$dir/worker-work.txt" || true
  [ "$SCALE" = 1 ] || shared=-shared-machine
  # shellcheck disable=SC2086 # empty, or one flag
  taskset -c "${CPU_LIST[generator]}" "$LOADGEN" overload-judge $shared -run "$dir" -pods-events "$OV/pods-events.jsonl" -samples "$OV/samples.jsonl" -pools "$OV/pools.jsonl" \
    -logs "$OV/servers-$build/server-0.log,$OV/servers-$build/server-1.log" -left-out "@$OV/left-out.txt" -failures-alone "$(state '.failures_alone // ""' || true)" \
    -cpus "server=$((2 * CPU_COUNT[server])),worker=${CPU_COUNT[worker]},postgres=${CPU_COUNT[postgres]},generator=${CPU_COUNT[generator]},address=${CPU_COUNT[address]},proxy=${CPU_COUNT[proxy]},rest=${CPU_COUNT[rest]}" \
    >"$dir/judge.log" 2>&1 || rc=$?
  case $rc in
    0 | 3 | 4) ;;
    *) tail -n 15 "$dir/judge.log" >&2; die "$name: the judge ended with exit $rc" ;;
  esac
  [ ! -s "$OV/mix.json" ] || "$LOADGEN" overload-texts -pg-file "$OV/secrets/pg" -from "$sent_from" -to "$(date -u +%FT%TZ)" >>"$dir/overload-judge.md"
  jq -e '.sessions > 100 and .busiest_share < 0.5' "$dir/agent-sessions.json" >/dev/null || die "$name: the load came from too few sessions: $(cat "$dir/agent-sessions.json")"
  jq -r '"\nSessions: \(.sessions) sent the agents\u2019 \(.requests) requests, \(.new) of them new ones; the busiest sent \(.busiest_share * 1000 | round / 10) % and the ten busiest \(.ten_busiest_share * 1000 | round / 10) %."' "$dir/agent-sessions.json" >>"$dir/overload-judge.md"
  jq --arg b "$build" --arg r "$rate" '. + {build: $b, rate: ($r | tonumber)}' "$dir/overload-judge.json" >"$dir/verdict.json"
  note "$name: $(jq -r 'if (.void | length) > 0 then "void: " + .void[0] elif .pass then "holds" else "fails: " + ([.lines[] | select(.pass | not) | "(\(.line)) \(.step)"] | join(", ")) end' "$dir/verdict.json")"
  sed 's/^/  | /' "$dir/overload-judge.md" >&2
}

# held NAME: whether a run holds, with a second try of a void one. Outside the search, which sets
# nothing back between its steps, the second try starts from the same rows as the first.
# warm_up BUILD RATE: two thirds of the load on the fresh copy, as the search reaches a load from a smaller one.
# Straight from a fresh copy the full load can take every connection for good before the run begins.
warm_up() {
  RUN_WARMUP=$WARMUP cmd_run "warm-$1" "$(times "$2" 0.6667)" "search=$(minutes 5)@1"
}

held() {
  local name=$1
  cmd_run "$@"
  if jq -e '.too_few_cpus // [] | length > 0' "$RUNS/$name/verdict.json" >/dev/null; then
    die "$name: $(jq -r '.too_few_cpus | join("; ")' "$RUNS/$name/verdict.json"): give them more (OVERLOAD_CPUS) and make every run again"
  fi
  if jq -e '.void | length > 0' "$RUNS/$name/verdict.json" >/dev/null; then
    mv "$RUNS/$name" "$RUNS/$name-void-$(date +%s)"
    [[ $name == search-* ]] || "$here/overload.sh" install "$(state .installed)" || die "$name: the rows could not be set back for its second try"
    [[ $name != series-* && $name != live-* ]] || warm_up "${name#*-}" "$2"
    cmd_run "$@"
    jq -e '.void | length == 0' "$RUNS/$name/verdict.json" >/dev/null || die "$name was void twice"
  fi
  jq -e .pass "$RUNS/$name/verdict.json" >/dev/null
}

# cmd_search: the highest rate at which the limits hold, on the base alone. It grows by half until a
# step fails, then halves the way between on a grid of 5 % steps.
cmd_search() {
  local rate=${OVERLOAD_FIRST_RATE:-6} low="" high="" k n i=0 warm=$WARMUP
  cmd_install base
  while [ -z "$high" ]; do
    i=$((i + 1))
    if RUN_WARMUP=$warm held "search-$i" "$rate" "search=$(minutes 5)@1"; then
      low=$rate
      rate=$(times "$rate" 1.5)
    else
      high=$rate
      [ -n "$low" ] || { rate=$(times "$rate" 0.6667); high=""; ((i < 12)) || die "the limits hold at no rate down to $rate"; }
    fi
    warm=1m
  done
  n=$(awk -v l="$low" -v h="$high" 'BEGIN { n = int(log(h / l) / log(1.05) + 0.999); print n }')
  k=0
  while ((n - k > 1)); do
    i=$((i + 1))
    local middle=$(((k + n) / 2))
    rate=$(awk -v l="$low" -v m="$middle" 'BEGIN { printf "%.4g\n", l * 1.05 ^ m }')
    if RUN_WARMUP=1m held "search-$i" "$rate" "search=$(minutes 5)@1"; then k=$middle; else n=$middle; fi
  done
  rate=$(awk -v l="$low" -v m="$k" 'BEGIN { printf "%.4g\n", l * 1.05 ^ m }')
  state_set --arg r "$rate" '.highest = ($r | tonumber) | .reference = ($r | tonumber) * 0.9'
  note "the highest load that holds on the base: $rate"
}

# cmd_series BUILD [LOAD]: the check's one series in one run: the highest load, twice it for 3 minutes, that load
# again, and later the database frozen for 90 s. A load that the base misses in its own series is none
# that it holds, so the base's series starts again 5 % lower.
# A trial of the base gives its LOAD and needs no search.
cmd_series() {
  local build=$1 rate quiet freeze round=1 works=false
  if [ "$build" = base ]; then
    rate=${2:-}
    [ -n "$rate" ] || rate=$(state '.load // .highest') || rate=$(cat "$here/testdata/overload-load.txt" 2>/dev/null) || die "search first, or write the load that a search found into testdata/overload-load.txt"
  else
    rate=$(state .load) || die "series base first: it settles the load"
  fi
  quiet=$((1 + $(whole 5)))
  freeze=$(($(whole 5) + $(whole 3) + quiet))
  while :; do
    cmd_install "$build"
    warm_up "$build" "$rate"
    RUN_WARMUP=1m held "series-$build" "$rate" "reference=$(minutes 5)@1,overload=$(minutes 3)@2,after=$((quiet + 3 + $(whole 5)))m@1" -live-resume -stall "database=90s@${freeze}m" || true
    [ "$build" = base ] || return 0
    ! jq -e 'all(.lines[] | select(.line == "a"); .pass)' "$RUNS/series-base/verdict.json" >/dev/null || break
    rate=$(times "$rate" 0.9524)
    round=$((round + 1))
    ((round <= 4)) || die "the base misses the limits at the first load of its series, four times in a row"
    note "the base misses the limits at the first load of its series, so the series starts again at $rate"
  done
  works=$(jq 'any(.lines[]; (.pass | not) and (.line == "e" and .step == "after overload" or .line == "c" and (.step | endswith("90 % of the answers"))))' "$RUNS/series-base/verdict.json")
  state_set --arg r "$rate" --argjson w "$works" '.load = ($r | tonumber) | .control = {works: $w, outcome: (if $w then "the base fails, as it must" else "the base does not fail" end)}'
  note "the first load of the series is $rate; the control: $(state .control.outcome)"
}

# cmd_four: base, head, head, base at the reference load, each from the same rows. Where the base
# misses in one, the load drops a step and the four run again.
cmd_four() {
  local round=1 rate i build bases heads
  rate=$(state .reference) || die "search first"
  while :; do
    bases=0 heads=0 i=0
    for build in base head head base; do
      i=$((i + 1))
      cmd_install "$build"
      if held "four-$round-$i-$build" "$rate" "reference=$(minutes 5)@1"; then
        [ "$build" = base ] && bases=$((bases + 1)) || heads=$((heads + 1))
      fi
    done
    ((bases == 2)) && break
    rate=$(times "$rate" 0.9524)
    round=$((round + 1))
    ((round <= 4)) || die "the base misses the limits in one of its two runs, four times in a row"
  done
  state_set --arg r "$rate" --argjson h "$heads" '.reference = ($r | tonumber) | .four = {base_held: 2, head_held: $h, pass: ($h > 0)}'
  note "at the reference load $rate the head held in $heads of 2 runs"
}

mean_rate() {
  state .reference >/dev/null || die "search first"
  times "$(state .reference)" "$(awk -v b="${OVERLOAD_BURST:-4.6}" 'BEGIN { print 1 / b }')"
}

cmd_burst() {
  local rate
  rate=$(mean_rate)
  cmd_install "$1"
  held "burst-$1${2:+-seed-$2}" "$rate" "before=$(minutes 2)@1,burst=$(minutes 10)@${OVERLOAD_BURST:-4.6},after=$(minutes 5)@1" -rng-seed "${2:-1}" || true
}

# cmd_overload: twice the highest load, raised until 5 % of the answers are refusals.
# overload_at BUILD FACTOR: the overload step and its recovery, once, at that factor of the reference load.
overload_at() {
  local build=$1 factor=$2 share
  if [ -d "$RUNS/overload-$build" ]; then
    rm -rf "$RUNS/overload-$build-at-$(state ".overload_at.$build")"
    mv "$RUNS/overload-$build" "$RUNS/overload-$build-at-$(state ".overload_at.$build")"
  fi
  cmd_install "$build"
  held "overload-$build" "$(state .reference)" "reference=$(minutes 5)@1,overload=$(minutes 3)@$factor,after=$(minutes 5)@1" || true
  share=$(jq '[.minutes[] | select(.step == "overload")] | ([.[] | .refused_at_start + .refused_after_start] | add) / ([.[] | .ok + .failed] | add)' "$RUNS/overload-$build/verdict.json")
  state_set --arg b "$build" --arg f "$factor" --argjson s "$share" '.overload_at[$b] = $f | .refusal_share[$b] = $s'
  note "overload of $build at factor $factor: refusals are $share of the answers"
}
# over_most FACTOR: whether the factor passes OVERLOAD_MOST times the highest load.
over_most() { awk -v f="$1" -v m="${OVERLOAD_MOST:-4}" -v h="$(state .highest)" -v r="$(state .reference)" 'BEGIN { exit !(f * r > m * h * 1.0001) }'; }

# The overload is twice the highest load and grows until refusals are 5 % of the head's answers.
overload_head() {
  local factor next reached=true
  factor=$(awk -v h="$(state .highest)" -v r="$(state .reference)" 'BEGIN { printf "%.4g\n", 2 * h / r }')
  while :; do
    overload_at head "$factor"
    if awk -v s="$(state .refusal_share.head)" 'BEGIN { exit !(s >= 0.05) }'; then break; fi
    next=$(times "$factor" 1.25)
    if over_most "$next"; then
      reached=false
      note "the overload of the head stays below 5 % refusals up to a factor of $factor"
      break
    fi
    factor=$next
  done
  state_set --arg f "$factor" --argjson reached "$reached" '.overload = {factor: ($f | tonumber), refusal_share: .refusal_share.head, reached: $reached}'
}

# The control is the overload that the head needed, on the base. It has to fail (e) after the overload,
# or the half of (c) that asks for 90 % of the answers. Where it fails neither and the head failed no
# line, the overload grows by a quarter on both builds until the base fails.
overload_base() {
  local factor verdict works outcome
  factor=$(state .overload.factor) || die "overload head first"
  while :; do
    overload_at base "$factor"
    verdict=$RUNS/overload-base/verdict.json
    works=$(jq 'any(.lines[]; (.pass | not) and (.line == "e" or .line == "c" and (.step | endswith("90 % of the answers"))))' "$verdict")
    if [ "$works" = true ]; then
      outcome="the base fails, as it must"
      break
    fi
    if ! jq -e .pass "$RUNS/overload-head/verdict.json" >/dev/null; then
      outcome="the base does not fail: no pass for the head, and each line that it failed stays failed"
      break
    fi
    factor=$(times "$factor" 1.25)
    if over_most "$factor"; then
      outcome="the base has not failed, and the next step would pass ${OVERLOAD_MOST:-4} times the highest load: INFRA-7170 decides"
      break
    fi
    note "the control is too weak: both builds run the overload again at a factor of $factor"
    overload_at head "$factor"
    state_set --arg f "$factor" '.overload.factor = ($f | tonumber) | .overload.refusal_share = .refusal_share.head'
  done
  state_set --argjson w "$works" --arg o "$outcome" '.control = {works: $w, factor: .overload.factor, outcome: $o}'
  note "the control: $outcome"
}
cmd_overload() { "overload_$1"; }

cmd_stalls() {
  cmd_install "$1"
  held "stalls-$1" "$(mean_rate)" "steady=16m@1" -live-pages 0 -stall commits=60s@2m,database=90s@9m || true
}

# cmd_live BUILD [LOAD]: the load of the series where one ran, else the mean of a day whose peak the base holds.
cmd_live() {
  local rate=${2:-}
  [ -n "$rate" ] || rate=$(state .load) || rate=$(mean_rate)
  cmd_install "$1"
  warm_up "$1" "$rate"
  RUN_WARMUP=1m held "live-$1" "$rate" "steady=16m@1" -live-pages "${OVERLOAD_LIVE_PAGES:-150}" -live-resume -live-close-at 2m -stall database=90s@9m || true
}

# cmd_page BUILD [POOLS]: the server of the live page reaches Postgres through a proxy of its own, which holds
# the connections of the pools that requests use, or of the named ones. The other server keeps the shared proxy and stores
# the new event.
cmd_page() {
  local build=$1 pools=${2:-} name dir env=$OV/server-0.env rc=0 own issue document
  name=page-$build${pools:+-${pools//,/-}}
  dir=$RUNS/$name
  own=$(($(port pprof) + 60))
  cmd_install "$build"
  stop_servers
  end_background page-proxy
  background page-proxy "${CPU_LIST[proxy]}" "$OV/page-proxy.log" "$LOADGEN" proxy -listen "127.0.0.1:$own" -target "127.0.0.1:$(port postgres)" \
    -rtt "${OVERLOAD_PROXY_RTT:-1ms}" -control "127.0.0.1:$((own + 1))"
  [ -f "$env.shared" ] || cp -p "$env" "$env.shared"
  sed "s#^DATABASE_URL=.*#DATABASE_URL=postgres://postgres@127.0.0.1:$own/dispatch?sslmode=disable#" "$env.shared" >"$env"
  start_servers "$build"
  IFS='|' read -r issue document < <(pg dispatch -At -c "select c.issue_key, a.id from comments c join artifacts a on a.issue_key = c.issue_key and a.is_primary order by c.created_at desc limit 1")
  rm -rf "$dir"
  mkdir -p "$dir"
  note "$name: a page on dispatch-0 of $build; the pools ${pools:-that requests use} are held for 20 s; issue $issue, document $document"
  "$LOADGEN" overload-page -page-url "http://127.0.0.1:$(server_port 0)" -write-url "http://127.0.0.1:$(server_port 1)" -proxy-control "http://127.0.0.1:$((own + 1))" \
    -issue "$issue" -document "$document" -token-file "$OV/secrets/token" ${pools:+-pools "$pools"} -out "$dir" >"$dir/judge.log" 2>&1 || rc=$?
  stop_servers
  end_background page-proxy
  mv "$env.shared" "$env"
  case $rc in
    0 | 3 | 4) ;;
    *) tail -n 15 "$dir/judge.log" >&2; die "$name: overload-page ended with exit $rc" ;;
  esac
  jq --arg b "$build" '. + {build: $b, rate: 0}' "$dir/overload-judge.json" >"$dir/verdict.json"
  note "$name: $(jq -r 'if (.void | length) > 0 then "void: " + .void[0] elif .pass then "holds" else "fails: " + ([.lines[] | select(.pass | not) | .step] | join(", ")) end' "$dir/verdict.json")"
  sed 's/^/  | /' "$dir/overload-judge.md" >&2
}

start_listener_for_github() {
  local -a env
  mapfile -t env <"$OV/listener.env"
  background listener "${CPU_LIST[rest]}" "$OV/listener.log" env -i "${env[@]}" "$BIN/envoy-listener"
}
listener_health() { curl -fsS --max-time 2 "http://127.0.0.1:$(port listener)/healthz" 2>/dev/null; }
wait_listener() {
  local i
  for i in $(seq 1 300); do
    ! listener_health | jq -e '.role == "active"' >/dev/null 2>&1 || return 0
    sleep 0.2
  done
  die "the listener was not active within a minute; log $OV/listener.log"
}

# cmd_listener: 2 minutes of deliveries, then the listener's process ends without a warning and starts
# again, and 13 minutes more. One process holds the listener's place here; a cluster also has to
# schedule a new pod (replay-mix --kill listener).
cmd_listener() {
  local dir=$RUNS/listener deleted secret var day
  cmd_install head
  rm -rf "$dir"
  mkdir -p "$dir"
  secret=$(openssl rand -hex 24)
  (
    umask 077
    printf '%s\n' "$secret" >"$OV/secrets/webhook-secret"
    {
      while IFS= read -r -d '' var; do printf '%s\n' "$var"; done <"/proc/$(cat "$ROOT/run/listener.pid")/environ"
      printf '%s\n' ENVOY_WEBHOOKS=github "ENVOY_GITHUB_WEBHOOK_SECRET=$secret" ENVOY_REVIEWER_APP_ID=5341243 ENVOY_VERDICT_APP_ID=5341240 ENVOY_MERGE_WINDOW_APP_ID=5341305
    } >"$OV/listener.env"
  )
  "$here/stack.sh" stop listener
  start_listener_for_github
  wait_listener
  "$LOADGEN" pr-heads -pg-file "$OV/secrets/pg" -copy "$OV/copy.json" -out "$dir/heads.json" -seed-repos example/loadtest
  day=$(jq -c '{from: .source.from, to: .source.to}' "$MIX")
  jq -n --argjson day "$day" --argjson n "${OVERLOAD_DELIVERIES:-117}" 'def rate($event; $action; $share): ($n * $share * 3600 | floor) as $h | {event: $event, action: $action, count: ($h * 24), hours: [range(24) | $h]};
    $day + {source: "overload.sh: one flat rate, made up", lines: 0, deliveries: [rate("check_run"; "completed"; 0.6), rate("check_run"; "created"; 0.3), rate("pull_request"; "synchronize"; 0.1)]}' >"$dir/rates.json"
  background webhooks "${CPU_LIST[generator]}" "$dir/webhooks.log" "$LOADGEN" webhooks -listener "http://127.0.0.1:$(port listener)/webhook/github" -secret-file "$OV/secrets/webhook-secret" \
    -rates "$dir/rates.json" -mix "$MIX" -heads "$dir/heads.json" -copy "$OV/copy.json" -hour day -duration "${OVERLOAD_LISTENER_WINDOW:-15m}" -outage-out "$dir/outage-seconds.json" -out "$dir/webhooks.json"
  sleep 120
  deleted=$(date -u +%FT%T.%NZ)
  kill -9 "$(cat "$OV/listener.pid")"
  sleep "${OVERLOAD_LISTENER_GONE:-0}"
  start_listener_for_github
  note "listener: ended at $deleted and started again"
  while kill -0 "$(cat "$OV/webhooks.pid")" 2>/dev/null; do sleep 2; done
  tail -n 3 "$dir/webhooks.log" >&2
  "$LOADGEN" outage-report -seconds "$dir/outage-seconds.json" -deleted-at "$deleted" -target listener -out "$dir" | tee "$dir/outage.txt" >&2
}

cmd_report() {
  local f
  {
    printf '# The overload check\n\n'
    jq -r '"- Base: \(.builds.base.commit)\n- Head: \(.builds.head.commit)\n- Rows: \(.rows.issues) issues, \(.rows.documents_without_editor_state) documents without editor state\n- Highest load that holds on the base: \(.highest) times the mix\u0027s hour\n- First load of the series: \(.load // "not run")\n- The control, the same series on the base: \(.control.outcome // "not run")"' "$STATE"
    printf '\nProduction runs two workers beside its two servers. This installation has one, on %s CPUs where each of production'"'"'s has 9, and each run lists the background work that it did.\n' "${CPU_COUNT[worker]}"
    jq -r '"\nFiles of the base that name OVERLOADED or DATABASE_BUSY: \(if (.base_refusals // "") == "" then "none, so it gives neither refusal" else .base_refusals end)"' "$STATE"
    printf '\nNamed before the first run as entries that the rig cannot send:\n\n'
    sed 's/.*/- `&`/' "$OV/left-out.txt" 2>/dev/null || true
    printf '\n| Run | Build | Rate | Verdict | Lines that fail |\n| --- | --- | --- | --- | --- |\n'
    for f in $(ls -tr "$RUNS"/*/verdict.json); do
      jq -r '"| \(.run) | \(.build) | \(.rate) | \(if (.void | length) > 0 then "void: " + .void[0] elif .pass then "holds" else "fails" end) | \([.lines[] | select(.pass | not) | "(\(.line)) \(.step)"] | join(", ")) |"' "$f"
    done
    [ ! -f "$RUNS/listener/outage.txt" ] || printf '\n## The loss of the listener\n\n%s\n' "$(cat "$RUNS/listener/outage.txt")"
    for f in $(ls -tr "$RUNS"/*/overload-judge.md); do
      printf '\n'
      sed 's/^#/##/' "$f"
      printf '\nThe lines that the worker logged most, from the warm-up on, which say what background work it did:\n\n'
      sed -E 's/^ *([0-9]+) (.*)$/- \1 of `\2`/' "$(dirname "$f")/worker-work.txt" 2>/dev/null || true
    done
  } >"$OV/report.md"
  note "report: $OV/report.md"
}

cmd_stop() {
  local name
  for name in pods sampler webhooks listener broker proxy; do end_background "$name"; done
  "$here/stack.sh" stop
}

build_of() {
  case ${1:-head} in
    base | head) echo "${1:-head}" ;;
    *) die "'$1' is neither base nor head" ;;
  esac
}
mkdir -p "$OV" "$RUNS"
case $1 in
  prepare) cmd_prepare ;;
  install) cmd_install "$(build_of "${2:-}")" ;;
  restart) cmd_restart ;;
  rebuild) cmd_rebuild "$(build_of "${2:-}")" "${3:?a commit}" ;;
  lab) cmd_lab ;;
  run) [ $# -ge 4 ] || usage; shift; cmd_run "$@" ;;
  search) cmd_search ;;
  four) cmd_four ;;
  burst) cmd_burst "$(build_of "${2:-}")" "${3:-}" ;;
  series | page | overload | stalls | live) "cmd_$1" "$(build_of "${2:-}")" "${@:3}" ;;
  all)
    cmd_prepare
    cmd_search
    cmd_series base
    cmd_series head
    cmd_page base
    cmd_page head
    cmd_report
    ;;
  listener) cmd_listener ;;
  report) cmd_report ;;
  stop) cmd_stop ;;
  *) usage ;;
esac
