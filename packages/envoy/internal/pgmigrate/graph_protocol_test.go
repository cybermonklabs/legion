package pgmigrate

import (
	_ "embed"
	"slices"
	"strings"
	"testing"
)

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
			m := Migration{Version: 20261211120000, Name: file, SQL: tc.sql}
			refusals := GraphMigrationRefusals(m, 20261210183000, false)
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
			m := Migration{Version: 20261211120000, Name: file, SQL: graphProtocolMarker + tc.body + close}
			refusals := GraphMigrationRefusals(m, 20261210183000, false)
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
		m := Migration{Version: 20261211120000, Name: "20261211120000_zero_row_control.up.sql", SQL: sql}
		if refusals := GraphMigrationRefusals(m, 20261210183000, false); len(refusals) == 0 {
			t.Fatalf("raw zero-row writer was admitted: %s", sql)
		}
	}
}

// A later file that creates a view reading a graph table is refused for the view, the one
// statement of the fixture the reader can see a graph table in: the insert through it in the DO
// branch names only the view. Without the view refusal the fixture is admitted.
func TestTheGraphReaderRefusesAViewOverAGraphTable(t *testing.T) {
	t.Parallel()
	m := Migration{Version: 20261211120000, Name: "20261211120000_graph_view_route.up.sql", SQL: graphViewRoute}
	want := []string{"statement 1: a view that reads graph/protocol table graph_tuples routes a write past the reader"}
	if refusals := GraphMigrationRefusals(m, 20261210183000, false); !slices.Equal(refusals, want) {
		t.Fatalf("refusals=%q; want %q", refusals, want)
	}
}

// A later file may create a view that reads a graph table where a clause of its query keeps
// PostgreSQL from writing through it: graph_edges, the UNION earlier migrations restate, a join, more
// than one table or a subquery in FROM, GROUP BY, HAVING, DISTINCT, LIMIT, OFFSET, WINDOW and WITH.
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
		{"WINDOW", `create view graph_route_window as select row_number() over w from graph_tuples window w as (order by seq)`},
		{"WITH", `create view graph_route_with as with recent as (select * from graph_tuples) select * from recent`},
	} {
		m := Migration{Version: 20261211120000, Name: "20261211120000_graph_view_admitted.up.sql", SQL: tc.sql}
		if refusals := GraphMigrationRefusals(m, 20261210183000, false); len(refusals) != 0 {
			t.Errorf("%s: a view PostgreSQL cannot write through was refused: %q", tc.name, refusals)
		}
	}
}

// WHERE, ORDER BY, ONLY, qualification, aliases and check options leave a simple graph view's
// write path intact.
func TestTheGraphReaderRefusesAnUpdatableViewWithReadClauses(t *testing.T) {
	t.Parallel()
	want := []string{"statement 1: a view that reads graph/protocol table graph_tuples routes a write past the reader"}
	for _, tc := range []struct{ name, sql string }{
		{"WHERE", `create view graph_route_where as select from_kind, from_id, kind from graph_tuples where kind = 'x'`},
		{"ORDER BY", `create view graph_route_ordered as select * from graph_tuples order by seq`},
		{"ONLY, a schema and an alias", `create view graph_route_only as select t.* from only public.graph_tuples t`},
		{"a check option", `create or replace view graph_route_checked as select * from graph_tuples where asserted with check option`},
	} {
		m := Migration{Version: 20261211120000, Name: "20261211120000_graph_view_refused.up.sql", SQL: tc.sql}
		if refusals := GraphMigrationRefusals(m, 20261210183000, false); !slices.Equal(refusals, want) {
			t.Errorf("%s: refusals=%q; want %q", tc.name, refusals, want)
		}
	}
}

// A later file that makes a table an inheritance child of a graph table, at its creation or by
// ALTER TABLE … INHERIT, is refused for each link: the inserts into the children in the DO branch
// name only the children. Without the inheritance refusal the fixture is admitted.
func TestTheGraphReaderRefusesAnInheritanceChildOfAGraphTable(t *testing.T) {
	t.Parallel()
	m := Migration{Version: 20261211120000, Name: "20261211120000_graph_inheritance_route.up.sql", SQL: graphInheritanceRoute}
	want := []string{
		"statement 1: an inheritance child of graph/protocol table graph_tuples routes a write past the reader",
		"statement 3: an inheritance child of graph/protocol table graph_tuples routes a write past the reader",
	}
	if refusals := GraphMigrationRefusals(m, 20261210183000, false); !slices.Equal(refusals, want) {
		t.Fatalf("refusals=%q; want %q", refusals, want)
	}
}

// A version below the foundation admits only the pinned historical files: an unlisted file with
// an earlier timestamp is read for every write the protocol would refuse later, a data write in a
// DO branch, one through a function it defines and calls, a view and an inheritance child, while
// its schema creation on a graph table stays admitted and a pinned file stays exempt.
func TestAnUnlistedFileBelowTheFoundationIsReadForEveryWrite(t *testing.T) {
	t.Parallel()
	const version, foundation = 20261201120000, 20261210183000
	writer := "unlisted graph-writing migration predates the graph transaction protocol"
	for _, tc := range []struct {
		name, sql string
		want      []string
	}{
		{"a DO branch", `do $$ begin if false then delete from graph_nodes where kind = 'person' and id = 'p'; end if; end $$;`, []string{writer}},
		{"a function it defines and calls", `create function unlisted_writer() returns void language sql as $$ delete from graph_tuples where false $$;
select unlisted_writer();`, []string{writer}},
		{"a view", graphViewRoute, []string{"statement 1: a view that reads graph/protocol table graph_tuples routes a write past the reader"}},
		{"an inheritance child", graphInheritanceRoute, []string{
			"statement 1: an inheritance child of graph/protocol table graph_tuples routes a write past the reader",
			"statement 3: an inheritance child of graph/protocol table graph_tuples routes a write past the reader",
		}},
		{"schema creation", `create index graph_tuples_unlisted on graph_tuples (kind);`, nil},
	} {
		m := Migration{Version: version, Name: "20261201120000_unlisted.up.sql", SQL: tc.sql}
		if refusals := GraphMigrationRefusals(m, foundation, false); !slices.Equal(refusals, tc.want) {
			t.Errorf("%s: refusals=%q; want %q", tc.name, refusals, tc.want)
		}
		if refusals := GraphMigrationRefusals(m, foundation, true); len(refusals) != 0 {
			t.Errorf("%s, pinned: refusals=%q; want none", tc.name, refusals)
		}
	}
}
