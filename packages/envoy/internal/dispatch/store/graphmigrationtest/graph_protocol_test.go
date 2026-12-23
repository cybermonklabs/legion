package graphmigrationtest

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// sha256Hex is a receipt's checksum computed here, not by the runner's pgmigrate.Checksum, so a
// receipt test does not read the code under test back to itself.
func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

//go:embed testdata/graph_protocol_marker.sql
var graphProtocolMarker string

// A view that reads graph_tuples, then an insert through it in a DO branch that never runs: the
// insert names no graph table, so only the view's refusal stands between the write and a file the
// reader counts as writing no graph table.
//
//go:embed testdata/graph_view_route.sql
var graphViewRoute string

// Two inheritance children of graph_tuples, one by CREATE TABLE … INHERITS and one by ALTER TABLE
// … INHERIT, then an insert into each in a DO branch that never runs.
//
//go:embed testdata/graph_inheritance_route.sql
var graphInheritanceRoute string

const graphHiddenWriterWrapperChain = `create function w() returns void language sql as $$ select v() $$;
create function v() returns void language sql as $$ select h() $$;
create function h() returns void language sql as $$ delete from graph_tuples where false $$;
select w();`

func TestTheGraphReaderReadsAProtocolCallWithItsBounds(t *testing.T) {
	t.Parallel()
	const file = "20261211120000_graph_fixture.up.sql"
	const good = `select graph_tx_open('{"kind":"migration","service":"migration:20261211120000_graph_fixture.up.sql"}'::jsonb, '{d}'::text[], '{exclusive}'::text[], '{artifact,block}'::text[], '{d,d#b}'::text[]);
	select graph_tx_lock_nodes('{block}'::text[], '{d#c}'::text[]);
	select graph_tx_append_tuples('{block}'::text[], '{d#b}'::text[], '{text}'::text[], '{value}'::text[], '{hello}'::text[], '{true}'::boolean[]);
	select graph_tx_seal(); set constraints graph_transactions_close immediate;`
	arrayCast := strings.NewReplacer("'{d,d#b}'::text[]", "ARRAY['d','d#b']::text[]", "'{true}'::boolean[]", "ARRAY[true]::boolean[]").Replace(good)
	documentFree := strings.NewReplacer("'{d}'::text[], '{exclusive}'::text[], '{artifact,block}'::text[], '{d,d#b}'::text[]", "ARRAY[]::text[], ARRAY[]::text[], '{person}'::text[], '{alice}'::text[]",
		"select graph_tx_lock_nodes('{block}'::text[], '{d#c}'::text[]);\n", "",
		"'{block}'::text[], '{d#b}'::text[], '{text}'", "'{person}'::text[], '{alice}'::text[], '{text}'").Replace(good)
	for _, tc := range []struct {
		name, sql string
		refused   bool
		gates     bool
	}{
		{"literal", graphProtocolMarker + good, false, true},
		{"array cast literal", graphProtocolMarker + arrayCast, false, true},
		{"empty array cast takes no gate", graphProtocolMarker + documentFree, false, false},
		{"nonliteral", graphProtocolMarker + strings.Replace(good, "'{d,d#b}'::text[]", "array(select id::text from graph_transactions)", 1), true, true},
		{"array cast of a subquery", graphProtocolMarker + strings.Replace(arrayCast, "ARRAY['d','d#b']::text[]", "ARRAY['d',(select 'd#b')]::text[]", 1), true, true},
		{"array cast with a null element", graphProtocolMarker + strings.Replace(arrayCast, "ARRAY['d','d#b']::text[]", "ARRAY['d',null]::text[]", 1), true, true},
		{"unequal lengths", graphProtocolMarker + strings.Replace(good, "'{d,d#b}'::text[]", "'{d}'::text[]", 1), true, true},
		{"wrong marker file", strings.Replace(graphProtocolMarker, file, "another.up.sql", 1) + good, true, true},
		{"search path set_config", "select set_config('search_path', 'public', true);" + good, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := pgmigrate.Migration{Version: 20261211120000, Name: file, SQL: tc.sql}
			refusals := GraphMigrationRefusals(m, 20261210183000, false, nil)
			if (len(refusals) != 0) != tc.refused {
				t.Fatalf("refusals=%v, want refused=%v", refusals, tc.refused)
			}
			if tc.refused {
				return
			}
			statements, ok := graphStatements(tc.sql)
			if !ok {
				t.Fatal("admitted migration did not parse")
			}
			gates := false
			for _, statement := range statements {
				call, direct := protocolCallOf(statement)
				if !direct {
					continue
				}
				args, why := call.read()
				if why != "" {
					t.Fatal(why)
				}
				_, namesGates := call.rows(args)["graph_document_gates"]
				gates = gates || namesGates
			}
			if gates != tc.gates {
				t.Errorf("graph_document_gates named=%v, want %v", gates, tc.gates)
			}
		})
	}
}

func TestTheGraphReaderRequiresAnExclusiveDocumentOnlyForNewHeads(t *testing.T) {
	t.Parallel()
	const file = "20261211120000_graph_fixture.up.sql"
	const open = `select graph_tx_open('{"kind":"migration","service":"migration:20261211120000_graph_fixture.up.sql"}'::jsonb,
		'{d}'::text[], '{shared}'::text[], '{block}'::text[], '{d#b}'::text[]);`
	for _, row := range []struct{ name, id, refusal string }{
		{"already held", "d#b", ""},
		{"new in the same shared document", "d#other", "lazy node block/d#other is not in a held exclusive document"},
	} {
		t.Run(row.name, func(t *testing.T) {
			m := pgmigrate.Migration{Version: 20261211120000, Name: file, SQL: graphProtocolMarker + open +
				`select graph_tx_lock_nodes('{block}'::text[], ARRAY['` + row.id + `']::text[]);
				select graph_tx_seal(); set constraints graph_transactions_close immediate;`}
			var want []string
			if row.refusal != "" {
				want = []string{row.refusal}
			}
			if got := GraphMigrationRefusals(m, 20261210183000, false, nil); !slices.Equal(got, want) {
				t.Fatalf("refusals=%q, want %q", got, want)
			}
		})
	}
}

func TestProtocolBoundsArePerArgumentAndPerTable(t *testing.T) {
	t.Parallel()
	statements, ok := graphStatements(`select graph_tx_open('{"kind":"migration","service":"migration:f.up.sql"}', '{b,a,b}'::text[], '{shared,exclusive,exclusive}'::text[], '{person,person}'::text[], '{x,y}'::text[]);
	select graph_tx_lock_nodes('{block}'::text[], '{a#b}'::text[]);
	select graph_tx_append_tuples('{person,person}'::text[], '{x,y}'::text[], '{x,y}'::text[], '{value,value}'::text[], '{1,2}'::text[], '{true,false}'::boolean[]);
	select graph_tx_seal(); set constraints graph_transactions_close immediate;`)
	if !ok {
		t.Fatal("protocol fixture did not parse")
	}
	call, ok := protocolCallOf(statements[0])
	if !ok {
		t.Fatal("did not read open")
	}
	args, why := call.read()
	if why != "" {
		t.Fatal(why)
	}
	bounds := call.rows(args)
	if bounds["graph_transactions"] != 1 || bounds["graph_document_gates"] != 3 || bounds["graph_node_heads"] != 2 {
		t.Fatalf("open bounds=%v", bounds)
	}
}

