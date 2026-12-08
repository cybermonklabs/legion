package pgmigrate

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// typeInput is a type and a native function that Postgres runs to read a literal of the type: its
// input function, or a function that input function calls (a range type's canonical function).
type typeInput struct {
	typ, function string
}

// inputRow is one census of the type-input tests. Where statement is 0, it is its routeRow, held
// by checkRoutes. Otherwise the census of its last migration refuses that statement once for code
// it cannot read, and, for each of inputs, that one refusal names the type and refuses the
// function as a native whose effect the census does not know.
type inputRow struct {
	routeRow
	statement int
	inputs    []typeInput
}

// unknownNative is the reason of the census's refusal of the native function, whose effect it
// does not know.
func unknownNative(function string) string {
	return function + " is a native function whose effect the census does not know"
}

// namesWhole says whether text holds name with no letter, digit or underscore on either side, so
// that seg_in does not name seg, nor ghstore_in hstore_in.
func namesWhole(text, name string) bool {
	return regexp.MustCompile(`(^|[^A-Za-z0-9_])` + regexp.QuoteMeta(name) + `($|[^A-Za-z0-9_])`).MatchString(text)
}

// namesInput says whether refusal, past the statement's quoted first line, names input's type and
// refuses input's function as a native whose effect the census does not know.
func namesInput(refusal string, input typeInput) bool {
	_, read, ok := strings.Cut(refusal, ") runs: ")
	return ok && namesWhole(read, input.typ) && namesWhole(read, unknownNative(input.function))
}

// checkInputRow holds one census of row's migrations to row's checks (inputRow). Where row.runs,
// it first runs the migrations on check.
func checkInputRow(t *testing.T, ctx context.Context, conn, check *pgx.Conn, row inputRow) {
	t.Helper()
	if row.statement == 0 {
		checkRoutes(t, ctx, conn, check, row.routeRow, nil)
		return
	}
	if row.runs {
		requireRuns(t, ctx, check, row.migrations)
	}
	pending := censusOf(t, ctx, conn, row.migrations)
	refusals := pending[len(pending)-1].Refusals
	start := codeRefusal(row.statement)
	var of []string
	for _, refusal := range refusals {
		if strings.HasPrefix(refusal, start) {
			of = append(of, refusal)
		}
	}
	if len(of) != 1 {
		t.Errorf("the census of %q refused %q; want one refusal starting %q", row.migrations, refusals, start)
		return
	}
	for _, input := range row.inputs {
		if !namesInput(of[0], input) {
			t.Errorf("the census of %q refused %q; want it to name the type %s and to say %q", row.migrations, of[0], input.typ, unknownNative(input.function))
		}
	}
}

// runInputRows runs each row as a subtest (checkInputRow).
func runInputRows(t *testing.T, ctx context.Context, conn, check *pgx.Conn, rows []inputRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			checkInputRow(t, ctx, conn, check, row)
		})
	}
}

// admittedInsert is a statement the census admits in every fixture of this file: an insert of one
// row into small, which holds no page and runs no code.
const admittedInsert = "insert into small (id) values (1);"

// segFixtureSQL adds the trusted extension seg, whose type seg has the input function seg_in, a
// native of the extension that no entry of the census describes, and no cast that targets it;
// segs, a table of a seg column, which holds no page; sd, a domain over seg; and sc, a composite
// type of one seg attribute.
const segFixtureSQL = `
create extension seg;
create table segs (id int, s seg) with (autovacuum_enabled = off);
create domain sd as seg;
create type sc as (s seg);
`

