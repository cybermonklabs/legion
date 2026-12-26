package store

import (
	"flag"
	"fmt"
	"maps"
	"strings"
	"testing"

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
		if err := compareSupersededDatabases(t, t.Context(), migrationFiles, supersedecases.Entries, copies); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("crafted cases", func(t *testing.T) {
		t.Parallel()
		if embeddedSelected {
			testwait.Receive(t, "the embedded comparison to acquire its parallel slot", embeddedAdmitted)
		}
		for _, tc := range supersedeCraftedCases() {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got := compareSupersededDatabases(t, t.Context(), craftedSet(tc.files), tc.entries, copies)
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
		t.Run("probe isolation catches rolled-back sequence mutation on original", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			files, entries := supersedePair()
			store := openEmptyTestStore(t)
			if err := store.migrate(ctx, craftedSet(files)); err != nil {
				t.Fatal(err)
			}
			before, err := readSupersedeState(ctx, store)
			if err != nil {
				t.Fatal(err)
			}
			tx, err := store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, "insert into t(id, body) values (nextval('probe_draw')::text, 'rolled-back')"); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatal(err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			pair := supersedePairCase{
				old:   pgmigrate.Migration{Name: "0002_old.up.sql"},
				next:  pgmigrate.Migration{Name: "0003_new.up.sql"},
				entry: entries["0003_new.up.sql"],
			}
			got := requireSupersedeState(ctx, store, before, pair, "original after rolled-back probe")
			if got == nil {
				t.Fatal("rolled-back sequence write on original database passed original-state check, want failure")
			}
			for _, text := range []string{"original-state check", "0002_old.up.sql", "0003_new.up.sql", "sequence state"} {
				if !strings.Contains(got.Error(), text) {
					t.Errorf("%v does not name %q", got, text)
				}
			}
		})
	})
}

type supersedeCraftedCase struct {
	name    string
	files   map[string]string
	entries map[string]supersedecases.Entry
	want    []string
}

func supersedeDirective(name, sql string) string {
	return "-- pgmigrate:supersedes " + name + " sha256:" + pgmigrate.Checksum([]byte(sql)) + "\n"
}

