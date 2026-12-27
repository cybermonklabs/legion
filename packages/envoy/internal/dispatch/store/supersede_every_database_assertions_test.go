package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store/supersedecases"
)

type supersedeTest struct {
	oldRows     func(context.Context, *pgxpool.Pool) error
	noOldRows   string
	rows        func(context.Context, *pgxpool.Pool, func(string) bool) error
	oldReader   func(context.Context, *pgxpool.Pool) error
	noOldReader string
	changes     map[string]func(context.Context, *pgxpool.Pool) error
}

var supersedeTests = map[string]supersedeTest{}

func supersedeAssert(ctx context.Context, db *pgxpool.Pool, statement string, args ...any) error {
	var holds bool
	if err := db.QueryRow(ctx, statement, args...).Scan(&holds); err != nil {
		return fmt.Errorf("%s: %w", statement, err)
	}
	if !holds {
		return fmt.Errorf("%s: stated row expectation is false (arguments %v)", statement, args)
	}
	return nil
}

func supersedeTag(ctx context.Context, db *pgxpool.Pool, want, statement string, args ...any) error {
	tag, err := db.Exec(ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", statement, err)
	}
	if tag.String() != want {
		return fmt.Errorf("%s: got %s, want %s", statement, tag, want)
	}
	return nil
}

func supersedeTextWrites(ctx context.Context, db *pgxpool.Pool, table string) error {
	name := pgx.Identifier{table}.Sanitize()
	if err := supersedeTag(ctx, db, "INSERT 0 1", "insert into "+name+"(id, body) values ('head-row', 'head-body')"); err != nil {
		return err
	}
	if _, err := db.Exec(ctx, "insert into "+name+"(id, body) values ('head-row', 'duplicate')"); !ReadSQLState(err).Is("23505") {
		return fmt.Errorf("insert into %s with duplicate head-row: got %v, want SQLSTATE 23505", name, err)
	}
	if err := supersedeAssert(ctx, db, "select body = 'head-body' from "+name+" where id = 'head-row'"); err != nil {
		return err
	}
	if err := supersedeTag(ctx, db, "UPDATE 1", "update "+name+" set body = 'head-updated' where id = 'head-row'"); err != nil {
		return err
	}
	if err := supersedeAssert(ctx, db, "select body = 'head-updated' from "+name+" where id = 'head-row'"); err != nil {
		return err
	}
	if err := supersedeTag(ctx, db, "DELETE 1", "delete from "+name+" where id = 'head-row'"); err != nil {
		return err
	}
	return supersedeAssert(ctx, db, "select count(*) = 0 from "+name+" where id = 'head-row'")
}

func supersedePairTableRows(ctx context.Context, db *pgxpool.Pool, applied bool) error {
	want := 2
	if applied {
		want += 2
	}
	if err := supersedeAssert(ctx, db, "select count(*) = $1 from t", want); err != nil {
		return err
	}
	if err := supersedeAssert(ctx, db, "select count(*) = 1 from t where id = 't.id 1' and body = 't.body 1'"); err != nil {
		return err
	}
	if err := supersedeAssert(ctx, db, "select count(*) = 1 from t where id = 't.id 2' and body is null"); err != nil {
		return err
	}
	oldCount := 0
	if applied {
		oldCount = 1
	}
	if err := supersedeAssert(ctx, db, "select count(*) = $1 from t where id = 'old-row' and body = 'old-body'", oldCount); err != nil {
		return err
	}
	return supersedeAssert(ctx, db, "select count(*) = $1 from t where id = 'late-row' and body = 'late-body'", oldCount)
}

func supersedePairProof() supersedeTest {
	return supersedeTest{
		oldRows: func(ctx context.Context, db *pgxpool.Pool) error {
			return supersedeTag(ctx, db, "INSERT 0 1", `insert into t(id, body, old)
				select case when exists(select from t where id = 'old-row') then 'late-row' else 'old-row' end,
					case when exists(select from t where id = 'old-row') then 'late-body' else 'old-body' end,
					case when exists(select from t where id = 'old-row') then 'late-note' else 'old-note' end`)
		},
		oldReader: supersedeOlderExplicit,
		rows: func(ctx context.Context, db *pgxpool.Pool, ran func(string) bool) error {
			applied := ran("0002_old.up.sql")
			if err := supersedePairTableRows(ctx, db, applied); err != nil {
				return err
			}
			want := 0
			if applied {
				want = 2
			}
			if err := supersedeAssert(ctx, db, "select count(*) = $1 from notes", want); err != nil {
				return err
			}
			if err := supersedeAssert(ctx, db, "select count(*) = $1 from notes where (id = 'old-row' and body = 'old-note') or (id = 'late-row' and body = 'late-note')", want); err != nil {
				return err
			}
			if err := supersedeTextWrites(ctx, db, "t"); err != nil {
				return err
			}
			if err := supersedeTextWrites(ctx, db, "notes"); err != nil {
				return err
			}
			if err := supersedePairTableRows(ctx, db, applied); err != nil {
				return err
			}
			return supersedeAssert(ctx, db, "select count(*) = $1 from notes", want)
		},
	}
}

func supersedeSharedTableProof() supersedeTest {
	return supersedeTest{
		noOldRows: "L changes an object used by the existing id/body row form; it introduces no separate row form.",
		oldReader: func(ctx context.Context, db *pgxpool.Pool) error {
			return supersedeTextWrites(ctx, db, "t")
		},
		rows: func(ctx context.Context, db *pgxpool.Pool, _ func(string) bool) error {
			if err := supersedePairTableRows(ctx, db, false); err != nil {
				return err
			}
			if err := supersedeTextWrites(ctx, db, "t"); err != nil {
				return err
			}
			return supersedePairTableRows(ctx, db, false)
		},
	}
}

