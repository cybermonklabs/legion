package pgmigrate

import (
	"context"
	_ "embed"
	"slices"
	"strings"
	"testing"
)

//go:embed testdata/graph_protocol_marker.sql
var graphProtocolMarker string

func TestTheCensusReadsAProtocolCallWithItsBounds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const fixture = `create table schema_migrations (version bigint primary key); insert into schema_migrations values (1);
	create table graph_transactions (id integer primary key);
	create table graph_document_gates (id integer primary key);
	create table graph_node_heads (id integer primary key);
	create table graph_tuples (id integer primary key);
	create table graph_commit_positions (id integer primary key);
	create table graph_tuple_transactions (id integer primary key);
	create table graph_relation_heads (id integer primary key);
	create table graph_value_heads (id integer primary key);`
	conn := fixtureDatabase(t, ctx, "pgmigrate_graph", "graph protocol census", fixture)
	const file = "20261211120000_graph_fixture.up.sql"
	marker := graphProtocolMarker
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
		{"literal", marker + good, false, true},
		{"array cast literal", marker + arrayCast, false, true},
		{"empty array cast takes no gate", marker + documentFree, false, false},
		{"nonliteral", marker + strings.Replace(good, "'{d,d#b}'::text[]", "array(select id::text from graph_transactions)", 1), true, true},
		{"array cast of a subquery", marker + strings.Replace(arrayCast, "ARRAY['d','d#b']::text[]", "ARRAY['d',(select 'd#b')]::text[]", 1), true, true},
		{"array cast with a null element", marker + strings.Replace(arrayCast, "ARRAY['d','d#b']::text[]", "ARRAY['d',null]::text[]", 1), true, true},
		{"unequal lengths", marker + strings.Replace(good, "'{d,d#b}'::text[]", "'{d}'::text[]", 1), true, true},
		{"wrong marker file", strings.Replace(marker, file, "another.up.sql", 1) + good, true, true},
		{"search path set_config", "select set_config('search_path', 'public', true);" + good, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Migration{Version: 20261211120000, Name: file, SQL: tc.sql}
			report, err := Census(ctx, conn, []Migration{m}, "schema_migrations", CensusOptions{TableLimit: 1})
			if err != nil {
				t.Fatal(err)
			}
			if report.Refused() != tc.refused {
				t.Fatalf("refused=%v, want %v: %+v", report.Refused(), tc.refused, report.Pending)
			}
			if !tc.refused {
				gates := false
				for _, table := range report.Pending[0].Tables {
					if table.Through != "" || table.BoundedWrites == 0 {
						t.Errorf("table was not a named bounded write: %+v", table)
					}
					gates = gates || table.Name == "graph_document_gates"
				}
				if gates != tc.gates {
					t.Errorf("graph_document_gates named=%v, want %v: %+v", gates, tc.gates, report.Pending[0].Tables)
				}
			}
		})
	}
	for _, tc := range []struct {
		sql  string
		want []string
	}{
		{`select graph_tx_open('{}'::jsonb, '{}'::text[], '{}'::text[], '{person}'::text[], '{alice}'::text[])`, []string{"graph_node_heads", "graph_transactions"}},
		{`select graph_tx_open('{}'::jsonb, '{d}'::text[], '{shared}'::text[], '{}'::text[], '{}'::text[])`, []string{"graph_document_gates", "graph_node_heads", "graph_transactions"}},
		{`select graph_tx_open('{}'::jsonb, ARRAY[]::text[], ARRAY[]::text[], '{person}'::text[], '{alice}'::text[])`, []string{"graph_node_heads", "graph_transactions"}},
		{`select graph_tx_open('{}'::jsonb, ARRAY['d']::text[], ARRAY['shared']::text[], '{}'::text[], '{}'::text[])`, []string{"graph_document_gates", "graph_node_heads", "graph_transactions"}},
		{`select graph_tx_append_tuples('{person}'::text[], '{alice}'::text[], '{x}'::text[], '{value}'::text[], '{v}'::text[], '{true}'::boolean[])`, []string{"graph_tuples"}},
		{`create function unused() returns void language sql as $$select graph_tx_lock_nodes('{person}'::text[], '{alice}'::text[])$$`, nil},
	} {
		if got := TouchedTables(tc.sql); !slices.Equal(got, tc.want) {
			t.Errorf("TouchedTables(%s)=%v; want %v", tc.sql, got, tc.want)
		}
	}
}

func TestProtocolBoundsArePerArgumentAndPerTable(t *testing.T) {
	t.Parallel()
	statements, ok := parseStatements(`select graph_tx_open('{"kind":"migration","service":"migration:f.up.sql"}', '{b,a,b}'::text[], '{shared,exclusive,exclusive}'::text[], '{person,person}'::text[], '{x,y}'::text[]);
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
	closed, why := closeRows(statements)
	if why != "" || closed["graph_commit_positions"] != 1 || closed["graph_tuple_transactions"] != 2 || closed["graph_relation_heads"] != 2 || closed["graph_value_heads"] != 2 || closed["graph_node_heads"] != 5 {
		t.Fatalf("close bounds=%v: %s", closed, why)
	}
}
