rm -f zz-loop.sh; git config user.email x@x; git config user.name x; cd packages/envoy
P="./internal/dispatch/docs ./internal/dispatch/upkeep ./internal/dispatch/startup ./internal/dispatch/store/messagedrop ./cmd/dispatch"
echo "== gofmt"; gofmt -l $(echo $P)
echo "== vet"; go vet $P; echo "exit $?"
echo "== vet testhooks"; go vet -tags testhooks $P; echo "exit $?"
echo "== vet testhooks,multiprocess"; go vet -tags testhooks,multiprocess ./cmd/dispatch; echo "exit $?"
t() { n=$1; shift; echo "== $n: go test $*"; go test -count=1 -timeout 40m -parallel 5 -v "$@" > /tmp/o.log 2>&1; echo "exit $?"; echo "passed $(grep -c '^ *--- PASS' /tmp/o.log) failed $(grep -c '^ *--- FAIL' /tmp/o.log) skipped $(grep -c '^ *--- SKIP' /tmp/o.log)"; grep -E "^ *--- FAIL|^(ok|FAIL|panic)|^ *--- PASS.*(EndsWithItsTable|OfTheCopy|ReleaseOnesCopy|RowsOfMessages|ColumnIsGone|StampedHead)" /tmp/o.log | cut -c1-220 | head -60; grep -q "^FAIL" /tmp/o.log && grep -E "_test\.go:[0-9]+: " /tmp/o.log | grep -v level=INFO | cut -c1-400 | head -30; }
t new-docs -tags testhooks ./internal/dispatch/docs -run TestTheMovedPostsTickEndsWithItsTable
t cmd -tags testhooks ./cmd/dispatch -run 'ReleaseOnesCopy|TestReadyz|TestAStepOnServer|TestTheStampedHeadAnnounces'
t upkeep -tags testhooks ./internal/dispatch/upkeep
t messagedrop -tags testhooks ./internal/dispatch/store/messagedrop
t messagedrop-plain ./internal/dispatch/store/messagedrop
t startup -tags testhooks ./internal/dispatch/startup
t readiness -tags testhooks ./internal/dispatch/readiness
t docs -tags testhooks ./internal/dispatch/docs
cat > internal/dispatch/store/messagedrop/zz_objects_test.go <<'X'
package messagedrop_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestZZObjects(t *testing.T) {
	database := storetest.Open(t)
	const names = `'moved_posts_copy|comment_parties_cursor'`
	for what, query := range map[string]string{
		"functions": `select coalesce(string_agg(oid::regprocedure::text, ', '), 'none') from pg_proc where prokind in ('f','p') and pg_get_functiondef(oid) ~ ` + names,
		"views":     `select coalesce(string_agg(viewname, ', '), 'none') from (select viewname, definition from pg_views where schemaname = 'public' union all select matviewname, definition from pg_matviews) v where definition ~ ` + names,
		"policies":  `select coalesce(string_agg(tablename || '.' || policyname, ', '), 'none') from pg_policies where concat(qual, with_check) ~ ` + names,
		"policies on them": `select coalesce(string_agg(tablename || '.' || policyname, ', '), 'none') from pg_policies where tablename ~ ` + names,
		"triggers":  `select coalesce(string_agg(tgname, ', '), 'none') from pg_trigger where pg_get_triggerdef(oid) ~ ` + names,
		"foreign keys": `select coalesce(string_agg(conname, ', '), 'none') from pg_constraint where contype = 'f' and (conrelid::regclass::text ~ ` + names + ` or confrelid::regclass::text ~ ` + names + `)`,
		"rows": `select (select count(*) from moved_posts_copy)::text || ' and ' || (select count(*) from comment_parties_cursor)`,
	} {
		t.Logf("PROBE %s: %s", what, read[string](t, database, query))
	}
	run(t, database, `drop table moved_posts_copy, comment_parties_cursor`)
	t.Log("PROBE drop without cascade: done")
}
X
cat > cmd/dispatch/zz_serve_test.go <<'X'
//go:build testhooks

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestZZServe(t *testing.T) {
	t.Parallel()
	for when, drop := range map[string]string{
		"both gone": dropRecordsOfReleaseOnesCopy, "moved_posts_copy alone gone": `drop table moved_posts_copy`, "comment_parties_cursor alone gone": `drop table comment_parties_cursor`,
	} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			migrateSQL(t, db, migrateProject+`
				insert into refs (from_kind, from_id, to_kind, to_id, excerpt_text) values ('message', gen_random_uuid()::text, 'issue', 'REL-1', 'x');
				insert into embedding_window_states (kind, owner_key, block_state) values ('message_block', 'message/' || gen_random_uuid(), 'gone');`+drop)
			p := startDispatchProcessWith(t, db.Pool.Config().ConnString(), dispatchOptions{WebDist: migrateDashboard(t)})
			p.waitHealthy(t)
			waitReadyz(t, p)
			began, left := time.Now(), 2
			for time.Since(began) < 110*time.Second && left != 0 {
				testwait.Pause(time.Second)
				left = migrateRead[int](t, db, `select (select count(*) from refs where from_kind = 'message') + (select count(*) from embedding_window_states where kind = 'message_block')`)
			}
			t.Logf("PROBE %s: %d rows of messages left after %s", when, left, time.Since(began).Round(time.Second))
			levels := map[string]int{}
			for _, line := range p.serverLines() {
				level, _ := line.Field("level")
				levels[level]++
				if level == "ERROR" || level == "WARN" {
					t.Logf("PROBE %s: %s", when, line.Raw)
				}
			}
			t.Logf("PROBE %s: log lines by level %v", when, levels)
		})
	}
}
X
cat > internal/dispatch/docs/zz_race_test.go <<'X'
//go:build testhooks

