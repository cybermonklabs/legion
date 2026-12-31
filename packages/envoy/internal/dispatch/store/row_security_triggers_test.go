package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASessionTieOlderThanItsSessionTakesTheSessionsProject(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	changeRow(t, database, `insert into session_owners (session_id, login) values ('early', 'carol')`)
	const tie = `select to_jsonb(t) from session_owners t where session_id = 'early'`
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, tie), `{"login":"carol", "project_key":null, "owner":"session:early"}`)

	use := SessionUse{Session: "early", Person: "carol", Project: "ALPHA", Projects: []string{"ALPHA"}, Broker: true}
	if _, err := RecordSessionUse(ctx, database.Pool, use); err != nil {
		t.Fatal(err)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from agent_sessions t where id = 'early'`), `{"project_key":"ALPHA"}`)
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, tie), `{"login":"carol", "project_key":"ALPHA", "owner":null, "parties":null}`)
}

func TestOnlyMeasuredProtectionFunctionsUseGenericPlans(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var got []string
	rows, err := database.Pool.Query(t.Context(), `select p.proname::text
		from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		where n.nspname = 'public'
		  and (p.proname like '%\_row\_security\_stamp' or p.proname like '%\_row\_security\_propagate' or p.proname like '%\_row\_security\_keys\_%')
		  and 'plan_cache_mode=force_generic_plan' = any(p.proconfig)
		order by p.proname`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		got = append(got, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := append(keyReaders("events"), "comments_row_security_propagate", "comments_row_security_stamp", "embeddings_row_security_stamp")
	if _, graph := RowSecurityClasses["graph_nodes"]; graph && RowSecurityClasses["graph_nodes"].Activated {
		want = append(want,
			"ask_block_refs_row_security_stamp", "block_refs_row_security_stamp", "comment_block_refs_row_security_stamp",
			"graph_nodes_row_security_propagate", "graph_nodes_row_security_stamp", "graph_tuples_row_security_stamp",
			"issue_resolved_row_security_stamp", "message_block_refs_row_security_stamp", "priority_members_row_security_stamp",
			"priority_nodes_row_security_propagate", "priority_nodes_row_security_stamp", "priority_tuples_row_security_stamp",
			"refs_row_security_stamp", "workflow_nodes_row_security_propagate", "workflow_nodes_row_security_stamp",
			"workflow_tuples_row_security_propagate", "workflow_tuples_row_security_stamp")
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("generic protection functions = %v, want exactly %v", got, want)
	}
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	if _, err := connection.Exec(t.Context(), `alter function public.comments_row_security_stamp() reset plan_cache_mode`); err != nil {
		t.Fatal(err)
	}
	var missing []string
	if err := connection.QueryRow(t.Context(), `select coalesce(array_agg(name order by name), '{}') from unnest($1::text[]) name
		where not coalesce((select 'plan_cache_mode=force_generic_plan' = any(proconfig) from pg_proc
			where pronamespace = 'public'::regnamespace and proname = name), false)`, want).Scan(&missing); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(missing, []string{"comments_row_security_stamp"}) {
		t.Fatalf("removing the comment setting leaves %v, want that function alone", missing)
	}
}
