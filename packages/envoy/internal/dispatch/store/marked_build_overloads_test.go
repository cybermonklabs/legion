package store

import "testing"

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