func supersedeIndependentProofs(n int) map[string]supersedeTest {
	tests := make(map[string]supersedeTest, n)
	for i := 1; i <= n; i++ {
		l := fmt.Sprintf("%04d_old_%d.up.sql", i+1, i)
		table, old := fmt.Sprintf("notes_%d", i), fmt.Sprintf("old_%d", i)
		id, note := fmt.Sprintf("old-row-%d", i), fmt.Sprintf("old-note-%d", i)
		tests[fmt.Sprintf("%04d_new_%d.up.sql", i+9, i)] = supersedeTest{
			oldRows: func(ctx context.Context, db *pgxpool.Pool) error {
				return supersedeTag(ctx, db, "INSERT 0 1", "insert into t(id, body, "+pgx.Identifier{old}.Sanitize()+") select case when exists(select from t where id = $1) then $1 || '-late' else $1 end, 'old-body', case when exists(select from t where id = $1) then $2 || '-late' else $2 end", id, note)
			},
			oldReader: func(ctx context.Context, db *pgxpool.Pool) error {
				return supersedeAssert(ctx, db, "select count(*) = 2 from t where (id = $1 and "+pgx.Identifier{old}.Sanitize()+" = $2) or (id = $1 || '-late' and "+pgx.Identifier{old}.Sanitize()+" = $2 || '-late')", id, note)
			},
			rows: func(ctx context.Context, db *pgxpool.Pool, ran func(string) bool) error {
				wantT := 2
				for j := 1; j <= n; j++ {
					want := 0
					if ran(fmt.Sprintf("%04d_old_%d.up.sql", j+1, j)) {
						want, wantT = 2, wantT+2
					}
					if err := supersedeAssert(ctx, db, "select count(*) = $1 from t where (id = $2 or id = $2 || '-late') and body = 'old-body'", want, fmt.Sprintf("old-row-%d", j)); err != nil {
						return err
					}
				}
				if err := supersedeAssert(ctx, db, "select count(*) = $1 from t", wantT); err != nil {
					return err
				}
				want := 0
				if ran(l) {
					want = 2
				}
				name := pgx.Identifier{table}.Sanitize()
				if err := supersedeAssert(ctx, db, "select count(*) = $1 from "+name, want); err != nil {
					return err
				}
				if err := supersedeAssert(ctx, db, "select count(*) = $1 from "+name+" where (id = $2 and body = $3) or (id = $2 || '-late' and body = $3 || '-late')", want, id, note); err != nil {
					return err
				}
				if err := supersedeTextWrites(ctx, db, "t"); err != nil {
					return err
				}
				if err := supersedeTextWrites(ctx, db, table); err != nil {
					return err
				}
				return supersedeAssert(ctx, db, "select count(*) = $1 from "+name+" where (id = $2 and body = $3) or (id = $2 || '-late' and body = $3 || '-late')", want, id, note)
			},
		}
	}
	return tests
}

func supersedeIntegerWrites(ctx context.Context, db *pgxpool.Pool, table string) error {
	name := pgx.Identifier{table}.Sanitize()
	if err := supersedeTag(ctx, db, "INSERT 0 1", "insert into "+name+"(id) values (901)"); err != nil {
		return err
	}
	if err := supersedeAssert(ctx, db, "select count(*) = 1 from "+name+" where id = 901"); err != nil {
		return err
	}
	if err := supersedeTag(ctx, db, "UPDATE 1", "update "+name+" set id = 902 where id = 901"); err != nil {
		return err
	}
	if err := supersedeAssert(ctx, db, "select count(*) = 1 from "+name+" where id = 902"); err != nil {
		return err
	}
	if err := supersedeTag(ctx, db, "DELETE 1", "delete from "+name+" where id = 902"); err != nil {
		return err
	}
	return supersedeAssert(ctx, db, "select count(*) = 0 from "+name+" where id in (901, 902)")
}

func supersedeLinkedProofs() map[string]supersedeTest {
	return map[string]supersedeTest{
		"0004_new_a.up.sql": {
			oldRows: func(ctx context.Context, db *pgxpool.Pool) error {
				return supersedeTag(ctx, db, "INSERT 0 1", "insert into a(id) select case when exists(select from a where id = 41) then 51 else 41 end")
			},
			oldReader: func(ctx context.Context, db *pgxpool.Pool) error {
				if err := supersedeAssert(ctx, db, "select count(*) = 2 and min(id) = 41 and max(id) = 51 from a"); err != nil {
					return err
				}
				return supersedeIntegerWrites(ctx, db, "a")
			},
			rows: func(ctx context.Context, db *pgxpool.Pool, ran func(string) bool) error {
				want := 0
				if ran("0002_old_a.up.sql") {
					want = 2
				}
				if err := supersedeAssert(ctx, db, "select count(*) = $1 and count(*) filter (where id in (41, 51)) = $1 from a_new", want); err != nil {
					return err
				}
				if want == 2 {
					if err := supersedeAssert(ctx, db, "select count(*) = 2 and min(id) = 41 and max(id) = 51 from a"); err != nil {
						return err
					}
					if err := supersedeIntegerWrites(ctx, db, "a"); err != nil {
						return err
					}
				}
				return supersedeIntegerWrites(ctx, db, "a_new")
			},
		},
		"0005_new_b.up.sql": {
			oldRows: func(ctx context.Context, db *pgxpool.Pool) error {
				return supersedeTag(ctx, db, "INSERT 0 1", "insert into b(id) select case when exists(select from b where id = 73) then 83 else 73 end")
			},
			oldReader: func(ctx context.Context, db *pgxpool.Pool) error {
				if err := supersedeAssert(ctx, db, "select count(*) = 3 and count(*) filter(where id = 42) = 1 and count(*) filter(where id = 73) = 1 and count(*) filter(where id = 83) = 1 from b"); err != nil {
					return err
				}
				return supersedeIntegerWrites(ctx, db, "b")
			},
			rows: func(ctx context.Context, db *pgxpool.Pool, ran func(string) bool) error {
				if ran("0003_old_b.up.sql") {
					if err := supersedeAssert(ctx, db, "select count(*) = 3 and count(*) filter (where id = 42) = 1 and count(*) filter (where id = 73) = 1 and count(*) filter(where id = 83) = 1 from b_new"); err != nil {
						return err
					}
					if err := supersedeAssert(ctx, db, "select count(*) = 3 and count(*) filter (where id = 42) = 1 and count(*) filter (where id = 73) = 1 and count(*) filter(where id = 83) = 1 from b"); err != nil {
						return err
					}
					if err := supersedeIntegerWrites(ctx, db, "b"); err != nil {
						return err
					}
				} else if err := supersedeAssert(ctx, db, "select count(*) = 0 from b_new"); err != nil {
					return err
				}
				return supersedeIntegerWrites(ctx, db, "b_new")
			},
		},
	}
}

func supersedeGeneratedWrites(ctx context.Context, db *pgxpool.Pool, table string) error {
	name := pgx.Identifier{table}.Sanitize()
	statement := "insert into " + name + "(body) values ('generated-body') returning id"
	var id int
	if err := db.QueryRow(ctx, statement).Scan(&id); err != nil {
		return fmt.Errorf("%s: %w", statement, err)
	}
	if err := supersedeAssert(ctx, db, "select body = 'generated-body' from "+name+" where id = $1", id); err != nil {
		return err
	}
	if err := supersedeTag(ctx, db, "UPDATE 1", "update "+name+" set body = 'generated-updated' where id = $1", id); err != nil {
		return err
	}
	if err := supersedeAssert(ctx, db, "select body = 'generated-updated' from "+name+" where id = $1", id); err != nil {
		return err
	}
	if err := supersedeTag(ctx, db, "DELETE 1", "delete from "+name+" where id = $1", id); err != nil {
		return err
	}
	return supersedeAssert(ctx, db, "select count(*) = 0 from "+name+" where id = $1", id)
}

