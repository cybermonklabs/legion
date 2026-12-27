#!/usr/bin/env bash
# measure.sh: times the edit and the creation of a document on two trees of this repository, in turns, on one machine and one
# PostgreSQL 18.7 of its own (write_costs_test.go beside this file). It changes no file of either tree.
#
# In a legion-remote-test --script run, ours is the tree at --ref and main is the one at --second-ref.
#
# usage: measure.sh [variable=value]...     the variables below; that run passes arguments and no environment
#
# MEASURE_OURS, MEASURE_MAIN   the two trees, where they are others
# MEASURE_BINARIES             a directory that holds main.test and ours.test, built before
# MEASURE_BUILD_ONLY           where set, build into MEASURE_BINARIES and stop
# MEASURE_PG_BIN               the bin/ of a PostgreSQL 18.7; unset, the archive that bazel/postgres pins
# MEASURE_ROUNDS               rounds with statistics (default 3); each round runs both trees
# MEASURE_NEVER_ROUNDS         rounds without the ANALYZE (default 1)
# MEASURE_CASES                the cases of a round
# MEASURE_STATS_CASES          the cases whose last write is read from the statistics views; empty for none
# MEASURE_LOG_CASES            the cases whose last write is logged statement by statement; empty for none
set -euo pipefail
for setting in "$@"; do
  [[ $setting =~ ^MEASURE_[A-Z_]+= ]] || { echo "measure.sh: $setting is no MEASURE_ variable=value" >&2; exit 64; }
  export "${setting?}"
done

here=$(cd "$(dirname "$0")" && pwd)
ours=${MEASURE_OURS:-${GITHUB_WORKSPACE:-$PWD}}
main=${MEASURE_MAIN:-${RT_SECOND_ROOT:?measure.sh: neither MEASURE_MAIN nor RT_SECOND_ROOT names the tree of main}}
rounds=${MEASURE_ROUNDS:-3}
never_rounds=${MEASURE_NEVER_ROUNDS:-1}
read -ra cases <<<"${MEASURE_CASES:-edit-75-blocks-58kb edit-1000-blocks-809kb edit-1000-blocks-1000-issues create-1000-blocks-809kb create-1000-blocks create-169-blocks}"
read -ra log_cases <<<"${MEASURE_LOG_CASES-edit-1000-blocks-809kb create-1000-blocks-809kb edit-1000-blocks-1000-issues}"
read -ra stats_cases <<<"${MEASURE_STATS_CASES-edit-1000-blocks-809kb create-1000-blocks-809kb}"

work=$(mktemp -d)
server=""
stop_server() {
  [ -n "$server" ] || return 0
  kill -INT "$server" 2>/dev/null || true
  wait "$server" 2>/dev/null || true
  server=""
}
trap 'stop_server; rm -rf "$work"' EXIT
say() { printf 'measure.sh: %s %s\n' "$(date -u +%H:%M:%S)" "$*"; }

export GOWORK=off
binaries=${MEASURE_BINARIES:-$work/binaries}
mkdir -p "$binaries"
for tree in main ours; do
  [ ! -x "$binaries/$tree.test" ] || continue
  envoy=${!tree}/packages/envoy
  printf '{"Replace":{"%s":"%s"}}\n' "$envoy/internal/dispatch/api/write_costs_test.go" "$here/write_costs_test.go" >"$work/overlay.json"
  say "build $tree"
  (cd "$envoy" && go test -c -overlay="$work/overlay.json" -o "$binaries/$tree.test" ./internal/dispatch/api)
done
[ -z "${MEASURE_BUILD_ONLY:-}" ] || exit 0

pins=$ours/bazel/postgres/extensions.bzl
pinned() { # pinned <field>: a value of the x86_64 archives
  sed -n '/^    "x86_64": struct(/,/^    ),/p' "$pins" | sed -nE "s/^ +$1 = \"(.*)\",$/\1/p"
}
fetch() { # fetch <url> <sha256> <file>
  curl -fsSL --retry 5 --retry-all-errors -o "$3" "$1"
  echo "$2  $3" | sha256sum -c --quiet
}
if [ -n "${MEASURE_PG_BIN:-}" ]; then
  bin=$MEASURE_PG_BIN