func TestTheGraphReaderRefusesEveryOperationAboveItsBound(t *testing.T) {
	t.Parallel()
	const file = "20261211120000_graph_fixture.up.sql"
	array := func(value, typ string, n int) string {
		return "'{" + strings.TrimSuffix(strings.Repeat(value+",", n), ",") + "}'::" + typ + "[]"
	}
	open := func(documents, nodes int) string {
		return `select graph_tx_open('{"kind":"migration","service":"migration:` + file + `"}', ` +
			array("d", "text", documents) + ", " + array("exclusive", "text", documents) + ", " +
			array("block", "text", nodes) + ", " + array("d#b", "text", nodes) + ");"
	}
	appendTuples := func(n int) string {
		return "select graph_tx_append_tuples(" + array("block", "text", n) + ", " + array("d#b", "text", n) +
			", " + array("text", "text", n) + ", " + array("value", "text", n) + ", " + array("v", "text", n) +
			", " + array("true", "boolean", n) + ");"
	}
	const close = "select graph_tx_seal(); set constraints graph_transactions_close immediate;"
	for _, tc := range []struct {
		name, body, refusal string
	}{
		{"within bounds", open(1, 1) + appendTuples(2), ""},
		{"open documents", open(1001, 1), "graph_document_gates"},
		{"open nodes", open(1, 1001), "graph_node_heads"},
		{"lazy nodes", open(1, 1) + "select graph_tx_lock_nodes(" + array("block", "text", 1001) + ", " + array("d#b", "text", 1001) + ");", "graph_node_heads"},
		{"one append", open(1, 1) + appendTuples(1001), "graph_tuples"},
		{"two individually bounded appends", open(1, 1) + appendTuples(600) + appendTuples(600), "migration appends 1200 tuples"},
		{"duplicate declarations keep one close head", open(1, 600) + appendTuples(401), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := pgmigrate.Migration{Version: 20261211120000, Name: file, SQL: graphProtocolMarker + tc.body + close}
			refusals := GraphMigrationRefusals(m, 20261210183000, false, nil)
			if tc.refusal == "" {
				if len(refusals) != 0 {
					t.Fatalf("within-bound migration refused: %v", refusals)
				}
			} else if !strings.Contains(strings.Join(refusals, "; "), tc.refusal) {
				t.Fatalf("refusals=%v, want one saying %q", refusals, tc.refusal)
			}
		})
	}
}

func TestTheGraphReaderRefusesARawZeroRowWriter(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		`update graph_tuples set asserted = false where false`,
		`with hidden as (update graph_tuples set asserted = false where false returning seq) select true`,
		`delete from graph_nodes where false`,
	} {
		m := pgmigrate.Migration{Version: 20261211120000, Name: "20261211120000_zero_row_control.up.sql", SQL: sql}
		if refusals := GraphMigrationRefusals(m, 20261210183000, false, nil); len(refusals) == 0 {
			t.Fatalf("raw zero-row writer was admitted: %s", sql)
		}
	}
}

// A later file that creates a view reading a graph table is refused for the view, the one
// statement of the fixture the reader can see a graph table in: the insert through it in the DO
// branch names only the view. Without the view refusal the fixture is admitted.
func TestTheGraphReaderRefusesAViewOverAGraphTable(t *testing.T) {
	t.Parallel()
	m := pgmigrate.Migration{Version: 20261211120000, Name: "20261211120000_graph_view_route.up.sql", SQL: graphViewRoute}
	want := []string{"statement 1: a view that reads graph/protocol table graph_tuples routes a write past the reader"}
	if refusals := GraphMigrationRefusals(m, 20261210183000, false, nil); !slices.Equal(refusals, want) {
		t.Fatalf("refusals=%q; want %q", refusals, want)
	}
}

// A later file may create a view that reads a graph table where a clause of its query keeps
// PostgreSQL from writing through it: graph_edges, the UNION earlier migrations restate, a join, more
// than one table or a subquery in FROM, GROUP BY, HAVING, DISTINCT, LIMIT, OFFSET, WITH, and a window
// function at the view query's level, even inside an expression.
// Each is admitted with no refusal, so a refusal widened back to every view that reads a graph table
// fails here.
func TestTheGraphReaderAdmitsAViewPostgreSQLCannotWriteThrough(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, sql string }{
		{"a UNION shaped like graph_edges", `create view graph_route_union (from_kind, from_id, kind, to_kind, to_id, created_at) as
			select from_kind, from_id, kind, to_kind, to_id, created_at from refs
			union all
			select edge.from_kind, edge.from_id, edge.kind, edge.to_kind, edge.to_id, edge.at
			from (
				select distinct on (tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id) tuple.*
				from graph_tuples tuple
				order by tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id, tuple.seq desc
			) edge
			join graph_nodes node on node.kind = edge.from_kind and node.id = edge.from_id
			where edge.asserted and node.state <> 'gone'
			union all
			select from_kind, from_id, kind, to_kind, to_id, at from graph_tuples where to_kind = 'value'`},
		{"a join", `create view graph_route_join as select t.* from graph_tuples t join graph_nodes n on n.kind = t.from_kind and n.id = t.from_id`},
		{"two tables in FROM", `create view graph_route_pair as select t.* from graph_tuples t, graph_nodes n where n.id = t.from_id`},
		{"a subquery in FROM", `create view graph_route_subquery as select * from (select * from graph_tuples) t`},
		{"GROUP BY", `create view graph_route_grouped as select kind, count(*) from graph_tuples group by kind`},
		{"HAVING", `create view graph_route_having as select count(*) from graph_tuples having count(*) > 0`},
		{"DISTINCT", `create view graph_route_distinct as select distinct kind from graph_tuples`},
		{"LIMIT", `create view graph_route_limited as select * from graph_tuples limit 10`},
		{"OFFSET", `create view graph_route_offset as select * from graph_tuples offset 10`},
		{"a window function", `create view graph_route_window as select row_number() over w from graph_tuples window w as (order by seq)`},
		{"a window function inside CASE", `create view graph_route_case_window as select case when true then row_number() over () else 0 end as r from graph_tuples`},
		{"WITH", `create view graph_route_with as with recent as (select * from graph_tuples) select * from recent`},
	} {
		m := pgmigrate.Migration{Version: 20261211120000, Name: "20261211120000_graph_view_admitted.up.sql", SQL: tc.sql}
		if refusals := GraphMigrationRefusals(m, 20261210183000, false, nil); len(refusals) != 0 {
			t.Errorf("%s: a view PostgreSQL cannot write through was refused: %q", tc.name, refusals)
		}
	}
}

// WHERE, ORDER BY, an unused WINDOW clause, ONLY, qualification, aliases, check options and a
// window function in a scalar subquery leave a simple graph view's write path intact.
func TestTheGraphReaderRefusesAnUpdatableViewWithReadClauses(t *testing.T) {
	t.Parallel()
	want := []string{"statement 1: a view that reads graph/protocol table graph_tuples routes a write past the reader"}
	for _, tc := range []struct{ name, sql string }{
		{"WHERE", `create view graph_route_where as select from_kind, from_id, kind from graph_tuples where kind = 'x'`},
		{"ORDER BY", `create view graph_route_ordered as select * from graph_tuples order by seq`},
		{"ONLY, a schema and an alias", `create view graph_route_only as select t.* from only public.graph_tuples t`},
		{"a check option", `create or replace view graph_route_checked as select * from graph_tuples where asserted with check option`},
		{"an unused WINDOW clause", `create view graph_route_unused_window as select * from graph_tuples window w as (order by seq)`},
		{"a window function in a scalar subquery", `create view graph_route_subquery_window as select t.*, (select row_number() over () from graph_nodes limit 1) as r from graph_tuples t`},
	} {
		m := pgmigrate.Migration{Version: 20261211120000, Name: "20261211120000_graph_view_refused.up.sql", SQL: tc.sql}
		if refusals := GraphMigrationRefusals(m, 20261210183000, false, nil); !slices.Equal(refusals, want) {
			t.Errorf("%s: refusals=%q; want %q", tc.name, refusals, want)
		}
	}
}

// A later file that makes a table an inheritance child of a graph table, at its creation or by
// ALTER TABLE … INHERIT, is refused for each link: the inserts into the children in the DO branch
// name only the children. Without the inheritance refusal the fixture is admitted.
func TestTheGraphReaderRefusesAnInheritanceChildOfAGraphTable(t *testing.T) {
	t.Parallel()
	m := pgmigrate.Migration{Version: 20261211120000, Name: "20261211120000_graph_inheritance_route.up.sql", SQL: graphInheritanceRoute}
	want := []string{
		"statement 1: an inheritance child of graph/protocol table graph_tuples routes a write past the reader",
		"statement 3: an inheritance child of graph/protocol table graph_tuples routes a write past the reader",
	}
	if refusals := GraphMigrationRefusals(m, 20261210183000, false, nil); !slices.Equal(refusals, want) {
		t.Fatalf("refusals=%q; want %q", refusals, want)
	}
}