package docs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestZZRace(t *testing.T) {
	database := openMovedPosts(t)
	writeMovedPost(t, database, movedID(1), movedIssue, "An old post.")
	embedPendingBatch(t, embedqueue.DevDepsForTest(database))
	service, records := recordedProcess(t, database)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `drop table moved_posts_copy, comment_parties_cursor`); err != nil {
		t.Fatal(err)
	}
	ticked := make(chan struct{})
	go func() { defer close(ticked); service.movedPostsTick(t.Context()) }()
	storetest.WaitForLockWaiters(t, tx, 1)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the tick", ticked)
	service.movedPostsTick(t.Context())
	for _, record := range records.Records() {
		t.Logf("PROBE a drop that commits during a tick: %s %s", record.Level, record.Message)
	}
	t.Logf("PROBE a drop that commits during a tick: %d lines over that tick and the next", len(records.Records()))
}
X
p() { go test -count=1 -tags testhooks -timeout 10m -v "$@" > /tmp/p.log 2>&1; echo "exit $?"; grep -E "PROBE|^(ok|FAIL|panic|---)|\.go:[0-9]+:[0-9]+:|^ *--- FAIL" /tmp/p.log | cut -c1-600 | head -60; }
echo "== probe objects"; p ./internal/dispatch/store/messagedrop -run TestZZObjects
echo "== probe race"; p ./internal/dispatch/docs -run TestZZRace
echo "== probe server"; p ./cmd/dispatch -run TestZZServe
rm -f internal/dispatch/store/messagedrop/zz_objects_test.go cmd/dispatch/zz_serve_test.go internal/dispatch/docs/zz_race_test.go
cd ../..; git add -A; echo "== GAZELLE"; go install github.com/bazelbuild/bazelisk@v1.26.0 2>&1 | grep -v "^go: down" | tail -2
B=$(go env GOPATH)/bin/bazelisk; timeout 1500 $B run //:gazelle > /tmp/gz.txt 2>&1; echo "gazelle exit $?"; tail -3 /tmp/gz.txt | cut -c1-300
echo "== files that Gazelle changed"; git diff --stat | tail -5; git diff | head -40; echo "== end"; $B shutdown >/dev/null 2>&1
