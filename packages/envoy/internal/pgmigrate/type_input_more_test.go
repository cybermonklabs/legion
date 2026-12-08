package pgmigrate

import (
	"context"
	"testing"
)

// pendingTypmodTypeSQL creates the base type mytype, as pendingTypeSQL does, with the type
// modifier input function my_typmod_in, a language internal alias of varchartypmodin that the
// migration creates, and so a native that no entry describes. A native function and a base type
// need a superuser, which the test's role is not, so no migration that holds it runs: the census
// reads its definitions as pending ones.
const pendingTypmodTypeSQL = `create type mytype;
create function my_in(cstring) returns mytype language internal immutable strict as 'int4in';
create function my_out(mytype) returns cstring language internal immutable strict as 'int4out';
create function my_typmod_in(cstring[]) returns integer language internal immutable strict as 'varchartypmodin';
create type mytype (input = my_in, output = my_out, typmod_in = my_typmod_in, internallength = 4, passedbyvalue, alignment = int4);`

// replacedTypmodInSQL replaces varchartypmodin, the type modifier input function of the built-in
// varchar, with a PL/pgSQL body that writes big. Postgres keeps the function's oid, so
// pg_type.typmodin of varchar names the replacement. A replacement in pg_catalog needs a
// superuser, so no migration that holds it runs.
const replacedTypmodInSQL = `create or replace function pg_catalog.varchartypmodin(cstring[]) returns integer language plpgsql as $$ begin ` + writesBig + `; return 14; end $$;`

// A statement that names a type with modifiers makes Postgres run the type's type modifier input
// function (pg_type.typmodin) as it reads the name, before the input function of a literal of it:
// x::t(3), cast(x as t(3)), and a column of t(3) that an alter table adds or a create table
// defines. So, after an earlier pending migration creates mytype, whose type modifier input
// function my_typmod_in is a native no entry describes, the census refuses each such statement
// once, naming mytype and my_typmod_in. A column of mytype with no modifier refuses nothing. The
// catalog's type modifier input function is followed the same way: after an earlier pending
// migration replaces varchartypmodin with a body that writes big, '…'::varchar(10) and a column
// of varchar(10) an alter table adds read big through code, and '…'::varchar reads nothing.
func TestCensusFollowsTheTypeModifierInputFunctionOfATypeNamedWithModifiers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, "")
	typmod := []typeInput{{typ: "mytype", function: "my_typmod_in"}}
	big := func(step string) []reached {
		return []reached{{table: "big", route: []string{"(statement 1 " + step, ", whose type modifier input function varchartypmodin(", ", which inserts into big"}}}
	}
	runInputRows(t, ctx, conn, check, []inputRow{
		{routeRow: routeRow{name: "a :: coercion to a type with modifiers", migrations: []string{pendingTypmodTypeSQL, "select '1'::mytype(3);"}},
			statement: 1, inputs: typmod},
		{routeRow: routeRow{name: "a cast to a type with modifiers", migrations: []string{pendingTypmodTypeSQL, "select cast('1' as mytype(3));"}},
			statement: 1, inputs: typmod},
		{routeRow: routeRow{name: "a column with modifiers an alter table adds", migrations: []string{pendingTypmodTypeSQL, "alter table small add column m mytype(3);"}},
			statement: 1, inputs: typmod},
		{routeRow: routeRow{name: "a column with modifiers a create table defines", migrations: []string{pendingTypmodTypeSQL, admittedInsert + "\ncreate table mt (m mytype(3));"}},
			statement: 2, inputs: typmod},
		{routeRow: routeRow{name: "control: a column with no modifier an alter table adds", migrations: []string{pendingTypmodTypeSQL, "alter table small add column m mytype;"},
			notRead: []string{"big"}, refusesNothing: true}},
		{routeRow: routeRow{name: "a coercion to varchar(10), whose type modifier input function is replaced", migrations: []string{replacedTypmodInSQL, "select 'x'::varchar(10);"},
			reaches: big("casts to character varying")}},
		{routeRow: routeRow{name: "a column of varchar(10) an alter table adds", migrations: []string{replacedTypmodInSQL, "alter table small add column v varchar(10);"},
			reaches: big("names the type character varying")}},
		{routeRow: routeRow{name: "control: a coercion to varchar with no modifier", migrations: []string{replacedTypmodInSQL, "select 'x'::varchar;"},
			notRead: []string{"big"}, refusesNothing: true}},
		{routeRow: routeRow{name: "an unresolved quoted type in a coercion keeps its display name", migrations: []string{`create extension unread_types;`, `select 'x'::"Foo"(3);`},
			refusal: codeRefusal(1), reason: `the census reads no definition of the type "Foo", which`, naming: `casts to "Foo"`}},
		{routeRow: routeRow{name: "an unresolved quoted type in a stored coercion keeps its display name", migrations: []string{`create extension unread_types;`, `create view v as select 'x'::"Foo"(3);`},
			refusal: codeRefusal(1), reason: `the census reads no definition of the type "Foo", which`, naming: `casts to "Foo"`}},
		{routeRow: routeRow{name: "an unresolved quoted column type keeps its display name", migrations: []string{`create extension unread_types;`, `create table mt (m "Foo"(3));`},
			refusal: codeRefusal(1), reason: `the census reads no definition of the type "Foo", which`, naming: `names the type "Foo"`}},
	})
}