// A historical schema receipt does not exempt a file from writer, body-read or routing checks.
// The pinned graph-writing files retain their exemption only with an exact receipt.
func TestAnUnlistedFileBelowTheFoundationIsReadForEveryWrite(t *testing.T) {
	t.Parallel()
	const version, foundation = 20261201120000, 20261210183000
	writer := "historical graph-writing migration is not one of the pinned legacy graph writers"
	for _, tc := range []struct {
		name, sql string
		want      []string
	}{
		{"TRUNCATE directly", `truncate graph_tuples;`, []string{writer}},
		{"TRUNCATE in DO", `do $$ begin truncate graph_tuples; end $$;`, []string{
			writer, "statement 1: DO body hides a graph/protocol writer",
		}},
		{"TRUNCATE in a called function", `create function unlisted_writer() returns void language sql as $$ truncate graph_tuples $$;
select unlisted_writer();`, []string{
			writer,
			"statement 1: function or procedure body hides a graph/protocol writer",
			"statement 2 calls unlisted_writer, whose body hides a graph/protocol writer",
		}},
		{"TRUNCATE in a trigger function", `create function unlisted_writer() returns trigger language plpgsql as $$ begin truncate graph_tuples; return new; end $$;
create trigger unlisted_trigger after insert on unlisted_target for each row execute function unlisted_writer();`, []string{
			writer,
			"statement 1: function or procedure body hides a graph/protocol writer",
			"statement 2 calls unlisted_writer, whose body hides a graph/protocol writer",
		}},
		{"a protocol call", `select graph_tx_seal();`, []string{writer}},
		{"a DO branch", `do $$ begin if false then delete from graph_nodes where kind = 'person' and id = 'p'; end if; end $$;`, []string{
			writer, "statement 1: DO body hides a graph/protocol writer",
		}},
		{"a function it defines and calls", `create function unlisted_writer() returns void language sql as $$ delete from graph_tuples where false $$;
select unlisted_writer();`, []string{
			writer,
			"statement 1: function or procedure body hides a graph/protocol writer",
			"statement 2 calls unlisted_writer, whose body hides a graph/protocol writer",
		}},
		{"a function definition without a call", `create function unlisted_writer() returns void language sql as $$ delete from graph_tuples where false $$;`, []string{
			"statement 1: function or procedure body hides a graph/protocol writer",
		}},
		{"a computed EXECUTE in DO", `do $$ begin execute 'delete from ' || 'graph_tuples'; end $$;`, []string{
			"statement 1: " + computedExecuteRefusal,
		}},
		{"a computed EXECUTE in a function", `create function unlisted_writer() returns void language plpgsql as $$ begin execute 'delete from ' || 'graph_tuples'; end $$;`, []string{
			"statement 1: " + computedExecuteRefusal,
		}},
		{"a computed EXECUTE in a procedure", `create procedure unlisted_writer() language plpgsql as $$ begin execute 'delete from ' || 'graph_tuples'; end $$;`, []string{
			"statement 1: " + computedExecuteRefusal,
		}},
		{"a SQL body that does not parse", `create function unlisted_writer() returns void language sql as $$ delete from $$;`, []string{
			"statement 1: SQL function body does not parse",
		}},
		{"a PLpgSQL body that does not parse", `do $$ begin if then end $$;`, []string{
			"statement 1: PL/pgSQL body does not parse",
		}},
		{"a body with two strings", `create function unlisted_writer() returns void language c as 'library', 'symbol';`, []string{
			"statement 1: function body is not one readable SQL string",
		}},
		{"a wrapper chain defined before its writer", graphHiddenWriterWrapperChain, []string{
			writer,
			"statement 3: function or procedure body hides a graph/protocol writer",
			"statement 1 calls v, whose body hides a graph/protocol writer",
			"statement 2 calls h, whose body hides a graph/protocol writer",
			"statement 4 calls w, whose body hides a graph/protocol writer",
		}},
		{"a trigger function", `create function h() returns trigger language plpgsql as $$ begin delete from graph_tuples where false; return new; end $$;
create trigger unlisted_trigger after insert on unlisted_target for each row execute function h();`, []string{
			writer,
			"statement 1: function or procedure body hides a graph/protocol writer",
			"statement 2 calls h, whose body hides a graph/protocol writer",
		}},
		{"a trigger function calling a hidden writer", `create function h() returns void language sql as $$ delete from graph_tuples where false $$;
create function w() returns trigger language plpgsql as $$ begin perform h(); return new; end $$;
create trigger unlisted_trigger after insert on unlisted_target for each row execute function w();`, []string{
			writer,
			"statement 1: function or procedure body hides a graph/protocol writer",
			"statement 2 calls h, whose body hides a graph/protocol writer",
			"statement 3 calls w, whose body hides a graph/protocol writer",
		}},
		{"a view", graphViewRoute, []string{"statement 1: a view that reads graph/protocol table graph_tuples routes a write past the reader"}},
		{"a view in DO", `do $$ begin create view graph_route as select * from graph_tuples; end $$;`, []string{
			"statement 1: a view that reads graph/protocol table graph_tuples routes a write past the reader",
		}},
		{"a view in a function", `create function unlisted_route() returns void language sql as $$ create view graph_route as select * from graph_tuples $$;`, []string{
			"statement 1: a view that reads graph/protocol table graph_tuples routes a write past the reader",
		}},
		{"a view with an unused WINDOW clause", `create view graph_route_unused_window as select * from graph_tuples window w as (order by seq)`, []string{
			"statement 1: a view that reads graph/protocol table graph_tuples routes a write past the reader",
		}},
		{"a view with a window function", `create view graph_route_window as select row_number() over w from graph_tuples window w as (order by seq)`, nil},
		{"an inheritance child", graphInheritanceRoute, []string{
			"statement 1: an inheritance child of graph/protocol table graph_tuples routes a write past the reader",
			"statement 3: an inheritance child of graph/protocol table graph_tuples routes a write past the reader",
		}},
		{"an inheritance child in DO", `do $$ begin create table graph_child () inherits (graph_tuples); end $$;`, []string{
			"statement 1: an inheritance child of graph/protocol table graph_tuples routes a write past the reader",
		}},
		{"an inheritance child in a function", `create function unlisted_route() returns void language sql as $$ create table graph_child () inherits (graph_tuples) $$;`, []string{
			"statement 1: an inheritance child of graph/protocol table graph_tuples routes a write past the reader",
		}},
		{"schema creation", `create index graph_tuples_unlisted on graph_tuples (kind);`, nil},
		{"DDL directly", `alter table graph_tuples add column unlisted_note text;`, nil},
		{"DDL in DO", `do $$ begin alter table graph_tuples add column unlisted_note text; end $$;`, nil},
		{"DDL in a called function", `create function unlisted_schema() returns void language sql as $$ alter table graph_tuples add column unlisted_note text $$;
select unlisted_schema();`, nil},
		{"DDL in a trigger function", `create function unlisted_schema() returns trigger language plpgsql as $$ begin alter table graph_tuples add column unlisted_note text; return new; end $$;
create trigger unlisted_trigger after insert on unlisted_target for each row execute function unlisted_schema();`, nil},
		{"CREATE INDEX in DO", `do $$ begin create index graph_tuples_unlisted on graph_tuples (kind); end $$;`, nil},
		{"CREATE INDEX in a called function", `create function unlisted_schema() returns void language sql as $$ create index graph_tuples_unlisted on graph_tuples (kind) $$;
select unlisted_schema();`, nil},
		{"CREATE INDEX in a trigger function", `create function unlisted_schema() returns trigger language plpgsql as $$ begin create index graph_tuples_unlisted on graph_tuples (kind); return new; end $$;
create trigger unlisted_trigger after insert on unlisted_target for each row execute function unlisted_schema();`, nil},
		{"later-file protections stay out of scope", graphProtocolMarker + `set track_counts = off;
select pg_stat_reset();
select set_config('track_' || 'counts', 'off', true);
drop schema public;
grant usage on schema public to public;
alter schema public rename to unlisted_public;`, nil},
	} {
		m := pgmigrate.Migration{Version: version, Name: "20261201120000_unlisted.up.sql", SQL: tc.sql}
		historical := map[string]string{m.Name: sha256Hex(m.SQL)}
		if refusals := GraphMigrationRefusals(m, foundation, false, historical); !slices.Equal(refusals, tc.want) {
			t.Errorf("%s: refusals=%q; want %q", tc.name, refusals, tc.want)
		}
		if refusals := GraphMigrationRefusals(m, foundation, true, historical); len(refusals) != 0 {
			t.Errorf("%s, pinned: refusals=%q; want none", tc.name, refusals)
		}
	}
}

