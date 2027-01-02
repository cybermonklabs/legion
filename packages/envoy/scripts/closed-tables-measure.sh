#!/usr/bin/env bash
# closed-tables-measure.sh: a measurement for INFRA-8556's closed search tables, not a check. In a build Job
# (legion-remote-test.sh --sh), it seeds a corpus with cmd/dispatch-seed at SCALE (default 0.25) into a new database
# of the PostgreSQL sidecar and runs TestClosedSearchTablesTimes on it. CLOSED_BENCH_* reach the test.
#
# With RT_STORE (--store-key), it stores a dump of the seeded database, create-only, as seeded-only-<SCALE>-<commit>.tar
# before the test: it holds the seed's rows and nothing else. A failed dump or store is logged and the test runs.
# CLOSED_BENCH_RESTORE_CHECK=1 then, after the test, restores that dump into a second database, vacuums and analyzes it,
# and prints each statement's plan there (PLANONLY) to hold beside the owner's plan on the seeded database.
# CLOSED_BENCH_RESTORE=<name> restores such a dump instead of seeding.
set -euo pipefail
scale=${SCALE:-0.25}
cd "$(dirname "$0")/.."
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/nats-server.sh
. ../../scripts/e2e/lib/nats-server.sh
step() { echo "closed-tables: $(date -u +%H:%M:%SZ) $*"; }
work=$(mktemp -d)
step "compile the test and the seed"
# shellcheck disable=SC2046 # the stamp is several words
go test -c $(nats_server_stamp .) -tags testhooks -o "$work/search.test" ./internal/dispatch/api/tests/search
go build -o "$work/dispatch-seed" ./cmd/dispatch-seed
base=${DISPATCH_TEST_DATABASE_URL:-postgres://postgres:ci@127.0.0.1:5432/postgres?sslmode=disable}
database_url() { python3 -I -c 'import sys, urllib.parse as u; p = u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/" + sys.argv[2])))' "$base" "$1"; }
url=$(database_url closed_bench)
pg_dump --version || true
psql "$base" -Atc "select version(), current_setting('shared_buffers'), current_setting('work_mem'), current_setting('max_parallel_workers_per_gather'), current_setting('wal_level')"
step "the test container's user and the data volume"
id
stat -c '%A %U %n' /pgdata /pgdata/* 2>&1 | head -5 || true
psql "$base" -c 'drop database if exists closed_bench' -c 'create database closed_bench'
# restore NAME URL: the stored dump NAME into the empty database at URL, then a vacuum and an analyze, since a dump
# carries no visibility map and no statistics.
restore() {
	local began=$SECONDS
	step "fetch $1"
	# Each step returns on its own failure: a call in an && list runs with errexit off.
	"$RT_STORE" get "$1" "$work/restore.tar" || return
	mkdir -p "$work/restore" && tar -xf "$work/restore.tar" -C "$work/restore" && rm "$work/restore.tar" || return
	step "fetched in $((SECONDS - began)) s; restore"
	pg_restore -j 4 -d "$2" "$work/restore/closed_bench" || return
	rm -rf "$work/restore"
	step "fetched and restored in $((SECONDS - began)) s; vacuum and analyze"
	vacuumdb -j 4 --analyze -d "$2" || return
	step "fetched, restored, vacuumed and analyzed in $((SECONDS - began)) s"
}
started=$SECONDS
stored=""
if [[ -n ${CLOSED_BENCH_RESTORE:-} ]]; then
	restore "$CLOSED_BENCH_RESTORE" "$url"
else
	step "seed at scale $scale"
	# Each step's line as it ends, with the clock, so a stop shows where the seed stood.
	set +e
	"$work/dispatch-seed" --database-url "$url" --scale "$scale" 2>&1 | tee "$work/seed.log" |
		while IFS= read -r line; do
			case $line in *": done in "*) step "seed $line" ;; esac
		done
	seeded=${PIPESTATUS[0]}
	set -e
	if ((seeded != 0)); then
		tail -40 "$work/seed.log"
		exit "$seeded"
	fi
	# Each batch's total, not the progress lines; then the report's end, and this shell's children's CPU time.
	grep -E '^  [a-z].* [0-9]+ in [0-9.]+(ms|s|m)' "$work/seed.log" | grep -v '%)' || true
	tail -3 "$work/seed.log"
	step "seeded in $((SECONDS - started)) s; CPU of this shell's children (user, system):"
	times
	if [[ -n ${RT_STORE:-} ]]; then
		dumped=$SECONDS
		name="seeded-only-$scale-$(git rev-parse --short=12 HEAD 2>/dev/null || echo unknown).tar"
		step "dump the seeded database"
		if mkdir -p "$work/dump" && pg_dump -Fd -j 4 -Z 1 -f "$work/dump/closed_bench" "$url" &&
			tar -cf "$work/dump.tar" --remove-files -C "$work/dump" closed_bench; then
			step "dumped in $((SECONDS - dumped)) s, $(stat -c %s "$work/dump.tar") bytes; store it as $name"
			if "$RT_STORE" create "$work/dump.tar" "$name"; then
				stored=$name
			else
				step "the store of the dump failed; the measurement goes on"
			fi
			step "dump and store took $((SECONDS - dumped)) s"
		else
			step "the dump failed; the measurement goes on"
		fi
		rm -rf "$work/dump" "$work/dump.tar"
	fi
fi
step "measure"
set +e
(cd internal/dispatch/api/tests/search && DISPATCH_BENCH_DATABASE_URL="$url" "$work/search.test" -test.run '^TestClosedSearchTablesTimes$' -test.v -test.timeout 600m -test.count 1) 2>&1 |
	python3 -u -I -c 'import sys, time
for line in sys.stdin:
    sys.stdout.write(time.strftime("%H:%M:%SZ ", time.gmtime()) + line)'
status=${PIPESTATUS[0]}
set -e
step "test exit $status"
if [[ ${CLOSED_BENCH_RESTORE_CHECK:-} == 1 && -n $stored ]]; then
	# The cost of the way back, and whether it gives the same database: each statement's plan on the restored one.
	restored=$(database_url closed_bench_restored)
	set +e
	psql "$base" -c 'drop database if exists closed_bench_restored' -c 'create database closed_bench_restored' &&
		restore "$stored" "$restored" &&
		(cd internal/dispatch/api/tests/search && CLOSED_BENCH_PLANS_ONLY=1 DISPATCH_BENCH_DATABASE_URL="$restored" "$work/search.test" -test.run '^TestClosedSearchTablesTimes$' -test.v -test.timeout 120m -test.count 1) 2>&1 |
		grep -E 'PLANONLY|^(--- |ok|FAIL|panic)|closed-tables: '
	step "the restore check ended (${PIPESTATUS[0]})"
	set -e
fi
exit "$status"
