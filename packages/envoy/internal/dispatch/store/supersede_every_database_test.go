package store

import (
	"context"
	"flag"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store/supersedecases"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASupersedingMigrationAgreesOnEveryDatabase(t *testing.T) {
	t.Parallel()
	copies := newSupersedeCopies(t)
	embeddedAdmitted := make(chan struct{})
	embeddedSelected := false
	parallel := flag.Lookup("test.parallel").Value.(flag.Getter).Get().(int)
	t.Run("the embedded set", func(t *testing.T) {
		embeddedSelected = true
		if parallel > 1 {
			t.Parallel()
		}
		close(embeddedAdmitted)
		if err := compareSupersededDatabases(t, t.Context(), migrationFiles, supersedecases.Entries, supersedeTests, copies); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("impossible error classification", func(t *testing.T) {
		t.Parallel()
		checkSupersedeImpossibleErrorCases(t)
	})
	t.Run("crafted cases", func(t *testing.T) {
		t.Parallel()
		if embeddedSelected {
			testwait.Receive(t, "the embedded comparison to acquire its parallel slot", embeddedAdmitted)
		}
		for _, tc := range supersedeCraftedCases() {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got := compareSupersededDatabases(t, t.Context(), craftedSet(tc.files), tc.entries, tc.tests, copies)
				if tc.want == nil {
					if got != nil {
						t.Fatal(got)
					}
					return
				}
				if got == nil {
					t.Fatalf("the migration set was accepted; want a failure naming %q", tc.want)
				}
				for _, text := range tc.want {
					if !strings.Contains(got.Error(), text) {
						t.Errorf("%v does not name %q", got, text)
					}
				}
			})
		}
	})
}

type supersedeCraftedCase struct {
	name    string
	files   map[string]string
	entries map[string]supersedecases.Entry
	tests   map[string]supersedeTest
	want    []string
}

func supersedeDirective(name, sql string) string {
	return "-- pgmigrate:supersedes " + name + " sha256:" + pgmigrate.Checksum([]byte(sql)) + "\n"
}

func supersedePair() (map[string]string, map[string]supersedecases.Entry) {
	const l = "0002_old.up.sql"
	files := map[string]string{
		"0001_rows.up.sql": "create table t (id text primary key, body text);",
		l:                  "alter table t add column old text;",
	}
	files["0003_new.up.sql"] = supersedeDirective(l, files[l]) + `create table notes (id text primary key, body text);
		do $$begin if exists (select from information_schema.columns where table_schema='public' and table_name='t' and column_name='old') then
			execute 'insert into notes select id, old from t where old is not null'; end if; end$$;`
	entries := map[string]supersedecases.Entry{"0003_new.up.sql": {
		Objects: []supersedecases.Object{{
			Name:      "column public.t.old",
			RemoveSQL: "alter table t drop column if exists old",
			Reason:    "The old release's nullable column is no longer read by the head.",
		}},
	}}
	return files, entries
}

func supersedeIndependentPairs(n int) (map[string]string, map[string]supersedecases.Entry) {
	files := map[string]string{"0001_rows.up.sql": "create table t (id text primary key, body text);"}
	entries := map[string]supersedecases.Entry{}
	for i := 1; i <= n; i++ {
		l, replacement := fmt.Sprintf("%04d_old_%d.up.sql", i+1, i), fmt.Sprintf("%04d_new_%d.up.sql", i+9, i)
		files[l] = fmt.Sprintf("alter table t add column old_%d text;", i)
		files[replacement] = supersedeDirective(l, files[l]) + fmt.Sprintf(`create table notes_%[1]d (id text primary key, body text);
			do $$begin if exists (select from information_schema.columns where table_schema='public' and table_name='t' and column_name='old_%[1]d') then
				execute 'insert into notes_%[1]d select id, old_%[1]d from t where old_%[1]d is not null'; end if; end$$;`, i)
		entries[replacement] = supersedecases.Entry{
			Objects: []supersedecases.Object{{
				Name:      fmt.Sprintf("column public.t.old_%d", i),
				RemoveSQL: fmt.Sprintf("alter table t drop column if exists old_%d", i),
				Reason:    "The old release's nullable column is no longer read by the head.",
			}},
		}
	}
	return files, entries
}

