package main

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMeasureSets(t *testing.T) {
	ctx := t.Context()
	source := storetest.Open(t)
	began := time.Now()
	t.Run("source", func(t *testing.T) {
		handler := newCopyTestServer(t, source)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"MEA","name":"Measured source"}`)
		var spec strings.Builder
		for i := range 40 {
			fmt.Fprintf(&spec, `## Part %d\n\nThe crane on quay %d lifts loads of steel and timber, and its brakes are tested each week by the harbour crew before the first ship of the day arrives.\n\n`, i, i)
		}
		if err := inParallel(ctx, 12, make([]struct{}, 1500), func(context.Context, struct{}) error {
			copyTestPost(t, handler, "/api/v1/issues", `{"project":"MEA","title":"Harbour crane calibration","spec":"`+spec.String()+`"}`)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		issues := make([]int, 1500)
		for i := range issues {
			issues[i] = i + 1
		}
		if err := inParallel(ctx, 12, issues, func(_ context.Context, i int) error {
			for range 3 {
				copyTestPost(t, handler, fmt.Sprintf("/api/v1/issues/MEA-%d/comments", i), `{"body":"The brakes of this crane were tested, and the crew found nothing wrong with them."}`)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
	t.Logf("MEASURE source %s, %d cpus, %s", time.Since(began).Round(time.Second), runtime.NumCPU(), copyLines(t, ctx, source, `select pg_size_pretty(pg_database_size(current_database()))`)[0])
	defer t.Fail()
	twins := map[int]*store.Store{1: storetest.Twin(t, source), 3: storetest.Twin(t, source), 5: storetest.Twin(t, source)}
	for _, n := range []int{1, 3, 5} {
		db := twins[n]
		before := copyLines(t, ctx, db, `select pg_current_wal_lsn()::text || ' ' || pg_current_xact_id()::text`)[0]
		started := time.Now()
		opts := copyOptions{CopyID: "measure", Multiple: 6, PrivateProjects: []string{}, SkipMigrate: true, StoredKeys: copyStoredKeysCarry, RowShardBlocks: 2, RecoveryPoint: time.Now().UTC(), SetsAtOnce: n}
		if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, db), opts); err != nil {
			t.Fatal(err)
		}
		lsn, xid, _ := strings.Cut(before, " ")
		t.Logf("MEASURE %d at once: whole copy %s; sets %s; log and transactions of the whole copy %s; age %s; size %s; deadlocks %s", n, time.Since(started).Round(100*time.Millisecond),
			copyLines(t, ctx, db, `select extract(epoch from max(done_at) - min(done_at))::numeric(10,1)::text || ' s, ' || count(*) || ' steps' from public.loadtest_copy_progress where replica > 0 and (step like 'replicate%' or step like 'room%' or step like 'bulk%')`)[0],
			copyLines(t, ctx, db, `select pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), $1::pg_lsn)) || ' ' || (pg_current_xact_id()::text::bigint - $2::bigint)`, lsn, xid)[0],
			copyLines(t, ctx, db, `select age(datfrozenxid)::text from pg_database where datname = current_database()`)[0],
			copyLines(t, ctx, db, `select pg_size_pretty(pg_database_size(current_database()))`)[0],
			copyLines(t, ctx, db, `select deadlocks::text from pg_stat_database where datname = current_database()`)[0])
	}
}
