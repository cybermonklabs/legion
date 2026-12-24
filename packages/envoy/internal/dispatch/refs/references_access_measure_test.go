package refs

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TestMeasureRefsAccessShapesAtMain is the planner's measurement of INFRA-9882 at main: what the
// refs whole read (Edges), the refs backlinks read (Closure) and the node read (Node) answer bob
// and alice for each shape of INFRA-7284's map, PRIV being private and owned by alice. It asserts
// nothing about the answers; it logs them.
func TestMeasureRefsAccessShapesAtMain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedInOneTransaction(t, ctx, database.Pool, "access shapes", []struct{ what, statement string }{
		{"projects", `insert into projects (key, name, default_assignee, owner, visibility) values
			('ACME', 'ACME', 'alice', null, 'public'), ('PRIV', 'PRIV', 'alice', 'alice', 'private'), ('MOV', 'MOV', 'alice', null, 'public')`},
		{"issues of PRIV", `insert into issues (key, project_key, number, title, created_by, rank)
			select 'PRIV-' || n, 'PRIV', n, 'Private ' || n, '{"kind":"user","id":"alice"}', 'U' from generate_series(1, 5) n`},
		{"issues of ACME", `insert into issues (key, project_key, number, title, created_by, rank, parent_key) values
			('ACME-1', 'ACME', 1, 'The issue read', '{"kind":"user","id":"alice"}', 'U', 'PRIV-1'),
			('ACME-2', 'ACME', 2, 'A citing issue', '{"kind":"user","id":"alice"}', 'U', 'PRIV-2'),
			('ACME-3', 'ACME', 3, 'An issue the read issue''s comment cites', '{"kind":"user","id":"alice"}', 'U', 'PRIV-5')`},
		{"issues of MOV", `insert into issues (key, project_key, number, title, created_by, rank)
			select 'MOV-' || n, 'MOV', n, 'Move ' || n, '{"kind":"user","id":"alice"}', 'U' from generate_series(1, 3) n`},
		{"blocked_by", `insert into issue_links (issue_key, kind, target_key) values ('ACME-2', 'blocked_by', 'ACME-1'), ('ACME-1', 'blocked_by', 'PRIV-3')`},
		{"ACME-1's own comment", `insert into comments (id, issue_key, author, body) values
			('00000000-0000-4000-8000-00000000a001', 'ACME-1', '{"kind":"user","id":"alice"}', 'cites PRIV-3 and ACME-3')`},
		{"its links", `insert into refs (from_kind, from_id, to_kind, to_id) values
			('comment', '00000000-0000-4000-8000-00000000a001', 'issue', 'PRIV-3'),
			('comment', '00000000-0000-4000-8000-00000000a001', 'issue', 'ACME-3')`},
		{"PRIV-4's comment citing ACME-1", `insert into comments (id, issue_key, author, body) values
			('00000000-0000-4000-8000-00000000b001', 'PRIV-4', '{"kind":"user","id":"alice"}', 'cites ACME-1')`},
		{"its block", `insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			values ('00000000-0000-4000-8000-00000000b001', 'b0', 'comment/00000000-0000-4000-8000-00000000b001#b0', 0, 'paragraph', 'sha', 'cites ACME-1', 1, now())`},
		{"its block's link", `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
			values ('00000000-0000-4000-8000-00000000b001', 'b0', 'comment/00000000-0000-4000-8000-00000000b001#b0', 'issue', 'ACME-1', 'mentions')`},
		{"its own link", `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', '00000000-0000-4000-8000-00000000b001', 'issue', 'ACME-1')`},
		{"documents", `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values
			(md5('moved-a')::uuid, 'MOV-1', 'MOV', 'moved-a', 'moved-a', 'doc', '{"kind":"user","id":"alice"}'),
			(md5('secret')::uuid, 'PRIV-1', 'PRIV', 'secret', 'secret', 'doc', '{"kind":"user","id":"alice"}'),
			(md5('moved-b')::uuid, 'MOV-2', 'MOV', 'moved-b', 'moved-b', 'doc', '{"kind":"user","id":"alice"}'),
			(md5('beside-b')::uuid, 'MOV-2', 'MOV', 'beside-b', 'beside-b', 'doc', '{"kind":"user","id":"alice"}')`},
		{"versions", `insert into artifact_versions (artifact_id, number, authors)
			select id, 1, '[{"kind":"user","id":"alice"}]' from artifacts where slug in ('moved-a', 'secret', 'moved-b', 'beside-b')`},
		{"blocks", `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select id, 'b1', ref_key || '#b1', 'paragraph', 'sha', 'Block of ' || slug, 1, now() from artifacts where slug in ('moved-a', 'secret', 'moved-b', 'beside-b')`},
		{"block links", `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			select id, 'b1', ref_key || '#b1', 'issue', case when slug in ('moved-a', 'secret') then 'MOV-1' else 'MOV-2' end, 'mentions', 1
			from artifacts where slug in ('moved-a', 'secret', 'moved-b', 'beside-b')`},
		{"move the documents", `update artifacts set issue_key = 'MOV-3' where slug in ('moved-a', 'moved-b')`},
	})
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reservation: %v", err)
	}
	reserveForAuthor(t, tx, BlockNodeKind, "MOV-2/beside-b#b1")
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the reservation: %v", err)
	}
	describe := func(node model.GraphNode) string {
		line := node.Kind + ":" + node.ID + "[" + node.Project + "]"
		if node.Parent != nil {
			line += " parent=" + node.Parent.Kind + ":" + node.Parent.ID
		}
		if node.IssueKey != nil {
			line += " issue=" + *node.IssueKey
		}
		return line
	}
	for _, who := range []model.Actor{privateReader, privateAuthor} {
		node, found, err := Node(ctx, database.Pool, who, "issue", "ACME-1", true)
		if err != nil {
			t.Fatalf("Node: %v", err)
		}
		t.Logf("NODE as %s: found=%v %s", who.ID, found, describe(node))
		for _, query := range []Query{
			{Direction: "in", Kind: "issue", ID: "ACME-1"},
			{Direction: "out", Kind: "issue", ID: "ACME-1"},
			{Direction: "in", Kind: "issue", ID: "MOV-1"},
			{Direction: "in", Kind: "issue", ID: "MOV-2"},
		} {
			rows, err := readEdgeRows(ctx, database.Pool, who, query)
			if err != nil {
				t.Fatalf("readEdgeRows: %v", err)
			}
			var stated []string
			for _, row := range rows {
				stated = append(stated, row.kind+" "+row.otherKind+":"+row.otherID)
			}
			sort.Strings(stated)
			edges, err := Edges(ctx, database.Pool, who, query)
			if err != nil {
				t.Fatalf("Edges: %v", err)
			}
			var listed []string
			for _, edge := range edges {
				listed = append(listed, edge.Kind+" "+describe(edge.Node))
			}
			sort.Strings(listed)
			t.Logf("EDGES %s %s as %s:\n    statement rows: %s\n    listed: %s", query.Direction, query.ID, who.ID,
				strings.Join(stated, "; "), strings.Join(listed, "; "))
		}
		for _, issue := range []string{"ACME-1", "MOV-1", "MOV-2"} {
			closure, err := Closure(ctx, database.Pool, who, issue, text.Origins{})
			if err != nil {
				t.Fatalf("Closure: %v", err)
			}
			var links, from, members []string
			for _, link := range closure.Links {
				links = append(links, fmt.Sprintf("%v %s", link.Kinds, describe(link.Node)))
			}
			for _, link := range closure.LinkedFrom {
				from = append(from, fmt.Sprintf("%v %s", link.Kinds, describe(link.Node)))
			}
			for _, member := range closure.Members {
				members = append(members, member.Kind+":"+member.RefKey)
			}
			t.Logf("CLOSURE %s as %s:\n    links: %s\n    linked_from: %s\n    members: %s", issue, who.ID,
				strings.Join(links, "; "), strings.Join(from, "; "), strings.Join(members, "; "))
		}
	}
}