// Hidden writers propagate through calls regardless of definition order or call cycles. A trigger
// names its function in CreateTrigStmt, and a nested DO body is read like a direct call.
func TestTheGraphReaderFollowsHiddenWritersInBothVersionModes(t *testing.T) {
	t.Parallel()
	const foundation = 20261210183000
	for _, tc := range []struct {
		name, sql string
		want      []string
	}{
		{"wrappers", graphHiddenWriterWrapperChain, []string{
			"statement 3: function or procedure body hides a graph/protocol writer",
			"statement 1 calls v, whose body hides a graph/protocol writer",
			"statement 2 calls h, whose body hides a graph/protocol writer",
			"statement 4 calls w, whose body hides a graph/protocol writer",
		}},
		{"a call cycle with a writer", `create function w() returns void language sql as $$ select v() $$;
create function v() returns void language sql as $$ select w(); delete from graph_tuples where false $$;
select w();`, []string{
			"statement 2: function or procedure body hides a graph/protocol writer",
			"statement 1 calls v, whose body hides a graph/protocol writer",
			"statement 2 calls w, whose body hides a graph/protocol writer",
			"statement 3 calls w, whose body hides a graph/protocol writer",
		}},
		{"a trigger through a wrapper", `create function h() returns void language sql as $$ delete from graph_tuples where false $$;
create function w() returns trigger language plpgsql as $$ begin perform h(); return new; end $$;
create trigger graph_route_trigger after insert on ordinary_table for each row execute function w();`, []string{
			"statement 1: function or procedure body hides a graph/protocol writer",
			"statement 2 calls h, whose body hides a graph/protocol writer",
			"statement 3 calls w, whose body hides a graph/protocol writer",
		}},
		{"a nested DO call", `create function h() returns void language sql as $$ delete from graph_tuples where false $$;
do $outer$ begin do $inner$ begin perform h(); end $inner$; end $outer$;`, []string{
			"statement 1: function or procedure body hides a graph/protocol writer",
			"statement 2 calls h, whose body hides a graph/protocol writer",
		}},
	} {
		for _, mode := range []struct {
			name    string
			version int
		}{{"below", foundation - 1}, {"above", foundation + 1}} {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				m := pgmigrate.Migration{Version: mode.version, Name: "hidden_writer.up.sql", SQL: tc.sql}
				historical := map[string]string{m.Name: sha256Hex(m.SQL)}
				refusals := GraphMigrationRefusals(m, foundation, false, historical)
				for _, want := range tc.want {
					if !slices.Contains(refusals, want) {
						t.Errorf("refusals=%q; want %q", refusals, want)
					}
				}
				if mode.version < foundation {
					if !slices.Contains(refusals, "historical graph-writing migration is not one of the pinned legacy graph writers") {
						t.Errorf("refusals=%q; want the refusal of a graph writer outside the pinned legacy writers", refusals)
					}
					if refusals := GraphMigrationRefusals(m, foundation, true, historical); len(refusals) != 0 {
						t.Errorf("pinned: refusals=%q; want none", refusals)
					}
				}
			})
		}
	}
}

// Each PL/pgSQL statement that runs SQL it computes at run time is read through its one dynamic
// field: the query of EXECUTE and FOR … IN EXECUTE, and the dynquery of OPEN … FOR EXECUTE and
// RETURN QUERY EXECUTE. In both version modes a constant writer in that field is refused as the
// EXECUTE of the same literal is, and a computed query there is refused as unreadable. A USING
// parameter and a loop's body are ordinary SQL: benign statements are admitted, but writers there
// receive the refusals of the same ordinary statement in the same kind of body.
func TestTheGraphReaderDecodesEachStatementsDynamicQueryInBothVersionModes(t *testing.T) {
	t.Parallel()
	const foundation = 20261210183000
	// The constant query of every dynamic-query writer case: a delete of graph_tuples that returns
	// rows, as a cursor and RETURN QUERY require of their query.
	const writerLiteral = "'delete from graph_tuples where false returning seq'"
	type byMode struct{ below, above []string }
	// The refusals of a DO body, and of a function definition, whose body runs writerLiteral.
	inDO := byMode{
		below: []string{
			"historical graph-writing migration is not one of the pinned legacy graph writers",
			"statement 1: DO body hides a graph/protocol writer",
		},
		above: []string{
			"statement 1: S4: raw graph/protocol DML is forbidden: graph_tuples",
			"statement 1: DO body hides a graph/protocol writer",
			"first statement must set the migration file marker to its own file with true",
			"graph-writing migration requires marker, open, seal and final close firing",
		},
	}
	inFunction := byMode{
		below: []string{"statement 1: function or procedure body hides a graph/protocol writer"},
		above: []string{
			"statement 1: S4: raw graph/protocol DML is forbidden: graph_tuples",
			"statement 1: function or procedure body hides a graph/protocol writer",
		},
	}
	computed := byMode{
		below: []string{"statement 1: " + computedExecuteRefusal},
		above: []string{"statement 1: " + computedExecuteRefusal},
	}
	// Ordinary DO statements supply the exact refusals for writers in non-query fields.
	ordinaryInDO := func(statement string) byMode {
		t.Helper()
		m := pgmigrate.Migration{Version: foundation - 1, Name: "dynamic_query.up.sql", SQL: "do $$ begin " + statement + "; end $$;"}
		historical := map[string]string{m.Name: sha256Hex(m.SQL)}
		want := byMode{below: GraphMigrationRefusals(m, foundation, false, historical)}
		m.Version = foundation + 1
		want.above = GraphMigrationRefusals(m, foundation, false, historical)
		for _, refusals := range [][]string{want.below, want.above} {
			if !slices.Contains(refusals, "statement 1: DO body hides a graph/protocol writer") {
				t.Fatalf("ordinary DO statement %q: refusals=%q; want hidden writer refusal", statement, refusals)
			}
		}
		return want
	}
	for _, tc := range []struct {
		name, sql string
		want      byMode
	}{
		// EXECUTE of writerLiteral gives the refusals that each other constant writer case equals.
		{"EXECUTE of a constant writer in DO", `do $$ begin execute ` + writerLiteral + `; end $$;`, inDO},
		{"EXECUTE of a constant writer in a function", `create function dynamic_writer() returns void language plpgsql as $$ begin execute ` + writerLiteral + `; end $$;`, inFunction},
		{"FOR IN EXECUTE of a constant writer in DO", `do $$ declare r record; begin for r in execute ` + writerLiteral + ` loop perform 1; end loop; end $$;`, inDO},
		{"FOR IN EXECUTE of a constant writer in a function", `create function dynamic_writer() returns void language plpgsql as $$ declare r record; begin for r in execute ` + writerLiteral + ` loop perform 1; end loop; end $$;`, inFunction},
		// OPEN … FOR EXECUTE and RETURN QUERY EXECUTE decode their dynquery as EXECUTE decodes its query.
		{"OPEN FOR EXECUTE of a constant writer in DO", `do $$ declare c refcursor; begin open c for execute ` + writerLiteral + `; end $$;`, inDO},
		{"OPEN FOR EXECUTE of a constant writer in a function", `create function dynamic_writer() returns void language plpgsql as $$ declare c refcursor; begin open c for execute ` + writerLiteral + `; end $$;`, inFunction},
		{"RETURN QUERY EXECUTE of a constant writer", `create function dynamic_rows() returns setof bigint language plpgsql as $$ begin return query execute ` + writerLiteral + `; end $$;`, inFunction},
		// A dynquery that is not one string literal is refused, whatever SQL it would compute.
		{"OPEN FOR EXECUTE of a computed query in DO", `do $$ declare c refcursor; begin open c for execute 'delete from ' || 'graph_tuples'; end $$;`, computed},
		{"OPEN FOR EXECUTE of a computed query in a function", `create function dynamic_writer() returns void language plpgsql as $$ declare c refcursor; begin open c for execute 'delete from ' || 'graph_tuples'; end $$;`, computed},
		{"RETURN QUERY EXECUTE of a computed query", `create function dynamic_rows() returns setof bigint language plpgsql as $$ begin return query execute 'delete from ' || 'graph_tuples'; end $$;`, computed},
		{"FOR IN EXECUTE of a computed query in DO", `do $$ declare r record; begin for r in execute 'delete from ' || 'graph_tuples' loop perform 1; end loop; end $$;`, computed},
		{"FOR IN EXECUTE with a graph writer in its loop body", `do $$ declare r record; begin for r in execute 'select 1' loop delete from graph_tuples where false; end loop; end $$;`, ordinaryInDO("delete from graph_tuples where false")},
		// graph_tx_seal is a protocol writer without any local helper definition to mask a lost call.
		{"EXECUTE with a protocol writer in USING", `do $$ begin execute 'select $1' using graph_tx_seal(); end $$;`, ordinaryInDO("perform graph_tx_seal()")},
		// A USING parameter and a loop body are ordinary SQL, not a query to decode, so each of
		// these benign statements is admitted.
		{"OPEN FOR EXECUTE with USING", `do $$ declare c refcursor; v integer := 1; begin open c for execute 'select 1' using v; end $$;`, byMode{}},
		{"RETURN QUERY EXECUTE with USING", `create function dynamic_rows(v integer) returns setof integer language plpgsql as $$ begin return query execute 'select $1' using v; end $$;`, byMode{}},
		{"EXECUTE with USING", `do $$ declare v integer := 1; begin execute 'select 1' using v; end $$;`, byMode{}},
		{"FOR IN EXECUTE with a loop body", `do $$ declare r record; begin for r in execute 'select 1' loop perform 1; end loop; end $$;`, byMode{}},
	} {
		for _, mode := range []struct {
			name    string
			version int
			want    []string
		}{{"below", foundation - 1, tc.want.below}, {"above", foundation + 1, tc.want.above}} {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				m := pgmigrate.Migration{Version: mode.version, Name: "dynamic_query.up.sql", SQL: tc.sql}
				historical := map[string]string{m.Name: sha256Hex(m.SQL)}
				if refusals := GraphMigrationRefusals(m, foundation, false, historical); !slices.Equal(refusals, mode.want) {
					t.Errorf("refusals=%q; want %q", refusals, mode.want)
				}
				if mode.version < foundation {
					if refusals := GraphMigrationRefusals(m, foundation, true, historical); len(refusals) != 0 {
						t.Errorf("pinned: refusals=%q; want none", refusals)
					}
				}
			})
		}
	}
}

