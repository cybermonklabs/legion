package graphstore

import (
	"go/ast"
	"slices"
	"testing"
)

func TestWritePathMapChildModulePreservesSQLCallBindings(t *testing.T) {
	t.Parallel()
	const path = "packages/envoy/infra/probe/work.go"
	graph := plantedWritePathGraph(t, map[string]string{
		"packages/envoy/infra/go.mod": `module github.com/sjawhar/envoy/infra

go 1.27.3

require github.com/sjawhar/envoy v0.0.0

replace github.com/sjawhar/envoy => ..
`,
		"packages/envoy/internal/dispatch/store/database.go": "package store\n\ntype Database struct{}\n",
		"packages/envoy/infra/probe/database.go":             plantedDatabase("probe"),
		path: `package probe

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var database store.Database

type tableName func(string) string

func identity(table string) string { return table }
func choose() tableName            { return identity }

var first = choose()("graph_child_one")
var second = choose()("graph_child_two")

func Put(q DB) {
	q.Exec(ctx, fmt.Sprintf("insert into %s values (1)", first))
	q.Exec(ctx, fmt.Sprintf("insert into %s values (2)", second))
}

func listed(q DB, table string) Rows {
	return q.Query(ctx, fmt.Sprintf("select id from %s where owed_at is not null order by id", choose()(table)))
}

func drain(q DB) {
	for _, row := range listed(q, "child_work") {
		graphstore.Write(ctx, tx, row)
	}
}

func quiet(q DB) {
	for _, row := range listed(q, "child_not_graph_work") {
		display(row)
	}
}

func display(Row) {}

func seed(q DB) {
	q.Exec(ctx, fmt.Sprintf("insert into %s (owed_at) values (now())", choose()("child_work")))
}
`,
	})
	file := plantedFunction(t, graph, path, "drain").file
	if file.pkg != "github.com/sjawhar/envoy/infra/probe" {
		t.Fatalf("child module resolved as %s", file.pkg)
	}
	if file.info != nil {
		t.Fatal("the child module unexpectedly used the parent module's typed load; this case must exercise source-only discovery")
	}
	// Both initializers pass through the same returned function. Their concrete
	// SQL values must keep separate environments even when unbound target facts
	// and argument-source edges are shared or cached.
	for name, want := range map[string]string{"first": "graph_child_one", "second": "graph_child_two"} {
		var values []string
		for _, ref := range graph.globals[file.pkg+"."+name] {
			for _, value := range graph.strings(ref, map[ast.Expr]bool{}) {
				values = append(values, value.text())
			}
		}
		if !slices.Equal(values, []string{want}) {
			t.Errorf("%s resolved as %q, want only %q from its own call", name, values, want)
		}
	}
	writes, queues, failures := discoverMapWrites(writePathFixtureRoot(t), graph)
	if len(failures) != 0 {
		t.Fatal(failures)
	}
	if !queues["child_work"]["owed_at"] {
		t.Errorf("the child module's graph drain lost its work selector: %v", queues)
	}
	if queues["child_not_graph_work"] != nil {
		t.Errorf("the shared SQL helper borrowed the graph drain's binding for a quiet caller: %v", queues)
	}
	requireUnmappedWrite(t, writes, path, "drain", "graphstore.Write#1")
	requireUnmappedWrite(t, writes, path, "Put", "insert into graph_child_one#1")
	requireUnmappedWrite(t, writes, path, "Put", "insert into graph_child_two#1")
	requireUnmappedWrite(t, writes, path, "seed", "insert into child_work#1")
	var putWrites []string
	for _, write := range writes {
		if write.file == path && write.function == "Put" {
			putWrites = append(putWrites, write.write)
		}
	}
	if want := []string{"insert into graph_child_one#1", "insert into graph_child_two#1"}; !slices.Equal(putWrites, want) {
		t.Errorf("per-call SQL attribution = %v, want exactly %v", putWrites, want)
	}
}
