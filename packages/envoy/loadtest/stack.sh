#!/usr/bin/env bash
# stack.sh: the load test's local stack (README.md): owned native PostgreSQL 18 with vector,
# btree_gin and pg_textsearch 1.5.1, the 1 ms latency proxy toward it, NATS with JetStream behind a
# login (natsd and calloutd), the Envoy listener, the role service and Dispatch, all state kept under
# LOADTEST_ROOT.
#
#   stack.sh -h | --help    print this help; it reads and writes nothing of LOADTEST_ROOT.
#   stack.sh setup          build envoy-dispatch, envoy-listener, envoy-role-service, calloutd,
#                           fixturebuckets, loadgen and dispatch-seed-harness (cmd/dispatch-seed,
#                           which seed --asks-census runs) into $LOADTEST_ROOT/bin, build natsd (the
#                           nats-server that packages/envoy/go.mod pins, which writes the
#                           configuration of its own login), select an installed PostgreSQL 18, initdb,
#                           write stack.json. Idempotent: a rerun rebuilds incrementally.
#                           Writes bin/envoy-dispatch.json, the build's record (below). envoy-dispatch
#                           alone comes from LOADTEST_DISPATCH_SRC's checkout, or, with
#                           LOADTEST_DISPATCH_COMMIT=<rev>, from that commit of LOADTEST_SRC (a rev
#                           that names no commit is refused before any build; the commit wins over
#                           the checkout).
#   stack.sh start          start Postgres, the proxy, NATS, calloutd, the listener and the role
#                           service (one already running is kept); refuses a port another process
#                           holds, naming it when this PID namespace can see it. Postgres starts with
#                           pg_textsearch preloaded, its
#                           segment compression off, max_locks_per_transaction = 64, and
#                           log_parameter_max_length = 0 in postgresql.conf, so that a logged
#                           statement carries no parameter values; one already running with another
#                           setting is refused.
#   stack.sh seed [--force] [--min-events N] [--polls] [--corpus dispatch-seed|issue-lists|issue-list-scale]
#                 [--asks-census FILE]
#                           seed through Dispatch, then its production-shaped references (historically
#                           37 to 50 min on 2 vCPU with PG16), optionally the poll fixtures (--polls), drain the
#                           outbox, vacuum, install the commit-time trigger, write seed.meta.json (its
#                           corpus field holds --corpus's value, null without one) and keep the result
#                           as the template database dispatch_seed. --force drops an existing seed first.
#                           The issue list's two corpora are written with max_locks_per_transaction =
#                           256, since a trigger holds one advisory lock for each issue until the
#                           transaction ends and each corpus is one transaction. Their seed_seconds is
#                           taken at 256. Postgres starts again at the default, 64, before
#                           dispatch_seed exists, so no step is timed at 256. Every other seed runs at 64.
#                           --min-events N clones comment.created events until the event log holds N
#                           rows; on an existing seed with fewer, it extends that seed in place.
#                           --polls runs loadgen seed-polls after seed-refs and links the recorded
#                           reply chains' comments.reply_to in one SQL statement before seed-finish.
#                           --corpus dispatch-seed first fills the database with cmd/dispatch-seed
#                           --scale 1 --no-migrate, from the tree the Dispatch build was made from,
#                           once that build has migrated it, and runs loadgen seed-lists after
#                           seed-refs, then starts Dispatch once more (LOADTEST_CORPUS_BOOT_SECONDS
#                           bounds the wait, and LOADTEST_CORPUS_DUMP_OUT and _IN keep the filled
#                           database and use it again, below);
#                           --corpus issue-lists first writes the issue list's corpus
#                           (loadgen seed-issue-lists) on the database that build migrated,
#                           and runs loadgen seed-tokens after seed-refs;
#                           --corpus issue-list-scale writes the issue list's corpus alone, at
#                           LOADTEST_ISSUE_LIST_ISSUES issues, for the continuation cost run
#                           (job/continuation-run.sh): on the database that build migrated (its migrate
#                           step, or an older build's own boot), loadgen seed-issue-lists --issues,
#                           seed-tokens and seed-finish, with no seed and no seed-refs (common.sh
#                           seed_writes), so person-0 reads exactly that many issues in GET
#                           /api/v2/issues. Before it drops anything it refuses a
#                           LOADTEST_ISSUE_LIST_ISSUES that is unset, no positive whole number or too
#                           large (loadgen seed-issue-lists --help), and a loadgen whose
#                           seed-issue-lists takes no -plan-only, which it asks. It refuses --min-events,
#                           --polls and --asks-census, whose rows this corpus does not hold, and
#                           LOADTEST_ISSUE_LIST_PROFILE, which names a size of --corpus issue-lists, over
#                           a kept seed of this corpus too;
#                           a seed of another corpus, or of another LOADTEST_ISSUE_LIST_ISSUES, is
#                           refused unless --force.
#                           --asks-census FILE adds the ask and references read populations.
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
#                           (same database, listener path and environment, its log appended),
#                           with the same migration and readiness checks; record the new pid.
#   stack.sh start-dispatch [LOG]
#                           start Dispatch, which is not running (a step's end stops it), as reset starts
#                           it after its clone, on the database stack.json records it last ran on
#                           (dispatch_db) as that database stands: no clone, and NATS and the listener
#                           keep running; its log to LOG, with reset's migration and readiness checks.
#                           Refused, as reset is, where that database lacks a retired-fill creator
#                           this build holds.
#   stack.sh cold-restart   stop Dispatch and Postgres, evict Postgres's data files from the page
#                           cache (GNU dd's iflag=nocache; a failed eviction is refused), and restart
#                           both without resetting NATS or the listener.
#   stack.sh pg-statements create|reset|table
#                           create the pg_stat_statements extension in dispatch, reset its counters,
#                           or print its dispatch database rows as CSV. Start Postgres with
#                           LOADTEST_PG_STAT_STATEMENTS=1 before using these commands.
#   stack.sh stop [NAME...] stop dispatch, envoy_proxy, role_service, listener, calloutd, nats, proxy
#                           and postgres (or the named ones).
#   stack.sh status         the stack's ports and the stack.json that records them; each process: pid,
#                           alive, port.
#   stack.sh build-info     print the Dispatch checkout's commit and whether its tree has uncommitted
#                           changes ("<commit> <true|false>"; run-step.sh records them in meta.json).
#   stack.sh loadgen ARGS   become $LOADTEST_ROOT/bin/loadgen under the stack's environment, from the
#                           root (run-step.sh, run-series.sh and job/continuation-run.sh call loadgen
#                           this way): the script execs it, so a signal to this process reaches loadgen
#                           itself.
#   stack.sh replay-seed-patch-check BUNDLE_DIR
#                           build Dispatch at the replay seed's commit with replay-seed-len16.patch
#                           into bin/dispatch-seed and run the patch's tests there (TestLen16Seed),
#                           with every *.md under BUNDLE_DIR as the corpus; exits with their status.
#   stack.sh replay-seed --bundle DIR [--keys-file FILE] [--stock] [--resume] [--out DIR] [-- ARGS]
#                           the LINUX replay's seed of the bundle in DIR (loadgen replay-fetch's): build
#                           Dispatch at 35efd326 (production's commit on 2026-10-26, migration 0114) with
#                           replay-seed-len16.patch (--stock: without) into bin/dispatch-seed[-stock]; on
#                           database dispatch_replay_build (dropped and recreated, or kept with --resume,
#                           which goes on from a killed seed) start it while Postgres, the proxy, NATS
#                           and the listener run, run `loadgen replay-seed -bundle DIR -db
#                           dispatch_replay_build [-keys-file FILE] ARGS` (--keys-file: seed only the
#                           issues FILE lists, the others as placeholders; ARGS after -- go to loadgen
#                           replay-seed as given), wait for Dispatch to owe no work and go idle, stop
#                           it, vacuum, pg_dump the database (the smallest of gzip:9 and the zstd
#                           levels this pg_dump accepts), split it into 24 MiB parts
#                           linux-replay-seed-0114.dump.partNN under the directory --out names (default
#                           $LOADTEST_ROOT/replay-seed) and write seed.meta.json there.
#   stack.sh replay-manifest --bundle-pack FILE --bundle DIR [--seed-dir DIR] [--part-version N] > MANIFEST
#                           a replay manifest (schema 1, replay-2026-10-26.json) from replay-pack's
#                           JSON (--bundle-pack), the bundle's bundle.meta.json (--bundle) and
#                           replay-seed's seed.meta.json (--seed-dir, its --out; without it, "seed":
#                           null); every part's version is N (--part-version, default 1). No lock, no
#                           stack.
#   stack.sh replay-get [--manifest FILE] [--from-dir DIR]
#                           the parts the manifest FILE names (default replay-2026-10-26.json) under
#                           $LOADTEST_ROOT/replay/parts, each kept when its sha256 matches, else
#                           copied from DIR (--from-dir) or downloaded from DISPATCH_URL with
#                           DISPATCH_TOKEN_FILE's token, and refused on a sha256 mismatch; the bundle
#                           unpacked into replay/bundle and verified file by file; the seed dump
#                           restored once into the template dispatch_replay_seed
#                           (replay/seed-restored.json). The manifest names no issue:
#                           LOADTEST_REPLAY_ISSUE names the issue the parts are file artifacts of and is
#                           required, even with --from-dir. Needs Postgres running when the manifest
#                           names a seed.
#   stack.sh replay-prepare this build's replay template dispatch_replay_<key> (key: the first 16 hex
#                           of bin/envoy-dispatch.json's dispatch_binary_sha256): from
#                           dispatch_replay_seed, migrated by this build's Dispatch, its block-index
#                           backfill done, quiet, vacuumed (replay/prepared/<key>.json). Reused once
#                           made; the 3 most recently used are kept. Before the migrate it repairs two
#                           things of an older seed in the template: a project whose creation names no
#                           person gets person-seed as its creator, since a build at or after migration
#                           20261111210103 refuses a project with no default assignee; and an id map and
#                           anchors in the schema loadtest take the names loadgen reads,
#                           public.loadtest_replay_ids and public.loadtest_replay_anchors.
#                           The waits leave out the four documents of common.sh's
#                           REPLAY_UNINDEXABLE_ARTIFACTS, for that one seed dump alone: each has a stored
#                           state whose rendering fails readback under block schema 15, so Dispatch owes
#                           it for good, and tries it again during the steps too. The record names them
#                           as block_index_excluded (null for every other seed).
#
# A Dispatch built from another commit (build_dispatch_at) is built in a `git archive` export of that
# commit's packages/envoy and any root go.mod/go.sum under
# $LOADTEST_ROOT/dispatch-src/<commit>[-<patch sha256, 12 hex>], with GOWORK=off GOTOOLCHAIN=local.
# A tree without cmd/dispatch/pprof.go gets zz_loadtest_pprof.go.txt as cmd/dispatch/zz_loadtest_pprof.go,
# which serves pprof on LOADTEST_DISPATCH_PPROF_PORT. Every
# Dispatch binary has a <binary>.json beside it: dispatch_commit, dispatch_tree, dispatch_src (the
# packages/envoy tree it was built from), build_dirty, patch, patch_sha256, dispatch_pprof_overlay,
# dispatch_binary_sha256, go_version, newest_migration, migrations (every version in that tree,
# or that a baseline of it covers), migrate_step, and listener_http: whether that tree reads
# ENVOY_URL, so that its Dispatch gets the listener's HTTP address and shared token too.
# No seed is made or reused while bin/envoy-dispatch.json holds a dispatch_binary_sha256 other than
# bin/envoy-dispatch's; stack.sh setup writes both again.
#
# Environment: LOADTEST_ROOT (default ${TMPDIR:-/tmp}/dispatch-loadtest); LOADTEST_SRC (default: the
# checkout holding this script); LOADTEST_DISPATCH_SRC (default LOADTEST_SRC: the checkout
# envoy-dispatch is built from); the ports, which follow LOADTEST_ROOT (common.sh: the root's block
# k of the path's sha256 modulo 200 gives postgres B+10k, proxy B+1+10k, nats B+2+10k,
# nats_monitor B+3+10k, listener B+4+10k, dispatch B+5+10k, pprof B+6+10k, role_service B+7+10k,
# proxy_stats B+8+10k, envoy_proxy B+9+10k, where B is 10000 unless the ephemeral range,
# ip_local_port_range, starts below 12000, and then the 2000 ports just below it, so no stack port
# is inside that range; setup refuses when no 2000 ports fit below it above 1023), so two roots on
# one machine hold the same 10 ports about 1 pair in 200 and otherwise none, and a collision is
# refused by start, not shared; setup moves a port stack.json recorded inside the machine's
# ephemeral range to the root's default and refuses one a LOADTEST_*_PORT sets inside it
# (common.sh: check_ephemeral_ports), which an outbound connection would take from the stack, and
# start refuses a port inside it (check_port); LOADTEST_PG_PORT,
# LOADTEST_PROXY_PORT, LOADTEST_PROXY_STATS_PORT (the proxy's wire counts), LOADTEST_NATS_PORT,
# LOADTEST_NATS_MONITOR_PORT, LOADTEST_LISTENER_PORT, LOADTEST_DISPATCH_PORT, LOADTEST_PPROF_PORT
# and LOADTEST_ENVOY_PROXY_PORT each override their own port, read by setup
# into stack.json (`stack.sh status` prints them); LOADTEST_METRICS_PORT and DISPATCH_METRICS_ADDR
# set nothing and draw a warning
# (warn_retired_metrics_variables); a stack.json that records ports.metrics keeps that key, unused,
# and draws a warning (warn_retired_metrics_port); LOADTEST_PROXY_RTT (1ms);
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
# LOADTEST_DISPATCH_HEALTHZ_SECONDS, how long a start of Dispatch (start, seed, reset) waits for its
# /healthz (default 120): a database whose rows were written by SQL rather than by Dispatch holds
# rows written before this release, which Dispatch's boot states before it listens, so at the
# continuation cost run's 178,440 issues the boot takes longer than 120 s;
# LOADTEST_ENVOY_RTT=<duration> starts Dispatch with a latency proxy (envoy_proxy) between it and
# NATS, so each question to the listener or the role service and each event crosses it;
# LOADTEST_DISPATCH_COMMIT (setup, above); LOADTEST_GOMAXPROCS, Dispatch's GOMAXPROCS (default: the
# number of CPUs in LOADTEST_SERVER_CPUS when it is set, else nproc; common.sh gomaxprocs);
# LOADTEST_REPLAY_ISSUE, the issue the replay's parts are file artifacts of (replay-get, above);
# LOADTEST_CORPUS_BOOT_SECONDS, how long seed --corpus dispatch-seed waits for /healthz at each of
# its two long starts of Dispatch, on the filled database and after the list seed (1 to 86400,
# default 10800); the seed says how long each took, and any wait of the stack says each half hour
# how far it is. A build's migrate step runs before the first wait and has no limit;
# LOADTEST_CORPUS_DUMP_OUT=PATH, where that seed keeps the filled database (pg_dump -Fd), first as
# cmd/dispatch-seed left it and, once the first long start answers, as that start left it in its
# place, with PATH.json beside it (dispatch_commit, migration, after_first_boot). PATH and
# PATH.booted, each also with .json, must not exist, their directory must be writable, and a root
# that holds a seed needs --force;
# LOADTEST_CORPUS_DUMP_IN=PATH, such a dump (PATH/toc.dat) with its PATH.json, which that seed restores
# in place of the fill (logs/corpus-restore.log), migrates to the build's schema and records in
# seed.meta.json as corpus_dump_in. Before it drops the old seed, seed refuses the two dump variables
# together, without --corpus dispatch-seed, or with a PATH that ends in "/". A root that already holds a matching
# seed keeps it and restores nothing, unless --force is given;
# LOADTEST_SERVER_CPUS and LOADTEST_GENERATOR_CPUS, two CPU lists (common.sh, CPU pinning), empty
# by default: every stack process starts under `taskset -c LOADTEST_SERVER_CPUS` (spawn), which
# refuses a list other than the one the processes still running started on, and every loadgen
# runs under `taskset -c LOADTEST_GENERATOR_CPUS`; every command but help, stop, status and build-info
# refuses a list taskset refuses, two lists that overlap and a generator list too wide for the
# pod's CPU quota, and settles an `auto` generator list, and under a CPU quota also an unset one,
# beside the server list (common.sh check_cpu_lists, generator_cpus), and every command that starts
# Dispatch refuses a LOADTEST_GOMAXPROCS other than the server list's CPU count, before it stops
# anything.
#
# Every stack process starts under `env -i` with an explicit environment, so this shell's
# DISPATCH_URL, ENVOY_URL, ENVOY_NATS_URL, AWS_*, HOME and XDG_* never reach it, and every process is
# stopped by the pid in its pidfile ($LOADTEST_ROOT/run/<name>.pid), never by name. replay-get alone
# reads DISPATCH_URL and DISPATCH_TOKEN_FILE, in this shell, for its downloads.
#
# setup, start, seed, reset, restart-dispatch, start-dispatch, cold-restart, pg-statements, stop,
# replay-seed-patch-check, replay-seed, replay-get and replay-prepare take the root's run lock
# (common.sh) for their run, and are refused while another run holds it; run-step.sh's and
# run-series.sh's own calls pass, and so does loadgen's restart-dispatch inside a step (loadgen
# inherits the run's lock descriptor and gets its token). status, build-info, loadgen and
# replay-manifest take no lock.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=packages/envoy/loadtest/common.sh
# shellcheck disable=SC1091
source "$here/common.sh"
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  case ${1:-} in
    -h | --help) help_text ;;
  esac
