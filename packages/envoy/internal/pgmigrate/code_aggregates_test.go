package pgmigrate

import (
	"context"
	"testing"
)

// aggregateFixtureSQL creates vector where the database lacks it, and adds census_flag(), which
// writes big; aggregate_input, a table of one row; sum(varchar), an aggregate whose transition
// function aggregate_transition calls census_flag(); the functions writing_step, writing_final,
// writing_combine and writing_less, each of which calls census_flag(), and the operator <<< of
// writing_less; final_writes, combine_writes and sort_writes, aggregates of built-in transition
// functions whose final function, combine function and sort operator write; step_writes, whose
// transition function writes; quiet_sum, which writes nothing; recursive_writes, whose
// transition function calls it again and writes, and whose final function writes; and
// ordered_step, ordered_final and extra_final, an ordered-set aggregate's transition function and
// final function of its one direct argument, and a final function of an aggregate's state and its
// one argument, the last two of which write.
const aggregateFixtureSQL = `
create extension if not exists vector;
create function census_flag() returns integer language plpgsql as $$ begin ` + writesBig + `; return 1; end $$;
create function aggregate_transition(state integer, value varchar) returns integer language plpgsql as $$ begin perform census_flag(); return state + 1; end $$;
create aggregate public.sum(varchar) (sfunc = aggregate_transition, stype = integer, initcond = '0');
create table aggregate_input (v varchar primary key) with (autovacuum_enabled = off);
insert into aggregate_input values ('a');
create function writing_step(state integer, value integer) returns integer language plpgsql as $$ begin perform census_flag(); return state; end $$;
create function writing_final(state integer) returns integer language plpgsql as $$ begin perform census_flag(); return state; end $$;
create function writing_combine(a integer, b integer) returns integer language plpgsql as $$ begin perform census_flag(); return a + b; end $$;
create function writing_less(a integer, b integer) returns boolean language plpgsql as $$ begin perform census_flag(); return a < b; end $$;
create operator public.<<< (leftarg = integer, rightarg = integer, function = writing_less);
create aggregate final_writes(integer) (sfunc = int4pl, stype = integer, initcond = '0', finalfunc = writing_final);
create aggregate combine_writes(integer) (sfunc = int4pl, stype = integer, initcond = '0', combinefunc = writing_combine);
create aggregate sort_writes(integer) (sfunc = int4smaller, stype = integer, sortop = <<<);
create aggregate step_writes(integer) (sfunc = writing_step, stype = integer, initcond = '0');
create aggregate quiet_sum(integer) (sfunc = int4pl, stype = integer, initcond = '0');
create function recursive_step(state integer, value integer) returns integer language plpgsql as $$
	begin if value > 0 then perform recursive_writes(value - 1); end if; perform census_flag(); return state; end $$;
create aggregate recursive_writes(integer) (sfunc = recursive_step, stype = integer, initcond = '0', finalfunc = writing_final);
create function ordered_step(state integer, value integer) returns integer language sql as $$ select state $$;
create function ordered_final(state integer, fraction integer) returns integer language plpgsql as $$ begin perform census_flag(); return state; end $$;
create function extra_final(state integer, value integer) returns integer language plpgsql as $$ begin perform census_flag(); return state; end $$;
`

// bigThrough is a table big that a route reaches through code, past route's fragments, then
// census_flag(), which inserts into big.
func bigThrough(route ...string) []reached {
	return []reached{{table: "big", route: append(route, ", which calls census_flag(", ", which inserts into big")}}
}

// A call of an aggregate runs each function pg_aggregate names for it, so the census follows each
// as a call, and its own row, which runs nothing, decides nothing. A user-defined sum(varchar),
// whose transition function writes big, called over the one row of aggregate_input, reaches big
// through its transition function, alone and after a statement the census admits. An aggregate
// whose final function writes, one whose combine function writes and one whose sort operator's
// function writes each reach big through that function, though its transition function is a
// built-in. An aggregate whose transition function calls the aggregate again ends its walk and
// reaches big, without reading the final function under that nested call's route. Each census
// refuses big for its size. An aggregate of built-in functions refuses nothing. Each migration
// runs on a copy of the fixture, in a transaction rolled back.
func TestCensusFollowsEveryFunctionAnAggregateRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, aggregateFixtureSQL)
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "a transition function that writes, over a table's rows", migrations: []string{"select public.sum(v) from aggregate_input;"},
			reaches: bigThrough("(statement 1 calls sum(character varying), whose transition function aggregate_transition("), runs: true},
		{name: "the same call after a statement the census admits", migrations: []string{admittedInsert + "\nselect public.sum(v) from aggregate_input;"},
			reaches: bigThrough("(statement 2 calls sum(character varying), whose transition function aggregate_transition("), runs: true},
		{name: "a final function that writes", migrations: []string{"select final_writes(id) from small;"},
			reaches: bigThrough("(statement 1 calls final_writes(integer), whose final function writing_final("), runs: true},
		{name: "a combine function that writes", migrations: []string{"select combine_writes(id) from small;"},
			reaches: bigThrough("(statement 1 calls combine_writes(integer), whose combine function writing_combine("), runs: true},
		{name: "a sort operator whose function writes", migrations: []string{"select sort_writes(1);"},
			reaches: bigThrough("(statement 1 calls sort_writes(integer), whose sort operator's function writing_less("), runs: true},
		{name: "a transition function that calls its aggregate", migrations: []string{"select recursive_writes(1);"},
			reaches: bigThrough("(statement 1 calls recursive_writes(integer), whose transition function recursive_step("), runs: true,
			notRoutes: []string{", which calls recursive_writes(integer), whose final function"}},
		{name: "control: an aggregate of built-in functions", migrations: []string{"select quiet_sum(id) from small;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
	}, nil)
}

