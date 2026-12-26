package store

import "testing"

func TestTheGuardRefusesUnprovedTemplateSchemasAndOuterQueryCreations(t *testing.T) {
	t.Parallel()
	rig := newGuardRig(t)
	for _, text := range []string{
		"do $$ begin execute format('truncate only (%I.t)', 'ib_other'); end $$",
		"do $$ begin execute format('truncate only (%I.%I)', 'ib_other', 't'); end $$",
		"do $$ begin execute format('update %I.t set a = 2', 'ib_other'); end $$",
		"(select 1 as a into ib_other.created)",
		"((select 1 as a into ib_other.created))",
		"(select 1 as a into temporary created)",
		"create table created (a integer references ib_other.t (a))",
		"alter table things add column ib_ref integer references ib_other.t (a)",
		"alter table things add constraint ib_ref foreign key (a) references ib_other.t (a)",
	} {
		t.Run(text, func(t *testing.T) {
			row := guardRow{
				direct:  []string{"create schema ib_other; create table ib_other.t (a integer primary key); insert into ib_other.t values (1)"},
				pending: []string{"create table marker_syntax (a integer)", text},
				refused: []string{"public"},
			}
			outcome := rig.run(t, row)
			var rows, value, versions int
			var created bool
			if err := outcome.store.Pool.QueryRow(t.Context(), `select (select count(*) from ib_other.t),
				(select coalesce(sum(a), 0) from ib_other.t),
				(select count(*) from schema_migrations where version >= 200),
				exists (select from pg_class where relname in ('created', 'marker_syntax')
					and relnamespace in ('public'::regnamespace, 'ib_other'::regnamespace))`).Scan(&rows, &value, &versions, &created); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || value != 1 || versions != 0 || created {
				t.Errorf("refused run left rows=%d value=%d versions=%d created=%t; want 1, 1, 0, false", rows, value, versions, created)
			}
			outcome.check(t, row)
		})
	}
}

func TestAddedMigrationsFixtureIsolatesPlaceholderCallsInJoinConditions(t *testing.T) {
	t.Parallel()
	for _, function := range []string{"gin_clean_pending_list", "query_to_xml"} {
		for _, name := range []string{"%I", "pg_catalog.%I", "%I.%I"} {
			t.Run(function+"/"+name, func(t *testing.T) {
				arguments := "'" + function + "'"
				if name == "%I.%I" {
					arguments = "'pg_catalog', " + arguments
				}
				text := "do $$ begin execute format('select 1 from (values (1)) l join (values (1)) r on " + name + " (%L) > 0', " + arguments + ", 'transfer_search_idx'); end $$"
				if route := readTemplateMigrationRoute(text); !route.isolated || !route.addedIsolated {
					t.Errorf("a consumed unknown callable selected shared execution: %+v", route)
				}
			})
		}
	}
}
