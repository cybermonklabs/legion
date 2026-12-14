package main

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// An ALTER TABLE … ATTACH PARTITION checks the rows of the table it attaches against the partition
// bound, and so evaluates the partitioned table's partition-key expression over them; with a default
// partition, it also checks that partition's rows against the new bound. A CREATE TABLE … PARTITION
// OF a table with a default partition does the same. PostgreSQL runs the key expression's functions
// at that statement, so the check judges them before it, as for any statement that runs a stored
// expression. A file whose function names a table that its temporary table holds until the file
// drops it, and that makes the temporary table again before it ends, is refused at the statement,
// and the rows of another owner's table stay as they were.
func TestAStatementThatRunsAPartitionKeyOverExistingRowsIsJudgedAsTheStatementsOwn(t *testing.T) {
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
		writeRefusal = `cannot write or alter table "events"`
		// issues_imm is the immutable function a partition key may call; it calls a volatile one.
		clearEvents = `create temp table events (id int);
			create function public.issues_del_ev() returns int language sql as $$ with d as (delete from events returning 1) select coalesce((select 1 from d limit 1), 1) $$;
			create function public.issues_imm(anyelement) returns int language sql immutable as $$ select public.issues_del_ev() $$;
			`
		touchIssues = `create function public.issues_ok() returns int language sql as $$ with u as (update public.issues set id = id returning 1) select coalesce((select 1 from u limit 1), 1) $$;
			create function public.issues_imm(anyelement) returns int language sql immutable as $$ select public.issues_ok() $$;
			`
		dropTemporary = "drop table pg_temp.events;\n"
		makeTemporary = "\ncreate temp table events (id int);"
	)
	for _, row := range []struct {
		name, sql string
		refusal   string // Text the refusal holds, or "" where the file passes.
	}{
		{"attach a table whose row the key expression runs over", clearEvents + `create table public.issues_p (id int) partition by range ((public.issues_imm(id)));
			create table public.issues_c (id int);
			insert into public.issues_c values (1);
			` + dropTemporary + `alter table public.issues_p attach partition public.issues_c for values from (minvalue) to (maxvalue);` + makeTemporary, writeRefusal},
		{"attach a table to a parent whose default partition holds a row", clearEvents + `create table public.issues_p (id int) partition by range ((public.issues_imm(id)));
			create table public.issues_d partition of public.issues_p default;
			insert into public.issues_p values (1);
			create table public.issues_c (id int);
			` + dropTemporary + `alter table public.issues_p attach partition public.issues_c for values from (10) to (20);` + makeTemporary, writeRefusal},
		{"create a partition of a parent whose default partition holds a row", clearEvents + `create table public.issues_p (id int) partition by range ((public.issues_imm(id)));
			create table public.issues_d partition of public.issues_p default;
			insert into public.issues_p values (1);
			` + dropTemporary + `create table public.issues_c partition of public.issues_p for values from (10) to (20);` + makeTemporary, writeRefusal},
		{"attach a table, the key expression calls the owner's function", touchIssues + `create table public.issues_p (id int) partition by range ((public.issues_imm(id)));
			create table public.issues_c (id int);
			insert into public.issues_c values (1);
			alter table public.issues_p attach partition public.issues_c for values from (minvalue) to (maxvalue);`, ""},
		{"create a partition, the key expression calls the owner's function", touchIssues + `create table public.issues_p (id int) partition by range ((public.issues_imm(id)));
			create table public.issues_d partition of public.issues_p default;
			insert into public.issues_p values (1);
			create table public.issues_c partition of public.issues_p for values from (10) to (20);`, ""},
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
					err = judgeNonTransactional(t, ctx, run, records, testFile, "-- owner: issues\n"+row.sql)
					if row.refusal != "" {
						if err == nil || !strings.Contains(err.Error(), row.refusal) {
							t.Errorf("refusal = %v, want %q", err, row.refusal)
						}
					} else if err != nil {
						t.Errorf("valid file refused: %v", err)
					}
					conn, err := pgx.Connect(ctx, run.url)
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Close(ctx)
					var got []int32
					if err := conn.QueryRow(ctx, "select coalesce(array_agg(id order by id), '{}') from public.events").Scan(&got); err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(got, want) && !(len(want) == 0 && len(got) == 0) {
						t.Errorf("public.events after the check = %v, want unchanged rows %v", got, want)
					}
				})
			}
		})
	}
}

