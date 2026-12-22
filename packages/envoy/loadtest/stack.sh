#!/usr/bin/env bash
# stack.sh: the load test's local stack (README.md): owned native PostgreSQL 18 with vector,
# btree_gin and pg_textsearch 1.5.1, the 1 ms latency proxy toward it, nats-server with JetStream,
# the Envoy listener and Dispatch, all state kept under LOADTEST_ROOT.
#
#   stack.sh setup          build envoy-dispatch, envoy-listener, dev-oidc-issuer, fixturebuckets
#                           and loadgen into $LOADTEST_ROOT/bin, build nats-server (the version
#                           packages/envoy/go.mod pins), select an installed PostgreSQL 18, initdb,
#                           write stack.json. Idempotent: a rerun rebuilds incrementally.
#                           Writes bin/envoy-dispatch.json, the build's record (below). envoy-dispatch
#                           alone comes from LOADTEST_DISPATCH_SRC's checkout, or, with
#                           LOADTEST_DISPATCH_COMMIT=<rev>, from that commit of LOADTEST_SRC (a rev
#                           that names no commit is refused before any build; the commit wins over
#                           the checkout).
#   stack.sh start          start Postgres, the proxy, NATS and the listener (one already running is
#                           kept); refuses a port another process holds, naming it when this PID
#                           namespace can see it.
#   stack.sh seed [--force] [--min-events N] [--polls] [--corpus dispatch-seed|issue-lists]
#                           seed through Dispatch, then its production-shaped references (historically
#                           37 to 50 min on 2 vCPU with PG16), optionally the poll fixtures (--polls), drain the
#                           outbox, vacuum, install the commit-time trigger, write seed.meta.json and
#                           keep the result as the template database dispatch_seed. --force drops an
#                           existing seed first.
#                           --min-events N clones comment.created events until the event log holds N
#                           rows; on an existing seed with fewer, it extends that seed in place.
#                           --polls runs loadgen seed-polls after seed-refs and links the recorded
#                           reply chains' comments.reply_to in one SQL statement before seed-finish.
#                           --corpus dispatch-seed first fills the database with cmd/dispatch-seed
#                           --scale 1 --no-migrate, from the tree the Dispatch build was made from,
#                           once that build's boot has migrated it, and runs loadgen seed-lists after
#                           seed-refs; --corpus issue-lists first writes the issue list's corpus
#                           (loadgen seed-issue-lists) on the database that build's boot migrated,
#                           and runs loadgen seed-tokens after seed-refs (common.sh seed_writes); a
#                           seed of another corpus is refused unless --force.
#   stack.sh reset [LOG]    what run-step.sh does before each step: stop Dispatch and the listener,
#                           recreate database dispatch from dispatch_seed, restart NATS on a fresh store
#                           and the listener. Run migrate before capable builds; start Dispatch
#                           (its log to LOG) and wait for /readyz on those builds, then /healthz.
#   stack.sh reset --replay [LOG]
#                           the same from this build's prepared replay template (replay-prepare;
#                           refused without one), and before Dispatch starts, `loadgen replay-checksum
#                           -db dispatch` into $LOADTEST_ROOT/replay/last-reset.json.
#   stack.sh restart-dispatch
#                           stop Dispatch by its pid and start it again as the last reset or seed did
#                           (same database and listener path, its log appended), with the same
#                           migration and readiness checks; record the new pid.
#   stack.sh start-dispatch [LOG]
#                           start Dispatch, which is not running (a step's end stops it), as reset starts
#                           it after its clone, on the database stack.json records it last ran on
#                           (dispatch_db) as that database stands: no clone, and NATS and the listener
#                           keep running; its log to LOG, with reset's migration and readiness checks.
#   stack.sh stop [NAME...] stop dispatch, envoy_proxy, listener, nats, proxy and postgres (or the named
#                           ones).
#   stack.sh status         the stack's ports and the stack.json that records them; each process:
#                           pid, alive, port.
#   stack.sh build-info     print the Dispatch checkout's commit and whether its tree has uncommitted
#                           changes ("<commit> <true|false>"; run-step.sh records them in meta.json).
#   stack.sh loadgen ARGS   run $LOADTEST_ROOT/bin/loadgen under the stack's environment, from the
#                           root (run-step.sh and run-series.sh call loadgen this way).
#   stack.sh replay-seed-patch-check BUNDLE_DIR
#                           build Dispatch at the replay seed's commit with replay-seed-len16.patch
#                           into bin/dispatch-seed and run the patch's tests there (TestLen16Seed),
#                           with every *.md under BUNDLE_DIR as the corpus; exits with their status.
#   stack.sh replay-seed --bundle DIR [--keys-file FILE] [--stock] [--resume] [--out DIR] [-- ARGS]
#                           the LINUX replay's seed: build Dispatch at 35efd326 (production's commit on
#                           2026-10-26, migration 0114) with replay-seed-len16.patch (--stock: without)
#                           into bin/dispatch-seed[-stock]; on database dispatch_replay_build (dropped
#                           and recreated, or kept with --resume) start it while Postgres, the proxy,
#                           NATS and the listener run, run `loadgen replay-seed -bundle DIR -db
#                           dispatch_replay_build [-keys-file FILE] ARGS`, wait for Dispatch to owe no
#                           work and go idle, stop it, vacuum, pg_dump the database (the smallest of
#                           gzip:9 and the zstd levels this pg_dump accepts), split it into 24 MiB
#                           parts linux-replay-seed-0114.dump.partNN under DIR of --out (default
#                           $LOADTEST_ROOT/replay-seed) and write seed.meta.json there.
#   stack.sh replay-manifest --bundle-pack FILE --bundle DIR [--seed-dir DIR] [--part-version N] > MANIFEST
#                           a replay manifest (schema 1, replay-2026-10-26.json) from replay-pack's
#                           JSON, the bundle's bundle.meta.json and replay-seed's seed.meta.json
#                           (without --seed-dir, "seed": null); every part's version is N (default
#                           1). No lock, no stack.
#   stack.sh replay-get [--manifest FILE] [--from-dir DIR]
#                           the manifest's parts (default replay-2026-10-26.json) under
#                           $LOADTEST_ROOT/replay/parts, each kept when its sha256 matches, else
#                           copied from DIR or downloaded from DISPATCH_URL with DISPATCH_TOKEN_FILE's
#                           token, and refused on a sha256 mismatch; the bundle unpacked into
#                           replay/bundle and verified file by file; the seed dump restored once into
#                           the template dispatch_replay_seed (replay/seed-restored.json). The
#                           manifest names no issue: LOADTEST_REPLAY_ISSUE names the issue the parts
#                           are file artifacts of and is required, even with --from-dir. Needs
#                           Postgres running when the manifest names a seed.
#   stack.sh replay-prepare this build's replay template dispatch_replay_<key> (key: the first 16 hex
#                           of bin/envoy-dispatch.json's dispatch_binary_sha256): from
#                           dispatch_replay_seed, migrated by this build's Dispatch, its block-index
#                           backfill done, quiet, vacuumed (replay/prepared/<key>.json). Reused once
#                           made; the 3 most recently used are kept.
#
# A Dispatch built from another commit (build_dispatch_at) is built in a `git archive` export of that
# commit's packages/envoy under $LOADTEST_ROOT/dispatch-src/<commit>[-<patch sha256, 12 hex>], with
# GOWORK=off GOTOOLCHAIN=local; a tree without cmd/dispatch/pprof.go gets zz_loadtest_pprof.go.txt as
# cmd/dispatch/zz_loadtest_pprof.go, which serves pprof on LOADTEST_DISPATCH_PPROF_PORT. Every
# Dispatch binary has a <binary>.json beside it: dispatch_commit, dispatch_tree, dispatch_src (the
# packages/envoy tree it was built from), build_dirty, patch, patch_sha256, dispatch_pprof_overlay,
# dispatch_binary_sha256, go_version, newest_migration and migrations (every version in that tree).
#
# Environment: LOADTEST_ROOT (default ${TMPDIR:-/tmp}/dispatch-loadtest); LOADTEST_SRC (default: the
# checkout holding this script); LOADTEST_DISPATCH_SRC (default LOADTEST_SRC: the checkout
# envoy-dispatch is built from); the ports, which follow LOADTEST_ROOT (common.sh: the root's block
# k of the path's sha256 modulo 200 gives postgres B+10k, proxy B+1+10k, nats B+2+10k,
# nats_monitor B+3+10k, listener B+4+10k, dispatch B+5+10k, pprof B+6+10k, metrics B+7+10k,
# proxy_stats B+8+10k, envoy_proxy B+9+10k, where B is 10000 unless the ephemeral range,
# ip_local_port_range, starts below 12000, and then the 2000 ports just below it, so no stack port
# is inside that range; setup refuses when no 2000 ports fit below it above 1023), so two roots on
# one machine hold the same 10 ports about 1 pair in 200 and otherwise none, and a collision is
# refused by start, not shared; setup moves a port stack.json recorded inside the machine's
# ephemeral range to the root's default and refuses one a LOADTEST_*_PORT sets inside it
# (common.sh: check_ephemeral_ports), which an outbound connection would take from the stack, and
# start refuses a port inside it (check_port); LOADTEST_PORT_RANGE_FILE reads the range from
# another file than /proc/sys/net/ipv4/ip_local_port_range, for a test; LOADTEST_PG_PORT,
# LOADTEST_PROXY_PORT, LOADTEST_PROXY_STATS_PORT (the proxy's wire counts), LOADTEST_NATS_PORT,
# LOADTEST_NATS_MONITOR_PORT, LOADTEST_LISTENER_PORT, LOADTEST_DISPATCH_PORT, LOADTEST_PPROF_PORT,
# LOADTEST_METRICS_PORT and LOADTEST_ENVOY_PROXY_PORT each override their own port, read by setup
# into stack.json (`stack.sh status` prints them); LOADTEST_PROXY_RTT (1ms);
# LOADTEST_PG_BINDIR selects a native PostgreSQL 18 bin directory (default /usr/lib/postgresql/18/bin).
# setup records pg_bindir and postgres_version in stack.json. Later commands use that installation
# with the override unset and refuse a conflicting override. It must supply the server, clients,
# vector, btree_gin and pg_textsearch 1.5.1. The stack installs none of those files.
# LOADTEST_PG_LOCALE, the libc locale setup makes the cluster in (initdb --locale-provider=libc
# --locale, encoding UTF8): C (the default of a new root), POSIX, or <language>_<territory>.UTF-8,
# which setup compiles with localedef into $LOADTEST_ROOT/locale, the directory LOCPATH names to
# initdb and to every start of postgres (pg_env), so no image need list the locale. setup records
# it as pg_locale in stack.json; later commands use the recorded locale with the variable unset,
# refuse another on a root that holds data (check_pg_locale), and start refuses a cluster whose
# template1 is in another (check_cluster_locale). Production's database is in libc en_US.UTF8, where
# a sort of text in the database's collation calls strcoll, which C's byte order does not.
# LOADTEST_PG_DIRECT=1 starts Dispatch on Postgres without the proxy;
# LOADTEST_ENVOY_RTT=<duration> starts Dispatch with ENVOY_URL through a latency proxy
# (envoy_proxy) in front of the listener;
# LOADTEST_DISPATCH_COMMIT (setup, above); LOADTEST_GOMAXPROCS, Dispatch's GOMAXPROCS (default: the
# number of CPUs in LOADTEST_SERVER_CPUS when it is set, else nproc; common.sh gomaxprocs);
# LOADTEST_REPLAY_ISSUE, the issue the replay's parts are file artifacts of (replay-get, above);
# LOADTEST_SERVER_CPUS and LOADTEST_GENERATOR_CPUS, two CPU lists (common.sh, CPU pinning), empty
# by default: every stack process starts under `taskset -c LOADTEST_SERVER_CPUS` (spawn), which
# refuses a list other than the one the processes still running started on, and every loadgen
# runs under `taskset -c LOADTEST_GENERATOR_CPUS`; every command but stop, status and build-info
# refuses a list taskset refuses, two lists that overlap and a generator list too wide for the
# pod's CPU quota, and settles an unset or `auto` generator list beside the server list
# (common.sh check_cpu_lists, generator_cpus), and every command that starts Dispatch refuses a
# LOADTEST_GOMAXPROCS other than the server list's CPU count, before it stops anything.
#
# Every stack process starts under `env -i` with an explicit environment, so this shell's
# DISPATCH_URL, ENVOY_URL, ENVOY_NATS_URL, AWS_*, HOME and XDG_* never reach it, and every process is
# stopped by the pid in its pidfile ($LOADTEST_ROOT/run/<name>.pid), never by name. replay-get alone
# reads DISPATCH_URL and DISPATCH_TOKEN_FILE, in this shell, for its downloads.
#
# setup, start, seed, reset, restart-dispatch, start-dispatch, stop, replay-seed-patch-check,
# replay-seed, replay-get and replay-prepare take the root's run lock (common.sh) for their run,
# and are refused while another run holds it; run-step.sh's and run-series.sh's own calls pass, and
# so does loadgen's restart-dispatch inside a step (loadgen inherits the run's lock descriptor and
# gets its token). status, build-info, loadgen and replay-manifest take no lock.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=packages/envoy/loadtest/common.sh
# shellcheck disable=SC1091
source "$here/common.sh"
resolve_paths
ENVOY_SRC=$SRC/packages/envoy
BIN=$ROOT/bin
RUN=$ROOT/run
LOGS=$ROOT/logs
PGDIR=$ROOT/pg
PGDATA=$PGDIR/data
STACK=$ROOT/stack.json
PGBIN=$(pg_bindir)
# Identify the server stack.json records (common.sh's recorded_pg_bindir) once, even when an
# override selects another installation. A root whose stack.json records no pg_bindir uses the old
# wheel path for stop/status cleanup only.
POSTGRES_BINARY=$(
  bin=$PGBIN
  if [ -f "$STACK" ]; then
    bin=$(recorded_pg_bindir) || exit 1
    bin=${bin:-$PGDIR/venv/lib/python3.12/site-packages/pgserver/pginstall/bin}
  fi
  # A native installation can expose the executable through a symlink.
  readlink -f -- "$bin/postgres" 2>/dev/null || printf '%s/postgres\n' "$bin"
)
SEED_META=$ROOT/seed.meta.json
STACK_HOME=$ROOT/home
PPROF_OVERLAY=$here/zz_loadtest_pprof.go.txt
# The binaries a dispatch process may run: the stack's own and the replay seed's two builds.
DISPATCH_BINARIES=("$BIN/envoy-dispatch" "$BIN/dispatch-seed" "$BIN/dispatch-seed-stock")
# Processes in stop order, and in start order (envoy_proxy and dispatch are started by seed and
# reset).
PROCESSES=(dispatch envoy_proxy listener issuer nats proxy postgres)
# Dispatch's token for the listener's audience, which dev-oidc-issuer writes beside the listener
# (start_listener).
ISSUER_TOKEN_FILE=$RUN/dispatch-listener-token
START_ORDER=(postgres proxy nats listener envoy_proxy dispatch)
# The stack.json port keys (PORT_KEYS), each one's environment variable (PORT_VAR) and the default
# ports of this root, which follow LOADTEST_ROOT, are common.sh's (stack_ports).