func supersedeOlderExplicit(ctx context.Context, db *pgxpool.Pool) error {
	if err := supersedeTag(ctx, db, "INSERT 0 1", "insert into t(id, body, old) values ('older-explicit', 'older-body', 'older-value')"); err != nil {
		return err
	}
	if err := supersedeAssert(ctx, db, "select body = 'older-body' and old = 'older-value' from t where id = 'older-explicit'"); err != nil {
		return err
	}
	if err := supersedeTag(ctx, db, "UPDATE 1", "update t set body = 'older-updated' where id = 'older-explicit'"); err != nil {
		return err
	}
	if err := supersedeAssert(ctx, db, "select body = 'older-updated' and old = 'older-value' from t where id = 'older-explicit'"); err != nil {
		return err
	}
	return supersedeTag(ctx, db, "DELETE 1", "delete from t where id = 'older-explicit'")
}

func supersedeOlderNullDefault(ctx context.Context, db *pgxpool.Pool) error {
	if err := supersedeAssert(ctx, db, "insert into t(id, body) values ('older-default', 'older-body') returning old is null"); err != nil {
		return err
	}
	if err := supersedeAssert(ctx, db, "select old is null and body = 'older-body' from t where id = 'older-default'"); err != nil {
		return err
	}
	return supersedeTag(ctx, db, "DELETE 1", "delete from t where id = 'older-default'")
}

