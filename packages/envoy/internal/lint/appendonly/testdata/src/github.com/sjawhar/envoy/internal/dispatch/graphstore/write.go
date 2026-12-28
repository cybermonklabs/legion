// Package graphstore writes the store, and holds each statement the rule reads.
package graphstore

import (
	"regexp"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/schema"
)

// plantedRemoval is the plant: a removal of the nodes the analyzer reports where it is written.
const plantedRemoval = "delete from graph_nodes where kind = $1" // want `^appendonly: delete from graph_nodes: the store is append-only, so no statement takes a node or a tuple out of it; a relation that ends is a tuple with Asserted false appended after the one that stated it$`

// statements holds a statement of each shape of removal the rule reads, each a string a Go file
// holds.
func statements() {
	_ = "delete from graph_nodes where kind = $1"                                     // want `^appendonly: delete from graph_nodes: `
	_ = "DELETE FROM ONLY public.graph_tuples"                                        // want `^appendonly: DELETE FROM ONLY public\.graph_tuples: `
	_ = `truncate table only graph_events, "graph_tuples" restart identity`           // want `^appendonly: truncate table only graph_events, "graph_tuples": `
	_ = "drop table if exists retired, graph_nodes cascade"                           // want `^appendonly: drop table if exists retired, graph_nodes: `
	_ = "delete /* the store */ from -- a note\n graph_tuples t using gone g"         // want `^appendonly: delete from graph_tuples: `
	_ = "drop trigger if exists graph_nodes_block_schema_written on graph_nodes"      // allowed: a drop trigger takes no row out
	_ = "delete from graph_nodes_x"                                                   // allowed: another table whose name starts the same way
	_ = "do $$ begin execute 'delete from graph_nodes where kind = ''gone'''; end $$" // want `^appendonly: delete from graph_nodes: `
	_ = "insert into graph_tuples (kind) values ('a')"                                // allowed: an insert takes no row out
	_ = "update graph_nodes set state = 'gone'"                                       // allowed: an update takes no row out
	_ = "-- delete from graph_nodes"                                                  // allowed: a comment of SQL
	_ = "select 1 -- c\rdelete from graph_nodes"                                      // want `^appendonly: delete from graph_nodes: `
	_ = "select $é$ -- $é$; delete from graph_tuples"                                 // want `^appendonly: delete from graph_tuples: `
	_ = `delete from "Graph_Nodes"`                                                   // allowed: a quoted name in another case is another table
	_ = "delete from " + schema.Nodes + " where kind = $1"                            // want `^appendonly: delete from graph_nodes: `
	_ = `
		select 1;
		delete from graph_tuples where kind = $1` // want `^appendonly: delete from graph_tuples: `
}

// clear truncates the table its caller names, or the nodes: a parameter is read with what it is
// assigned, beside a name that stands for its argument.
func clear(table string) {
	if table == "" {
		table = "graph_nodes"
	}
	_ = "truncate " + table // want `^appendonly: truncate graph_nodes: `
}

// nodesTable is a variable of the package, which any file of it may assign.
var nodesTable = "graph_nodes" // allowed: a table's name alone takes nothing out

func packageVariable() {
	_ = "delete from " + nodesTable // allowed: a package-level variable is read as a name that stands for any table
}

// removalPattern is the rule's own pattern, its words apart by \s+.
var removalPattern = regexp.MustCompile(`(?i)\bdelete\s+from\s+graph_nodes\b`) // allowed: the pattern folds to no removal
