#!/usr/bin/env bash
# Runs the tests of one part of internal/dispatch/api, the top-level tests TRIAL_TESTS_FILE names
# (one a line), three times on each server, interleaved, real first: the Job's PostgreSQL service,
# the pinned pgvector-textsearch image that every API part runs on, and pgmem with pg_textsearch
# (build-pgmem.sh), whose snapshots and forks every storetest opener takes in place of the
# server's templates and per-test clones when DISPATCH_TEST_PGMEM names the binary
# (storetest/pgmem.go). One race test binary, built once, runs all six, as the part runs it
# (race = "on", -test.run of the names anchored, ^(A|B|...)$).
#
# Each run is one go test -json report (test2json -t), with its wall, the CPU of its process tree
# (the test binary, and pgmem, its child) and the CPU of the pod's sandbox, read from
# /sys/fs/cgroup/cpu.stat: under gVisor that is the sandbox's, so it holds the PostgreSQL
# service's CPU too. Before each real run the server's shared templates are dropped, so each real
# run makes Open's template as the part does on the fresh server CI gives it; pgmem makes its
# snapshot in every run too.
set -uo pipefail
trial=$(cd "$(dirname "$0")" && pwd)
root=${RT_ROOT:-$(cd "$trial/.." && pwd)}
out=${TRIAL_OUT:-/work/trial}
pgmem_bin=${PGMEM_BIN:-/work/pgmem/pgmem-pg_textsearch}
runs=${TRIAL_RUNS:-3}
pkg=github.com/sjawhar/envoy/internal/dispatch/api
mkdir -p "$out"
stamp() { echo "pgmem-trial: $(date -u +%H:%M:%SZ) $*"; }
# The CPU microseconds of the cgroup this container reads, cgroup v2 or v1, as the runner's sampler
# reads it: the sandbox's under gVisor.
cpu_usec() {
	if [[ -r /sys/fs/cgroup/cpu.stat ]]; then
		awk '$1 == "usage_usec" {print $2}' /sys/fs/cgroup/cpu.stat
	elif [[ -r /sys/fs/cgroup/cpuacct/cpuacct.usage ]]; then
		echo $(($(cat /sys/fs/cgroup/cpuacct/cpuacct.usage) / 1000))
	else
		echo 0
	fi
}
stamp "CPU source: $(ls /sys/fs/cgroup/cpu.stat /sys/fs/cgroup/cpuacct/cpuacct.usage 2>/dev/null | head -n 1), now $(cpu_usec) us; /sys/fs/cgroup holds: $(ls /sys/fs/cgroup 2>&1 | head -n 12 | tr '\n' ' ')"
# The test binary stays out of $out, which the Job stores as its artifacts.
testbin=/work/trialbin/api.test
mkdir -p /work/trialbin

tests_file=${TRIAL_TESTS_FILE:?"TRIAL_TESTS_FILE must name the file of the top-level tests of the part, one a line"}
tests=$(awk 'NF {print $1}' "$tests_file" | paste -sd '|' -) || exit 1
if [[ -z $tests ]]; then
	stamp "$tests_file names no test"
	exit 1
