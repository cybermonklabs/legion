package store

import (
	"flag"
	"strings"
	"testing"
)

var sessionTuplesControl = flag.String("session-tuples-control", "", "remove a session tuple mechanism so its behavioral proof fails")

func applySessionTuplesControl(t *testing.T, database *Store, classes RowSecurityList) {
	t.Helper()
	switch *sessionTuplesControl {
	case "":
		return
	case "old-trigger":
		for _, name := range []string{"agent_sessions", "graph_nodes"} {
			table := classes[name]
			table.sessionTuplesBefore = true
			classes[name] = table
		}
		var installed []string
		for name, table := range classes {
			if table.installed() {
				installed = append(installed, name)
			}
		}
		for _, name := range []string{"agent_sessions", "graph_nodes"} {
			sql, err := classes.propagateSQL(name, installed)
			if err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, sql)
		}
	case "node-cascade":
		table := classes["graph_nodes"]
		table.sessionTuplesBefore = true
		classes["graph_nodes"] = table
		var installed []string
		for name, table := range classes {
			if table.installed() {
				installed = append(installed, name)
			}
		}
		sql, err := classes.propagateSQL("graph_nodes", installed)
		if err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, sql)
	case "tuple-before-node":
		var definition string
		if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('public.agent_sessions_row_security_propagate()'::regprocedure)`).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		finish := sessionTuplesFinishSQL()
		if strings.Count(definition, finish) != 2 {
			t.Fatalf("expected two synchronous tuple statements, got %d", strings.Count(definition, finish))
		}
		definition = strings.ReplaceAll(definition, finish, "")
		definition = strings.ReplaceAll(definition, sessionTuplesPrepareSQL(), sessionTuplesPrepareSQL()+finish)
		changeRow(t, database, definition)
	case "missing-owner-guard":
		for name, table := range classes {
			table.sessionTuplesBefore = true
			classes[name] = table
		}
		for _, name := range sessionTupleStampers(classes) {
			sql, err := classes.stampSQL(name)
			if err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, sql)
		}
	default:
		t.Fatalf("unknown -session-tuples-control=%s", *sessionTuplesControl)
	}
}
