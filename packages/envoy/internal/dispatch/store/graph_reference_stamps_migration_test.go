package store

import "testing"

func TestGraphEdgesUseCurrentBlockReferenceStampsAcrossMigration(t *testing.T) {
	t.Parallel()
	const version = 20261206134540
	database := openMigratedTestStore(t, version-1)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('STAMP', 'Reference stamps', 'alice');
		insert into issues (key, project_key, number, title, rank, created_by)
		values ('STAMP-1', 'STAMP', 1, 'Source', 'A', '{}'), ('STAMP-2', 'STAMP', 2, 'Target', 'B', '{}');
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('00000000-0000-4000-8000-000000000001', 'STAMP-1', 'STAMP', 'spec', 'spec.md', 'doc', true, '{}');
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('block', 'STAMP-1/spec#b1', 'block', 'public', 'live', now(), '{}', 7);
		insert into document_blocks (artifact_id, block_id, node_id, node_kind, node_address, type, text_sha256, excerpt, changed_version, changed_at)
		values ('00000000-0000-4000-8000-000000000001', 'b1', 'STAMP-1/spec#b1', 'block', 'STAMP-1/spec#b1', 'paragraph', 'x', 'A mention.', 1, now());
		insert into block_refs (artifact_id, block_id, from_node, node_kind, node_address, to_kind, to_id, kind, created_version, source_seq)
		values ('00000000-0000-4000-8000-000000000001', 'b1', 'STAMP-1/spec#b1', 'block', 'STAMP-1/spec#b1', 'issue', 'STAMP-2', 'mentions', 1, 7);
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq)
		values ('block', 'STAMP-1/spec#b1', 'mentions', 'issue', 'STAMP-2', now(), '{}', 7, 7);
	`); err != nil {
		t.Fatal(err)
	}
	view := func() string {
		t.Helper()
		var data string
		if err := database.Pool.QueryRow(ctx, `select jsonb_agg(to_jsonb(g) order by from_kind, from_id, kind, to_kind, to_id)::text from graph_edges g`).Scan(&data); err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := view()
	if err := database.migrate(ctx, migrationsThrough(t, version)); err != nil {
		t.Fatal(err)
	}
	if after := view(); after != before {
		t.Fatalf("migration changed an edge before its projection stamp moved:\nbefore %s\nafter %s", before, after)
	}
	if _, err := database.Pool.Exec(ctx, `update block_refs set source_seq = 11 where from_node = 'STAMP-1/spec#b1'`); err != nil {
		t.Fatal(err)
	}
	for _, through := range []int64{10, 11} {
		var count int
		if err := database.Pool.QueryRow(ctx, `select count(*) from graph_edges
			where from_kind = 'block' and from_id = 'STAMP-1/spec#b1'
			and to_kind = 'issue' and to_id = 'STAMP-2' and kind = 'mentions'
			and source_seq > 7 and source_seq <= $1`, through).Scan(&count); err != nil {
			t.Fatal(err)
		}
		want := 0
		if through == 11 {
			want = 1
		}
		if count != want {
			t.Errorf("mentions through %d = %d, want %d", through, count, want)
		}
	}
	var cause, legacy int64
	if err := database.Pool.QueryRow(ctx, `select source_event, legacy_source_seq from graph_tuples
		where from_kind = 'block' and from_id = 'STAMP-1/spec#b1'`).Scan(&cause, &legacy); err != nil || cause != 7 || legacy != 7 {
		t.Fatalf("immutable tuple cause=%d legacy stamp=%d (%v), want both 7", cause, legacy, err)
	}
	if _, err := database.Pool.Exec(ctx, `update block_refs set source_seq = null where from_node = 'STAMP-1/spec#b1'`); err != nil {
		t.Fatal(err)
	}
	var stamp *int64
	if err := database.Pool.QueryRow(ctx, `select source_seq from graph_edges where from_kind = 'block' and from_id = 'STAMP-1/spec#b1'`).Scan(&stamp); err != nil || stamp != nil {
		t.Fatalf("an unstamped projection answered %v (%v), want null rather than the old tuple stamp", stamp, err)
	}
}
