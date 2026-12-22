package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// graphEdgeIndex is the index of the embedded set's marked build 20261220000107, on graph_tuples,
// whose statement names the column asserted in its include list.
const graphEdgeIndex = "public.graph_tuples_current_in"

// addedName is the name of the nth file a test adds after the embedded set, counted from 1.
func addedName(n int) string {
	return fmt.Sprintf("%d_added.up.sql", 20991231000000+n)
}

// setWith is the embedded set as the runner reads it and, after it, each of files as a migration
// of its own, in order, as Load reads them.
func setWith(t *testing.T, files ...string) []pgmigrate.Migration {
	t.Helper()
	set, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	fsys := fstest.MapFS{}
	for i, sql := range files {
		fsys[addedName(i+1)] = &fstest.MapFile{Data: []byte(sql)}
	}
	added, err := pgmigrate.Load(fsys, ".")
	if err != nil {
		t.Fatalf("load the added migrations: %v", err)
	}
	if newest := set[len(set)-1].Version; len(added) > 0 && added[0].Version <= newest {
		t.Fatalf("the added migrations start at %d, not after the embedded set's newest, %d", added[0].Version, newest)
	}
	return append(slices.Clone(set), added...)
}

// wantRefusal is a refusal a test wants: where it is (a file and its line, or the retired list)
// and the index it names.
type wantRefusal struct{ at, index string }

// atLine is the refusal of the index of the nth added file's line.
func atLine(n, line int, index string) wantRefusal {
	return wantRefusal{at: fmt.Sprintf("%s line %d", addedName(n), line), index: index}
}

// retiredEntry is the refusal of the retired list's entry index.
func retiredEntry(index string) wantRefusal {
	return wantRefusal{at: "store.RetiredIndexes", index: index}
}

// checkRefusals fails t unless got holds a refusal of each of want, every refusal holds words where
// words is set, and none names a migration of the embedded set.
func checkRefusals(t *testing.T, got []string, files int, want []wantRefusal, words string) {
	t.Helper()
	if len(want) == 0 {
		if len(got) != 0 {
			t.Errorf("%d refusals, want none:\n%s", len(got), strings.Join(got, "\n"))
		}
		return
	}
	for _, refusal := range got {
		ours := strings.HasPrefix(refusal, "store.RetiredIndexes: ")
		for n := 1; n <= files; n++ {
			ours = ours || strings.HasPrefix(refusal, addedName(n)+" line ")
		}
		if !ours {
			t.Errorf("a refusal names neither an added file nor the retired list: %s", refusal)
		}
		if !strings.Contains(refusal, words) {
			t.Errorf("a refusal does not say %q: %s", words, refusal)
		}
	}
	for _, w := range want {
		if !slices.ContainsFunc(got, func(refusal string) bool {
			return strings.HasPrefix(refusal, w.at+": ") && strings.Contains(refusal, "index "+w.index+" (")
		}) {
			t.Errorf("no refusal at %s names %s; the refusals:\n%s", w.at, w.index, strings.Join(got, "\n"))
		}
	}
}

// renamingCall is three migrations: one that defines a function whose body renames the table ib_t,
// a marked build of the index ib_t_a on ib_t, and a call of the function.
func renamingCall() []string {
	return []string{
		"create table ib_t (a int);\n" +
			"create function ib_mv() returns void language plpgsql as $$ begin alter table ib_t rename to ib_t_old; end $$",
		"-- pgmigrate:non-transactional\ncreate index concurrently if not exists ib_t_a on ib_t (a)",
		"select ib_mv()",
	}
}