func supersedeAssertionCases() []supersedeCraftedCase {
	var cases []supersedeCraftedCase
	add := func(name string, change func(map[string]string, map[string]supersedecases.Entry, map[string]supersedeTest), want ...string) {
		files, entries := supersedePair()
		tests := map[string]supersedeTest{"0003_new.up.sql": supersedePairProof()}
		change(files, entries, tests)
		cases = append(cases, supersedeCraftedCase{name: name, files: files, entries: entries, tests: tests, want: want})
	}
	add("N without an authored test is refused", func(_ map[string]string, _ map[string]supersedecases.Entry, tests map[string]supersedeTest) {
		delete(tests, "0003_new.up.sql")
	}, "0003_new.up.sql", "test")
	add("N needs oldRows or a reason", func(_ map[string]string, _ map[string]supersedecases.Entry, tests map[string]supersedeTest) {
		proof := tests["0003_new.up.sql"]
		proof.oldRows = nil
		tests["0003_new.up.sql"] = proof
	}, "0003_new.up.sql", "oldRows")
	add("N needs final row and write assertions", func(_ map[string]string, _ map[string]supersedecases.Entry, tests map[string]supersedeTest) {
		proof := tests["0003_new.up.sql"]
		proof.rows = nil
		tests["0003_new.up.sql"] = proof
	}, "0003_new.up.sql", "rows")
	add("N needs older release statements or a reason", func(_ map[string]string, _ map[string]supersedecases.Entry, tests map[string]supersedeTest) {
		proof := tests["0003_new.up.sql"]
		proof.oldReader = nil
		tests["0003_new.up.sql"] = proof
	}, "0003_new.up.sql", "older release", "reason")
	add("N empties L's column without changing an object", func(files map[string]string, _ map[string]supersedecases.Entry, tests map[string]supersedeTest) {
		files["0003_new.up.sql"] += " do $$begin if exists(select from information_schema.columns where table_name='t' and column_name='old') then update t set old = null where id = 'old-row'; end if; end$$;"
		proof := tests["0003_new.up.sql"]
		proof.oldReader = func(ctx context.Context, db *pgxpool.Pool) error {
			return supersedeAssert(ctx, db, "select old is not distinct from 'old-note' and body = 'old-body' from t where id = 'old-row'")
		}
		tests["0003_new.up.sql"] = proof
	}, "0003_new.up.sql", "after N", "old-note")
	add("older reader statements run before N without listed changes", func(_ map[string]string, _ map[string]supersedecases.Entry, tests map[string]supersedeTest) {
		proof := tests["0003_new.up.sql"]
		proof.oldReader = func(ctx context.Context, db *pgxpool.Pool) error {
			return supersedeAssert(ctx, db, "select count(*) = 0 from t")
		}
		tests["0003_new.up.sql"] = proof
	}, "0003_new.up.sql", "before N", "stated row expectation")
	add("an unused old form has an explicit older reader reason", func(_ map[string]string, _ map[string]supersedecases.Entry, tests map[string]supersedeTest) {
		proof := tests["0003_new.up.sql"]
		proof.oldReader = nil
		proof.noOldReader = "L's column was never read or written by a serving release; oldRows is a migration-only fixture."
		tests["0003_new.up.sql"] = proof
	})
	add("an unlisted key in proof changes is refused", func(_ map[string]string, _ map[string]supersedecases.Entry, tests map[string]supersedeTest) {
		proof := tests["0003_new.up.sql"]
		proof.changes = map[string]func(context.Context, *pgxpool.Pool) error{"column public.t.typo": supersedeOlderExplicit}
		tests["0003_new.up.sql"] = proof
	}, "0003_new.up.sql", "column public.t.typo", "Changes")
	add("a landed file between L and N spoils an old form row", func(files map[string]string, entries map[string]supersedecases.Entry, tests map[string]supersedeTest) {
		files["0003_between.up.sql"] = "do $$begin if exists(select from information_schema.columns where table_name='t' and column_name='old') then update t set old = 'consumed-between' where id = 'old-row'; end if; end$$;"
		files["0004_new.up.sql"] = files["0003_new.up.sql"]
		delete(files, "0003_new.up.sql")
		entries["0004_new.up.sql"] = entries["0003_new.up.sql"]
		delete(entries, "0003_new.up.sql")
		tests["0004_new.up.sql"] = tests["0003_new.up.sql"]
		delete(tests, "0003_new.up.sql")
	}, "0004_new.up.sql", "old-note")
	add("N cannot move only the early rows an intervening migration met", func(files map[string]string, entries map[string]supersedecases.Entry, tests map[string]supersedeTest) {
		files["0003_between.up.sql"] = `create table early_old_ids(id text primary key);
			do $$begin if exists(select from information_schema.columns where table_name='t' and column_name='old') then
			insert into early_old_ids select id from t where id in ('old-row', 'late-row'); end if; end$$;`
		files["0004_new.up.sql"] = supersedeDirective("0002_old.up.sql", files["0002_old.up.sql"]) + `create table notes(id text primary key, body text);
			do $$begin if exists(select from information_schema.columns where table_name='t' and column_name='old') then
			execute 'insert into notes select id, old from t where id in (select id from early_old_ids)'; end if; end$$;`
		delete(files, "0003_new.up.sql")
		entries["0004_new.up.sql"] = entries["0003_new.up.sql"]
		delete(entries, "0003_new.up.sql")
		tests["0004_new.up.sql"] = tests["0003_new.up.sql"]
		delete(tests, "0003_new.up.sql")
	}, "0004_new.up.sql", "notes", "stated row expectation")
	add("N copies no old row", func(files map[string]string, _ map[string]supersedecases.Entry, _ map[string]supersedeTest) {
		files["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", files["0002_old.up.sql"]) + "create table notes(id text primary key, body text);"
	}, "0003_new.up.sql", "notes", "stated row expectation")
	add("a later migration changes only applied L rows", func(files map[string]string, _ map[string]supersedecases.Entry, _ map[string]supersedeTest) {
		files["0004_later.up.sql"] = "update notes set body = 'later-corruption' where id = 'old-row';"
	}, "0003_new.up.sql", "old-note")
	add("a NOT NULL leftover blocks shared head inserts", func(files map[string]string, _ map[string]supersedecases.Entry, _ map[string]supersedeTest) {
		files["0002_old.up.sql"] = "alter table t add column old text; update t set old = 'landed-value'; alter table t alter column old set not null;"
		files["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", files["0002_old.up.sql"]) + `create table notes(id text primary key, body text);
			do $$begin if exists(select from information_schema.columns where table_name='t' and column_name='old') then
				execute 'insert into notes select id, old from t where id in (''old-row'', ''late-row'')'; end if; end$$;`
	}, "0003_new.up.sql", "insert into", "old", "not-null")
	add("a leftover DELETE trigger still changes head writes", func(files map[string]string, entries map[string]supersedecases.Entry, tests map[string]supersedeTest) {
		files["0002_old.up.sql"] = `create function stop_delete() returns trigger language plpgsql as $$begin return null; end$$;
			create trigger stop_delete before delete on t for each row execute function stop_delete();`
		files["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", files["0002_old.up.sql"]) + "select 1;"
		entries["0003_new.up.sql"] = supersedecases.Entry{Objects: []supersedecases.Object{
			{Name: "trigger public.t.stop_delete", RemoveSQL: "drop trigger if exists stop_delete on t", Reason: "The head must be able to delete its row."},
			{Name: "function public.stop_delete()", RemoveSQL: "drop function if exists stop_delete()", Reason: "Only the leftover trigger calls this function."},
		}}
		proof := supersedeSharedTableProof()
		proof.oldReader = func(ctx context.Context, db *pgxpool.Pool) error {
			return supersedePairTableRows(ctx, db, false)
		}
		tests["0003_new.up.sql"] = proof
	}, "0003_new.up.sql", "delete from", "DELETE 0")
	add("a listed default and trigger preserve explicit older writes", func(files map[string]string, entries map[string]supersedecases.Entry, tests map[string]supersedeTest) {
		files["0003_new.up.sql"] += ` do $$begin if exists(select from information_schema.columns where table_name='t' and column_name='old') then
			alter table t alter column old set default 'fallback'; end if; end$$;
			create function preserve_body() returns trigger language plpgsql as $$begin return new; end$$;
			create trigger preserve_body before update on t for each row execute function preserve_body();`
		entry := entries["0003_new.up.sql"]
		entry.Changes = []supersedecases.Change{{Name: "column public.t.old", Reason: "Older writes explicitly supply old."}, {Name: "trigger public.t.preserve_body", Reason: "The added trigger preserves older explicit writes."}}
		entries["0003_new.up.sql"] = entry
		proof := tests["0003_new.up.sql"]
		proof.changes = map[string]func(context.Context, *pgxpool.Pool) error{"column public.t.old": supersedeOlderExplicit, "trigger public.t.preserve_body": supersedeOlderExplicit}
		tests["0003_new.up.sql"] = proof
	})
	add("a listed change needs older release statements", func(files map[string]string, entries map[string]supersedecases.Entry, _ map[string]supersedeTest) {
		files["0003_new.up.sql"] += " do $$begin if exists(select from information_schema.columns where table_name='t' and column_name='old') then alter table t alter column old set default 'fallback'; end if; end$$;"
		entry := entries["0003_new.up.sql"]
		entry.Changes = []supersedecases.Change{{Name: "column public.t.old", Reason: "The older release writes this column."}}
		entries["0003_new.up.sql"] = entry
	}, "0003_new.up.sql", "column public.t.old", "older-release statement assertion")
	for _, preFailure := range []bool{false, true} {
		name, stage := "a new default violates the older null expectation", "after N"
		if preFailure {
			name, stage = "an older nonnull default refuses a false null proof before N", "before N"
		}
		add(name, func(files map[string]string, entries map[string]supersedecases.Entry, tests map[string]supersedeTest) {
			if preFailure {
				files["0002_old.up.sql"] = "alter table t add column old text; alter table t alter column old set default 'fallback';"
				files["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", files["0002_old.up.sql"]) + `create table notes(id text primary key, body text);
					do $$begin if exists(select from information_schema.columns where table_name='t' and column_name='old') then
					execute 'insert into notes select id, old from t where old is not null'; alter table t alter column old drop default; end if; end$$;`
			} else {
				files["0003_new.up.sql"] += " do $$begin if exists(select from information_schema.columns where table_name='t' and column_name='old') then alter table t alter column old set default 'fallback'; end if; end$$;"
			}
			entry := entries["0003_new.up.sql"]
			entry.Changes = []supersedecases.Change{{Name: "column public.t.old", Reason: "The older release relies on the default when omitting old."}}
			entries["0003_new.up.sql"] = entry
			proof := tests["0003_new.up.sql"]
			proof.changes = map[string]func(context.Context, *pgxpool.Pool) error{"column public.t.old": supersedeOlderNullDefault}
			tests["0003_new.up.sql"] = proof
		}, "0003_new.up.sql", "column public.t.old", stage, "old is null")
	}
	add("a dropped readable column cannot claim undefined_column before N", func(files map[string]string, entries map[string]supersedecases.Entry, tests map[string]supersedeTest) {
		files["0003_new.up.sql"] += " alter table t drop column if exists old;"
		entries["0003_new.up.sql"] = supersedecases.Entry{Changes: []supersedecases.Change{{Name: "column public.t.old", Reason: "The claimed reader expects the column to be absent."}}}
		proof := tests["0003_new.up.sql"]
		proof.changes = map[string]func(context.Context, *pgxpool.Pool) error{
			"column public.t.old": func(ctx context.Context, db *pgxpool.Pool) error {
				var old *string
				err := db.QueryRow(ctx, "select old from t order by id limit 1").Scan(&old)
				if ReadSQLState(err).Is("42703") {
					return nil
				}
				return fmt.Errorf("select old from t: got %v, want SQLSTATE 42703 undefined_column", err)
			},
		}
		tests["0003_new.up.sql"] = proof
	}, "0003_new.up.sql", "column public.t.old", "before N", "undefined_column")
	add("a landed file between L and N still needs L's column", func(files map[string]string, entries map[string]supersedecases.Entry, tests map[string]supersedeTest) {
		files["0003_between.up.sql"] = "update t set old = old;"
		files["0004_new.up.sql"] = files["0003_new.up.sql"]
		delete(files, "0003_new.up.sql")
		entries["0004_new.up.sql"] = entries["0003_new.up.sql"]
		delete(entries, "0003_new.up.sql")
		tests["0004_new.up.sql"] = tests["0003_new.up.sql"]
		delete(tests, "0003_new.up.sql")
	}, "0003_between.up.sql", "old")
	add("an older reader reason cannot replace listed change statements", func(files map[string]string, entries map[string]supersedecases.Entry, tests map[string]supersedeTest) {
		files["0003_new.up.sql"] += " do $$begin if exists(select from information_schema.columns where table_name='t' and column_name='old') then alter table t alter column old set default 'fallback'; end if; end$$;"
		entry := entries["0003_new.up.sql"]
		entry.Changes = []supersedecases.Change{{Name: "column public.t.old", Reason: "No release reads this unused column."}}
		entries["0003_new.up.sql"] = entry
		proof := tests["0003_new.up.sql"]
		proof.oldReader = nil
		proof.noOldReader = "No serving release uses this column."
		tests["0003_new.up.sql"] = proof
	}, "0003_new.up.sql", "column public.t.old", "older-release statement assertion")
	files, entries := supersedeIndependentPairs(2)
	files["0010_new_1.up.sql"] += ` do $$begin
		if exists(select from information_schema.columns where table_name='t' and column_name='old_1')
			and not exists(select from information_schema.columns where table_name='t' and column_name='old_2') then
			alter table t alter column old_1 type varchar(100); end if; end$$;`
	cases = append(cases, supersedeCraftedCase{name: "N changes L's object only where another L was skipped", files: files, entries: entries, tests: supersedeIndependentProofs(2), want: []string{"retention", "0010_new_1.up.sql", "column public.t.old_1", "skipped=[0003_old_2.up.sql]"}})
	cases = append(cases, supersedeSequenceCases()...)
	cases = append(cases, supersedeTriggerCases()...)
	cases = append(cases, supersedeOlderObjectCases()...)
	files, entries = supersedeIndependentPairs(2)
	files["0010_new_1.up.sql"] += ` do $$begin
		if exists(select from information_schema.columns where table_schema='public' and table_name='t' and column_name='old_1')
			and not exists(select from information_schema.columns where table_schema='public' and table_name='t' and column_name='old_2') then
			alter table t alter column old_1 set default 'conditional-fallback'; end if; end$$;`
	entry := entries["0010_new_1.up.sql"]
	entry.Changes = []supersedecases.Change{{Name: "column public.t.old_1", Reason: "The default changes only where L2 was skipped; older writes explicitly supply old_1."}}
	entries["0010_new_1.up.sql"] = entry
	tests := supersedeIndependentProofs(2)
	proof := tests["0010_new_1.up.sql"]
	proof.changes = map[string]func(context.Context, *pgxpool.Pool) error{
		"column public.t.old_1": func(ctx context.Context, db *pgxpool.Pool) error {
			if err := supersedeTag(ctx, db, "INSERT 0 1", "insert into t(id, body, old_1) values ('conditional-reader', 'reader-body', 'reader-old')"); err != nil {
				return err
			}
			if err := supersedeAssert(ctx, db, "select body = 'reader-body' and old_1 = 'reader-old' from t where id = 'conditional-reader'"); err != nil {
				return err
			}
			if err := supersedeTag(ctx, db, "UPDATE 1", "update t set body = 'reader-updated', old_1 = 'reader-old-updated' where id = 'conditional-reader'"); err != nil {
				return err
			}
			if err := supersedeAssert(ctx, db, "select body = 'reader-updated' and old_1 = 'reader-old-updated' from t where id = 'conditional-reader'"); err != nil {
				return err
			}
			if err := supersedeTag(ctx, db, "DELETE 1", "delete from t where id = 'conditional-reader'"); err != nil {
				return err
			}
			return supersedeAssert(ctx, db, "select count(*) = 0 from t where id = 'conditional-reader'")
		},
	}
	tests["0010_new_1.up.sql"] = proof
	cases = append(cases, supersedeCraftedCase{name: "a listed conditional default preserves older explicit writes in every applied L1 mix", files: files, entries: entries, tests: tests})
	files, entries = supersedeIndependentPairs(2)
	files["0010_new_1.up.sql"] += ` do $$begin
		if exists(select from information_schema.columns where table_schema='public' and table_name='t' and column_name='old_1')
			and not exists(select from information_schema.columns where table_schema='public' and table_name='t' and column_name='old_2') then
			alter table t alter column old_1 set default 'conditional-fallback'; end if; end$$;`
	entry = entries["0010_new_1.up.sql"]
	entry.Changes = []supersedecases.Change{{Name: "column public.t.old_1", Reason: "The older release omits old_1 and requires its NULL default."}}
	entries["0010_new_1.up.sql"] = entry
	tests = supersedeIndependentProofs(2)
	proof = tests["0010_new_1.up.sql"]
	proof.changes = map[string]func(context.Context, *pgxpool.Pool) error{
		"column public.t.old_1": func(ctx context.Context, db *pgxpool.Pool) error {
			if err := supersedeAssert(ctx, db, "insert into t(id, body) values ('conditional-null-reader', 'reader-body') returning old_1 is null"); err != nil {
				return err
			}
			if err := supersedeAssert(ctx, db, "select old_1 is null and body = 'reader-body' from t where id = 'conditional-null-reader'"); err != nil {
				return err
			}
			return supersedeTag(ctx, db, "DELETE 1", "delete from t where id = 'conditional-null-reader'")
		},
	}
	tests["0010_new_1.up.sql"] = proof
	cases = append(cases, supersedeCraftedCase{name: "a listed conditional default breaks the older NULL expectation only where L2 was skipped", files: files, entries: entries, tests: tests, want: []string{"0010_new_1.up.sql", "column public.t.old_1", "after N", "old_1 is null", "skipped=[0003_old_2.up.sql]"}})
	add("a listed conditional change need not occur in any exercised mix", func(files map[string]string, entries map[string]supersedecases.Entry, tests map[string]supersedeTest) {
		files["0003_new.up.sql"] += ` do $$begin
			if exists(select from t where id = 'unwritten-condition') then
				if exists(select from information_schema.columns where table_schema='public' and table_name='t' and column_name='old') then
					alter table t alter column old set default 'unused-fallback';
				end if;
			end if; end$$;`
		entry := entries["0003_new.up.sql"]
		entry.Changes = []supersedecases.Change{{Name: "column public.t.old", Reason: "The data-dependent default is unchanged for these rows; older explicit reads and writes must still work."}}
		entries["0003_new.up.sql"] = entry
		proof := tests["0003_new.up.sql"]
		proof.changes = map[string]func(context.Context, *pgxpool.Pool) error{"column public.t.old": supersedeOlderExplicit}
		tests["0003_new.up.sql"] = proof
	})
	return cases
}