func supersedeCraftedCases() []supersedeCraftedCase {
	var cases []supersedeCraftedCase
	add := func(name string, change func(map[string]string, map[string]supersedecases.Entry), want ...string) {
		files, entries := supersedePair()
		if change != nil {
			change(files, entries)
		}
		cases = append(cases, supersedeCraftedCase{name: name, files: files, entries: entries, tests: map[string]supersedeTest{"0003_new.up.sql": supersedePairProof()}, want: want})
	}
	add("a pair with a disposable rollback", func(f map[string]string, _ map[string]supersedecases.Entry) {
		f["0003_new.down.sql"] = "drop table notes; delete from schema_migrations where version = 3;"
	})
	for _, control := range []struct{ name, sql, object string }{
		{"a rollback leaves a different schema", "alter table t add column rollback_wrong text;", "rollback_wrong"},
		{"a rollback deletes L's version row", "delete from schema_migrations where version = 2;", "0002_old.up.sql"},
		{"a rollback alters L's version row", "update schema_migrations set applied_checksum = repeat('0', 64) where version = 2;", "0002_old.up.sql"},
		{"a rollback changes L's application time", "update schema_migrations set applied_at = applied_at + interval '1 second' where version = 2;", "0002_old.up.sql"},
		{"a rollback deletes an earlier unrelated version row", "delete from schema_migrations where version = 1;", "0001_rows.up.sql"},
		{"a rollback alters an earlier unrelated version row", "update schema_migrations set checksum = repeat('0', 64) where version = 1;", "0001_rows.up.sql"},
	} {
		add(control.name, func(f map[string]string, _ map[string]supersedecases.Entry) {
			f["0003_new.down.sql"] = "drop table notes; delete from schema_migrations where version = 3; " + control.sql
		}, "rollback", "0003_new.down.sql", control.object)
	}
	add("intervening migration index between L and N is not attributed to N", func(f map[string]string, e map[string]supersedecases.Entry) {
		f["0003_between.up.sql"] = "create index t_body_between on t(body);"
		f["0004_new.up.sql"] = f["0003_new.up.sql"]
		delete(f, "0003_new.up.sql")
		e["0004_new.up.sql"] = e["0003_new.up.sql"]
		delete(e, "0003_new.up.sql")
	})
	cases[len(cases)-1].tests = map[string]supersedeTest{"0004_new.up.sql": supersedePairProof()}
	add("an entry is required", func(_ map[string]string, e map[string]supersedecases.Entry) { delete(e, "0003_new.up.sql") }, "0003_new.up.sql", "entry")
	add("unlisted leftover column fails comparison", func(_ map[string]string, e map[string]supersedecases.Entry) {
		x := e["0003_new.up.sql"]
		x.Objects = nil
		e["0003_new.up.sql"] = x
	}, "schema", "old")
	add("a listed drop cannot hide a lost old reader column", func(f map[string]string, _ map[string]supersedecases.Entry) {
		f["0003_new.up.sql"] += " alter table t drop column if exists old;"
	}, "retention", "0002_old.up.sql", "0003_new.up.sql", "column public.t.old")
	add("a changed old reader type is retained", func(f map[string]string, _ map[string]supersedecases.Entry) {
		f["0003_new.up.sql"] += " do $$begin if exists (select from information_schema.columns where table_name='t' and column_name='old') then alter table t alter column old type varchar(100); end if; end$$;"
	}, "retention", "column public.t.old")
	add("L newly references an existing function that N changes", func(f map[string]string, e map[string]supersedecases.Entry) {
		f["0001_rows.up.sql"] = `create table t (id text primary key, body text);
			create function existing_reader() returns trigger language plpgsql as $$begin new.body = 'old-reader'; return new; end$$;`
		f["0002_old.up.sql"] = "create trigger existing_reader before insert on t for each row execute function existing_reader();"
		f["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", f["0002_old.up.sql"]) +
			"create or replace function existing_reader() returns trigger language plpgsql as $$begin return new; end$$;"
		e["0003_new.up.sql"] = supersedecases.Entry{}
	}, "retention", "0002_old.up.sql", "0003_new.up.sql", "function public.existing_reader()")
	cases[len(cases)-1].tests = map[string]supersedeTest{"0003_new.up.sql": supersedeSharedTableProof()}
	for _, added := range []struct{ name, sql, object string }{
		{"check", "alter table t add constraint old_check check (id <> '') not valid", "constraint public.t.old_check"},
		{"index", "create index old_index on t(id)", "index public.old_index"},
		{"incoming foreign key", "alter table notes add constraint notes_t foreign key (id) references t(id) not valid", "constraint public.notes.notes_t"},
		{"no-op trigger", "create function no_op() returns trigger language plpgsql as $$begin return new; end$$; create trigger no_op before update on t for each row execute function no_op()", "trigger public.t.no_op"},
	} {
		add("a new "+added.name+" affects the old reader table", func(f map[string]string, _ map[string]supersedecases.Entry) {
			f["0003_new.up.sql"] += " " + added.sql + ";"
		}, "retention", added.object)
	}
	add("a rollback cannot assume L ran", func(f map[string]string, _ map[string]supersedecases.Entry) {
		f["0003_new.down.sql"] = "alter table t alter column old drop default; drop table notes;"
	}, "rollback", "0003_new.down.sql", "old")
	for _, n := range []int{2, 4} {
		f, e := supersedeIndependentPairs(n)
		cases = append(cases, supersedeCraftedCase{name: fmt.Sprintf("%d independent pairs", n), files: f, entries: e, tests: supersedeIndependentProofs(n)})
	}
	f, e := supersedeIndependentPairs(4)
	f["0013_new_4.up.sql"] += `do $$begin if not exists (select from information_schema.columns where table_name='t' and column_name in ('old_1','old_2','old_3'))
		and exists (select from information_schema.columns where table_name='t' and column_name='old_4') then alter table t add column four_pair_only text; end if; end$$;`
	cases = append(cases, supersedeCraftedCase{name: "only L1 L2 L3 skipped is broken", files: f, entries: e, tests: supersedeIndependentProofs(4), want: []string{"skipped=[0002_old_1.up.sql 0003_old_2.up.sql 0004_old_3.up.sql]", "four_pair_only"}})
	f, e = supersedeIndependentPairs(2)
	f["0011_new_2.up.sql"] += `do $$begin if not exists (select from information_schema.columns where table_name='t' and column_name='old_2')
		and exists (select from information_schema.columns where table_name='t' and column_name='old_1') then alter table t add column independent_only text; end if; end$$;`
	cases = append(cases, supersedeCraftedCase{name: "independent replacement needs its skipped old migration", files: f, entries: e, tests: supersedeIndependentProofs(2), want: []string{"independent_only"}})
	f, e = supersedeIndependentPairs(2)
	f["0012_later.up.sql"] = `do $$begin if not exists(select from information_schema.columns where table_name='t' and column_name='old_2')
		and exists(select from information_schema.columns where table_name='t' and column_name='old_1') then
		update notes_1 set body = 'one-mix-corruption' where id = 'old-row-1'; end if; end$$;`
	cases = append(cases, supersedeCraftedCase{name: "two pairs have wrong rows only in the applied skipped mix", files: f, entries: e, tests: supersedeIndependentProofs(2), want: []string{"0010_new_1.up.sql", "old-note-1", "skipped=[0003_old_2.up.sql]"}})
	linkedFiles := map[string]string{
		"0001_rows.up.sql":  "create table t (id integer);",
		"0002_old_a.up.sql": "create table a (id integer);",
		"0003_old_b.up.sql": "create table b as select id + 1 as id from a;",
	}
	linkedEntries := map[string]supersedecases.Entry{}
	for i, pair := range [][2]string{{"a", "0002_old_a.up.sql"}, {"b", "0003_old_b.up.sql"}} {
		name, l := fmt.Sprintf("%04d_new_%s.up.sql", i+4, pair[0]), pair[1]
		linkedFiles[name] = supersedeDirective(l, linkedFiles[l]) + fmt.Sprintf(`create table %[1]s_new (id integer); do $$begin if to_regclass('%[1]s') is not null then execute 'insert into %[1]s_new select * from %[1]s'; end if; end$$;`, pair[0])
		linkedEntries[name] = supersedecases.Entry{
			Objects: []supersedecases.Object{{
				Name:      "relation public." + pair[0],
				RemoveSQL: "drop table if exists " + pair[0],
				Reason:    "The head reads the replacement table.",
			}},
		}
	}
	x := linkedEntries["0005_new_b.up.sql"]
	x.Needs = []supersedecases.Need{{Landed: "0003_old_b.up.sql", Requires: "0002_old_a.up.sql"}}
	linkedEntries["0005_new_b.up.sql"] = x
	cases = append(cases, supersedeCraftedCase{name: "linked pairs exclude only impossible histories", files: maps.Clone(linkedFiles), entries: maps.Clone(linkedEntries), tests: supersedeLinkedProofs()})
	falseFiles := maps.Clone(linkedFiles)
	falseFiles["0003_old_b.up.sql"] = "create table b(id integer);"
	falseFiles["0005_new_b.up.sql"] = supersedeDirective("0003_old_b.up.sql", falseFiles["0003_old_b.up.sql"]) + "create table b_new(id integer);"
	cases = append(cases, supersedeCraftedCase{name: "a claimed impossible mix must fail in L2", files: falseFiles, entries: maps.Clone(linkedEntries), tests: supersedeFalseLinkedProofs(), want: []string{"impossible", "0003_old_b.up.sql", "0002_old_a.up.sql"}})
	linkedFiles["0005_new_b.up.sql"] += " do $$begin if to_regclass('a') is not null and to_regclass('b') is not null then raise exception 'linked replacement cannot use applied a'; end if; end$$;"
	cases = append(cases, supersedeCraftedCase{name: "linked replacement works only without L", files: linkedFiles, entries: linkedEntries, tests: supersedeLinkedProofs(), want: []string{"0005_new_b.up.sql", "linked replacement"}})
	for _, reason := range []string{"ACCESS EXCLUSIVE on the serving table violates the lock rule.", ""} {
		files := map[string]string{"0001_rows.up.sql": "create table t (id text primary key, body text, obsolete text);", "0002_drop.up.sql": "alter table t drop column obsolete;"}
		files["0003_leave.up.sql"] = supersedeDirective("0002_drop.up.sql", files["0002_drop.up.sql"]) + "select 1;"
		var want []string
		if reason == "" {
			want = []string{"lock reason", "column public.t.obsolete"}
		}
		cases = append(cases, supersedeCraftedCase{name: "deliberate drop lock reason " + reason, files: files, entries: map[string]supersedecases.Entry{"0003_leave.up.sql": {
			Objects: []supersedecases.Object{{
				Name:           "column public.t.obsolete",
				RemoveSQL:      "alter table t drop column if exists obsolete",
				Reason:         "The head does not read it.",
				PurposefulDrop: true,
				LockReason:     reason,
			}},
		}}, tests: map[string]supersedeTest{"0003_leave.up.sql": supersedeSharedTableProof()}, want: want})
	}
	add("a listed leftover cannot hide a neutralized old reader trigger", func(f map[string]string, e map[string]supersedecases.Entry) {
		f["0002_old.up.sql"] = `create function old_trigger() returns trigger language plpgsql as $$begin new.body = coalesce(new.body, 'neutral'); return new; end$$;
			create trigger old_trigger before insert on t for each row execute function old_trigger();`
		f["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", f["0002_old.up.sql"]) + `
			do $$begin if exists (select from pg_trigger where tgrelid='t'::regclass and tgname='old_trigger') then alter table t disable trigger old_trigger; end if; end$$;`
		e["0003_new.up.sql"] = supersedecases.Entry{Objects: []supersedecases.Object{
			{Name: "trigger public.t.old_trigger", RemoveSQL: "drop trigger if exists old_trigger on t", Reason: "The head no longer needs the trigger."},
			{Name: "function public.old_trigger()", RemoveSQL: "drop function if exists old_trigger()", Reason: "Only the removed trigger references this function."},
		}}
	}, "retention", "trigger public.t.old_trigger")
	cases[len(cases)-1].tests = map[string]supersedeTest{"0003_new.up.sql": supersedeSharedTableProof()}
	colOrderFiles := map[string]string{
		"0001_rows.up.sql":   "create table t (id text primary key, body text);",
		"0002_old.up.sql":    "alter table t add column old text;",
		"0003_middle.up.sql": "alter table t add column middle text;",
	}
	colOrderFiles["0004_new.up.sql"] = supersedeDirective("0002_old.up.sql", colOrderFiles["0002_old.up.sql"]) + "alter table t add column if not exists old text;"
	colOrderEntries := map[string]supersedecases.Entry{"0004_new.up.sql": {}}
	proof := supersedePairProof()
	proof.rows = func(ctx context.Context, db *pgxpool.Pool, ran func(string) bool) error {
		if err := supersedePairTableRows(ctx, db, ran("0002_old.up.sql")); err != nil {
			return err
		}
		return supersedeTextWrites(ctx, db, "t")
	}
	cases = append(cases, supersedeCraftedCase{name: "column order is part of the schema", files: colOrderFiles, entries: colOrderEntries, tests: map[string]supersedeTest{"0004_new.up.sql": proof}, want: []string{"schema", "old", "middle"}})
	cases = append(cases, supersedeAssertionCases()...)
	cases = append(cases, supersedeNeedCases()...)
	cases = append(cases, supersedeOwnershipCases()...)
	cases = append(cases, supersedeRollbackModeCases()...)
	cases = append(cases, supersedeSequenceDefinitionCases()...)
	return append(cases, supersedeSchemaCases()...)
}