// A literal insert may skip conflicting rows without declaring fewer candidate keys. Only an
// untargeted DO NOTHING is admitted, and the historical writer exemption stays unchanged.
func TestTheGraphReaderReadsEveryConflictInsertCandidateInBothVersionModes(t *testing.T) {
	t.Parallel()
	const foundation = 20261210183000
	const file = "20261211120000_graph_fixture.up.sql"
	const open = `select graph_tx_open('{"kind":"migration","service":"migration:20261211120000_graph_fixture.up.sql"}'::jsonb, ARRAY[]::text[], ARRAY[]::text[], '{person,person}'::text[], '{alice,bob}'::text[]);`
	const rows = "('person', 'alice'), ('person', 'bob')"
	const insert = "insert into graph_nodes (kind, id) values " + rows
	const good = open + insert + " on conflict do nothing; select graph_tx_seal(); set constraints graph_transactions_close immediate;"
	const conflictRefusal = "statement 3: graph_nodes insert's conflict clause must be an untargeted DO NOTHING"
	for _, tc := range []struct {
		name, sql string
		want      []string
	}{
		{"untargeted DO NOTHING", good, nil},
		{"duplicate candidates", strings.Replace(good, rows, rows+", ('person', 'bob')", 1), nil},
		{"undeclared candidate", strings.Replace(good, "'{person,person}'::text[], '{alice,bob}'::text[]", "'{person}'::text[], '{alice}'::text[]", 1), []string{
			"graph_nodes write of person/bob was neither declared nor locked",
		}},
		{"plain-column target", strings.Replace(good, "on conflict do nothing", "on conflict (kind, id) do nothing", 1), []string{conflictRefusal}},
		{"expression target", strings.Replace(good, "on conflict do nothing", "on conflict ((lower(kind)), id) do nothing", 1), []string{conflictRefusal}},
		{"target predicate", strings.Replace(good, "on conflict do nothing", "on conflict (kind, id) where kind = 'person' do nothing", 1), []string{conflictRefusal}},
		{"constraint target", strings.Replace(good, "on conflict do nothing", "on conflict on constraint graph_nodes_pkey do nothing", 1), []string{conflictRefusal}},
		{"DO UPDATE", strings.Replace(good, "on conflict do nothing", "on conflict (kind, id) do update set state = 'live'", 1), []string{conflictRefusal}},
		{"untargeted DO UPDATE", strings.Replace(good, "on conflict do nothing", "on conflict do update set state = 'live'", 1), []string{conflictRefusal}},
		{"WITH and conflict", strings.Replace(good, insert, "with source as (select 1) "+insert, 1), []string{
			"statement 3: graph_nodes insert is not a bounded literal write",
		}},
		{"RETURNING and conflict", strings.Replace(good, "on conflict do nothing", "on conflict do nothing returning id", 1), []string{
			"statement 3: graph_nodes insert is not a bounded literal write",
		}},
		{"SELECT and conflict", strings.Replace(good, insert, "insert into graph_nodes (kind, id) select 'person', 'alice' where true", 1), []string{
			"statement 3: graph_nodes insert must use literal VALUES rows",
		}},
		{"row bound counts duplicate candidates", strings.Replace(good, rows, strings.TrimSuffix(strings.Repeat("('person', 'alice'), ", 1001), ", "), 1), []string{
			"statement 3: graph_nodes write is outside the bounded row limit",
		}},
	} {
		for _, mode := range []struct {
			name    string
			version int
			want    []string
		}{
			{"below", foundation - 1, []string{"historical graph-writing migration is not one of the pinned legacy graph writers"}},
			{"above", foundation + 1, tc.want},
		} {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				m := pgmigrate.Migration{Version: mode.version, Name: file, SQL: graphProtocolMarker + tc.sql}
				historical := map[string]string{m.Name: sha256Hex(m.SQL)}
				if refusals := GraphMigrationRefusals(m, foundation, false, historical); !slices.Equal(refusals, mode.want) {
					t.Errorf("refusals=%q; want %q", refusals, mode.want)
				}
				if mode.version < foundation {
					if refusals := GraphMigrationRefusals(m, foundation, true, historical); len(refusals) != 0 {
						t.Errorf("pinned: refusals=%q; want none", refusals)
					}
				}
			})
		}
	}
}

func TestTheGraphReaderRequiresExactHistoricalReceipts(t *testing.T) {
	t.Parallel()
	const foundation = 20261210183000
	const file = "20261201120000_unlisted.up.sql"
	// A file below the foundation with no receipt is read as a file above it: admitted when it
	// writes no graph or protocol table, refused by name when it does, with later files' rules
	// and the rule and table that refused it (unlistedWriterRefusal).
	graphWrite := func(reasons ...string) []string {
		return []string{unlistedWriterMessage(file, foundation, reasons...)}
	}
	for _, tc := range []struct {
		sql  string
		want []string
	}{
		{`alter table graph_tuples alter column kind type varchar(64);`, graphWrite("statement 1: S3: graph/protocol table DDL is forbidden: graph_tuples")},
		{`update graph_nodes set state = 'gone' where kind = 'person' and id = 'unlisted';`, graphWrite("statement 1 writes graph_nodes outside the graph transaction protocol")},
		{`create function w() returns void language sql as $$ delete from graph_tuples where false $$; select w();`, graphWrite("statement 1: S4: raw graph/protocol DML is forbidden: graph_tuples", "statement 1: function or procedure body hides a graph/protocol writer", "statement 2 calls w, whose body hides a graph/protocol writer")},
		{`create table ordinary_table (id integer);`, nil},
		{``, nil},
		{`select pg_stat_reset();`, []string{"statement 1: S2: statistics reset is forbidden: pg_stat_reset"}},
		{`not readable SQL`, []string{"migration does not parse; its graph writers cannot be read"}},
	} {
		m := pgmigrate.Migration{Version: foundation - 1, Name: file, SQL: tc.sql}
		if got := GraphMigrationRefusals(m, foundation, false, nil); !slices.Equal(got, tc.want) {
			t.Errorf("SQL=%q: refusals=%q; want %q", tc.sql, got, tc.want)
		}
		pinned := []string{"pinned legacy graph writer " + file + " has no historical receipt"}
		if got := GraphMigrationRefusals(m, foundation, true, nil); !slices.Equal(got, pinned) {
			t.Errorf("SQL=%q, pinned: refusals=%q; want %q", tc.sql, got, pinned)
		}
	}
	const original = `create index graph_tuples_unlisted on graph_tuples (kind);`
	m := pgmigrate.Migration{Version: foundation - 1, Name: file, SQL: original}
	historical := map[string]string{file: sha256Hex(original)}
	for _, legacy := range []bool{false, true} {
		if got := GraphMigrationRefusals(m, foundation, legacy, historical); len(got) != 0 {
			t.Errorf("exact receipt, pinned=%v: refusals=%q; want none", legacy, got)
		}
	}
	m.SQL += "\n-- changed bytes\n"
	changed := []string{"historical migration " + file + " has sha256 " + sha256Hex(m.SQL) + "; receipt requires sha256 " + historical[file]}
	for _, legacy := range []bool{false, true} {
		if got := GraphMigrationRefusals(m, foundation, legacy, historical); !slices.Equal(got, changed) {
			t.Errorf("changed receipt, pinned=%v: refusals=%q; want %q", legacy, got, changed)
		}
	}
	// A reviewed receipt update admits the changed schema text, not merely its old file name.
	historical[file] = sha256Hex(m.SQL)
	if got := GraphMigrationRefusals(m, foundation, false, historical); len(got) != 0 {
		t.Errorf("updated receipt: refusals=%q; want none", got)
	}
}