func supersedeSequenceCases() []supersedeCraftedCase {
	var cases []supersedeCraftedCase
	for _, advance := range []bool{true, false} {
		files := map[string]string{
			"0001_rows.up.sql": "create table t(id integer generated by default as identity primary key, body text); insert into t(body) values ('seed');",
			"0002_old.up.sql":  "alter table t add column old text; insert into t(body, old) values ('landed', 'landed-note');",
		}
		files["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", files["0002_old.up.sql"]) + `create table notes(id integer generated by default as identity primary key, body text);
			do $$begin if exists(select from information_schema.columns where table_name='t' and column_name='old') then
				execute 'insert into notes select id, coalesce(old, body) from t';
			else
				insert into t(body) values ('landed');
				insert into notes select id, case when body = 'landed' then 'landed-note' else body end from t;
			end if; end$$;`
		if advance {
			files["0003_new.up.sql"] += " select setval('notes_id_seq', (select max(id) from notes));"
		}
		entries := map[string]supersedecases.Entry{"0003_new.up.sql": {Objects: []supersedecases.Object{{Name: "column public.t.old", RemoveSQL: "alter table t drop column if exists old", Reason: "The head uses notes and t's shared columns."}}}}
		proof := supersedeTest{
			oldRows: func(ctx context.Context, db *pgxpool.Pool) error {
				return supersedeTag(ctx, db, "INSERT 0 1", `insert into t(body, old)
					select case when exists(select from t where body = 'old-body') then 'late-body' else 'old-body' end,
						case when exists(select from t where body = 'old-body') then 'late-note' else 'old-note' end`)
			},
			oldReader: func(ctx context.Context, db *pgxpool.Pool) error {
				if err := supersedeAssert(ctx, db, "select count(*) = 1 from t where old = 'old-note'"); err != nil {
					return err
				}
				return supersedeGeneratedWrites(ctx, db, "t")
			},
			rows: func(ctx context.Context, db *pgxpool.Pool, ran func(string) bool) error {
				want := 2
				if ran("0002_old.up.sql") {
					want = 4
				}
				if err := supersedeAssert(ctx, db, "select count(*) = $1 from t", want); err != nil {
					return err
				}
				if err := supersedeAssert(ctx, db, "select count(*) = $1 from notes", want); err != nil {
					return err
				}
				if err := supersedeAssert(ctx, db, "select body = 'seed' from notes where id = 1"); err != nil {
					return err
				}
				if err := supersedeAssert(ctx, db, "select body = 'landed-note' from notes where id = 2"); err != nil {
					return err
				}
				if err := supersedeAssert(ctx, db, "select body = 'landed' from t where id = 2"); err != nil {
					return err
				}
				if want == 4 {
					if err := supersedeAssert(ctx, db, "select body = 'old-note' from notes where id = 3"); err != nil {
						return err
					}
					if err := supersedeAssert(ctx, db, "select body = 'late-note' from notes where id = 4"); err != nil {
						return err
					}
				}
				if err := supersedeAssert(ctx, db, "select last_value = $1 and is_called from t_id_seq", want); err != nil {
					return err
				}
				if err := supersedeGeneratedWrites(ctx, db, "notes"); err != nil {
					return err
				}
				if err := supersedeGeneratedWrites(ctx, db, "t"); err != nil {
					return err
				}
				return supersedeAssert(ctx, db, "select count(*) = $1 from notes", want)
			},
		}
		name := "copied generated ids advance their sequence"
		var want []string
		if !advance {
			name = "copied generated ids without sequence advancement fail a real insert"
			want = []string{"0003_new.up.sql", "insert into", "duplicate key"}
		}
		cases = append(cases, supersedeCraftedCase{name: name, files: files, entries: entries, tests: map[string]supersedeTest{"0003_new.up.sql": proof}, want: want})
	}
	for _, mistaken := range []bool{true, false} {
		files := map[string]string{
			"0001_rows.up.sql": "create table t(id integer generated by default as identity primary key, body text); insert into t(body) values ('seed'), ('removed');",
			"0002_old.up.sql":  "delete from t; select nextval('t_id_seq'); select nextval('t_id_seq');",
		}
		files["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", files["0002_old.up.sql"]) + "select 1;"
		proof := supersedeTest{
			noOldRows: "L mistakenly empties the existing table and draws two sequence numbers; it introduces no row form. The lost rows and exact sequence states are asserted below.",
			oldReader: func(ctx context.Context, db *pgxpool.Pool) error {
				if err := supersedeAssert(ctx, db, "select count(*) = 0 from t"); err != nil {
					return err
				}
				return supersedeGeneratedWrites(ctx, db, "t")
			},
			rows: func(ctx context.Context, db *pgxpool.Pool, ran func(string) bool) error {
				wantRows, wantSequence := 2, 2
				if ran("0002_old.up.sql") {
					wantRows, wantSequence = 0, 4
				}
				if !mistaken {
					wantRows = 0
				}
				if err := supersedeAssert(ctx, db, "select count(*) = $1 and count(*) filter (where id = 1 and body = 'seed') = $2 from t", wantRows, wantRows/2); err != nil {
					return err
				}
				if err := supersedeAssert(ctx, db, "select count(*) = $1 from t where id = 2 and body = 'removed'", wantRows/2); err != nil {
					return err
				}
				if err := supersedeAssert(ctx, db, "select last_value = $1 and is_called from t_id_seq", wantSequence); err != nil {
					return err
				}
				if err := supersedeGeneratedWrites(ctx, db, "t"); err != nil {
					return err
				}
				return supersedeAssert(ctx, db, "select count(*) = $1 from t", wantRows)
			},
		}
		name := "accidental destructive L and sequence draws have stated rows and states"
		var want []string
		if !mistaken {
			name = "N cannot omit a deliberate deletion"
			proof.noOldRows = "L deliberately deletes an existing row and draws sequence numbers; it introduces no separate row form."
			want = []string{"0003_new.up.sql", "from t", "stated row expectation"}
		}
		cases = append(cases, supersedeCraftedCase{name: name, files: files, entries: map[string]supersedecases.Entry{"0003_new.up.sql": {}}, tests: map[string]supersedeTest{"0003_new.up.sql": proof}, want: want})
	}
	return cases
}