// replacedLengthSQL replaces pg_catalog.varchar(character varying, integer, boolean), the length
// coercion cast of varchar, with a PL/pgSQL body that writes big. Postgres keeps the function's
// oid, so the pg_cast row from varchar to itself names the replacement. A replacement in
// pg_catalog needs a superuser, so no migration that holds it runs.
const replacedLengthSQL = `create or replace function pg_catalog."varchar"(character varying, integer, boolean) returns character varying language plpgsql as $$ begin ` + writesBig + `; return $1; end $$;`

// pendingLengthSQL adds to pendingTypmodTypeSQL the length coercion cast of mytype, from mytype
// to itself, whose PL/pgSQL function my_length writes big; mt, a table of a mytype(3) column; and
// mu, a table of a mytype column with no modifier.
const pendingLengthSQL = pendingTypmodTypeSQL + `
create function my_length(m mytype, n integer, explicit boolean) returns mytype language plpgsql as $$ begin ` + writesBig + `; return m; end $$;
create cast (mytype as mytype) with function my_length(mytype, integer, boolean);
create table mt (id int, m mytype(3));
create table mu (id int, m mytype);`

// A value a write puts in a column whose type modifier is set runs the length coercion cast of the
// column's type, the cast from the type to itself, whatever the value is. So after an earlier
// pending migration replaces the function of varchar's length coercion cast with a body that
// writes big, an insert and an update that give vc's varchar(10) column a value read big through
// code, the route naming the column and the cast function; an update that sets only another
// column, and an insert into a table with no column of a modifier, read nothing. A cast a pending
// migration creates is followed the same way: a null an insert gives mt's mytype(3) column runs
// my_length, which writes big, and the same insert into mu's mytype column reads nothing.
func TestCensusFollowsTheLengthCoercionCastOfAColumnAWriteGivesAValue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, "create table vc (id int, v varchar(10) storage plain) with (autovacuum_enabled = off);\n")
	big := func(step, column, function string) []reached {
		return []reached{{table: "big", route: []string{"(statement 1 " + step, ", which coerces the column " + column + " to its type modifier, whose cast function " + function + "(", ", which inserts into big"}}}
	}
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "an insert's value to a column of varchar(10)", migrations: []string{replacedLengthSQL, "insert into vc (id, v) values (1, 'x');"},
			reaches: big("inserts into vc", "v", "varchar")},
		{name: "an update's set of a column of varchar(10)", migrations: []string{replacedLengthSQL, "update vc set v = 'x' where id = 1;"},
			reaches: big("updates vc", "v", "varchar")},
		{name: "control: an update that sets another column", migrations: []string{replacedLengthSQL, "update vc set id = 2 where id = 1;"},
			notRead: []string{"big"}, refusesNothing: true},
		{name: "control: an insert into a table with no column of a modifier", migrations: []string{replacedLengthSQL, "insert into small (id, note) values (1, 2);"},
			notRead: []string{"big"}, refusesNothing: true},
		{name: "an insert's null to a column of a type a pending migration creates", migrations: []string{pendingLengthSQL, "insert into mt (id, m) values (1, null);"},
			reaches: big("inserts into mt", "m", "my_length")},
		{name: "control: the same insert to a column with no modifier", migrations: []string{pendingLengthSQL, "insert into mu (id, m) values (1, null);"},
			notRead: []string{"big"}},
	}, nil)
}

// checkedDomainSQL adds chk_f, which writes big and answers true.
const checkedDomainSQL = "create function chk_f(v int) returns boolean language plpgsql as $$ begin " + writesBig + "; return true; end $$;\n"

