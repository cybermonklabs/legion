package storetest

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// readRoleUnread is each column of each table and view of schema public, as <table>.<column>, that
// dispatch_reader cannot read, in order. A partition is read through its partitioned table, and an
// extension's relations keep the grants their extension gives.
func readRoleUnread(t *testing.T, st *store.Store) []string {
	t.Helper()
	rows, err := st.Pool.Query(t.Context(), `
		select c.relname || '.' || a.attname
		  from pg_class c join pg_namespace n on n.oid = c.relnamespace
		  join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		 where n.nspname = 'public' and c.relkind in ('r', 'p', 'v', 'm', 'f') and not c.relispartition
		   and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
		   and not has_column_privilege('dispatch_reader', c.oid, a.attnum, 'SELECT')
		 order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	unread, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return unread
}

// TestEachPendingHistoryEndsWithTheColdGrantsOfTheReadRole: each history in which a migration below
// readRoleColumnsVersion is pending ends its next Migrate with dispatch_reader unable to read the
// same columns as on a database Migrate brought up from empty, the withheld credentials alone. On
// the history that ran the first text of 20261204090404, the role reads messages.send_request_key,
// which that history keeps and a cold database has not.
//
// Control: before the history's Migrate, the census finds more unread columns than the cold
// database's.
func TestEachPendingHistoryEndsWithTheColdGrantsOfTheReadRole(t *testing.T) {
	t.Parallel()
	cold := OpenFrom(t, "this tree's runner with the read role's grants kept (storetest.TestEachPendingHistoryEndsWithTheColdGrantsOfTheReadRole)", func(databaseURL string) error {
		return throughStore(databaseURL, func(ctx context.Context, database *store.Store) error {
			return database.Migrate(ctx)
		})
	})
	want := readRoleUnread(t, cold)
	if !slices.Contains(want, "agent_tokens.token_hash") {
		t.Fatalf("the cold database's census finds %v unread, which holds no withheld credential, so it shows nothing", want)
	}
	for name, open := range map[string]func(testing.TB) *store.Store{
		"the first text of 20261204090404": OpenAtSendRequestKeyColumn,
		"the question map revisions pending": OpenAtQuestionMapRevisionsPending,
		"the version form pending":           OpenBeforeVersionForm,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := open(t)
			if before := readRoleUnread(t, st); len(before) <= len(want) {
				t.Fatalf("control: before the history's Migrate the census finds %d unread columns, want more than the cold database's %d", len(before), len(want))
			}
			if err := st.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := readRoleUnread(t, st); !slices.Equal(got, want) {
				t.Errorf("after the history's Migrate dispatch_reader cannot read %v, want %v as on a cold database", got, want)
			}
		})
	}
}
