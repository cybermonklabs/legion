#!/usr/bin/env bash
set -uo pipefail
H=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
mode=${1:-}
case "$mode" in
smoke) export DIAG_SCALE=smoke; freeze=${2:-$OUT_DIR/frozen} ;;
full) export DIAG_SCALE=10x; freeze=${2:-$H/frozen} ;;
*) echo 'usage: bash job.sh smoke|full [frozen-input-directory]' >&2; exit 64 ;;
esac
out=${OUT_DIR:?set OUT_DIR to the artifact directory}
export PGBIN=${PGBIN:-/usr/lib/postgresql/18/bin}
PGROOT=${PGROOT:-/work/tmp/paired-pg}
export PGDATA=$PGROOT/data PGHOST=$PGROOT/sock PGPORT=${PGPORT:-55432}
export PGLOG=$out/postgres.log LINES=$out/cells.txt
export WORK_DIR=${WORK_DIR:-/work} WORK_LIMIT=${WORK_LIMIT:-137438953472}
export JOBS=14 GRAPH_WORKERS=14 PYTHONDONTWRITEBYTECODE=1
SB_BUILD=${SB_BUILD:-8GB}
SB_RUN=${SB_RUN:-96GB}
mkdir -p "$out" || exit 4
SECONDS=0
keeper=

store_snapshot() {
	local archive
	archive=$(mktemp /work/tmp/paired-evidence.XXXXXX.tar.gz) || return 1
	tar -czf "$archive" -C "$out" .
	local packed=$?
	if [ "$packed" -le 1 ]; then
		"${RT_STORE:?}" put "$archive" evidence.tar.gz
		packed=$?
	fi
	rm -f "$archive"
	return "$packed"
}

finish() {
	local rc=$1
	trap - EXIT INT TERM
	if [ -n "$keeper" ]; then
		kill "$keeper" 2>/dev/null || true
		wait "$keeper" 2>/dev/null || true
	fi
	if [ -d "$PGDATA" ]; then
		"$PGBIN/pg_ctl" -D "$PGDATA" -m fast -w stop >>"$out/shutdown.stdout" 2>>"$out/shutdown.stderr"
		printf '%s\n' "$?" >"$out/shutdown.exit"
	fi
	printf '%s\n' "$rc" >"$out/job.exit"
	store_snapshot || { echo 'final evidence upload failed' >&2; [ "$rc" != 0 ] || rc=4; }
	echo "paired diagnosis $mode exit=$rc elapsed=${SECONDS}s"
	exit "$rc"
}
trap 'finish $?' EXIT
trap 'finish 130' INT
trap 'finish 143' TERM

run() {
	local name=$1
	shift
	"$@" >"$out/$name.stdout" 2>"$out/$name.stderr"
	local rc=$?
	printf '%s\n' "$rc" >"$out/$name.exit"
	return "$rc"
}

run source-check bash -c 'cd "$1/.." && sha256sum -c "$1/SHA256SUMS"' _ "$H" || exit $?
if [ "$mode" = smoke ]; then
	run negative-missing-freeze python3 -B "$H/measure.py" check-freeze --out "$out/negative-missing-freeze" --freeze "$out/does-not-exist"
	negative=$?
	[ "$negative" = 1 ] || { echo "missing-freeze control returned $negative instead of 1" >&2; exit 4; }
else
	run freeze-check python3 -B "$H/measure.py" check-freeze --out "$out/freeze-check" --freeze "$freeze" || exit $?
fi
mkdir -p /work/tmp || exit 4
(while sleep 300; do store_snapshot || echo 'periodic evidence upload failed' >&2; done) &
keeper=$!
run postgres-version "$PGBIN/postgres" --version || exit $?
run pg-config "$PGBIN/pg_config" --version || exit $?
run cgroup-memory cat /sys/fs/cgroup/memory.max || exit $?
run cgroup-cpu cat /sys/fs/cgroup/cpu.max || exit $?
run cpu-count nproc || exit $?
mkdir -p "$PGHOST" && chmod 0700 "$PGROOT" "$PGHOST" || exit 4
run initdb "$PGBIN/initdb" -D "$PGDATA" --no-instructions -E UTF8 --locale=C.UTF-8 -A trust || exit $?
mkdir -p "$PGDATA/conf.d" || exit 4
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
printf "shared_buffers = '%s'\ndynamic_shared_memory_type = mmap\n" "$SB_BUILD" >"$PGDATA/conf.d/mode.conf"
run start-build "$PGBIN/pg_ctl" -D "$PGDATA" -l "$PGLOG" -w -t 600 start || exit $?
run build python3 -B "$H/measure.py" build --out "$out/build" --freeze "$freeze" || exit $?
run stop-build "$PGBIN/pg_ctl" -D "$PGDATA" -m fast -w stop || exit $?
printf "shared_buffers = '%s'\ndynamic_shared_memory_type = posix\n" "$SB_RUN" >"$PGDATA/conf.d/mode.conf"
run start-run "$PGBIN/pg_ctl" -D "$PGDATA" -l "$PGLOG" -w -t 600 start || exit $?
cp "$PGDATA/postgresql.conf" "$out/postgresql.conf" || exit 4
cp "$PGDATA/conf.d/mode.conf" "$out/run-mode.conf" || exit 4
run diagnostic python3 -B "$H/measure.py" "$mode" --out "$out/diagnostic" --freeze "$freeze" || exit $?
exit 0