// An untyped literal can take a domain type, and domain_in then runs the domain's checks; for a
// null too, since domain_in is not strict. So the census takes the checks of every domain as
// candidates of an untyped literal, as it takes every type's input function, and follows each as
// the explicit coercion to the domain does. In a database whose domain dchk checks chk_f(value),
// which writes big, a function's argument, a comparison's literal and a null an insert writes
// read big through code, the route naming the domain and the check. A domain an earlier pending
// migration creates, and a check an earlier pending migration adds to a domain the catalog
// holds, are followed the same way; a domain with no check, and one an earlier pending migration
// drops, read nothing.
func TestCensusTakesTheChecksOfEveryDomainAsCandidatesOfAnUntypedLiteral(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	big := func(statement, domain string) []reached {
		return []reached{{table: "big", route: []string{"(statement " + statement + " holds an untyped ", ", such as the domain " + domain + ", which checks the constraint " + domain + "_check", ", which calls chk_f(", ", which inserts into big"}}}
	}
	t.Run("a domain the catalog holds", func(t *testing.T) {
		conn, check := codeDatabases(t, ctx, checkedDomainSQL+"create domain dchk as int check (chk_f(value));\n")
		runRoutes(t, ctx, conn, check, []routeRow{
			{name: "a function's argument", migrations: []string{"select length('1');"}, reaches: big("1", "dchk"), runs: true},
			{name: "a comparison's literal after a statement the census admits", migrations: []string{admittedInsert + "\nupdate small set id = 2 where note = '1';"},
				reaches: big("2", "dchk"), runs: true},
			{name: "a null an insert writes", migrations: []string{"insert into small (id, note) values (1, null);"}, reaches: big("1", "dchk"), runs: true},
		}, nil)
	})
	t.Run("a domain a pending migration creates or checks", func(t *testing.T) {
		conn, check := codeDatabases(t, ctx, checkedDomainSQL+"create domain plain_d as int;\n")
		runRoutes(t, ctx, conn, check, []routeRow{
			{name: "a domain an earlier pending migration creates", migrations: []string{"create domain pdom as int check (chk_f(value));", "select length('1');"},
				reaches: big("1", "pdom"), runs: true},
			{name: "a check an earlier pending migration adds to a domain the catalog holds",
				migrations: []string{"alter domain plain_d add constraint plain_d_check check (chk_f(value)) not valid;", "select length('1');"},
				reaches:    big("1", "plain_d"), runs: true},
			{name: "control: a domain with no check", migrations: []string{"select length('1');"}, notRead: []string{"big"}, refusesNothing: true, runs: true},
			{name: "control: a domain an earlier pending migration creates and drops",
				migrations: []string{"create domain pdom as int check (chk_f(value));\ndrop domain pdom;", "select length('1');"},
				notRead:    []string{"big"}, refusesNothing: true, runs: true},
		}, nil)
	})
}

// compositeFixtureSQL adds to segFixtureSQL sc2, a composite type of one integer attribute, and
// sc3, one of an integer and a seg attribute.
const compositeFixtureSQL = segFixtureSQL + `
create type sc2 as (a int);
create type sc3 as (a int, s seg);
`