# The LINUX replay's commands (replay-seed-patch-check, replay-seed, replay-manifest,
# replay-get, replay-prepare and `reset --replay`), their constants and their helpers.
# shellcheck source=packages/envoy/loadtest/replay.sh
# shellcheck disable=SC1091
source "$here/replay.sh"
# build_nats_server, which setup builds the stack's nats-server with.
# shellcheck source=scripts/e2e/lib/nats-server.sh
source "$here/../../../scripts/e2e/lib/nats-server.sh"

# base_env is every stack process's environment: a PATH and a HOME and XDG directories of the
# stack's own, nothing inherited.
base_env=(
  "PATH=/usr/local/bin:/usr/bin:/bin"
  "HOME=$STACK_HOME"
  "XDG_CONFIG_HOME=$STACK_HOME/.config"
  "XDG_DATA_HOME=$STACK_HOME/.local/share"
  "XDG_CACHE_HOME=$STACK_HOME/.cache"
  "XDG_STATE_HOME=$STACK_HOME/.local/state"
  "TMPDIR=$ROOT/tmp"
)

# recorded_pg_locale: the cluster's locale stack.json records (pg_locale), or C where it records
# none, since setup made every cluster under C before it recorded one.
recorded_pg_locale() {
  if [ -f "$STACK" ]; then
    jq -r '.pg_locale // "C"' "$STACK" || die "cannot read $STACK"
  else
    printf 'C\n'
  fi
}

PG_LOCALE=${LOADTEST_PG_LOCALE:-$(recorded_pg_locale)}
PG_LOCPATH=$ROOT/locale
# pg_env is the environment of initdb and postgres: base_env, and LOCPATH where the cluster's locale
# is one setup compiled (compile_pg_locale).
pg_env=("${base_env[@]}")
case $PG_LOCALE in C | POSIX) ;; *) pg_env+=("LOCPATH=$PG_LOCPATH") ;; esac

# check_pg_locale: refuse a LOADTEST_PG_LOCALE other than the locale of the cluster the root holds,
# before a build or a database change: initdb runs once a root.
check_pg_locale() {
  local recorded
  [ -f "$PGDATA/PG_VERSION" ] && [ -n "${LOADTEST_PG_LOCALE:-}" ] || return 0
  recorded=$(recorded_pg_locale)
  [ "$LOADTEST_PG_LOCALE" = "$recorded" ] ||
    die "$PGDATA was initialized under $recorded, and LOADTEST_PG_LOCALE=$LOADTEST_PG_LOCALE asks for another locale. Unset LOADTEST_PG_LOCALE to use $recorded, or use a fresh LOADTEST_ROOT."
}

# compile_pg_locale: PG_LOCALE compiled by localedef from the machine's locale sources into
# PG_LOCPATH, where it is not C or POSIX. Refuses a name that is not <language>_<territory>.UTF-8,
# since the cluster's encoding is UTF8, and a locale localedef cannot compile.
compile_pg_locale() {
  case $PG_LOCALE in C | POSIX) return 0 ;; esac
  [[ $PG_LOCALE =~ ^([A-Za-z]+_[A-Za-z]+)\.(UTF-8|utf8)$ ]] ||
    die "LOADTEST_PG_LOCALE=$PG_LOCALE is neither C, POSIX nor a <language>_<territory>.UTF-8 locale, and the cluster's encoding is UTF8"
  mkdir -p -- "$PG_LOCPATH" "$LOGS"
  localedef -i "${BASH_REMATCH[1]}" -f UTF-8 "$PG_LOCPATH/$PG_LOCALE" >"$LOGS/localedef.out" 2>&1 ||
    die "localedef could not compile $PG_LOCALE into $PG_LOCPATH: $(tail -n 3 -- "$LOGS/localedef.out" | tr '\n' ' ')"
}

# check_cluster_locale: refuse a running cluster whose template1, which every database of the stack
# is made from, has another provider, collation or ctype than libc PG_LOCALE.
check_cluster_locale() {
  local found
  found=$(sql postgres "select datlocprovider::text || ' ' || datcollate || ' ' || datctype from pg_database where datname = 'template1'") ||
    die "the stack's Postgres names no locale of template1"
  [ "$found" = "c $PG_LOCALE $PG_LOCALE" ] ||
    die "the stack's Postgres has template1 in '$found' (provider, collation, ctype), not libc $PG_LOCALE, which $STACK records"
}

# loadgen_env adds what loadgen needs: the root, the go toolchain for `loadgen tables`
# (`go tool pprof`), this script's path and the run's lock token, for `loadgen run -restart-at`'s
# `stack.sh restart-dispatch`, LOADTEST_NO_RESUME when it is set, and the two CPU lists, the
# generator's as check_cpu_lists settled it, which `loadgen run` records and its restart-dispatch
# pins Dispatch to, with the server list's CPU count (LOADTEST_SERVER_CPU_COUNT, server_cpu_count),
# which `loadgen run` holds Dispatch's GOMAXPROCS to.
loadgen_env() {
  local gobin
  gobin=$(command -v go || true)
  local path="$BIN:/usr/local/bin:/usr/bin:/bin"
  [ -n "$gobin" ] && path="$(dirname -- "$gobin"):$path"
  printf '%s\n' "${base_env[@]:1}" "PATH=$path" "LOADTEST_ROOT=$ROOT" "LOADTEST_STACK_SH=$here/stack.sh"
  [ -z "${LOADTEST_LOCK_TOKEN:-}" ] || printf '%s\n' "LOADTEST_LOCK_TOKEN=$LOADTEST_LOCK_TOKEN"
  [ -z "${LOADTEST_NO_RESUME:-}" ] || printf '%s\n' "LOADTEST_NO_RESUME=$LOADTEST_NO_RESUME"
  [ -z "${LOADTEST_SERVER_CPUS:-}" ] ||
    printf '%s\n' "LOADTEST_SERVER_CPUS=$LOADTEST_SERVER_CPUS" "LOADTEST_SERVER_CPU_COUNT=$(server_cpu_count)"
  [ -z "${LOADTEST_GENERATOR_CPUS:-}" ] || printf '%s\n' "LOADTEST_GENERATOR_CPUS=$LOADTEST_GENERATOR_CPUS"
}

# loadgen runs the stack's loadgen binary under the stack's environment, from the root, pinned to
# LOADTEST_GENERATOR_CPUS when it is set.
loadgen() {
  local envs pin
  mapfile -t envs < <(loadgen_env)
  mapfile -t pin < <(pin_words "${LOADTEST_GENERATOR_CPUS:-}")
  (cd -- "$ROOT" && env -i "${envs[@]}" "${pin[@]}" "$BIN/loadgen" "$@")
}

# psql_db DB ARGS...: a psql client on the stack's Postgres, no ~/.psqlrc, no PG* from this shell.
# The command dispatcher validates the data and installation before any caller reaches this.
psql_db() {
  local db=$1 psql
  shift
  psql=$(pg_tool "$PGBIN" psql) || return 1
  env -i "${base_env[@]}" PGOPTIONS=--client-min-messages=warning "$psql" -X -q -v ON_ERROR_STOP=1 \
    -h 127.0.0.1 -p "$(port postgres)" -U postgres -d "$db" "$@"
}

# sql DB QUERY: one value per line, unaligned.
sql() { psql_db "$1" -At -c "$2"; }

# ---- stack.json --------------------------------------------------------------------------------------

need_stack() { [ -f "$STACK" ] || die "$STACK does not exist; run stack.sh setup first"; }

port() {
  need_stack
  jq -er --arg n "$1" '.ports[$n]' "$STACK"
}

# recorded_ports: the ports stack.json records, "KEY PORT" a line, as stack_ports prints them.
recorded_ports() {
  need_stack
  jq -r '(.ports // {}) | to_entries[] | "\(.key) \(.value)"' "$STACK"
}

