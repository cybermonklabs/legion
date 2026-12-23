#!/usr/bin/env bash
# s-costs, scratch runs S1 to S5 of INFRA-7302 (approved in
# dispatch://INFRA-7302/comment/3f01ead1-247a-48cb-81bc-5e1d91c1ec66, S6 struck; S2 as spec v33 sets
# the count pass, v33-review-record-md@v1 G.1 to G.6 and H.2): on a server of the Job's own, build
# the synthetic fixture at each scale of SCALES (fixture.sql, driver.py build), then time each cell
# warm after pg_prewarm (S1 exact read, S2 count pass over search_items, S3 filtered walk, S5 keyed
# rerank), and at COLD_SCALE each cold cell after a restart that empties shared buffers and the page
# cache (S4, S5 cold). At ALONE_SCALE it also builds INFRA without the other projects and times S2's
# one-project cells there, beside the same cells with them. It prints one line a cell (cells.txt)
# and R, T and the cap per kind (derived.txt), and stores both, the logs and settings with
# rt-store every 5 minutes. No production connection: every database here is synthetic.
# By default it builds 10x alone: the 1x cells are kept from an earlier Job of this harness (run
# 20261223T065438Z-0d9bf9f4e1fa-a4a0, its cells.txt bundled as kept-1x-cells.txt) and are not run
# again (dispatch://INFRA-7302/comment/ef225840-6ea6-4226-8234-0d4f44957c6e). KEPT names that
# scale: the first scale's prewarm is forecast from the kept F lines, and each reduce reads the kept
# cells beside this Job's. SCALES="1x 10x" KEPT= builds both scales here.
set -uo pipefail
JOB=s-costs
H=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
out=${OUT_DIR:-/work/tmp/out}
export PGBIN=${PGBIN:-/usr/lib/postgresql/18/bin}
PGROOT=${PGROOT:-/work/tmp/pgs}
export PGDATA=$PGROOT/data PGHOST=$PGROOT/sock PGPORT=${PGPORT:-55432} PGLOG=$out/postgres.log LINES=$out/cells.txt
SCALES=${SCALES:-10x}
KEPT=${KEPT-1x}
KEPT_LINES=$H/kept-$KEPT-cells.txt
COLD_SCALE=${COLD_SCALE:-1x}
ALONE_SCALE=${ALONE_SCALE:-1x}
# The build holds little in shared buffers and gives the graph builds their memory; the runs hold
# the 10x working set (about 77 GB by forecast.md) resident, with room for the forecast's error.
SB_BUILD=${SB_BUILD:-8GB}
export SB_RUN=${SB_RUN:-96GB}
# --work-disk 128Gi is the work volume's sizeLimit, which counts the files under /work; statvfs
# there reports the node's filesystem.
export WORK_DIR=${WORK_DIR:-/work} WORK_LIMIT=${WORK_LIMIT:-137438953472}
# The cold phase ends by this many seconds after this script starts (about 3 min after the Job
# does), so that at forecast.md's upper rates the 10x main cells still end by 20 h after the Job
# starts: 20 h less the 1x S1 cells at 20%, the 10x build, the 10x main cells (54 + 300 + 580 min)
# and the setup (3 min) is 263 min.
COLD_END_SECS=${COLD_END_SECS:-15780}
mkdir -p "$out" || { echo "cannot make $out"; exit 4; }
SECONDS=0
started=$(date +%s)
phase() { printf '\nphase %s %s at %s s\n' "$1" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$SECONDS"; }
cold_failed=
stop_job() { echo "summary: job $JOB exit=$1 ($2)${cold_failed:+; $cold_failed}"; exit "$1"; }
store() { "${RT_STORE:?}" put "$1" "$2" || { echo "rt-store put of $2 failed"; return 1; }; }
echo "job $JOB user $(id -un) uid $(id -u) scales '$SCALES' kept '$KEPT' harness $(cd "$H" && sha256sum fixture.sql statements.py driver.py reduce.py job.sh ${KEPT:+"kept-$KEPT-cells.txt"} | awk '{print $2 " " substr($1, 1, 12)}' | tr '\n' ' ')"
files=(cells.txt derived.txt driver.log postgres.log bad-plan.txt)
for f in "${files[@]}"; do : >"$out/$f"; done
(while sleep 300; do for f in "${files[@]}"; do store "$out/$f" "$f" >/dev/null 2>&1; done; done) &
keeper=$!
finish() {
	kill "$keeper" 2>/dev/null
	"$PGBIN/pg_ctl" -D "$PGDATA" -m fast -w stop >/dev/null 2>&1
	for f in "${files[@]}"; do store "$out/$f" "$f"; done
	stop_job "$1" "$2"
}
driver() { python3 "$H/driver.py" "$@" 2>>"$out/driver.log"; }

phase versions
"$PGBIN/postgres" --version && "$PGBIN/pg_config" --version || finish 4 "no PostgreSQL 18 server in this image"
ls "$("$PGBIN/pg_config" --sharedir)/extension/vector.control" "$("$PGBIN/pg_config" --sharedir)/extension/pg_prewarm.control" ||
	finish 4 "pgvector or pg_prewarm is missing"
{
	echo "nproc $(nproc)"
	grep -E '^(MemTotal|MemAvailable):' /proc/meminfo
	echo "cgroup memory.max $(cat /sys/fs/cgroup/memory.max 2>/dev/null)"
	df -B1 "$out" | tail -1
} | sed 's/^/pod /'

phase initdb
mkdir -p "$PGHOST" && chmod 0700 "$PGROOT" "$PGHOST" || finish 4 "cannot make $PGROOT"
"$PGBIN/initdb" -D "$PGDATA" --no-instructions -E UTF8 --locale=C.UTF-8 -A trust >/dev/null || finish 4 "initdb failed"
mkdir -p "$PGDATA/conf.d"
# Reads are what is timed: fsync, full-page writes and WAL beyond minimal only slow the build, and a
# fast shutdown before each cold run leaves every file whole. Autovacuum stays off: the build
# vacuums and analyzes, and no background read runs beside a timed one. JIT is off, so no plan
# pays a compile whose size depends on its cost estimate.
cat >>"$PGDATA/postgresql.conf" <<CONF
listen_addresses = ''
unix_socket_directories = '$PGHOST'
port = $PGPORT
max_connections = 100
fsync = off
full_page_writes = off
synchronous_commit = off
wal_level = minimal
max_wal_senders = 0
max_wal_size = 8GB
checkpoint_timeout = 1h
autovacuum = off
jit = off
max_worker_processes = 24
max_parallel_workers = 16
max_parallel_maintenance_workers = 8
log_line_prefix = '%m [%p] '
log_min_messages = notice
include_dir = 'conf.d'
CONF
# The build's parallel graph workers share the graph in dynamic shared memory, which the
# container's 1Gi /dev/shm cannot hold: in the build it lives in files of the data directory.
mode() {
	if [ "$1" = build ]; then
		printf "shared_buffers = '%s'\ndynamic_shared_memory_type = mmap\n" "$SB_BUILD" >"$PGDATA/conf.d/mode.conf"
	else
		printf "shared_buffers = '%s'\ndynamic_shared_memory_type = posix\n" "$SB_RUN" >"$PGDATA/conf.d/mode.conf"
	fi
	"$PGBIN/pg_ctl" -D "$PGDATA" -m fast -w stop >/dev/null 2>&1
	"$PGBIN/pg_ctl" -D "$PGDATA" -l "$PGLOG" -w -t 600 start >/dev/null || { tail -40 "$PGLOG"; finish 4 "the server did not start in $1 mode"; }
	echo "server in $1 mode: $(cat "$PGDATA/conf.d/mode.conf" | tr '\n' ' ')"
}

disk() {
	local used avail
	used=$(du -sB1 "$WORK_DIR" 2>/dev/null | cut -f1)
	avail=$(df -B1 --output=avail "$out" | tail -1)
	echo "disk after $1: ${used:-0} bytes used under $WORK_DIR of its $WORK_LIMIT limit, node free $avail, left $(( (WORK_LIMIT - ${used:-0}) < avail ? WORK_LIMIT - ${used:-0} : avail ))"
}
# The next scale's database and its graph builds' shared-memory files need the disk.
drop() {
	"$PGBIN/psql" -X -q -h "$PGHOST" -p "$PGPORT" -d postgres -c "drop database s_${1//-/_}" || finish 4 "the drop of $1's database failed"
	disk "$1"
}

reduce() {
	python3 "$H/reduce.py" ${KEPT:+"$KEPT_LINES"} "$out/cells.txt" >"$out/derived.txt" || finish 4 "the reducer failed"
	store "$out/derived.txt" derived.txt
}

alone() {
	phase "$ALONE_SCALE without the other projects"
	mode build
	driver build "$ALONE_SCALE-alone" || finish $? "the $ALONE_SCALE-alone build stopped (driver.log)"
	mode run
	driver warm "$ALONE_SCALE-alone" main || finish $? "the $ALONE_SCALE-alone cells stopped (driver.log)"
	drop "$ALONE_SCALE-alone"
}

# Most needed first: each scale's main cells and the 1x cold cells, then the 1x-alone cells beside
# the last scale's database, then a first reduce; S1 at 20% of the last scale (10x), the costliest
# cells and only the F lines' fit, run last, so a deadline loses them first and derived.txt is stored.
last=${SCALES##* }
prev=$KEPT
prev_lines=$KEPT_LINES
for scale in $SCALES; do
	if [ -n "$prev" ]; then
		phase "prewarm forecast of $scale from $prev ($prev_lines)"
		driver prewarm-fit "$prev" "$scale" "$prev_lines"
		rc=$?
		if [ "$rc" != 0 ]; then
			# 8: the scale would not fit shared buffers; the 1x-alone cells need no larger database.
			[ "$rc" = 8 ] && [ -n "$ALONE_SCALE" ] && alone
			reduce
			finish "$rc" "$scale's prewarm forecast stopped with exit $rc (8: it would not fit shared buffers, the P line; 4: driver.log); the cells before it and their reduce are stored"
		fi
	fi
	prev=$scale
	prev_lines=$LINES
	phase "build $scale"
	mode build
	driver build "$scale" || finish $? "the $scale build stopped (driver.log)"
	phase "warm $scale"
	mode run
	driver settings || finish $? "the settings read stopped"
	driver warm "$scale" main || finish $? "the $scale warm cells stopped (5: a plan does not read as its stage must; bad-plan.txt)"
	if [ "$scale" = "$COLD_SCALE" ]; then
		phase "cold $scale"
		COLD_END_EPOCH=$((started + COLD_END_SECS)) driver cold "$scale"
		rc=$?
		# 7: the cold end cut the phase or an emptying left the page cache full. Any other failure
		# (4, 5, a signal) also goes on to the later stages, the 10x cells most of all: the driver
		# wrote each cold cell's lines as each of its runs ended, so the runs that ended are kept.
		[ "$rc" = 7 ] && echo "the $scale cold phase ended with exit 7 (the Y line says why); its cells that ran are kept"
		if [ "$rc" != 0 ] && [ "$rc" != 7 ]; then
			cold_failed="the $scale cold phase failed with exit $rc (driver.log); the cold lines of every run that ended are kept"
			echo "Y|stop|exit $rc|$cold_failed, and the Job goes on" >>"$LINES"
			echo "$cold_failed, and the Job goes on"
			# A failure inside an emptying can leave the server stopped.
			mode run
		fi
	fi
	if [ "$scale" = "$last" ] && [ -n "$ALONE_SCALE" ]; then
		alone
		phase "reduce before the last tail"
		reduce
	fi
	phase "warm $scale, S1 at 20%"
	driver warm "$scale" tail || finish $? "the $scale S1 cells at 20% stopped (driver.log)"
	drop "$scale"
done

phase reduce
reduce
cat "$out/derived.txt"
grep '^[XONIWR]|' "$out/cells.txt" | cut -d'|' -f1-8 | sed -E 's# (emptied|kept)=[0-9/]+##g' | sort -u | wc -l | sed 's/^/timed lines: /'
cold_note=
case " $SCALES " in *" $COLD_SCALE "*) cold_note=" and the cold cells at $COLD_SCALE" ;; esac
finish 0 "built the fixture at $SCALES, timed every warm cell$cold_note, derived R, T and the cap${KEPT:+ with the kept $KEPT cells}"
