#!/usr/bin/env bash
# The eval registry's measurement Job, whole: a Postgres 18 of its own with pg_stat_statements
# preloaded and the statement log in jsonlog, the server, the generator and the instrument built
# from the checkout, the database migrated by the server, the evalbench fixture loaded, and run.sh's
# measurement. job.yaml runs it on the build farm; it runs the same in a pod at a small
# EVALBENCH_SCALE.
#
# Postgres and the server each run under a supervisor (supervise.sh): in a container of their own
# where the pod runs them so (job.yaml, which names their directory in EVALBENCH_CONTROL and holds
# each container to the size it gives it), else beside this script, which then starts both and
# holds their driver lock. Before the measurement and again at its end the run prints its shape as
# a SHAPE line. The bench rule: every timed run names COMPUTE_CLASS=default and
# GATING_CLASS=default (job.yaml's, EVALBENCH_COMPUTE_CLASS and EVALBENCH_GATING_CLASS here) and no
# machine family, and the server keeps 9 CPU and 21Gi; no run is launched again or discarded for
# the machine type it got, and a run that misses a bound fails on whatever machine it ran;
# comparisons are made only between runs on one machine type. The SHAPE
# line reads gating where each reading the pod itself makes holds that rule: the pod runs on the
# compute class EVALBENCH_GATING_CLASS names and under no runtime class; the server's requests are
# its limits, 9 CPU and 21Gi (EVALBENCH_PODINFO); and at every start of the server its own cgroup
# read cpu.max "900000 100000" and memory.max 22548578304 and its Go runtime chose GOMAXPROCS 9
# (run.sh's SERVER_START lines and server-starts.tsv; the trace count per run is recorded beside
# them), and where Postgres runs production Dispatch's settings, shared_buffers at 12GB (the
# Postgres comment below), as pg_settings reads them at each SHAPE line, which the RESULT
# pg_settings line before it prints beside production's.
# Otherwise it reads record, with each reading that failed in its reasons. The node's machine type
# is the node's label (node.kubernetes.io/instance-type), which the pod has no API access to read,
# so the line prints instance_type=unread and the node, and the launcher records the label beside
# the log (kubectl get node <node> -L node.kubernetes.io/instance-type); no verdict reads it. The
# line also prints the machine's CPUs, CPU model and memory, each container's requests and limits
# as the API server gave them, and Postgres's own cgroup, outside the server's limit (supervise.sh's
# container file).
#
#   job.sh head    this head's first paint, EVALBENCH_PAINT_RUNS times (8), each after a fresh
#                  start of the server, with the median and the maximum of the runs, and k2, k13
#                  and k16 once (run.sh's header says which run each belongs to), its runs
#                  alternating with the main arm's (below): the Delivery group as many times, of
#                  main at EVALBENCH_BASE, with k13's open-P0 read of main's database as a record;
#                  then, with a failure day added to the history, the Delivery timeline's first
#                  paint once more, as many times as EVALBENCH_PAINT_RUNS names, once where it
#                  names none (run.sh's failure-day); then k3's judgement of the head's Delivery
#                  reads beside main's
#   job.sh base    the base's first paint (k8's size control and its record of the base's database
#                  time, and k13's negative control), the base being main at
#                  the commit this head merges: envoy-dispatch built at EVALBENCH_BASE, its
#                  database migrated by it, and the generator's -base history, written by this
#                  head's generator; then, with the same failure day added to the history, the
#                  base's Delivery page once more (run.sh's base-failure-day). Its paint is
#                  measured once unless EVALBENCH_PAINT_RUNS names more, which sets the head's
#                  timeline reads beside the base's the same number of times
#
# The failure day is INFRA's worst day of deploy failures (evalbench/failureday.go says where it
# was read): 36 failed deploy runs on main with 45 failed jobs across them, on the UTC day
# EVALBENCH_FAILURE_DAY days before the history's end, inside both of the timeline's windows, on
# top of the history's own runs of that day. The timeline reads each deploy run's failed jobs, so
# the day it reads the most is that day.
#
# The Delivery group (measure's timelineCases: GET /api/v1/delivery/timeline over the 84-day
# window with the compare range's GET /api/v1/delivery/measures beside it, and over the 28-day
# window) times main's Delivery reads. It is a record that fails on no 60 ms or 150 ms bound: in
# head mode, over the failure day and at either rate its times print on RESULT lines, and a time
# over either bound on a RECORD line, while the evals list's first paint keeps every bound k8 gives
# it. It is judged against main at the merge base on the same node instead. Head mode's main arm
# builds envoy-dispatch at EVALBENCH_BASE, as base mode does, readies a database of main's schema
# for it as base mode does (migrated by that server, loaded by the generator with -base at the same
# -scale, -seed, -now and rate), and paints the Delivery group's reads of it EVALBENCH_PAINT_RUNS
# times (8), each as the first requests after a fresh start of main's server (run.sh's
# base-delivery). The generator reads from main's catalog which mode it loads that database in
# (evalbench's checkSchema, the one place the mode is chosen): where main holds none of this head's
# day rows, the base's mode, the history with no reading; where it holds every one of this head's
# derived tables, as main does once a merge of main brings this head's migrations, this head's
# mode, readings and all, and `measure wait` then waits for this head's consumers, which main's
# server runs there; and a main that holds the day rows and only part of the rest it refuses,
# naming what it lacks, so the main arm fails, and job.sh with it, before either arm's first paint
# run. `measure compare` then fails a Delivery read, or the group's sum, whose median database time
# over the head's runs is above the largest of main's runs, naming the read, both times, the base
# and the node, and prints both arms' times, in run order, on a RESULT line beside them. After its
# first paint the main arm also prints k13's open-P0 read (measure's openP0Record) of main's
# database, its plan and a RECORD line, as the head's first run prints its own, so the two arms'
# plans stand side by side; what a plan shows fails no run.
#
# The head's paint runs and the main arm's alternate, head, main, head, main and so on, in this pod
# on one node, so that a change of load on the node during the Job falls on both arms alike, not on
# one. Each run is still the first requests after a fresh start of its arm's own server, on its
# arm's own database, under its arm's EVALBENCH_WORK (run/ for the head, main/ for main), and is
# recorded in that arm's paint-runs.jsonl: job.sh runs run.sh's phases (catch-up, paint and
# after-runs) one at a time for each arm, where base mode and the failure day run run.sh's measure
# whole. Both databases are readied, and both arms' consumers caught up, before the first run, so
# Postgres holds both while the runs alternate; main's is dropped once its runs are summarised, so
# the head's information round after a Postgres restart and the failure day run on a Postgres that
# holds the head's database alone. Before each run job.sh prints a MARK line that names the run and
# its arm, and after the runs a RESULT k3 delivery-order line of the order they ran in and the
# node. The pod has no API access to read the node's machine type or the other pods the node held
# during the runs: the launcher records both beside the log.
#
# Environment:
#   EVALBENCH_WORK         scratch for everything the run writes (required)
#   EVALBENCH_SOURCE       the checkout (the repository this script is in)
#   EVALBENCH_COMMIT       the commit the head server is stamped with (the checkout's HEAD)
#   EVALBENCH_BASE         the base: main at the commit this head merges, `git merge-base <head>
#                          origin/main` (required): base mode measures it, and head mode's main
#                          arm sets the Delivery group beside it
#   EVALBENCH_BASE_SOURCE  a tree of the base; by default a worktree of the checkout at
#                          EVALBENCH_BASE, made under EVALBENCH_WORK
#   EVALBENCH_SCALE (1), EVALBENCH_SEED (2916), EVALBENCH_TEN_TIMES (0), EVALBENCH_NOW (the current
#                          UTC midnight): the generator's -scale, -seed, -ten-times and -now; the
#                          paint's windows end on EVALBENCH_NOW's day too (run.sh)
#   EVALBENCH_FAILURE_DAY (7; 0 adds none), EVALBENCH_FAILURE_DAY_RUNS (36),
#   EVALBENCH_FAILURE_DAY_JOBS (45): the generator's -failure-day, -failure-day-runs and
#                          -failure-day-jobs, at head and at the base
#   EVALBENCH_PGPORT (55432), EVALBENCH_SHARED_BUFFERS (12GB), EVALBENCH_EFFECTIVE_CACHE_SIZE
#                          (21384792kB), PGBIN (the newest /usr/lib/postgresql/*/bin): Postgres's
#                          port, its shared_buffers and effective_cache_size, either of which at
#                          another value reads record (the Postgres comment below), and its binaries
#   EVALBENCH_NODE         the node the run is on (job.yaml sets it from the pod's spec.nodeName),
#                          printed with the machine's CPUs and memory, in the SHAPE line and in head
#                          mode's RESULT k3 delivery-order line
#   EVALBENCH_CONTROL      the supervisors' directory (supervise.sh) where the pod runs them in
#                          containers of their own and holds their driver lock (job.yaml); unset,
#                          job.sh runs them beside itself, under EVALBENCH_WORK
#   EVALBENCH_PODINFO      a directory of each container's requests and limits, a file a value
#                          (<server|postgres|driver>.<requests|limits>.<cpu|memory>, in millicores and
#                          MiB: job.yaml's downward API), which the SHAPE line prints and judges
#   EVALBENCH_COMPUTE_CLASS, EVALBENCH_GATING_CLASS, EVALBENCH_RUNTIME_CLASS: the compute class the
#                          pod runs on, the one a run is judged on (none: no run is), and the pod's
#                          runtime class (none: the machine's own), which the SHAPE line names and
#                          judges
#   run.sh's EVALBENCH_PORT, EVALBENCH_CATCHUP, EVALBENCH_QUIET, EVALBENCH_CATALOG and
#   EVALBENCH_PAINT_RUNS pass through, to the main arm as well.
set -euo pipefail