// A pending alter type changes the attributes of a composite type, which record_in reads a literal
// of: after an attribute of seg, whose input function seg_in is a native no entry describes, is
// added to sc2, or sc2's attribute a takes the type seg, by an earlier pending migration or earlier
// in the same one, a coercion to sc2 is refused once, naming sc2 and seg_in; so is one to a
// composite type a pending migration creates and then gives a seg attribute. A dropped attribute
// is read no more: after sc3's seg attribute is dropped, a coercion to sc3 refuses nothing, where
// one before refuses naming sc3 and seg_in. A coercion to sc2 as the catalog holds it refuses
// nothing. Each migration runs on a copy of the fixture, in a transaction rolled back.
func TestCensusReadsTheAttributesAPendingAlterTypeGivesACompositeType(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, compositeFixtureSQL)
	runInputRows(t, ctx, conn, check, []inputRow{
		{routeRow: routeRow{name: "an attribute an earlier pending migration adds", migrations: []string{"alter type sc2 add attribute s seg;", "select '(1,1.5)'::sc2;"}, runs: true},
			statement: 1, inputs: []typeInput{{typ: "sc2", function: "seg_in"}}},
		{routeRow: routeRow{name: "an attribute the same migration adds", migrations: []string{"alter type sc2 add attribute s seg;\nselect '(1,1.5)'::sc2;"}, runs: true},
			statement: 2, inputs: []typeInput{{typ: "sc2", function: "seg_in"}}},
		{routeRow: routeRow{name: "an attribute an earlier pending migration gives another type", migrations: []string{"alter type sc2 alter attribute a type seg;", "select '(1.5)'::sc2;"}, runs: true},
			statement: 1, inputs: []typeInput{{typ: "sc2", function: "seg_in"}}},
		{routeRow: routeRow{name: "an attribute added to a composite type a pending migration creates",
			migrations: []string{"create type pc as (a int);\nalter type pc add attribute s seg;", "select '(1,1.5)'::pc;"}, runs: true},
			statement: 1, inputs: []typeInput{{typ: "pc", function: "seg_in"}}},
		{routeRow: routeRow{name: "an attribute the catalog holds", migrations: []string{"select '(1,1.5)'::sc3;"}, runs: true},
			statement: 1, inputs: []typeInput{{typ: "sc3", function: "seg_in"}}},
		{routeRow: routeRow{name: "control: an attribute an earlier pending migration drops", migrations: []string{"alter type sc3 drop attribute s;", "select '(1)'::sc3;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true}},
		{routeRow: routeRow{name: "control: the composite type as the catalog holds it", migrations: []string{"select '(1)'::sc2;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true}},
	})
}

// A pending alter extension … update runs the extension's update script, which can change the
// input function of each type of the extension. So, from that statement on, the census reads the
// types of the extension as a pending create extension of it makes them: after alter extension
// vector update, by an earlier pending migration or earlier in the same one, a coercion to
// vector, a literal an insert writes to a vector column and an untyped literal are each refused
// once, naming the extension; the same statements with no update of vector refuse nothing. A
// pending drop extension keeps the types of the extension among an untyped literal's candidates,
// which reads more, never less: after drop extension hstore, an untyped literal is still refused
// naming ghstore and hstore. A create extension after a pending drop of the same extension runs
// the install script again and is refused, while create extension if not exists of the installed
// hstore refuses nothing. The vector fixture creates vector where the database lacks it. An
// update needs the extension's owner or a superuser, which the test's role need not be, so the
// migrations that update vector do not run.
func TestCensusRefusesTheTypesOfAnExtensionAPendingAlterExtensionUpdates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const update = "alter extension vector update;"
	updated := func(name string, migrations []string, statement int) routeRow {
		return routeRow{name: name, migrations: migrations, refusal: codeRefusal(statement),
			reason: "which a pending alter extension update changes", naming: "vector"}
	}
	t.Run("vector", func(t *testing.T) {
		conn, check := codeDatabases(t, ctx, vectorFixtureSQL)
		runRoutes(t, ctx, conn, check, []routeRow{
			updated("a coercion to a type of the extension", []string{update, "select '[1,2]'::vector;"}, 1),
			updated("a coercion to a type of the extension after its update in the same migration", []string{update + "\nselect '[1,2]'::vector;"}, 2),
			updated("a literal an insert writes to a column of a type of the extension", []string{update, "insert into vecs (id, v) values (1, '[1,2]');"}, 1),
			updated("an untyped literal", []string{update, "select length('1');"}, 1),
			{name: "control: a coercion to a type of the extension", migrations: []string{"select '[1,2]'::vector;"}, notRead: []string{"big"}, refusesNothing: true, runs: true},
			{name: "control: a literal an insert writes to a column of a type of the extension", migrations: []string{"insert into vecs (id, v) values (1, '[1,2]');"},
				notRead: []string{"big"}, refusesNothing: true, runs: true},
			{name: "control: an untyped literal", migrations: []string{"select length('1');"}, notRead: []string{"big"}, refusesNothing: true, runs: true},
		}, nil)
	})
	t.Run("hstore", func(t *testing.T) {
		conn, check := codeDatabases(t, ctx, hstoreFixtureSQL)
		runInputRows(t, ctx, conn, check, []inputRow{
			{routeRow: routeRow{name: "an untyped literal after a pending drop extension", migrations: []string{"drop extension hstore cascade;", "select length('1');"}, runs: true},
				statement: 1, inputs: []typeInput{{typ: "ghstore", function: "ghstore_in"}, {typ: "hstore", function: "hstore_in"}}},
			{routeRow: routeRow{name: "a create extension after a pending drop of it", migrations: []string{"drop extension hstore cascade;\ncreate extension hstore;"},
				refusal: codeRefusal(2), reason: "creates the extension hstore: the census cannot read the extension's install script", runs: true}},
			{routeRow: routeRow{name: "control: create extension if not exists of the installed extension", migrations: []string{"create extension if not exists hstore;"},
				refusesNothing: true, runs: true}},
		})
	})
}