// An explicit coercion of a literal to a type runs the type's input function: x::t, cast(x as t)
// and t 'x'. Through an array type, a domain and a composite type, array_in, domain_in and
// record_in run the input function of the element type, the base type and each attribute type
// too. So the census refuses each such coercion to seg, whose input function seg_in is a native no
// entry describes, once, for its statement, naming the type written and seg_in: an insert's value
// written seg-typed by ::, alone and after a statement the census admits, the same through
// cast(… as seg), seg '1.5', '{"1.5"}'::seg[], '1.5'::sd of the domain sd over seg, and
// '("1.5")'::sc of the composite type sc of a seg attribute. No cast targets seg, so nothing else
// of these statements is code the census cannot read. The statement the census admits, alone, and
// a coercion to a built-in type refuse nothing. Each migration runs on a copy of the fixture, in a
// transaction rolled back.
func TestCensusRefusesAnExplicitCoercionToATypeWhoseInputFunctionItDoesNotKnow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, segFixtureSQL)
	seg := []typeInput{{typ: "seg", function: "seg_in"}}
	const (
		coerced = "insert into segs (id, s) values (1, '1.5'::seg);"
		cast    = "insert into segs (id, s) values (1, cast('1.5' as seg));"
	)
	runInputRows(t, ctx, conn, check, []inputRow{
		{routeRow: routeRow{name: "a :: coercion", migrations: []string{coerced}, runs: true}, statement: 1, inputs: seg},
		{routeRow: routeRow{name: "a :: coercion after a statement the census admits", migrations: []string{admittedInsert + "\n" + coerced}, runs: true},
			statement: 2, inputs: seg},
		{routeRow: routeRow{name: "a cast", migrations: []string{cast}, runs: true}, statement: 1, inputs: seg},
		{routeRow: routeRow{name: "a cast after a statement the census admits", migrations: []string{admittedInsert + "\n" + cast}, runs: true},
			statement: 2, inputs: seg},
		{routeRow: routeRow{name: "the type's name before a literal", migrations: []string{"select seg '1.5';"}, runs: true}, statement: 1, inputs: seg},
		{routeRow: routeRow{name: "an array of the type, whose element type's input array_in runs", migrations: []string{`select '{"1.5"}'::seg[];`}, runs: true},
			statement: 1, inputs: seg},
		{routeRow: routeRow{name: "a domain over the type, whose base type's input domain_in runs", migrations: []string{"select '1.5'::sd;"}, runs: true},
			statement: 1, inputs: []typeInput{{typ: "sd", function: "seg_in"}}},
		{routeRow: routeRow{name: "a composite type of the type, whose attribute type's input record_in runs", migrations: []string{`select '("1.5")'::sc;`}, runs: true},
			statement: 1, inputs: []typeInput{{typ: "sc", function: "seg_in"}}},
		{routeRow: routeRow{name: "control: the statement the census admits", migrations: []string{admittedInsert},
			notRead: []string{"big"}, refusesNothing: true, runs: true}},
		{routeRow: routeRow{name: "control: a coercion to a built-in type", migrations: []string{"select '1.5'::numeric;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true}},
	})
}

// pendingTypeSQL creates the base type mytype, whose input function my_in is a language internal
// alias of int4in that the migration creates, and so a native that no entry describes. A
// native function and a base type need a superuser, which the test's role is not, so no migration
// that holds it runs: the census reads its definitions as pending ones.
const pendingTypeSQL = `create type mytype;
create function my_in(cstring) returns mytype language internal immutable strict as 'int4in';
create function my_out(mytype) returns cstring language internal immutable strict as 'int4out';
create type mytype (input = my_in, output = my_out, internallength = 4, passedbyvalue, alignment = int4);`

// The census reads the input function of a type a pending migration creates as it reads one the
// catalog holds: after an earlier pending migration creates mytype with the input function my_in,
// a native that migration creates, '1'::mytype is refused once, through a route that names mytype
// and my_in, and so is the same coercion after the type's definition in one migration. An untyped
// literal takes mytype among its candidate types too, so select length('1') after that migration
// is refused, naming mytype and my_in. A composite type a pending migration creates, whose input
// function record_in is a built-in, refuses nothing; that migration runs on a copy of the
// fixture, in a transaction rolled back.
func TestCensusReadsTheInputFunctionOfATypeAPendingMigrationCreates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, "")
	mytype := []typeInput{{typ: "mytype", function: "my_in"}}
	runInputRows(t, ctx, conn, check, []inputRow{
		{routeRow: routeRow{name: "a coercion to a type an earlier pending migration creates", migrations: []string{pendingTypeSQL, "select '1'::mytype;"}},
			statement: 1, inputs: mytype},
		{routeRow: routeRow{name: "a coercion to a type the same migration creates", migrations: []string{pendingTypeSQL + "\nselect '1'::mytype;"}},
			statement: 5, inputs: mytype},
		{routeRow: routeRow{name: "an untyped literal after an earlier pending migration creates a type", migrations: []string{pendingTypeSQL, "select length('1');"}},
			statement: 1, inputs: mytype},
		{routeRow: routeRow{name: "control: a composite type an earlier pending migration creates", migrations: []string{"create type pt as (v int);", "select '(1)'::pt;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true}},
	})
}

// pendingRangeSQL creates the range type probe_r over integer, whose canonical function
// probe_r_canon is a language internal alias of int4range_canonical that the migration creates,
// and so a native that no entry describes, with its multirange type probe_r_multirange; and
// probe_rt, a table of a probe_r column. A native function needs a superuser, which the test's role
// is not, so no migration that holds it runs: the census reads its definitions as pending ones.
const pendingRangeSQL = `create type probe_r;
create function probe_r_canon(probe_r) returns probe_r language internal immutable strict as 'int4range_canonical';
create type probe_r as range (subtype = integer, canonical = probe_r_canon);
create table probe_rt (id integer primary key, r probe_r);`

// A range type's input function, range_in, runs the subtype's input function, the range's
// canonical function and the subtype's B-tree comparison function; a multirange type's runs its
// range type's. After an earlier pending migration creates probe_r, whose canonical function
// probe_r_canon is a native no entry describes, the census refuses once, naming the type and
// probe_r_canon: a literal an insert writes to a probe_r column, alone and after a statement the
// census admits, '[1,2)'::probe_r, and '{[1,2)}'::probe_r_multirange of its multirange type. The
// built-in int4range and int4multirange, whose functions are built-ins, refuse nothing, coerced
// or written to a column. Each control runs on a copy of the fixture, in a transaction rolled
// back.
func TestCensusReadsTheFunctionsTheInputOfARangeTypeRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, "create table rt (id int, r int4range storage plain) with (autovacuum_enabled = off);\n")
	probeR := []typeInput{{typ: "probe_r", function: "probe_r_canon"}}
	const inserted = "insert into probe_rt (id, r) values (1, '[1,2)');"
	runInputRows(t, ctx, conn, check, []inputRow{
		{routeRow: routeRow{name: "a literal an insert writes to a column of the range type", migrations: []string{pendingRangeSQL, inserted}},
			statement: 1, inputs: probeR},
		{routeRow: routeRow{name: "the same insert after a statement the census admits", migrations: []string{pendingRangeSQL, admittedInsert + "\n" + inserted}},
			statement: 2, inputs: probeR},
		{routeRow: routeRow{name: "a coercion to the range type", migrations: []string{pendingRangeSQL, "select '[1,2)'::probe_r;"}},
			statement: 1, inputs: probeR},
		{routeRow: routeRow{name: "a coercion to its multirange type", migrations: []string{pendingRangeSQL, "select '{[1,2)}'::probe_r_multirange;"}},
			statement: 1, inputs: []typeInput{{typ: "probe_r_multirange", function: "probe_r_canon"}}},
		{routeRow: routeRow{name: "control: a coercion to a built-in range type", migrations: []string{"select '[1,2)'::int4range;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true}},
		{routeRow: routeRow{name: "control: a coercion to a built-in multirange type", migrations: []string{"select '{[1,2)}'::int4multirange;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true}},
		{routeRow: routeRow{name: "control: a literal an insert writes to a column of a built-in range type", migrations: []string{"insert into rt (id, r) values (1, '[1,2)');"},
			notRead: []string{"big"}, refusesNothing: true, runs: true}},
	})
}

// hstoreFixtureSQL adds the trusted extension hstore, whose type hstore has the input function
// hstore_in, and whose type ghstore, the storage of its GiST index, has ghstore_in: natives of the
// extension that no entry of the census describes. It adds hs, a table of an hstore column stored
// plain, so it has no TOAST table and holds no page; and hk, the same with a primary key, for an
// upsert.
const hstoreFixtureSQL = `
create extension hstore;
create table hs (id int, h hstore storage plain) with (autovacuum_enabled = off);
create table hk (id int primary key, h hstore storage plain) with (autovacuum_enabled = off);
`

// A literal that a write puts in a column takes the column's type, so Postgres runs that type's
// input function on it, though no cast stands in the statement's text. The census refuses each
// such write of a literal to an hstore column once, naming hstore and hstore_in: an insert's value,
// alone and after a statement the census admits, an update's set, and an upsert's do update set.
// The where of the update compares with <, of which hstore has no operator. The same insert and
// update of a literal to a column of a built-in type refuse nothing. Each migration runs on a copy
// of the fixture, in a transaction rolled back.
func TestCensusReadsTheInputFunctionOfTheColumnAWriteWritesALiteralTo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, hstoreFixtureSQL)
	hstore := []typeInput{{typ: "hstore", function: "hstore_in"}}
	const inserted = "insert into hs (id, h) values (1, 'a=>1');"
	runInputRows(t, ctx, conn, check, []inputRow{
		{routeRow: routeRow{name: "an insert's value", migrations: []string{inserted}, runs: true}, statement: 1, inputs: hstore},
		{routeRow: routeRow{name: "an insert's value after a statement the census admits", migrations: []string{admittedInsert + "\n" + inserted}, runs: true},
			statement: 2, inputs: hstore},
		{routeRow: routeRow{name: "an update's set", migrations: []string{"update hs set h = 'a=>1' where id < 2;"}, runs: true},
			statement: 1, inputs: hstore},
		{routeRow: routeRow{name: "an upsert's do update set", migrations: []string{"insert into hk (id, h) values (1, null) on conflict (id) do update set h = 'a=>1';"}, runs: true},
			statement: 1, inputs: hstore},
		{routeRow: routeRow{name: "control: an insert's value to a column of a built-in type", migrations: []string{"insert into small (id, note) values (1, '2');"},
			notRead: []string{"big"}, refusesNothing: true, runs: true}},
		{routeRow: routeRow{name: "control: an update's set of a column of a built-in type", migrations: []string{"update small set note = '2' where id < 2;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true}},
	})
}

// untypedLiterals are statements that hold an untyped literal in a place other than a column a
// write writes, each with the number of the statement that runs it: a comparison in an update's
// where by the built-in operator(pg_catalog.=), alone and after a statement the census admits, and
// by < of a column cast to text, of which no extension in this file has an operator; a function's
// argument; a select list; an expression of a DO block's body; and an expression of the body of a
// function a statement calls.
var untypedLiterals = []struct {
	name, sql string
	statement int
}{
	{"a comparison by the built-in operator(pg_catalog.=)", "update hs set id = 2 where id operator(pg_catalog.=) '1';", 1},
	{"a comparison by the built-in operator(pg_catalog.=) after a statement the census admits",
		admittedInsert + "\nupdate hs set id = 2 where id operator(pg_catalog.=) '1';", 2},
	{"a comparison by < of a column cast to text", "update hs set id = 2 where h::text < 'a=>1';", 1},
	{"a function's argument", "select length('a=>1');", 1},
	{"a select list", "select 'a=>1';", 1},
	{"an expression of a DO block's body", "do $$ begin perform length('a=>1'); end $$;", 1},
	{"an expression of the body of a function a statement calls", "create function f() returns int language plpgsql as $$ begin return length('a=>1'); end $$;\nselect f();", 2},
}

// The census does not resolve the type of an untyped literal outside a column a write writes:
// it takes as candidates the input function of every type the catalog holds or a pending
// migration creates, and refuses the statement once where a candidate's effect is unknown, naming
// each such type and its input function. In a database with hstore, whose types ghstore and
// hstore have input functions no entry describes, each statement of untypedLiterals is refused
// so, naming ghstore and ghstore_in, and hstore and hstore_in; the built-in operator of the first
// two leaves only the candidates to explain it. The comparison h = 'a=>1' is refused once too,
// for hstore's operator = or for the literal's candidates, which this test does not tell apart.
// In a database without hstore, where every type's input function is a built-in or one of
// pgvector's reviewed symbols (vectorSymbols), each of these statements refuses nothing. Each
// migration runs on a copy of its fixture, in a transaction rolled back.
func TestCensusTakesEveryTypeAsACandidateOfAnUntypedLiteralElsewhere(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const equal = "update hs set id = 2 where h = 'a=>1';"
	t.Run("with hstore", func(t *testing.T) {
		conn, check := codeDatabases(t, ctx, hstoreFixtureSQL)
		candidates := []typeInput{{typ: "ghstore", function: "ghstore_in"}, {typ: "hstore", function: "hstore_in"}}
		rows := []inputRow{{routeRow: routeRow{name: "a comparison by =", migrations: []string{equal}, runs: true}, statement: 1}}
		for _, literal := range untypedLiterals {
			rows = append(rows, inputRow{routeRow: routeRow{name: literal.name, migrations: []string{literal.sql}, runs: true},
				statement: literal.statement, inputs: candidates})
		}
		runInputRows(t, ctx, conn, check, rows)
	})
	t.Run("without hstore", func(t *testing.T) {
		conn, check := codeDatabases(t, ctx, "create table hs (id int, h text storage plain) with (autovacuum_enabled = off);\n")
		rows := []routeRow{{name: "control: a comparison by =", migrations: []string{equal}, notRead: []string{"big"}, refusesNothing: true, runs: true}}
		for _, literal := range untypedLiterals {
			rows = append(rows, routeRow{name: "control: " + literal.name, migrations: []string{literal.sql}, notRead: []string{"big"}, refusesNothing: true, runs: true})
		}
		runRoutes(t, ctx, conn, check, rows, nil)
	})
}

// catalogOperatorFixtureSQL adds the two routes LINUX-3113's review ran on the production
// template: an operator = of public for two varchar arguments, whose PL/pgSQL function probe_eq
// writes big, and v, whose varchar key a comparison with a literal compares through it; and a
// cast from integer to the composite type probe_t, whose PL/pgSQL function probe_cast writes big,
// and c, a table of a probe_t column. Neither table holds a page.
const catalogOperatorFixtureSQL = `
create function probe_eq(a varchar, b varchar) returns boolean language plpgsql as $$ begin ` + writesBig + `; return a::text = b::text; end $$;
create operator public.= (leftarg = varchar, rightarg = varchar, function = probe_eq);
create table v (id varchar(16), flag int) with (autovacuum_enabled = off);
create type probe_t as (v int);
create function probe_cast(n integer) returns probe_t language plpgsql as $$ begin ` + writesBig + `; return row(n)::probe_t; end $$;
create cast (integer as probe_t) with function probe_cast(integer);
create table c (id int, c probe_t storage plain) with (autovacuum_enabled = off);
`

// The census reads an operator and a cast the catalog holds outside pg_catalog as code a
// statement runs. update v set flag = 1 where id = 'a', where public's operator = for varchar
// runs probe_eq, which writes big, reads big through code, the route naming the operator and its
// function; insert into c (id, c) values (1, 1::probe_t), where the cast to probe_t runs
// probe_cast, which writes big, reads big through code, the route naming the cast and its
// function. Each, alone and after a statement the census admits, refuses big for its size, which
// no exemption admits. That statement alone refuses nothing. Each migration runs on a copy of the
// fixture, in a transaction rolled back.
func TestCensusReadsAnOperatorAndACastTheCatalogHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, catalogOperatorFixtureSQL)
	const (
		compared = "update v set flag = 1 where id = 'a';"
		cast     = "insert into c (id, c) values (1, 1::probe_t);"
	)
	big := func(statement, step, function string) []reached {
		return []reached{{table: "big", route: []string{"(statement " + statement + " " + step, ", whose " + function + "(", ", which inserts into big"}}}
	}
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "an operator", migrations: []string{compared}, reaches: big("1", "runs the operator =", "function probe_eq"), runs: true},
		{name: "an operator after a statement the census admits", migrations: []string{admittedInsert + "\n" + compared},
			reaches: big("2", "runs the operator =", "function probe_eq"), runs: true},
		{name: "a cast", migrations: []string{cast}, reaches: big("1", "casts to probe_t", "cast function probe_cast"), runs: true},
		{name: "a cast after a statement the census admits", migrations: []string{admittedInsert + "\n" + cast},
			reaches: big("2", "casts to probe_t", "cast function probe_cast"), runs: true},
		{name: "control: the statement the census admits", migrations: []string{admittedInsert}, notRead: []string{"big"}, refusesNothing: true, runs: true},
	}, nil)
}

// vectorFixtureSQL creates vector where the database lacks it, and vecs, an empty table with a
// plain-stored vector column that holds no page.
const vectorFixtureSQL = `
create extension if not exists vector;
create table vecs (id int, v vector(2) storage plain) with (autovacuum_enabled = off);
`

// The census admits a coercion to vector, whose input function vector_in and whose cast
// functions each call a symbol of pgvector's library the census knows writes no table
// (vectorSymbols): an insert into vecs, a table whose vector column is stored plain, so it holds no
// page, of ARRAY[1,2]::vector, which runs array_to_vector, and of '[1,2]'::vector, which runs
// vector_in, refuses nothing. The fixture creates vector where the database lacks it. Each
// migration runs on a copy of the fixture, in a transaction rolled back.
func TestCensusAdmitsACoercionToVector(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, vectorFixtureSQL)
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "control: an array cast to vector", migrations: []string{"insert into vecs (id, v) values (1, ARRAY[1,2]::vector);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "control: a literal coerced to vector", migrations: []string{"insert into vecs (id, v) values (1, '[1,2]'::vector);"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
	}, nil)
}

// The census judges a native function of vector's library by its implementation, its library
// ($libdir/vector) and its symbol, not by its SQL name, its extension or its version. select
// l2_norm(h) from hvecs takes l2_norm(halfvec), whose symbol is halfvec_l2_norm, and
// l2_norm(sparsevec), whose symbol is sparsevec_l2_norm, as candidates: no reviewed symbol is
// named l2_norm, but both symbols are reviewed, so it refuses nothing. hnswhandler(internal), a
// function of the extension whose symbol has no review, is refused, though its library is
// vector's. A pending statement that can change what the catalog's function runs takes the rule
// away, so l2_norm is refused after each: an alter of it, in the same migration and an earlier
// one; a create or replace of it that names the same library and symbol, since the census trusts
// no implementation a pending definition names; an alter extension vector update, in the same
// migration and an earlier one; and an alter extension vector drop of it. The fixture creates
// vector where the database lacks it. The statement that refuses nothing runs on a copy of the
// fixture, in a transaction rolled back; the refusal rows do not run. In particular,
// hnswhandler(null) does not resolve: its argument type is internal, to which Postgres cannot
// cast the unknown null.
func TestCensusJudgesAFunctionOfVectorByItsLibraryAndSymbol(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, `
create extension if not exists vector;
create table hvecs (id int, h halfvec(2) storage plain) with (autovacuum_enabled = off);
`)
	const (
		norm   = "select l2_norm(h) from hvecs;"
		alter  = "alter function l2_norm(halfvec) immutable;"
		update = "alter extension vector update;"
	)
	refused := func(name string, migrations []string, statement int, function string) routeRow {
		return routeRow{name: name, migrations: migrations, refusal: codeRefusal(statement), reason: unknownNative(function)}
	}
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "control: a function whose name is no reviewed symbol and whose symbol is", migrations: []string{norm},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		refused("a function of the extension whose symbol has no review", []string{"select hnswhandler(null);"}, 1, "hnswhandler"),
		refused("a pending alter of the function", []string{alter + "\n" + norm}, 2, "l2_norm"),
		refused("an alter an earlier pending migration makes", []string{alter, norm}, 1, "l2_norm"),
		refused("a pending create or replace of the function of the same symbol", []string{
			"create or replace function l2_norm(halfvec) returns double precision language c immutable strict parallel safe as '$libdir/vector', 'halfvec_l2_norm';\n" + norm},
			2, "l2_norm"),
		{name: "a pending update of the extension", migrations: []string{update + "\n" + norm},
			refusal: codeRefusal(2), reason: "the function belongs to the extension vector, which a pending alter extension update changes"},
		{name: "an update of the extension an earlier pending migration makes", migrations: []string{update, norm},
			refusal: codeRefusal(1), reason: "the function belongs to the extension vector, which a pending alter extension update changes"},
		refused("a pending drop of the function from the extension", []string{"alter extension vector drop function l2_norm(halfvec);\n" + norm}, 2, "l2_norm"),
	}, nil)
}

