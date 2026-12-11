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