// In a file that writes no graph data, DDL on graph_nodes or graph_tuples that writes no row is
// schema, not a graph write: a file below the foundation with no receipt that holds it is admitted,
// as is a file above the foundation, and GraphSchemaForms names each such statement's table and
// kind. Each control is the nearest DDL that writes a row, or whose writes the reader cannot read,
// and stays a graph write: refused by name below the foundation, and above it, where the file
// becomes graph-writing, refused as S3. A column of a type outside the built-in list may be a
// domain, whose default or check PostgreSQL applies to every row, and a BEFORE trigger may drop or
// rewrite the rows later writes send, so both are controls; a BEFORE trigger that returns new and
// fills only the columns its own file adds is schema.
func TestTheGraphReaderReadsRowlessGraphDDLAsSchema(t *testing.T) {
	t.Parallel()
	const foundation = 20261210183000
	const file = "20261201120000_rowless.up.sql"
	const keys = `create function dispatch_keys_of_node() returns trigger language plpgsql as $$
begin
  if new.owner is null then
    new.owner := (select owner from graph_nodes where kind = 'issue' and id = split_part(new.id, '#', 1));
  end if;
  return new;
end $$;
`
	const keysTrigger = `create trigger graph_nodes_keys before insert or update on graph_nodes for each row execute function dispatch_keys_of_node();`
	const ownerColumn = `alter table graph_nodes add column owner text;
`
	const writer = `create function dispatch_keys_of_node() returns trigger language plpgsql as $$ begin insert into graph_tuples (from_kind) values (new.kind); return new; end $$;
`
	const quiet = `create function graph_tuples_quiet() returns trigger language plpgsql as $$ begin return null; end $$;
`
	const rewrite = `create function graph_tuples_quiet() returns trigger language plpgsql as $$ begin new.to_id := 'elsewhere'; new.asserted := false; return new; end $$;
`
	const quietTrigger = `create trigger graph_tuples_quiet before insert or update on graph_tuples for each row execute function graph_tuples_quiet();`
	const afterTrigger = `create trigger graph_tuples_quiet after insert on graph_tuples for each row execute function graph_tuples_quiet();`
	const enableAlways = "\nalter table graph_tuples enable always trigger graph_tuples_quiet;"
	const tokenDomain = `create domain graph_token as uuid default gen_random_uuid();
`
	const flagDomain = `create domain graph_flag as integer check (value >= 0);
`
	form := func(table string, kind GraphSchemaKind) GraphSchemaForm {
		return GraphSchemaForm{Table: table, Kind: kind}
	}
	for _, tc := range []struct {
		name, sql string
		schema    bool
		forms     []GraphSchemaForm
	}{
		{"ENABLE ROW LEVEL SECURITY", `alter table public.graph_nodes enable row level security;`, true, []GraphSchemaForm{form("graph_nodes", GraphSchemaRowSecurity)}},
		{"FORCE ROW LEVEL SECURITY", `alter table graph_tuples enable row level security, force row level security;`, true, []GraphSchemaForm{form("graph_tuples", GraphSchemaRowSecurity), form("graph_tuples", GraphSchemaRowSecurity)}},
		{"DISABLE ROW LEVEL SECURITY", `alter table graph_tuples disable row level security;`, false, nil},
		{"row security beside a rewrite", `alter table graph_nodes enable row level security, alter column state type varchar(64);`, false, nil},
		{"CREATE POLICY", `create policy viewer on public.graph_nodes for all to dispatch_app using (public.dispatch_rule_g(kind, id, project_key, parties)) with check (public.dispatch_rule_g(kind, id, project_key, parties));`, true, []GraphSchemaForm{form("graph_nodes", GraphSchemaPolicy)}},
		{"ALTER POLICY", `alter policy viewer on graph_tuples to dispatch_app using (true);`, true, []GraphSchemaForm{form("graph_tuples", GraphSchemaPolicy)}},
		{"ALTER POLICY RENAME", `alter policy viewer on graph_tuples rename to reader;`, true, []GraphSchemaForm{form("graph_tuples", GraphSchemaPolicy)}},
		{"DROP POLICY", `drop policy if exists viewer on graph_nodes;`, true, []GraphSchemaForm{form("graph_nodes", GraphSchemaPolicy)}},
		{"row security and three policies", `alter table public.graph_nodes enable row level security;
create policy viewer on public.graph_nodes for all to dispatch_app using (public.dispatch_rule_g(kind, id, project_key, parties)) with check (public.dispatch_rule_g(kind, id, project_key, parties));
create policy other_roles on public.graph_nodes for all to public using (not public.dispatch_request_role()) with check (not public.dispatch_request_role());
create policy limited_reader on public.graph_nodes as restrictive for select to dispatch_row_limited using (public.dispatch_limited_rule_g(kind, id, project_key, parties));`, true, []GraphSchemaForm{
			form("graph_nodes", GraphSchemaRowSecurity), form("graph_nodes", GraphSchemaPolicy), form("graph_nodes", GraphSchemaPolicy), form("graph_nodes", GraphSchemaPolicy),
		}},
		{"a policy in DO", `do $$ begin if not exists (select from pg_policies where tablename = 'graph_nodes' and policyname = 'viewer') then create policy viewer on graph_nodes using (true); end if; end $$;`, true, []GraphSchemaForm{form("graph_nodes", GraphSchemaPolicy)}},
		{"a policy on another table", `create policy viewer on issues using (true);`, true, nil},
		{"CREATE RULE", `create rule graph_nodes_quiet as on insert to graph_nodes do instead nothing;`, false, nil},
		{"CREATE INDEX", `create index graph_nodes_owner on graph_nodes (owner);`, true, []GraphSchemaForm{form("graph_nodes", GraphSchemaIndex)}},
		{"CREATE INDEX CONCURRENTLY", "-- pgmigrate:non-transactional\ncreate index concurrently if not exists graph_tuples_target on graph_tuples (target_project_key);", true, []GraphSchemaForm{form("graph_tuples", GraphSchemaConcurrentIndex)}},
		{"ADD COLUMN", `alter table graph_nodes add column owner text;`, true, []GraphSchemaForm{form("graph_nodes", GraphSchemaColumn)}},
		{"ADD COLUMN with a constant default", `alter table graph_tuples add column if not exists target_project_key text not null default '' collate "C", add column parties text[] default '{}'::text[];`, true, []GraphSchemaForm{form("graph_tuples", GraphSchemaColumn), form("graph_tuples", GraphSchemaColumn)}},
		{"ADD COLUMN with a volatile default", `alter table graph_nodes add column token uuid default gen_random_uuid();`, false, nil},
		{"ADD COLUMN with a computed default", `alter table graph_nodes add column noted timestamptz default now();`, false, nil},
		{"ADD COLUMN of an identity", `alter table graph_tuples add column n bigint generated always as identity;`, false, nil},
		{"ADD COLUMN of a serial", `alter table graph_tuples add column n bigserial;`, false, nil},
		{"ADD COLUMN of a stored generated column", `alter table graph_tuples add column k text generated always as (kind || '') stored;`, false, nil},
		{"ADD COLUMN with a reference", `alter table graph_nodes add column project text references projects (key);`, false, nil},
		{"ADD COLUMN of a domain with a volatile default", tokenDomain + `alter table graph_tuples add column token graph_token;`, false, nil},
		{"ADD COLUMN of a domain with a check", flagDomain + `alter table graph_tuples add column flag graph_flag default 1;`, false, nil},
		{"ADD COLUMN of a domain beside an index", tokenDomain + `alter table graph_tuples add column token graph_token; create index graph_tuples_token on graph_tuples (token);`, false, []GraphSchemaForm{form("graph_tuples", GraphSchemaIndex)}},
		{"ADD COLUMN of a built-in array", `alter table graph_tuples add column parties text[];`, true, []GraphSchemaForm{form("graph_tuples", GraphSchemaColumn)}},
		{"ADD COLUMN of a two-dimensional array", `alter table graph_tuples add column grid text[][];`, false, nil},
		{"a BEFORE trigger that fills a column its file adds", ownerColumn + keys + keysTrigger, true, []GraphSchemaForm{form("graph_nodes", GraphSchemaColumn), form("graph_nodes", GraphSchemaTrigger)}},
		{"a BEFORE trigger that fills a column its file does not add", keys + keysTrigger, false, nil},
		{"a BEFORE trigger that returns null", quiet + quietTrigger, false, nil},
		{"a BEFORE trigger that rewrites a row's keys", rewrite + quietTrigger, false, nil},
		{"a BEFORE trigger that also fires on DELETE", `create function graph_tuples_quiet() returns trigger language plpgsql as $$ begin return new; end $$;
` + strings.Replace(quietTrigger, "insert or update", "insert or update or delete", 1), false, nil},
		{"a BEFORE trigger that rewrites a key through an alias of NEW", `create function graph_tuples_quiet() returns trigger language plpgsql as $$ declare updated alias for new; begin updated.to_id := 'elsewhere'; updated.asserted := false; return new; end $$;
` + quietTrigger, false, nil},
		{"a BEFORE trigger that names NEW by its function", `create function graph_tuples_quiet() returns trigger language plpgsql as $$ begin graph_tuples_quiet.new.to_id := 'elsewhere'; return new; end $$;
` + quietTrigger, false, nil},
		{"a BEFORE trigger that rewrites a key of a quoted NEW", `create function graph_tuples_quiet() returns trigger language plpgsql as $$ begin "new".to_id := 'elsewhere'; return new; end $$;
` + quietTrigger, false, nil},
		{"a BEFORE trigger that replaces NEW", `create function graph_tuples_quiet() returns trigger language plpgsql as $$ begin new := old; return new; end $$;
` + quietTrigger, false, nil},
		{"a BEFORE trigger that fills an added column through an alias of NEW", ownerColumn + `create function dispatch_keys_of_node() returns trigger language plpgsql as $$ declare filled alias for new; begin filled.owner := coalesce(filled.owner, 'deployment'); return new; end $$;
` + keysTrigger, true, []GraphSchemaForm{form("graph_nodes", GraphSchemaColumn), form("graph_nodes", GraphSchemaTrigger)}},
		{"ADD COLUMN of uuid after the file sets search_path", `create domain public.uuid as pg_catalog.uuid default pg_catalog.gen_random_uuid();
set local search_path = public, pg_catalog;
alter table graph_tuples add column token uuid;`, false, nil},
		{"ADD COLUMN of pg_catalog.uuid after the file sets search_path", `set local search_path = public, pg_catalog;
alter table graph_tuples add column token pg_catalog.uuid;`, true, []GraphSchemaForm{form("graph_tuples", GraphSchemaColumn)}},
		{"statement-level marks: AFTER triggers with transition rows and BEFORE TRUNCATE, as #6552 writes them", `create function public.backlink_mark_graph_nodes() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    insert into public.backlink_marks (relation, op) select tg_table_name, 'insert' from new_rows limit 1;
  else
    insert into public.backlink_marks (relation, op) select tg_table_name, 'delete' from old_rows limit 1;
  end if;
  return null;
end $$;
create function public.backlink_mark_truncate() returns trigger language plpgsql as $$
begin
  insert into public.backlink_marks (relation, op) values (tg_table_name, 'truncate');
  perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  return null;
end $$;
create trigger backlink_mark_graph_nodes_insert after insert on public.graph_nodes referencing new table as new_rows for each statement execute function public.backlink_mark_graph_nodes();
create trigger backlink_mark_graph_nodes_delete after delete on public.graph_nodes referencing old table as old_rows for each statement execute function public.backlink_mark_graph_nodes();
create trigger backlink_mark_graph_nodes_truncate before truncate on public.graph_nodes for each statement execute function public.backlink_mark_truncate();`, true, []GraphSchemaForm{
			form("graph_nodes", GraphSchemaTrigger), form("graph_nodes", GraphSchemaTrigger), form("graph_nodes", GraphSchemaTrigger),
		}},
		{"a statement-level BEFORE trigger on INSERT", quiet + strings.Replace(quietTrigger, "before insert or update on graph_tuples for each row", "before insert on graph_tuples for each statement", 1), true, []GraphSchemaForm{form("graph_tuples", GraphSchemaTrigger)}},
		{"a row-level BEFORE DELETE trigger that returns new", `create function graph_tuples_quiet() returns trigger language plpgsql as $$ begin return new; end $$;
` + strings.Replace(quietTrigger, "insert or update", "delete", 1), false, nil},
		{"a BEFORE trigger whose function declares its own new", `create function graph_tuples_quiet() returns trigger language plpgsql as $$ declare new record; begin return new; end $$;
` + quietTrigger, false, nil},
		{"a BEFORE trigger whose function declares a new of the row type", `create function graph_tuples_quiet() returns trigger language plpgsql as $$ declare new public.graph_tuples%rowtype; begin new.kind := 'rewritten'; return new; end $$;
` + quietTrigger, false, nil},
		{"a BEFORE trigger whose function declares old", `create function graph_tuples_quiet() returns trigger language plpgsql as $$ declare old record; begin return new; end $$;
` + quietTrigger, false, nil},
		{"a BEFORE trigger whose function declares an ordinary variable", `alter table graph_tuples add column rowless_owner text;
create function graph_tuples_quiet() returns trigger language plpgsql as $$ declare filled text; begin filled := 'deployment'; new.rowless_owner := filled; return new; end $$;
` + quietTrigger, true, []GraphSchemaForm{form("graph_tuples", GraphSchemaColumn), form("graph_tuples", GraphSchemaTrigger)}},
		{"an AFTER trigger on a function the file defines", quiet + afterTrigger, true, []GraphSchemaForm{form("graph_tuples", GraphSchemaTrigger)}},
		{"ENABLE ALWAYS of an AFTER trigger the file creates", quiet + afterTrigger + enableAlways, true, []GraphSchemaForm{form("graph_tuples", GraphSchemaTrigger), form("graph_tuples", GraphSchemaTrigger)}},
		{"deferred constraint triggers enabled always, as #7584 writes them", `create function public.graph_nodes_scope_marks() returns trigger language plpgsql as $$ begin insert into public.backlink_marks (relation) values (tg_table_name); return null; end $$;
create constraint trigger graph_nodes_scope_marks_insert after insert on graph_nodes
  deferrable initially deferred for each row when (new.visibility <> 'project') execute function public.graph_nodes_scope_marks();
create constraint trigger graph_nodes_scope_marks_update after update on graph_nodes
  deferrable initially deferred for each row when (old.visibility is distinct from new.visibility) execute function public.graph_nodes_scope_marks();
alter table graph_nodes enable always trigger graph_nodes_scope_marks_insert;
alter table graph_nodes enable always trigger graph_nodes_scope_marks_update;`, true, []GraphSchemaForm{
			form("graph_nodes", GraphSchemaTrigger), form("graph_nodes", GraphSchemaTrigger), form("graph_nodes", GraphSchemaTrigger), form("graph_nodes", GraphSchemaTrigger),
		}},
		{"ENABLE ALWAYS of a trigger the file does not create", strings.TrimPrefix(enableAlways, "\n"), false, nil},
		{"ENABLE ALWAYS of a trigger created only in a DO branch", quiet + "do $$ begin if false then " + afterTrigger + " end if; end $$;" + enableAlways, false, []GraphSchemaForm{form("graph_tuples", GraphSchemaTrigger)}},
		{"ENABLE ALWAYS of a trigger the file creates on the other table", quiet + afterTrigger + strings.Replace(enableAlways, "graph_tuples enable", "graph_nodes enable", 1), false, []GraphSchemaForm{form("graph_tuples", GraphSchemaTrigger)}},
		{"ENABLE ALWAYS of a BEFORE trigger that returns null", quiet + quietTrigger + enableAlways, false, nil},
		{"ENABLE ALWAYS of a trigger the file creates, in a file that also writes graph rows", quiet + afterTrigger + enableAlways + "\ninsert into graph_tuples (from_kind) values ('person');", false, []GraphSchemaForm{form("graph_tuples", GraphSchemaTrigger), form("graph_tuples", GraphSchemaTrigger)}},
		{"ENABLE REPLICA of a trigger the file creates", quiet + afterTrigger + strings.Replace(enableAlways, "always", "replica", 1), false, []GraphSchemaForm{form("graph_tuples", GraphSchemaTrigger)}},
		{"CREATE OR REPLACE TRIGGER", quiet + strings.Replace(afterTrigger, "create trigger", "create or replace trigger", 1), false, nil},
		{"CREATE TRIGGER on a function writing graph data", writer + keysTrigger, false, nil},
		{"CREATE TRIGGER on a function the file does not define", keysTrigger, false, nil},
		{"CREATE TRIGGER on a function of another schema", keys + strings.Replace(keysTrigger, "function dispatch_keys_of_node", "function private.dispatch_keys_of_node", 1), false, nil},
		{"CREATE TRIGGER on another function of the same name", "create function public.graph_tuples_quiet(unused integer) returns integer language sql as $$ select 1 $$;\n" + afterTrigger, false, nil},
		{"CREATE TRIGGER on a same-named function that returns no trigger", "create function public.graph_tuples_quiet() returns integer language sql as $$ select 1 $$;\n" + afterTrigger, false, nil},
		{"an index a defined function creates", `create function graph_reader_index() returns void language plpgsql as $$ begin create index graph_tuples_function_index on graph_tuples (seq); end $$;
select graph_reader_index();`, true, []GraphSchemaForm{form("graph_tuples", GraphSchemaIndex)}},
		{"ADD COLUMN with its storage", `alter table graph_nodes add column note text storage external;`, true, []GraphSchemaForm{form("graph_nodes", GraphSchemaColumn)}},
		{"ADD COLUMN with its compression", `alter table graph_nodes add column note text compression lz4;`, true, []GraphSchemaForm{form("graph_nodes", GraphSchemaColumn)}},
	} {
		for _, mode := range []struct {
			name    string
			version int
		}{{"below", foundation - 1}, {"above", foundation + 1}} {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				m := pgmigrate.Migration{Version: mode.version, Name: file, SQL: tc.sql}
				got := GraphMigrationRefusals(m, foundation, false, nil)
				switch {
				case tc.schema:
					if len(got) != 0 {
						t.Errorf("refusals=%q; want none", got)
					}
				case mode.version < foundation:
					if !unlistedWriter(got, file) {
						t.Errorf("refusals=%q; want the refusal of an unlisted graph writer with the re-version fix", got)
					}
				case !slices.ContainsFunc(got, func(refusal string) bool {
					return strings.Contains(refusal, "S3: graph/protocol table DDL is forbidden: graph_")
				}):
					t.Errorf("refusals=%q; want an S3 refusal of the graph-table DDL", got)
				}
				if forms := GraphSchemaForms(m); !slices.Equal(forms, tc.forms) {
					t.Errorf("GraphSchemaForms=%v; want %v", forms, tc.forms)
				}
			})
		}
	}
}