stack_name() { jq -er .name "$STACK"; }

# json_set FILE JQ_FILTER [jq args...]: rewrite a JSON file through a filter.
json_set() {
  local file=$1 filter=$2
  shift 2
  local tmp
  tmp=$(mktemp "$file.XXXXXX")
  jq "$@" "$filter" "$file" >"$tmp"
  mv -f -- "$tmp" "$file"
}

# stack_set JQ_FILTER [jq args...]: rewrite stack.json through a filter, owner-only.
stack_set() {
  json_set "$STACK" "$@"
  chmod 600 "$STACK"
}

# shellcheck disable=SC2016 # jq expands the filter's variables.
set_pid() { stack_set '.pids[$n] = $p' --arg n "$1" --argjson p "$2"; }

# write_stack_json writes stack.json on the first setup, with this root's ports (stack_ports: the
# defaults that follow LOADTEST_ROOT, below the machine's ephemeral range, each one overridden by its
# LOADTEST_*_PORT). A later setup keeps the ports the file records and moves only those whose
# variable this environment sets, and those inside the ephemeral range (port_in_ephemeral), which a
# stack recorded before its blocks moved below that range holds: those take this root's default. So
# a rerun with no port variable set keeps the stack's ports. It adds a port key that stack.json
# lacks (one that a newer stack.sh added, such as metrics) even while the stack runs, but refuses
# to move or drop a port stack.json holds while the stack runs. The name, tokens and pids are kept.
write_stack_json() {
  local ports k p var defaults args=()
  defaults=$(stack_ports "$ROOT") || die "no block of the stack's ports fits below this machine's ephemeral range (common.sh, port_base, says why above)"
  if [ ! -f "$STACK" ]; then
    while read -r k p; do args+=(--argjson "$k" "$p"); done <<<"$defaults"
    ports=$(jq -n "${args[@]}" '$ARGS.named')
    (
      umask 077
      jq -n --arg name "loadtest-$(random_hex 4)" --arg root "$ROOT" \
        --arg dt "$(random_hex 24)" --arg lt "$(random_hex 24)" --argjson ports "$ports" \
        '{name: $name, root: $root, dispatch_token: $dt, listener_token: $lt, ports: $ports,
          pids: {postgres: 0, proxy: 0, nats: 0, listener: 0, envoy_proxy: 0, dispatch: 0}, pg_direct: false}' >"$STACK"
    )
    note "wrote $STACK (stack $(stack_name), ports $(jq -c .ports "$STACK"))"
    return
  fi
  local -A recorded=()
  while read -r k p; do recorded[$k]=$p; done < <(jq -r '(.ports // {}) | to_entries[] | "\(.key) \(.value)"' "$STACK")
  while read -r k p; do
    var=${PORT_VAR[$k]}
    if [ -n "${!var:-}" ]; then
      args+=(--argjson "$k" "${!var}")
    elif [ -n "${recorded[$k]:-}" ] && ! port_in_ephemeral "${recorded[$k]}"; then
      args+=(--argjson "$k" "${recorded[$k]}")
    else
      args+=(--argjson "$k" "$p")
    fi
  done <<<"$defaults"
  ports=$(jq -n "${args[@]}" '$ARGS.named')
  if [ "$(jq -c .ports "$STACK")" != "$(jq -c . <<<"$ports")" ]; then
    local moved
    moved=$(jq -r --argjson ports "$ports" '.ports | to_entries | map(select($ports[.key] != .value) | .key) | join(", ")' "$STACK")
    if [ -n "$moved" ]; then
      for k in "${PROCESSES[@]}"; do
        running "$k" && die "the port variables in the environment, or the ephemeral range, move ports of $STACK ($moved) while $k is running; stack.sh stop first"
      done
    fi
    # shellcheck disable=SC2016 # jq expands the filter's variable.
    stack_set '.ports = $ports' --argjson ports "$ports"
    note "ports in $STACK updated from the environment and the ephemeral range ($(ephemeral_range)): $(jq -c . <<<"$ports")"
  fi
  # shellcheck disable=SC2016 # jq expands the filter's variable.
  stack_set '.root = $root' --arg root "$ROOT"
}

# ---- processes ---------------------------------------------------------------------------------------

pidfile() { printf '%s/%s.pid\n' "$RUN" "$1"; }

# binary_of NAME: the executables a live process of that name may be running, one a line, so a pid
# the kernel has reused for something else is never signalled. A dispatch process runs the stack's
# envoy-dispatch or one of the replay seed's builds.
binary_of() {
  case $1 in
    postgres) printf '%s\n' "$POSTGRES_BINARY" ;;
    proxy | envoy_proxy) printf '%s\n' "$BIN/loadgen" ;;
    nats) printf '%s\n' "$BIN/nats-server" ;;
    listener) printf '%s\n' "$BIN/envoy-listener" ;;
    issuer) printf '%s\n' "$BIN/dev-oidc-issuer" ;;
    dispatch) printf '%s\n' "${DISPATCH_BINARIES[@]}" ;;
  esac
}