func supersedeTriggerCases() []supersedeCraftedCase {
	var cases []supersedeCraftedCase
	for _, expectation := range []string{"explicit", "false", "pre", "post"} {
		files := map[string]string{
			"0001_rows.up.sql": "create table t(id text primary key, body text);",
			"0002_old.up.sql": `create function old_trigger() returns trigger language plpgsql as $$begin new.body = coalesce(new.body, 'neutral'); return new; end$$;
				create trigger old_trigger before insert on t for each row execute function old_trigger();`,
		}
		files["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", files["0002_old.up.sql"]) + "do $$begin if exists(select from pg_trigger where tgrelid='t'::regclass and tgname='old_trigger') then alter table t disable trigger old_trigger; end if; end$$;"
		entry := supersedecases.Entry{
			Objects: []supersedecases.Object{
				{Name: "trigger public.t.old_trigger", RemoveSQL: "drop trigger if exists old_trigger on t", Reason: "The head writes explicit bodies and does not rely on the trigger."},
				{Name: "function public.old_trigger()", RemoveSQL: "drop function if exists old_trigger()", Reason: "Only the leftover trigger references this function."},
			},
			Changes: []supersedecases.Change{{Name: "trigger public.t.old_trigger", Reason: "Older explicit body writes have the same result with or without the trigger."}},
		}
		proof := supersedeSharedTableProof()
		proof.changes = map[string]func(context.Context, *pgxpool.Pool) error{
			"trigger public.t.old_trigger": func(ctx context.Context, db *pgxpool.Pool) error {
				switch expectation {
				case "explicit":
					return supersedeTextWrites(ctx, db, "t")
				case "false":
					return supersedeAssert(ctx, db, "select count(*) = 0 from t")
				case "pre":
					return supersedeAssert(ctx, db, "insert into t(id, body) values ('older-null', null) returning body is null")
				default:
					return supersedeAssert(ctx, db, "insert into t(id, body) values ('older-null', null) returning body is not distinct from 'neutral'")
				}
			},
		}
		name := "neutralized trigger preserves the same explicit older writes"
		var want []string
		if expectation != "explicit" {
			name = "neutralized trigger rejects " + expectation + " older expectation"
			stage := "before N"
			if expectation == "post" {
				stage = "after N"
			}
			want = []string{"0003_new.up.sql", "trigger public.t.old_trigger", stage, "stated row expectation"}
		}
		cases = append(cases, supersedeCraftedCase{name: name, files: files, entries: map[string]supersedecases.Entry{"0003_new.up.sql": entry}, tests: map[string]supersedeTest{"0003_new.up.sql": proof}, want: want})
	}
	return cases
}

