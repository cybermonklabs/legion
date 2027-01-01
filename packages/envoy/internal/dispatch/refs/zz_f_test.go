package refs

import (
	"context"
	"strings"
	"testing"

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
	explain := func(what, sql string) {
		t.Helper()
		for range 2 {
			rows, err := database.Pool.Query(ctx, `explain (analyze, buffers, costs off, summary on) `+sql)
			if err != nil {
				t.Fatalf("%s: %v", what, err)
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
			t.Logf("== %s\n%s", what, strings.Join(lines, "\n"))
		}
	}
	const placed = `(t.kind = 'prevented_by' or t.kind = 'part_of' and t.from_kind in ('lens', 'constraint'))`
	newest := func(where string) string {
		return `select count(*) from (select distinct on (t.to_kind, t.to_id, t.kind, t.from_kind, t.from_id) t.* from graph_tuples t where ` + where +
			` order by t.to_kind, t.to_id, t.kind, t.from_kind, t.from_id, t.seq desc) newest where asserted`
	}
	explain("by each block of the documents, with the indexes of today", newest(`t.to_kind = 'block' and `+placed+`
		and t.to_id in (select d.node_id from artifacts a join document_blocks d on d.artifact_id = a.id where a.issue_key = 'SHAPE-1')`))
	explain("by each check of the documents, with the indexes of today", newest(`t.to_kind = 'block' and t.kind = 'prevented_by'
		and t.to_id in (select d.node_id from artifacts a join document_blocks d on d.artifact_id = a.id where a.issue_key = 'SHAPE-1' and d.type = 'check')`))
	run(`create index graph_tuples_placed_in on graph_tuples (to_kind, to_id collate "C", kind, from_kind, from_id, seq desc)
		where kind = 'prevented_by' or kind = 'part_of' and from_kind in ('lens', 'constraint')`)
	run(`vacuum analyze graph_tuples`)
	explain("by one range of the issue's key, with a new index", newest(`t.to_kind in ('artifact', 'block') and `+placed+`
		and t.to_id collate "C" >= 'SHAPE-1/' and t.to_id collate "C" < 'SHAPE-10'`))
	explain("into the issue's comments, by their ids, with a new index", newest(`t.to_kind = 'comment' and `+placed+`
		and t.to_id collate "C" = any (array(select c.id::text from comments c where c.issue_key = 'SHAPE-1'))`))
	var size, rows int64
	if err := database.Pool.QueryRow(ctx, `select pg_relation_size('graph_tuples_placed_in'), (select count(*) from graph_tuples)`).Scan(&size, &rows); err != nil {
		t.Fatal(err)
	}
	t.Logf("the new index has %d bytes over %d tuples", size, rows)
}