// The owed set is read by an index's name and table, so a later migration that changes a marked
// build's index, renames or moves its table, renames or drops a column its statement names, or
// makes its dropped table again would leave an owed index no build declares, or none at all. A
// foreign key whose referenced key a marked unique build's index covers, and an insert … on
// conflict whose target that index covers, on its table or through a view of it, fail while the
// index is owed, since PostgreSQL takes no index that is not valid as a foreign key's target or a
// conflict's arbiter. A key a marked build declares stays that build's whatever other unique key of
// the set holds it, before or after the build, a waived unique build, unique constraint or primary
// key included, since the guard can refuse that other key and a superseded entry then leaves only
// the marked one; only a primary key or a unique constraint in the table's own create table holds
// it. A unique key that no marked build declares counts. An on conflict on constraint or a using
// index that names the index is refused.
func TestALaterMigrationKeepsOffAMarkedBuildsIndex(t *testing.T) {
	t.Parallel()
	set, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	if got := MarkedBuildRefusals(set, RetiredIndexes(), NoLongerOwedIndexes()); len(got) != 0 {
		t.Fatalf("the embedded set: %d refusals, want none:\n%s", len(got), strings.Join(got, "\n"))
	}
	listed := []string{graphEdgeIndex}
	type row struct {
		name                  string
		files                 []string
		retired, noLongerOwed []string
		want                  []wantRefusal
	}
	run := func(t *testing.T, rows []row) {
		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				got := MarkedBuildRefusals(setWith(t, row.files...), row.retired, row.noLongerOwed)
				checkRefusals(t, got, len(row.files), row.want, "")
			})
		}
	}
	run(t, []row{
		{name: "refuses alter index set", files: []string{"alter index graph_tuples_current_in set (fillfactor = 90)"},
			want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}},
		{name: "refuses a rename of the index", files: []string{"alter index if exists graph_tuples_current_in rename to graph_tuples_in"},
			want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}},
		{name: "refuses a rename of the table", files: []string{"alter table graph_tuples rename to graph_tuples_old"},
			want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}},
		{name: "refuses a drop of a named column", files: []string{"-- asserted is in the index's include list\nalter table graph_tuples drop column asserted"},
			want: []wantRefusal{atLine(1, 2, graphEdgeIndex)}},
		{name: "refuses a rename of a named column", files: []string{"alter table graph_tuples rename column asserted to asserted_at"},
			want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}},
		{name: "refuses a set schema of the table", files: []string{"create schema archive;\nalter table graph_tuples set schema archive"},
			want: []wantRefusal{atLine(1, 2, graphEdgeIndex)}},
		{name: "refuses a drop in a do body", files: []string{"do $$\nbegin\n  drop index if exists graph_tuples_current_in;\nend\n$$"},
			want: []wantRefusal{atLine(1, 3, graphEdgeIndex)}},
		{name: "refuses a column drop in a function body",
			files: []string{"create function ib_drop() returns void language plpgsql as $$\nbegin\n  alter table graph_tuples drop column asserted;\nend\n$$"},
			want:  []wantRefusal{atLine(1, 3, graphEdgeIndex)}},
		{name: "refuses an execute format drop", files: []string{"do $$ begin execute format('drop index if exists %I', 'graph_tuples_current_in'); end $$"},
			want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}},
		{name: "takes a template that names no index or table of a build",
			files: []string{"do $$ begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); end $$"}},
		{name: "refuses an execute it cannot read", files: []string{"do $$ begin execute 'drop index ' || 'graph_tuples_current_in'; end $$"},
			want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}},
		{name: "refuses a template whose placeholder stands for a whole constraint", files: []string{"do $$ begin execute format('alter table graph_tuples add constraint ib_k %s', 'unique (asserted)'); end $$"},
			want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}},
		{name: "refuses a migration libpg_query cannot parse", files: []string{"-- a statement cut short\nalter table graph_tuples rename to"},
			want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}},
		{name: "refuses a marked drop of the index", files: []string{"-- pgmigrate:non-transactional\ndrop index concurrently if exists graph_tuples_current_in"},
			want: []wantRefusal{atLine(1, 2, graphEdgeIndex)}},
		{name: "refuses a transactional drop of the index", files: []string{"drop index if exists graph_tuples_current_in"},
			want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}},
		{name: "refuses a retirement the list leaves out", retired: listed, want: []wantRefusal{retiredEntry(graphEdgeIndex)}},
		{name: "takes a retirement on both lists", retired: listed, noLongerOwed: listed},
		{name: "refuses a re-created table", files: []string{"drop table graph_tuples cascade;\ncreate table graph_tuples (id bigint)"},
			want: []wantRefusal{atLine(1, 2, graphEdgeIndex)}},
		{name: "refuses a table renamed to a dropped table's name",
			files: []string{"drop table graph_tuples cascade", "create table ib_new (id bigint);\nalter table ib_new rename to graph_tuples"},
			want:  []wantRefusal{atLine(2, 2, graphEdgeIndex)}},
		{name: "takes a re-created table whose index is no longer owed", files: []string{"drop table graph_tuples cascade;\ncreate table graph_tuples (id bigint)"},
			noLongerOwed: listed},
		{name: "refuses an upsert and a foreign key on a unique build's key",
			files: []string{
				"alter table graph_tuples add column ib_k text",
				"-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists graph_tuples_k on graph_tuples (ib_k)",
				"insert into graph_tuples (ib_k) values ('k') on conflict (ib_k) do nothing;\ncreate table ib_refs (k text references graph_tuples (ib_k))",
			},
			want: []wantRefusal{atLine(3, 1, "public.graph_tuples_k"), atLine(3, 2, "public.graph_tuples_k")}},
		{name: "refuses an upsert that names no conflict target on a unique build's table",
			files: []string{
				"alter table graph_tuples add column ib_k text",
				"-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists graph_tuples_k on graph_tuples (ib_k)",
				"insert into graph_tuples (ib_k) values ('k') on conflict do nothing",
			},
			want: []wantRefusal{atLine(3, 1, "public.graph_tuples_k")}},
		{name: "still refuses a drop of an index no longer owed",
			files:   []string{"-- pgmigrate:non-transactional\ndrop index concurrently if exists graph_tuples_current_in"},
			retired: listed, noLongerOwed: listed, want: []wantRefusal{atLine(1, 2, graphEdgeIndex)}},
	})
	t.Run("refuses each other spelling of a rename", func(t *testing.T) {
		t.Parallel()
		var rows []row
		for _, sql := range []string{
			"alter index graph_tuples rename to g2",
			"alter view graph_tuples rename column asserted to a2",
			"alter materialized view graph_tuples rename column asserted to a2",
			"alter foreign table graph_tuples rename column asserted to a2",
		} {
			rows = append(rows,
				row{name: sql, files: []string{sql}, want: []wantRefusal{atLine(1, 1, graphEdgeIndex)}},
				row{name: sql + " once no longer owed", files: []string{sql}, noLongerOwed: listed})
		}
		run(t, rows)
	})
	t.Run("refuses a call of an earlier function that renames a build's table", func(t *testing.T) {
		t.Parallel()
		run(t, []row{
			{name: "refused", files: renamingCall(), want: []wantRefusal{atLine(3, 1, "public.ib_t_a")}},
			{name: "once no longer owed", files: renamingCall(), noLongerOwed: []string{"public.ib_t_a"}},
		})
	})
	t.Run("refuses a foreign key or an on conflict on a marked unique build's key", func(t *testing.T) {
		t.Parallel()
		const tables = "create table ib_t (a int, b int);\ncreate table ib_u (x int, y int)"
		const build = "-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists ib_t_ab on ib_t (a, b)"
		const fk = "alter table ib_u add foreign key (x, y) references ib_t (a, b)"
		const upsert = "insert into ib_t (a, b) values (1, 2) on conflict (b, a) do nothing"
		const waived = "-- pgmigrate:large-table-reviewed ib_t stays below the bound\n"
		const view = "create view ib_tv as select a, b from ib_t"
		const viewUpsert = "insert into ib_tv (a, b) values (1, 2) on conflict (a, b) do nothing"
		const (
			target  = "PostgreSQL takes no index that is not valid as a foreign key's target"
			arbiter = "PostgreSQL infers no arbiter from an index that is not valid"
			relies  = "relies on the unique index"
			names   = "it names the index"
		)
		ibIndex := "public.ib_t_ab"
		for _, row := range []struct {
			row
			words string
		}{
			{row{name: "a foreign key on the build's key", files: []string{tables, build, fk}, want: []wantRefusal{atLine(3, 1, ibIndex)}}, target},
			{row{name: "its columns in another order", files: []string{tables, build, "alter table ib_u add foreign key (y, x) references ib_t (b, a)"}, want: []wantRefusal{atLine(3, 1, ibIndex)}}, target},
			{row{name: "a partial unique index of the key", files: []string{tables + ";\ncreate unique index ib_t_ab_part on ib_t (a, b) where a > 0", build, fk}, want: []wantRefusal{atLine(3, 1, ibIndex)}}, target},
			{row{name: "a unique constraint of the key dropped before the foreign key",
				files: []string{"create table ib_t (a int, b int, constraint ib_t_ab_key unique (a, b));\ncreate table ib_u (x int, y int)", build, "alter table ib_t drop constraint ib_t_ab_key;\n" + fk},
				want:  []wantRefusal{atLine(3, 2, ibIndex)}}, target},
			{row{name: "takes a primary key of the key in its table's own create table", files: []string{"create table ib_t (a int, b int, primary key (a, b));\ncreate table ib_u (x int, y int)", build, fk}}, target},
			{row{name: "a unique constraint of the key that an earlier statement of the migration adds", files: []string{tables, build, "alter table ib_t add constraint ib_t_ab_key unique (b, a);\n" + fk},
				want: []wantRefusal{atLine(3, 2, ibIndex)}}, target},
			{row{name: "a unique constraint of the key added before the build", files: []string{tables + ";\nalter table ib_t add constraint ib_t_ab_key unique (a, b)", build, fk},
				want: []wantRefusal{atLine(3, 1, ibIndex)}}, target},
			{row{name: "a primary key of the key added before the build", files: []string{tables + ";\nalter table ib_t add primary key (a, b)", build, fk},
				want: []wantRefusal{atLine(3, 1, ibIndex)}}, target},
			{row{name: "an added column's inline unique, then a build of its key",
				files: []string{tables + ";\nalter table ib_t add column c int unique", "-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists ib_t_c on ib_t (c)", "alter table ib_u add column z int references ib_t (c)"},
				want:  []wantRefusal{atLine(3, 1, "public.ib_t_c")}}, target},
			{row{name: "a unique index of a migration that is not marked, before the build", files: []string{tables + ";\ncreate unique index ib_t_ab_plain on ib_t (b, a)", build, fk}, want: []wantRefusal{atLine(3, 1, ibIndex)}}, target},
			{row{name: "a plain unique build that a superseded entry names, under the build's own name, then the build",
				files: []string{tables, "create unique index ib_t_ab on ib_t (a, b)", build, fk}, want: []wantRefusal{atLine(4, 1, ibIndex)}}, target},
			{row{name: "a plain unique build that a superseded entry names, under the build's own name, then the build and an on conflict",
				files: []string{tables, "create unique index ib_t_ab on ib_t (a, b)", build, upsert}, want: []wantRefusal{atLine(4, 1, ibIndex)}}, arbiter},
			{row{name: "a plain unique build of the key under another name, then the build",
				files: []string{tables, "create unique index ib_t_ab_plain on ib_t (a, b)", build, fk}, want: []wantRefusal{atLine(4, 1, ibIndex)}}, target},
			{row{name: "a waived plain unique build of the key after the build",
				files: []string{tables, build, waived + "create unique index ib_t_ab_plain on ib_t (a, b)", fk}, want: []wantRefusal{atLine(4, 1, ibIndex)}}, target},
			{row{name: "a waived unique constraint of the key after the build, then a foreign key",
				files: []string{tables, build, waived + "alter table ib_t add constraint ib_t_ab_key unique (a, b)", fk}, want: []wantRefusal{atLine(4, 1, ibIndex)}}, target},
			{row{name: "a waived primary key of the key after the build, then a foreign key",
				files: []string{tables, build, waived + "alter table ib_t add primary key (a, b)", fk}, want: []wantRefusal{atLine(4, 1, ibIndex)}}, target},
			{row{name: "a waived unique constraint of the key after the build, then an on conflict",
				files: []string{tables, build, waived + "alter table ib_t add constraint ib_t_ab_key unique (a, b)", upsert}, want: []wantRefusal{atLine(4, 1, ibIndex)}}, arbiter},
			{row{name: "a waived primary key of the key after the build, then an on conflict",
				files: []string{tables, build, waived + "alter table ib_t add primary key (a, b)", upsert}, want: []wantRefusal{atLine(4, 1, ibIndex)}}, arbiter},
			{row{name: "an on conflict on the build's key", files: []string{tables, build, upsert}, want: []wantRefusal{atLine(3, 1, ibIndex)}}, arbiter},
			{row{name: "takes an on conflict whose key a unique constraint in its table's own create table has", files: []string{"create table ib_t (a int, b int, unique (a, b));\ncreate table ib_u (x int, y int)", build, upsert}}, arbiter},
			{row{name: "an on conflict whose key a unique index of a migration that is not marked has", files: []string{tables + ";\ncreate unique index ib_t_ab_plain on ib_t (a, b)", build, upsert}, want: []wantRefusal{atLine(3, 1, ibIndex)}}, arbiter},
			{row{name: "an on conflict on constraint that names the build's index", files: []string{tables, build, "insert into ib_t (a, b) values (1, 2) on conflict on constraint ib_t_ab do nothing"}, want: []wantRefusal{atLine(3, 1, ibIndex)}}, names},
			{row{name: "a constraint added using the build's index", files: []string{tables, build, "alter table ib_t add constraint ib_t_ab_key unique using index ib_t_ab"}, want: []wantRefusal{atLine(3, 1, ibIndex)}}, names},
			{row{name: "a constraint added using the build's index after a waived unique constraint of the key",
				files: []string{tables, build, waived + "alter table ib_t add constraint ib_t_ab_key unique (a, b)", "alter table ib_t add constraint ib_t_ab_pkey primary key using index ib_t_ab"},
				want:  []wantRefusal{atLine(4, 1, ibIndex)}}, names},
			{row{name: "an on conflict on the build's key through a view of its table", files: []string{tables, build, view + ";\n" + viewUpsert}, want: []wantRefusal{atLine(3, 2, ibIndex)}}, arbiter},
			{row{name: "an on conflict through a view defined before the build", files: []string{tables + ";\n" + view, build, viewUpsert}, want: []wantRefusal{atLine(3, 1, ibIndex)}}, arbiter},
			{row{name: "an on conflict through a view that names the key's columns its own way",
				files: []string{tables, build, "create view ib_tv (p, q) as select a, b from ib_t;\ninsert into ib_tv (p, q) values (1, 2) on conflict (q, p) do nothing"},
				want:  []wantRefusal{atLine(3, 2, ibIndex)}}, arbiter},
			{row{name: "an on conflict through a view of a view of its table",
				files: []string{tables, build, "create view ib_tv as select * from ib_t;\ncreate view ib_tw as select a as p, b as q from ib_tv;\ninsert into ib_tw (p, q) values (1, 2) on conflict (p, q) do nothing"},
				want:  []wantRefusal{atLine(3, 3, ibIndex)}}, arbiter},
			{row{name: "an on conflict through a renamed view",
				files: []string{tables, build, view + ";\nalter view ib_tv rename to ib_tw;\ninsert into ib_tw (a, b) values (1, 2) on conflict (a, b) do nothing"},
				want:  []wantRefusal{atLine(3, 3, ibIndex)}}, arbiter},
			{row{name: "an on conflict through a view whose column a rename leaves unread",
				files: []string{tables, build, "create view ib_tv as select * from ib_t;\nalter table ib_tv rename column a to c;\ninsert into ib_tv (c, b) values (1, 2) on conflict (c, b) do nothing"},
				want:  []wantRefusal{atLine(3, 3, ibIndex)}}, relies},
			{row{name: "an on conflict through a view the rule cannot read as one table's",
				files: []string{tables, build, "create view ib_tv as select a, b from ib_t union all select x, y from ib_u;\n" + viewUpsert},
				want:  []wantRefusal{atLine(3, 2, ibIndex)}}, relies},
			{row{name: "an on conflict through a view after a plain unique build of the key",
				files: []string{tables + ";\ncreate unique index ib_t_ab_plain on ib_t (a, b)", build, view + ";\n" + viewUpsert}, want: []wantRefusal{atLine(3, 2, ibIndex)}}, arbiter},
			{row{name: "an on conflict through a view after a waived unique constraint of the key",
				files: []string{tables, build, waived + "alter table ib_t add constraint ib_t_ab_key unique (a, b)", view + ";\n" + viewUpsert}, want: []wantRefusal{atLine(4, 2, ibIndex)}}, arbiter},
			{row{name: "takes an on conflict through a view whose key a primary key in its table's own create table has",
				files: []string{"create table ib_t (a int, b int, primary key (a, b));\ncreate table ib_u (x int, y int)", build, view + ";\n" + viewUpsert}}, arbiter},
			{row{name: "takes an on conflict into a table made under the name of a dropped view of the build's table",
				files: []string{tables, build, view + ";\ndrop view ib_tv;\ncreate table ib_tv (a int, b int, unique (a, b));\n" + viewUpsert}}, arbiter},
			{row{name: "takes a foreign key and an on conflict on a plain unique build's key that no marked build has",
				files: []string{tables, "create unique index ib_t_ab_plain on ib_t (a, b)", fk + ";\n" + upsert}}, target},
			{row{name: "takes an on conflict through a view on a plain unique build's key that no marked build has",
				files: []string{tables, "create unique index ib_t_ab_plain on ib_t (a, b)", view + ";\n" + viewUpsert}}, arbiter},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				checkRefusals(t, MarkedBuildRefusals(setWith(t, row.files...), nil, nil), len(row.files), row.want, row.words)
			})
		}
	})
	t.Run("takes a rename, a set schema, a column rename and a column drop of an index no longer owed", func(t *testing.T) {
		t.Parallel()
		var rows []row
		for _, sql := range []string{
			"alter table graph_tuples rename to graph_tuples_old",
			"create schema archive;\nalter table graph_tuples set schema archive",
			"alter table graph_tuples rename column asserted to asserted_at",
			"alter table graph_tuples drop column asserted",
		} {
			rows = append(rows, row{name: sql, files: []string{sql}, noLongerOwed: listed})
		}
		run(t, rows)
	})
}

