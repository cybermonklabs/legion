#!/usr/bin/env bash
# page-speed-measure.sh: a measurement of INFRA-7302's page statement, not a check. In a build Job
# (legion-remote-test.sh --sh), it seeds a corpus with cmd/dispatch-seed at SCALE (default 0.25) into a new database
# of the PostgreSQL sidecar, or restores the stored dump PAGE_BENCH_RESTORE, and runs TestPageStatementOnCorpus on it.
# With RT_SECOND_ROOT (--second-ref) it builds the test there too and runs the two builds in turn, PAGE_BENCH_ROUNDS
# times (default 2), the second root first: one database, one machine. PAGE_BENCH_* reach the test.
# With RT_STORE and no PAGE_BENCH_RESTORE, it stores a dump of the seeded database as seeded-only-<SCALE>-<commit>.tar.
set -euo pipefail
scale=${SCALE:-0.25}
cd "$(dirname "$0")/.."
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/nats-server.sh
. ../../scripts/e2e/lib/nats-server.sh
step() { echo "page-speed: $(date -u +%H:%M:%SZ) $*"; }
work=$(mktemp -d)
step "compile the test and the seed at $(git rev-parse --short=12 HEAD)"
# shellcheck disable=SC2046 # the stamp is several words
go test -c $(nats_server_stamp .) -tags testhooks -o "$work/after.test" ./internal/dispatch/api/tests/search
builds=(after)
if [[ -n ${RT_SECOND_ROOT:-} ]]; then
	step "compile the test at the second root $(git -C "$RT_SECOND_ROOT" rev-parse --short=12 HEAD)"
	# shellcheck disable=SC2046 # the stamp is several words
	(cd "$RT_SECOND_ROOT/packages/envoy" && go test -c $(nats_server_stamp .) -tags testhooks -o "$work/before.test" ./internal/dispatch/api/tests/search)
	builds=(before after)
fi
base=${DISPATCH_TEST_DATABASE_URL:-postgres://postgres:ci@127.0.0.1:5432/postgres?sslmode=disable}
database_url() { python3 -I -c 'import sys, urllib.parse as u; p = u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/" + sys.argv[2])))' "$base" "$1"; }
url=$(database_url page_bench)
psql "$base" -Atc "select version(), current_setting('shared_buffers'), current_setting('work_mem'), current_setting('max_parallel_workers_per_gather'), current_setting('effective_cache_size')"
psql "$base" -c 'drop database if exists page_bench' -c 'create database page_bench'
started=$SECONDS
if [[ -n ${PAGE_BENCH_RESTORE:-} ]]; then
	step "fetch $PAGE_BENCH_RESTORE"
	"$RT_STORE" get "$PAGE_BENCH_RESTORE" "$work/restore.tar"
	mkdir -p "$work/restore"
	tar -xf "$work/restore.tar" -C "$work/restore"
	rm "$work/restore.tar"
	# A new cluster lacks the roles the dump's policies and grants name; they are cluster-wide, so a dump does not carry them.
	for role in $(pg_restore --schema-only -f - "$work/restore/"* | grep -oE '\bTO [a-z_][a-z0-9_]*(, [a-z_][a-z0-9_]*)*' | sed 's/^TO //; s/, /\n/g' | sort -u); do
		psql -q "$base" -c "do \$\$ begin create role $role nologin; exception when others then null; end \$\$" || true
	done
	step "restore"
	# As the superuser the measurement reads past every policy, so a policy a role left out is no fault here.
	pg_restore -j 4 -d "$url" "$work/restore/"* || step "pg_restore ended $?: it named objects it could not make; the measurement goes on"
	rm -rf "$work/restore"
	step "vacuum and analyze"
	vacuumdb -j 4 --analyze -d "$url"
	step "restored in $((SECONDS - started)) s"
else
	step "seed at scale $scale"
	go build -o "$work/dispatch-seed" ./cmd/dispatch-seed
	"$work/dispatch-seed" --database-url "$url" --scale "$scale" >"$work/seed.log" 2>&1 || {
		tail -40 "$work/seed.log"
		exit 1
	}
	grep -E '^  [a-z].* [0-9]+ in [0-9.]+(ms|s|m)' "$work/seed.log" | grep -v '%)' || true
	step "seeded in $((SECONDS - started)) s"
	if [[ -n ${RT_STORE:-} ]]; then
		name="seeded-only-$scale-$(git rev-parse --short=12 HEAD).tar"
		mkdir -p "$work/dump"
		if pg_dump -Fd -j 4 -Z 1 -f "$work/dump/page_bench" "$url" && tar -cf "$work/dump.tar" --remove-files -C "$work/dump" page_bench; then
			"$RT_STORE" create "$work/dump.tar" "$name" || step "the store of the dump failed; the measurement goes on"
			step "stored $name, $(stat -c %s "$work/dump.tar") bytes"
		else
			step "the dump failed; the measurement goes on"
		fi
		rm -rf "$work/dump" "$work/dump.tar"
	fi
fi
status=0
for round in $(seq "${PAGE_BENCH_ROUNDS:-2}"); do
	for build in "${builds[@]}"; do
		step "round $round, build $build"
		set +e
		(cd internal/dispatch/api/tests/search && DISPATCH_BENCH_DATABASE_URL="$url" "$work/$build.test" -test.run '^TestPageStatementOnCorpus$' -test.v -test.timeout 300m -test.count 1) 2>&1 |
			sed -u "s/^/[$build $round] /"
		code=${PIPESTATUS[0]}
		set -e
		step "round $round, build $build: exit $code"
		if ((code != 0)); then status=$code; fi
	done
done
# With PAGE_BENCH_THREE the build runs once more with the arms of issues, asks and messages alone, arms form only.
if [[ -n ${PAGE_BENCH_THREE:-} ]]; then
	step "three kinds, build after"
	set +e
	(cd internal/dispatch/api/tests/search && PAGE_BENCH_THREE_KINDS=1 PAGE_BENCH_FORMS=arms DISPATCH_BENCH_DATABASE_URL="$url" "$work/after.test" -test.run '^TestPageStatementOnCorpus$' -test.v -test.timeout 300m -test.count 1) 2>&1 |
		sed -u "s/^/[three] /"
	code=${PIPESTATUS[0]}
	set -e
	step "three kinds, build after: exit $code"
	if ((code != 0)); then status=$code; fi
fi
exit "$status"
