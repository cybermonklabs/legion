//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestADeferredSearchBuildFreesItsPartiallyTakenKeysBeforeClosing(t *testing.T) {
	t.Parallel()
	for _, held := range []indexBuildKey{meaningVectorsIndexBuildKey, indexRetirementKey} {
		t.Run(held.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openTestStore(t)
			otherTaskExec(t, database, "drop index search_items_kind_written_at")
			free := holdKey(t, database, held.key, false)
			defer free()
			gate := newOwedBoundaryGate(func(data pgx.TraceQueryStartData) bool {
				return data.SQL == keyUnlock && slices.Contains(data.Args, any(int64(SearchIndexLockKey)))
			})
			defer gate.open()
			building := owedStoreAtBoundary(t, database, gate)
			answered := make(chan searchBuildAnswer, 1)
			go func() { built, err := building.BuildSearchIndexes(ctx); answered <- searchBuildAnswer{built, err} }()
			testwait.Receive(t, "the search build's own unlock while its session is open", gate.arrived)
			tryer := connectForTest(t, ctx, database)
			for _, other := range []indexBuildKey{meaningVectorsIndexBuildKey, indexRetirementKey} {
				if other != held && !keyFree(t, tryer, other.key) {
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
	otherTaskConnExec(t, conn, `create function public.pg_try_advisory_lock(k bigint) returns boolean language plpgsql as $$
begin
	if k = 102 then raise exception 'the test refuses the second key' using errcode = 'query_canceled'; end if;
	return pg_catalog.pg_try_advisory_lock(k);
end $$;
set search_path = public, pg_catalog`)
	keys := []indexBuildKey{{101, "the first key"}, {102, "the refused key"}}
	taken, err := takeIndexBuildKeys(ctx, conn, keys...)
	if !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("take = %v, want SQLSTATE %s", err, pgerrcode.QueryCanceled)
	}
	if !slices.Equal(taken, keys[:1]) {
		t.Fatalf("the failed take returned %v; want the first key, which remains held", taken)
	}
	for _, key := range taken {
		if err := database.unlockKey(conn, key.key, key.name); err != nil {
			t.Fatal(err)
		}
	}
	if !keyFree(t, connectForTest(t, context.Background(), database), keys[0].key) {
		t.Fatal("the first key stayed held after the failed take's cleanup")
	}
}