fi
resolve_paths
ENVOY_SRC=$SRC/packages/envoy
BIN=$ROOT/bin
RUN=$ROOT/run
LOGS=$ROOT/logs
PGDIR=$ROOT/pg
PGDATA=$PGDIR/data
STACK=$ROOT/stack.json
PGBIN=$(pg_bindir)
POSTGRES_BINARY=$(
  bin=$PGBIN
  if [ -f "$STACK" ]; then
    bin=$(recorded_pg_bindir) || exit 1
    bin=${bin:-$PGDIR/venv/lib/python3.12/site-packages/pgserver/pginstall/bin}
  fi
  readlink -f -- "$bin/postgres" 2>/dev/null || printf '%s/postgres\n' "$bin"
)
SEED_META=$ROOT/seed.meta.json
NATS_SEED=$ROOT/nats-login/static.seed
STACK_HOME=$ROOT/home
PPROF_OVERLAY=$here/zz_loadtest_pprof.go.txt
DISPATCH_BINARIES=("$BIN/envoy-dispatch" "$BIN/dispatch-seed" "$BIN/dispatch-seed-stock")
PROCESSES=(dispatch envoy_proxy role_service listener calloutd nats proxy postgres)
START_ORDER=(postgres proxy nats calloutd listener role_service envoy_proxy dispatch)

