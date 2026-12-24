package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The rows of the later-migrations rule where a later migration's harmless overload leaves standing
// an earlier overload of the same name whose body runs an insert … on conflict on a marked unique
// build's key, and a call runs that earlier body. A plain unique build holds the key, so the real
// run succeeds and only the rule's read of the body names the call.

// ibPlainKey is the tables and a plain unique index of ib_t (a, b), which holds the marked build's
// key.
const ibPlainKey = ibTables + ";\ncreate unique index ib_t_ab_plain on ib_t (a, b);\n"

// harmless is definition, a create function's head through its parameters, with a body that does
// nothing.
func harmless(definition string) string {
	return definition + " returns void language plpgsql as $$ begin return; end $$"
}

// PostgreSQL keeps the overload of a domain named "int4[]" apart from the overload of integer[], so a
// later migration's harmless overload of that domain leaves standing the base's integer[] overload
// whose body runs an insert … on conflict on a marked unique build's key, and a call of it with an
// integer array runs that body. The controls are a domain of another name, and a redefinition of
// the integer[] overload spelled int[], which replaces its body.
func TestAddedMigrationsCallOfAnOverloadAQuotedTypeNameLeavesStandingReliesOnTheMarkedKey(t *testing.T) {
	t.Parallel()
	base := func(domain string) []string {
		return []string{ibPlainKey + "create domain " + domain + " as integer;\n" +
			"create function ib_f(integer[]) returns void language plpgsql as $$ " + ibUpsertBody + " $$"}
	}
	const call = "select ib_f(array[1])"
	runLaterRows(t, []laterRow{
		{name: `a harmless overload of the domain "int4[]"`,
			laterCase: laterCase{base: base(`"int4[]"`), files: []string{ibBuild, harmless(`create function ib_f("int4[]")`), call}},
			want:      []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "control: a harmless overload of a domain of another name",
			laterCase: laterCase{base: base("ib_d"), files: []string{ibBuild, harmless("create function ib_f(ib_d)"), call}},
			want:      []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "control: a harmless redefinition of the integer[] overload spelled int[]",
			laterCase: laterCase{base: base(`"int4[]"`), files: []string{ibBuild, harmless("create or replace function ib_f(int[])"), call}}},
	})
}

// A table of public may bear a pg_catalog type's name, and its row type then bears it too, while an
// unqualified name reaches pg_catalog's type of that name first: PostgreSQL keeps the overload of
// public.int4, of a table named int4, apart from the overload of integer, so a later migration's
// harmless overload of public.int4 leaves standing the base's integer overload, and a call of it
// with an integer runs that body. The controls are the row type of a table of another name, and a
// redefinition of the integer overload spelled int4, which reaches pg_catalog's int4 and so
// replaces its body.
func TestAddedMigrationsCallOfTheIntegerOverloadBesideAPublicInt4ReliesOnTheMarkedKey(t *testing.T) {
	t.Parallel()
	base := func(table string) []string {
		return []string{ibPlainKey + "create table " + table + " (a integer);\n" +
			"create function ib_f(integer) returns void language plpgsql as $$ " + ibUpsertBody + " $$"}
	}
	const call = "select ib_f(1)"
	runLaterRows(t, []laterRow{
		{name: "a harmless overload of public.int4, the row type of a table named int4",
			laterCase: laterCase{base: base("int4"), files: []string{ibBuild, harmless("create function ib_f(public.int4)"), call}},
			want:      []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "control: a harmless overload of the row type of a table of another name",
			laterCase: laterCase{base: base("ib_rowt"), files: []string{ibBuild, harmless("create function ib_f(public.ib_rowt)"), call}},
			want:      []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "control: a harmless redefinition of the integer overload spelled int4",
			laterCase: laterCase{base: base("int4"), files: []string{ibBuild, harmless("create or replace function ib_f(int4)"), call}}},
	})
}