# pid_of NAME: the pid in NAME's pidfile when that process is alive and runs one of NAME's binaries.
pid_of() {
  local f pid exe
  f=$(pidfile "$1")
  [ -f "$f" ] || return 1
  pid=$(cat -- "$f")
  [[ $pid =~ ^[0-9]+$ ]] || return 1
  [ -d "/proc/$pid" ] || return 1
  # A binary rebuilt while its process runs shows as "<path> (deleted)".
  exe=$(readlink "/proc/$pid/exe" 2>/dev/null) || return 1
  binary_of "$1" | grep -qxF -- "${exe% (deleted)}" || return 1
  if [ "$1" = postgres ]; then
    # Native binaries are shared across roots. A reused pid running the same postgres executable
    # is ours only when its command line still names this root's data directory.
    local args=() i owned=false
    mapfile -d '' -t args <"/proc/$pid/cmdline" 2>/dev/null || return 1
    for ((i = 0; i + 1 < ${#args[@]}; i++)); do
      if [ "${args[i]}" = -D ] && [ "${args[i + 1]}" = "$PGDATA" ]; then owned=true; break; fi
    done
    "$owned" || return 1
  fi
  printf '%s\n' "$pid"
}

running() { pid_of "$1" >/dev/null; }

port_open() { (: <"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }

# spawn [--append] NAME LOG ENV_ARRAY CMD...: start CMD in its own session under `env -i` with the
# named environment, its output to LOG (appended with --append, else LOG is truncated), and record
# its pid in NAME's pidfile. CMD runs under `taskset -c LOADTEST_SERVER_CPUS` when that list is
# set (server_cpus_check).
spawn() {
  local append=false
  if [ "$1" = --append ]; then
    append=true
    shift
  fi
  local name=$1 log=$2
  local -n spawn_env=$3
  shift 3
  server_cpus_check "$name"
  local f pin
  mapfile -t pin < <(pin_words "${LOADTEST_SERVER_CPUS:-}")
  f=$(pidfile "$name")
  mkdir -p -- "$RUN" "$(dirname -- "$log")" "$ROOT/tmp"
  rm -f -- "$f"
  $append || : >"$log"
  # The shell writes its own pid and execs CMD (through taskset, which execs it in turn), so the
  # pidfile names CMD's process. Descriptor 9, the run lock (common.sh), is closed, so a stack
  # process never holds the lock.
  # shellcheck disable=SC2016
  setsid -f env -i "${spawn_env[@]}" /bin/sh -c 'echo "$$" >"$0.tmp" && mv -f -- "$0.tmp" "$0" && exec "$@"' \
    "$f" "${pin[@]}" "$@" >>"$log" 2>&1 </dev/null 9>&-
  # Wait until the pidfile names a process running NAME's binary (the shell has exec'd).
  local i
  for ((i = 0; i < 100; i++)); do
    running "$name" && return 0
    sleep 0.1
  done
  tail -n 40 -- "$log" >&2 || true
  die "$name did not start; see $log"
}

# server_cpus_check NAME: every server process of the stack runs on one CPU list. stack.json's
# server_cpus is the list the running processes started on; NAME (a process about to start, or
# "stack.sh <command>" for a whole command, before it stops anything) is refused when another
# stack process still runs and that list is not LOADTEST_SERVER_CPUS, since a reset restarts
# Dispatch, NATS and the listener but leaves Postgres and the proxy running on the list they
# started with. Otherwise LOADTEST_SERVER_CPUS becomes the stack's list.
server_cpus_check() {
  local name=$1 p others="" recorded want=${LOADTEST_SERVER_CPUS:-}
  for p in "${PROCESSES[@]}"; do
    if [ "$p" != "$name" ] && running "$p"; then others+="${others:+, }$p"; fi
  done
  recorded=$(jq -r '.server_cpus // ""' "$STACK")
  if [ -n "$others" ] && [ "$recorded" != "$want" ]; then
    die "$name would start on LOADTEST_SERVER_CPUS='$want', and the stack's running processes ($others) started on '$recorded' ('' is unpinned): the server side runs on one CPU list. Run stack.sh stop, then start the stack again with the list you want"
  fi
  # shellcheck disable=SC2016 # jq expands the filter's variable.
  [ "$recorded" = "$want" ] || stack_set '.server_cpus = $c' --arg c "$want"
}

# wait_for WHAT SECONDS NAME LOG CMD...: poll CMD every 0.5 s until it succeeds; fail with LOG's tail
# when NAME's process dies or the time runs out.
wait_for() {
  local what=$1 seconds=$2 name=$3 log=$4
  shift 4
  local deadline=$((SECONDS + seconds))
  until "$@" >/dev/null 2>&1; do
    if ! running "$name"; then
      tail -n 40 -- "$log" >&2 || true
      die "$name exited before $what; log: $log"
    fi
    if ((SECONDS >= deadline)); then
      tail -n 40 -- "$log" >&2 || true
      die "timed out after ${seconds}s waiting for $what; log: $log"
    fi
    sleep 0.5
  done
}

stop_one() {
  local name=$1 pid
  if ! pid=$(pid_of "$name"); then
    rm -f -- "$(pidfile "$name")"
    [ -f "$STACK" ] && set_pid "$name" 0
    return 0
  fi
  # Postgres: SIGINT is its fast shutdown; the Go processes shut down on SIGTERM.
  local sig=TERM
  [ "$name" = postgres ] && sig=INT
  kill -s "$sig" "$pid" 2>/dev/null || true
  local deadline=$((SECONDS + 60))
  while [ -d "/proc/$pid" ] && ((SECONDS < deadline)); do
    sleep 0.2
  done
  if [ -d "/proc/$pid" ]; then
    note "$name (pid $pid) still running after 60 s; sending SIGKILL"
    kill -s KILL "$pid" 2>/dev/null || true
    while [ -d "/proc/$pid" ]; do sleep 0.2; done
  fi
  note "stopped $name (pid $pid)"
  rm -f -- "$(pidfile "$name")"
  set_pid "$name" 0
}

# port_holder PORT SECONDS: "pid N (command)" of each process of this PID namespace that holds a
# socket listening on PORT, joined with ", ", each command line through common.sh's printable. It
# reads the listening sockets' inodes from <proc>/net/tcp and <proc>/net/tcp6, falling back to
# /proc/net when neither is readable, and looks for them among the descriptors in <proc>/<pid>/fd.
# Here <proc> is ${proc_root:-/proc}: nothing sets proc_root, and a caller can give it a proc root
# of just the processes it reads. A listener of another PID namespace (another Legion role of this
# pod, which shares the network namespace) has its socket in /proc/net/tcp and no process here, so
# the result is empty.
#
# Looking for an inode among the descriptors reads a link of every descriptor of every process on
# the machine, so the look is one `find`, never a program per descriptor, and it is bounded to
# SECONDS (common.sh's bounded_list): port_holder prints the holders it found and fails with 3
# when the bound ended it.
# A find failure prints its complaint and fails with 2 instead.
#
# Each table is read by one awk, front to back, as scripts/e2e/lib/rig.sh's listening_holders
# reads it, never by bash's `read`: on a file it can seek, `read` takes a block and seeks back to
# the end of its line, once for each row, and the kernel makes a /proc table again for every seek,
# from its current sockets. Once sockets come and go the offset it seeks back to no longer starts
# a row, so a row can be cut or missed.
port_holder() {
  bounded_list "$2" port_holder_walk "$1"
}

# port_holder_walk PORT: one "pid N (command)" line for each process that holds a socket listening
# on PORT (port_holder). mapfile collects matching descriptors from find before the loop prints
# each holder line.
# The subshell keeps the temporary file's cleanup traps out of the caller.
port_holder_walk() (
  local proc=${proc_root:-/proc} hex file inode link pid cmd
  local listing err status=0 complaint= line rest
  local tcp_root=$proc
  [ -r "$tcp_root/net/tcp" ] || [ -r "$tcp_root/net/tcp6" ] || tcp_root=/proc
  local -a names=() inodes=()
  printf -v hex '%04X' "$1"
  for file in "$tcp_root/net/tcp" "$tcp_root/net/tcp6"; do
    [ -r "$file" ] || continue
    mapfile -t inodes < <(awk -v port=":$hex" '$4 == "0A" && substr($2, length($2) - 4) == port { print $10 }' "$file")
    for inode in "${inodes[@]}"; do
      names+=(${names[0]+-o} -lname "socket:\[$inode\]")
    done
  done
  [ "${#names[@]}" -gt 0 ] || return 0
  local -a entries=("$proc"/[0-9]*/fd)
  [ -e "${entries[0]}" ] || return 0
  err=$(mktemp "${TMPDIR:-/tmp}/port-holder.XXXXXX") || {
    printf 'port_holder: no file to keep find'\''s complaints in, so %s was not read\n' "$proc" >&2
    return 2
  }
  trap 'rm -f -- "$err"' EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
  local -A seen=()
  local -a links=()
  # shellcheck disable=SC2185 # find reads its paths from stdin (-files0-from -), not from argv
  listing=$(printf '%s\0' "${entries[@]}" | LC_ALL=C find -files0-from - -mindepth 1 -maxdepth 1 \( "${names[@]}" \) -print 2>"$err" || exit "$?") || status=$?
  # Inline proc_walk_complaint's filter: bounded_list copies only this function and printable's helpers.
  while IFS= read -r line || [ -n "$line" ]; do
    rest=${line#*find: \'"$proc"/}
    [ "$rest" = "$line" ] || [[ ! $rest =~ ^[0-9]+(/[^\']*)?\':\ (Permission\ denied|No\ such\ file\ or\ directory)$ ]] || continue
    complaint=$line
    break
  done <"$err"
  [ "$status" -le 1 ] || complaint=${complaint:-"find ended with status $status and printed nothing"}
  if [ -n "$complaint" ]; then
    printf 'port_holder: find exited %s reading %s: %s\n' "$status" "$proc" "$complaint" >&2
    return 2
  fi
  [ -z "$listing" ] || mapfile -t links <<<"$listing"
  for link in "${links[@]}"; do
    pid=${link#"$proc"/}
    pid=${pid%%/*}
    [ -z "${seen[$pid]:-}" ] || continue
    seen[$pid]=1
    cmd=$(tr '\0' ' ' <"$proc/$pid/cmdline" 2>/dev/null) || continue
    printf 'pid %s (%s)\n' "$pid" "$(printable "${cmd% }")"
  done
)

# PORT_HOLDER_SECONDS: check_port's bound on port_holder, the shortest wait any start gives its
# service (wait_for 30, the proxies and NATS), so naming a port's holder never takes longer than
# starting what will hold it.
PORT_HOLDER_SECONDS=30

# check_port NAME PORT_KEY: refuse a port another process holds, naming it when this PID namespace
# can see it, and saying that it cannot when it cannot. A port this namespace cannot see is most
# often another Legion role of the pod whose LOADTEST_ROOT hashed into this root's block of ports
# (common.sh: a block out of 200, so about 1 pair of roots in 200 collides), and then all 10 ports
# are the same, so the refusal names the block and both remedies. It says that only of a port this
# root's block still sets: a port stack.json recorded under another block, or one a LOADTEST_*_PORT
# overrides, is held by whoever holds it, which this root's block says nothing about. It refuses
# first, whoever holds it, a port inside the machine's ephemeral range, which any outgoing
# connection may take as its source port before this process binds it.
check_port() {
  local name=$1 key=$2 p holders block cut="" look=0
  local remedy="or set ${PORT_VAR[$key]} to a port no one holds and rerun stack.sh setup with it set, then stack.sh start (start reads the ports stack.json records, so a port variable takes effect only through setup)"
  p=$(port "$key")
  if port_in_ephemeral "$p"; then
    die "port $p ($key, for $name) is inside this machine's ephemeral range $(ephemeral_range | tr ' ' '-') (ip_local_port_range), so any outgoing connection may take it as its source port before $name binds it; rerun stack.sh setup with no port variable set, which moves every recorded port inside that range to this root's block below it, or set ${PORT_VAR[$key]} to a port outside that range and rerun stack.sh setup with it set, then stack.sh start"
  fi
  port_open "$p" || return 0
  holders=$(port_holder "$p" "$PORT_HOLDER_SECONDS") || look=$?
  case $look in
    0) ;;
    3) cut=" (the look for the processes holding it stopped at its $PORT_HOLDER_SECONDS s bound, so others may hold it too)" ;;
    *) return "$look" ;;
  esac
  [ -n "$holders" ] &&
    die "port $p ($key, for $name) is already in use by $holders$cut, which is not this stack's; stop it and rerun stack.sh start, $remedy"
  [ -z "$cut" ] ||
    die "port $p ($key, for $name) is already in use, and the look for the process of this PID namespace that holds it stopped at its $PORT_HOLDER_SECONDS s bound before it found one; stop whatever holds it and rerun stack.sh start, $remedy"
  block=$(port_block "$LOADTEST_ROOT")
  [ "$p" = "$(default_port "$key" "$block")" ] ||
    die "port $p ($key, for $name) is already in use, and no process of this PID namespace holds it: another Legion role of this pod, or another PID namespace, may hold it, in the network namespace they share. This port is not the default of this root's port block $block (stack.json records it, or ${PORT_VAR[$key]} sets it). Stop whatever holds it and rerun stack.sh start, $remedy"
  die "port $p ($key, for $name) is already in use, and no process of this PID namespace holds it: another Legion role of this pod, or another PID namespace, may hold it, in the network namespace they share. This root is in port block $block of $PORT_BLOCKS (the block is the hash of $LOADTEST_ROOT modulo $PORT_BLOCKS), and a second root in block $block holds these same 10 ports. Stop that stack from the role that started it and rerun stack.sh start; or set the LOADTEST_*_PORT variables (${PORT_VAR[$key]} for this one) to ports no one holds and rerun stack.sh setup with them set, then stack.sh start (start reads the ports stack.json records, so a port variable takes effect only through setup); or move this stack to another LOADTEST_ROOT, which picks another block with probability $((PORT_BLOCKS - 1))/$PORT_BLOCKS, and run stack.sh setup and stack.sh start there"
}

ports_of() {
  case $1 in
    proxy) printf '%s\n' proxy proxy_stats ;;
    nats) printf '%s\n' nats nats_monitor ;;
    dispatch) printf '%s\n' dispatch pprof metrics ;;
    *) printf '%s\n' "$1" ;;
  esac
}

start_postgres() {
  if running postgres; then
    local preloads compression
    preloads=$(sql postgres 'show shared_preload_libraries') || return 1
    [[ $preloads =~ (^|,)[[:space:]]*(pg_textsearch|\"pg_textsearch\")[[:space:]]*(,|$) ]] ||
      die "the running Postgres does not preload pg_textsearch. Run stack.sh stop, then stack.sh start."
    compression=$(sql postgres 'show pg_textsearch.compress_segments') || return 1
    [[ $compression == off ]] ||
      die "the running Postgres runs with pg_textsearch.compress_segments '$compression', not off. Run stack.sh stop, then stack.sh start."
    return 0
  fi
  check_port postgres postgres
  local log=$LOGS/postgres.out
  # The postmaster takes its port on the command line, so a changed LOADTEST_PG_PORT needs no initdb.
  # Set the preload here for every owned start, regardless of the installation's sample config, and
  # pg_textsearch's segment compression off, as production's Cloud SQL flag sets it: 1.5.1 cannot
  # read a compressed posting block near a segment's end (timescale/pg_textsearch#584, fixed in
  # 1.6.0), and an index holding one refuses every read until REINDEX.
  spawn postgres "$log" pg_env "$PGBIN/postgres" -D "$PGDATA" -p "$(port postgres)" \
    -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off
  wait_for "Postgres to accept connections" 60 postgres "$log" sql postgres 'select 1'
  check_cluster_locale
  set_pid postgres "$(pid_of postgres)"
  note "postgres pid $(pid_of postgres) on 127.0.0.1:$(port postgres)"
}

start_proxy() {
  running proxy && return 0
  check_port proxy proxy
  check_port proxy proxy_stats
  local log=$LOGS/proxy.out
  spawn proxy "$log" base_env "$BIN/loadgen" proxy -listen "127.0.0.1:$(port proxy)" \
    -target "127.0.0.1:$(port postgres)" -rtt "${LOADTEST_PROXY_RTT:-1ms}" -stats "127.0.0.1:$(port proxy_stats)"
  wait_for "the latency proxy" 30 proxy "$log" port_open "$(port proxy)"
  set_pid proxy "$(pid_of proxy)"
  note "proxy pid $(pid_of proxy) on 127.0.0.1:$(port proxy) (rtt ${LOADTEST_PROXY_RTT:-1ms}, wire counts on 127.0.0.1:$(port proxy_stats))"
}

nats_named() {
  [ "$(curl -fsS --max-time 2 "http://127.0.0.1:$(port nats_monitor)/varz" | jq -r .server_name)" = "$(stack_name)" ]
}

# start_nats starts NATS on a fresh JetStream store, so every start begins with no streams, and
# provisions it with the buckets a listener copies, which no listener creates.
start_nats() {
  running nats && return 0
  check_port nats nats
  check_port nats nats_monitor
  [ -x "$BIN/fixturebuckets" ] || die "no fixturebuckets binary at $BIN/fixturebuckets; run stack.sh setup first"
  local store=$ROOT/nats/store log=$LOGS/nats.out
  rm -rf -- "$store"
  mkdir -p -- "$store"
  spawn nats "$log" base_env "$BIN/nats-server" -js -a 127.0.0.1 -p "$(port nats)" -n "$(stack_name)" \
    -m "$(port nats_monitor)" -sd "$store"
  wait_for "NATS /varz to name the stack" 30 nats "$log" nats_named
  set_pid nats "$(pid_of nats)"
  note "nats pid $(pid_of nats) on 127.0.0.1:$(port nats), monitor $(port nats_monitor), store $store"
  "$BIN/fixturebuckets" -url "nats://127.0.0.1:$(port nats)" >"$LOGS/fixturebuckets.out" 2>&1 ||
    die "fixturebuckets could not provision NATS on 127.0.0.1:$(port nats); see $LOGS/fixturebuckets.out"
}

# listener_up sends the listener's bearer on curl's standard input, in no command line.
listener_up() {
  printf 'Authorization: Bearer %s' "$(jq -r .listener_token "$STACK")" |
    curl -fsS --max-time 2 -H @- "http://127.0.0.1:$(port listener)/v1/sessions"
}

# start_listener starts dev-oidc-issuer, the stand-in for Dispatch's service-account token issuer,
# then the listener verifying its tokens. Dispatch presents the token the issuer writes and keeps
# fresh (ISSUER_TOKEN_FILE) as its identity at the listener, the one the listener takes every
# send's source dispatch and a send's role mark from (ENVOY_DISPATCH_PRINCIPAL): without it
# Dispatch refuses every send before it calls the listener. The issuer serves a port the kernel
# picks, which only the listener reads, and is stopped and started with it (stack.sh stop listener
# stops both); its key lives in its memory, so a listener verifies only the tokens of the issuer
# started beside it, and Dispatch reads the token file at each call.
ISSUER_AUDIENCE=envoy-listener-loadtest
ISSUER_PRINCIPAL=system:serviceaccount:loadtest:dispatch
issuer_url() { grep -o 'issuer listening url=[^ ]*' "$LOGS/issuer.out" | tail -n1 | cut -d= -f2-; }
start_listener() {
  running listener && return 0
  check_port listener listener
  # shellcheck disable=SC2034
  local issuer_env=("${base_env[@]}")
  stop_one issuer
  spawn issuer "$LOGS/issuer.out" issuer_env "$BIN/dev-oidc-issuer" \
    --token "$ISSUER_AUDIENCE=$ISSUER_PRINCIPAL=$ISSUER_TOKEN_FILE"
  wait_for "dev-oidc-issuer to report its URL" 30 issuer "$LOGS/issuer.out" issuer_url
  set_pid issuer "$(pid_of issuer)"
  local log=$LOGS/listener.out
  # internal/config/config.go Load: the listener's settings.
  # shellcheck disable=SC2034
  local listener_env=("${base_env[@]}"
    "PORT=$(port listener)"
    "ENVOY_LISTEN_HOST=127.0.0.1"
    "ENVOY_MACHINE_ID=$(stack_name)"
    "NATS_URLS=nats://127.0.0.1:$(port nats)"
    "ENVOY_API_TOKEN=$(jq -r .listener_token "$STACK")"
    "ENVOY_OIDC_ISSUER=$(issuer_url)"
    "ENVOY_OIDC_AUDIENCE=$ISSUER_AUDIENCE"
    "ENVOY_DISPATCH_PRINCIPAL=$ISSUER_PRINCIPAL")
  spawn listener "$log" listener_env "$BIN/envoy-listener"
  wait_for "the listener's /v1/sessions" 60 listener "$log" listener_up
  set_pid listener "$(pid_of listener)"
  note "listener pid $(pid_of listener) on 127.0.0.1:$(port listener), Dispatch's identity from dev-oidc-issuer pid $(pid_of issuer) at $(issuer_url)"
}

dispatch_ready() {
  local reply
  reply=$(curl -fsS --max-time 1 "http://127.0.0.1:$(port dispatch)/readyz" --write-out '\n%{http_code}') || return 1
  [[ ${reply##*$'\n'} == 200 ]] && jq -e '.ready == true' <<<"${reply%$'\n'*}"
}

dispatch_healthy() {
  curl -fsS --max-time 5 "http://127.0.0.1:$(port dispatch)/healthz" | jq -e '.ok and .nats'
}

# start_envoy_proxy RTT: the latency proxy in front of the listener that Dispatch's ENVOY_URL names
# under LOADTEST_ENVOY_RTT. loadgen keeps the listener's own address.
start_envoy_proxy() {
  local rtt=$1
  check_port envoy_proxy envoy_proxy
  local log=$LOGS/envoy-proxy.out
  spawn envoy_proxy "$log" base_env "$BIN/loadgen" proxy -listen "127.0.0.1:$(port envoy_proxy)" \
    -target "127.0.0.1:$(port listener)" -rtt "$rtt"
  wait_for "the listener's latency proxy" 30 envoy_proxy "$log" port_open "$(port envoy_proxy)"
  set_pid envoy_proxy "$(pid_of envoy_proxy)"
  note "envoy_proxy pid $(pid_of envoy_proxy) on 127.0.0.1:$(port envoy_proxy) toward the listener (rtt $rtt)"
}

# start_dispatch LOG [BINARY [DB [SECONDS]]]: BINARY (default $BIN/envoy-dispatch) on database DB
# (default dispatch), through the latency proxy unless LOADTEST_PG_DIRECT=1, and with ENVOY_URL
# through envoy_proxy when LOADTEST_ENVOY_RTT is set; waits for /readyz on step-on builds, then up
# to SECONDS (default 120) for /healthz to report ok and NATS.
start_dispatch() {
  local log=$1 binary=${2:-$BIN/envoy-dispatch} db=${3:-dispatch} healthz_seconds=${4:-120}
  [ -x "$binary" ] || die "no Dispatch binary at $binary; run stack.sh setup first"
  running dispatch && die "Dispatch is already running (pid $(pid_of dispatch)); stack.sh stop dispatch first"
  local direct=false rtt=${LOADTEST_ENVOY_RTT:-}
  [ "${LOADTEST_PG_DIRECT:-}" = 1 ] && direct=true
  stop_one envoy_proxy
  [ -z "$rtt" ] || start_envoy_proxy "$rtt"
  launch_dispatch "$log" "$direct" "$rtt" "$binary" "$db" "$healthz_seconds"
}

# launch_dispatch LOG PG_DIRECT ENVOY_RTT BINARY DB SECONDS [--append]: start BINARY on database DB
# with the given Postgres path and listener path, record them, its log and its pid in stack.json
# (restart-dispatch starts it again from that record). Run the migrate step before starting builds
# that support it, wait for /readyz on those builds, and wait up to SECONDS for /healthz on all builds.
launch_dispatch() {
  local log=$1 direct=$2 rtt=$3 binary=$4 db=$5 healthz_seconds=$6 append=()
  [ "${7:-}" = --append ] && append=(--append)
  local procs
  procs=$(gomaxprocs) || exit 1
  check_port dispatch dispatch
  check_port dispatch pprof
  check_port dispatch metrics
  local pg_port envoy_port
  pg_port=$(port proxy)
  if [ "$direct" = true ]; then
    pg_port=$(port postgres)
  else
    running proxy || die "the latency proxy is not running; stack.sh start (or LOADTEST_PG_DIRECT=1)"
  fi
  envoy_port=$(port listener)
  if [ -n "$rtt" ]; then
    running envoy_proxy || die "the listener's latency proxy (envoy_proxy) is not running"
    envoy_port=$(port envoy_proxy)
  fi
  # A build with a pprof.go of its own reads DISPATCH_PPROF_PORT; one without it carries stack.sh's
  # overlay (build_dispatch_at), which reads LOADTEST_DISPATCH_PPROF_PORT.
  local pprof_var=DISPATCH_PPROF_PORT migrate_step=false overlay fields
  if [ -f "$binary.json" ]; then
    fields=$(jq -r '[(.dispatch_pprof_overlay | tostring == "true"),
      (if has("migrate_step") then (.migrate_step == true) else "missing" end)] | @tsv' "$binary.json")
    IFS=$'\t' read -r overlay migrate_step <<<"$fields"
    [ "$overlay" != true ] || pprof_var=LOADTEST_DISPATCH_PPROF_PORT
    if [ "$migrate_step" = missing ]; then
      note "$binary.json has no migrate_step key; using legacy startup. stack.sh setup writes the migrate_step key"
    fi
  elif "$binary" migrate --help >/dev/null 2>&1; then
    migrate_step=true
  fi
  local webdist=$ROOT/webdist
  mkdir -p -- "$webdist" "$STACK_HOME"
  # scripts/e2e/dispatch-session-settings.sh's Dispatch, on the stack's ports and tokens. No
  # DISPATCH_SIGNING_KEY: Dispatch keeps its key under the stack's HOME (XDG_DATA_HOME), so it is the
  # same across steps. No AWS_*: no Bedrock calls. The replay seed's build (35efd326) lacks pprof.go,
  # so the overlay's LOADTEST_DISPATCH_PPROF_PORT stands in for DISPATCH_PPROF_PORT.
  local dispatch_env=("${base_env[@]}"
    "DATABASE_URL=postgres://postgres@127.0.0.1:$pg_port/$db?sslmode=disable"
    "DISPATCH_AGENT_TOKEN=$(jq -r .dispatch_token "$STACK")"
    "DISPATCH_IDENTITY=header:X-Dispatch-User"
    "DISPATCH_IDENTITY_HEADER_TRUSTED=1"
    "DISPATCH_LISTEN_HOST=127.0.0.1"
    "DISPATCH_PORT=$(port dispatch)"
    "DISPATCH_SERVER_URL=http://127.0.0.1:$(port dispatch)"
    "DISPATCH_WEB_DIST=$webdist"
    "$pprof_var=$(port pprof)"
    "GOMAXPROCS=$procs"
    "NATS_URLS=nats://127.0.0.1:$(port nats)"
    "ENVOY_URL=http://127.0.0.1:$envoy_port"
    "ENVOY_TOKEN=$(jq -r .listener_token "$STACK")"
    "ENVOY_ACCOUNT_TOKEN_FILE=$ISSUER_TOKEN_FILE")
  if [ "$migrate_step" != true ]; then
    # Keep the old metrics setting for historical builds. Migrate runs config check, which
    # refuses DISPATCH_METRICS_ADDR because this tree has no setting of that name.
    dispatch_env+=("DISPATCH_METRICS_ADDR=127.0.0.1:$(port metrics)")
  fi
  # LOADTEST_DISPATCH_ENV names a file of NAME=value lines appended to that environment, which is
  # how the spec-loop stack points Dispatch at `loadgen stub-embed` (DISPATCH_EMBEDDER=azure, the
  # DISPATCH_AZURE_* settings and SSL_CERT_FILE for the stub's own certificate), and how a lists
  # run points it at `loadgen roster-front` (ENVOY_URL=http://127.0.0.1:<the front's port>): a line
  # names a variable the list above sets too, and env(1) takes the later of the two. It is a file
  # rather than a variable so a key never reaches another process's argv or environment listing.
  if [ -n "${LOADTEST_DISPATCH_ENV:-}" ]; then
    [ -r "$LOADTEST_DISPATCH_ENV" ] || die "LOADTEST_DISPATCH_ENV=$LOADTEST_DISPATCH_ENV is not readable"
    local line
    while IFS= read -r line; do
      case $line in '' | '#'*) continue ;; esac
      [ "${line%%=*}" != "$line" ] || die "LOADTEST_DISPATCH_ENV=$LOADTEST_DISPATCH_ENV holds a line that is not NAME=value: $line"
      dispatch_env+=("$line")
    done <"$LOADTEST_DISPATCH_ENV"
  fi
  if [ "$migrate_step" = true ]; then
    local -a pin
    mapfile -t pin < <(pin_words "${LOADTEST_SERVER_CPUS:-}")
    mkdir -p -- "$(dirname -- "$log")" "$ROOT/tmp"
    if [ "${#append[@]}" = 0 ]; then : >"$log"; fi
    note "running $binary migrate on database $db; log: $log"
    local status=0
    env -i "${dispatch_env[@]}" "${pin[@]}" "$binary" migrate >>"$log" 2>&1 </dev/null 9>&- || status=$?
    if ((status != 0)); then
      tail -n 40 -- "$log" >&2 || true
      die "$binary migrate failed (exit $status); log: $log"
    fi
    dispatch_env+=("DISPATCH_MIGRATE_STEP=on")
    append=(--append)
    note "starting $binary with DISPATCH_MIGRATE_STEP=on"
  fi
  spawn "${append[@]}" dispatch "$log" dispatch_env "$binary"
  set_pid dispatch "$(pid_of dispatch)"
  # shellcheck disable=SC2016 # jq expands the filter's variables.
  stack_set '.pg_direct = $d | .envoy_rtt = $r | .dispatch_log = $l | .dispatch_binary = $b | .dispatch_db = $db | .dispatch_healthz_seconds = $s' \
    --argjson d "$direct" --arg r "$rtt" --arg l "$log" --arg b "$binary" --arg db "$db" --argjson s "$healthz_seconds"
  if [ "$migrate_step" = true ]; then
    wait_for "Dispatch /readyz" 30 dispatch "$log" dispatch_ready
    note "Dispatch /readyz returned 200"
  fi
  wait_for "Dispatch /healthz to report ok and NATS" "$healthz_seconds" dispatch "$log" dispatch_healthy
  if [ "$migrate_step" = true ]; then
    note "Dispatch /healthz reported ok and NATS"
  fi
  note "dispatch pid $(pid_of dispatch) ($binary, database $db, GOMAXPROCS $procs) on 127.0.0.1:$(port dispatch), pprof $(port pprof), metrics $(port metrics), postgres via port $pg_port, listener via port $envoy_port; log $log"
}

# ---- builds ------------------------------------------------------------------------------------------

# resolve_commit REV: REV's full commit id in the checkout; refused, naming REV, when it names none.
resolve_commit() {
  git -C "$SRC" rev-parse --verify --quiet "$1^{commit}" ||
    die "'$1' names no commit in $SRC"
}

# newest_migration ENVOY_DIR: the highest version prefix of a migration file in that tree, an
# integer.
newest_migration() {
  local file
  file=$(cd -- "$1/internal/dispatch/store/migrations" && printf '%s\n' [0-9]*.sql | sort -n | tail -n1)
  printf '%s\n' "$((10#${file%%_*}))"
}

# migration_versions ENVOY_DIR: every migration version in that tree, as a JSON array in ascending
# order: the leading digits of each [0-9]*.up.sql name, as the runners read them.
migration_versions() {
  local file
  for file in "$1"/internal/dispatch/store/migrations/[0-9]*.up.sql; do
    file=${file##*/}
    printf '%s\n' "$((10#${file%%_*}))"
  done | sort -n | jq -s -c .
}

# write_build_json BINARY ENVOY_DIR COMMIT TREE DIRTY PATCH PATCH_SHA256 OVERLAY: BINARY.json, the
# build's record (an empty TREE, PATCH or PATCH_SHA256 is null). dispatch_src is ENVOY_DIR, the
# packages/envoy tree the binary was built from, which seed --corpus runs cmd/dispatch-seed from
# (common.sh dispatch_seed_tree).
write_build_json() {
  local binary=$1 dir=$2 migrate_step=false table=$2/cmd/dispatch/subcommands.go
  # Read the built tree, not the stack.sh checkout. Old trees might not have a command table.
  if [ -f "$table" ] && awk '
    /^var subcommands = / { in_table = 1; next }
    in_table && /^}/ { exit }
    in_table && /^[[:blank:]]*\{"migrate",/ { found = 1; exit }
    END { exit !found }
  ' "$table"; then
    migrate_step=true
  fi
  jq -n --arg commit "$3" --arg tree "$4" --argjson dirty "$5" --arg patch "$6" --arg patch_sha "$7" \
    --argjson overlay "$8" --arg binary_sha "$(sha256_of "$binary")" --arg src "$dir" \
    --arg go "$(go version "$binary" | awk '{ print $NF }')" --argjson migration "$(newest_migration "$dir")" \
    --argjson migrations "$(migration_versions "$dir")" \
    --argjson migrate_step "$migrate_step" \
    'def orNull: if . == "" then null else . end;
     {dispatch_commit: $commit, dispatch_tree: ($tree | orNull), dispatch_src: $src, build_dirty: $dirty,
      patch: ($patch | orNull), patch_sha256: ($patch_sha | orNull), dispatch_pprof_overlay: $overlay,
      dispatch_binary_sha256: $binary_sha, go_version: $go, newest_migration: $migration,
      migrations: $migrations, migrate_step: $migrate_step}' >"$binary.json"
}

# build_dispatch_at REV OUT [PATCH]: build cmd/dispatch of commit REV (PATCH applied) into OUT, and
# write OUT.json. The tree is a `git archive` export of REV's packages/envoy under
# $ROOT/dispatch-src/<commit>[-<first 12 hex of PATCH's sha256>], reused once marked .complete; a
# tree without cmd/dispatch/pprof.go gets the pprof overlay. Sets BUILT_TREE to its packages/envoy.
build_dispatch_at() {
  local rev=$1 out=$2 patch=${3:-} sha
  sha=$(resolve_commit "$rev") || exit 1
  local key=$sha patch_sha="" patch_name=""
  if [ -n "$patch" ]; then
    [ -f "$patch" ] || die "no patch at $patch"
    patch_sha=$(sha256_of "$patch")
    patch_name=$(basename -- "$patch")
    key+=-${patch_sha:0:12}
  fi
  local srcroot=$ROOT/dispatch-src
  local tree=$srcroot/$key
  if [ ! -f "$tree/.complete" ]; then
    note "exporting packages/envoy at $sha${patch:+ with $patch_name} into $tree"
    rm -rf -- "$tree"
    mkdir -p -- "$tree"
    git -C "$SRC" archive "$sha" packages/envoy | tar -x -C "$tree"
    if [ -n "$patch" ]; then
      # The export is no repository: the ceiling keeps git apply from finding one above it.
      (cd -- "$tree" && GIT_CEILING_DIRECTORIES=$srcroot git apply -p1 "$patch") ||
        die "$patch does not apply to $sha"
    fi
    : >"$tree/.complete"
  fi
  BUILT_TREE=$tree/packages/envoy
  local overlay=false
  if [ ! -f "$BUILT_TREE/cmd/dispatch/pprof.go" ]; then
    cp -f -- "$PPROF_OVERLAY" "$BUILT_TREE/cmd/dispatch/zz_loadtest_pprof.go"
    overlay=true
  fi
  note "building $out from $sha${patch:+ + $patch_name} (pprof overlay: $overlay)"
  (cd -- "$BUILT_TREE" && GOWORK=off GOTOOLCHAIN=local go build -o "$out" ./cmd/dispatch)
  write_build_json "$out" "$BUILT_TREE" "$sha" "$(git -C "$SRC" rev-parse "$sha:packages/envoy")" false \
    "$patch_name" "$patch_sha" "$overlay"
}

# check_pg_bindir: inspect the selected native installation without installing or changing files.
# Its own pg_config locates the extensions. A system pg_config can name another major's files.
check_pg_bindir() {
  local tool share lib ext
  for tool in postgres initdb pg_config psql pg_dump pg_restore; do
    pg_tool "$PGBIN" "$tool" >/dev/null
  done
  share=$("$PGBIN/pg_config" --sharedir)/extension
  lib=$("$PGBIN/pg_config" --pkglibdir)
  for ext in vector btree_gin pg_textsearch; do
    if [ ! -f "$share/$ext.control" ] || [ ! -f "$lib/$ext.so" ]; then
      die "the native Postgres in $PGBIN has no $ext extension ($share/$ext.control, $lib/$ext.so). Install PostgreSQL 18 with vector, contrib btree_gin and pg_textsearch 1.5.1 before setup. This stack does not modify that installation."
    fi
  done
  if ! grep -Eq "^[[:space:]]*default_version[[:space:]]*=[[:space:]]*'1[.]5[.]1'[[:space:]]*(#.*)?$" \
    "$share/pg_textsearch.control" || [ ! -f "$share/pg_textsearch--1.5.1.sql" ]; then
    die "the native Postgres in $PGBIN must supply pg_textsearch 1.5.1 as its default version and $share/pg_textsearch--1.5.1.sql. This stack does not install or update extensions."
  fi
}

# ---- commands ----------------------------------------------------------------------------------------

cmd_setup() {
  local commit=""
  if [ -n "${LOADTEST_DISPATCH_COMMIT:-}" ]; then
    commit=$(resolve_commit "$LOADTEST_DISPATCH_COMMIT") || exit 1
  fi
  command -v go >/dev/null || die "go is required"
  command -v jq >/dev/null || die "jq is required"
  [ -d "$ENVOY_SRC/cmd/dispatch" ] || die "LOADTEST_SRC=$SRC holds no packages/envoy/cmd/dispatch"
  [ -d "$DISPATCH_SRC/packages/envoy/cmd/dispatch" ] || die "LOADTEST_DISPATCH_SRC=$DISPATCH_SRC holds no packages/envoy/cmd/dispatch"
  check_pg_bindir
  local postgres_version
  postgres_version=$("$PGBIN/postgres" --version)
  note "$postgres_version"
  mkdir -p -- "$BIN" "$RUN" "$LOGS" "$PGDIR/log" "$STACK_HOME" "$ROOT/tmp" "$ROOT/runs"
  [ -f "$PGDATA/PG_VERSION" ] || compile_pg_locale

  if [ -n "$commit" ]; then
    build_dispatch_at "$commit" "$BIN/envoy-dispatch"
  else
    note "building envoy-dispatch from $DISPATCH_SRC/packages/envoy into $BIN"
    (cd -- "$DISPATCH_SRC/packages/envoy" && go build -o "$BIN/envoy-dispatch" ./cmd/dispatch)
  fi
  note "building envoy-listener, dev-oidc-issuer, fixturebuckets and loadgen from $ENVOY_SRC into $BIN"
  (cd -- "$ENVOY_SRC" &&
    go build -o "$BIN/envoy-listener" ./cmd/listener &&
    go build -o "$BIN/dev-oidc-issuer" ./cmd/dev-oidc-issuer &&
    go build -o "$BIN/fixturebuckets" ./internal/testnats/cmd/fixturebuckets &&
    go build -o "$BIN/loadgen" ./loadtest)
  if [ -z "$commit" ]; then
    local dirty tree=""
    dirty=$(build_dirty)
    [ "$dirty" = true ] || tree=$(git -C "$DISPATCH_SRC" rev-parse HEAD:packages/envoy 2>/dev/null || true)
    write_build_json "$BIN/envoy-dispatch" "$DISPATCH_SRC/packages/envoy" "$(build_commit)" "$tree" "$dirty" "" "" false
  fi

  local nats_version
  nats_version=$(awk '$1 == "github.com/nats-io/nats-server/v2" { print $2; exit }' "$ENVOY_SRC/go.mod")
  [ -n "$nats_version" ] || die "$ENVOY_SRC/go.mod pins no github.com/nats-io/nats-server/v2"
  if ! { [ -x "$BIN/nats-server" ] && "$BIN/nats-server" --version | grep -qF "$nats_version"; }; then
    note "building nats-server $nats_version, the version $ENVOY_SRC/go.mod pins, into $BIN"
    build_nats_server "$ENVOY_SRC" "$nats_version" "$BIN/nats-server" || die "nats-server $nats_version, the version $ENVOY_SRC/go.mod pins, did not build"
  fi
  note "$("$BIN/nats-server" --version)"

  if [ ! -f "$PGDATA/PG_VERSION" ]; then
    note "initdb $PGDATA (libc locale $PG_LOCALE)"
    env -i "${pg_env[@]}" "$PGBIN/initdb" -D "$PGDATA" -U postgres --auth=trust -E UTF8 --locale-provider=libc --locale="$PG_LOCALE" >"$LOGS/initdb.out" 2>&1 ||
      die "initdb failed; see $LOGS/initdb.out"
    cat >>"$PGDATA/postgresql.conf" <<EOF

# stack.sh: the root report's settings, plus commit timestamps for delivery from commit and TCP only
# (no socket path, so a long LOADTEST_ROOT never meets the 107-byte socket path limit).
listen_addresses = '127.0.0.1'
unix_socket_directories = ''
max_connections = 800
shared_buffers = 1GB
fsync = on
full_page_writes = on
synchronous_commit = on
track_commit_timestamp = on
track_wal_io_timing = on
logging_collector = on
log_directory = '$PGDIR/log'
log_filename = 'postgresql-%Y%m%d-%H%M.log'
log_min_duration_statement = 50ms
log_lock_waits = on
log_line_prefix = '%m [%p] %a '
EOF
  fi
  write_stack_json
  # shellcheck disable=SC2016 # $b, $v and $l belong to jq.
  stack_set '.pg_bindir = $b | .postgres_version = $v | .pg_locale = $l' --arg b "$PGBIN" --arg v "$postgres_version" --arg l "$PG_LOCALE"
  check_ephemeral_ports "$(recorded_ports)"
}

cmd_start() {
  need_stack
  [ -f "$PGDATA/PG_VERSION" ] || die "no Postgres data directory at $PGDATA; run stack.sh setup first"
  check_pg_bindir
  # Every port a stopped process needs is checked before anything starts (check_port): free here,
  # and outside the range the kernel gives to outbound connections (a stack.json from before the
  # port base moved below that range still records one inside it, until a setup moves it).
  local p k
  for p in "${START_ORDER[@]}"; do
    running "$p" && continue
    for k in $(ports_of "$p"); do check_port "$p" "$k"; done
  done
  start_postgres
  start_proxy
  start_nats
  start_listener
}

# build_commit prints the commit of the checkout envoy-dispatch is built from, and build_dirty
# whether its tree has uncommitted changes, without touching the repository (no index refresh).
build_commit() { git -C "$DISPATCH_SRC" rev-parse HEAD 2>/dev/null || echo unknown; }
build_dirty() {
  local s
  s=$(git -C "$DISPATCH_SRC" --no-optional-locks status --porcelain 2>/dev/null) || {
    echo false
    return
  }
  [ -n "$s" ] && echo true || echo false
}

cmd_build_info() { printf '%s %s\n' "$(build_commit)" "$(build_dirty)"; }

db_exists() { [ "$(sql postgres "select count(*) from pg_database where datname = '$1'")" = 1 ]; }

# extend_events DB N: clone the comment.created events of DB, in id order and round again when
# needed, until its event log holds N rows. Each clone is a new row on its source's issue with that
# issue's next sequence, published (so the outbox sends nothing), created now. It is test data: the
# old backlog a browser tab coming back after an hour replays. Prints how many rows it added.
extend_events() {
  local db=$1 n=$2
  sql "$db" "with src as (
      select issue_key, type, actor, payload, notify, row_number() over (order by id) - 1 as k
      from events where type = 'comment.created' and issue_key is not null
    ), plan as (
      select g, s.issue_key, s.type, s.actor, s.payload, s.notify
      from generate_series(1, greatest(0, $n - (select count(*) from events))::int) g
      join src s on s.k = (g - 1) % greatest(1, (select count(*) from src))
    ), numbered as (
      select p.*, i.last_seq + row_number() over (partition by p.issue_key order by p.g) as seq
      from plan p join issues i on i.key = p.issue_key
    ), ins as (
      insert into events (issue_key, seq, type, actor, payload, notify, published_at)
      select issue_key, seq, type, actor, payload, notify, now() from numbered order by g
      returning issue_key, seq
    ), bump as (
      update issues i set last_seq = m.seq
      from (select issue_key, max(seq) as seq from ins group by issue_key) m
      where i.key = m.issue_key
    )
    select count(*) from ins"
}

# seed_counts DB: the seed's row counts, as seed.meta.json records them; the counts are common.sh's
# SEED_COUNTS_SQL, the same ones cluster.sh records.
seed_counts() { sql "$1" "$SEED_COUNTS_SQL"; }

# seed_database_url: the database the seed builds, reached directly, not through the latency proxy.
seed_database_url() { printf 'postgres://postgres@127.0.0.1:%s/dispatch?sslmode=disable\n' "$(port postgres)"; }

# seed_step NAME: one step of the seed's writes, whose order is common.sh's seed_writes.
seed_step() {
  case $1 in
    start-dispatch)
      # Its boot migrates the database the seed builds.
      LOADTEST_ENVOY_RTT='' start_dispatch "$LOGS/dispatch-seed.log"
      ;;
    seed)
      note "seeding through Dispatch (historical PG16 timing: 14 to 27 min on 2 vCPU); log $LOGS/seed.log"
      loadgen seed -out "$ROOT/seed.json" 2>&1 | tee "$LOGS/seed.log" >&2
      ;;
    seed-refs)
      note "writing production-shaped references (historical PG16 timing: about 23 min on 2 vCPU); log $LOGS/seed-refs.log"
      loadgen seed-refs 2>&1 | tee "$LOGS/seed-refs.log" >&2
      ;;
    seed-polls)
      note "writing the poll fixtures through Dispatch; log $LOGS/seed-polls.log"
      loadgen seed-polls -out "$ROOT/polls-seed.json" 2>&1 | tee "$LOGS/seed-polls.log" >&2
      local chain_sql
      chain_sql=$(jq -er '
        ([.reply_chains[] | .comment_ids as $ids | range(1; $ids | length) |
          "(\u0027\($ids[.])\u0027,\u0027\($ids[. - 1])\u0027)"] | join(",")) as $vals |
        if ($vals | length) == 0 then error("polls-seed.json holds no reply chain links")
        else "update comments as c set reply_to = v.parent::uuid from (values " + $vals + ") as v(id, parent) where c.id = v.id::uuid"
        end
      ' "$ROOT/polls-seed.json") || die "failed to build reply_to chain SQL from $ROOT/polls-seed.json"
      sql dispatch "$chain_sql" >/dev/null || die "failed to link reply chains in dispatch database"
      ;;
    seed-lists)
      # The list seed by SQL on the database Dispatch serves, and the people's agent tokens through
      # Dispatch's own route, so each token is a row of the template.
      note "writing the list seed and the people's agent tokens; log $LOGS/seed-lists.log"
      loadgen seed-lists 2>&1 | tee "$LOGS/seed-lists.log" >&2
      ;;
    seed-issue-lists)
      # The issue list's corpus (issuelistseed.Production, or the profile
      # LOADTEST_ISSUE_LIST_PROFILE names: tenfold for the issue list's Job's v2-explain) by SQL on
      # the database Dispatch serves, which its boot migrated, before the stack's own seed; it keeps
      # the corpus in $ROOT/issue-list-corpus.json, which the issue list's route mix reads.
      note "writing the issue list's corpus; log $LOGS/seed-issue-lists.log"
      loadgen seed-issue-lists ${LOADTEST_ISSUE_LIST_PROFILE:+-profile "$LOADTEST_ISSUE_LIST_PROFILE"} 2>&1 | tee "$LOGS/seed-issue-lists.log" >&2
      ;;
    seed-tokens)
      # The people's agent tokens through Dispatch's own route, so each token is a row of the
      # template.
      note "minting the people's agent tokens; log $LOGS/seed-tokens.log"
      loadgen seed-tokens 2>&1 | tee "$LOGS/seed-tokens.log" >&2
      ;;
    seed-finish)
      # loadgen seed-finish (seedfinish.go), while Dispatch still runs: it waits until the outbox
      # has published every seed event, then until Dispatch's block-index backfill owes nothing
      # (each wait at most 15 min), deletes the idempotency keys of the reference writes, runs
      # vacuum analyze and installs the commit-time trigger. It reaches Postgres directly, not
      # through the latency proxy.
      loadgen seed-finish -pg "$(seed_database_url)" ||
        die "loadgen seed-finish failed; see $LOGS/dispatch-seed.log"
      ;;
    stop-dispatch) stop_one dispatch ;;
    *) die "seed_step: no step '$1'" ;;
  esac
}

cmd_seed() {
  local force=false min_events="" corpus="" polls=false
  while [ $# -gt 0 ]; do
    case $1 in
      --force) force=true ;;
      --polls) polls=true ;;
      --min-events)
        [[ ${2:-} =~ ^[0-9]+$ ]] || die "--min-events takes a row count, not '${2:-}'"
        min_events=$2
        shift
        ;;
      --corpus)
        [[ " ${SEED_CORPORA[*]} " == *" ${2:-} "* ]] || die "--corpus takes one of ${SEED_CORPORA[*]}, not '${2:-}'"
        corpus=$2
        shift
        ;;
      *) die "seed takes only --force, --min-events N, --polls and --corpus ${SEED_CORPORA[*]}, not '$1'" ;;
    esac
    shift
  done
  need_stack
  running postgres || die "Postgres is not running; stack.sh start first"
  if db_exists dispatch_seed && [ -f "$SEED_META" ] && [ "$force" = false ]; then
    # A seed of another corpus than --corpus names is not the one asked for. A call that names no
    # corpus, as run-step.sh's own does, takes whichever seed the template holds.
    local made
    made=$(jq -r '.corpus // ""' "$SEED_META")
    if [ -n "$corpus" ] && [ "$made" != "$corpus" ]; then
      die "the seed dispatch_seed holds corpus '${made:-none}', not '$corpus' (seed.meta.json corpus); stack.sh seed --force --corpus $corpus reseeds"
    fi
    if [ "$polls" = true ]; then
      if [ ! -f "$ROOT/polls-seed.json" ] || [ "$(jq -r '.polls // false' "$SEED_META")" != true ]; then
        die "existing seed at $SEED_META was created without --polls; reseed with stack.sh seed --force --polls"
      fi
    fi
    local have
    have=$(sql dispatch_seed 'select count(*) from events')
    if [ -z "$min_events" ] || ((have >= min_events)); then
      note "already seeded: database dispatch_seed and $SEED_META exist, $have events (stack.sh seed --force reseeds)"
      return 0
    fi
    note "extending the seed's event log from $have to $min_events rows (comment.created clones)"
    local added
    added=$(extend_events dispatch_seed "$min_events")
    sql dispatch_seed 'vacuum analyze events' >/dev/null
    local tmp
    tmp=$(mktemp "$SEED_META.XXXXXX")
    jq --argjson counts "$(seed_counts dispatch_seed)" --argjson min "$min_events" --argjson added "$added" \
      '.counts = $counts | .event_extension = {min_events: $min, cloned_comment_events: ((.event_extension.cloned_comment_events // 0) + $added)}' \
      "$SEED_META" >"$tmp"
    mv -f -- "$tmp" "$SEED_META"
    note "seed extended by $added events; $(jq -c . "$SEED_META")"
    return 0
  fi
  # This drops the template, seed.meta.json, seed.json, the issue list's corpus file and
  # polls-seed.json below, and reaches seed-refs only after loadgen seed (historically 14 to 27
  # minutes on PG16). A loadgen older than the references (README.md, "Before and after across
  # commits") knows no seed-refs and would exit 2 there, with the old seed already gone, so it is
  # asked first, and so is each command of a corpus seed and seed-polls.
  loadgen seed-refs -h >/dev/null 2>&1 ||
    die "the loadgen at $BIN was built from a checkout that has no seed-refs; seed with a loadgen that has it, then run the older build on that seed"
  local command
  case $corpus in
    dispatch-seed)
      loadgen seed-lists -h >/dev/null 2>&1 ||
        die "the loadgen at $BIN was built from a checkout that has no seed-lists, which --corpus $corpus runs; set up with a checkout that has it"
      dispatch_seed_tree "$BIN/envoy-dispatch.json" >/dev/null
      ;;
    issue-lists)
      for command in seed-issue-lists seed-tokens; do
        loadgen "$command" -h >/dev/null 2>&1 ||
          die "the loadgen at $BIN was built from a checkout that has no $command, which --corpus $corpus runs; set up with a checkout that has it"
      done
      ;;
  esac
  if [ "$polls" = true ]; then
    loadgen seed-polls -h >/dev/null 2>&1 ||
      die "the loadgen at $BIN was built from a checkout that has no seed-polls; rebuild loadgen before running stack.sh seed --polls"
  fi
  local started=$SECONDS
  stop_one dispatch
  sql postgres 'drop database if exists dispatch' >/dev/null
  sql postgres 'drop database if exists dispatch_seed' >/dev/null
  rm -f -- "$SEED_META" "$ROOT/seed.json" "$ROOT/issue-list-corpus.json" "$ROOT/polls-seed.json"
  sql postgres 'create database dispatch' >/dev/null
  trap 'stop_one dispatch' EXIT
  seed_writes "$corpus" "$polls"
  trap - EXIT

  # seed-finish deleted the idempotency keys, ran vacuum analyze and installed the commit-time
  # trigger while Dispatch was up, so the clones below are the last rows the seed writes; they need
  # their own analyze.
  local extension=null
  if [ -n "$min_events" ]; then
    note "extending the event log to $min_events rows (comment.created clones)"
    extension=$(jq -n --argjson min "$min_events" --argjson added "$(extend_events dispatch "$min_events")" \
      '{min_events: $min, cloned_comment_events: $added}')
    sql dispatch 'vacuum analyze' >/dev/null
  fi

  # migrations is every version the seed has applied, and migration the highest of them. A build is
  # compared against the set (common.sh, seed_migration_check): a migration whose version is below
  # one the seed already holds leaves the highest version where it was.
  local migration migrations
  migration=$(sql dispatch 'select max(version) from schema_migrations')
  migrations=$(sql dispatch "select coalesce(json_agg(version order by version), '[]'::json) from schema_migrations")
  # The seed is made by the Dispatch in $BIN, which is the checkout's build only when setup ran
  # without LOADTEST_DISPATCH_COMMIT, so the record names both: build_commit is the Dispatch
  # checkout's, dispatch_commit and dispatch_build the binary's.
  [ -f "$BIN/envoy-dispatch.json" ] || die "no Dispatch build record at $BIN/envoy-dispatch.json; run stack.sh setup"
  jq -n --argjson migration "$migration" --argjson migrations "$migrations" --arg commit "$(build_commit)" \
    --argjson dirty "$(build_dirty)" --arg corpus "$corpus" \
    --argjson counts "$(seed_counts dispatch)" --arg at "$(date -u +%FT%TZ)" --arg pg "$("$PGBIN/postgres" --version)" \
    --argjson seconds "$((SECONDS - started))" --argjson extension "$extension" --argjson polls "$polls" \
    --slurpfile build "$BIN/envoy-dispatch.json" \
    '$build[0] as $b |
     ({migration: $migration, migrations: $migrations, build_commit: $commit, build_dirty: $dirty,
       dispatch_commit: $b.dispatch_commit, dispatch_binary_sha256: $b.dispatch_binary_sha256,
       dispatch_build: $b, corpus: (if $corpus == "" then null else $corpus end), created_at: $at,
       seed_seconds: $seconds, postgres_version: $pg, counts: $counts, event_extension: $extension} +
      (if $polls then {polls: true} else {} end))' >"$SEED_META"
  sql postgres 'alter database dispatch rename to dispatch_seed' >/dev/null
  note "seed done in $((SECONDS - started)) s: template database dispatch_seed; $(jq -c 'del(.dispatch_build)' "$SEED_META")"
}

