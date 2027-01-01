package storetest

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func readRoleUnread(t *testing.T, st *store.Store) []string {
	t.Helper()
	unread, err := readRoleUnreadOn(t.Context(), st.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return unread
}

func readRoleUnreadOn(ctx context.Context, q store.Queryer) ([]string, error) {
	rows, err := q.Query(ctx, `
		select c.relname || '.' || a.attname
		  from pg_class c join pg_namespace n on n.oid = c.relnamespace
		  join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		 where n.nspname = 'public' and c.relkind in ('r', 'p', 'v', 'm', 'f') and not c.relispartition
		   and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
		   and not has_column_privilege('dispatch_reader', c.oid, a.attnum, 'SELECT')`)
	if err != nil {
		return nil, err
	}
	unread, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	slices.Sort(unread)
	return unread, nil
}

var coldCensus struct {
	sync.Mutex
	taken  bool
	unread []string
	err    error
}

func init() { openMigrated = takeColdCensus }

func takeColdCensus(ctx context.Context, database *store.Store) {
	coldCensus.Lock()
	defer coldCensus.Unlock()
	if coldCensus.taken && coldCensus.err == nil {
		return
	}
	coldCensus.unread, coldCensus.err = readRoleUnreadOn(ctx, database.Pool)
	coldCensus.taken = true
	if n := len(coldCensus.unread); n > 0 {
		coldCensus.unread = coldCensus.unread[:n-1]
	}
}

func coldUnread(t *testing.T) []string {
	t.Helper()
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	if _, err := makeOpen(end, bounded); err != nil {
		t.Logf("Open's template was not made (%v); the cold census does not depend on it", err)
	}
	coldCensus.Lock()
	taken, unread, err := coldCensus.taken, coldCensus.unread, coldCensus.err
	coldCensus.Unlock()
	if taken {
		if err != nil {
			t.Fatalf("read the census on the build of Open's template, once migrated: %v", err)
		}
		t.Log("the cold census is the one read on the build of Open's template that this process made, once migrated")
		return unread
	}
	t.Log("no build of Open's template in this process read the census, so it is read on an empty database migrated here")
	return readRoleUnread(t, OpenWithReadRole(t))
}

func TestAHistoryAtTheFirstSendRequestKeyColumnEndsWithTheColdGrantsOfTheReadRole(t *testing.T) {
	t.Parallel()
	requireColdGrantsAfterMigrate(t, OpenAtSendRequestKeyColumn, "messages.send_request_key")
}

func TestAHistoryBeforeTheQuestionMapRevisionsEndsWithTheColdGrantsOfTheReadRole(t *testing.T) {
	t.Parallel()
	requireColdGrantsAfterMigrate(t, OpenAtQuestionMapRevisionsPending)
}

func TestAHistoryBeforeTheVersionFormEndsWithTheColdGrantsOfTheReadRole(t *testing.T) {
	t.Parallel()
	requireColdGrantsAfterMigrate(t, OpenBeforeVersionForm)
}

func requireColdGrantsAfterMigrate(t *testing.T, open func(testing.TB) *store.Store, unread ...string) {
	t.Helper()
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	var making sync.WaitGroup
	making.Go(func() {
		_, _ = makeOpen(end, bounded)
		coldCensus.Lock()
		taken := coldCensus.taken
		coldCensus.Unlock()
		if !taken {
			_, _ = makeFrom(readRoleKept.Key, readRoleKept.Migrate, end, bounded)
		}
	})
	t.Cleanup(making.Wait)

	st := open(t)
	before := readRoleUnread(t, st)
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	after := readRoleUnread(t, st)

	want := coldUnread(t)
	if !slices.Contains(want, "agent_tokens.token_hash") {
		t.Fatalf("the cold database's census finds %v unread, which holds no withheld credential, so it shows nothing", want)
	}
	want = slices.Sorted(slices.Values(slices.Concat(want, unread)))
	if len(before) <= len(want) {
		t.Fatalf("control: before the history's Migrate the census finds %d unread columns, want more than the cold database's %d", len(before), len(want))
	}
	if !slices.Equal(after, want) {
		t.Errorf("after the history's Migrate dispatch_reader cannot read %v, want %v: a cold database's, and %v", after, want, unread)
	}
}