else
  pg=$work/pg
  mkdir -p "$pg" "$work/deb"
  fetch https://github.com/theseus-rs/postgresql-binaries/releases/download/18.7.0/postgresql-18.7.0-x86_64-unknown-linux-gnu.tar.gz \
    "$(pinned postgresql_sha256)" "$work/pg.tar.gz"
  tar -xzf "$work/pg.tar.gz" -C "$pg" --strip-components=1
  pool=https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p
  glibc=https://archive.ubuntu.com/ubuntu/pool
  fetch "$pool/pgvector/postgresql-18-pgvector_0.8.7-2.pgdg24.04%2B1_amd64.deb" "$(pinned pgvector_sha256)" "$work/vector.deb"
  fetch "$pool/pg-textsearch/postgresql-18-pg-textsearch_1.5.1-3.pgdg24.04%2B2_amd64.deb" "$(pinned pg_textsearch_sha256)" "$work/textsearch.deb"
  fetch "$glibc/universe/g/glibc/locales-all_2.39-0ubuntu8_amd64.deb" "$(pinned locales_sha256)" "$work/locales.deb"
  fetch "$glibc/main/g/glibc/libc-bin_2.39-0ubuntu8_amd64.deb" "$(pinned libc_bin_sha256)" "$work/libc-bin.deb"
  for deb in vector textsearch locales libc-bin; do dpkg-deb -x "$work/$deb.deb" "$work/deb"; done
  cp -a "$work/deb/usr/lib/postgresql/18/lib/." "$pg/lib/"
  cp -a "$work/deb/usr/share/postgresql/18/extension/." "$pg/share/extension/"
  export LOCPATH=$work/deb/usr/lib/locale
  for name in C en_US; do
    for alias in UTF-8 UTF8; do cp -a "$LOCPATH/$name.utf8" "$LOCPATH/$name.$alias"; done
  done
  bin=$pg/bin
fi
"$bin/postgres" --version

port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
export TZ=UTC PGPASSWORD=ci
echo ci >"$work/password"
"$bin/initdb" -D "$work/data" -U postgres --pwfile="$work/password" --auth-local=trust --auth-host=scram-sha-256 \
  -c scram_iterations=1 -E UTF8 --locale=en_US.utf8 --no-sync --no-instructions >"$work/initdb.log" 2>&1 ||
  { cat "$work/initdb.log"; exit 1; }