// A pending create aggregate, create or replace aggregate, alter aggregate … rename to or set
// schema and drop aggregate change what a later call of the aggregate runs, in statement order,
// in the same migration and from an earlier pending one. The census binds a pending aggregate's
// callbacks as Postgres does: an ordered-set aggregate's final function takes its state and its
// direct argument, and with finalfunc_extra a final function takes the state and every argument;
// a final function of other arguments binds to none, and its call is refused. A call before the
// aggregate's definition, a call of a dropped aggregate and a call of a renamed aggregate's old
// name resolve to no body and are refused. An aggregate dropped and made again of built-in
// functions refuses nothing, and so does the catalog's aggregate before its replacement. A
// definition that names a word the census does not read, which Postgres only warns of, and one
// that makes an aggregate of a plain function, which Postgres refuses, are refused where the
// aggregate runs. An aggregate that a pending alter extension vector add makes a member of vector
// is refused after a pending alter extension vector update, whose update script can replace it,
// and refuses nothing with no update. Each migration Postgres runs runs on a copy of the fixture,
// in a transaction rolled back; the test's role need not own vector, so a migration that changes
// it does not run.
func TestCensusReadsPendingAggregateDefinitionsInStatementOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, aggregateFixtureSQL)
	const (
		createWrites = "create aggregate pending_writes(integer) (sfunc = writing_step, stype = integer, initcond = '0');"
		callWrites   = "select pending_writes(id) from small;"
		rename       = "alter aggregate step_writes(integer) rename to renamed_writes;"
	)
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "an aggregate the migration creates", migrations: []string{createWrites + "\n" + callWrites},
			reaches: bigThrough("(statement 2 calls pending_writes(integer), whose transition function writing_step("), runs: true},
		{name: "an aggregate an earlier pending migration creates", migrations: []string{createWrites, callWrites},
			reaches: bigThrough("(statement 1 calls pending_writes(integer), whose transition function writing_step("), runs: true},
		{name: "a call before the aggregate's definition", migrations: []string{callWrites + "\n" + createWrites},
			refusal: codeRefusal(1), reason: "a call it cannot resolve to one body"},
		{name: "a create or replace of the catalog's aggregate", migrations: []string{
			"create or replace aggregate quiet_sum(integer) (sfunc = writing_step, stype = integer, initcond = '0');\nselect quiet_sum(id) from small;"},
			reaches: bigThrough("(statement 2 calls quiet_sum(integer), whose transition function writing_step("), runs: true},
		{name: "control: the catalog's aggregate before its replacement", migrations: []string{"select quiet_sum(id) from small;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "a renamed aggregate", migrations: []string{rename + "\nselect renamed_writes(id) from small;"},
			reaches: bigThrough("(statement 2 calls renamed_writes(integer), whose transition function writing_step("), runs: true},
		{name: "an aggregate an earlier pending migration renames", migrations: []string{rename, "select renamed_writes(id) from small;"},
			reaches: bigThrough("(statement 1 calls renamed_writes(integer), whose transition function writing_step("), runs: true},
		{name: "the old name of a renamed aggregate", migrations: []string{rename + "\nselect step_writes(id) from small;"},
			refusal: codeRefusal(2), reason: "a call it cannot resolve to one body"},
		{name: "an aggregate moved to another schema", migrations: []string{
			"create schema moved;\nalter aggregate step_writes(integer) set schema moved;\nselect moved.step_writes(id) from small;"},
			reaches: bigThrough("(statement 3 calls step_writes(integer), whose transition function writing_step("), runs: true},
		{name: "a dropped aggregate", migrations: []string{"drop aggregate step_writes(integer);\nselect step_writes(id) from small;"},
			refusal: codeRefusal(2), reason: "a call it cannot resolve to one body"},
		{name: "an aggregate an earlier pending migration drops", migrations: []string{"drop aggregate step_writes(integer);", "select step_writes(id) from small;"},
			refusal: codeRefusal(1), reason: "a call it cannot resolve to one body"},
		{name: "control: an aggregate dropped and made again of built-in functions", migrations: []string{
			"drop aggregate step_writes(integer);\ncreate aggregate step_writes(integer) (sfunc = int4pl, stype = integer, initcond = '0');\nselect step_writes(id) from small;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "an ordered-set aggregate's final function of its direct argument", migrations: []string{
			"create aggregate ordered_writes(integer order by integer) (sfunc = ordered_step, stype = integer, initcond = '0', finalfunc = ordered_final);\n" +
				"select ordered_writes(1) within group (order by id) from small;"},
			reaches: bigThrough("(statement 2 calls ordered_writes(integer, integer), whose final function ordered_final("), runs: true},
		{name: "a final function of the state and every argument", migrations: []string{
			"create aggregate extra_writes(integer) (sfunc = int4pl, stype = integer, initcond = '0', finalfunc = extra_final, finalfunc_extra);\n" +
				"select extra_writes(id) from small;"},
			reaches: bigThrough("(statement 2 calls extra_writes(integer), whose final function extra_final("), runs: true},
		{name: "a final function of arguments Postgres does not look it up by", migrations: []string{
			"create aggregate unbound_final(integer) (sfunc = int4pl, stype = integer, finalfunc = extra_final);\nselect unbound_final(id) from small;"},
			refusal: codeRefusal(2), reason: "whose final function extra_final: a call it cannot resolve to one body"},
		{name: "a definition word the census does not read", migrations: []string{
			"create aggregate odd_sum(integer) (sfunc = int4pl, stype = integer, frobnicate = 1);\nselect odd_sum(id) from small;"},
			refusal: codeRefusal(2), reason: "its definition names frobnicate, which the census does not read", runs: true},
		{name: "an aggregate that replaces a plain function and is its own final function", migrations: []string{
			"create or replace aggregate writing_final(integer) (sfunc = int4pl, stype = integer, finalfunc = writing_final);\nselect writing_final(id) from small;"},
			refusal: codeRefusal(2), reason: "replaces writing_final(integer), which is no aggregate, as Postgres refuses"},
		{name: "an aggregate of an extension a later pending statement updates", migrations: []string{
			"alter extension vector add aggregate quiet_sum(integer);\nalter extension vector update;\nselect quiet_sum(id) from small;"},
			refusal: codeRefusal(3), reason: "the function belongs to the extension vector, which a pending alter extension update changes"},
		{name: "a replaced aggregate keeps its extension through a pending update", migrations: []string{
			"alter extension vector add aggregate quiet_sum(integer);\n" +
				"create or replace aggregate quiet_sum(integer) (sfunc = int4pl, stype = integer, initcond = '0');\n" +
				"alter extension vector update;\nselect quiet_sum(id) from small;"},
			refusal: codeRefusal(4), reason: "the function belongs to the extension vector, which a pending alter extension update changes"},
		{name: "control: an aggregate of an extension no pending statement updates", migrations: []string{
			"alter extension vector add aggregate quiet_sum(integer);\nselect quiet_sum(id) from small;"},
			notRead: []string{"big"}, refusesNothing: true},
	}, nil)
}