mode=${1:-}
case "$mode" in head | base) ;; *)
  echo "usage: job.sh head|base" >&2
  exit 2
  ;;
esac
: "${EVALBENCH_WORK:?EVALBENCH_WORK must name a scratch directory for the run}"
if [ -z "${EVALBENCH_BASE:-}" ]; then
  echo "job.sh: $mode mode needs EVALBENCH_BASE, the base: main at the commit this head merges (git merge-base <head> origin/main), which base mode measures and head mode's main arm sets the Delivery group beside" >&2
  exit 2
fi
here=$(cd "$(dirname "$0")" && pwd)
source_dir=${EVALBENCH_SOURCE:-$(cd "$here/../../../../../.." && pwd)}
# Absolute, since the supervisors run what job.sh and run.sh name from directories of their own.
mkdir -p "$EVALBENCH_WORK"
work=$(cd "$EVALBENCH_WORK" && pwd)
base=$EVALBENCH_BASE
commit=${EVALBENCH_COMMIT:-$(git -C "$source_dir" rev-parse HEAD)}
port=${EVALBENCH_PGPORT:-55432}
now=${EVALBENCH_NOW:-$(date -u +%Y-%m-%dT00:00:00Z)}
if [ -z "${PGBIN:-}" ]; then
  PGBIN=$(ls -d /usr/lib/postgresql/*/bin | sort -V | tail -n 1)
fi
mkdir -p "$work/bin" "$work/pglog" "$work/sock"
mark() { echo "MARK $(date -u +%FT%TZ) $*"; }
mark "job.sh $mode: source $source_dir at $commit, scale ${EVALBENCH_SCALE:-1}, ten times ${EVALBENCH_TEN_TIMES:-0}, now $now"
# The machine the times are measured on: k8 and k16 hold the reads to their budgets on the node the
# Job runs on, so the log names it.
mark "machine: node ${EVALBENCH_NODE:-unnamed}, $(nproc) CPUs, $(awk -F': *' '/^model name/ { print $2; exit }' /proc/cpuinfo), $(awk '/^MemTotal/ { printf "%.1f GiB", $2 / 1048576 }' /proc/meminfo) of memory"

# The supervisors of Postgres and of the server: the pod's, or two started here, which serve this
# script for as long as it holds their driver lock, so they end once it exits (supervise.sh). Each
# is started without the lock's descriptor, which would hold the lock for as long as it runs.
control=${EVALBENCH_CONTROL:-}
supervisors=()
if [ -z "$control" ]; then
  control=$work/control
  mkdir -p "$control"
  exec {held}>"$control/driver.lock.new"
  flock "$held"
  mv "$control/driver.lock.new" "$control/driver.lock"
  for name in postgres server; do
    "$here/supervise.sh" serve "$control/$name" {held}>&- &
    supervisors+=("$!")
  done
fi
export EVALBENCH_CONTROL=$control

# The server a timed run measures (the header's bench rule): production's 9 CPU and 21Gi, as its
# requests and limits read in millicores and MiB, as its own cgroup's cpu.max and memory.max, and
# as the GOMAXPROCS a Go runtime takes from that CPU limit.
ruled_cpu_m=9000 ruled_memory_mi=21504 ruled_cpu_max="900000 100000" ruled_memory_max=22548578304 ruled_gomaxprocs=9

# The Postgres a timed run measures on (the Postgres comment below says why): production
# Dispatch's settings as its pg_settings read them, each its setting times its unit where it has
# one, but shared_buffers, which runs at 12GB (ruled_shared_buffers, 1572864 8kB pages), the most
# Postgres's 16Gi container holds, below production's 2227456 (about 17.0 GiB).
production_pg_settings=(effective_cache_size=2673099x8kB fsync=on full_page_writes=on jit=on
  max_parallel_workers_per_gather=2 random_page_cost=4 shared_buffers=2227456x8kB
  synchronous_commit=on wal_level=replica work_mem=4096xkB)
ruled_shared_buffers=1572864x8kB

# tally prints the associative array named $1, each value it counts with its count, as
# [value:count,...] in the values' order.
tally() {
  local -n counts=$1
  local value out=""
  while IFS= read -r value; do
    [ -z "$value" ] || out+=",$value:${counts[$value]}"
  done < <(printf '%s\n' "${!counts[@]}" | sort)
  echo "[${out#,}]"
}

# judge_pg_settings <reasons> reads pg_settings' rows on stdin, name|setting|unit as psql -At prints
# them, and prints the settings production_pg_settings names on a RESULT pg_settings line, each as
# the bench's value beside production's, its setting times its unit (unread where no row names
# it). It appends to the array named $1 a reason naming each setting whose value is not the one a
# timed run measures on: production's, but ruled_shared_buffers for shared_buffers.
judge_pg_settings() {
  local -n differ=$1
  local name setting unit entry got want line=""
  local -A bench=()
  while IFS='|' read -r name setting unit; do
    [ -z "$name" ] || bench[$name]=$setting${unit:+x$unit}
  done
  for entry in "${production_pg_settings[@]}"; do
    name=${entry%%=*} want=${entry#*=}
    got=${bench[$name]:-unread}
    line+=" $name=$got/$want"
    [ "$name" != shared_buffers ] || want=$ruled_shared_buffers
    [ "$got" = "$want" ] || differ+=("Postgres's $name is $got, not $want")
  done
  echo "RESULT pg_settings values=bench/production$line ruled_shared_buffers=$ruled_shared_buffers"
}

# shape prints the run's SHAPE line (the header says what it holds and when it reads gating), from
# the readings each start and stop of the server appended to server-starts.tsv (run.sh), the
# head's or the base's arm's in run/ and head mode's main arm's in main/, and from Postgres's
# settings, which it reads from the running Postgres each time and prints before it
# (judge_pg_settings).
shape() {
  local reasons=() resources="" container field value kind first second third word=gating starts=0 stops=0 readings
  local -A got=() gomaxprocs=() cpu_max=() memory_max=() traces=()
  for container in server postgres driver; do
    for field in requests.cpu limits.cpu requests.memory limits.memory; do
      value=none
      if [ -n "${EVALBENCH_PODINFO:-}" ] && [ -r "$EVALBENCH_PODINFO/$container.$field" ]; then
        value=$(<"$EVALBENCH_PODINFO/$container.$field")
      fi
      got[$container.$field]=$value
    done
    resources+=" ${container}=cpu:${got[$container.requests.cpu]}m/${got[$container.limits.cpu]}m,memory:${got[$container.requests.memory]}Mi/${got[$container.limits.memory]}Mi"
  done
  for readings in "$work/run/server-starts.tsv" "$work/main/server-starts.tsv"; do
    [ -r "$readings" ] || continue
    # start <log> <GOMAXPROCS> <cpu.max> <memory.max>, or stop <log> <scheduler traces>.
    while IFS=$'\t' read -r kind _ first second third; do
      case "$kind" in
        start)
          starts=$((starts + 1))
          gomaxprocs[${first:-unread}]=$((${gomaxprocs[${first:-unread}]:-0} + 1))
          cpu_max[${second:-unread}]=$((${cpu_max[${second:-unread}]:-0} + 1))
          memory_max[${third:-unread}]=$((${memory_max[${third:-unread}]:-0} + 1))
          ;;
        stop)
          stops=$((stops + 1))
          traces[${first:-unread}]=$((${traces[${first:-unread}]:-0} + 1))
          ;;
      esac
    done <"$readings"
  done
  if [ -z "${EVALBENCH_GATING_CLASS:-}" ]; then
    reasons+=("no gating class is named")
  elif [ "${EVALBENCH_COMPUTE_CLASS:-}" != "$EVALBENCH_GATING_CLASS" ]; then
    reasons+=("the pod's compute class is not the gating class")
  fi
  if [ "${EVALBENCH_RUNTIME_CLASS:-none}" != none ]; then
    reasons+=("the pod runs under the runtime class $EVALBENCH_RUNTIME_CLASS")
  fi
  case " ${got[server.requests.cpu]} ${got[server.limits.cpu]} ${got[server.requests.memory]} ${got[server.limits.memory]} " in
    *" none "*) reasons+=("the server's requests and limits were not read (EVALBENCH_PODINFO)") ;;
    *)
      if [ "${got[server.requests.cpu]}" != "${got[server.limits.cpu]}" ] || [ "${got[server.requests.memory]}" != "${got[server.limits.memory]}" ]; then
        reasons+=("the server's requests are not its limits")
      fi
      if [ "${got[server.limits.cpu]}" != "$ruled_cpu_m" ] || [ "${got[server.limits.memory]}" != "$ruled_memory_mi" ]; then
        reasons+=("the server's limits are not ${ruled_cpu_m}m and ${ruled_memory_mi}Mi")
      fi
      ;;
  esac
  [ "$starts" -gt 0 ] || reasons+=("no start of the server was read (server-starts.tsv)")
  for value in "${!gomaxprocs[@]}"; do
    [ "$value" = "$ruled_gomaxprocs" ] || reasons+=("${gomaxprocs[$value]} of $starts server starts read GOMAXPROCS $value, not $ruled_gomaxprocs")
  done
  for value in "${!cpu_max[@]}"; do
    [ "$value" = "$ruled_cpu_max" ] || reasons+=("${cpu_max[$value]} of $starts server starts read cpu.max [$value], not [$ruled_cpu_max]")
  done
  for value in "${!memory_max[@]}"; do
    [ "$value" = "$ruled_memory_max" ] || reasons+=("${memory_max[$value]} of $starts server starts read memory.max $value, not $ruled_memory_max")
  done
  for value in "${!traces[@]}"; do
    [ "$value" -ge 1 ] 2>/dev/null || reasons+=("${traces[$value]} of $stops runs of the server printed $value scheduler traces, want at least 1")
  done
  [ "$stops" -eq "$starts" ] || reasons+=("$((starts - stops)) of $starts server starts were read to no stop")
  judge_pg_settings reasons < <(psql "postgres://postgres@127.0.0.1:$port/postgres" -At -c \
    "select name, setting, unit from pg_settings where name = any (string_to_array('${production_pg_settings[*]%%=*}', ' '))")
  [ "${#reasons[@]}" -eq 0 ] || word=record
  echo "SHAPE $word instance_type=unread node=${EVALBENCH_NODE:-unnamed} compute_class=${EVALBENCH_COMPUTE_CLASS:-none}" \
    "gating_class=${EVALBENCH_GATING_CLASS:-none} runtime_class=${EVALBENCH_RUNTIME_CLASS:-none} server_starts=$starts" \
    "server_gomaxprocs=$(tally gomaxprocs) server_cpu_max=$(tally cpu_max) server_memory_max=$(tally memory_max)" \
    "server_schedtraces=$(tally traces) machine_cpus=$(grep -c '^processor' /proc/cpuinfo)" \
    "machine_memory_gib=$(awk '/^MemTotal/ { printf "%.1f", $2 / 1048576 }' /proc/meminfo)" \
    "cpu_model=\"$(awk -F': *' '/^model name/ { print $2; exit }' /proc/cpuinfo)\"$resources" \
    "postgres_cgroup=[$(cat "$control/postgres/container" 2>/dev/null || echo unread)]" \
    "reasons=\"$(IFS=';'; echo "${reasons[*]:-none}")\""
}

# Postgres, its data on the run's own volume, runs production Dispatch's settings
# (production_pg_settings, above, as production's pg_settings read them), since the plan a read
# gets and whether its pages come from memory or from disk follow from them. Each equals
# production's but shared_buffers, which is 12GB, the most Postgres's 16Gi container holds
# (render-job.py refuses a smaller one), below production's about 17.0 GiB: at 1GB the bench read
# from disk pages production's cache serves.
# effective_cache_size is production's own, which allocates no memory and only steers the plans;
# work_mem, random_page_cost, max_parallel_workers_per_gather and jit (on) are Postgres's
# defaults, which production runs too; and wal_level is replica, as production's, which
# max_wal_senders 0 still allows. No session the bench times or explains runs with that jit: every
# connection Dispatch opens sends jit = off at its start (store's sessionSettings), and so does
# each connection measure opens, its pool (store.Open) and its explainer's (store.ConnConfig), so
# no statement it times or explains pays for JIT compiling, as none of production's reads does.
# pg_stat_statements is the instrument (track_utility off, so a transaction's begin and commit are
# not statements of their own, and track_planning on, so a statement's planning counts in its
# database time), and the jsonlog file holds each statement the instrument turns the log on for,
# with its query id and parameters. Its timestamps are in UTC (log_timezone), the zone the
# instrument reads them in: Go reads a zone abbreviation it does not know at offset 0, so a log in
# another zone would shift each statement away from the read it ran in (capture.go's
# readStatementLog, over legionbench's ScanExecutions). The migration and the load run with fsync,
# full-page writes and synchronous commit off (postgresql.auto.conf, which a reload reads), which
# only speeds them; the measurement runs with all three back on, equal to production, since the
# writes it times (a stale cut's first paint, a move's refold) wait on them. Each SHAPE line, the
# first once durability is back on and before the measurement, reads the ten settings from
# pg_settings, prints them beside production's on a RESULT pg_settings line and reads record where
# one is not the bench's (judge_pg_settings). Each pg_ctl runs under Postgres's supervisor, so the
# postmaster it starts runs in Postgres's container. The trap is set before Postgres starts, so
# every exit from here on stops it, and then the supervisors started here.
pg_ctl() {
  local code=0
  "$here/supervise.sh" exec "$control/postgres" "$work/pg-ctl.log" "$PGBIN/pg_ctl" --pgdata "$work/pg" "$@" || code=$?
  if [ "$code" -ne 0 ]; then
    echo "job.sh: pg_ctl ${*: -1} exited $code; the end of $work/pg-ctl.log:"
    tail -n 20 "$work/pg-ctl.log" || true
  fi
  return "$code"
}
stop_postgres() {
  pg_ctl --wait --mode fast stop >/dev/null 2>&1 || true
  if [ "${#supervisors[@]}" -gt 0 ]; then
    exec {held}>&-
    wait "${supervisors[@]}" || true
  fi
}
trap stop_postgres EXIT
"$PGBIN/initdb" --pgdata "$work/pg" --username postgres --auth=trust --encoding=UTF8 --no-sync >"$work/initdb.log"
pg_ctl --log "$work/pg-server.log" --wait --timeout 300 --options "-p $port -k $work/sock \
  -c listen_addresses=127.0.0.1 -c max_connections=200 -c shared_buffers=${EVALBENCH_SHARED_BUFFERS:-12GB} \
  -c effective_cache_size=${EVALBENCH_EFFECTIVE_CACHE_SIZE:-21384792kB} \
  -c shared_preload_libraries=pg_stat_statements -c pg_stat_statements.track=top -c pg_stat_statements.track_utility=off \
  -c pg_stat_statements.track_planning=on \
  -c compute_query_id=on -c logging_collector=on -c log_destination=jsonlog -c log_directory=$work/pglog \
  -c log_filename=postgres.log -c log_rotation_age=0 -c log_rotation_size=0 -c log_timezone=UTC \
  -c wal_level=replica -c max_wal_senders=0 \
  -c max_wal_size=4GB -c huge_pages=off -c dynamic_shared_memory_type=mmap" start
psql "postgres://postgres@127.0.0.1:$port/postgres" -Atc 'select version()'
# durability sets fsync, full_page_writes and synchronous_commit on or off and prints them, each
# ALTER SYSTEM a statement of its own, since none runs in a transaction block.
durability() {
  local change=(-c "alter system set fsync = off" -c "alter system set full_page_writes = off" -c "alter system set synchronous_commit = off")
  if [ "$1" = on ]; then
    change=(-c "alter system reset fsync" -c "alter system reset full_page_writes" -c "alter system reset synchronous_commit")
  fi
  psql "postgres://postgres@127.0.0.1:$port/postgres" -Atq "${change[@]}" -c "select pg_reload_conf()"
  if [ "$1" = on ]; then
    psql "postgres://postgres@127.0.0.1:$port/postgres" -Atq -c "checkpoint"
  fi
  mark "durability $1: $(psql "postgres://postgres@127.0.0.1:$port/postgres" -At -c "select string_agg(name || '=' || setting, ' ' order by name) from pg_settings where name in ('fsync', 'full_page_writes', 'synchronous_commit')")"
}

# The generator and the instrument are this head's in every arm; the server is the arm's: this
# head's, or the base's, which base mode measures and head mode's main arm sets the Delivery group
# beside, built from a tree of the base. Every build is made before the first measurement.
cd "$source_dir/packages/envoy"
go build -o "$work/bin/evalbench" ./internal/dispatch/evals/evalbench/cmd
go build -o "$work/bin/measure" ./internal/dispatch/evals/evalbench/measure
base_source=${EVALBENCH_BASE_SOURCE:-$work/base-src}
if [ -z "${EVALBENCH_BASE_SOURCE:-}" ]; then
  git -C "$source_dir" worktree add --detach "$base_source" "$base"
fi
# build_server <tree> <commit> <binary> builds envoy-dispatch from the tree, stamped with the commit
# the tree is (run.sh's header says why).
build_server() {
  (cd "$1/packages/envoy" && go build -ldflags "-X main.buildCommit=$2" -o "$3" ./cmd/dispatch)
  mark "built envoy-dispatch at $2"
}
base_bin=$work/bin/envoy-dispatch-base
build_server "$base_source" "$base" "$base_bin"
server_bin=$base_bin server_source=$base_source stamp=$base
load_flags=(-base)
if [ "$mode" = head ]; then
  server_bin=$work/bin/envoy-dispatch server_source=$source_dir stamp=$commit
  load_flags=()
  build_server "$server_source" "$stamp" "$server_bin"
fi
mark "built the generator, the instrument and envoy-dispatch"

export EVALBENCH_MEASURE=$work/bin/measure EVALBENCH_PG_LOG=$work/pglog/postgres.json EVALBENCH_NOW=$now
EVALBENCH_PG_RESTART=$(printf '%q ' "$here/supervise.sh" exec "$control/postgres" "$work/pg-ctl.log" "$PGBIN/pg_ctl" \
  --pgdata "$work/pg" --log "$work/pg-server.log" --wait --timeout 300 --mode fast restart)
export EVALBENCH_PG_RESTART
# sizes prints the size of the database at the URL $1 and its largest tables', $2 naming when.
sizes() {
  psql "$1" -Atc "
    select 'RESULT size when=$2 database=' || pg_size_pretty(pg_database_size(current_database()));
    select 'RESULT size when=$2 ' || case relkind when 'i' then 'index' else 'table' end || '=' || relname || ' rows_estimate=' || reltuples::bigint || ' total=' || pg_size_pretty(pg_total_relation_size(oid))
    from pg_class where (relkind = 'r' and relname in ('events', 'issues', 'delivery_run_jobs', 'eval_readings', 'eval_days', 'issue_facts', 'session_titles'))
      or (relkind = 'i' and relname in ('delivery_run_jobs_failed', 'delivery_run_jobs_named'))
    order by relname"
}
# ready_database <when> <database> <envoy-dispatch> <commit> [generator flag...] readies a database
# of its own for one arm, whose server-starts.tsv, server home and logs are EVALBENCH_WORK's, and
# names it in database_url: created, migrated by the arm's server, loaded by the generator at the
# scale, the seed, -now and the rate (-ten-times) of the run, its day rows built by the commit and
# with the flags given (-base for a database the base's server migrated, which the generator loads
# in the mode the base's catalog reads: the header's main arm), and its sizes printed as when.
# The migration and the load run with durability off, and the measurement with it on.
ready_database() {
  local when=$1 name=$2 server=$3 built_by=$4
  local -a flags=("${@:5}")
  [ "${EVALBENCH_TEN_TIMES:-0}" != 1 ] || flags+=(-ten-times)
  database_url="postgres://postgres@127.0.0.1:$port/$name?sslmode=disable"
  mkdir -p "$EVALBENCH_WORK"
  # Each start and stop of the server appends its readings here (run.sh), which shape judges.
  : >"$EVALBENCH_WORK/server-starts.tsv"
  psql "postgres://postgres@127.0.0.1:$port/postgres" -Atc "create database $name"
  durability off
  "$here/run.sh" migrate "$database_url" "$server"
  mark "migrated $name by the server at $built_by"
  "$work/bin/evalbench" -database "$database_url" -built-by "$built_by" -seed "${EVALBENCH_SEED:-2916}" \
    -scale "${EVALBENCH_SCALE:-1}" -now "$now" "${flags[@]}"
  sizes "$database_url" "$when"
  durability on
  mark "loaded $name"
}
# arm <head|main> <catch-up|paint|after-runs> [run] runs one of run.sh's phases (its header) for
# one of head mode's arms: the head's, on its database with its server, under run/ and with its
# checkout; or the main arm's, on main's database with main's server, under main/ and with the tree
# of the base, with no information round after a Postgres restart, which no judgement reads.
arm() {
  local which=$1 phase=$2
  shift 2
  if [ "$which" = head ]; then
    EVALBENCH_WORK=$work/run EVALBENCH_SOURCE=$server_source "$here/run.sh" "$phase" "$arm_url" "$server_bin" head "$@"
  else
    EVALBENCH_WORK=$work/main EVALBENCH_SOURCE=$base_source EVALBENCH_PG_RESTART='' \
      "$here/run.sh" "$phase" "$main_url" "$base_bin" base-delivery "$@"
  fi
}
export EVALBENCH_WORK=$work/run EVALBENCH_SOURCE=$server_source
ready_database loaded evalbench "$server_bin" "$stamp" "${load_flags[@]}"
# The database this head's or the base's arm measures; ready_database names the next one it readies
# in database_url.
arm_url=$database_url
shape
status=0
if [ "$mode" = head ]; then
  # The head's paint runs alternate with the main arm's (the header). The head's consumers catch up
  # on its database; then main's database is readied beside it, migrated by main's server and loaded
  # with the same history in the mode main's catalog reads, and main's consumers catch up. An arm
  # whose consumers did not catch up paints no run, as run.sh's measure paints none then. Then run n
  # of the head's first paint and run n of main's Delivery group, for n from 1 to
  # EVALBENCH_PAINT_RUNS (8 by default), each after a MARK line that names it. Main's runs are
  # summarised and its database dropped before the head's runs are summarised, so the head's
  # information round after a Postgres restart, and the failure day below, run on a Postgres that
  # holds the head's database alone.
  caught_up=()
  if arm head catch-up; then
    caught_up+=(head)
  else
    status=$?
  fi
  export EVALBENCH_WORK=$work/main EVALBENCH_SOURCE=$base_source
  ready_database main-loaded evalbench_main "$base_bin" "$base" -base
  main_url=$database_url
  export EVALBENCH_WORK=$work/run EVALBENCH_SOURCE=$server_source
  if arm main catch-up; then
    caught_up+=(main)
  else
    status=$?
  fi
  paint_runs=${EVALBENCH_PAINT_RUNS:-8} order=""
  for n in $(seq 1 "$paint_runs"); do
    for which in "${caught_up[@]}"; do
      mark "k3 delivery run $n arm $which"
      arm "$which" paint "$n" || status=$?
      order+=",$which-$n"
    done
  done
  order=${order#,}
  echo "RESULT k3 delivery-order runs=$paint_runs order=${order:-none} node=${EVALBENCH_NODE:-unnamed}"
  case " ${caught_up[*]} " in *" main "*) arm main after-runs || status=$? ;; esac
  sizes "$main_url" main-measured
  psql "postgres://postgres@127.0.0.1:$port/postgres" -Atc 'drop database evalbench_main with (force)'
  case " ${caught_up[*]} " in *" head "*) arm head after-runs || status=$? ;; esac
else
  "$here/run.sh" measure "$arm_url" "$server_bin" "$mode" || status=$?
fi
sizes "$arm_url" measured
failure_day=${EVALBENCH_FAILURE_DAY:-7}
if [ "$failure_day" != 0 ]; then
  # The failure day on top of the history just measured, at its scale and from its seed, and the
  # Delivery page's first paint over it: the same windows, one database, before and after the day.
  failure_mode=failure-day
  if [ "$mode" = base ]; then
    failure_mode=base-failure-day
  fi
  if "$work/bin/evalbench" -database "$arm_url" -seed "${EVALBENCH_SEED:-2916}" -scale "${EVALBENCH_SCALE:-1}" \
    -now "$now" -failure-day "$failure_day" -failure-day-runs "${EVALBENCH_FAILURE_DAY_RUNS:-36}" \
    -failure-day-jobs "${EVALBENCH_FAILURE_DAY_JOBS:-45}"; then
    mark "added the failure day"
    "$here/run.sh" measure "$arm_url" "$server_bin" "$failure_mode" || status=$?
    sizes "$arm_url" failure-day
  else
    echo "FAIL job.sh: the failure day was not added, so the timeline over it is not measured"
    status=1
  fi
fi
if [ "$mode" = head ]; then
  # k3's judgement of the head's Delivery reads beside main's (the header).
  "$work/bin/measure" compare -runs "${EVALBENCH_PAINT_RUNS:-8}" -runs-file "$work/run/paint-runs.jsonl" \
    -main-runs-file "$work/main/paint-runs.jsonl" -base "$base" -node "${EVALBENCH_NODE:-unnamed}" || status=1
fi
shape
mark "job.sh $mode exits $status"
exit "$status"