# shellcheck source=packages/envoy/loadtest/replay.sh
# shellcheck disable=SC1091
source "$here/replay.sh"
# shellcheck source=scripts/e2e/lib/nats-login.sh
source "$here/../../../scripts/e2e/lib/nats-login.sh"

base_env=(
  "PATH=/usr/local/bin:/usr/bin:/bin"
  "HOME=$STACK_HOME"
  "XDG_CONFIG_HOME=$STACK_HOME/.config"
  "XDG_DATA_HOME=$STACK_HOME/.local/share"
  "XDG_CACHE_HOME=$STACK_HOME/.cache"
  "XDG_STATE_HOME=$STACK_HOME/.local/state"
  "TMPDIR=$ROOT/tmp"
)

recorded_pg_locale() {
  if [ -f "$STACK" ]; then
    jq -r '.pg_locale // "C"' "$STACK" || die "cannot read $STACK"
  else
    printf 'C\n'
  fi
}

PG_LOCALE=${LOADTEST_PG_LOCALE:-$(recorded_pg_locale)}
PG_LOCPATH=$ROOT/locale
pg_env=("${base_env[@]}")
case $PG_LOCALE in C | POSIX) ;; *) pg_env+=("LOCPATH=$PG_LOCPATH") ;; esac

check_pg_locale() {
  local recorded
  [ -f "$PGDATA/PG_VERSION" ] && [ -n "${LOADTEST_PG_LOCALE:-}" ] || return 0
  recorded=$(recorded_pg_locale)
  [ "$LOADTEST_PG_LOCALE" = "$recorded" ] ||
    die "$PGDATA was initialized under $recorded, and LOADTEST_PG_LOCALE=$LOADTEST_PG_LOCALE asks for another locale. Unset LOADTEST_PG_LOCALE to use $recorded, or use a fresh LOADTEST_ROOT."
}

compile_pg_locale() {
  case $PG_LOCALE in C | POSIX) return 0 ;; esac
  [[ $PG_LOCALE =~ ^([A-Za-z]+_[A-Za-z]+)\.(UTF-8|utf8)$ ]] ||
    die "LOADTEST_PG_LOCALE=$PG_LOCALE is neither C, POSIX nor a <language>_<territory>.UTF-8 locale, and the cluster's encoding is UTF8"
  mkdir -p -- "$PG_LOCPATH" "$LOGS"
  localedef -i "${BASH_REMATCH[1]}" -f UTF-8 "$PG_LOCPATH/$PG_LOCALE" >"$LOGS/localedef.out" 2>&1 ||
    die "localedef could not compile $PG_LOCALE into $PG_LOCPATH: $(tail -n 3 -- "$LOGS/localedef.out" | tr '\n' ' ')"
}

check_cluster_locale() {
  local found
  found=$(sql postgres "select datlocprovider::text || ' ' || datcollate || ' ' || datctype from pg_database where datname = 'template1'") ||
    die "the stack's Postgres names no locale of template1"
  [ "$found" = "c $PG_LOCALE $PG_LOCALE" ] ||
    die "the stack's Postgres has template1 in '$found' (provider, collation, ctype), not libc $PG_LOCALE, which $STACK records"
}

loadgen_env() {
  local gobin
  gobin=$(command -v go || true)
  local path="$BIN:/usr/local/bin:/usr/bin:/bin"
  [ -n "$gobin" ] && path="$(dirname -- "$gobin"):$path"
  printf '%s\n' "${base_env[@]:1}" "PATH=$path" "LOADTEST_ROOT=$ROOT" "LOADTEST_STACK_SH=$here/stack.sh"
  [ ! -s "$NATS_SEED" ] || printf '%s\n' "NATS_NKEY_SEED_FILE=$NATS_SEED"
  [ -z "${LOADTEST_LOCK_TOKEN:-}" ] || printf '%s\n' "LOADTEST_LOCK_TOKEN=$LOADTEST_LOCK_TOKEN"
  [ -z "${LOADTEST_NO_RESUME:-}" ] || printf '%s\n' "LOADTEST_NO_RESUME=$LOADTEST_NO_RESUME"
  [ -z "${LOADTEST_LISTENER_CENSUS:-}" ] || printf '%s\n' "LOADTEST_LISTENER_CENSUS=$LOADTEST_LISTENER_CENSUS"
  [ -z "${LOADTEST_GOMAXPROCS:-}" ] || printf '%s\n' "LOADTEST_GOMAXPROCS=$LOADTEST_GOMAXPROCS"
  [ -z "${LOADTEST_SERVER_CPUS:-}" ] ||
    printf '%s\n' "LOADTEST_SERVER_CPUS=$LOADTEST_SERVER_CPUS" "LOADTEST_SERVER_CPU_COUNT=$(server_cpu_count)"
  [ -z "${LOADTEST_GENERATOR_CPUS:-}" ] || printf '%s\n' "LOADTEST_GENERATOR_CPUS=$LOADTEST_GENERATOR_CPUS"
}

exec_loadgen() {
  local envs pin
  mapfile -t envs < <(loadgen_env)
  mapfile -t pin < <(pin_words "${LOADTEST_GENERATOR_CPUS:-}")
  cd -- "$ROOT"
  exec env -i "${envs[@]}" "${pin[@]}" "$BIN/loadgen" "$@"
}

loadgen() { (exec_loadgen "$@"); }

psql_db() {
  local db=$1 psql
  shift
  psql=$(pg_tool "$PGBIN" psql) || return 1
  env -i "${base_env[@]}" PGOPTIONS='--client-min-messages=warning -c statement_timeout=0' "$psql" -X -q -v ON_ERROR_STOP=1 \
    -h 127.0.0.1 -p "$(port postgres)" -U postgres -d "$db" "$@"
}

sql() { psql_db "$1" -At -c "$2"; }

install_commit_trigger() {
  local text
  text=$(loadgen trigger-sql) || die "loadgen trigger-sql failed, so commit-trigger.sql cannot go on $1"
  [ -n "$text" ] || die "loadgen trigger-sql printed nothing, so commit-trigger.sql cannot go on $1"
  sql "$1" "$text" >/dev/null || die "could not install commit-trigger.sql on $1"
}

need_stack() { [ -f "$STACK" ] || die "$STACK does not exist; run stack.sh setup first"; }

port() {
  need_stack
  jq -er --arg n "$1" '.ports[$n]' "$STACK"
}

recorded_ports() {
  need_stack
  jq -r '(.ports // {}) | del(.metrics) | to_entries[] | "\(.key) \(.value)"' "$STACK"
}

stack_name() { jq -er .name "$STACK"; }

json_set() {
  local file=$1 filter=$2
  shift 2
  local tmp
  tmp=$(mktemp "$file.XXXXXX") || return
  if ! { jq "$@" "$filter" "$file" >"$tmp" && mv -f -- "$tmp" "$file"; }; then
    rm -f -- "$tmp"
    return 1
  fi
}

stack_set() {
  json_set "$STACK" "$@" && chmod 600 "$STACK"
}

# shellcheck disable=SC2016 # jq expands the filter's variables.
set_pid() { stack_set '.pids[$n] = $p' --arg n "$1" --argjson p "$2"; }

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
          pids: {postgres: 0, proxy: 0, nats: 0, calloutd: 0, listener: 0, role_service: 0, envoy_proxy: 0, dispatch: 0}, pg_direct: false}' >"$STACK"
    )
    note "wrote $STACK (stack $(stack_name), ports $(jq -c .ports "$STACK"))"
    return
  fi
  local -A recorded=()
  while read -r k p; do recorded[$k]=$p; done < <(jq -r '(.ports // {}) | to_entries[] | "\(.key) \(.value)"' "$STACK")
  [ -z "${recorded[metrics]+set}" ] || warn_retired_metrics_port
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
  if [ "$(jq -c '.ports | del(.metrics)' "$STACK")" != "$(jq -c . <<<"$ports")" ]; then
    local moved
    moved=$(jq -r --argjson ports "$ports" '.ports | del(.metrics) | to_entries | map(select($ports[.key] != .value) | .key) | join(", ")' "$STACK")
    if [ -n "$moved" ]; then
      for k in "${PROCESSES[@]}"; do
        running "$k" && die "the port variables in the environment, or the ephemeral range, move ports of $STACK ($moved) while $k is running; stack.sh stop first"
      done
    fi
    # shellcheck disable=SC2016 # jq expands the filter's variable.
    stack_set '.ports = $ports + ((.ports // {}) | if has("metrics") then {metrics} else {} end)' --argjson ports "$ports"
    note "ports in $STACK updated from the environment and the ephemeral range ($(ephemeral_range)): $(jq -c . <<<"$ports")"
  fi
  # shellcheck disable=SC2016 # jq expands the filter's variable.
  stack_set '.root = $root' --arg root "$ROOT"
}

