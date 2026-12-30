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

// coldCensus is what readRoleUnreadOn read on the build of Open's template that this process
// made, once this tree's runner had migrated that empty database and before templateSteps revoked
// the read role's grants (openMigrated): the census of a database the runner migrated from empty.
var coldCensus struct {
	sync.Mutex
	taken  bool
	unread []string
	err    error
}

func init() { openMigrated = takeColdCensus }

func takeColdCensus(ctx context.Context, database *store.Store) {
	unread, err := readRoleUnreadOn(ctx, database.Pool)
	coldCensus.Lock()
	defer coldCensus.Unlock()
	coldCensus.taken, coldCensus.unread, coldCensus.err = true, unread, err
}

// coldUnread is the census of a database this tree's runner migrated from empty with the read
// role's grants kept. Where this process made Open's template, whose build is that Migrate of an
// empty database, it is the census read on that build before templateSteps (coldCensus), and no
// second database is migrated for it. Where this process found Open's template made by another,
// it reads a database migrated here (OpenWithReadRole).
func coldUnread(t *testing.T) []string {
	t.Helper()
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	if _, err := makeOpen(end, bounded); err != nil {
		t.Fatalf("prepare Open's template: %v", err)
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
	t.Log("another process made Open's template, so the cold census is read on an empty database migrated here")
	return readRoleUnread(t, OpenWithReadRole(t))
}

func TestEachPendingHistoryEndsWithTheColdGrantsOfTheReadRole(t *testing.T) {
	t.Parallel()
	want := coldUnread(t)
	if !slices.Contains(want, "agent_tokens.token_hash") {
		t.Fatalf("the cold database's census finds %v unread, which holds no withheld credential, so it shows nothing", want)
	}
	for name, history := range map[string]struct {
		open   func(testing.TB) *store.Store
		unread []string
	}{
		"the first text of 20261204090404":   {open: OpenAtSendRequestKeyColumn, unread: []string{"messages.send_request_key"}},
		"the question map revisions pending": {open: OpenAtQuestionMapRevisionsPending},
		"the version form pending":           {open: OpenBeforeVersionForm},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := slices.Sorted(slices.Values(slices.Concat(want, history.unread)))
			st := history.open(t)
			if before := readRoleUnread(t, st); len(before) <= len(want) {
				t.Fatalf("control: before the history's Migrate the census finds %d unread columns, want more than the cold database's %d", len(before), len(want))
			}
			if err := st.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := readRoleUnread(t, st); !slices.Equal(got, want) {
				t.Errorf("after the history's Migrate dispatch_reader cannot read %v, want %v: a cold database's, and %v", got, want, history.unread)
			}
		})
	}
}