# start_server <preloaded libraries> [setting]...: the settings of bazel/postgres/pg_server.sh, with autovacuum off.
start_server() {
  local libraries=$1
  shift
  "$bin/postgres" -D "$work/data" -p "$port" -c listen_addresses=127.0.0.1 -c unix_socket_directories= \
    -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1255 -c max_prepared_transactions=10 \
    -c shared_preload_libraries="$libraries" -c pg_textsearch.compress_segments=off -c autovacuum=off "$@" >>"$work/postgres.log" 2>&1 &
  server=$!
  for _ in $(seq 100); do
    psql -X -h 127.0.0.1 -p "$port" -U postgres -d postgres -Atc 'select 1' >/dev/null 2>&1 && return 0
    sleep 0.3
  done
  tail -n 30 "$work/postgres.log"
  exit 1
}
admin() { psql -X -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$port" -U postgres -d template1 -Atq "$@"; }

start_server pg_textsearch
admin <<'SQL'
create extension vector;
create extension pg_textsearch;
create schema stats;
create extension pg_stat_statements schema stats;
create role measured login createdb createrole password 'ci';
grant pg_signal_backend, pg_monitor to measured;
grant set on parameter session_replication_role to measured;
grant usage on schema pg_toast, stats to measured;
grant alter system on parameter log_min_duration_statement, log_parameter_max_length to measured;
grant execute on function pg_reload_conf() to measured;
SQL
admin -c "select 'server ' || current_setting('server_version') || ', autovacuum ' || current_setting('autovacuum')
  || ', shared_buffers ' || current_setting('shared_buffers') || ', locale ' || datcollate from pg_database where datname = 'template1'"
say "$(nproc) CPUs, GOMAXPROCS ${GOMAXPROCS:-unset}, load $(cut -d' ' -f1-3 /proc/loadavg), $(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2)"

results=$work/results.jsonl
: >"$results"
failed=0
# measure <tree> <round> <case> <once|never> [variable=value]...
measure() {
  local tree=$1 round=$2 name=$3 analyze=$4 variants=as-built log=$work/$1-$2-$3-$4.log
  shift 4
  [ "$tree" = main ] || variants=as-built,without-row-security
  say "$tree, round $round, $name, analyze $analyze${*:+, $*}, load $(cut -d' ' -f1 /proc/loadavg)"
  (
    cd "${!tree}/packages/envoy/internal/dispatch/api"
    env -u DISPATCH_TEST_DATABASE_URL_FROM -u LEGION_TEST_PG_DSN "$@" \
      DISPATCH_TEST_DATABASE_URL="postgres://measured:ci@127.0.0.1:$port/postgres?sslmode=disable" \
      DISPATCH_WRITE_COSTS="$name" DISPATCH_WRITE_COSTS_VARIANTS="$variants" DISPATCH_WRITE_COSTS_ANALYZE="$analyze" \
      "$binaries/$tree.test" -test.run='^TestOrdinaryWriteCosts$' -test.count=1 -test.v -test.timeout=40m
  ) >"$log" 2>&1 || true
  if ! grep -q '^--- PASS: TestOrdinaryWriteCosts ' "$log"; then
    failed=1
    say "$tree, $name did not pass:"
    grep -vE '^time=|^\{' "$log" | tail -n 40 | cut -c1-600
  fi
  grep '^{"' "$log" | sed "s/^{/{\"tree\":\"$tree\",\"round\":\"$round\",/" | tee -a "$results" | grep -v '"view":' | cut -c1-900 || true
  grep -h 'SLOW ' "$log" | sed "s/^.*SLOW/SLOW $tree $name $analyze/" | cut -c1-420 >>"$work/slow.txt" || true
}

for round in $(seq "$rounds"); do
  order=(main ours)
  [ $((round % 2)) = 1 ] || order=(ours main)
  for name in "${cases[@]}"; do
    for tree in "${order[@]}"; do measure "$tree" "$round" "$name" once; done
  done
done
for round in $(seq "$never_rounds"); do
  for name in "${cases[@]}"; do
    for tree in main ours; do measure "$tree" "never-$round" "$name" never; done
  done
done
for name in "${log_cases[@]}"; do
  for tree in main ours; do
    size=$(stat -c %s "$work/postgres.log")
    measure "$tree" log "$name" once DISPATCH_WRITE_COSTS_LOG=1
    tail -c "+$((size + 1))" "$work/postgres.log" >"$work/statements-$tree-$name.log"
  done
done
if [ "${#stats_cases[@]}" != 0 ]; then
  stop_server
  start_server pg_stat_statements,pg_textsearch -c track_functions=all -c pg_stat_statements.track=all -c pg_stat_statements.max=20000
  for name in "${stats_cases[@]}"; do
    for tree in main ours; do measure "$tree" stats "$name" once DISPATCH_WRITE_COSTS_STATS=1; done
  done
fi

python3 - "$results" "$work/slow.txt" "$work"/statements-*.log <<'PY'
import collections, json, os, re, statistics, sys

lines = [json.loads(line) for line in open(sys.argv[1])]
runs = collections.defaultdict(lambda: collections.defaultdict(list))
for line in lines:
    if "repeat" in line and line["round"] not in ("stats", "log"):
        runs[(line["case"], line["analyze"], line["tree"], line["variant"])][line["round"]].append(line)
print("\n== whole request and time in SQL, median in ms over every edit, and the median of each round")
for key, rounds in sorted(runs.items()):
    every = [line for round in rounds.values() for line in round]
    print("%-30s analyze %-5s %-4s %-21s request %8.1f  sql %8.1f  statements %4d  edits %2d  rounds %s" % (
        *key, statistics.median(line["elapsed_ms"] for line in every), statistics.median(line["statements_ms"] for line in every),
        statistics.median(line["statements"] for line in every), len(every),
        " ".join("%.1f" % statistics.median(line["elapsed_ms"] for line in round) for _, round in sorted(rounds.items()))))
for view, wanted in (("functions", 16), ("statements", 24), ("tables", 40)):
    for line in lines:
        if line.get("view") != view:
            continue
        counts = line["counts"] or []
        if view == "tables":
            counts = [c for c in counts if c["counters"]["inserted"] or c["counters"]["updated"] or c["counters"]["deleted"]]
        if view == "functions":
            counts = sorted(counts, key=lambda c: -c["counters"]["self_ms"])
        print("\n== %s of one write: %s, %s, %s" % (view, line["tree"], line["case"], line["variant"]))
        for count in counts[:wanted]:
            print("  ", " ".join("%s=%s" % (k, round(v, 2)) for k, v in sorted(count["counters"].items()) if v), "|", count["name"][:330])
def logged(path):
    """The statements of the logged write by variant: text -> [times sent, parse, bind and execute in ms]."""
    entry = re.compile(r"^\d{4}-\d\d-\d\d [\d:.]+ \S+ \[\d+\] (\w+):  ")
    took = re.compile(r"duration: ([\d.]+) ms  (parse|bind|execute|statement)[^:]*: (.*)", re.S)
    entries, variant, found = [], None, {}
    for line in open(path, errors="replace"):
        if entry.match(line):
            entries.append(line)
        elif entries and line.startswith("\t"):
            entries[-1] += line
    for one in entries:
        match = took.search(one)
        if not match:
            continue
        text = " ".join(match[3].split())
        if "write costs: the logged write begins: " in text:
            variant = found.setdefault(text.split("begins: ")[1].strip("'").split()[1], {})
        elif "write costs: the logged write ends" in text:
            variant = None
        elif variant is not None:
            sent = variant.setdefault(text, [0, 0.0, 0.0, 0.0])
            step = {"parse": 1, "bind": 2}.get(match[2], 3)
            sent[step] += float(match[1])
            sent[0] += step == 3
    return found


lists = {os.path.basename(path)[len("statements-"):-len(".log")]: logged(path) for path in sys.argv[3:]}
for name, variants in sorted(lists.items()):
    tree, case = name.split("-", 1)
    on_main = lists.get("main-" + case, {}).get("as-built", {})
    for variant, sent in variants.items():
        total = sum(sum(times[1:]) for times in sent.values())
        print("\n== every statement of one write: %s, %s, %s: %d sent, %.1f ms" % (tree, case, variant, sum(t[0] for t in sent.values()), total))
        for text, times in sorted(sent.items(), key=lambda item: -sum(item[1][1:])):
            ms = sum(times[1:])
            if ms >= 1 or tree != "main" and text not in on_main:
                print("%8.2f ms = parse %.2f + bind %.2f + execute %.2f  x%d  %s %s" % (
                    ms, *times[1:], times[0], "" if tree == "main" or text in on_main else "NOT ON MAIN", text[:300]))
print("\n== statements over 5 ms, by count")
try:
    slow = collections.defaultdict(list)
    for line in open(sys.argv[2]):
        _, tree, case, analyze, ms, _, text = line.rstrip("\n").split(None, 6)
        slow[(case, analyze, tree, text[:260])].append(float(ms))
    for (case, analyze, tree, text), took in sorted(slow.items(), key=lambda item: (item[0][:3], -statistics.median(item[1]))):
        print("%-30s %-5s %-4s x%-3d median %7.1f  %s" % (case, analyze, tree, len(took), statistics.median(took), text))
except FileNotFoundError:
    print("none")
PY
exit "$failed"