warn_retired_metrics_port() {
  note "WARNING: $STACK records ports.metrics. Read ports.dispatch instead. Dispatch serves /metrics on its API port. The old key remains unused (field=ports.metrics replacement=ports.dispatch would_refuse=true)"
}

warn_retired_metrics_variable() {
  if [ -n "${2:-}" ]; then
    note "WARNING: $2 holds a $1 line. $1 is retired. Remove that line from $2. Use ports.dispatch for /metrics (variable=$1 file=$2 replacement=ports.dispatch would_refuse=true)"
  else
    note "WARNING: $1 is retired. Unset it and use ports.dispatch for /metrics (variable=$1 replacement=ports.dispatch would_refuse=true)"
  fi
}

warn_retired_metrics_variables() {
  local var
  for var in LOADTEST_METRICS_PORT DISPATCH_METRICS_ADDR; do
    [ -n "${!var+set}" ] || continue
    warn_retired_metrics_variable "$var"
  done
}

pidfile() { printf '%s/%s.pid\n' "$RUN" "$1"; }

binary_of() {
  case $1 in
    postgres) printf '%s\n' "$POSTGRES_BINARY" ;;
    proxy | envoy_proxy) printf '%s\n' "$BIN/loadgen" ;;
    nats) printf '%s\n' "$BIN/natsd" ;;
    calloutd) printf '%s\n' "$BIN/calloutd" ;;
    role_service) printf '%s\n' "$BIN/envoy-role-service" ;;
    listener) printf '%s\n' "$BIN/envoy-listener" ;;
    dispatch) printf '%s\n' "${DISPATCH_BINARIES[@]}" ;;
  esac
}

pid_of() {
  local f pid exe
  f=$(pidfile "$1")
  [ -f "$f" ] || return 1
  pid=$(cat -- "$f")
  [[ $pid =~ ^[0-9]+$ ]] || return 1
  [ -d "/proc/$pid" ] || return 1
  exe=$(readlink "/proc/$pid/exe" 2>/dev/null) || return 1
  binary_of "$1" | grep -qxF -- "${exe% (deleted)}" || return 1
  if [ "$1" = postgres ]; then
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
  # shellcheck disable=SC2016
  setsid -f env -i "${spawn_env[@]}" /bin/sh -c 'echo "$$" >"$0.tmp" && mv -f -- "$0.tmp" "$0" && exec "$@"' \
    "$f" "${pin[@]}" "$@" >>"$log" 2>&1 </dev/null 9>&-
  local i
  for ((i = 0; i < 100; i++)); do
    running "$name" && return 0
    sleep 0.1
  done
  tail -n 40 -- "$log" >&2 || true
  die "$name did not start; see $log"
}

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

wait_for() {
  local what=$1 seconds=$2 name=$3 log=$4
  shift 4
  local began=$SECONDS deadline=$((SECONDS + seconds)) said=$SECONDS
  until "$@" >/dev/null 2>&1; do
    if ! running "$name"; then
      tail -n 40 -- "$log" >&2 || true
      die "$name exited before $what; log: $log"
    fi
    if ((SECONDS >= deadline)); then
      tail -n 40 -- "$log" >&2 || true
      die "timed out after ${seconds}s waiting for $what; log: $log"
    fi
    if ((SECONDS - said >= 1800)); then
      said=$SECONDS
      note "still waiting for $what after $(((SECONDS - began) / 60)) min of $((seconds / 60)); $log's newest line: $(tail -n 1 -- "$log" 2>/dev/null | cut -c1-300)"
      note "the longest-running statement on the seed's database: $(wait_statement)"
    fi
    sleep 0.5
  done
}

wait_statement() {
  sql postgres "select coalesce((select round(extract(epoch from now() - query_start)) || ' s: ' || left(regexp_replace(query, '\s+', ' ', 'g'), 300)
    from pg_stat_activity where datname = 'dispatch' and state = 'active' and pid <> pg_backend_pid()
    order by query_start limit 1), 'none')" 2>&1 | head -n 1
}

stop_one() {
  local name=$1 pid
  if ! pid=$(pid_of "$name"); then
    rm -f -- "$(pidfile "$name")"
    [ -f "$STACK" ] && set_pid "$name" 0
    return 0
  fi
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

port_holder() {
  bounded_list "$2" port_holder_walk "$1"
}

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
  listing=$(printf '%s\0' "${entries[@]}" | uniq -z | LC_ALL=C find -files0-from - -mindepth 1 -maxdepth 1 \( "${names[@]}" \) -print 2>"$err" || exit "$?") || status=$?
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

PORT_HOLDER_SECONDS=30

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
  die "port $p ($key, for $name) is already in use, and no process of this PID namespace holds it: another Legion role of this pod, or another PID namespace, may hold it, in the network namespace they share. This root is in port block $block of $PORT_BLOCKS (the block is the hash of $LOADTEST_ROOT modulo $PORT_BLOCKS), and a second root in block $block holds these same ${#PORT_KEYS[@]} ports. Stop that stack from the role that started it and rerun stack.sh start; or set the LOADTEST_*_PORT variables (${PORT_VAR[$key]} for this one) to ports no one holds and rerun stack.sh setup with them set, then stack.sh start (start reads the ports stack.json records, so a port variable takes effect only through setup); or move this stack to another LOADTEST_ROOT, which picks another block with probability $((PORT_BLOCKS - 1))/$PORT_BLOCKS, and run stack.sh setup and stack.sh start there"
}

ports_of() {
  case $1 in
    proxy) printf '%s\n' proxy proxy_stats ;;
    nats) printf '%s\n' nats nats_monitor ;;
    dispatch) printf '%s\n' dispatch pprof ;;
    calloutd) ;;
    *) printf '%s\n' "$1" ;;
  esac
}

postgres_locks_check() {
  local held
  held=$(sql postgres 'show max_locks_per_transaction') || return 1
  [[ $held == "$1" ]] ||
    die "the running Postgres runs with max_locks_per_transaction '$held', not $1. Run stack.sh stop, then stack.sh start."
}

need_postgres() {
  running postgres || die "Postgres is not running; stack.sh start first"
  postgres_locks_check 64
}

