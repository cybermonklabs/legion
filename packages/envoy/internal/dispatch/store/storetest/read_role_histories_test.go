package storetest

import (
	"context"
	"io/fs"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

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
		"the first text of 20261204090404":   OpenAtSendRequestKeyColumn,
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

func TestPendingHistoriesPlanFromCompatibleBaselines(t *testing.T) {
	t.Parallel()
	for _, history := range []struct {
		name         string
		set          func() (fs.FS, error)
		incompatible func(int) bool
	}{
		{
			name: "send_request_key_column",
			set:  sendRequestKeyColumnSet,
			incompatible: func(version int) bool {
				return version == 20261204090404 || version == 20261206082611 || version >= 20261224052013
			},
		},
		{
			name: "question_map_revisions_pending",
			set:  func() (fs.FS, error) { return questionMapRevisionsSet(false) },
			incompatible: func(version int) bool {
				return version >= 20261203165018 && version <= 20261203165027 || version >= 20261224052013
			},
		},
	} {
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			set, err := history.set()
			if err != nil {
				t.Fatal(err)
			}
			migrations, err := pgmigrate.LoadBuilt(set, "migrations")
			if err != nil {
				t.Fatalf("load the history: %v", err)
			}
			ordinary, err := pgmigrate.LoadBuilt(pgmigrate.WithoutBaselines(set, "migrations"), "migrations")
			if err != nil {
				t.Fatalf("load the history without baselines: %v", err)
			}
			all := func(int) bool { return true }
			plan := pgmigrate.PlanRun(migrations, nil, all)
			control := pgmigrate.PlanRun(ordinary, nil, all)
			if plan.Baseline == nil {
				t.Fatal("the empty history plan selects no compatible baseline")
			}
			if plan.Len() >= control.Len() {
				t.Errorf("the baseline plan has %d executions, want fewer than the ordinary history's %d", plan.Len(), control.Len())
			}
			for _, migration := range migrations {
				if migration.Baseline == nil {
					continue
				}
				for _, covered := range migration.Baseline.Covers {
					if history.incompatible(covered.Version) {
						t.Errorf("baseline %s covers omitted or replaced migration %s", migration.Name, covered.Identity.Name)
					}
				}
			}
			t.Logf("baseline %s: %d executions; the same history without baselines: %d", plan.Baseline.Name, plan.Len(), control.Len())
		})
	}
}