// hstoreAggregateSQL adds to hstoreFixtureSQL aggregate_input, a table of three rows; hstore_step,
// a SQL function that returns its hstore state; and aggregates of an hstore state through it:
// hstore_state, whose initial condition is set; hstore_moving_state, whose initial condition is
// null and whose moving-aggregate state, of hstore through the same function as its forward and
// inverse transition functions, has its initial condition set; and hstore_no_state, which has
// neither.
const hstoreAggregateSQL = hstoreFixtureSQL + `
create table aggregate_input (v integer primary key) with (autovacuum_enabled = off);
insert into aggregate_input values (1), (2), (3);
create function hstore_step(state hstore, v integer) returns hstore language sql as $f$ select $1 $f$;
create aggregate public.hstore_state(integer) (sfunc = hstore_step, stype = hstore, initcond = 'a=>1');
create aggregate public.hstore_moving_state(integer) (sfunc = hstore_step, stype = hstore, msfunc = hstore_step, minvfunc = hstore_step, mstype = hstore, minitcond = 'a=>1');
create aggregate public.hstore_no_state(integer) (sfunc = hstore_step, stype = hstore);
`

// hstoreInitial is the refusal's reason where route, a step to an initial condition of words,
// reads it as hstore, whose input function hstore_in has no entry.
func hstoreInitial(route, words string) string {
	return route + ", which reads its " + words + " as hstore, whose input function hstore_in(cstring): " + unknownNative("hstore_in")
}