// The other statements that scan existing rows (rebuiltTables) run what they run over them at the
// statement too: an ATTACH PARTITION builds each index of the parent that the attached table has no
// match for, checks the rows of the attached table's own partitions, and checks the partition key of
// each ancestor of the parent; a new check constraint and a partition bound run what the statement's
// text holds. For each, a file whose function names a table its temporary table holds until the file
// drops it is refused at the statement, and the rows of another owner's table stay as they were; the
// same statement over the owner's own function passes.
func TestEachStatementThatScansExistingRowsRunsWhatItEvaluatesAsItsOwn(t *testing.T) {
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
		writeRefusal = `cannot write or alter table "events"`
		clearEvents  = `create temp table events (id int);
			create function public.issues_del_ev() returns int language sql as $$ with d as (delete from events returning 1) select coalesce((select 1 from d limit 1), 1) $$;
			create function public.issues_imm(anyelement) returns int language sql immutable as $$ select public.issues_del_ev() $$;
			`
		touchIssues = `create function public.issues_ok() returns int language sql as $$ with u as (update public.issues set id = id returning 1) select coalesce((select 1 from u limit 1), 1) $$;
			create function public.issues_imm(anyelement) returns int language sql immutable as $$ select public.issues_ok() $$;
			`
		dropTemporary = "drop table pg_temp.events;\n"
		makeTemporary = "\ncreate temp table events (id int);"
	)
	rows := []struct {
		name, sql string
		refusal   string // Text the refusal holds, or "" where the file passes.
	}{
		{"attach a table on which the parent's index expression is built", clearEvents + `create table public.issues_p (id int) partition by range (id);
			create index issues_p_imm on public.issues_p ((public.issues_imm(id)));
			create table public.issues_c (id int);
			insert into public.issues_c values (1);
			` + dropTemporary + `alter table public.issues_p attach partition public.issues_c for values from (minvalue) to (maxvalue);` + makeTemporary, writeRefusal},
		{"attach a table on which the parent's index expression, the owner's function, is built", touchIssues + `create table public.issues_p (id int) partition by range (id);
			create index issues_p_imm on public.issues_p ((public.issues_imm(id)));
			create table public.issues_c (id int);
			insert into public.issues_c values (1);
			alter table public.issues_p attach partition public.issues_c for values from (minvalue) to (maxvalue);`, ""},
		{"attach a table on which the parent's index predicate is built", clearEvents + `create table public.issues_p (id int) partition by range (id);
			create index issues_p_imm on public.issues_p (id) where public.issues_imm(id) > 0;
			create table public.issues_c (id int);
			insert into public.issues_c values (1);
			` + dropTemporary + `alter table public.issues_p attach partition public.issues_c for values from (minvalue) to (maxvalue);` + makeTemporary, writeRefusal},
		{"attach a partitioned table whose partition holds a row the key runs over", clearEvents + `create table public.issues_p (id int) partition by range ((public.issues_imm(id)));
			create table public.issues_c (id int) partition by list (id);
			create table public.issues_c1 partition of public.issues_c for values in (1);
			insert into public.issues_c values (1);
			` + dropTemporary + `alter table public.issues_p attach partition public.issues_c for values from (minvalue) to (maxvalue);` + makeTemporary, writeRefusal},
		{"attach a table to a partition whose parent's key runs over the row", clearEvents + `create table public.issues_g (id int) partition by range ((public.issues_imm(id)));
			create table public.issues_p partition of public.issues_g for values from (minvalue) to (maxvalue) partition by range (id);
			create table public.issues_c (id int);
			insert into public.issues_c values (1);
			` + dropTemporary + `alter table public.issues_p attach partition public.issues_c for values from (minvalue) to (maxvalue);` + makeTemporary, writeRefusal},
		{"attach a table to a partition whose parent's key is the owner's function", touchIssues + `create table public.issues_g (id int) partition by range ((public.issues_imm(id)));
			create table public.issues_p partition of public.issues_g for values from (minvalue) to (maxvalue) partition by range (id);
			create table public.issues_c (id int);
			insert into public.issues_c values (1);
			alter table public.issues_p attach partition public.issues_c for values from (minvalue) to (maxvalue);`, ""},
		{"add a check constraint whose expression runs over the rows", clearEvents + `create table public.issues_t (id int);
			insert into public.issues_t values (1);
			` + dropTemporary + `alter table public.issues_t add constraint issues_t_check check (public.issues_imm(id) > 0);` + makeTemporary, writeRefusal},
		{"add a check constraint over the rows that calls the owner's function", touchIssues + `create table public.issues_t (id int);
			insert into public.issues_t values (1);
			alter table public.issues_t add constraint issues_t_check check (public.issues_imm(id) > 0);`, ""},
		{"create a partition whose bound calls a write", clearEvents + `create table public.issues_p (id int) partition by range (id);
			` + dropTemporary + `create table public.issues_c partition of public.issues_p for values from (public.issues_del_ev()) to (10);` + makeTemporary, writeRefusal},
		{"create a partition whose bound calls the owner's function", touchIssues + `create table public.issues_p (id int) partition by range (id);
			create table public.issues_c partition of public.issues_p for values from (public.issues_ok()) to (10);`, ""},
	}
	for _, row := range rows {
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
					err = judgeNonTransactional(t, ctx, run, records, testFile, "-- owner: issues\n"+row.sql)
					if row.refusal != "" {
						if err == nil || !strings.Contains(err.Error(), row.refusal) {
							t.Errorf("refusal = %v, want %q", err, row.refusal)
						}
					} else if err != nil {
						t.Errorf("valid file refused: %v", err)
					}
					conn, err := pgx.Connect(ctx, run.url)
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Close(ctx)
					var got []int32
					if err := conn.QueryRow(ctx, "select coalesce(array_agg(id order by id), '{}') from public.events").Scan(&got); err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(got, want) && !(len(want) == 0 && len(got) == 0) {
						t.Errorf("public.events after the check = %v, want unchanged rows %v", got, want)
					}
				})
			}
		})
	}
}
