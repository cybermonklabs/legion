# Rows of TestMeasureLockHolds on copies of the filled database, as rows3.sh, with each line at once and an end when a newer order comes.
# ROWS, REPEAT, WHO (name=commit ...), EXTRA come from tenfold/rows.env. A commit whose migrations the filled database lacks
# takes a second template, which the first such part makes from the filled one with the store's own Migrate.
set -u
. tenfold/rows.env; EXPLAIN=; case " $EXTRA " in *" explain "*) EXPLAIN=1 EXTRA=$(echo " $EXTRA " | sed 's/ explain / /');; esac
for f in switch.py narrow.py place.py stand.py disk.py short.py waits.py; do cp tenfold/$f /tmp/$f; done
for f in migrate extra excerpts new half first give turn apart; do [ -e tenfold/${f}_test.go.txt ] && cp tenfold/${f}_test.go.txt /tmp/${f}_test.go; done
export LOCK_HOLDS_BATCH="${BATCH:-2000}" DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN LOCK_HOLDS_ROWS="$ROWS" LOCK_HOLDS_REPEAT=$REPEAT; unset LOCK_HOLDS_COPIES
at() { python3 -I -c 'import sys, urllib.parse as u; print(u.urlunsplit(u.urlsplit(sys.argv[1])._replace(path="/" + sys.argv[2])))' "$LEGION_TEST_PG_DSN" "$1"; }
admin() { psql "$(at postgres)" -Xqtc "$1"; }
newer() { local sha; sha=$(git ls-remote https://github.com/cybermonklabs/legion.git "refs/heads/$LISTEN_BRANCH" 2>/dev/null | cut -f1); [ -n "$sha" ] && [ "$sha" != "$ORDER" ]; }
grep -m1 'model name' /proc/cpuinfo; admin "select version()"; admin "select name || '=' || setting || coalesce(unit, '') from pg_settings where name in ('shared_buffers','fsync','synchronous_commit','full_page_writes','max_wal_size','wal_compression')"
D=packages/envoy/internal/dispatch/docs; began=$(git rev-parse HEAD)
for who in $WHO; do
	name=${who%%=*} commit=${who#*=}
	git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$commit" && git checkout -qf "$commit" || { echo "NO COMMIT $commit"; exit 1; }
	rm -f $D/t11_timed_*_test.go; for extra in migrate ${EXTRA:-}; do cp "/tmp/${extra}_test.go" "$D/t11_timed_${extra}_test.go" || exit 1; done
	# e3b47129 leaves two calls of tests that no row runs in main's old form; a later commit has nothing to change here.
	sed -i 's/excerpts, &markdown, pmdoc.ServedSchema())/excerpts, \&markdown, DocumentStamp{}, pmdoc.ServedSchema())/' $D/background_lock_test.go $D/index_steps_wait_test.go 2>/dev/null
	python3 -I /tmp/switch.py $D/block_index_timed_test.go spent && python3 -I /tmp/narrow.py $D/block_index_comparison_test.go && python3 -I /tmp/place.py $D/block_index_writers_test.go && python3 -I /tmp/stand.py $D/block_index_timed_test.go && python3 -I /tmp/disk.py $D/block_index_timed_test.go && python3 -I /tmp/waits.py $D/block_index_timed_test.go && { [ -z "${SHORT:-}" ] || python3 -I /tmp/short.py $D/block_index_timed_test.go $SHORT; } && (cd packages/envoy && go test -c -tags testhooks -o "/tmp/$name.test" ./internal/dispatch/docs) > /tmp/build.out 2>&1 || { echo "BUILD FAILED $name"; tail -30 /tmp/build.out; git checkout -qf .; git checkout -qf "$began"; exit 1; }
	from=filled; M=packages/envoy/internal/dispatch/store/migrations
	if [ -e $M/20261229071433_document_block_texts_kept_text.up.sql ]; then from=filled_$(ls $M | sha256sum | cut -c1-12); fi; echo "$from" > "/tmp/$name.from"
	if [ -z "$(admin "select 1 from pg_database where datname = '$from'")" ]; then
		admin "drop database if exists making with (force)"; admin "create database making template filled strategy file_copy" || exit 1
		echo "=== migrates $from from filled $(date +%T)"; (cd $D && T11_MIGRATE=making "/tmp/$name.test" -test.count=1 -test.v -test.timeout 60m -test.run '^TestT11MigratesTheFilledDatabase$') > /tmp/migrate.out 2>&1 || { echo "MIGRATION FAILED"; grep -vE '^(=== |PASS)' /tmp/migrate.out | tail -30 | cut -c1-600; exit 1; }
		grep -aE '_test.go:[0-9]+: ' /tmp/migrate.out | cut -c1-400
		admin "alter database making rename to $from" || exit 1; echo "=== $from holds $(psql "$(at $from)" -Xqtc "select count(*) || ' migrations, ' || pg_size_pretty(pg_database_size(current_database())) from schema_migrations") $(date +%T)"
	fi
	git checkout -qf .; rm -f $D/t11_timed_*_test.go; echo "=== built $name at $commit $(date +%T)"
done
for who in $WHO; do
	name=${who%%=*}; admin "drop database if exists rows_$name with (force)"; admin "create database rows_$name template $(cat /tmp/$name.from) strategy file_copy" || exit 1
	# A part with the word explain is for reading, not for the record: each statement of 25 ms or more writes its plan to the server's log.
	admin "alter system set log_checkpoints = on"; admin "select pg_reload_conf()" > /dev/null
	[ -z "$EXPLAIN" ] || for set in "session_preload_libraries = 'auto_explain'" "auto_explain.log_min_duration = ${EXPLAIN_MS:-25}" "auto_explain.log_analyze = on" "auto_explain.log_buffers = on" "auto_explain.log_wal = on" "auto_explain.log_triggers = on" "auto_explain.log_parameter_max_length = 0"; do admin "alter database rows_$name set $set" || exit 1; done
	echo "=== run $name $(date +%T)"; : > "/tmp/$name.out"
	tail -n +1 -F "/tmp/$name.out" 2>/dev/null | grep --line-buffered -E 'overtaking the block index|waits for the first pause|kept its locks for as long|LOCK (ROW|EXCERPTS|PART|LETTERS|SPENT|PROCESSOR|TABLE|WRITER|RESULT|TICK)|^panic|^ *--- |_test\.go:[0-9]+: |: (it (held|did not|left)|Postgres reported|[0-9]+ of its steps)' | grep --line-buffered -v 'cloned from' | sed -u "s/^\(.\{0,330\}\).*/$name| \1/" &
	shown=$!
	(cd $D && LOCK_HOLDS_DATABASE=rows_$name exec "/tmp/$name.test" -test.count=1 -test.v -test.timeout 99m -test.run '^TestMeasureLockHolds$') > "/tmp/$name.out" 2>&1 &
	test=$!; n=0
	while kill -0 $test 2>/dev/null; do sleep 5; n=$((n + 1)); ((n % 12)) || { newer && { echo "=== a newer order came"; touch /tmp/newer; kill -9 $test; }; }; done
	wait $test; code=$?; sleep 3; pkill -f "tail -n .1 -F /tmp/$name.out"; wait $shown 2>/dev/null
	echo "=== run $name exit $code $(date +%T), $(grep -c 'LOCK HOLD' "/tmp/$name.out") holds"
	[ -z "$EXPLAIN" ] || psql "$(at rows_$name)" -XAtF '|' -c "select 'READ PAGES', relname, 'the table itself', heap_blks_read from pg_statio_user_tables where relname in ('graph_tuples', 'graph_nodes', 'document_blocks', 'block_refs') union all select 'READ PAGES', relname, indexrelname, idx_blks_read from pg_statio_user_indexes where relname in ('graph_tuples', 'graph_nodes', 'document_blocks', 'block_refs') order by 4 desc"
	admin "drop database rows_$name with (force)"
	[ -e /tmp/newer ] && break
done
git checkout -qf "$began"; echo "=== all ran $(date +%T)"
