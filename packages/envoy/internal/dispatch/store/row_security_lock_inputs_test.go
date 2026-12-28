package store

import (
	"strings"
	"testing"
)

func lockBodyClasses() RowSecurityList {
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	for _, name := range []string{"graph_nodes", "graph_tuples", "refs", "block_refs", "ask_block_refs", "comment_block_refs", "message_block_refs"} {
		table := classes[name]
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
	return classes
}

func lockBodyInputs() []RowSecurityLockInput {
	return []RowSecurityLockInput{
		{
			Table: "graph_nodes",
			Rows: `select 'comment'::text as kind, input.id::text as id, null::text as project_key
from unnest(source_comments) input(id)
union all
select 'ask'::text, input.id::text, null::text from unnest(ask_ids) input(id)
union all
select 'session'::text, input.id, null::text from unnest(session_ids) input(id)`,
		},
		{
			Table: "going_request_posts",
			Rows: `select null::uuid as request_id, input.id as comment_id, null::uuid as message_id
from unnest(post_comments) input(id)`,
		},
	}
}

func TestRowSecurityLockBodyRefusesIncompleteSpecifications(t *testing.T) {
	for _, row := range []struct {
		name  string
		input RowSecurityLockInput
	}{
		{"unknown child", RowSecurityLockInput{Table: "not_a_row_security_class", Rows: "select 1 as id"}},
		{"missing child column", RowSecurityLockInput{Table: "graph_nodes", Rows: "select 'x'::text as id, null::text as project_key"}},
		{"missing owning comment", RowSecurityLockInput{Table: "comment_block_refs", Rows: "select 'comment'::text as to_kind, 'x'::text as to_id"}},
		{"missing request identity", RowSecurityLockInput{Table: "going_request_posts", Rows: "select null::uuid as comment_id, null::uuid as message_id"}},
		{"whole row", RowSecurityLockInput{Table: "graph_nodes", Rows: "select input.* from unnest(node_ids) input(id)"}},
		{"duplicate alias", RowSecurityLockInput{Table: "graph_nodes", Rows: "select 'comment'::text as kind, 'x'::text as id, 'y'::text as id"}},
		{"several statements", RowSecurityLockInput{Table: "graph_nodes", Rows: "select 1 as id; select 2 as id"}},
		{"not a select", RowSecurityLockInput{Table: "graph_nodes", Rows: "delete from public.graph_nodes returning kind, id, project_key"}},
		{"data-modifying CTE", RowSecurityLockInput{Table: "graph_nodes", Rows: "with changed as (delete from public.graph_nodes returning kind, id, project_key) select kind, id, project_key from changed"}},
		{"locks in input", RowSecurityLockInput{Table: "graph_nodes", Rows: "select kind, id, project_key from public.graph_nodes for update"}},
		{"malformed SQL", RowSecurityLockInput{Table: "graph_nodes", Rows: "select ("}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if body, err := RowSecurityLockBodySQL(lockBodyClasses(), []RowSecurityLockInput{row.input}); err == nil || body != "" {
				t.Fatalf("incomplete specification returned body %q and error %v", body, err)
			}
		})
	}
	for _, field := range []string{"KeyOrder", "LockOrder"} {
		t.Run(field, func(t *testing.T) {
			classes := lockBodyClasses()
			comments := classes["comments"]
			if field == "KeyOrder" {
				comments.KeyOrder = nil
			} else {
				comments.LockOrder = 0
			}
			classes["comments"] = comments
			if _, err := RowSecurityLockBodySQL(classes, lockBodyInputs()); err == nil {
				t.Fatalf("a used source without %s was accepted", field)
			}
		})
	}
}

func TestRowSecurityLockBodyRejectsRanksSharedAcrossInputs(t *testing.T) {
	classes := lockBodyClasses()
	asks := classes["asks"]
	asks.LockOrder = classes["comments"].LockOrder
	classes["asks"] = asks
	_, err := RowSecurityLockBodySQL(classes, []RowSecurityLockInput{
		{Table: "comment_fallback_copies", Rows: "select input.id as comment_id from unnest(comment_ids) input(id)"},
		{Table: "ask_block_state", Rows: "select input.id as ask_id from unnest(ask_ids) input(id)"},
	})
	if err == nil || !strings.Contains(err.Error(), "LockOrder") {
		t.Fatalf("different inputs with a shared source rank returned %v", err)
	}
}