fi
run_re="^($tests)\$"
# Linux refuses one argument longer than MAX_ARG_STRLEN, 32 pages (131072 bytes).
if ((${#run_re} >= 131072)); then
	stamp "the -test.run of $tests_file is ${#run_re} bytes, past the 131072 one argument can hold"
	exit 1
fi
cp "$tests_file" "$out/tests.txt"
stamp "the part's tests: $(grep -c . "$out/tests.txt") from $tests_file, one -test.run of ${#run_re} bytes"
real_url=$DISPATCH_TEST_DATABASE_URL
stamp "real server: $(psql "$real_url" -XAtc "select version() || ', shared_preload_libraries ' || current_setting('shared_preload_libraries') || ', shared_buffers ' || current_setting('shared_buffers') || ', pg_textsearch.compress_segments ' || current_setting('pg_textsearch.compress_segments')")"

cd "$root/packages/envoy" || exit 1
began=$SECONDS
if ! go test -c -race -o "$testbin" ./internal/dispatch/api >"$out/build.log" 2>&1; then
	stamp "the race test binary did not build:"
	tail -n 60 "$out/build.log"
	exit 1
fi
stamp "race test binary built in $((SECONDS - began)) s"

# gVisor's /proc/stat counts the CPU of every task of the sandbox, the services' included: user,
# nice, system, irq and softirq, in USER_HZ (100 a second) ticks, read as milliseconds.
proc_ms() { awk '$1 == "cpu" {print ($2 + $3 + $4 + $7 + $8) * 10}' /proc/stat; }
idle0=$(cpu_usec) idlep0=$(proc_ms)
sleep 20
idle1=$(cpu_usec) idlep1=$(proc_ms)
stamp "idle: in 20 s before the runs the sandbox used $(((idle1 - idle0) / 1000)) ms of CPU by its cgroup, $((idlep1 - idlep0)) ms by /proc/stat"

one() {
	local side=$1 i=$2
	local -a env=()
	if [[ $side == pgmem ]]; then
		# The real server is out of reach in a pgmem run, so a path that still reached it fails.
		# The broker's and the e2e rig's database variables are unset, so a test that reads one skips
		# where the real server's run reaches it, and the record names it.
		env=(-u BROKER_TEST_DATABASE_URL -u LEGION_TEST_PG_DSN -u LEGION_E2E_PG_DSN
			DISPATCH_TEST_PGMEM="$pgmem_bin" DISPATCH_TEST_PGMEM_LOG="$out/pgmem-$i.server.log"
			DISPATCH_TEST_DATABASE_URL='postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=2')
	else
		psql "$real_url" -XAtc "select format('drop database %I with (force)', datname) from pg_database where datname like 'dispatch\_shared\_v1\_%'" |
			psql "$real_url" -X -q -v ON_ERROR_STOP=1 >/dev/null
	fi
	local c0 c1 p0 p1 t0 t1 rc
	c0=$(cpu_usec) p0=$(proc_ms)
	t0=$(date +%s.%N)
	local TIMEFORMAT='%R %U %S'
	{ time (cd "$root/packages/envoy/internal/dispatch/api" && env "${env[@]}" go tool test2json -t -p "$pkg" \
		"$testbin" -test.v=test2json -test.run "$run_re" -test.count=1 -test.timeout=40m \
		>"$out/$side-$i.jsonl" 2>"$out/$side-$i.stderr"); } 2>"$out/$side-$i.time"
	rc=$?
	t1=$(date +%s.%N)
	c1=$(cpu_usec) p1=$(proc_ms)
	read -r _ tree_user tree_sys <"$out/$side-$i.time"
	echo "$side $i $rc $(awk -v a="$t0" -v b="$t1" 'BEGIN { printf "%.2f", b - a }') $(((c1 - c0) / 1000)) $(awk -v u="$tree_user" -v s="$tree_sys" 'BEGIN { printf "%.0f", (u + s) * 1000 }') $((p1 - p0))" >>"$out/runs.tsv"
	stamp "$side run $i: $(tail -n 1 "$out/runs.tsv" | awk '{printf "exit %s, %s s wall, %s ms cgroup CPU, %s ms process-tree CPU, %s ms /proc/stat CPU", $3, $4, $5, $6, $7}')"
	grep -o '"Output":"storetest: [^"]*' "$out/$side-$i.jsonl" | cut -c11- | head -n 5
	grep -h '^storetest: ' "$out/$side-$i.stderr" | head -n 5
}

: >"$out/runs.tsv"
for i in $(seq 1 "$runs"); do
	one real "$i"
	one pgmem "$i"
done

python3 "$trial/report.py" "$out" "$runs"
stamp "kept.py, real as base and pgmem as head:"
python3 "$trial/kept.py" --packages internal/dispatch/api \
	--base $(for i in $(seq 1 "$runs"); do printf '%s ' "$out/real-$i.jsonl"; done) \
	--head $(for i in $(seq 1 "$runs"); do printf '%s ' "$out/pgmem-$i.jsonl"; done)
echo "kept.py exit $?"
if [[ -n ${RT_STORE:-} ]]; then
	for f in "$out"/*.jsonl "$out"/*.stderr "$out"/*.time "$out"/runs.tsv "$out"/*.server.log; do
		[[ -f $f ]] && "$RT_STORE" put "$f" "trial/$(basename "$f")" >/dev/null
	done
fi