cmd_reset() {
  if [ "${1:-}" = --replay ]; then
    cmd_reset_replay "${@:2}"
    return
  fi
  local log=${1:-$LOGS/dispatch.log}
  need_stack
  running postgres || die "Postgres is not running; stack.sh start first"
  db_exists dispatch_seed || die "no template database dispatch_seed; stack.sh seed first"
  stop_one dispatch
  stop_one listener
  sql postgres 'drop database if exists dispatch' >/dev/null
  sql postgres 'create database dispatch template dispatch_seed' >/dev/null
  stop_one nats
  start_nats
  start_listener
  start_dispatch "$log"
}

# cmd_restart_dispatch stops the running Dispatch by its pid and starts it again the way the last
# reset (or seed) started it: the binary, the database, the Postgres path, the listener path and
# the log that stack.json recorded, the log appended. The listener's latency proxy, when there is
# one, keeps running.
cmd_restart_dispatch() {
  need_stack
  local old log direct rtt binary db healthz started=$SECONDS
  old=$(pid_of dispatch) || die "Dispatch is not running; stack.sh reset starts it"
  log=$(jq -r '.dispatch_log // empty' "$STACK")
  [ -n "$log" ] || die "$STACK records no dispatch_log; stack.sh reset starts Dispatch with one"
  direct=$(jq -r '.pg_direct // false' "$STACK")
  rtt=$(jq -r '.envoy_rtt // ""' "$STACK")
  binary=$(jq -r --arg d "$BIN/envoy-dispatch" '.dispatch_binary // $d' "$STACK")
  db=$(jq -r '.dispatch_db // "dispatch"' "$STACK")
  healthz=$(jq -r '.dispatch_healthz_seconds // 120' "$STACK")
  stop_one dispatch
  printf '\nstack.sh: restart-dispatch: pid %s stopped at %s; starting again\n\n' "$old" "$(date -u +%FT%T.%3NZ)" >>"$log"
  launch_dispatch "$log" "$direct" "$rtt" "$binary" "$db" "$healthz" --append
  note "restart-dispatch: pid $old -> $(pid_of dispatch) in $((SECONDS - started)) s"
}

