# Rows of TestMeasureLockHolds on copies of the filled database. ROWS, REPEAT, WHO (name=commit ...) come from tenfold/rows.env.
set -u
. tenfold/rows.env; cp tenfold/switch.py /tmp/switch.py; cp tenfold/narrow.py /tmp/narrow.py; cp tenfold/place.py /tmp/place.py; [ -e tenfold/edit_test.go.txt ] && cp tenfold/edit_test.go.txt /tmp/edit_test.go
[ -e tenfold/extra_test.go.txt ] && cp tenfold/extra_test.go.txt /tmp/extra_test.go
[ -e tenfold/excerpts_test.go.txt ] && cp tenfold/excerpts_test.go.txt /tmp/excerpts_test.go
[ -e tenfold/new_test.go.txt ] && cp tenfold/new_test.go.txt /tmp/new_test.go
export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN LOCK_HOLDS_ROWS="$ROWS" LOCK_HOLDS_REPEAT=$REPEAT; unset LOCK_HOLDS_COPIES
at() { python3 -I -c 'import sys, urllib.parse as u; print(u.urlunsplit(u.urlsplit(sys.argv[1])._replace(path="/" + sys.argv[2])))' "$LEGION_TEST_PG_DSN" "$1"; }
admin() { psql "$(at postgres)" -Xqtc "$1"; }
grep -m1 'model name' /proc/cpuinfo; admin "select version()"; admin "select name || '=' || setting || coalesce(unit, '') from pg_settings where name in ('shared_buffers','fsync','synchronous_commit','full_page_writes','max_wal_size','wal_compression')"
D=packages/envoy/internal/dispatch/docs; began=$(git rev-parse HEAD)
for who in $WHO; do
	name=${who%%=*} commit=${who#*=}
	git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$commit" && git checkout -qf "$commit" || { echo "NO COMMIT $commit"; exit 1; }
	[ -e /tmp/edit_test.go ] && cp /tmp/edit_test.go $D/block_index_timed_edit_test.go
	rm -f $D/t11_timed_*_test.go; for extra in ${EXTRA:-}; do cp "/tmp/${extra}_test.go" "$D/t11_timed_${extra}_test.go" || exit 1; done
	python3 -I /tmp/switch.py $D/block_index_timed_test.go spent && python3 -I /tmp/narrow.py $D/block_index_comparison_test.go && python3 -I /tmp/place.py $D/block_index_writers_test.go && (cd packages/envoy && go test -c -tags testhooks -o "/tmp/$name.test" ./internal/dispatch/docs) > /tmp/build.out 2>&1 || { echo "BUILD FAILED $name"; tail -5 /tmp/build.out; exit 1; }
	git checkout -qf .; rm -f $D/t11_timed_*_test.go; echo "=== built $name at $commit $(date +%T)"
done
for who in $WHO; do
	name=${who%%=*}; admin "drop database if exists rows_$name with (force)"; admin "create database rows_$name template filled strategy file_copy" || exit 1
	echo "=== run $name $(date +%T)"
	(cd $D && LOCK_HOLDS_DATABASE=rows_$name timeout 100m "/tmp/$name.test" -test.count=1 -test.v -test.timeout 99m -test.run '^TestMeasureLockHolds$') > "/tmp/$name.out" 2>&1
	echo "=== run $name exit $? $(date +%T)"
	grep -E 'overtaking the block index|waits for the first pause|kept its locks for as long|LOCK (ROW|EXCERPTS|PART|LETTERS|SPENT|PROCESSOR|TABLE|WRITER|RESULT|TICK)|^panic|^ *--- |_test\.go:[0-9]+: ' "/tmp/$name.out" | grep -v 'cloned from' | cut -c1-330 | sed "s/^/$name| /"
	grep -c 'LOCK HOLD' "/tmp/$name.out"; [ "${KEEP:-}" ] || admin "drop database rows_$name with (force)"
done
git checkout -qf "$began"; echo "=== all ran $(date +%T)"
