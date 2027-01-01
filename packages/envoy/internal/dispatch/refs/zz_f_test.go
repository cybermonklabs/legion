package refs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestZZPointF(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedReferencesShape(t, database.Pool, "SHAPE-1", 1, linkedShape)
	run := func(sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	const who = `'{"kind":"user","id":"alice"}'`
	tuples := func(fromKind, fromID, kind, toKind, toID, from string) {
		t.Helper()
		run(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select '` + fromKind + `', ` + fromID + `, '` + kind + `', '` + toKind + `', ` + toID + `, now(), ` + who + `, 0 from ` + from)
	}
	run(`set session_replication_role = default`)
	tuples("block", "d.node_id", "in_document", "artifact", "split_part(d.node_id, '#', 1)", "document_blocks d")
	tuples("comment_block", "b.node_id", "in_comment", "comment", "b.comment_id::text", "comment_blocks b")
	tuples("risk", "'near-risk-' || n", "prevented_by", "block", "'NEAR-' || (n % 2000 + 1) || '/verification-md#b-' || n", "generate_series(1, 5000) n")
	tuples("lens", "'near-lens-' || n", "part_of", "block", "'NEAR-' || (n % 2000 + 1) || '/spec#b-' || n", "generate_series(1, 5000) n")
	tuples("risk", "'own-risk-' || n", "prevented_by", "block", "'SHAPE-1/d' || n || '#b' || (n % 30 + 1)", "generate_series(1, 40) n")
	tuples("lens", "'own-lens-' || n", "part_of", "block", "'SHAPE-1/d' || n || '#b' || (n % 30 + 1)", "generate_series(1, 40) n")
	tuples("lens", "'own-lens-doc-' || n", "part_of", "artifact", "'SHAPE-1/d' || n", "generate_series(1, 20) n")
	run(`update document_blocks set type = 'check' where node_id like 'SHAPE-1/d%' and right(block_id, 1) = '7'`)
	run(`vacuum analyze graph_tuples`)
	run(`vacuum analyze document_blocks`)
	run(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
		select distinct t.from_kind, t.from_id, t.from_kind, 'project', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0, 'SHAPE' from graph_tuples t
		where t.from_kind in ('risk', 'lens') on conflict do nothing`)
	run(`vacuum analyze graph_nodes`)
	tuples("lens", "'own-lens-part-' || b.node_id", "part_of", "comment_block", "b.node_id", "(select node_id from comment_blocks order by node_id limit 30) b")
	run(`vacuum analyze graph_tuples`)
	statement, args := edgesWithinStatement(model.Actor{Kind: "user", ID: "alice"}, nil, Query{Direction: "in", Kind: "issue", ID: "SHAPE-1", Kinds: WithinKinds})
	for range 2 {
		rows, err := database.Pool.Query(ctx, `explain (analyze, buffers, costs off, summary on) `+statement, args...)
		if err != nil {
			t.Fatalf("%v\n%s", err, statement)
		}
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, line)
		}
		rows.Close()
		t.Logf("== within\n%s", strings.Join(lines, "\n"))
	}
}