# cmd_start_dispatch [LOG] starts Dispatch, which must not be running, as cmd_reset starts it after
# its clone (start_dispatch: the stack's build, the Postgres path LOADTEST_PG_DIRECT names, the
# listener path LOADTEST_ENVOY_RTT names, and the same migrate step on a build that has one and the
# same /readyz and /healthz waits), on the database stack.json records as the one Dispatch last ran
# on (dispatch_db) as that database stands: no clone, and NATS and the listener, with the sessions
# they hold, keep running. Its log is LOG, $LOGS/dispatch.log by default, as reset's.
cmd_start_dispatch() {
  [ $# -le 1 ] || die "start-dispatch takes at most one argument, its LOG; got $#"
  local log=${1:-$LOGS/dispatch.log} db
  need_stack
  running dispatch && die "Dispatch is already running (pid $(pid_of dispatch)); stack.sh restart-dispatch starts it again"
  running postgres || die "Postgres is not running; stack.sh start first"
  db=$(jq -r '.dispatch_db // "dispatch"' "$STACK")
  db_exists "$db" || die "no database $db, which $STACK records Dispatch last ran on; stack.sh reset makes one"
  start_dispatch "$log" "$BIN/envoy-dispatch" "$db"
}

cmd_stop() {
  [ -f "$STACK" ] || return 0
  local names=("$@") p
  [ ${#names[@]} -gt 0 ] || names=("${PROCESSES[@]}")
  for p in "${names[@]}"; do
    [ -n "$(binary_of "$p")" ] || die "unknown process '$p'; one of: ${PROCESSES[*]}"
    stop_one "$p"
  done
}

# cmd_status prints the stack's ports, which follow LOADTEST_ROOT, and the file that records them,
# so two roots' stacks are told apart by their ports.
cmd_status() {
  need_stack
  printf 'stack %s, root %s\nports     %s (%s)\n' "$(stack_name)" "$ROOT" "$(jq -c .ports "$STACK")" "$STACK"
  local p k pid state
  for p in "${START_ORDER[@]}"; do
    if pid=$(pid_of "$p"); then state="running pid $pid"; else state=stopped; fi
    local ports=()
    for k in $(ports_of "$p"); do
      if port_open "$(port "$k")"; then ports+=("$k $(port "$k") open"); else ports+=("$k $(port "$k") closed"); fi
    done
    printf '%-12s %-20s %s\n' "$p" "$state" "$(
      IFS=,
      echo "${ports[*]}"
    )"
  done
  if [ -f "$SEED_META" ]; then
    printf 'seed         %s\n' "$(jq -c '{migration, build_commit, corpus, counts, event_extension}' "$SEED_META")"
  else
    printf 'seed         none\n'
  fi
}

# stack.test.sh sources this file for its functions.
if [[ ${BASH_SOURCE[0]} != "$0" ]]; then
  return
fi

case ${1:-} in
  setup | start | seed | reset | restart-dispatch | start-dispatch | stop | replay-seed-patch-check | replay-seed | replay-get | replay-prepare) lock_root "$ROOT" ;;
esac
# Refuse a different installation, data major or cluster locale before a build or a database change.
# stop/status remain available without PostgreSQL installed and on legacy roots.
case ${1:-} in
  setup | start | seed | reset | restart-dispatch | start-dispatch | replay-seed | replay-get | replay-prepare)
    check_pg_data "$PGBIN"
    check_pg_locale
    ;;