func supersedeOlderObjectCases() []supersedeCraftedCase {
	var cases []supersedeCraftedCase
	files, entries := supersedePair()
	files["0002_old.up.sql"] += " alter table t add constraint t_old_unique unique(old);"
	files["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", files["0002_old.up.sql"]) + `create table notes(id text primary key, body text);
		do $$begin if exists(select from information_schema.columns where table_name='t' and column_name='old') then
		execute 'insert into notes select id, old from t where old is not null'; end if; end$$;
		alter table t drop constraint if exists t_old_unique;`
	cases = append(cases, supersedeCraftedCase{name: "an unlisted unique key change breaks retention", files: files, entries: entries, tests: map[string]supersedeTest{"0003_new.up.sql": supersedePairProof()}, want: []string{"retention", "constraint public.t.t_old_unique"}})
	files = map[string]string{
		"0001_rows.up.sql": "create table t(id text primary key, body text);",
		"0002_old.up.sql":  "create table readable(id text primary key, body text);",
	}
	files["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", files["0002_old.up.sql"]) + "drop table if exists readable;"
	proof := supersedeTest{
		oldRows: func(ctx context.Context, db *pgxpool.Pool) error {
			return supersedeTag(ctx, db, "INSERT 0 1", "insert into readable(id, body) values ('old-row', 'old-body') on conflict(id) do update set body = excluded.body")
		},
		oldReader: func(ctx context.Context, db *pgxpool.Pool) error {
			if err := supersedeAssert(ctx, db, "select body = 'old-body' from readable where id = 'old-row'"); err != nil {
				return err
			}
			return supersedeTextWrites(ctx, db, "readable")
		},
		rows: func(ctx context.Context, db *pgxpool.Pool, _ func(string) bool) error {
			if err := supersedePairTableRows(ctx, db, false); err != nil {
				return err
			}
			if err := supersedeAssert(ctx, db, "select to_regclass('readable') is null"); err != nil {
				return err
			}
			return supersedeTextWrites(ctx, db, "t")
		},
	}
	cases = append(cases, supersedeCraftedCase{name: "an unlisted old reader table drop breaks retention", files: files, entries: map[string]supersedecases.Entry{"0003_new.up.sql": {}}, tests: map[string]supersedeTest{"0003_new.up.sql": proof}, want: []string{"retention", "relation public.readable"}})
	files = map[string]string{
		"0001_rows.up.sql": `create table t(id text primary key, body text);
			create function body_allowed(text) returns boolean language sql immutable as $$select true$$;`,
		"0002_old.up.sql": "alter table t add constraint t_body_allowed check(body_allowed(body));",
	}
	files["0003_new.up.sql"] = supersedeDirective("0002_old.up.sql", files["0002_old.up.sql"]) + "create or replace function body_allowed(text) returns boolean language sql immutable as $$select $1 is distinct from 'blocked'$$;"
	cases = append(cases, supersedeCraftedCase{name: "L references an existing function through a CHECK constraint", files: files, entries: map[string]supersedecases.Entry{"0003_new.up.sql": {}}, tests: map[string]supersedeTest{"0003_new.up.sql": supersedeSharedTableProof()}, want: []string{"retention", "function public.body_allowed(text)"}})
	files, entries = supersedePair()
	files["0003_new.up.sql"] += ` create function break_old_write() returns trigger language plpgsql as $$begin new.body = 'trigger-corruption'; return new; end$$;
		create trigger break_old_write before update on t for each row execute function break_old_write();`
	entry := entries["0003_new.up.sql"]
	entry.Changes = []supersedecases.Change{{Name: "trigger public.t.break_old_write", Reason: "The older release updates body explicitly."}}
	entries["0003_new.up.sql"] = entry
	proof = supersedePairProof()
	proof.oldReader = func(ctx context.Context, db *pgxpool.Pool) error {
		return supersedeAssert(ctx, db, "select old = 'old-note' from t where id = 'old-row'")
	}
	proof.changes = map[string]func(context.Context, *pgxpool.Pool) error{"trigger public.t.break_old_write": supersedeOlderExplicit}
	cases = append(cases, supersedeCraftedCase{name: "a listed added trigger breaks an older write", files: files, entries: entries, tests: map[string]supersedeTest{"0003_new.up.sql": proof}, want: []string{"0003_new.up.sql", "trigger public.t.break_old_write", "after N", "older-updated"}})
	files, entries = supersedePair()
	files["0001_rows.up.sql"] += " create sequence reader_draw;"
	files["0003_new.up.sql"] += " do $$begin if exists(select from information_schema.columns where table_name='t' and column_name='old') then alter table t alter column old set default 'fallback'; end if; end$$;"
	entry = entries["0003_new.up.sql"]
	entry.Changes = []supersedecases.Change{{Name: "column public.t.old", Reason: "The older release explicitly writes old and draws a sequence number."}}
	entries["0003_new.up.sql"] = entry
	proof = supersedePairProof()
	reader := func(ctx context.Context, db *pgxpool.Pool) error {
		if err := supersedeAssert(ctx, db, "select nextval('reader_draw') = 1"); err != nil {
			return err
		}
		return supersedeOlderExplicit(ctx, db)
	}
	proof.oldReader = reader
	proof.changes = map[string]func(context.Context, *pgxpool.Pool) error{"column public.t.old": reader}
	pairRows := proof.rows
	proof.rows = func(ctx context.Context, db *pgxpool.Pool, ran func(string) bool) error {
		if err := supersedeAssert(ctx, db, "select last_value = 1 and not is_called from reader_draw"); err != nil {
			return err
		}
		return pairRows(ctx, db, ran)
	}
	cases = append(cases, supersedeCraftedCase{name: "sequence consuming older readers use separate disposable copies", files: files, entries: entries, tests: map[string]supersedeTest{"0003_new.up.sql": proof}})
	for _, changeLater := range []bool{false, true} {
		files := map[string]string{
			"0001_rows.up.sql":    "create table t(id text primary key, body text);",
			"0002_old.up.sql":     "alter table t add column old text;",
			"0003_between.up.sql": "alter table t add column later text;",
		}
		nextSQL := supersedeDirective("0002_old.up.sql", files["0002_old.up.sql"]) + "alter table t drop column if exists old;"
		if changeLater {
			nextSQL += " alter table t alter column later type varchar(100);"
		}
		files["0004_new.up.sql"] = nextSQL
		checkOlder := func(ctx context.Context, db *pgxpool.Pool) error {
			if err := supersedeAssert(ctx, db, "select body = 'old-body' from t where id = 'old-row'"); err != nil {
				return err
			}
			return supersedeTextWrites(ctx, db, "t")
		}
		proof := supersedeTest{
			oldRows: func(ctx context.Context, db *pgxpool.Pool) error {
				return supersedeTag(ctx, db, "INSERT 0 1", `insert into t(id, body, old)
					select case when exists(select from t where id = 'old-row') then 'late-row' else 'old-row' end,
						case when exists(select from t where id = 'old-row') then 'late-body' else 'old-body' end,
						case when exists(select from t where id = 'old-row') then 'late-note' else 'old-note' end`)
			},
			oldReader: checkOlder,
			changes:   map[string]func(context.Context, *pgxpool.Pool) error{"column public.t.old": checkOlder},
			rows: func(ctx context.Context, db *pgxpool.Pool, ran func(string) bool) error {
				if err := supersedePairTableRows(ctx, db, ran("0002_old.up.sql")); err != nil {
					return err
				}
				return supersedeTextWrites(ctx, db, "t")
			},
		}
		entry := supersedecases.Entry{Changes: []supersedecases.Change{{Name: "column public.t.old", Reason: "Older releases read and write id and body, not old."}}}
		name := "dropping a listed column before a later column shifts only the later column's position"
		var want []string
		if changeLater {
			name = "dropping a listed column cannot hide a type change on a shifted later column"
			want = []string{"retention", "0004_new.up.sql", "column public.t.later"}
		}
		cases = append(cases, supersedeCraftedCase{name: name, files: files, entries: map[string]supersedecases.Entry{"0004_new.up.sql": entry}, tests: map[string]supersedeTest{"0004_new.up.sql": proof}, want: want})
	}
	return cases
}

func supersedeFalseLinkedProofs() map[string]supersedeTest {
	tests := supersedeLinkedProofs()
	proof := tests["0005_new_b.up.sql"]
	proof.oldReader = func(ctx context.Context, db *pgxpool.Pool) error {
		if err := supersedeAssert(ctx, db, "select count(*) = 2 and min(id) = 73 and max(id) = 83 from b"); err != nil {
			return err
		}
		return supersedeIntegerWrites(ctx, db, "b")
	}
	proof.rows = func(ctx context.Context, db *pgxpool.Pool, ran func(string) bool) error {
		if err := supersedeAssert(ctx, db, "select count(*) = 0 from b_new"); err != nil {
			return err
		}
		if ran("0003_old_b.up.sql") {
			if err := supersedeAssert(ctx, db, "select count(*) = 2 and min(id) = 73 and max(id) = 83 from b"); err != nil {
				return err
			}
			if err := supersedeIntegerWrites(ctx, db, "b"); err != nil {
				return err
			}
		}
		return supersedeIntegerWrites(ctx, db, "b_new")
	}
	tests["0005_new_b.up.sql"] = proof
	return tests
}