// vectorAliasSQL creates, outside any extension, vector_size, a volatile function in c of the
// reviewed symbol vector_dims in $libdir/vector, and vector_size_short, the same symbol in the
// library vector, which Postgres finds through dynamic_library_path.
const vectorAliasSQL = `
create function public.vector_size(vector) returns integer language c volatile strict as '$libdir/vector', 'vector_dims';
create function public.vector_size_short(vector) returns integer language c immutable strict as 'vector', 'vector_dims';
`

// vectorMemberTypeSQL creates vecalias, a base type in public that belongs to no extension,
// whose input function vecalias_in, a function in c of the reviewed symbol vector_in in
// $libdir/vector, the fixture makes a member of vector.
const vectorMemberTypeSQL = `
create type public.vecalias;
create function public.vecalias_in(cstring, oid, integer) returns public.vecalias language c immutable strict as '$libdir/vector', 'vector_in';
create function public.vecalias_out(public.vecalias) returns cstring language c immutable strict as '$libdir/vector', 'vector_out';
create type public.vecalias (input = public.vecalias_in, output = public.vecalias_out, internallength = variable, storage = external);
alter extension vector add function public.vecalias_in(cstring, oid, integer);
`

// A function in c of a reviewed symbol of $libdir/vector writes no table whatever its SQL name,
// its volatility, and whether an extension holds it: a call of vector_size, a volatile function
// outside vector of the symbol vector_dims, refuses nothing. The library must be vector's as
// pg_proc.probin names it, exactly: a call of vector_size_short, the same symbol in the library
// vector, is refused. An untyped literal can be read as vecalias, whose input function belongs to
// vector while vecalias does not: with no update it refuses nothing, and after a pending alter
// extension vector update it is refused naming that input function's update. Each migration that
// runs, runs on a copy of the fixture, in a transaction rolled back. A function in c needs a
// superuser, so the test fails under any other login rather than skip, since a skipped run
// reports ok.
func TestCensusJudgesAFunctionInCByItsExactLibraryWhateverItsNameAndExtension(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, vectorFixtureSQL+vectorAliasSQL+vectorMemberTypeSQL)
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "control: a function outside the extension of a reviewed symbol", migrations: []string{"select vector_size(v) from vecs;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "the same symbol in a library of another name", migrations: []string{"select vector_size_short(v) from vecs;"},
			refusal: codeRefusal(1), reason: unknownNative("vector_size_short"), runs: true},
		{name: "control: an untyped literal a member input function of vector can read", migrations: []string{"select length('1');"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "an untyped literal after an update of its candidate input function's extension", migrations: []string{
			"alter extension vector update;\nselect length('1');"},
			refusal: codeRefusal(2), reason: "vecalias, whose input function vecalias_in(cstring, oid, integer): the function belongs to the extension vector, which a pending alter extension update changes"},
	}, nil)
}
