package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestThePagesGoAndTheirRolesAndSessionsStay runs migration 20270102060000 over the pages that
// earlier releases stored beside each role and session: every page goes with its facts and its
// type, and each other node and fact stands as it was. A page that a link ends at stops the whole
// migration.
func TestThePagesGoAndTheirRolesAndSessionsStay(t *testing.T) {
	t.Parallel()
	const version, agents = 20270102060000, 3
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, version))
	execFixture(t, ctx, database, "seed roles and sessions, each with its page", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select node.kind, node.id, node.kind, 'project', 'live', '{}', '2026-12-01Z', '{"kind":"system","id":"dispatch-outbox"}', 0
			from unnest(array['role', 'session']) owner, generate_series(1, $1) n,
				lateral (values (owner, 'agent-' || n), ('page', owner || '/agent-' || n)) node(kind, id)`, agents)
	execFixture(t, ctx, database, "seed their facts", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select n.kind, n.id, fact.kind, fact.to_kind, fact.to_id, n.made_at, n.made_by, 0, true
			from graph_nodes n, lateral (values
				('state', 'value', 'live'), ('visibility', 'value', 'project'),
				('part_of', split_part(n.id, '/', 1), split_part(n.id, '/', 2))) fact(kind, to_kind, to_id)
			where n.kind in ('role', 'session', 'page') and (fact.kind <> 'part_of' or n.kind = 'page')`)
	const pageRows = `
		(select count(*) from graph_nodes where kind = 'page' or kind = 'supertag' and id = 'page')
		+ (select count(*) from graph_tuples where from_kind = 'page' or from_kind = 'supertag' and from_id = 'page')`
	if before := storedCount(t, ctx, database, pageRows); before != 2*agents*4+3 {
		t.Fatalf("the store holds %d rows of pages and of their type before the migration, want %d", before, 2*agents*4+3)
	}
	others := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select to_jsonb(n)::text from graph_nodes n where kind <> 'page' and not (kind = 'supertag' and id = 'page')
			union all
			select to_jsonb(f)::text from graph_tuples f where from_kind <> 'page' and not (from_kind = 'supertag' and from_id = 'page')
			order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	kept := others()
	execFixture(t, ctx, database, "link a role to a page", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select kind, id, 'mentions', 'page', 'session/agent-1', made_at, made_by, 0, true from graph_nodes where kind = 'role' and id = 'agent-1'`)
	if err := database.MigrateThrough(ctx, version); err == nil || !strings.Contains(err.Error(), "1 links end at a page") {
		t.Fatalf("the migration over a page that a link ends at answers %v, want its refusal", err)
	}
	if left := storedCount(t, ctx, database, pageRows); left != 2*agents*4+3 {
		t.Fatalf("the refused migration left %d rows of pages and of their type, want all %d", left, 2*agents*4+3)
	}
	execFixture(t, ctx, database, "take the link to the page back", `delete from graph_tuples where to_kind = 'page'`)
	if err := database.MigrateThrough(ctx, version); err != nil {
		t.Fatalf("delete the pages: %v", err)
	}
	if left := storedCount(t, ctx, database, pageRows); left != 0 {
		t.Errorf("the store holds %d rows of pages and of their type after the migration, want none", left)
	}
	if now := others(); !slices.Equal(now, kept) {
		t.Errorf("the other nodes and facts are %d rows after the migration, want the %d of before, each as it was", len(now), len(kept))
	}
}

func storedCount(t *testing.T, ctx context.Context, database *Store, count string) (rows int) {
	t.Helper()
	if err := database.Pool.QueryRow(ctx, "select "+count).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}