// An aggregate whose initial condition is set reads it, as it starts, with the input function of
// its state type, and one whose moving-aggregate initial condition is set reads that with the
// input function of its moving state type. So in a database with hstore, whose input function
// hstore_in no entry describes, a call of an aggregate of an hstore state whose initial condition
// is set, over a table's rows, is refused, naming hstore_in through the initial condition; so is
// a call of one whose ordinary initial condition is null and whose moving-aggregate initial
// condition is set, over a moving window frame, naming hstore_in through the moving-aggregate
// initial condition, its only route to hstore_in. A pending create aggregate reads each initial
// condition as it stores the aggregate, so it is refused the same way, and so is a call of the
// aggregate an earlier pending migration creates. An aggregate of an hstore state with no initial
// condition refuses nothing. Each migration runs on a copy of the fixture, in a transaction
// rolled back.
func TestCensusReadsAnAggregatesInitialConditionWithItsStateTypesInputFunction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, hstoreAggregateSQL)
	const (
		createState  = "create aggregate pending_state(integer) (sfunc = hstore_step, stype = hstore, initcond = 'a=>1');"
		createMoving = "create aggregate pending_moving_state(integer) (sfunc = hstore_step, stype = hstore, msfunc = hstore_step, minvfunc = hstore_step, mstype = hstore, minitcond = 'a=>1');"
	)
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "an initial condition, over a table's rows", migrations: []string{"select public.hstore_state(v) from aggregate_input;"},
			refusal: codeRefusal(1), reason: hstoreInitial("statement 1 calls hstore_state(integer)", "initial condition"), runs: true},
		{name: "a moving-aggregate initial condition alone, over a moving window frame", migrations: []string{
			"select public.hstore_moving_state(v) over (order by v rows between 1 preceding and current row) from aggregate_input;"},
			refusal: codeRefusal(1), reason: hstoreInitial("statement 1 calls hstore_moving_state(integer)", "moving-aggregate initial condition"), runs: true},
		{name: "an initial condition a pending create aggregate stores", migrations: []string{createState},
			refusal: codeRefusal(1), reason: hstoreInitial("statement 1 creates the aggregate pending_state(integer)", "initial condition"), runs: true},
		{name: "a moving-aggregate initial condition a pending create aggregate stores", migrations: []string{createMoving},
			refusal: codeRefusal(1), reason: hstoreInitial("statement 1 creates the aggregate pending_moving_state(integer)", "moving-aggregate initial condition"), runs: true},
		{name: "a call of an aggregate an earlier pending migration creates", migrations: []string{createState, "select pending_state(v) from aggregate_input;"},
			refusal: codeRefusal(1), reason: hstoreInitial("statement 1 calls pending_state(integer)", "initial condition"), runs: true},
		{name: "control: an hstore state with no initial condition", migrations: []string{"select public.hstore_no_state(v) from aggregate_input;"},
			refusesNothing: true, runs: true},
	}, nil)
}

// With vector installed, select sum(1) and select avg(1) take every aggregate of that name as a
// candidate, pgvector's sum and avg of vector and halfvec among them, whose transition, final and
// combine functions are each a built-in or a symbol of vectorSymbols (halfvec's combine function,
// halfvec_combine, is the symbol vector_combine). So each refuses nothing, and so do sum and avg
// of a vector and of a halfvec column. The fixture creates vector where the database lacks it.
// A create extension if not exists of that installed vector leaves the types, functions and
// aggregate callbacks trusted: the same vector expression and aggregates refuse nothing before
// or after it and reach no written table.
// Each migration runs on a copy of the fixture, in a transaction rolled back.
func TestCensusAdmitsSumAndAvgWithVectorInstalled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, check := codeDatabases(t, ctx, vectorFixtureSQL+`
create table hvecs (id int, h halfvec(2) storage plain) with (autovacuum_enabled = off);
`)
	runRoutes(t, ctx, conn, check, []routeRow{
		{name: "control: sum(1)", migrations: []string{"select sum(1);"}, notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "control: avg(1)", migrations: []string{"select avg(1);"}, notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "control: sum and avg of a vector column", migrations: []string{"select sum(v), avg(v) from vecs;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "control: sum and avg of a halfvec column", migrations: []string{"select sum(h), avg(h) from hvecs;"},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
		{name: "control: vector expressions and aggregates alone", migrations: []string{
			"select sum(v), avg(v), l2_distance(sum(v), '[1,2]'::vector) from vecs;"},
			notRead: []string{"big", "vecs"}, refusesNothing: true, runs: true},
		{name: "an installed extension's no-op create keeps its definitions trusted", migrations: []string{
			"create extension if not exists vector;\nselect sum(v), avg(v), l2_distance(sum(v), '[1,2]'::vector) from vecs;"},
			notRead: []string{"big", "vecs"}, refusesNothing: true, runs: true},
	}, nil)
}