esac
case ${1:-} in
  stop | status | build-info | '') ;;
  *) check_cpu_lists ;;
esac
# A command that starts stack processes is refused on another server list than the running
# processes' before it stops any of them (a reset stops NATS, the listener and Dispatch first), and
# one that starts Dispatch on a LOADTEST_GOMAXPROCS that is not that list's CPU count (gomaxprocs).
case ${1:-} in
  start | seed | reset | restart-dispatch | start-dispatch | replay-seed | replay-get | replay-prepare)
    [ ! -f "$STACK" ] || server_cpus_check "stack.sh $1"
    ;;
esac
case ${1:-} in
  seed | reset | restart-dispatch | start-dispatch | replay-seed | replay-prepare) gomaxprocs >/dev/null ;;
esac
case ${1:-} in
  setup) cmd_setup ;;
  start) cmd_start ;;
  seed) cmd_seed "${@:2}" ;;
  reset) cmd_reset "${@:2}" ;;
  restart-dispatch) cmd_restart_dispatch ;;
  start-dispatch) cmd_start_dispatch "${@:2}" ;;
  stop) cmd_stop "${@:2}" ;;
  replay-seed-patch-check) cmd_replay_seed_patch_check "${@:2}" ;;
  replay-seed) cmd_replay_seed "${@:2}" ;;
  replay-manifest) cmd_replay_manifest "${@:2}" ;;
  replay-get) cmd_replay_get "${@:2}" ;;
  replay-prepare) cmd_replay_prepare "${@:2}" ;;
  status) cmd_status ;;
  build-info) cmd_build_info ;;
  loadgen) loadgen "${@:2}" ;;
  *) usage ;;
esac
