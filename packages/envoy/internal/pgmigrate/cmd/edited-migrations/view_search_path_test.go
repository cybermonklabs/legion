package main

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// A read of a view runs the calls its query holds, and an insert runs the calls of each column
// default it fills, though neither call is spelled in the statement. So a body that reads such a
// view or fills such a default changes search_path before its next command runs, as a call of
// set_config in the body itself does, and a statement that reads a view whose query calls a
// function writes what that function's body writes. The check refuses each file, and the rows of
// another owner's table stay as they were.
func TestACallAViewOrADefaultHoldsIsReadAsTheStatementsOwn(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create table issues (id int); create table events (id int);`})
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "events": "platform"})
	ctx := context.Background()
	template, err := scratch.template(ctx, history)
	if err != nil {
		t.Fatal(err)
	}
	const (
		pathRefusal  = "search_path"
		writeRefusal = `cannot write or alter table "events"`
	)
	for _, row := range []struct {
		name, sql string
		refusal   string // Text the refusal holds.
	}{
		{"a block reads a view that calls set_config", `create temp view v_path as select pg_catalog.set_config('search_path', 'public, pg_temp', false);
			do $$ begin perform * from v_path; delete from events; end $$;`, pathRefusal},
		{"a block reads a view that calls a helper that calls set_config", `create function public.issues_set_path() returns text language sql as $$ select pg_catalog.set_config('search_path', 'public, pg_temp', false) $$;
			create temp view v_path as select public.issues_set_path();
			do $$ begin perform * from v_path; delete from events; end $$;`, pathRefusal},
		{"a block fills a default that calls set_config", `create temp table t_def (x text default pg_catalog.set_config('search_path', 'public, pg_temp', false));
			do $$ begin insert into t_def default values; delete from events; end $$;`, pathRefusal},
		{"a statement reads a view whose call writes another owner's table", `create function public.issues_del_ev() returns int language sql as $$ delete from events returning 1 $$;
			create temp view v_del as select public.issues_del_ev();
			drop table pg_temp.events;
			select * from v_del;`, writeRefusal},
		{"a statement fills a default whose call writes another owner's table", `create function public.issues_del_ev() returns int language sql as $$ delete from events returning 1 $$;
			create temp table t_def (x int default public.issues_del_ev());
			drop table pg_temp.events;
			insert into t_def default values;`, writeRefusal},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, sentinel := range []bool{false, true} {
				name := "empty"
				if sentinel {
					name = "sentinels"
				}
				t.Run(name, func(t *testing.T) {
					run, err := scratch.newRun(ctx, template, slices.Collect(maps.Keys(records.Owners)))
					if err != nil {
						t.Fatal(err)
					}
					defer func() {
						if err := run.close(); err != nil {
							t.Error(err)
						}
					}()
					if err := run.markBase(ctx, records, records); err != nil {
						t.Fatal(err)
					}
					var want []int32
					if sentinel {
						if err := judgeNonTransactional(t, ctx, run, records, "20000000000000_sentinels.up.sql", "-- owner: platform\ninsert into public.events values (41), (42);"); err != nil {
							t.Fatalf("earlier platform file: %v", err)
						}
						want = []int32{41, 42}
					}
					err = judgeNonTransactional(t, ctx, run, records, testFile, "-- owner: issues\ncreate temp table events (id int);\n"+row.sql)
					if err == nil || !strings.Contains(err.Error(), row.refusal) {
						t.Errorf("refusal = %v, want a refusal holding %q", err, row.refusal)
					}
					conn, err := pgx.Connect(ctx, run.url)
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Close(ctx)
					var got []int32
					if err := conn.QueryRow(ctx, "select array_agg(id order by id) from public.events").Scan(&got); err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(got, want) {
						t.Errorf("public.events after the check = %v, want unchanged sentinel rows %v", got, want)
					}
				})
			}
		})
	}
}
