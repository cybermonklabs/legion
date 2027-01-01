//go:build testhooks

package store

import (
	"flag"
	"slices"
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
	case "made-at-follows-reset":
		var definition string
		if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('public.agent_sessions_row_security_propagate()'::regprocedure)`).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		const reset = "made_at = least(session_tuple_marks.made_at, excluded.made_at);"
		if strings.Count(definition, reset) == 0 {
			t.Fatal("the session propagation resets no mark")
		}
		changeRow(t, database, strings.ReplaceAll(definition, reset, "made_at = now();"))
	case "made-at-follows-step":
		changeRow(t, database, `create function session_mark_step_time() returns trigger language plpgsql as $$ begin new.made_at := now(); return new; end $$;
			create trigger session_mark_step_time before update on session_tuple_marks for each row
			when (new.after_seq is not null and new.after_seq is distinct from old.after_seq) execute function session_mark_step_time()`)
	default:
		t.Fatalf("unknown -session-tuples-control=%s", *sessionTuplesControl)
	}
}

func sessionTupleStampers(classes RowSecurityList) []string {
	var names []string
	for name, table := range classes {
		if table.installed() && slices.ContainsFunc(table.Targets, func(edge RowSecurityParent) bool {
			return edge.Table == "agent_sessions" && !edge.Second && !edge.Copy
		}) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}