start_postgres() {
  local stats=${1:-${LOADTEST_PG_STAT_STATEMENTS:-0}} locks=${2:-64} preloads=pg_textsearch settings=()
  if running postgres; then
    local running_preloads compression parameters
    running_preloads=$(sql postgres 'show shared_preload_libraries') || return 1
    [[ $running_preloads =~ (^|,)[[:space:]]*(pg_textsearch|\"pg_textsearch\")[[:space:]]*(,|$) ]] ||
      die "the running Postgres does not preload pg_textsearch. Run stack.sh stop, then stack.sh start."
    compression=$(sql postgres 'show pg_textsearch.compress_segments') || return 1
    [[ $compression == off ]] ||
      die "the running Postgres runs with pg_textsearch.compress_segments '$compression', not off. Run stack.sh stop, then stack.sh start."
    if [ "$stats" = 1 ] && [[ ! $running_preloads =~ (^|,)[[:space:]]*(pg_stat_statements|\"pg_stat_statements\")[[:space:]]*(,|$) ]]; then
      die "Postgres is running without pg_stat_statements; stop the stack before starting it with LOADTEST_PG_STAT_STATEMENTS=1"
    fi
    parameters=$(sql postgres 'show log_parameter_max_length') || return 1
    [[ $parameters == 0 ]] ||
      die "the running Postgres runs with log_parameter_max_length '$parameters', not 0. Run stack.sh stop, then stack.sh start."
    postgres_locks_check "$locks"
    return
  fi
  if [ "$stats" = 1 ]; then
    preloads+=,pg_stat_statements
    settings=(-c pg_stat_statements.track=all)
  fi
  check_port postgres postgres
  grep -qx 'log_parameter_max_length = 0' "$PGDATA/postgresql.conf" ||
    printf 'log_parameter_max_length = 0\n' >>"$PGDATA/postgresql.conf"
  local log=$LOGS/postgres.out
  spawn postgres "$log" pg_env "$PGBIN/postgres" -D "$PGDATA" -p "$(port postgres)" \
    -c shared_preload_libraries="$preloads" -c pg_textsearch.compress_segments=off -c max_locks_per_transaction="$locks" "${settings[@]}"
  wait_for "Postgres to accept connections" 60 postgres "$log" sql postgres 'select 1'
  postgres_locks_check "$locks"
  check_cluster_locale
  set_pid postgres "$(pid_of postgres)"
  # shellcheck disable=SC2016 # jq reads $on from --arg.
  stack_set '.pg_stat_statements = ($on == "1")' --arg on "$stats"
  note "postgres pid $(pid_of postgres) on 127.0.0.1:$(port postgres)"
}

restart_postgres() {
  local stats
  stats=$(jq -r 'if .pg_stat_statements then 1 else 0 end' "$STACK")
  if running postgres; then sql postgres checkpoint >/dev/null || note "Postgres took no checkpoint before its restart"; fi
  stop_one postgres
  start_postgres "$stats" "$@"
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

nats_login() { work=$ROOT nats_login_prepare "$(stack_name)" || die "could not make the sign-ins of the stack's NATS under $ROOT/nats-login"; }

calloutd_ready() { grep -qF 'calloutd: ready' "$LOGS/calloutd.out"; }

start_calloutd() {
  running calloutd && return 0
  local log=$LOGS/calloutd.out
  spawn calloutd "$log" base_env "$BIN/calloutd" -nats "nats://127.0.0.1:$(port nats)" "${nats_login_calloutd_args[@]}"
  wait_for "calloutd to answer sign-ins" 60 calloutd "$log" calloutd_ready
  set_pid calloutd "$(pid_of calloutd)"
  note "calloutd pid $(pid_of calloutd), which answers the sign-ins at NATS"
}

stop_nats() {
  stop_one role_service
  stop_one calloutd
  stop_one nats
}

start_nats() {
  nats_login
  if running nats; then
    start_calloutd
    return
  fi
  check_port nats nats
  check_port nats nats_monitor
  [ -x "$BIN/fixturebuckets" ] || die "no fixturebuckets binary at $BIN/fixturebuckets; run stack.sh setup first"
  local store=$ROOT/nats/store log=$LOGS/nats.out
  rm -rf -- "$store"
  mkdir -p -- "$store"
  spawn nats "$log" base_env "$BIN/natsd" -js -a 127.0.0.1 -p "$(port nats)" -n "$(stack_name)" \
    -m "$(port nats_monitor)" -sd "$store" "${nats_login_natsd_args[@]}"
  wait_for "NATS /varz to name the stack" 30 nats "$log" nats_named
  set_pid nats "$(pid_of nats)"
  note "nats pid $(pid_of nats) on 127.0.0.1:$(port nats), monitor $(port nats_monitor), store $store"
  FIXTUREBUCKETS_NKEY_SEED_FILE=$NATS_SEED "$BIN/fixturebuckets" -url "nats://127.0.0.1:$(port nats)" \
    -dispatch-endpoints -role-stores >"$LOGS/fixturebuckets.out" 2>&1 ||
    die "fixturebuckets could not provision NATS on 127.0.0.1:$(port nats); see $LOGS/fixturebuckets.out"
  start_calloutd
}

listener_up() {
  printf 'Authorization: Bearer %s' "$(jq -r .listener_token "$STACK")" |
    curl -fsS --max-time 2 -H @- "http://127.0.0.1:$(port listener)/v1/sessions"
}

listener_takes_roles() {
  curl -fsS --max-time 2 "http://127.0.0.1:$(port listener)/metrics" | grep -x 'envoy_listener_role_pass_subscribed 1'
}

start_listener() {
  nats_login
  if ! running listener; then
    check_port listener listener
    local log=$LOGS/listener.out
    # shellcheck disable=SC2034
    local listener_env=("${base_env[@]}"
      "PORT=$(port listener)"
      "ENVOY_LISTEN_HOST=127.0.0.1"
      "NATS_URLS=nats://127.0.0.1:$(port nats)"
      "ENVOY_API_TOKEN=$(jq -r .listener_token "$STACK")"
      "${nats_login_listener_env[@]}")
    spawn listener "$log" listener_env "$BIN/envoy-listener"
    wait_for "the listener's /v1/sessions" 60 listener "$log" listener_up
    wait_for "the listener to take the role service's messages" 60 listener "$log" listener_takes_roles
    set_pid listener "$(pid_of listener)"
    note "listener pid $(pid_of listener) on 127.0.0.1:$(port listener)"
  fi
  start_role_service
}

start_role_service() {
  running role_service && return 0
  check_port role_service role_service
  local log=$LOGS/role-service.out
  # shellcheck disable=SC2034
  local role_service_env=("${base_env[@]}"
    "NATS_URLS=nats://127.0.0.1:$(port nats)"
    "ENVOY_ROLE_LISTEN_ADDR=127.0.0.1:$(port role_service)"
    "${nats_login_role_service_env[@]}")
  spawn role_service "$log" role_service_env "$BIN/envoy-role-service"
  wait_for "the role service's /readyz" 60 role_service "$log" \
    curl -fsS --max-time 2 "http://127.0.0.1:$(port role_service)/readyz"
  set_pid role_service "$(pid_of role_service)"
  note "role service pid $(pid_of role_service) on 127.0.0.1:$(port role_service)"
}

dispatch_ready() {
  local reply
  reply=$(curl -fsS --max-time 1 "http://127.0.0.1:$(port dispatch)/readyz" --write-out '\n%{http_code}') || return 1
  [[ ${reply##*$'\n'} == 200 ]] && jq -e '.ready == true' <<<"${reply%$'\n'*}"
}

dispatch_healthy() {
  curl -fsS --max-time 5 "http://127.0.0.1:$(port dispatch)/healthz" | jq -e '.ok and .nats'
}

start_envoy_proxy() {
  local rtt=$1
  check_port envoy_proxy envoy_proxy
  local log=$LOGS/envoy-proxy.out
  spawn envoy_proxy "$log" base_env "$BIN/loadgen" proxy -listen "127.0.0.1:$(port envoy_proxy)" \
    -target "127.0.0.1:$(port nats)" -rtt "$rtt"
  wait_for "the latency proxy toward NATS" 30 envoy_proxy "$log" port_open "$(port envoy_proxy)"
  set_pid envoy_proxy "$(pid_of envoy_proxy)"
  note "envoy_proxy pid $(pid_of envoy_proxy) on 127.0.0.1:$(port envoy_proxy) toward NATS (rtt $rtt)"
}

start_dispatch() {
  local log=$1 binary=${2:-$BIN/envoy-dispatch} db=${3:-dispatch} healthz_seconds=${4:-${LOADTEST_DISPATCH_HEALTHZ_SECONDS:-120}}
  [ -x "$binary" ] || die "no Dispatch binary at $binary; run stack.sh setup first"
  running dispatch && die "Dispatch is already running (pid $(pid_of dispatch)); stack.sh stop dispatch first"
  local direct=false rtt=${LOADTEST_ENVOY_RTT:-}
  [ "${LOADTEST_PG_DIRECT:-}" = 1 ] && direct=true
  stop_one envoy_proxy
  [ -z "$rtt" ] || start_envoy_proxy "$rtt"
  launch_dispatch "$log" "$direct" "$rtt" "$binary" "$db" "$healthz_seconds"
}

launch_dispatch() {
  local env_file=${8-${LOADTEST_DISPATCH_ENV:-}}
  if [ -n "$env_file" ] && [[ $env_file != /* ]]; then env_file=$PWD/$env_file; fi
  local log=$1 direct=$2 rtt=$3 binary=$4 db=$5 healthz_seconds=$6 append=()
  [ "${7:-}" = --append ] && append=(--append)
  local procs
  procs=$(gomaxprocs) || exit 1
  check_port dispatch dispatch
  check_port dispatch pprof
  local pg_port nats_port
  pg_port=$(port proxy)
  if [ "$direct" = true ]; then
    pg_port=$(port postgres)
  else
    running proxy || die "the latency proxy is not running; stack.sh start (or LOADTEST_PG_DIRECT=1)"
  fi
  nats_port=$(port nats)
  if [ -n "$rtt" ]; then
    running envoy_proxy || die "the latency proxy toward NATS (envoy_proxy) is not running"
    nats_port=$(port envoy_proxy)
  fi
  nats_login
  local pprof_var=DISPATCH_PPROF_PORT migrate_step=false overlay listener_http=false fields
  if [ -f "$binary.json" ]; then
    fields=$(jq -r '[(.dispatch_pprof_overlay | tostring == "true"),
      (if has("migrate_step") then (.migrate_step == true) else "missing" end),
      (.listener_http == true)] | @tsv' "$binary.json")
    IFS=$'\t' read -r overlay migrate_step listener_http <<<"$fields"
    [ "$overlay" != true ] || pprof_var=LOADTEST_DISPATCH_PPROF_PORT
    if [ "$migrate_step" = missing ]; then
      note "$binary.json has no migrate_step key; using legacy startup. stack.sh setup writes the migrate_step key"
    fi
  elif "$binary" migrate --help >/dev/null 2>&1; then
    migrate_step=true
  fi
  local webdist=$ROOT/webdist
  mkdir -p -- "$webdist" "$STACK_HOME"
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
    "NATS_URLS=nats://127.0.0.1:$nats_port"
    "${nats_login_dispatch_env[@]}")
  [ "$listener_http" != true ] || dispatch_env+=(
    "ENVOY_URL=http://127.0.0.1:$(port listener)"
    "ENVOY_TOKEN=$(jq -r .listener_token "$STACK")"
    DISPATCH_SESSION_DELIVERY=envoy
    DISPATCH_ROLE_DELIVERY=service)
  if [ -n "$env_file" ]; then
    [ -r "$env_file" ] || die "LOADTEST_DISPATCH_ENV=$env_file is not readable"
    local line
    while IFS= read -r line; do
      case $line in '' | '#'*) continue ;; esac
      [ "${line%%=*}" != "$line" ] || die "LOADTEST_DISPATCH_ENV=$env_file holds a line that is not NAME=value: $line"
      case ${line%%=*} in
        DISPATCH_METRICS_ADDR | LOADTEST_METRICS_PORT) warn_retired_metrics_variable "${line%%=*}" "$env_file" ;;
      esac
      dispatch_env+=("$line")
    done <"$env_file"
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
  # shellcheck disable=SC2016 # jq reads these variables from --arg and --argjson.
  stack_set '.pg_direct = $d | .envoy_rtt = $r | .dispatch_log = $l | .dispatch_binary = $b | .dispatch_db = $db | .dispatch_healthz_seconds = $s | .dispatch_env_file = $e' \
    --argjson d "$direct" --arg r "$rtt" --arg l "$log" --arg b "$binary" --arg db "$db" --argjson s "$healthz_seconds" --arg e "$env_file"
  if [ "$migrate_step" = true ]; then
    wait_for "Dispatch /readyz" 30 dispatch "$log" dispatch_ready
    note "Dispatch /readyz returned 200"
  fi
  wait_for "Dispatch /healthz to report ok and NATS" "$healthz_seconds" dispatch "$log" dispatch_healthy
  if [ "$migrate_step" = true ]; then
    note "Dispatch /healthz reported ok and NATS"
  fi
  note "dispatch pid $(pid_of dispatch) ($binary, database $db, GOMAXPROCS $procs) on 127.0.0.1:$(port dispatch), pprof $(port pprof), postgres via port $pg_port, NATS via port $nats_port; log $log"
}


resolve_commit() {
  git -C "$SRC" rev-parse --verify --quiet "$1^{commit}" ||
    die "'$1' names no commit in $SRC"
}

newest_migration() {
  local file
  file=$(cd -- "$1/internal/dispatch/store/migrations" && printf '%s\n' [0-9]*.sql | sort -n | tail -n1)
  printf '%s\n' "$((10#${file%%_*}))"
}

migration_versions() {
  build_migration_versions "$1/internal/dispatch/store/migrations" | jq -s -c .
}

write_build_json() {
  local binary=$1 dir=$2 migrate_step=false listener_http=false table=$2/cmd/dispatch/subcommands.go
  ! grep -rqs --include='*.go' --exclude='*_test.go' '"ENVOY_URL"' "$dir/cmd/dispatch" || listener_http=true
  if [ -f "$table" ] && awk '
    /^var subcommands = / { in_table = 1; next }
    in_table && /^}/ { exit }
    in_table && /^[[:blank:]]*\{(name:[[:blank:]]*)?"migrate",/ { found = 1; exit }
    END { exit !found }
  ' "$table"; then
    migrate_step=true
  fi
  jq -n --arg commit "$3" --arg tree "$4" --argjson dirty "$5" --arg patch "$6" --arg patch_sha "$7" \
    --argjson overlay "$8" --arg binary_sha "$(sha256_of "$binary")" --arg src "$dir" \
    --arg go "$(go version "$binary" | awk '{ print $NF }')" --argjson migration "$(newest_migration "$dir")" \
    --argjson migrations "$(migration_versions "$dir")" \
    --argjson migrate_step "$migrate_step" --argjson listener_http "$listener_http" \
    'def orNull: if . == "" then null else . end;
     {dispatch_commit: $commit, dispatch_tree: ($tree | orNull), dispatch_src: $src, build_dirty: $dirty,
      patch: ($patch | orNull), patch_sha256: ($patch_sha | orNull), dispatch_pprof_overlay: $overlay,
      dispatch_binary_sha256: $binary_sha, go_version: $go, newest_migration: $migration,
      migrations: $migrations, migrate_step: $migrate_step, listener_http: $listener_http}' >"$binary.json"
}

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
    local module_files path archive_paths=(packages/envoy)
    module_files=$(git -C "$SRC" ls-tree --name-only "$sha" -- go.mod go.sum) ||
      die "could not read root Go module inputs at $sha"
    while IFS= read -r path; do
      [ -z "$path" ] || archive_paths+=("$path")
    done <<<"$module_files"
    git -C "$SRC" archive "$sha" "${archive_paths[@]}" | tar -x -C "$tree"
    if [ -n "$patch" ]; then
      (cd -- "$tree" && GIT_CEILING_DIRECTORIES=$srcroot git apply -p1 "$patch") ||
        die "$patch does not apply to $sha"
    fi
    : >"$tree/.complete"
  fi
  BUILT_TREE=$tree/packages/envoy
  local refusal
  refusal=$(in_tree_go_module "$tree" "$sha" 2>&1) || die "$refusal"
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

check_pg_bindir() {
  local tool share lib ext extensions=(vector btree_gin pg_textsearch)
  for tool in postgres initdb pg_config psql pg_dump pg_restore; do
    pg_tool "$PGBIN" "$tool" >/dev/null
  done
  [ "${LOADTEST_PG_STAT_STATEMENTS:-0}" != 1 ] || extensions+=(pg_stat_statements)
  share=$("$PGBIN/pg_config" --sharedir)/extension
  lib=$("$PGBIN/pg_config" --pkglibdir)
  for ext in "${extensions[@]}"; do
    if [ ! -f "$share/$ext.control" ] || [ ! -f "$lib/$ext.so" ]; then
      die "the native Postgres in $PGBIN has no $ext extension ($share/$ext.control, $lib/$ext.so). Install PostgreSQL 18 with vector, contrib btree_gin and pg_textsearch 1.5.1 (and contrib pg_stat_statements for LOADTEST_PG_STAT_STATEMENTS=1) before setup. This stack does not modify that installation."
    fi
  done
  if ! grep -Eq "^[[:space:]]*default_version[[:space:]]*=[[:space:]]*'1[.]5[.]1'[[:space:]]*(#.*)?$" \
    "$share/pg_textsearch.control" || [ ! -f "$share/pg_textsearch--1.5.1.sql" ]; then
    die "the native Postgres in $PGBIN must supply pg_textsearch 1.5.1 as its default version and $share/pg_textsearch--1.5.1.sql. This stack does not install or update extensions."
  fi
}


cmd_setup() {
  local commit=""
  warn_retired_metrics_variables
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
  note "building envoy-listener, envoy-role-service, calloutd, fixturebuckets, loadgen and dispatch-seed-harness from $ENVOY_SRC into $BIN"
  (cd -- "$ENVOY_SRC" &&
    go build -o "$BIN/envoy-listener" ./cmd/listener &&
    go build -o "$BIN/envoy-role-service" ./cmd/role-service &&
    go build -o "$BIN/calloutd" ./internal/testnats/cmd/calloutd &&
    go build $(scripts/nats-server-stamp.sh) -o "$BIN/fixturebuckets" ./internal/testnats/cmd/fixturebuckets &&
    go build -o "$BIN/loadgen" ./loadtest &&
    go build -o "$BIN/dispatch-seed-harness" ./cmd/dispatch-seed)
  if [ -z "$commit" ]; then
    local dirty tree=""
    dirty=$(build_dirty)
    [ "$dirty" = true ] || tree=$(git -C "$DISPATCH_SRC" rev-parse HEAD:packages/envoy 2>/dev/null || true)
    write_build_json "$BIN/envoy-dispatch" "$DISPATCH_SRC/packages/envoy" "$(build_commit)" "$tree" "$dirty" "" "" false
  fi

  local nats_version
  nats_version=$(GOWORK=off go -C "$ENVOY_SRC" list -m -f '{{.Version}}' github.com/nats-io/nats-server/v2) ||
    die "go list could not read the nats-server version the module at $ENVOY_SRC links"
  [ -n "$nats_version" ] || die "the module at $ENVOY_SRC links no pinned github.com/nats-io/nats-server/v2"
  note "building natsd, nats-server $nats_version of the module at $ENVOY_SRC, into $BIN"
  (cd -- "$ENVOY_SRC" && GOWORK=off go build $(scripts/nats-server-stamp.sh) -o "$BIN/natsd" ./internal/testnats/cmd/natsd) ||
    die "natsd, with nats-server $nats_version of the module at $ENVOY_SRC, did not build"
  note "$("$BIN/natsd" -v)"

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

db_exists() {
  local got
  got=$(sql postgres "select count(*) from pg_database where datname = '$1'") ||
    die "asking Postgres whether it holds database $1 failed; database presence is unknown. Run the command again once Postgres answers"
  case $got in
    0) return 1 ;;
    1) return 0 ;;
    *) die "Postgres returned '${got:-nothing}' for database $1's presence, not 0 or 1; database presence is unknown" ;;
  esac
}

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
      insert into events (issue_key, seq, type, actor, payload, notify)
      select issue_key, seq, type, actor, payload, notify from numbered order by g
      returning id, issue_key, seq
    ), delivered as (
      insert into event_delivery_state (id, published_at) select id, now() from ins
    ), bump as (
      update issues i set last_seq = m.seq
      from (select issue_key, max(seq) as seq from ins group by issue_key) m
      where i.key = m.issue_key
    )
    select count(*) from ins"
}

seed_counts() { sql "$1" "$SEED_COUNTS_SQL"; }

seed_database_url() { printf 'postgres://postgres@127.0.0.1:%s/dispatch?sslmode=disable\n' "$(port postgres)"; }

seed_step() {
  case $1 in
    start-dispatch)
      LOADTEST_ENVOY_RTT='' start_dispatch "$LOGS/dispatch-seed.log" "" "" "${2:-}"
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
      note "writing the list seed and the people's agent tokens; log $LOGS/seed-lists.log"
      loadgen seed-lists 2>&1 | tee "$LOGS/seed-lists.log" >&2
      ;;
    seed-issue-lists)
      note "writing the issue list's corpus${2:+ (${*:2})}; log $LOGS/seed-issue-lists.log"
      loadgen seed-issue-lists ${LOADTEST_ISSUE_LIST_PROFILE:+-profile "$LOADTEST_ISSUE_LIST_PROFILE"} "${@:2}" 2>&1 | tee "$LOGS/seed-issue-lists.log" >&2
      ;;
    seed-tokens)
      note "minting the people's agent tokens; log $LOGS/seed-tokens.log"
      loadgen seed-tokens 2>&1 | tee "$LOGS/seed-tokens.log" >&2
      ;;
    seed-asks)
      note "writing census-sized asks, threads and inbound references; log $LOGS/seed-asks.log"
      loadgen seed-asks --census "$2" --seed "$ROOT/seed.json" --dispatch-seed "$BIN/dispatch-seed-harness" 2>&1 | tee "$LOGS/seed-asks.log" >&2
      ;;
    seed-finish)
      loadgen seed-finish -pg "$(seed_database_url)" ||
        die "loadgen seed-finish failed; see $LOGS/dispatch-seed.log"
      ;;
    stop-dispatch) stop_one dispatch ;;
    dump-corpus)
      local after=false target=$2 pg_dump
      if [ "${3:-}" = after-boot ]; then
        after=true target=$2.booted
      elif [ -n "${3:-}" ]; then
        die "dump-corpus takes a path and, after the first boot, the word after-boot, not '$3'"
      fi
      [ ! -e "$target" ] || die "the corpus dump $target exists; name a path that does not"
      pg_dump=$(pg_tool "$PGBIN" pg_dump) || return 1
      note "dumping the corpus to $2 ($(nproc) jobs, after the first boot: $after)"
      env -i "${base_env[@]}" "$pg_dump" -Fd -j "$(nproc)" -f "$target" -d "$(seed_database_url)" ||
        die "pg_dump of the corpus to $target failed"
      jq -n --slurpfile b "$BIN/envoy-dispatch.json" --argjson migration "$(sql dispatch 'select max(version) from schema_migrations')" \
        --argjson after "$after" '{dispatch_commit: $b[0].dispatch_commit, migration: $migration, after_first_boot: $after}' >"$target.json"
      if [ "$target" != "$2" ]; then
        rm -rf -- "$2" "$2.json"
        mv -- "$target" "$2"
        mv -- "$target.json" "$2.json"
      fi
      note "corpus dump $2: $(du -sh -- "$2" | cut -f1), $(jq -c . "$2.json")"
      ;;
    restore-corpus)
      [ -d "$2" ] && [ -f "$2.json" ] || die "no corpus dump at $2 with its $2.json beside it"
      local pg_restore
      pg_restore=$(pg_tool "$PGBIN" pg_restore) || return 1
      note "restoring the corpus from $2 ($(jq -c . "$2.json"), $(nproc) jobs); log $LOGS/corpus-restore.log"
      env -i "${base_env[@]}" PGOPTIONS="-c max_parallel_maintenance_workers=0" "$pg_restore" --no-owner --no-privileges --exit-on-error -j "$(nproc)" -d "$(seed_database_url)" "$2" \
        >"$LOGS/corpus-restore.log" 2>&1 || die "pg_restore of the corpus from $2 failed; see $LOGS/corpus-restore.log"
      ;;
    *) die "seed_step: no step '$1'" ;;
  esac
}

stack_seed_check() {
  local build_versions
  build_versions=$(stack_build_migration_versions) || exit 1
  seed_template_check sql "$1" "$build_versions"
}

cmd_seed() {
  local force=false min_events="" corpus="" polls=false asks_census="" asks_sha=""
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
      --asks-census)
        [ -n "${2:-}" ] || die "--asks-census takes a census JSON file"
        asks_census=$2
        shift
        ;;
      *) die "seed takes only --force, --min-events N, --polls, --corpus ${SEED_CORPORA[*]} and --asks-census FILE, not '$1'" ;;
    esac
    shift
  done
  need_stack
  need_postgres
  corpus_options_check "$corpus"
  local seeded=false made=""
  if db_exists dispatch_seed; then seeded=true; fi
  if [ "$seeded" = true ] && [ -f "$SEED_META" ] && [ "$force" = false ]; then made=$(jq -r '.corpus // ""' "$SEED_META"); fi
  [ "${corpus:-$made}" != issue-list-scale ] || issue_list_scale_options_check "$min_events" "$polls" "$asks_census"
  if [ -n "$asks_census" ]; then
    [[ $asks_census = /* ]] || asks_census=$PWD/$asks_census
    loadgen seed-asks --census "$asks_census" --plan-only --require-references --dispatch-seed "$BIN/dispatch-seed-harness" ||
      die "cannot seed asks from $asks_census"
    asks_sha=$(sha256_of "$asks_census")
  fi
  if [ "$seeded" = true ] && [ "$force" = false ] && [ -n "${LOADTEST_CORPUS_DUMP_OUT:-}" ]; then
    die "LOADTEST_CORPUS_DUMP_OUT requires a new corpus. Use stack.sh seed --force --corpus dispatch-seed to replace dispatch_seed."
  fi
  if [ "$seeded" = true ] && [ -f "$SEED_META" ] && [ "$force" = false ]; then
    stack_seed_check dispatch_seed
    if [ -n "$corpus" ] && [ "$made" != "$corpus" ]; then
      die "the seed dispatch_seed holds corpus '${made:-none}', not '$corpus' (seed.meta.json corpus); stack.sh seed --force --corpus $corpus reseeds"
    fi
    if [ "$made" = issue-list-scale ] && [ -n "${LOADTEST_ISSUE_LIST_ISSUES:-}" ]; then
      local issues held
      issues=$(issue_list_scale_issues) || exit 1
      held=$(jq -r '.counts.issues // "an unknown number of"' "$SEED_META")
      [ "$held" = "$issues" ] ||
        die "the seed dispatch_seed holds $held issues, not LOADTEST_ISSUE_LIST_ISSUES=$issues; stack.sh seed --force --corpus issue-list-scale reseeds"
    fi
    if [ -n "$asks_census" ]; then
      [ "$(jq -r '.asks_census_sha256 // ""' "$SEED_META")" = "$asks_sha" ] &&
        [ -f "$ROOT/seed-ask-ids.json" ] && [ -f "$ROOT/seed-readers.txt" ] ||
        die "existing dispatch_seed does not match $asks_census; use stack.sh seed --force --asks-census FILE"
    fi
    if [ "$polls" = true ]; then
      if [ ! -f "$ROOT/polls-seed.json" ] || [ "$(jq -r '.polls // false' "$SEED_META")" != true ]; then
        die "existing seed at $SEED_META was created without --polls; reseed with stack.sh seed --force --polls"
      fi
    fi
    install_commit_trigger dispatch_seed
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
  loadgen seed-refs -h >/dev/null 2>&1 ||
    die "the loadgen at $BIN was built from a checkout that has no seed-refs; run stack.sh setup with LOADTEST_SRC at a checkout that has it, then stack.sh seed --force. An older Dispatch needs a seed of its own: name it in LOADTEST_DISPATCH_SRC or LOADTEST_DISPATCH_COMMIT for that setup"
  local command locks=""
  case $corpus in
    dispatch-seed)
      loadgen seed-lists -h >/dev/null 2>&1 ||
        die "the loadgen at $BIN was built from a checkout that has no seed-lists, which --corpus $corpus runs; set up with a checkout that has it"
      dispatch_seed_tree "$BIN/envoy-dispatch.json" >/dev/null
      ;;
    issue-lists | issue-list-scale)
      locks=256
      for command in seed-issue-lists seed-tokens; do
        loadgen "$command" -h >/dev/null 2>&1 ||
          die "the loadgen at $BIN was built from a checkout that has no $command, which --corpus $corpus runs; set up with a checkout that has it"
      done
      local issues
      local -a plan=()
      if [ "$corpus" = issue-list-scale ]; then
        issues=$(issue_list_scale_issues) || exit 1
        plan=(-issues "$issues")
      elif [ -n "${LOADTEST_ISSUE_LIST_PROFILE:-}" ]; then
        plan=(-profile "$LOADTEST_ISSUE_LIST_PROFILE")
      fi
      if [ ${#plan[@]} -gt 0 ]; then
        [[ $(loadgen seed-issue-lists -h 2>&1) == *-plan-only* ]] ||
          die "the loadgen at $BIN was built from a checkout whose seed-issue-lists takes no -plan-only, by which --corpus $corpus asks for ${plan[*]} before it drops a seed; set up with a checkout that has it"
        loadgen seed-issue-lists -plan-only "${plan[@]}" || die "--corpus $corpus cannot be written with ${plan[*]}"
      fi
      ;;
  esac
  if [ "$polls" = true ]; then
    loadgen seed-polls -h >/dev/null 2>&1 ||
      die "the loadgen at $BIN was built from a checkout that has no seed-polls; rebuild loadgen before running stack.sh seed --polls"
  fi
  [ -f "$BIN/envoy-dispatch.json" ] || die "no Dispatch build record at $BIN/envoy-dispatch.json; run stack.sh setup"
  local build_versions
  build_versions=$(stack_build_migration_versions) || exit 1
  require_build_versions "$build_versions"
  local started=$SECONDS
  stop_one dispatch
  sql postgres 'drop database if exists dispatch' >/dev/null
  sql postgres 'drop database if exists dispatch_seed' >/dev/null
  rm -f -- "$SEED_META" "$ROOT/seed.json" "$ROOT/issue-list-corpus.json" "$ROOT/polls-seed.json" \
    "$ROOT/seed-ask-ids.json" "$ROOT/seed-readers.txt"
  trap 'stop_one dispatch' EXIT
  if [ -n "$locks" ]; then
    trap 'stop_one dispatch || note "Dispatch did not stop cleanly"; restart_postgres' EXIT
    restart_postgres "$locks"
  fi
  sql postgres 'create database dispatch' >/dev/null
  seed_writes "$corpus" "$polls" "$asks_census"

  local extension=null
  if [ -n "$min_events" ]; then
    note "extending the event log to $min_events rows (comment.created clones)"
    extension=$(jq -n --argjson min "$min_events" --argjson added "$(extend_events dispatch "$min_events")" \
      '{min_events: $min, cloned_comment_events: $added}')
    sql dispatch 'vacuum analyze' >/dev/null
  fi

  local migration migrations
  migration=$(sql dispatch 'select max(version) from schema_migrations')
  migrations=$(sql dispatch "select coalesce(json_agg(version order by version), '[]'::json) from schema_migrations")
  local dump_in=null
  [ -z "${LOADTEST_CORPUS_DUMP_IN:-}" ] || dump_in=$(jq -c . "$LOADTEST_CORPUS_DUMP_IN.json")
  jq -n --argjson migration "$migration" --argjson migrations "$migrations" --arg commit "$(build_commit)" \
    --argjson dirty "$(build_dirty)" --arg corpus "$corpus" --argjson dumpin "$dump_in" \
    --argjson counts "$(seed_counts dispatch)" --arg at "$(date -u +%FT%TZ)" --arg pg "$("$PGBIN/postgres" --version)" \
    --argjson seconds "$((SECONDS - started))" --argjson extension "$extension" --argjson polls "$polls" \
    --arg asks_sha "$asks_sha" \
    --slurpfile build "$BIN/envoy-dispatch.json" \
    '$build[0] as $b |
     ({migration: $migration, migrations: $migrations, build_commit: $commit, build_dirty: $dirty,
       dispatch_commit: $b.dispatch_commit, dispatch_binary_sha256: $b.dispatch_binary_sha256,
       dispatch_build: $b, corpus: (if $corpus == "" then null else $corpus end), corpus_dump_in: $dumpin, created_at: $at,
       seed_seconds: $seconds, postgres_version: $pg, counts: $counts, event_extension: $extension} +
      (if $polls then {polls: true} else {} end) +
      (if $asks_sha == "" then {} else {asks_census_sha256: $asks_sha} end))' >"$SEED_META"
  [ -z "$locks" ] || restart_postgres
  trap - EXIT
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
  need_postgres
  db_exists dispatch_seed || die "no template database dispatch_seed; stack.sh seed first"
  stack_seed_check dispatch_seed
  stop_one dispatch
  stop_one listener
  sql postgres 'drop database if exists dispatch' >/dev/null
  sql postgres 'create database dispatch template dispatch_seed' >/dev/null
  install_commit_trigger dispatch
  stop_nats
  start_nats
  start_listener
  start_dispatch "$log"
}

cmd_restart_dispatch() {
  local command=${1:-restart-dispatch}
  need_stack
  local old log direct rtt binary db healthz env_file stats started=$SECONDS
  old=$(pid_of dispatch) || die "Dispatch is not running; stack.sh reset starts it"
  log=$(jq -r '.dispatch_log // empty' "$STACK")
  [ -n "$log" ] || die "$STACK records no dispatch_log; stack.sh reset starts Dispatch with one"
  direct=$(jq -r '.pg_direct // false' "$STACK")
  rtt=$(jq -r '.envoy_rtt // ""' "$STACK")
  binary=$(jq -r --arg d "$BIN/envoy-dispatch" '.dispatch_binary // $d' "$STACK")
  db=$(jq -r '.dispatch_db // "dispatch"' "$STACK")
  healthz=$(jq -r '.dispatch_healthz_seconds // 120' "$STACK")
  env_file=$(jq -r '.dispatch_env_file // empty' "$STACK")
  need_postgres
  [ "$binary" != "$BIN/envoy-dispatch" ] || stack_seed_check "$db"
  stop_one dispatch
  if [ "$command" = cold-restart ]; then
    stats=$(jq -r 'if .pg_stat_statements then 1 else 0 end' "$STACK")
    stop_one postgres
    find "$PGDATA" -type f -exec bash -c '
      for file; do dd "if=$file" iflag=nocache count=0 status=none || exit; done
    ' bash {} + || die "cold-restart: failed to evict $PGDATA from page cache"
    start_postgres "$stats"
  fi
  printf '\nstack.sh: %s: pid %s stopped at %s; starting again\n\n' "$command" "$old" "$(date -u +%FT%T.%3NZ)" >>"$log"
  launch_dispatch "$log" "$direct" "$rtt" "$binary" "$db" "$healthz" --append "$env_file"
  note "$command: pid $old -> $(pid_of dispatch) in $((SECONDS - started)) s"
}

cmd_loadgen() {
  if [ "${1:-}" = run ] && running postgres; then postgres_locks_check 64; fi
  exec_loadgen "$@"
}

cmd_pg_statements() {
  need_stack
  need_postgres
  case ${1:-} in
    create) sql dispatch 'create extension if not exists pg_stat_statements' ;;
    reset) sql dispatch 'select pg_stat_statements_reset()' >/dev/null ;;
    table)
      psql_db dispatch --csv -P footer=off -c 'select calls, total_exec_time, mean_exec_time, max_exec_time,
        rows, shared_blks_hit, shared_blks_read, query
        from pg_stat_statements where dbid = (select oid from pg_database where datname = current_database())
        order by total_exec_time desc, queryid'
      ;;
    *) die "pg-statements takes create, reset or table" ;;
  esac
}

cmd_start_dispatch() {
  [ $# -le 1 ] || die "start-dispatch takes at most one argument, its LOG; got $#"
  local log=${1:-$LOGS/dispatch.log} db
  need_stack
  running dispatch && die "Dispatch is already running (pid $(pid_of dispatch)); stack.sh restart-dispatch starts it again"
  need_postgres
  db=$(jq -r '.dispatch_db // "dispatch"' "$STACK")
  db_exists "$db" || die "no database $db, which $STACK records Dispatch last ran on; stack.sh reset makes one"
  stack_seed_check "$db"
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

if [[ ${BASH_SOURCE[0]} != "$0" ]]; then
  return
fi

case ${1:-} in
  setup | start | seed | reset | restart-dispatch | start-dispatch | cold-restart | pg-statements | stop | replay-seed-patch-check | replay-seed | replay-get | replay-prepare) lock_root "$ROOT" ;;
esac
case ${1:-} in
  setup | start | seed | reset | restart-dispatch | start-dispatch | cold-restart | replay-seed | replay-get | replay-prepare)
    check_pg_data "$PGBIN"
    check_pg_locale
    ;;
esac
case ${1:-} in
  stop | status | build-info | '') ;;
  *) check_cpu_lists ;;
esac
case ${1:-} in
  start | seed | reset | restart-dispatch | start-dispatch | cold-restart | replay-seed | replay-get | replay-prepare)
    [ ! -f "$STACK" ] || server_cpus_check "stack.sh $1"
    warn_retired_metrics_variables
    ;;
esac
case ${1:-} in
  seed | reset | restart-dispatch | start-dispatch | cold-restart | replay-seed | replay-prepare) gomaxprocs >/dev/null ;;
esac
case ${1:-} in
  setup) cmd_setup ;;
  start) cmd_start ;;
  seed) cmd_seed "${@:2}" ;;
  reset) cmd_reset "${@:2}" ;;
  restart-dispatch) cmd_restart_dispatch ;;
  start-dispatch) cmd_start_dispatch "${@:2}" ;;
  cold-restart) cmd_restart_dispatch cold-restart ;;
  pg-statements) cmd_pg_statements "${@:2}" ;;
  stop) cmd_stop "${@:2}" ;;
  replay-seed-patch-check) cmd_replay_seed_patch_check "${@:2}" ;;
  replay-seed) cmd_replay_seed "${@:2}" ;;
  replay-manifest) cmd_replay_manifest "${@:2}" ;;
  replay-get) cmd_replay_get "${@:2}" ;;
  replay-prepare) cmd_replay_prepare "${@:2}" ;;
  status) cmd_status ;;
  build-info) cmd_build_info ;;
  loadgen) cmd_loadgen "${@:2}" ;;
  *) usage ;;
esac
