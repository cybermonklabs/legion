package contractstore

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
)

func composition(parts ...any) contractsource.Composition {
	rules := contractsource.Composition{nil}
	var statement []contractsource.TextPart
	for _, part := range parts {
		switch part := part.(type) {
		case string:
			statement = append(statement, contractsource.TextPart{Text: part})
		case []string:
			var choices [][]contractsource.TextPart
			for _, text := range part {
				choice := []contractsource.TextPart{}
				if text != "" {
					choice = append(choice, contractsource.TextPart{Text: text})
				}
				choices = append(choices, choice)
			}
			rules = append(rules, choices)
			statement = append(statement, contractsource.TextPart{Rule: len(rules)})
		}
	}
	rules[0] = [][]contractsource.TextPart{statement}
	return rules
}

// TestComposedUsesRepeatedName reads a relation whose dotted name can repeat without end.
func TestComposedUsesRepeatedName(t *testing.T) {
	name := []contractsource.TextPart{{Rule: 2}, {Text: "."}, {Rule: 2}}
	rules := contractsource.Composition{
		{{{Text: "select id from "}, {Rule: 2}, {Text: " where true"}}},
		{{{Text: "entries"}}, name},
	}
	for table, want := range map[string]bool{"entries": true, "notes": false} {
		if used, err := ComposedUses(rules, Change{Table: table, Kind: "dropped"}); err != nil || used != want {
			t.Errorf("contraction of %s used=%t err=%v; want %t", table, used, err, want)
		}
	}
}

