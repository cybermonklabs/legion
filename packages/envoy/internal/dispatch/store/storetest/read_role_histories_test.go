package storetest

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func TestEachPendingHistoryEndsWithTheColdGrantsOfTheReadRole(t *testing.T) {
	t.Parallel()
	cold := OpenWithReadRole(t)
	want := readRoleUnread(t, cold)
	if !slices.Contains(want, "agent_tokens.token_hash") {
		t.Fatalf("the cold database's census finds %v unread, which holds no withheld credential, so it shows nothing", want)
	}
	want = want[:len(want)-1]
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