// The release before a release may still serve, and its job builds and its check reports each
// index its own set owes, so a later migration takes a marked build's index out of the owed set
// only once a released build lists it as no longer owed.
func TestAReleaseListsAnIndexBeforeALaterOneRetiresIt(t *testing.T) {
	t.Parallel()
	set, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	if got := ReleaseOrderRefusals(set, RetiredIndexes(), nil); len(got) != 0 {
		t.Fatalf("the embedded set: %d refusals, want none:\n%s", len(got), strings.Join(got, "\n"))
	}
	const words = "the listing ships in a release of its own first"
	for _, row := range []struct {
		name    string
		files   []string
		retired []string
		index   string
		want    wantRefusal
	}{
		{name: "a retirement", retired: []string{graphEdgeIndex}, index: graphEdgeIndex, want: retiredEntry(graphEdgeIndex)},
		{name: "a rename of the table", files: []string{"alter table graph_tuples rename to graph_tuples_old"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a rename of the table spelled alter index", files: []string{"alter index graph_tuples rename to graph_tuples_old"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a column rename spelled alter view", files: []string{"alter view graph_tuples rename column asserted to a2"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a column rename spelled alter materialized view", files: []string{"alter materialized view graph_tuples rename column asserted to a2"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a column rename spelled alter foreign table", files: []string{"alter foreign table graph_tuples rename column asserted to a2"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a set schema of the table", files: []string{"create schema archive;\nalter table graph_tuples set schema archive"},
			index: graphEdgeIndex, want: atLine(1, 2, graphEdgeIndex)},
		{name: "a rename of a named column", files: []string{"alter table graph_tuples rename column asserted to asserted_at"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a drop of a named column", files: []string{"alter table graph_tuples drop column if exists asserted"},
			index: graphEdgeIndex, want: atLine(1, 1, graphEdgeIndex)},
		{name: "a drop of a named column in a function body",
			files: []string{"create function ib_drop() returns void language plpgsql as $$\nbegin\n  alter table graph_tuples drop asserted;\nend\n$$"},
			index: graphEdgeIndex, want: atLine(1, 3, graphEdgeIndex)},
		{name: "a call of an earlier function that renames the table", files: renamingCall(),
			index: "public.ib_t_a", want: atLine(3, 1, "public.ib_t_a")},
		{name: "the table dropped and created again", files: []string{"drop table graph_tuples cascade;\ncreate table graph_tuples (id bigint)"},
			index: graphEdgeIndex, want: atLine(1, 2, graphEdgeIndex)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			withAdded := setWith(t, row.files...)
			t.Run("refused where the released list leaves it out", func(t *testing.T) {
				t.Parallel()
				got := ReleaseOrderRefusals(withAdded, row.retired, nil)
				checkRefusals(t, got, len(row.files), []wantRefusal{row.want}, words)
			})
			t.Run("taken where the released list holds it", func(t *testing.T) {
				t.Parallel()
				got := ReleaseOrderRefusals(withAdded, row.retired, []string{row.index})
				checkRefusals(t, got, len(row.files), nil, words)
			})
		})
	}
}

// The release's list of indexes no longer owed reads one name a line: NoLongerOwedIndexesIn leaves
// out blank lines and comments, and NoLongerOwedIndexes reads the embedded file so. Each name of
// that file, whichever it lists, is one index's schema.name, unquoted, with no space around it, of
// a marked build of the embedded set. A list of the test's own is refused at a name of no marked
// build, a name without its schema, a quoted name and a name with space around it, and at no
// comment and no marked build's name.
func TestTheNoLongerOwedListReadsOneNameALine(t *testing.T) {
	t.Parallel()
	text := "# indexes this release no longer reads\n\npublic.graph_tuples_current_in\npublic.ib_t_a\n"
	if got, want := NoLongerOwedIndexesIn(text), []string{"public.graph_tuples_current_in", "public.ib_t_a"}; !slices.Equal(got, want) {
		t.Errorf("NoLongerOwedIndexesIn(%q) = %q, want %q", text, got, want)
	}
	if got, want := NoLongerOwedIndexes(), NoLongerOwedIndexesIn(noLongerOwedIndexesText); !slices.Equal(got, want) {
		t.Errorf("NoLongerOwedIndexes() = %q, want the embedded file's names %q", got, want)
	}
	set, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	marked := map[string]bool{}
	for _, migration := range set {
		if index, ok := indexBuildOf(migration); ok {
			marked[index.qualified()] = true
		}
	}
	// refusals is one line for each line of list that is neither blank nor a comment and either is
	// not one index's name as the list spells it or names no marked build's index of the set.
	refusals := func(list string) []string {
		var refused []string
		n := 0
		for line := range strings.Lines(list) {
			n++
			line = strings.TrimSuffix(line, "\n")
			if name := strings.TrimSpace(line); name == "" || strings.HasPrefix(name, "#") {
				continue
			}
			schema, index, ok := strings.Cut(line, ".")
			switch {
			case !ok || schema == "" || index == "" || strings.Contains(index, ".") || strings.ContainsAny(line, " \t\r\""):
				refused = append(refused, fmt.Sprintf("line %d: %q is not one index's schema.name, unquoted, with no space around it", n, line))
			case !marked[line]:
				refused = append(refused, fmt.Sprintf("line %d: %s names no marked build's index of the set", n, line))
			}
		}
		return refused
	}
	for _, refusal := range refusals(noLongerOwedIndexesText) {
		t.Errorf("no_longer_owed_indexes.txt %s", refusal)
	}
	own := "# a comment\n" + graphEdgeIndex + "\npublic.ib_no_such_index\ngraph_tuples_current_in\npublic.\"graph_tuples_current_in\"\n " + graphEdgeIndex + "\n"
	got := refusals(own)
	for _, want := range []string{"line 3: public.ib_no_such_index names no marked build's index", "line 4: \"graph_tuples_current_in\" is not", "line 5: \"public.\\\"graph_tuples_current_in\\\"\" is not", "line 6: \" " + graphEdgeIndex + "\" is not"} {
		if !slices.ContainsFunc(got, func(refusal string) bool { return strings.HasPrefix(refusal, want) }) {
			t.Errorf("the refusals of a list of the test's own %q lack %q", got, want)
		}
	}
	if len(got) != 4 {
		t.Errorf("a list of the test's own has %d refusals, want 4, none at its comment or at %s:\n%s", len(got), graphEdgeIndex, strings.Join(got, "\n"))
	}
}
