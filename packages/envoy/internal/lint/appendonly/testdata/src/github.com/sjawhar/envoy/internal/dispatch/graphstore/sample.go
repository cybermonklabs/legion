package graphstore

import (
	"fmt"
	"io"
)

// Removals the rule reads through Go's own values: a constant's removal, a local variable's, a
// formatted statement's and a ranged name's, each built from a table name the analyzer can see. A
// parameter it cannot see, a drop trigger and an update remove nothing, and a constant used again
// is found where its statement is written, not a second time where it is used.

const tuples = "graph_tuples"

const removal = "delete from " + tuples // want `^appendonly: delete from graph_tuples: `

func run(kind string) {
	table := "graph_nodes"
	_ = "truncate " + table                                   // want `^appendonly: truncate graph_nodes: `
	_ = fmt.Sprintf("delete from %s where kind = $1", tuples) // want `^appendonly: delete from graph_tuples: `
	_ = "delete from " + kind                                 // allowed: a parameter the analyzer cannot see
	for _, name := range []string{"comments", "graph_nodes"} {
		_ = "drop table " + name // want `^appendonly: drop table graph_nodes: `
	}
	_ = "drop trigger if exists graph_nodes_written on graph_nodes" // allowed: a drop trigger takes no row out
	_ = "update graph_nodes set state = 'gone'"                     // allowed: an update takes no row out
	_ = removal + " where seq = 0"                                  // allowed: the constant's removal is found where it is written
}

// formats builds statements with fmt's other verbs, forms and formatting functions.
func formats() error {
	_ = fmt.Sprintf("delete from %q", tuples)                             // want `^appendonly: delete from "graph_tuples": `
	_ = fmt.Sprintf("%[2]s %[1]s where kind = $1", tuples, "delete from") // want `^appendonly: delete from graph_tuples: `
	_ = fmt.Sprintf("/* %[9]s */ delete from %s where kind = $1", tuples) // want `^appendonly: delete from graph_tuples: `
	_ = fmt.Sprintf("delete from %d", 3)                                  // allowed: a number names no table
	_ = "delete from " + string(tuples)                                   // want `^appendonly: delete from graph_tuples: `
	fmt.Fprintf(io.Discard, "delete from %s where kind = $1", tuples)     // want `^appendonly: delete from graph_tuples: `
	_ = fmt.Appendf(nil, "truncate %s", tuples)                           // want `^appendonly: truncate graph_tuples: `
	fmt.Printf("drop table %s", tuples)                                   // want `^appendonly: drop table graph_tuples: `
	_ = fmt.Errorf("delete from %v", tuples)                              // want `^appendonly: delete from graph_tuples: `
	return fmt.Errorf("truncate %v", schemaTable())                       // allowed: a call's result the analyzer cannot see
}

func schemaTable() string { return "comments" }