func TestComposedUses(t *testing.T) {
	const unused, used, refused = "unused", "used", "refused"
	more := []string{"", " and true"}
	rows := []struct {
		name  string
		rules contractsource.Composition
		want  string
	}{
		{"named column", composition("select label from entries where true", more), used},
		{"other column", composition("select id from entries where true", more), unused},
		{"column of a part", composition("select ", []string{"id", "label"}, " from entries"), used},
		{"name in two parts", composition("select la", []string{"st", "bel"}, " from entries"), used},
		{"name cut by a phrase", composition("select la", []string{"st from entries", "bel from entries"}), used},
		{"text in quotes", composition("select 'label' from entries where true", more), unused},
		{"folded name", composition("select LABEL from Entries where true", more), used},
		{"quoted name", composition(`select "label" from "entries" where true`, more), used},
		{"quoted other name", composition(`select "Label" from entries where true`, more), unused},
		{"escaped quoted name", composition(`select u&"l\0061bel" from entries where true`, more), refused},
		{"comment", composition("select id /* label */ from entries where true", more), unused},
		{"last comment", composition("select id from entries -- label"), unused},
		{"comment to a carriage return", composition("select id -- id\rfrom entries where label", more), used},
		{"escaped quoted table", composition(`select * from people join u&"entries" on true`, more), refused},
		{"derived name", composition("select max(label) as label from (select n.title as label from notes n join entries e on n.id = e.id where true", more, ") q"), unused},
		{"derived name from the table", composition("select max(label) from (select e.label from entries e where true", more, ") q"), used},
		{"name of the outer query", composition("select e.id from entries e where exists (select 1 from notes n where n.id = label", more, ")"), used},
		{"name of the outer query, deeper", composition("select e.id from entries e where exists (select 1 from (select n.id from notes n where n.id = label", more, ") q)"), used},
		{"name beside a union", composition("select id from entries union select label from notes where true", more), unused},
		{"name in a defined query", composition("with f as (select label from notes) select e.id from entries e where true", more), unused},
		{"name after a defined query", composition("with f as (select n.id from notes n) select label from entries where true", more), used},
		{"name with no list", composition("select label", []string{" from entries", ""}), used},
		{"conflicting name", composition("insert into entries (id) select n.id from notes n on conflict (id) do update set id = label where true", more), used},
		{"conflicting row", composition("insert into entries as e (id) select n.id from notes n on conflict (id) do update set id = e.label where true", more), used},
		{"conflicting bare name", composition("insert into entries (id) select n.id from notes n on conflict (id) do update set id = 1 where label is null", more), used},
		{"returned name", composition("insert into entries (id) select n.id from notes n where true", more, " returning label"), used},
		{"updated from another", composition("update entries set id = n.id from notes n where label = n.id", more), used},
		{"deleted using another", composition("delete from entries using notes n where label = n.id", more), used},
		{"joined list in parentheses", composition("select q.a from ((select n.id from notes n) union all (select e.id from entries e)) q(a) where true", more), unused},
		{"outer name in a defined query", composition("select e.id from entries e where exists (with f as (select n.id from notes n where n.id = label", more, ") select 1 from f)"), used},
		{"outer name in a lateral defined query", composition("select q.x from entries e cross join lateral (with f as (select n.id, label as x from notes n where true", more, ") select x from f) q"), used},
		{"outer name in a nested defined query", composition("with g as (select e.id from entries e where exists (with f as (select n.id from notes n where n.id = label", more, ") select 1 from f)) select id from g"), used},
		{"outer name in a scalar defined query", composition("select (with f as (select n.id from notes n where n.id = label", more, ") select max(id) from f) from entries"), used},
		{"outer name in an update's defined query", composition("update entries set id = (with f as (select n.id from notes n where n.id = label", more, ") select max(id) from f)"), used},
		{"outer name in an update's query", composition("update entries set id = (select max(n.id) from notes n where n.id = label", more, ")"), used},
		{"outer name in a delete's query", composition("delete from entries where exists (select 1 from notes n where n.id = label", more, ")"), used},
		{"outer name in a returned query", composition("insert into entries (id) values (1) returning (select max(n.id) from notes n where n.id = label", more, ")"), used},
		{"name that joins", composition("select n.id from others n join entries e using (label) where true", more), used},
		{"name in a function of the list", composition("select x from entries e, generate_series(1, label) x where true", more), used},
		{"outer name in a lateral union", composition("select q.id from entries e cross join lateral (select n.id from notes n union select m.id from notes m where m.id = label", more, ") q"), used},
		{"outer name before the list", composition("select (select max(n.id) from notes n where n.id = label", more, "), e.id from entries e"), used},
		{"query among inserted values", composition("insert into notes (id) values ((select max(label) from entries where true", more, "))"), used},
		{"name of no outer query", composition("with f as (select n.id from notes n where n.id = label", more, ") select e.id from entries e, f"), unused},
		{"statement read elsewhere", composition("/* tag */ \x03", more[:1]), unused},
		{"statement after settings", composition("set local lock_timeout = 1; ", []string{"\x03"}), unused},
		{"statement read elsewhere, extended", composition("\x03 and label = 1", more), refused},
		{"statement extended in one form", composition("\x03", []string{" ", " and label = 1"}), refused},
		{"statement extended with a list", composition("\x03 order by (", []string{"1", "2"}, ")"), refused},
		{"statement extended before another", composition("\x03 limit 1; select ", []string{"1", "2"}), refused},
		{"grouped statement, extended", composition("select 1 from (\x03 and ", []string{"1", "2"}, ") q"), refused},
		{"statement in quotes", composition("select '\x03' from entries where true", more), refused},
		{"counted statement", composition("select count(*) from (", []string{"\x03"}, ") q"), unused},
		{"spliced list", composition("\x03with found as (select n.id from notes n where n.kind = 1)", []string{"\n", " "}, "\x03"), unused},
		{"spliced list item", composition("\x03 found as (select n.id from notes n where n.kind = 1)", []string{",", " ,"}, "\x03"), unused},
		{"spliced use", composition("\x03 found as (select e.label from entries e)", []string{",", " ,"}, "\x03"), used},
		{"spliced outer name", composition("\x03with found as (select n.id from notes n where label = 1)", []string{"\n", " "}, "\x03"), used},
		{"spliced outer alias", composition("\x03with found as (select n.id from notes n where o.label = 1)", []string{"\n", " "}, "\x03"), used},
		{"spliced condition", composition("\x03 and label = ", []string{"1", "2"}, "\x03"), refused},
		{"set statement", composition("set local statement_timeout = '", []string{"\x01"}, "ms'"), unused},
		{"statement after a set", composition("set local lock_timeout = '", []string{"\x01"}, "ms'; select label from entries"), used},
		{"statement that starts inside", composition([]string{"", "select id from entries where true"}, " and id > 1"), unused},
		{"use that starts inside", composition([]string{"", "select id from entries where true"}, " and label > 1"), used},
		{"only a part of a statement", composition(" and id > ", []string{"1", "2"}), refused},
		{"statement not read", composition("execute ", []string{"entries", "notes"}), refused},
		{"savepoint", composition("rollback to savepoint label_", []string{"1", "2"}, "; release savepoint entries"), unused},
		{"use after a savepoint", composition("savepoint s_", []string{"1", "2"}, "; select label from entries"), used},
		{"truncated table", composition("truncate ", []string{"entries", "notes"}), used},
		{"partition of the table", composition("create table entries_v", []string{"\x01"}, " partition of entries for values from (1) to (2)"), used},
		{"partition of another table", composition("alter table notes detach partition notes_v", []string{"\x01"}, " concurrently"), unused},
		{"use after a definition", composition("drop index if exists notes_", []string{"a", "b"}, "; select label from entries"), used},
		{"trigger on another table", composition("create trigger noted after insert on notes for each row execute function note_", []string{"a", "b"}, "()"), unused},
		{"trigger that gets the table's name", composition("create trigger noted after insert on notes for each row execute function note_", []string{"a", "b"}, "('entries')"), used},
		{"definition of a view", composition("create view shown as select n.id from notes n join entries e on n.id = e.", []string{"id", "name"}), used},
		{"no defined query", composition("with ", []string{"", "q as (select id from notes) "}, "select id from entries"), unused},
		{"use after no defined query", composition("with ", []string{"", "q as (select id from notes) "}, "select label from entries"), used},
		{"no defined query before an insert", composition("with ", []string{"", "q as (select id from notes) "}, "insert into notes (id) values (1)"), unused},
		{"no body of a defined query", composition("with q as ", []string{"", "(select id from notes) "}, "select id from entries"), unused},
		{"searched query", composition("with recursive q as (select id from entries) search depth first by id set s select ", []string{"1", "2"}, " from q"), refused},
		{"unknown text in quotes", composition("select id from entries where id = '", []string{"\x02"}, "'", more), unused},
		{"unknown text in quotes, used", composition("select id from entries where label = '", []string{"\x02"}, "'", more), used},
		{"unknown text", composition("select id from entries where id = ", []string{"\x02", "1"}, more), refused},
		{"unknown text in escaped quotes", composition("select id from entries where id = e'\x02'", more), refused},
		{"unknown text as a name", composition("select id from entries where \"\x02\" = 1", more), refused},
		{"unknown text as a quoted name part", composition("select id from entries where \"", []string{"\x02"}, "\" = 1", more), refused},
		{"unknown text as a table", composition("select '\x02'::regclass where true", more), refused},
		{"unread text without the table", composition("select id from notes where ) ", []string{"title", "id"}, more), unused},
		{"unread text with the table", composition("select id from ", []string{"entries", "notes"}, " where )", more), refused},
		{"unread text that joins to the table", composition("select id from ent", []string{"ries", "ity"}, " where )", more), refused},
		{"unread text with a partition of the table", composition("select id from entries_default where )", more), refused},
		{"unread text with a number in the name", composition("select id from notes", []string{"\x01"}, " where )", more), unused},
		{"prepared name without the table", composition("read_", []string{"notes", "titles"}), refused},
		{"unread text with a quote and an unknown value", composition("select '", []string{"a' || '", "b"}, "' || \x02 from notes"), refused},
		{"unread text with an escaped name", composition("select id from u&\"\\0065ntries\" where )", more), refused},
		{"name of the catalog", composition("vacuum \"public\".\"", []string{"\x04"}, "\"", []string{"", ""}), unused},
		{"name of the catalog as a table", composition("select id from \"", []string{"\x04"}, "\" where true", []string{"", ""}), refused},
		{"name of the catalog as a column", composition("select \"", []string{"\x04"}, "\" from entries", []string{"", ""}), refused},
		{"name of the catalog in quotes", composition("select id from entries where id = '", []string{"\x04"}, "'", []string{"", ""}), refused},
		{"name of the catalog with no quotes", composition("vacuum ", []string{"\x04"}, []string{"", ""}), refused},
		{"unknown text in a line comment", composition("select id -- \x02 \n from entries where true", more), refused},
		{"unknown text in a comment", composition("select id /* ", []string{"\x02"}, " */ from entries where true", more), refused},
		{"comment to the end", composition("select id from entries -- label", more), unused},
		{"comment made by two parts", composition("select id -", []string{"- 1", "2"}, " from entries"), refused},
		{"quote closed by another part", composition("select '", []string{"a' || label || '", "b"}, "' from entries"), used},
		{"dollar quote", composition("select $$label$$, $a$ $$label$$ $a$ from entries where true", more), unused},
		{"use after a dollar quote", composition("select $a$it's$a$, label from entries where true", more), used},
		{"table in a dollar quote", composition("select $$entries$$::regclass where true", more), used},
		{"part in a dollar quote", composition("select $$", []string{"a$$, label, $$", "b"}, "$$ from entries where true"), refused},
		{"function body", composition("create function read() returns text language sql as $$ select label from entries $$", more[:1]), refused},
		{"procedure body", composition("create or replace procedure keep() language sql as 'delete from entries'", more[:1]), refused},
		{"body of a function on other tables", composition("create function read() returns text language sql as $$ select label from notes $$", more[:1]), unused},
		{"block in a dollar quote", composition("do $$ begin delete from entries; end $$", more[:1]), refused},
		{"name cut in a quote", composition("select id from entries where kind = '", []string{"a' and id = '", "b' and '1' = '"}, "c'"), unused},
		{"use cut in a quote", composition("select id from entries where kind = '", []string{"a' and label = '", "b' and '1' = '"}, "c'"), used},
		{"names that meet", composition("select e.", []string{"id", "title"}, []string{" from", ", 1 from"}, []string{" entries", " notes"}, " e"), unused},
		{"schema from the catalog", composition("select \"", []string{"\x04"}, "\".pg_stat_statements_reset(0) from entries where true", []string{"", ""}), unused},
		{"use beside a schema from the catalog", composition("select \"", []string{"\x04"}, "\".pg_stat_statements_reset(0), label from entries where true", []string{"", ""}), used},
		{"schema from the catalog that can be empty", composition("select \"", []string{"", "\x04"}, "\".pg_stat_statements_reset(0) from entries where true", []string{"", ""}), unused},
		{"function from the catalog", composition("select public.\"", []string{"\x04"}, "\"(0) from entries where true", []string{"", ""}), refused},
		{"column of a name from the catalog", composition("select \"", []string{"\x04"}, "\".id from entries where true", []string{"", ""}), refused},

		{"star", composition("select * from entries where true", more), used},
		{"star of another list", composition("select * from notes where id in (select id from entries)", more), unused},
		{"star of an alias", composition("select n.*, e.id from notes n join entries e on true", more), unused},
		{"star of its alias", composition("select e.* from notes n join entries e on true", more), used},
		{"star of no list", composition("select *", []string{" from entries", ""}), used},
		{"count", composition("select count(*) from entries where true", more), unused},
		{"product", composition("select id * 2, (id) * 2, 2 * id from entries where true", more), unused},
		{"natural join", composition("select id from notes natural join entries where true", more), used},
		{"whole row", composition("select to_jsonb(e) from entries e where true", more), used},
		{"whole row by name", composition("select to_jsonb(entries) from entries where true", more), used},
		{"row type", composition("select ($1::entries).id where true", more), used},
		{"row type of cast", composition("select cast($1 as entries) where true", more), used},
		{"row type of a literal", composition("select (entries '(1,a)').id where true", more), used},
		{"qualified row type of a literal", composition("select (public.entries '(1,a)').id where true", more), used},
		{"array of a row type", composition("select $1::public.entries[] where true", more), used},
		{"positional names", composition("select first from entries as e(first, second) where true", more), used},
		{"names of a function", composition("select x.a from unnest($1::text[], $2::text[]) with ordinality as x(a, b, n) join entries e on e.id = x.a where true", more), unused},
		{"row type in names", composition("select x.a from read($1) as x(a entries) where true", more), used},

		{"alias", composition("select e.label from notes n, entries e where true", more), used},
		{"other alias", composition("select n.label from notes n, entries e where true", more), unused},
		{"qualified by the table", composition("select public.entries.label from entries where true", more), used},
		{"unbound qualifier", composition("select new.label from entries where true", more), used},
		{"computed alias", composition("select t\x01.label from entries t\x01 where true", more), used},
		{"derived table", composition("select f.label from (select n.label from notes n) f join entries e on e.id = f.id where true", more), unused},
		{"unqualified name of any table", composition("select id from entries where id in (select label from notes)", more), used},
		{"alias of a joined list", composition("select j.label from (entries e join notes n on n.id = e.id) j where true", more), used},
		{"alias of a derived table", composition("select j.label from (select n.id, n.label from notes n, entries e) j where true", more), unused},
		{"defined query", composition("with f as materialized (select e.id as label from entries e) select f.label from f where true", more), unused},
		{"parentheses of two parts", composition("select e.id from entries e where e.id in ", []string{"(select n.id", "(select n.label"}, " from notes n)"), unused},
		{"use between two parentheses", composition("insert into entries ", []string{"(id", "(id, label"}, ") values ($1)"), used},
		{"use in text that never closes", composition("select id from ", []string{"entries", "", "entries where label = (1"}), used},
		{"no statement", composition("select id from ", []string{"", "(entries"}), refused},
		{"escaped text", composition(`select id from entries where id = u&'\0061' and true`, more), unused},
		{"array parameter", composition("select id from entries where id = any($1::", []string{"text", "uuid"}, "[])"), unused},
		{"function row without an alias name", composition("select a from read($1) as (a entries) where true", more), used},
		{"lateral", composition("select f.id from entries e cross join lateral (select e.label) f where true", more), used},
		{"joined list", composition("select e.id from (notes n join entries e on e.label = n.id) where true", more), used},

		{"insert", composition("insert into entries values ($1)", []string{"", ", ($2)"}), used},
		{"insert of defaults", composition("insert into entries default values", []string{"", " returning id"}), used},
		{"insert of a query", composition("insert into entries select id from notes where true", more), used},
		{"insert of a query in parentheses", composition("insert into entries (select id from notes)", []string{"", " returning id"}), used},
		{"returned row of an insert", composition("insert into entries (id) select id from notes returning *", []string{"", ", 1"}), used},
		{"returned row of another insert", composition("insert into notes (id) select id from entries returning *", []string{"", ", 1"}), unused},
		{"insert with columns", composition("insert into entries (id) values ($1)", []string{"", ", ($2)"}), unused},
		{"insert with the column", composition("insert into entries (id, label) values ($1)", []string{"", ", ($2)"}), used},
		{"insert of a defined query", composition("insert into entries (id) with f as (select 1) select * from f where true", more), unused},
		{"conflict", composition("insert into entries (id) values ($1) on conflict (id) do update set id = excluded.id", []string{"", ", label = excluded.label"}), used},
		{"row of the new values", composition("insert into entries (id) values ($1) on conflict (id) do update set id = to_jsonb(excluded)", []string{"", " returning id"}), used},
		{"constraint", composition("insert into entries (id) values ($1) on conflict on constraint entries_key do nothing", []string{"", " returning id"}), used},
		{"argument named by a keyword", composition("select octet_length(update), md5(delete), (update) from entries where true", more), unused},
		{"use beside a keyword name", composition("select octet_length(update), label from entries where true", more), used},
		{"columns named by keywords", composition("insert into entries (id, update, delete) select id, update, delete from notes where true", more), unused},
		{"update", composition("update entries set id = $1", []string{"", ", label = $2"}), used},
		{"update of another", composition("update notes set label = $1 from entries e where e.id = notes.id", more), used},
		{"delete", composition("delete from entries e using notes n where n.label = e.id", more), unused},
		{"second statement", composition("select id from notes; delete from entries where label = $1", more), used},

		{"lock", composition("select e.id from entries e where true", more, " for no key update of e skip locked"), unused},
		{"after a lock", composition("select id from entries for update limit (select label from entries)", more), used},
		{"field of a time", composition("select extract(epoch from at), id is distinct from last from entries where true", more), unused},
		{"window", composition("select row_number() over w from entries window w as (partition by id order by label)", []string{"", " limit 1"}), used},
		{"filter", composition("select count(*) filter (where label is null) from entries where true", more), used},

		{"table of text", composition("select 'public.entries'::regclass where true", more), used},
		{"table of a value", composition("select $1::regclass where true", more), refused},
		{"function that runs text", composition("select query_to_xml($1, true, false, '') where true", more), refused},
		{"function that reads a table", composition("select table_to_xml($1, true, false, '') where true", more), refused},
		{"function that rewrites", composition("select ts_rewrite($1, 'select label, id from entries') where true", more), refused},
		{"sequence of the table", composition("select nextval(' \"public\" . entries ') where true", more), used},
		{"escaped sequence", composition(`select nextval(E'entries\137id') where true`, more), refused},
		{"explained", composition("explain (analyze false) select id from entries where true", more), unused},
		{"explained use", composition("explain analyze verbose select label from entries where true", more), used},
		{"explained other statement", composition("explain (analyze) call refresh($1", []string{"", ", $2"}, ")"), refused},
		{"call", composition("call refresh($1", []string{"", ", $2"}, ")"), refused},
		{"block", composition("do 'begin end'", []string{"", " language plpgsql"}), refused},
		{"copy", composition("copy entries to stdout", []string{"", " csv"}), refused},
		{"index", composition("create index on entries (label)", []string{"", " where true"}), used},
		{"merge", composition("with f as (merge into entries using notes on true when matched then delete returning 1) select 1", []string{"", " limit 1"}), refused},
		{"table statement", composition("table entries", []string{"", " limit 1"}), refused},
		{"statement with no first word", composition([]string{"with f as (select 1)", ""}, ", g as (select label from entries) select * from g"), used},
		{"comment around a part", composition("select id /* read by ", []string{"label", "id"}, " */ from entries where true", more), unused},
		{"comment that a part can end", composition("select id /* read by ", []string{"label", "*/ label /*"}, " */ from entries where true", more), refused},
		{"line comment around a part", composition("select id -- read by ", []string{"label", "id"}, "\nfrom entries where true", more), unused},
		{"line comment that a part can end", composition("select id -- read by ", []string{"label", "\n, label"}, "\nfrom entries where true", more), refused},
		{"prepared name", composition("read_", []string{"entries", "notes"}), refused},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			found, err := ComposedUses(row.rules, Change{Table: "entries", Column: "label", Kind: "dropped"})
			got := unused
			if err != nil {
				got = refused
			} else if found {
				got = used
			}
			if got != row.want {
				t.Errorf("entries.label is %s; want %s (error %v)", got, row.want, err)
			}
		})
	}
	nested := contractsource.Composition{
		{{{Text: "select "}, {Rule: 2}, {Text: " from entries e"}}},
		{{{Text: "id"}}, {{Text: "e."}, {Rule: 2}}},
	}
	for column, want := range map[string]bool{"id": true, "label": false} {
		if found, err := ComposedUses(nested, Change{Table: "entries", Column: column, Kind: "dropped"}); err != nil || found != want {
			t.Errorf("contraction of entries.%s used=%t err=%v; want %t", column, found, err, want)
		}
	}
	if found, err := ComposedUses(composition("select octet_length(update) from entries where true", more), Change{Table: "entries", Column: "update", Kind: "dropped"}); err != nil || !found {
		t.Errorf("contraction of entries.update used=%t err=%v; want true", found, err)
	}
	pattern := contractsource.Composition{
		{{{Text: "select id from entries where key ~ '"}, {Rule: 2}, {Text: "' and "}, {Rule: 3}}},
		{{{Text: "^[a-z]+(?:[ ,.]|$)"}}, {{Text: "/* label"}}, {{Text: "\"label"}}},
		{{{Text: "true"}}, {{Text: "false and "}, {Rule: 3}}},
	}
	for column, want := range map[string]bool{"key": true, "label": false} {
		if found, err := ComposedUses(pattern, Change{Table: "entries", Column: column, Kind: "dropped"}); err != nil || found != want {
			t.Errorf("contraction of entries.%s beside a pattern used=%t err=%v; want %t", column, found, err, want)
		}
	}
	for _, row := range []struct {
		name, before, repeated, after, want string
		change                              Change
	}{
		{"unused beside parameters", "select id from entries where id = any(array[", "$\x01::int", "])", unused, Change{Table: "entries", Column: "label"}},
		{"used before parameters", "select id from entries where label = any(array[", "$\x01::int", "])", used, Change{Table: "entries", Column: "label"}},
		{"used after parameters", "select id from entries where id = any(array[", "$\x01::int", "]) and label", used, Change{Table: "entries", Column: "label"}},
		{"dollar in the column", "select id from entries where id = any(array[", "$\x01::int", "])", used, Change{Table: "entries", Column: "int$1"}},
		{"keyword before a parameter", "select id from entries where id in (", "$\x01 and", " true)", refused, Change{Table: "entries", Column: "label"}},
		{"name after a parameter", "select id from entries where id in (", "$\x01 or id = $1", "2)", refused, Change{Table: "entries", Column: "label"}},
	} {
		loop := contractsource.Composition{
			{{{Text: row.before}, {Rule: 2}, {Text: row.after}}},
			{{}, {{Text: ","}, {Rule: 2}}, {{Text: row.repeated}, {Rule: 2}}},
		}
		found, err := ComposedUses(loop, row.change)
		got := unused
		if err != nil {
			got = refused
		} else if found {
			got = used
		}
		if got != row.want {
			t.Errorf("%s: %s is %s; want %s (error %v)", row.name, row.change.Target(), got, row.want, err)
		}
	}
	listed := func(before, between, after string) contractsource.Composition {
		return contractsource.Composition{
			{{{Text: before}, {Rule: 2}, {Text: after}}},
			{{}, {{Rule: 3}}, {{Rule: 3}, {Text: between}, {Rule: 2}}},
			{{{Text: "asked"}}, {{Text: "it''s answered"}}},
		}
	}
	for _, row := range []struct {
		name  string
		rules contractsource.Composition
		want  string
	}{
		{"list of texts", listed("select id from entries where kind in ('", "', '", "')"), unused},
		{"use before a list of texts", listed("select id from entries where label in ('", "','", "')"), used},
		{"use after a list of texts", listed("select id from entries where kind in ('", "',\n'", "') and label is null"), used},
		{"rows of texts", listed("select v.kind from (values ('", "'), ('", "')) v(kind) join entries e on e.id = v.kind"), unused},
		{"use between rows of texts", listed("select v.kind from (values ('", "'), (label), ('", "')) v(kind), entries e"), refused},
		{"call between texts", listed("select id from entries where kind in ('", "', f('", "')"), refused},
		{"use between texts", listed("select id from entries where kind in ('", "', label, '", "')"), refused},
	} {
		found, err := ComposedUses(row.rules, Change{Table: "entries", Column: "label", Kind: "dropped"})
		got := unused
		if err != nil {
			got = refused
		} else if found {
			got = used
		}
		if got != row.want {
			t.Errorf("%s: entries.label is %s; want %s (error %v)", row.name, got, row.want, err)
		}
	}
	joinedRules := func(column string) contractsource.Composition {
		return contractsource.Composition{
			{{{Text: "select id from entries where "}, {Rule: 2}, {Rule: 3}}},
			{{{Text: "kind = 'a' and "}, {Rule: 4}}, {{Rule: 4}}},
			{{{Text: "_at is null"}}, {{Text: " is null"}}},
			{{{Text: "("}, {Rule: 2}, {Text: ") and "}, {Text: column}}, {{Text: column}}},
		}
	}
	for column, want := range map[string]bool{"created": false, "label": true} {
		if found, err := ComposedUses(joinedRules(column), Change{Table: "entries", Column: "label", Kind: "dropped"}); err != nil || found != want {
			t.Errorf("contraction of entries.label beside %s cut between texts used=%t err=%v; want %t", column, found, err, want)
		}
	}
	nesting := func(inside, last string) contractsource.Composition {
		return contractsource.Composition{
			{{{Text: "select "}, {Rule: 2}, {Text: ", " + last + " from entries e where true"}}},
			{{{Text: "coalesce(" + inside + ", "}, {Rule: 2}, {Text: ")"}}, {{Text: "''"}}, {{Text: "(select n.id from notes n where n.id = "}, {Rule: 2}, {Text: ")"}}},
		}
	}
	for name, row := range map[string]struct {
		rules contractsource.Composition
		want  bool
	}{
		"beside a nested text": {nesting("e.id", "e.id"), false},
		"in a nested text":     {nesting("e.label", "e.id"), true},
		"after a nested text":  {nesting("e.id", "e.label"), true},
	} {
		if found, err := ComposedUses(row.rules, Change{Table: "entries", Column: "label", Kind: "dropped"}); err != nil || found != row.want {
			t.Errorf("%s: contraction of entries.label used=%t err=%v; want %t", name, found, err, row.want)
		}
	}
	defined := contractsource.Composition{
		{{{Text: "with "}, {Rule: 2}, {Text: " select e.id from entries e where true"}}},
		{{}, {{Text: "f as (select n.label from notes n)"}}, {{Text: "f as (select n.id from notes n), "}, {Rule: 2}}},
	}
	for column, want := range map[string]bool{"id": true, "label": false} {
		if found, err := ComposedUses(defined, Change{Table: "entries", Column: column, Kind: "dropped"}); err != nil || found != want {
			t.Errorf("contraction of entries.%s beside no defined query used=%t err=%v; want %t", column, found, err, want)
		}
	}
	numbered := composition("select id from entries_p", []string{"\x01"}, " where true")
	for table, want := range map[string]bool{"entries_p12": true, "entries_p": false, "entries": false} {
		if found, err := ComposedUses(numbered, Change{Table: table, Kind: "dropped"}); err != nil || found != want {
			t.Errorf("contraction of %s used=%t err=%v; want %t", table, found, err, want)
		}
	}
}
