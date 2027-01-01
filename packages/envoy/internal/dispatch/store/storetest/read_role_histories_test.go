package storetest

import (
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

func readRoleUnread(t *testing.T, st *store.Store) []string {
	t.Helper()
	rows, err := st.Pool.Query(t.Context(), `
		select c.relname || '.' || a.attname
		  from pg_class c join pg_namespace n on n.oid = c.relnamespace
		  join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		 where n.nspname = 'public' and c.relkind in ('r', 'p', 'v', 'm', 'f') and not c.relispartition
		   and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
		   and not has_column_privilege('dispatch_reader', c.oid, a.attnum, 'SELECT')`)
	if err != nil {
		t.Fatal(err)
	}
	unread, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(unread)
	return unread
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
	making.Go(func() { _, _ = makeFrom(readRoleKept.Key, readRoleKept.Migrate, end, bounded) })
	t.Cleanup(making.Wait)

	st := open(t)
	before := readRoleUnread(t, st)
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	after := readRoleUnread(t, st)

	want := readRoleUnread(t, OpenWithReadRole(t))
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