func TestTheGraphReaderReadsExplicitSQLStandardBodies(t *testing.T) {
	t.Parallel()
	const foundation = 20261210183000
	for _, version := range []int{foundation - 1, foundation + 1} {
		for _, tc := range []struct {
			name, definition string
			writer           bool
		}{
			{"writer", `create function h() returns void %s begin atomic delete from graph_tuples where false; end; select h();`, true},
			{"ordinary body", `create function h() returns integer %s begin atomic select 1; end;`, false},
		} {
			var control []string
			for _, language := range []string{"", "language sql"} {
				m := pgmigrate.Migration{Version: version, Name: "sql_standard.up.sql", SQL: strings.Replace(tc.definition, "%s", language, 1)}
				historical := map[string]string{m.Name: sha256Hex(m.SQL)}
				got := GraphMigrationRefusals(m, foundation, false, historical)
				if language == "" {
					control = got
				} else if !slices.Equal(got, control) {
					t.Errorf("%s at version %d: explicit LANGUAGE SQL refusals=%q; implicit SQL control=%q", tc.name, version, got, control)
				}
				if tc.writer {
					for _, want := range []string{
						"statement 1: function or procedure body hides a graph/protocol writer",
						"statement 2 calls h, whose body hides a graph/protocol writer",
					} {
						if !slices.Contains(got, want) {
							t.Errorf("%s at version %d, %q: refusals=%q; want %q", tc.name, version, language, got, want)
						}
					}
				} else if len(got) != 0 {
					t.Errorf("%s at version %d, %q: refusals=%q; want none", tc.name, version, language, got)
				}
			}
		}
	}
}