// A parameter that copies a column's type (%type) names the type the column has when its
// definition runs: the base's ib_f(ib_k.n%type), defined while n is integer, is PostgreSQL's
// ib_f(integer); once n is text, a later migration's harmless ib_f(ib_k.n%type) is a second
// overload, ib_f(text), which leaves the first standing, and a call of it with an integer runs the
// first's body. The control's harmless definition copies the type of another column, so it shares
// no parameter with the base's.
func TestAddedMigrationsCallOfAnOverloadATypeCopyDefinedBeforeItsColumnChangedReliesOnTheMarkedKey(t *testing.T) {
	t.Parallel()
	base := []string{ibPlainKey + "create table ib_k (n integer, m text);\n" +
		"create function ib_f(ib_k.n%type) returns void language plpgsql as $$ " + ibUpsertBody + " $$;\n" +
		"alter table ib_k alter column n type text"}
	const call = "select ib_f(1)"
	runLaterRows(t, []laterRow{
		{name: "a harmless definition of ib_f(ib_k.n%type) once n is text",
			laterCase: laterCase{base: base, files: []string{ibBuild, harmless("create function ib_f(ib_k.n%type)"), call}},
			want:      []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		{name: "control: a harmless definition that copies the type of another column",
			laterCase: laterCase{base: base, files: []string{ibBuild, harmless("create function ib_f(ib_k.m%type)"), call}},
			want:      []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
	})
}

// PostgreSQL binds a parameter to the type its name denotes when the definition runs, so once a
// later migration renames the base's composite type, table, domain or the array type of one, and
// makes a new one under the old name, its harmless definition under that name is a second overload,
// which leaves the base's ib_f standing under the new name, and a call of it with a value of the
// renamed type runs the base's body, whose insert … on conflict relies on a marked unique build's
// key. Each control renames and makes again a type of another name: the later definition then
// replaces the base's body, and a call of it runs the harmless body. The rows the tester's probe
// gave follow: the definition of another type's overload after the rename leaves the base's
// standing too, and a redefinition with no rename replaces it.
func TestAddedMigrationsCallOfTheOverloadOfARenamedTypeReliesOnTheMarkedKey(t *testing.T) {
	t.Parallel()
	var rows []laterRow
	for _, kind := range []struct{ name, create, rename, parameter string }{
		{"a composite type", "create type %s as (a integer)", "alter type %[1]s rename to %[1]s_old", "%s"},
		{"a table's row type", "create table %s (a integer)", "alter table %[1]s rename to %[1]s_old", "%s"},
		{"a domain", "create domain %s as integer", "alter domain %[1]s rename to %[1]s_old", "%s"},
		{"the array type of a composite type", "create type %s as (a integer)", "alter type %[1]s rename to %[1]s_old", "%s[]"},
	} {
		parameter := func(name string) string { return fmt.Sprintf(kind.parameter, name) }
		base := []string{ibPlainKey + fmt.Sprintf(kind.create, "ib_d") + ";\n" + fmt.Sprintf(kind.create, "ib_e") + ";\n" +
			"create function ib_f(x " + parameter("ib_d") + ") returns void language plpgsql as $$ " + ibUpsertBody + " $$"}
		later := func(renamed string) string {
			return fmt.Sprintf(kind.rename, renamed) + ";\n" + fmt.Sprintf(kind.create, renamed) + ";\n" + harmless("create or replace function ib_f(x "+parameter("ib_d")+")")
		}
		rows = append(rows,
			laterRow{name: kind.name + " renamed and made again, then a harmless overload of the new one",
				laterCase: laterCase{base: base, files: []string{ibBuild, later("ib_d"), "select ib_f(null::" + parameter("ib_d_old") + ")"}},
				want:      []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
			laterRow{name: "control: " + kind.name + " of another name renamed and made again, then a harmless redefinition",
				laterCase: laterCase{base: base, files: []string{ibBuild, later("ib_e"), "select ib_f(null::" + parameter("ib_d") + ")"}}})
	}
	const upsert = "returns void language plpgsql as $$ " + ibUpsertBody + " $$"
	rows = append(rows,
		laterRow{name: "the tester's renamed composite type",
			laterCase: laterCase{base: []string{ibPlainKey + "create type ib_d as (a integer); create function ib_collision(x ib_d) " + upsert}, files: []string{ibBuild,
				"alter type ib_d rename to ib_old_d; create type ib_d as (a integer); " + harmless("create function ib_collision(x ib_d)"), "select ib_collision(null::ib_old_d)"}},
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		laterRow{name: "the tester's renamed table row type",
			laterCase: laterCase{base: []string{ibPlainKey + "create table ib_rt (a integer); create function ib_collision(x ib_rt) " + upsert}, files: []string{ibBuild,
				"alter table ib_rt rename to ib_old_rt; create table ib_rt (a integer); " + harmless("create function ib_collision(x ib_rt)"), "select ib_collision(null::ib_old_rt)"}},
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		laterRow{name: "control: the tester's rename, then a harmless overload of another name",
			laterCase: laterCase{base: []string{ibPlainKey + "create type ib_d as (a integer); create function ib_collision(x ib_d) " + upsert}, files: []string{ibBuild,
				"alter type ib_d rename to ib_old_d; create type ib_d2 as (a integer); " + harmless("create function ib_collision(x ib_d2)"), "select ib_collision(null::ib_old_d)"}},
			want: []wantRefusal{atLine(3, 1, ibIndex)}, words: saysArbiter},
		laterRow{name: "control: the tester's redefinition with no rename",
			laterCase: laterCase{base: []string{ibPlainKey + "create type ib_d as (a integer); create function ib_collision(x ib_d) " + upsert}, files: []string{ibBuild,
				harmless("create or replace function ib_collision(x ib_d)"), "select ib_collision(null::ib_d)"}}})
	runLaterRows(t, rows)
}

// The rule's lookup of a call gives pgmigrate.DefinedBelow the definitions of the called name and
// each move of a type name they write, or of a name a placeholder stands for, so it keeps the
// earlier definition beside a later one of the same Args, as DefinedBelow over the whole set does;
// a move of another type's name leaves the later definition replacing the earlier. The guard
// refuses a template's create at any size, so only this lookup, with no database, reads the last.
func TestTheRulesLookupOfACallGivesEachMoveOfATypeItsDefinitionsWrite(t *testing.T) {
	t.Parallel()
	define := func(body string) string {
		return "create or replace function ib_f(x ib_d) returns int language sql as $$ select " + body + " $$"
	}
	for _, row := range []struct {
		name, move string
		bodies     []string
	}{
		{"a rename of the type, then its name made again", "alter type ib_d rename to ib_d_old;\ncreate type ib_d as (a integer)", []string{"select 10", "select 20"}},
		{"a table an execute template names with a placeholder made", "do $$ begin execute format('create table %I (a integer)', 'ib_x'); end $$", []string{"select 10", "select 20"}},
		{"control: a rename of another type, then its name made again", "alter type ib_e rename to ib_e_old;\ncreate type ib_e as (a integer)", []string{"select 20"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			set := []pgmigrate.Migration{
				{Version: 1, Name: "0001_types.up.sql", SQL: "create type ib_d as (a integer);\ncreate type ib_e as (a integer);\n" + define("10")},
				{Version: 2, Name: "0002_move.up.sql", SQL: row.move},
				{Version: 3, Name: "0003_again.up.sql", SQL: define("20")},
				{Version: 4, Name: "0004_call.up.sql", SQL: "select ib_f(null::ib_d)"},
			}
			var bodies []string
			for _, f := range newCallLookup(set).define(pgmigrate.RelationName{Name: "ib_f"}, 4) {
				bodies = append(bodies, strings.TrimSpace(f.Body))
			}
			if !slices.Equal(bodies, row.bodies) {
				t.Errorf("the lookup of ib_f below version 4 gives the bodies %q, want %q", bodies, row.bodies)
			}
		})
	}
}