func supersedePair() (map[string]string, map[string]supersedecases.Entry) {
	const l = "0002_old.up.sql"
	files := map[string]string{
		"0001_rows.up.sql": "create table t (id text primary key, body text); create sequence probe_draw start 100;",
		l:                  "alter table t add column old text;",
	}
	files["0003_new.up.sql"] = supersedeDirective(l, files[l]) + `create table notes (id text primary key, body text);
		do $$begin if exists (select from information_schema.columns where table_schema='public' and table_name='t' and column_name='old') then
			execute 'insert into notes select id, old from t where old is not null'; end if; end$$;`
	entries := map[string]supersedecases.Entry{"0003_new.up.sql": {
		OldRows: "update t set old = 'named' where id = (select min(id) from t);",
		NewRows: "insert into notes select id, 'named' from t order by id limit 1;",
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
			OldRows: fmt.Sprintf("update t set old_%d = 'named' where id = (select min(id) from t)", i),
			NewRows: fmt.Sprintf("insert into notes_%d select id, 'named' from t order by id limit 1", i),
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
		cases = append(cases, supersedeCraftedCase{name, files, entries, want})
	}
	add("a pair with a disposable rollback", func(f map[string]string, _ map[string]supersedecases.Entry) {
		f["0003_new.down.sql"] = "drop table notes; delete from schema_migrations where version = 3;"
	})
	add("intervening migration index between L and N is not attributed to N", func(f map[string]string, e map[string]supersedecases.Entry) {
		f["0003_between.up.sql"] = "create index t_body_between on t(body);"
		f["0004_new.up.sql"] = f["0003_new.up.sql"]
		delete(f, "0003_new.up.sql")
		e["0004_new.up.sql"] = e["0003_new.up.sql"]
		delete(e, "0003_new.up.sql")
	})
	for _, differentParent := range []bool{false, true} {
		name := "initially empty later parents support NOT NULL child end writes"
		var want []string
		if differentParent {
			name = "different later parent rows fail child end writes"
			want = []string{"end writes", "late_child", "parent_id"}
		}
		add(name, func(f map[string]string, _ map[string]supersedecases.Entry) {
			f["0004_later.up.sql"] = `create table late_parent (id text primary key);
				create table late_child (id text primary key, parent_id text not null references late_parent(id));`
			if differentParent {
				f["0004_later.up.sql"] += `do $$begin if not exists (select from information_schema.columns
					where table_schema='public' and table_name='t' and column_name='old') then
					insert into late_parent values ('different'); end if; end$$;`
			}
		}, want...)
	}
	for _, shifted := range []string{"", "clock", "stored default", "default expression", "default copy"} {
		name := "generated clock values remain comparable"
		var want []string
		switch shifted {
		case "clock":
			name = "a repeated history cannot hide a one day clock corruption"
			want = []string{"t", "seen_at"}
		case "stored default":
			name = "a repeated history cannot hide a one day backfilled default corruption"
			want = []string{"t", "expires_at"}
		case "default expression":
			name = "backfilled defaults retain their source expression offset"
			want = []string{"t", "expires_at"}
		case "default copy":
			name = "backfilled defaults retain copied cell relationships"
			want = []string{"t", "copied_expiry_at"}
		}
		add(name, func(f map[string]string, _ map[string]supersedecases.Entry) {
			f["0001_rows.up.sql"] = `create table t (id text primary key, body text,
				seen_at timestamptz not null default clock_timestamp(),
				prefix_expires_at timestamptz not null default (now() + interval '90 days'));`
			f["0003_new.up.sql"] += " update t set seen_at = clock_timestamp()"
			if shifted == "clock" {
				f["0003_new.up.sql"] += ` + case when exists (select from information_schema.columns
					where table_schema='public' and table_name='t' and column_name='old')
					then interval '0' else interval '1 day' end`
			}
			f["0003_new.up.sql"] += ";"
			f["0004_expiry.up.sql"] = `alter table t add column expires_at timestamptz not null default (now() + interval '90 days');
				alter table t add column copied_expiry_at timestamptz;
				alter table t add column refreshed_at timestamptz;
				update t set refreshed_at = now() - interval '30 days';`
			switch shifted {
			case "stored default":
				f["0004_expiry.up.sql"] += `do $$begin if not exists (select from information_schema.columns
					where table_schema='public' and table_name='t' and column_name='old') then
					update t set expires_at = expires_at + interval '1 day'; end if; end$$;`
			case "default expression":
				f["0004_expiry.up.sql"] += `update t set expires_at = now() + interval '91 days'
					where not exists (select from information_schema.columns
						where table_schema='public' and table_name='t' and column_name='old');`
			}
			f["0004_expiry.up.sql"] += " update t set copied_expiry_at = expires_at;"
			if shifted == "default copy" {
				f["0005_copy.up.sql"] = `update t set copied_expiry_at = now() + interval '90 days'
					where not exists (select from information_schema.columns
						where table_schema='public' and table_name='t' and column_name='old');`
			}
		}, want...)
	}
	for _, broken := range []bool{false, true} {
		name := "generated clocks retain copied cell relationships"
		var want []string
		if broken {
			name = "generated clocks cannot hide a broken copied cell relationship"
			want = []string{"t", "copied_at"}
		}
		add(name, func(f map[string]string, _ map[string]supersedecases.Entry) {
			f["0001_rows.up.sql"] = `create table t (id text primary key, body text,
				seen_at timestamptz not null default clock_timestamp(), copied_at timestamptz);`
			f["0003_new.up.sql"] += " update t set seen_at = clock_timestamp(); update t set copied_at = seen_at;"
			if broken {
				f["0003_new.up.sql"] += ` do $$begin if not exists (select from information_schema.columns
					where table_schema='public' and table_name='t' and column_name='old') then
					update t set copied_at = clock_timestamp(); end if; end$$;`
			}
		}, want...)
	}
	add("a varying clock column retains its stable stored payload", func(f map[string]string, _ map[string]supersedecases.Entry) {
		f["0001_rows.up.sql"] = `create table t (id text primary key, body text,
			seen_at timestamptz not null default clock_timestamp());`
		f["0003_new.up.sql"] += ` update t set seen_at = case when id = (select min(id) from t)
			then '2001-02-03'::timestamptz else clock_timestamp() end;
			do $$begin if not exists (select from information_schema.columns
				where table_schema='public' and table_name='t' and column_name='old') then
				update t set seen_at = '2002-02-03' where id = (select min(id) from t);
			end if; end$$;`
	}, "t", "seen_at")
	add("unsupported generated payload fails with a cell source", func(f map[string]string, _ map[string]supersedecases.Entry) {
		f["0001_rows.up.sql"] = "create table t (id text primary key, body text, sample double precision);"
		f["0003_new.up.sql"] += " update t set sample = random();"
	}, "t", "sample", "source", "random")
	add("missing rows are not moved", func(f map[string]string, _ map[string]supersedecases.Entry) {
		f["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", f["0002_old.up.sql"]) + "create table notes (id text primary key, body text);"
	}, "notes", "rows")
	add("an entry is required", func(_ map[string]string, e map[string]supersedecases.Entry) { delete(e, "0003_new.up.sql") }, "0003_new.up.sql", "entry")
	add("rows or a reason are required", func(_ map[string]string, e map[string]supersedecases.Entry) {
		x := e["0003_new.up.sql"]
		x.OldRows, x.NewRows = "", ""
		e["0003_new.up.sql"] = x
	}, "0003_new.up.sql", "rows")
	add("unlisted leftover column fails comparison", func(_ map[string]string, e map[string]supersedecases.Entry) {
		x := e["0003_new.up.sql"]
		x.Objects = nil
		e["0003_new.up.sql"] = x
	}, "schema", "old")
	add("listed leftover NOT NULL column without default fails end writes", func(f map[string]string, e map[string]supersedecases.Entry) {
		f["0002_old.up.sql"] = "alter table t add column old text not null default 'seed'; alter table t alter column old drop default;"
		f["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", f["0002_old.up.sql"]) + `create table notes (id text primary key, body text);
			do $$begin if exists (select from information_schema.columns where table_schema='public' and table_name='t' and column_name='old') then
				execute 'insert into notes select id, old from t where old = ''named'''; end if; end$$;`
	}, "end writes", "23502")
	add("listed leftover delete trigger changing rows fails comparison", func(f map[string]string, e map[string]supersedecases.Entry) {
		f["0001_rows.up.sql"] = "create table t (id text primary key, body text); create table audit (id text);"
		f["0002_old.up.sql"] = `create function record_del() returns trigger language plpgsql as $$begin insert into audit values (old.id); return old; end$$;
			create trigger record_del after delete on t for each row execute function record_del();`
		f["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", f["0002_old.up.sql"]) + "select 1;"
		e["0003_new.up.sql"] = supersedecases.Entry{
			NoRowsReason: "L only installs a trigger and defines no stored row form.",
			Objects: []supersedecases.Object{
				{Name: "trigger public.t.record_del", RemoveSQL: "drop trigger if exists record_del on t", Reason: "Leftover trigger removed after writes."},
				{Name: "function public.record_del()", RemoveSQL: "drop function if exists record_del()", Reason: "Trigger function removed with trigger."},
			},
		}
	}, "rows", "audit")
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
		e["0003_new.up.sql"] = supersedecases.Entry{NoRowsReason: "L only installs a trigger using an existing function and defines no stored row form."}
	}, "retention", "0002_old.up.sql", "0003_new.up.sql", "function public.existing_reader()")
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
		cases = append(cases, supersedeCraftedCase{fmt.Sprintf("%d independent pairs", n), f, e, nil})
	}
	f, e := supersedeIndependentPairs(4)
	f["0013_new_4.up.sql"] += `do $$begin if not exists (select from information_schema.columns where table_name='t' and column_name in ('old_1','old_2','old_3'))
		and exists (select from information_schema.columns where table_name='t' and column_name='old_4') then alter table t add column four_pair_only text; end if; end$$;`
	cases = append(cases, supersedeCraftedCase{"only L1 L2 L3 skipped is broken", f, e, []string{"skipped=[0002_old_1.up.sql 0003_old_2.up.sql 0004_old_3.up.sql]", "four_pair_only"}})
	f, e = supersedeIndependentPairs(2)
	f["0011_new_2.up.sql"] += `do $$begin if not exists (select from information_schema.columns where table_name='t' and column_name='old_2')
		and exists (select from information_schema.columns where table_name='t' and column_name='old_1') then alter table t add column independent_only text; end if; end$$;`
	cases = append(cases, supersedeCraftedCase{"independent replacement needs its skipped old migration", f, e, []string{"independent_only"}})
	linkedFiles := map[string]string{
		"0001_rows.up.sql":  "create table t (id integer);",
		"0002_old_a.up.sql": "create table a (id integer);",
		"0003_old_b.up.sql": "create table b as select * from a;",
	}
	linkedEntries := map[string]supersedecases.Entry{}
	for i, pair := range [][2]string{{"a", "0002_old_a.up.sql"}, {"b", "0003_old_b.up.sql"}} {
		name, l := fmt.Sprintf("%04d_new_%s.up.sql", i+4, pair[0]), pair[1]
		linkedFiles[name] = supersedeDirective(l, linkedFiles[l]) + fmt.Sprintf(`create table %[1]s_new (id integer); do $$begin if to_regclass('%[1]s') is not null then execute 'insert into %[1]s_new select * from %[1]s'; end if; end$$;`, pair[0])
		linkedEntries[name] = supersedecases.Entry{
			OldRows: "insert into " + pair[0] + " values (8)",
			NewRows: "insert into " + pair[0] + "_new values (8)",
			Objects: []supersedecases.Object{{
				Name:      "relation public." + pair[0],
				RemoveSQL: "drop table if exists " + pair[0],
				Reason:    "The head reads the replacement table.",
			}},
		}
	}
	x := linkedEntries["0005_new_b.up.sql"]
	x.Requires = []string{"0002_old_a.up.sql"}
	linkedEntries["0005_new_b.up.sql"] = x
	cases = append(cases, supersedeCraftedCase{"linked pairs exclude only impossible histories", maps.Clone(linkedFiles), maps.Clone(linkedEntries), nil})
	linkedFiles["0005_new_b.up.sql"] += " do $$begin if to_regclass('a') is not null and to_regclass('b') is not null then raise exception 'linked replacement cannot use applied a'; end if; end$$;"
	cases = append(cases, supersedeCraftedCase{"linked replacement works only without L", linkedFiles, linkedEntries, []string{"0005_new_b.up.sql", "linked replacement"}})
	for _, loss := range []bool{true, false} {
		files := map[string]string{"0001_rows.up.sql": "create table t (id text primary key, body text);", "0002_empty.up.sql": "delete from t;"}
		files["0003_keep.up.sql"] = supersedeDirective("0002_empty.up.sql", files["0002_empty.up.sql"]) + "select 1;"
		entry := supersedecases.Entry{NoRowsReason: "L accidentally emptied the table, so no old-form row survives."}
		var want []string
		if loss {
			entry.Losses = []supersedecases.Loss{{Table: "t", Where: "true", Reason: "L accidentally deleted rows whose contents have no remaining source."}}
		} else {
			want = []string{"rows", "t"}
		}
		cases = append(cases, supersedeCraftedCase{fmt.Sprintf("accidental irrecoverable loss declared=%t", loss), files, map[string]supersedecases.Entry{"0003_keep.up.sql": entry}, want})
	}
	for _, correct := range []bool{true, false} {
		files := map[string]string{"0001_rows.up.sql": "create table t (id text primary key, body text);", "0002_delete.up.sql": "delete from t;"}
		sql := "select 1;"
		if correct {
			sql = "delete from t;"
		}
		files["0003_delete.up.sql"] = supersedeDirective("0002_delete.up.sql", files["0002_delete.up.sql"]) + sql
		var want []string
		if !correct {
			want = []string{"rows", "t"}
		}
		cases = append(cases, supersedeCraftedCase{fmt.Sprintf("purposeful delete repeated=%t", correct), files, map[string]supersedecases.Entry{"0003_delete.up.sql": {NoRowsReason: "The deliberate deletion leaves no rows in L's form."}}, want})
	}
	for _, reason := range []string{"ACCESS EXCLUSIVE on the serving table violates the lock rule.", ""} {
		files := map[string]string{"0001_rows.up.sql": "create table t (id text primary key, obsolete text);", "0002_drop.up.sql": "alter table t drop column obsolete;"}
		files["0003_leave.up.sql"] = supersedeDirective("0002_drop.up.sql", files["0002_drop.up.sql"]) + "select 1;"
		var want []string
		if reason == "" {
			want = []string{"lock reason", "column public.t.obsolete"}
		}
		cases = append(cases, supersedeCraftedCase{"deliberate drop lock reason " + reason, files, map[string]supersedecases.Entry{"0003_leave.up.sql": {
			NoRowsReason: "The dropped column has no new stored form.",
			Objects: []supersedecases.Object{{
				Name:           "column public.t.obsolete",
				RemoveSQL:      "alter table t drop column if exists obsolete",
				Reason:         "The head does not read it.",
				PurposefulDrop: true,
				LockReason:     reason,
			}},
		}}, want})
	}
	seqFiles := map[string]string{
		"0001_rows.up.sql": "create table t (id integer); create sequence draw;",
		"0002_draw.up.sql": "create table old_numbers(n bigint primary key default nextval('draw'), body text); select nextval('draw');",
	}
	seqFiles["0003_numbers.up.sql"] = supersedeDirective("0002_draw.up.sql", seqFiles["0002_draw.up.sql"]) + `create table numbers(n bigint primary key default nextval('draw'), body text);
		do $$begin if to_regclass('old_numbers') is not null then execute 'insert into numbers(body) select body from old_numbers'; end if; end$$;`
	seqFiles["0003_numbers.down.sql"] = "drop table numbers;"
	cases = append(cases, supersedeCraftedCase{"sequence draws and rollback preserve original rows", seqFiles, map[string]supersedecases.Entry{"0003_numbers.up.sql": {
		OldRows:   "insert into old_numbers(body) values ('named')",
		NewRows:   "insert into numbers(body) values ('named')",
		Objects:   []supersedecases.Object{{Name: "relation public.old_numbers", RemoveSQL: "drop table if exists old_numbers", Reason: "The head reads numbers."}},
		Sequences: []supersedecases.Sequence{{Name: "public.draw", Table: "public.numbers", Column: "n", Reason: "L drew from this sequence before N assigned replacement numbers."}},
	}}, nil})
	for _, variant := range []string{"evidenced", "missing", "false assertion", "wrong object", "missing source", "pre-N assertion", "post-N assertion"} {
		files, entries := supersedePair()
		files["0002_old.up.sql"] = `create function old_trigger() returns trigger language plpgsql as $$begin new.body = coalesce(new.body, 'neutral'); return new; end$$;
			create trigger old_trigger before insert on t for each row execute function old_trigger();`
		files["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", files["0002_old.up.sql"]) + `
			do $$begin if exists (select from pg_trigger where tgrelid='t'::regclass and tgname='old_trigger') then alter table t disable trigger old_trigger; end if; end$$;`
		exception := supersedecases.Exception{
			Object:   "trigger public.t.old_trigger",
			Releases: []string{"crafted L-only release"},
			Review:   "The crafted old reader explicitly writes body and reads the stored body.",
			Statements: []supersedecases.Statement{
				{Name: "insert explicit body with sequence", SQL: "insert into t(id, body) values (nextval('probe_draw')::text, 'explicit')", SourceFile: "supersede_every_database_test.go", SourceSymbol: "supersedeCraftedCases", WantTag: "INSERT 0 1"},
				{Name: "read explicit body", SQL: "select id, body from t where id = '100'", SourceFile: "supersede_every_database_test.go", SourceSymbol: "supersedeCraftedCases", WantRows: `[["100","explicit"]]`},
			},
		}
		var want []string
		switch variant {
		case "missing":
			want = []string{"retention", "trigger public.t.old_trigger"}
		case "false assertion":
			exception.Statements[1].WantRows = `[["100","wrong"]]`
			want = []string{"pre-N", "read explicit body", "0002_old.up.sql", "0003_new.up.sql"}
		case "wrong object":
			exception.Object = "trigger public.t.other"
			want = []string{"retention", "other"}
		case "missing source":
			exception.Statements[0].SourceFile = ""
			want = []string{"source", "0003_new.up.sql"}
		case "pre-N assertion":
			exception.Statements[0].SQL = "insert into t(id) values (nextval('probe_draw')::text)"
			exception.Statements[1].WantRows = `[["100",null]]`
			want = []string{"pre-N", "read explicit body"}
		case "post-N assertion":
			exception.Statements[0].SQL = "insert into t(id) values (nextval('probe_draw')::text)"
			exception.Statements[1].WantRows = `[["100","neutral"]]`
			want = []string{"post-N", "read explicit body"}
		}
		entry := supersedecases.Entry{
			OldRows: "update t set body = 'named' where id = (select min(id) from t)",
			NewRows: "update t set body = 'named' where id = (select min(id) from t)",
			Objects: []supersedecases.Object{
				{Name: "trigger public.t.old_trigger", RemoveSQL: "drop trigger if exists old_trigger on t", Reason: "The head no longer needs the trigger."},
				{Name: "function public.old_trigger()", RemoveSQL: "drop function if exists old_trigger()", Reason: "Only the removed trigger references this function."},
			},
		}
		if variant != "missing" {
			entry.Exceptions = []supersedecases.Exception{exception}
		}
		entries["0003_new.up.sql"] = entry
		cases = append(cases, supersedeCraftedCase{"neutralized trigger " + variant, files, entries, want})
	}
	colOrderFiles := map[string]string{
		"0001_rows.up.sql":   "create table t (id text primary key, body text);",
		"0002_old.up.sql":    "alter table t add column old text;",
		"0003_middle.up.sql": "alter table t add column middle text;",
	}
	colOrderFiles["0004_new.up.sql"] = supersedeDirective("0002_old.up.sql", colOrderFiles["0002_old.up.sql"]) + "alter table t add column if not exists old text;"
	colOrderEntries := map[string]supersedecases.Entry{
		"0004_new.up.sql": {NoRowsReason: "The column is nullable and has no stored old-form values."},
	}
	cases = append(cases, supersedeCraftedCase{"column order is part of the schema", colOrderFiles, colOrderEntries, []string{"schema", "old", "middle"}})
	return cases
}
