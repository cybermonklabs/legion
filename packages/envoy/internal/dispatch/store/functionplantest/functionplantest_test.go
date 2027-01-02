package functionplantest

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testwait.Run(m)) }

const tables = `
	create table parents (key text primary key, project text not null);
	create table items (id integer primary key, parent text, label text, names text[] not null default '{}');
	create index items_parent on items (parent) where parent <> '';
	create index items_names on items using gin (names);
	create table notes (id integer primary key, note text);
	insert into parents values ('P-1', 'P');
	insert into items values (1, 'P-1', 'first', '{P-1}');
	insert into notes values (1, 'one');
	create function find_label(p_label text) returns integer language sql stable as $$ select id from items where label = p_label $$;
	create function find_own(label text) returns integer language plpgsql stable as $$ begin return (select i.id from items i where i.label = find_own.label); end $$;
	create function item_of(p_id integer, out id integer, out label text) language sql stable as $$ select i.id, i.label from items i where i.id = p_id $$;`

func TestCheckFindsEachWholeReadInsideAFunction(t *testing.T) {
	t.Parallel()
	server := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if server == "" {
		testdb.SkipOutsideCI(t, "DISPATCH_TEST_DATABASE_URL must be set to plan the functions of a database")
	}
	conn, err := pgx.Connect(t.Context(), testdb.DatabaseOn(t, server, "", "functionplans"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(t.Context()); err != nil && t.Context().Err() == nil {
			t.Error(err)
		}
	})
	if _, err := conn.Exec(t.Context(), tables); err != nil {
		t.Fatal(err)
	}
	const eachRow = "after insert or update on items for each row"
	for _, row := range []struct {
		name, trigger, body string
		want                []string
	}{
		{"a search by the key", eachRow, `begin perform from parents where key = new.parent; return null; end`, nil},
		{"a search that no index serves", eachRow, `begin perform from items where label = new.label; return null; end`, []string{"checked reads items whole"}},
		{"a search of a list by its index", eachRow, `begin perform from items where names && array[new.label]; return null; end`, nil},
		{"the condition of a partial index", eachRow, `begin perform from items where new.parent <> '' and parent = new.parent and parent <> ''; return null; end`, nil},
		{"a partial index without its condition", eachRow, `begin perform from items where parent = new.parent; return null; end`, []string{"checked reads items whole"}},
		{"one of two conditions without an index", eachRow, `begin perform from items where id = new.id or label = new.label; return null; end`, []string{"checked reads items whole"}},
		{"a whole read in a function that it calls", eachRow, `begin perform find_label(new.label); return null; end`, []string{"find_label reads items whole"}},
		{"a whole read in a condition", eachRow, `begin if exists (select from items where label = new.label) then return null; end if; return null; end`, []string{"checked reads items whole"}},
		{"a whole read in an assignment", eachRow, `declare v integer; begin v := (select max(id) from items where label = new.label); return null; end`, []string{"checked reads items whole"}},
		{"a write", eachRow, `begin update parents set project = new.label where key = new.parent; delete from items where label = new.label; return null; end`, []string{"checked reads items whole"}},
		{"the rows of the statement", "after insert on items referencing new table as added for each statement",
			`begin perform from added a join parents p on p.key = a.parent; perform from added a join items i on i.label = a.label; return null; end`, []string{"checked reads items whole"}},
		{"the fields of a loop's record", eachRow,
			`declare r record; begin for r in select id, label from items where id = new.id loop perform from items where id = r.id; perform from items where label = r.label; end loop; return null; end`,
			[]string{"checked reads items whole"}},
		{"the fields of a record that a function fills", eachRow,
			`declare r record; s record; begin r := item_of(new.id); select i.id, i.label into s from items i where i.id = r.id; perform from items where id = s.id; return null; end`, nil},
		{"a whole read by a field of a record that a function fills", eachRow,
			`declare r record; begin r := item_of(new.id); perform from items where label = r.label; return null; end`, []string{"checked reads items whole"}},
		{"an argument behind the name of its function", eachRow, `begin perform find_own(new.label); return null; end`, []string{"find_own reads items whole"}},
		{"a copy of the row", eachRow, `declare r record; begin r := new; perform from items where id = r.id; return null; end`, nil},
		{"a variable of the row's type", eachRow, `declare t public.items%rowtype; begin t := new; t.id := 2; perform from items where id = t.id; return null; end`, nil},
		{"the place of the row", eachRow, `begin perform from items where ctid = new.ctid; return null; end`, nil},
		{"a case statement", eachRow, `begin case new.label when 'a' then perform from items where id = 1; else perform from items where label = 'b'; end case; return null; end`, []string{"checked reads items whole"}},
		{"a text that is made at run time", eachRow, `begin execute 'select 1'; return null; end`, []string{"checked has no plan: its text is made at run time"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := check(t, conn, `create function checked() returns trigger language plpgsql as $$ `+row.body+` $$;
				create trigger checked `+row.trigger+` execute function checked()`)
			if !slices.Equal(got, row.want) {
				t.Errorf("found %q, want %q", got, row.want)
			}
		})
	}
	t.Run("the rows of the statement on two tables with other columns", func(t *testing.T) {
		got := check(t, conn, `
			create function checked() returns trigger language plpgsql as $$ begin
				if tg_table_name = 'items' then perform from added a join parents p on p.key = a.parent; else perform from added a join notes n on n.note = a.note; end if;
				perform from added a where a.missing;
				return null; end $$;
			create trigger checked after insert on items referencing new table as added for each statement execute function checked();
			create trigger checked after insert on notes referencing new table as added for each statement execute function checked()`)
		want := []string{`checked has no plan: ERROR: column a.missing does not exist (SQLSTATE 42703)`, "checked reads notes whole"}
		if !slices.Equal(got, want) {
			t.Errorf("found %q, want %q", got, want)
		}
	})
	t.Run("two tables, one of them with the column", func(t *testing.T) {
		got := check(t, conn, `
			create function checked() returns trigger language plpgsql as $$ begin
				if tg_table_name = 'items' then perform from items where label = new.label; else perform from notes where id = new.id; perform from notes where note = new.note; end if;
				perform from notes where note = new.missing;
				return null; end $$;
			create trigger checked after insert on items for each row execute function checked();
			create trigger checked after insert on notes for each row execute function checked()`)
		want := []string{`checked has no plan: ERROR: column "missing" not found in data type items (SQLSTATE 42703)`, "checked reads items whole", "checked reads notes whole"}
		if !slices.Equal(got, want) {
			t.Errorf("found %q, want %q", got, want)
		}
	})
}

func check(t *testing.T, conn *pgx.Conn, function string) []string {
	t.Helper()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	if _, err := tx.Exec(t.Context(), function); err != nil {
		t.Fatal(err)
	}
	roots, err := TriggerFunctions(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	report, err := Check(t.Context(), conn, roots)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, fault := range report.Faults {
		text, _, _ := strings.Cut(fault.String(), " | ")
		text, _, _ = strings.Cut(text, " whole (")
		if fault.Refused == nil {
			text += " whole"
		}
		found = append(found, text)
	}
	slices.Sort(found)
	return found
}
