//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADeferredSearchBuildFreesItsPartiallyTakenKeysBeforeClosing(t *testing.T) {
	t.Parallel()
	for _, held := range []indexBuildKey{meaningVectorsIndexBuildKey, indexRetirementKey} {
		t.Run(held.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openTestStore(t)
			otherTaskExec(t, database, "drop index search_items_kind_written_at")
			free := holdKey(t, database, held.number(), false)
			defer free()
			gate := newOwedBoundaryGate(func(data pgx.TraceQueryStartData) bool {
				unlock, _ := searchIndexBuildKey.lock.Unlock().SQL()
				return data.SQL == unlock && slices.Contains(data.Args, any(int64(SearchIndexLockKey)))
			})
			defer gate.open()
			building := owedStoreAtBoundary(t, database, gate)
			answered := make(chan searchBuildAnswer, 1)
			go func() { built, err := building.BuildSearchIndexes(ctx); answered <- searchBuildAnswer{built, err} }()
			testwait.Receive(t, "the search build's own unlock while its session is open", gate.arrived)
			tryer := connectForTest(t, ctx, database)
			for _, other := range []indexBuildKey{meaningVectorsIndexBuildKey, indexRetirementKey} {
				if other.number() != held.number() && !keyFree(t, tryer, other.number()) {
					t.Errorf("the deferred build still holds %s before closing", other.name)
				}
			}
			gate.open()
			if answer := testwait.Receive(t, "the deferred search build", answered); !errors.Is(answer.err, ErrIndexBuildDeferred) || len(answer.built) != 0 {
				t.Fatalf("the search build = %+v, want a deferral and no build", answer)
			}
		})
	}
}

func TestAFailedTakeReportsTheSessionKeysItAlreadyTook(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := openStepTestStore(t)
	conn := connectForTest(t, ctx, database)
	refused := indexRetirementKey
	otherTaskConnExec(t, conn, `create function public.pg_try_advisory_lock(k bigint) returns boolean language plpgsql as $$
begin
	if k = `+strconv.FormatInt(refused.number(), 10)+` then raise exception 'the test refuses the second key' using errcode = 'query_canceled'; end if;
	return pg_catalog.pg_try_advisory_lock(k);
end $$;
set search_path = public, pg_catalog`)
	keys := []indexBuildKey{meaningVectorsIndexBuildKey, refused}
	taken, err := takeIndexBuildKeys(ctx, conn, keys...)
	if !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("take = %v, want SQLSTATE %s", err, pgerrcode.QueryCanceled)
	}
	if len(taken) != 1 || taken[0].number() != keys[0].number() {
		t.Fatalf("the failed take returned %v; want %s, which remains held", taken, keys[0].name)
	}
	for _, key := range taken {
		if err := database.unlockKey(conn, key, key.name); err != nil {
			t.Fatal(err)
		}
	}
	if !keyFree(t, connectForTest(t, context.Background(), database), keys[0].number()) {
		t.Fatal("the first key stayed held after the failed take's cleanup")
	}
}