// A PL/pgSQL body that assigns a field of a %ROWTYPE variable, as
// 20261212052520_meaning_vectors.up.sql's meaning_vectors_fill_batch does, is read, its type named
// by bare or quoted words; a graph write in the same body is still found. A quoted identifier is
// one word: "%rowtype" is no %ROWTYPE, and the statements between two quoted identifiers are read
// as written, so each probe that ends on that alias gets its control's refusals, the control ending
// on "b", in both version modes, a file below the foundation read with no receipt.
func TestTheGraphReaderReadsARowtypeVariablesField(t *testing.T) {
	t.Parallel()
	const foundation = 20261210183000
	const body = `create function f() returns void language plpgsql as $$
declare
  p {type};
begin
  select * into strict p from public.fill_state for update;
  if p.kind = '' then p.kind := 'issue'; end if;
  {statement}
end;
$$;`
	for _, version := range []int{foundation - 1, foundation + 1} {
		for _, rowtype := range []string{"public.fill_state%ROWTYPE", `"public" . "fill_state" % rowtype`} {
			fill := strings.NewReplacer("{type}", rowtype, "{statement}", "update public.fill_state set kind = p.kind;")
			m := pgmigrate.Migration{Version: version, Name: "rowtype.up.sql", SQL: fill.Replace(body)}
			if got := GraphMigrationRefusals(m, foundation, false, map[string]string{m.Name: sha256Hex(m.SQL)}); len(got) != 0 {
				t.Errorf("version %d, %s: refusals=%q; want none", version, rowtype, got)
			}
			m.SQL = strings.NewReplacer("{type}", rowtype, "{statement}", "delete from graph_tuples where false;").Replace(body)
			want := "statement 1: function or procedure body hides a graph/protocol writer"
			if got := GraphMigrationRefusals(m, foundation, false, map[string]string{m.Name: sha256Hex(m.SQL)}); !slices.Contains(got, want) {
				t.Errorf("version %d, %s, graph write: refusals=%q; want %q", version, rowtype, got, want)
			}
		}
	}
	for _, probe := range []struct {
		name, sql string
		// below and above are a refusal of the control at each version.
		below, above string
	}{
		{"a DO body", `do $$ begin perform 1 as "a"; if exists (select from public.issues where key = 'NOPE-1') then insert into public.graph_tuples (kind) values ('x'); end if; perform 1 as "%rowtype"; end $$;`,
			"unlisted migration rowtype.up.sql predates the graph transaction protocol and writes a graph or protocol table (",
			"statement 1: DO body hides a graph/protocol writer"},
		{"a function body", `create function f() returns void language plpgsql as $$ begin perform 1 as "a"; delete from public.graph_tuples where kind = 'x'; perform 1 as "%rowtype"; end $$;`,
			"statement 1: function or procedure body hides a graph/protocol writer",
			"statement 1: function or procedure body hides a graph/protocol writer"},
		// beforeTriggerKeepsRows reads the trigger's function: the key it assigns makes the
		// trigger a write, not schema.
		{"a BEFORE trigger's function", `create function public.keep() returns trigger language plpgsql as $$ begin perform 1 as "a"; new.kind := 'x'; perform 1 as "%rowtype"; return new; end $$;
create trigger keep before insert on graph_tuples for each row execute function public.keep();`,
			"unlisted migration rowtype.up.sql predates the graph transaction protocol and writes a graph or protocol table (",
			"graph-writing migration requires marker, open, seal and final close firing"},
	} {
		for _, version := range []int{foundation - 1, foundation + 1} {
			m := pgmigrate.Migration{Version: version, Name: "rowtype.up.sql", SQL: probe.sql}
			control := m
			control.SQL = strings.Replace(probe.sql, `"%rowtype"`, `"b"`, 1)
			want, marker := GraphMigrationRefusals(control, foundation, false, nil), probe.above
			if version < foundation {
				marker = probe.below
			}
			if !slices.ContainsFunc(want, func(refusal string) bool { return strings.HasPrefix(refusal, marker) }) {
				t.Fatalf("%s at version %d, control: refusals=%q; want %q", probe.name, version, want, marker)
			}
			if got := GraphMigrationRefusals(m, foundation, false, nil); !slices.Equal(got, want) {
				t.Errorf("%s at version %d: refusals=%q; want the control's %q", probe.name, version, got, want)
			}
			if got, want := GraphSchemaForms(m), GraphSchemaForms(control); !slices.Equal(got, want) {
				t.Errorf("%s at version %d: schema forms=%v; want the control's %v", probe.name, version, got, want)
			}
		}
	}
}
